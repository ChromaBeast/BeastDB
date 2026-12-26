package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/ChromaBeast/beastdb/internal/wal"
)

// The change feed (ADR 0010). The committer publishes each applied record to
// the subscribed watchers while it still holds commitMu, so events are in LSN
// order and a subscription, which takes commitMu too, falls between two commit
// groups. Publishing never waits: a watcher whose buffer is full is dropped.

// ErrWatchOverflow ends a watcher that fell further behind than its buffer.
var ErrWatchOverflow = errors.New("engine: watcher fell behind and lost events")

// Per-watcher buffer limits. The byte limit must exceed one full batch.
const (
	watchMaxEvents = 1024
	watchMaxBytes  = 64 << 20
	// watchChangeOverhead approximates the memory of a Change besides its value.
	watchChangeOverhead = 48
)

// Change is one key change of a committed record. Value is nil for a delete.
type Change struct {
	Key    uint64
	Value  []byte
	Delete bool
}

// ChangeSet is the part of one committed record that lies in a watched range.
// It may be shared between watchers and must not be modified.
type ChangeSet struct {
	LSN     uint64
	Changes []Change
	size    int64
}

// Watcher receives the changes of one key range.
type Watcher struct {
	hub        *watchHub
	start, end uint64 // inclusive
	lsn        uint64
	ch         chan *ChangeSet
	queued     atomic.Int64 // bytes in ch
	lost       atomic.Bool  // overflowed; what is left in ch has a gap
	err        error        // why ch was closed; set before closing it
}

type watchHub struct {
	mu       sync.Mutex
	watchers map[*Watcher]struct{}
	count    atomic.Int32 // len(watchers), read by the write path without mu
	closed   bool
	// Buffer limits; zero means the default.
	maxEvents int
	maxBytes  int64
}

// Watch subscribes to changes of keys in [start, end]; end 0 means no upper
// bound. The watcher gets every change that is applied after LSN(). Keys in the
// reserved system partition are never reported. The caller must Close it.
func (e *Engine) Watch(start, end uint64) (*Watcher, error) {
	if end == 0 {
		end = ^uint64(0)
	}
	// Between groups the log and memory agree, so CurrentLSN is the applied LSN.
	e.commitMu.Lock()
	defer e.commitMu.Unlock()
	e.mu.RLock()
	failed := e.failed
	e.mu.RUnlock()
	if failed != nil {
		return nil, failed
	}

	h := &e.watch
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrEngineClosed
	}
	events := h.maxEvents
	if events == 0 {
		events = watchMaxEvents
	}
	w := &Watcher{hub: h, start: start, end: end, lsn: e.wal.CurrentLSN(), ch: make(chan *ChangeSet, events)}
	if h.watchers == nil {
		h.watchers = make(map[*Watcher]struct{})
	}
	h.watchers[w] = struct{}{}
	h.count.Store(int32(len(h.watchers)))
	return w, nil
}

// LSN is the applied LSN at the moment of subscription.
func (w *Watcher) LSN() uint64 { return w.lsn }

// Next blocks until the next change set, ctx ends, or the watcher is ended:
// ErrWatchOverflow if it fell behind, ErrEngineClosed if closed.
func (w *Watcher) Next(ctx context.Context) (*ChangeSet, error) {
	if w.lost.Load() {
		return nil, ErrWatchOverflow
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case set, ok := <-w.ch:
		// lost is set before the publisher starts draining ch, so a set that
		// follows a drained one is never handed out.
		if w.lost.Load() {
			return nil, ErrWatchOverflow
		}
		if !ok {
			return nil, w.err
		}
		// The publisher may still count this set for an instant, so the byte
		// limit errs towards dropping a watcher that is already at it.
		w.queued.Add(-set.size)
		return set, nil
	}
}

// Close unsubscribes and releases the buffer. It is safe to call twice.
func (w *Watcher) Close() {
	h := w.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(w, ErrEngineClosed)
}

// dropLocked removes w, discards its buffer and closes its channel.
func (h *watchHub) dropLocked(w *Watcher, reason error) {
	if _, ok := h.watchers[w]; !ok {
		return
	}
	delete(h.watchers, w)
	h.count.Store(int32(len(h.watchers)))
	w.err = reason
	for len(w.ch) > 0 {
		select {
		case <-w.ch:
		default:
		}
	}
	close(w.ch)
}

func (h *watchHub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for w := range h.watchers {
		h.dropLocked(w, ErrEngineClosed)
	}
}

// publish hands applied records to the watchers. Caller holds commitMu and not
// mu. With no watcher it costs one atomic load.
func (e *Engine) publish(records []stagedRecord) {
	if e.watch.count.Load() == 0 {
		return
	}
	h := &e.watch
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range records {
		h.publishLocked(&records[i])
	}
}

func (h *watchHub) publishLocked(rec *stagedRecord) {
	var ops []stagedOp
	switch rec.opType {
	case wal.OpPut, wal.OpDelete:
		ops = []stagedOp{rec.one}
	case wal.OpBatch:
		ops = rec.ops
	default:
		return // no data changes
	}
	var shared []Change // copy of every visible change, made on first match
	for w := range h.watchers {
		matched := 0
		for _, op := range ops {
			if w.wants(op.key) {
				matched++
			}
		}
		if matched == 0 {
			continue
		}
		if shared == nil {
			shared = copyChanges(ops)
		}
		set := &ChangeSet{LSN: rec.lsn, Changes: shared}
		if matched != len(shared) {
			set.Changes = make([]Change, 0, matched)
			for _, c := range shared {
				if w.wants(c.Key) {
					set.Changes = append(set.Changes, c)
				}
			}
		}
		for _, c := range set.Changes {
			set.size += int64(len(c.Value)) + watchChangeOverhead
		}
		h.sendLocked(w, set)
	}
}

func (h *watchHub) sendLocked(w *Watcher, set *ChangeSet) {
	limit := h.maxBytes
	if limit == 0 {
		limit = watchMaxBytes
	}
	if w.queued.Load()+set.size <= limit {
		w.queued.Add(set.size)
		select {
		case w.ch <- set:
			return
		default:
		}
	}
	w.lost.Store(true)
	h.dropLocked(w, ErrWatchOverflow)
}

func (w *Watcher) wants(key uint64) bool {
	return key >= w.start && key <= w.end && !IsSystemKey(key)
}

// copyChanges copies the changes outside the system partition. Values are
// copied because they belong to the writer, who may reuse them once the write
// returns.
func copyChanges(ops []stagedOp) []Change {
	out := make([]Change, 0, len(ops))
	for _, op := range ops {
		if IsSystemKey(op.key) {
			continue
		}
		c := Change{Key: op.key, Delete: op.del}
		if !op.del {
			c.Value = append([]byte{}, op.value...)
		}
		out = append(out, c)
	}
	return out
}
