package api

import (
	"bytes"
	"errors"
)

// ErrConditionFailed indicates a write precondition did not hold; nothing was written.
var ErrConditionFailed = errors.New("write precondition failed")

// ConditionKind selects the check applied to a key before a conditional write.
type ConditionKind byte

const (
	// CondNone applies no check.
	CondNone ConditionKind = iota
	// CondAbsent requires the key to not exist.
	CondAbsent
	// CondPresent requires the key to exist.
	CondPresent
	// CondValueEquals requires the key to exist with exactly the given value.
	CondValueEquals
)

// Condition is a precondition on the current state of a key.
type Condition struct {
	Kind  ConditionKind
	Value []byte
}

// KeyCondition binds a Condition to a key, for use with BatchWriteIf.
type KeyCondition struct {
	Key  uint64
	Cond Condition
}

// checkCondition evaluates cond against the record as the next write of this
// commit group sees it. Caller is a commit function (see Engine.commit).
func (e *Engine) checkCondition(key uint64, cond Condition) error {
	if cond.Kind == CondNone {
		return nil
	}
	if cond.Kind > CondValueEquals {
		return errors.New("engine: unknown condition kind")
	}
	value, found, err := e.stagedOrStored(key, cond.Kind == CondValueEquals)
	if err != nil {
		return err
	}
	if found == (cond.Kind == CondAbsent) || cond.Kind == CondValueEquals && !bytes.Equal(value, cond.Value) {
		return ErrConditionFailed
	}
	return nil
}

// PutIf writes value only if cond holds for key, atomically with the check.
func (e *Engine) PutIf(key uint64, value []byte, cond Condition) error {
	if e.IsReadOnly() {
		return ErrReadOnlyReplica
	}
	if len(value) > MaxValueSize {
		return ErrRecordTooLarge
	}
	return e.commit(func() error {
		if err := e.checkCondition(key, cond); err != nil {
			return err
		}
		return e.stageClientPut(key, value)
	})
}

// DeleteIf removes key only if cond holds, atomically with the check.
func (e *Engine) DeleteIf(key uint64, cond Condition) error {
	if e.IsReadOnly() {
		return ErrReadOnlyReplica
	}
	return e.commit(func() error {
		if err := e.checkCondition(key, cond); err != nil {
			return err
		}
		return e.stageDelete(key)
	})
}
