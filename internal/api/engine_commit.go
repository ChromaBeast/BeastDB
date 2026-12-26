package api

import (
	"errors"
	"sync"
)

// ErrEngineClosed is returned for writes submitted after Close.
var ErrEngineClosed = errors.New("engine: closed")

type writeReq struct {
	run  func() error // checks conditions and stages WAL records (no fsync, no apply)
	err  error
	done chan struct{}
	// The records this write staged: staging.records[first:last].
	first, last int
	// replicated marks a write applied from a leader's WAL; only client writes
	// are refused on a read-only engine.
	replicated bool
}

// committer is the group-commit queue. Writers enqueue a request; whichever
// writer finds no commit in progress becomes the leader and runs the queued
// group itself, on its own goroutine. This avoids a cross-goroutine wake-up
// for an uncontended write, which costs up to a timer tick on Windows. If more
// writers queued while the leader was busy, the leader hands the remaining work
// to a drain goroutine and returns to its caller.
//
// A group goes through three steps (ADR 0008):
//
//  1. Stage: under a read lock, check each write's conditions and append its
//     record to the WAL without fsync. Nothing in memory changes.
//  2. Sync: ONE fsync for the whole group, with no engine lock held, so
//     readers carry on during the slow part.
//  3. Apply: under the exclusive lock, change the pages and indexes and notify
//     the replication observer in LSN order. Then, with that lock released,
//     publish the changes to watchers (watch.go) and acknowledge the writers.
//
// Readers and the observer never see a write before it is durable, because
// memory changes only after the fsync. Between steps 1 and 3 the log is ahead
// of memory; commitMu is held for the whole group so that nothing that relates
// the two (a checkpoint, a snapshot, SetReadOnly) can run in that window.
// Only one group runs at a time, so queue order is LSN order.
type committer struct {
	mu      sync.Mutex
	queue   []*writeReq
	running bool // a leader or drain goroutine owns the queue
	closed  bool
	idle    *sync.Cond // signalled (on mu) when running becomes false
}

// commit runs fn through the group-commit pipeline and returns once its WAL
// record (if it wrote one) is durable and applied. fn runs with e.mu held for
// reading. It must not change engine state itself: it stages records through
// e.stage, and reads keys it depends on through e.stagedOrStored.
func (e *Engine) commit(fn func() error) error { return e.submit(fn, false) }

// commitReplicated is commit for writes replayed from a leader, which must
// still apply while the engine is read-only.
func (e *Engine) commitReplicated(fn func() error) error { return e.submit(fn, true) }

func (e *Engine) submit(fn func() error, replicated bool) error {
	c := &e.cq
	req := &writeReq{run: fn, done: make(chan struct{}), replicated: replicated}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrEngineClosed
	}
	c.queue = append(c.queue, req)
	lead := !c.running
	if lead {
		c.running = true
	}
	c.mu.Unlock()

	if lead {
		e.lead()
	}
	<-req.done
	return req.err
}

// takeBatch removes and returns the queued writes. When the queue is empty it
// clears running (releasing leadership) and returns nil.
func (c *committer) takeBatch() []*writeReq {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch := c.queue
	c.queue = nil
	if len(batch) == 0 {
		c.running = false
		if c.idle != nil {
			c.idle.Broadcast()
		}
	}
	return batch
}

// lead runs one group (which includes the leader's own request) on the
// caller's goroutine. If more writers arrived meanwhile, a drain goroutine
// keeps serving them so the leader's caller is not delayed.
func (e *Engine) lead() {
	c := &e.cq
	e.runBatch(c.takeBatch())
	c.mu.Lock()
	more := len(c.queue) > 0
	if !more {
		c.running = false
		if c.idle != nil {
			c.idle.Broadcast()
		}
	}
	c.mu.Unlock()
	if more {
		go e.drain()
	}
}

// drain serves queued writes until the queue is empty, then releases leadership.
func (e *Engine) drain() {
	c := &e.cq
	for {
		batch := c.takeBatch()
		if len(batch) == 0 {
			return
		}
		e.runBatch(batch)
	}
}

// stopCommitter rejects new writes and waits for in-flight ones to finish.
func (e *Engine) stopCommitter() {
	c := &e.cq
	c.mu.Lock()
	c.closed = true
	if c.idle == nil {
		c.idle = sync.NewCond(&c.mu)
	}
	for c.running {
		c.idle.Wait()
	}
	c.mu.Unlock()
}

func (e *Engine) runBatch(batch []*writeReq) {
	e.commitMu.Lock()
	e.stageGroup(batch)
	if len(e.staging.records) > 0 || e.staging.err != nil {
		var syncErr error
		if len(e.staging.records) > 0 {
			syncErr = e.wal.SyncIfEnabled()
		}
		if e.syncHook != nil {
			e.syncHook()
		}
		applied := e.applyGroup(batch, syncErr)
		e.publish(e.staging.records[:applied])
	}
	clear(e.staging.records) // do not pin the written values
	e.staging = stageState{records: e.staging.records[:0]}
	e.commitMu.Unlock()

	for _, r := range batch {
		close(r.done)
	}
}

// stageGroup runs every write's checks and appends its records to the WAL.
// Caller holds commitMu.
func (e *Engine) stageGroup(batch []*writeReq) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if len(batch) > 1 {
		e.staging.latest = make(map[uint64]stagedOp, len(batch))
	}
	for _, r := range batch {
		r.first = len(e.staging.records)
		switch {
		// Checked under commitMu so a client write can never land after
		// SetReadOnly(true) returns: this is what makes fencing exact.
		case e.readOnly && !r.replicated:
			r.err = ErrReadOnlyReplica
		case e.failed != nil:
			r.err = e.failed
		case e.staging.err != nil:
			r.err = haltError(e.staging.err)
		default:
			r.err = r.run()
			if e.staging.err != nil {
				r.err = haltError(e.staging.err)
			}
		}
		r.last = len(e.staging.records)
	}
}

// applyGroup applies the staged records once they are durable, and returns how
// many of them (from the start, in LSN order) were applied. Caller holds
// commitMu.
func (e *Engine) applyGroup(batch []*writeReq, syncErr error) (applied int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if syncErr != nil {
		// The records may or may not be on disk: fail-stop. Nothing in this
		// group is applied, acknowledged or replicated.
		_ = e.halt(syncErr)
	}
	for _, r := range batch {
		for i := r.first; i < r.last; i++ {
			if e.failed == nil {
				if err := e.applyStaged(&e.staging.records[i]); err != nil {
					_ = e.halt(err)
				} else {
					applied++
				}
			}
			if e.failed != nil {
				r.err = e.failed
				break
			}
		}
	}
	if e.staging.err != nil {
		_ = e.halt(e.staging.err)
	}
	e.verifyReplicatedLocked(batch)
	return applied
}
