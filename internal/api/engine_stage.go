package api

import (
	"encoding/binary"
	"errors"

	"github.com/ChromaBeast/beastdb/internal/index"
	"github.com/ChromaBeast/beastdb/internal/wal"
)

// stagedOp is one key change of a staged record.
type stagedOp struct {
	key   uint64
	value []byte
	del   bool
}

// stagedRecord is a WAL record that has been appended but not applied. key and
// value are the record's own fields, as replicas receive them.
type stagedRecord struct {
	lsn        uint64
	opType     byte
	key, value []byte
	one        stagedOp   // the change of an OpPut or OpDelete
	ops        []stagedOp // the changes of an OpBatch
}

// stageState belongs to the commit group in progress. Guarded by Engine.commitMu.
type stageState struct {
	records []stagedRecord
	// latest holds the newest staged change per key, so that a condition sees
	// the earlier writes of its own group. It is nil for a group of one, where
	// there is nothing earlier to see.
	latest map[uint64]stagedOp
	// claims indexes the staged values of each unique index, kept with latest.
	claims map[*liveIndex]*index.ValueIndex
	err    error // a failed append; the engine halts once the group is applied
}

// stage appends rec to the WAL and queues it to be applied after the group's
// fsync. Caller holds commitMu and at least a read lock on e.mu.
func (e *Engine) stage(rec stagedRecord) (uint64, error) {
	lsn, err := e.wal.Append(rec.opType, rec.key, rec.value)
	if err != nil {
		e.staging.err = err
		return 0, err
	}
	rec.lsn = lsn
	e.staging.records = append(e.staging.records, rec)
	if e.staging.latest != nil {
		switch rec.opType {
		case wal.OpPut, wal.OpDelete:
			e.noteStaged(rec.one)
		case wal.OpBatch:
			for _, op := range rec.ops {
				e.noteStaged(op)
			}
		}
	}
	return lsn, nil
}

func (e *Engine) stagePut(key uint64, value []byte) error {
	k := make([]byte, 8)
	binary.LittleEndian.PutUint64(k, key)
	_, err := e.stage(stagedRecord{opType: wal.OpPut, key: k, value: value, one: stagedOp{key: key, value: value}})
	return err
}

func (e *Engine) stageDelete(key uint64) error {
	k := make([]byte, 8)
	binary.LittleEndian.PutUint64(k, key)
	_, err := e.stage(stagedRecord{opType: wal.OpDelete, key: k, one: stagedOp{key: key, del: true}})
	return err
}

// stagedOrStored returns key's value as the next write of this group must see
// it. The value is read only when needValue is set.
func (e *Engine) stagedOrStored(key uint64, needValue bool) (value []byte, found bool, err error) {
	if op, ok := e.staging.latest[key]; ok {
		return op.value, !op.del, nil
	}
	rid, err := e.tree.Find(key)
	if errors.Is(err, index.ErrKeyNotFound) {
		return nil, false, nil
	}
	if err != nil || !needValue {
		return nil, err == nil, err
	}
	value, err = e.readValue(rid)
	return value, err == nil, err
}

// applyStaged brings memory up to date with a durable record and queues its
// commit event. Caller holds commitMu and e.mu exclusively. On error the
// engine must halt: the record is in the log but memory may be half changed.
func (e *Engine) applyStaged(rec *stagedRecord) error {
	switch rec.opType {
	case wal.OpPut, wal.OpDelete:
		if err := e.applyOp(rec.one); err != nil {
			return err
		}
	case wal.OpBatch:
		for _, op := range rec.ops {
			if err := e.applyOp(op); err != nil {
				return err
			}
		}
	}
	e.notifyCommit(rec.lsn, rec.opType, rec.key, rec.value)
	return nil
}

func (e *Engine) applyOp(op stagedOp) error {
	if op.del {
		if err := e.applyDeleteInMemory(op.key); err != nil {
			return err
		}
		e.unindexValueLocked(op.key)
		return nil
	}
	if err := e.applyPutInMemory(op.key, op.value); err != nil {
		return err
	}
	e.indexValueLocked(op.key, op.value)
	return nil
}
