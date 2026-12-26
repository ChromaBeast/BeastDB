package api

import (
	"errors"
	"fmt"

	"github.com/ChromaBeast/beastdb/internal/index"
)

// Unique indexes (ADR 0011). Client writes are checked while they are staged,
// before anything is logged. Replicated and replayed records are never refused.

var (
	// ErrUniqueViolation rejects a write that would duplicate an indexed value.
	ErrUniqueViolation = errors.New("indexes: unique index violation")
	// ErrUniqueBuilding rejects an indexed record while a unique index cannot
	// yet tell whether its value is taken.
	ErrUniqueBuilding = errors.New("indexes: unique index is still building; retry")
)

// stageClientPut checks a client's put against the unique indexes and stages it.
// Caller is a commit function (see Engine.commit).
func (e *Engine) stageClientPut(key uint64, value []byte) error {
	ops := [1]stagedOp{{key: key, value: value}}
	if err := e.checkUnique(ops[:]); err != nil {
		return err
	}
	return e.stagePut(key, value)
}

// uniqueTargets returns the unique indexes the next write of this group must
// satisfy, or nil when no op can concern one.
func (e *Engine) uniqueTargets(ops []stagedOp) []*liveIndex {
	// A catalog change staged earlier in the group is not in the registry yet.
	if cat, ok := e.staging.latest[IndexCatalogKey]; ok {
		if cat.del {
			return nil
		}
		if defs, err := decodeIndexCatalog(cat.value); err == nil {
			var out []*liveIndex
			for _, d := range defs {
				if !d.Unique {
					continue
				}
				li := e.idx.byName[d.Name]
				if li == nil || li.def != d {
					path, ok := parseFieldPath(d.Field)
					if !ok {
						continue
					}
					li = &liveIndex{def: d, path: path} // not registered: building
				}
				out = append(out, li)
			}
			return out
		}
	}
	var out []*liveIndex
	var seen [256]bool
	for _, op := range ops {
		p := uint8(op.key >> 56)
		if seen[p] {
			continue
		}
		seen[p] = true
		for _, li := range e.idx.byPrefix[p] {
			if li.def.Unique {
				out = append(out, li)
			}
		}
	}
	return out
}

// checkUnique judges one write (a put or a whole batch) on its final state.
func (e *Engine) checkUnique(ops []stagedOp) error {
	targets := e.uniqueTargets(ops)
	if len(targets) == 0 {
		return nil
	}
	final := make(map[uint64]stagedOp, len(ops)) // the last op on each key wins
	for _, op := range ops {
		final[op.key] = op
	}
	for _, li := range targets {
		state := li.state.Load()
		if state == stateFailed {
			continue
		}
		taken := make(map[index.Bound]uint64) // values this write gives out
		for key, op := range final {
			if op.del || uint8(key>>56) != li.def.Prefix {
				continue
			}
			v, ok := index.ExtractField(op.value, li.path, li.def.Kind)
			if !ok {
				continue
			}
			if state == stateBuilding {
				return fmt.Errorf("%w (index %q)", ErrUniqueBuilding, li.def.Name)
			}
			b := valueBound(v)
			if other, dup := taken[b]; dup {
				return fmt.Errorf("%w: index %q: keys %d and %d would share a value",
					ErrUniqueViolation, li.def.Name, min(key, other), max(key, other))
			}
			taken[b] = key
			if holder, held := e.holder(li, b, final); held {
				return fmt.Errorf("%w: index %q: key %d already holds the value", ErrUniqueViolation, li.def.Name, holder)
			}
		}
	}
	return nil
}

// holder finds a key outside the write being checked that holds value b: in the
// applied index, or among the writes staged earlier in this group.
func (e *Engine) holder(li *liveIndex, b index.Bound, write map[uint64]stagedOp) (uint64, bool) {
	for _, k := range li.vi.Range(b, b) {
		_, rewritten := write[k]
		if _, staged := e.staging.latest[k]; !staged && !rewritten {
			return k, true
		}
	}
	if claims := e.staging.claims[li]; claims != nil {
		for _, k := range claims.Range(b, b) {
			if _, rewritten := write[k]; !rewritten {
				return k, true
			}
		}
	}
	return 0, false
}

func valueBound(v index.FieldValue) index.Bound {
	return index.Bound{Set: true, Int: v.Int, Str: string(v.Str)}
}

// noteStaged records a staged change for the later writes of its group.
func (e *Engine) noteStaged(op stagedOp) {
	e.staging.latest[op.key] = op
	for _, li := range e.idx.byPrefix[op.key>>56] {
		if !li.def.Unique {
			continue
		}
		claims := e.staging.claims[li]
		if claims == nil {
			if e.staging.claims == nil {
				e.staging.claims = make(map[*liveIndex]*index.ValueIndex)
			}
			claims = index.NewValueIndex(li.def.Kind)
			e.staging.claims[li] = claims
		}
		if !op.del {
			if v, ok := index.ExtractField(op.value, li.path, li.def.Kind); ok {
				claims.Set(op.key, v)
				continue
			}
		}
		claims.Remove(op.key)
	}
}

// verifyReplicatedLocked marks a ready unique index failed if a leader's write
// left it with a duplicate. The write itself stays applied. Caller holds e.mu.
func (e *Engine) verifyReplicatedLocked(batch []*writeReq) {
	for _, r := range batch {
		if !r.replicated {
			continue
		}
		for _, rec := range e.staging.records[r.first:r.last] {
			e.verifyOpLocked(rec.one)
			for _, op := range rec.ops {
				e.verifyOpLocked(op)
			}
		}
	}
}

func (e *Engine) verifyOpLocked(op stagedOp) {
	if op.del {
		return
	}
	for _, li := range e.idx.byPrefix[op.key>>56] {
		if !li.def.Unique || li.state.Load() != stateReady {
			continue
		}
		if v, ok := index.ExtractField(op.value, li.path, li.def.Kind); ok {
			b := valueBound(v)
			if keys := li.vi.Range(b, b); len(keys) > 1 {
				li.fail(keys[0], keys[1])
			}
		}
	}
}
