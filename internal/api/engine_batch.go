package api

import (
	"encoding/binary"
	"errors"

	"github.com/ChromaBeast/beastdb/internal/wal"
)

var (
	// ErrEmptyBatchWrite indicates an attempt to execute an empty batch.
	ErrEmptyBatchWrite = errors.New("engine: batch write contains zero operations")
)

// BatchOpType specifies whether the batch operation is an insertion or deletion.
type BatchOpType byte

const (
	BatchOpPut    BatchOpType = 1
	BatchOpDelete BatchOpType = 2
)

// BatchOperation describes an individual mutation in an atomic batch.
type BatchOperation struct {
	Type  BatchOpType
	Key   uint64
	Value []byte
}

// BatchWrite executes an atomic batch of put/delete operations.
// All operations are logged in a single WAL record with a single CRC32 checksum, ensuring
// that all operations commit together or none do.
func (e *Engine) BatchWrite(ops []BatchOperation) error {
	return e.BatchWriteIf(ops, nil)
}

// BatchWriteIf is BatchWrite gated by preconditions: every condition is evaluated
// in commit order before any operation is logged, so either all conditions hold
// and the whole batch commits, or ErrConditionFailed is returned and nothing is
// written.
func (e *Engine) BatchWriteIf(ops []BatchOperation, conds []KeyCondition) error {
	if e.IsReadOnly() {
		return ErrReadOnlyReplica
	}
	if len(ops) == 0 {
		return ErrEmptyBatchWrite
	}
	if err := checkValueSizes(ops); err != nil {
		return err
	}

	return e.commit(func() error { return e.stageBatch(ops, conds) })
}

// stageBatch checks conds and stages ops as one WAL record.
func (e *Engine) stageBatch(ops []BatchOperation, conds []KeyCondition) error {
	for _, c := range conds {
		if err := e.checkCondition(c.Key, c.Cond); err != nil {
			return err
		}
	}
	walOps := make([]wal.BatchOp, len(ops))
	staged := make([]stagedOp, len(ops))
	for i, op := range ops {
		k := make([]byte, 8)
		binary.LittleEndian.PutUint64(k, op.Key)
		walOps[i] = wal.BatchOp{Type: wal.OpDelete, Key: k, Value: op.Value}
		staged[i] = stagedOp{key: op.Key, value: op.Value, del: op.Type != BatchOpPut}
		if op.Type == BatchOpPut {
			walOps[i].Type = wal.OpPut
		}
	}
	if err := e.checkUnique(staged); err != nil {
		return err
	}
	payload, err := wal.EncodeBatchPayload(walOps)
	if err != nil {
		return err
	}
	_, err = e.stage(stagedRecord{opType: wal.OpBatch, value: payload, ops: staged})
	return err
}
