package client

import (
	"context"
	"errors"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
)

// Condition is a precondition the server checks atomically with a write.
// Create one with IfAbsent, IfPresent or IfValueEquals.
type Condition struct {
	kind  beastv1.ConditionKind
	value []byte
}

// IfAbsent requires that the key does not exist.
func IfAbsent() Condition { return Condition{kind: beastv1.ConditionKind_CONDITION_KIND_ABSENT} }

// IfPresent requires that the key exists.
func IfPresent() Condition { return Condition{kind: beastv1.ConditionKind_CONDITION_KIND_PRESENT} }

// IfValueEquals requires that the key exists with exactly this value.
func IfValueEquals(value []byte) Condition {
	return Condition{kind: beastv1.ConditionKind_CONDITION_KIND_VALUE_EQUALS, value: value}
}

var errNoCondition = errors.New("beastdb: empty Condition; use IfAbsent, IfPresent or IfValueEquals")

func (c Condition) proto() (*beastv1.Condition, error) {
	if c.kind == beastv1.ConditionKind_CONDITION_KIND_NONE {
		return nil, errNoCondition
	}
	return &beastv1.Condition{Kind: c.kind, Value: c.value}, nil
}

// Put stores value at key, replacing any existing value.
func (c *Client) Put(ctx context.Context, key uint64, value []byte) error {
	return c.put(ctx, &beastv1.PutRequest{Key: key, Value: value})
}

// PutIf is Put guarded by cond. It returns ErrPreconditionFailed if cond does
// not hold.
func (c *Client) PutIf(ctx context.Context, key uint64, value []byte, cond Condition) error {
	pc, err := cond.proto()
	if err != nil {
		return err
	}
	return c.put(ctx, &beastv1.PutRequest{Key: key, Value: value, Condition: pc})
}

func (c *Client) put(ctx context.Context, req *beastv1.PutRequest) error {
	if _, err := c.rpc.Put(ctx, req); err != nil {
		return wrap(ctx, "put", err)
	}
	return nil
}

// Delete removes key. Deleting a missing key succeeds; use DeleteIf with
// IfPresent to detect that.
func (c *Client) Delete(ctx context.Context, key uint64) error {
	return c.delete(ctx, &beastv1.DeleteRequest{Key: key})
}

// DeleteIf is Delete guarded by cond.
func (c *Client) DeleteIf(ctx context.Context, key uint64, cond Condition) error {
	pc, err := cond.proto()
	if err != nil {
		return err
	}
	return c.delete(ctx, &beastv1.DeleteRequest{Key: key, Condition: pc})
}

func (c *Client) delete(ctx context.Context, req *beastv1.DeleteRequest) error {
	if _, err := c.rpc.Delete(ctx, req); err != nil {
		return wrap(ctx, "delete", err)
	}
	return nil
}

// Op is one operation of a Batch: PutOp, DeleteOp or Require.
type Op struct {
	op      *beastv1.BatchOperation
	require bool
	key     uint64
	cond    Condition
}

// PutOp stores value at key as part of a batch.
func PutOp(key uint64, value []byte) Op {
	return Op{op: &beastv1.BatchOperation{OpType: beastv1.BatchOpType_BATCH_OP_TYPE_PUT, Key: key, Value: value}}
}

// DeleteOp removes key as part of a batch.
func DeleteOp(key uint64) Op {
	return Op{op: &beastv1.BatchOperation{OpType: beastv1.BatchOpType_BATCH_OP_TYPE_DELETE, Key: key}}
}

// Require makes a batch conditional on the state of key, which need not be
// one the batch writes.
func Require(key uint64, cond Condition) Op { return Op{require: true, key: key, cond: cond} }

// Batch applies every write atomically. Conditions added with Require are all
// checked before anything is applied; if one fails, nothing is written and the
// error matches ErrPreconditionFailed. At least one write is needed.
func (c *Client) Batch(ctx context.Context, ops ...Op) error {
	req := &beastv1.BatchWriteRequest{}
	for _, o := range ops {
		switch {
		case o.require:
			pc, err := o.cond.proto()
			if err != nil {
				return err
			}
			req.Conditions = append(req.Conditions, &beastv1.KeyCondition{Key: o.key, Condition: pc})
		case o.op != nil:
			req.Operations = append(req.Operations, o.op)
		default:
			return errors.New("beastdb: batch: empty Op; use PutOp, DeleteOp or Require")
		}
	}
	if _, err := c.rpc.BatchWrite(ctx, req); err != nil {
		return wrap(ctx, "batch", err)
	}
	return nil
}
