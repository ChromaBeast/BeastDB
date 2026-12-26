package api

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Fencing depends on this: under concurrent writers, once SetReadOnly(true)
// returns, the log stops growing. A write still queued then may be refused, but
// an acknowledged write survives a crash and a refused one leaves no trace.
func TestSetReadOnlyFencesConcurrentWriters(t *testing.T) {
	const writers, rounds = 12, 25
	e, db, walPath := stageEngine(t)

	writes := []func(uint64) error{
		func(k uint64) error { return e.Put(k, []byte("v")) },
		func(k uint64) error { return e.PutIfAbsent(k, []byte("v")) },
		func(k uint64) error {
			return e.BatchWrite([]BatchOperation{{Type: BatchOpPut, Key: k, Value: []byte("v")}})
		},
	}
	var (
		wg             sync.WaitGroup
		stop           atomic.Bool
		ackCount       atomic.Int64
		refusedCount   atomic.Int64
		acked, refused [writers][]uint64
	)
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load(); i++ {
				key := uint64(w)<<32 | uint64(i)
				switch err := writes[w%len(writes)](key); {
				case err == nil:
					acked[w] = append(acked[w], key)
					ackCount.Add(1)
				case errors.Is(err, ErrReadOnlyReplica):
					refused[w] = append(refused[w], key)
					refusedCount.Add(1)
					time.Sleep(time.Millisecond)
				default:
					t.Errorf("write %d: %v", key, err)
					return
				}
			}
		}()
	}
	defer func() { stop.Store(true); wg.Wait() }()

	for round := range rounds {
		// Let writes flow, so that some are in flight and queued.
		for target := ackCount.Load() + writers; ackCount.Load() < target && !t.Failed(); {
			time.Sleep(100 * time.Microsecond)
		}
		e.SetReadOnly(true)
		fenced := e.CurrentLSN()
		// Keep the fence up until every writer could have been refused, so the
		// queue has drained and later writes have been tried against it.
		deadline := time.Now().Add(10 * time.Second)
		for target := refusedCount.Load() + writers; refusedCount.Load() < target && !t.Failed(); {
			if time.Now().After(deadline) {
				t.Fatalf("round %d: no refused writes while read-only", round)
			}
			time.Sleep(100 * time.Microsecond)
		}
		if got := e.CurrentLSN(); got != fenced {
			t.Fatalf("round %d: WAL grew from LSN %d to %d after SetReadOnly(true) returned", round, fenced, got)
		}
		e.SetReadOnly(false)
	}
	stop.Store(true)
	wg.Wait()

	// Crash without a clean close, then recover from the log.
	e.stopCommitter()
	_ = e.wal.Close()
	_ = e.disk.Close()
	r, err := NewEngine(db, walPath, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for w := range writers {
		for _, key := range acked[w] {
			if v := readString(t, r, key); v != "v" {
				t.Fatalf("acknowledged write %d lost: %q", key, v)
			}
		}
		for _, key := range refused[w] {
			if v := readString(t, r, key); v != "<none>" {
				t.Fatalf("refused write %d was logged: %q", key, v)
			}
		}
	}
}
