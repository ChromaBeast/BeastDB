package api

import (
	"encoding/binary"
	"sync"
	"sync/atomic"

	"github.com/ChromaBeast/beastdb/internal/index"
	"github.com/ChromaBeast/beastdb/internal/storage"
	"github.com/ChromaBeast/beastdb/internal/wal"
)

// Engine coordinates durable storage, page management, indexing, and WAL recovery.
type Engine struct {
	disk           *storage.DiskManager
	bpm            *storage.BufferPoolManager
	tree           *index.BPlusTree
	wal            *wal.WAL
	activeDataPage uint64
	observer       CommitObserver
	secIndex       *index.SecondaryIndex
	idx            *indexRegistry // field indexes (ADR 0006); guarded by mu
	readOnly       bool
	failed         error          // set by halt; blocks writes until restart
	reclaim        map[uint64]int // data page -> free bytes after compaction, or unknownFree
	spaceMapPages  []uint64       // pages of the free-space map saved at the last checkpoint
	opts           Options
	mu             sync.RWMutex
	// imageMu serialises everything that writes the data file after open:
	// Checkpoint, Close and CreateSnapshot (which holds it while it copies the
	// file).
	imageMu sync.Mutex
	// commitMu is held while a commit group runs. Inside a group the WAL can be
	// ahead of memory, so anything that reads both together, or that must not
	// overlap a write in flight, takes it too. Lock order: imageMu, commitMu, mu.
	commitMu     sync.Mutex
	staging      stageState // the running group; guarded by commitMu
	snapshotHook func()     // tests only; see CreateSnapshot
	syncHook     func()     // tests only; runs between a group's fsync and its apply
	cq           committer  // group-commit queue (engine_commit.go)
	watch        watchHub   // change feed subscribers (watch.go)

	lastCkptLSN  atomic.Uint64 // LSN at the last successful checkpoint (metrics)
	lastCkptUnix atomic.Int64  // unix seconds of the last successful checkpoint

	// maxWALBytes is the auto-checkpoint threshold; adjustable at runtime.
	maxWALBytes atomic.Int64
}

// CurrentLSN returns the latest Log Sequence Number in the engine's WAL.
func (e *Engine) CurrentLSN() uint64 {
	return e.wal.CurrentLSN()
}

// DurableLSN returns the highest LSN known to be fsynced to the WAL.
func (e *Engine) DurableLSN() uint64 {
	return e.wal.DurableLSN()
}

// WALPath returns the filesystem location of the active WAL file.
func (e *Engine) WALPath() string {
	return e.wal.Path()
}

// SetReadOnly toggles read-only mode for replica nodes.
//
// Fencing relies on what SetReadOnly(true) guarantees. It waits for the commit
// group in progress, and once it returns no client write is appended to the WAL
// until read-only mode is turned off. It does not wait for writes still queued,
// so it can return while their callers are blocked; a queued write that has not
// been logged is refused with ErrReadOnlyReplica. A write is therefore either
// logged, applied and acknowledged as usual, or refused; an acknowledged write
// is never dropped. ApplyReplicatedRecord and AppendEpochMarker still append,
// since a read-only node needs them to follow or to take over as leader.
func (e *Engine) SetReadOnly(ro bool) {
	e.commitMu.Lock()
	defer e.commitMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.readOnly = ro
}

// IsReadOnly reports whether the engine is currently in read-only mode.
func (e *Engine) IsReadOnly() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.readOnly
}

// ApplyReplicatedRecord writes a replicated mutation from Leader into local state.
func (e *Engine) ApplyReplicatedRecord(opType byte, key, value []byte) error {
	switch opType {
	case wal.OpPut:
		if len(key) < 8 {
			return nil
		}
		keyUint := binary.LittleEndian.Uint64(key)
		return e.commitReplicated(func() error { return e.stagePut(keyUint, value) })

	case wal.OpDelete:
		if len(key) < 8 {
			return nil
		}
		keyUint := binary.LittleEndian.Uint64(key)
		return e.commitReplicated(func() error { return e.stageDelete(keyUint) })

	case wal.OpBatch:
		batchOps, err := wal.DecodeBatchPayload(value)
		if err != nil {
			return err
		}
		if len(batchOps) == 0 {
			return nil
		}
		return e.commitReplicated(func() error { return e.stageReplicatedBatch(value, batchOps) })

	case wal.OpEpoch:
		return e.commitReplicated(func() error {
			_, err := e.stageEpoch(value)
			return err
		})

	default:
		return nil
	}
}

// stageReplicatedBatch logs a batch received from the leader in this node's
// WAL, exactly as the leader logged it. Logging keeps the batch across a crash
// and keeps this node's LSN in step with the leader's.
func (e *Engine) stageReplicatedBatch(payload []byte, ops []wal.BatchOp) error {
	staged := make([]stagedOp, 0, len(ops))
	for _, op := range ops {
		if len(op.Key) < 8 || op.Type != wal.OpPut && op.Type != wal.OpDelete {
			continue
		}
		staged = append(staged, stagedOp{key: binary.LittleEndian.Uint64(op.Key), value: op.Value, del: op.Type == wal.OpDelete})
	}
	_, err := e.stage(stagedRecord{opType: wal.OpBatch, value: payload, ops: staged})
	return err
}
