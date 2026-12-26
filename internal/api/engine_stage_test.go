package api

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func stageEngine(t *testing.T) (*Engine, string, string) {
	t.Helper()
	dir := t.TempDir()
	db, wal := filepath.Join(dir, "s.bin"), filepath.Join(dir, "s.wal")
	e, err := NewEngine(db, wal, 64)
	if err != nil {
		t.Fatal(err)
	}
	return e, db, wal
}

func readString(t *testing.T, e *Engine, key uint64) string {
	t.Helper()
	v, ok, err := e.Get(key)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return "<none>"
	}
	return string(v)
}

// While a group is between its log append and its apply, reads are served and
// show the state before the group; a checkpoint, a snapshot and SetReadOnly
// wait, because the log is ahead of memory.
func TestReadsProceedAndCheckpointsWaitWhileGroupIsInFlight(t *testing.T) {
	e, db, walPath := stageEngine(t)
	if err := e.Put(1, []byte("old")); err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	e.syncHook = func() { close(reached); <-release }
	wrote := make(chan error, 1)
	go func() { wrote <- e.Put(1, []byte("new")) }()
	<-reached
	e.syncHook = nil // commitMu is held, so no other group reads it

	read := make(chan string, 1)
	go func() {
		v, _, _ := e.Get(1)
		read <- string(v)
	}()
	select {
	case v := <-read:
		if v != "old" {
			t.Fatalf("read %q before the write was applied", v)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a read waited for a write in flight")
	}

	waiting := map[string]chan error{}
	snapDir := t.TempDir()
	for name, fn := range map[string]func() error{
		"checkpoint":  e.Checkpoint,
		"snapshot":    func() error { _, err := e.CreateSnapshot(snapDir); return err },
		"SetReadOnly": func() error { e.SetReadOnly(true); return nil },
	} {
		done := make(chan error, 1)
		waiting[name] = done
		go func() { done <- fn() }()
	}
	time.Sleep(50 * time.Millisecond)
	for name, done := range waiting {
		select {
		case <-done:
			t.Fatalf("%s ran while the log was ahead of memory", name)
		default:
		}
	}
	close(release)
	if err := <-wrote; err != nil {
		t.Fatal(err)
	}
	for name, done := range waiting {
		if err := <-done; err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if v := readString(t, e, 1); v != "new" {
		t.Fatalf("got %q", v)
	}

	// Crash without a clean close: the write must survive the checkpoint.
	e.stopCommitter()
	_ = e.wal.Close()
	_ = e.disk.Close()
	r, err := NewEngine(db, walPath, 64)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if v := readString(t, r, 1); v != "new" {
		t.Fatalf("after crash got %q", v)
	}
}

// Conditions see the earlier writes of their own group, as if each write had
// been applied before the next one was checked.
func TestConditionsSeeEarlierWritesOfTheirGroup(t *testing.T) {
	e, _, _ := stageEngine(t)
	defer e.Close()
	if err := e.Put(1, []byte("a")); err != nil {
		t.Fatal(err)
	}
	equals := func(s string) Condition { return Condition{Kind: CondValueEquals, Value: []byte(s)} }
	put := func(k uint64, v string, c Condition) func() error {
		return func() error {
			if err := e.checkCondition(k, c); err != nil {
				return err
			}
			return e.stagePut(k, []byte(v))
		}
	}
	steps := []struct {
		run  func() error
		want error
	}{
		{put(1, "b", equals("a")), nil},
		{put(1, "c", equals("a")), ErrConditionFailed}, // already replaced by "b"
		{put(1, "d", equals("b")), nil},
		{func() error { return e.stageDelete(1) }, nil},
		{put(1, "e", Condition{Kind: CondPresent}), ErrConditionFailed},
		{put(1, "f", Condition{Kind: CondAbsent}), nil},
		{func() error {
			return e.stageBatch([]BatchOperation{{Type: BatchOpDelete, Key: 1}, {Type: BatchOpPut, Key: 2, Value: []byte("x")}},
				[]KeyCondition{{Key: 1, Cond: equals("f")}})
		}, nil},
		{put(2, "y", equals("x")), nil},
		{put(1, "g", Condition{Kind: CondAbsent}), nil},
	}
	var batch []*writeReq
	for _, s := range steps {
		batch = append(batch, &writeReq{run: s.run, done: make(chan struct{})})
	}
	e.runBatch(batch)
	for i, s := range steps {
		if !errors.Is(batch[i].err, s.want) || s.want == nil && batch[i].err != nil {
			t.Errorf("step %d: got %v, want %v", i, batch[i].err, s.want)
		}
	}
	if a, b := readString(t, e, 1), readString(t, e, 2); a != "g" || b != "y" {
		t.Fatalf("got %q and %q", a, b)
	}
}

// A failed fsync halts the engine, and readers never see the write that was
// not made durable.
func TestFailedSyncShowsNothing(t *testing.T) {
	e, _, _ := stageEngine(t)
	defer e.Close()
	if err := e.Put(1, []byte("old")); err != nil {
		t.Fatal(err)
	}
	r := &writeReq{run: func() error { return e.stagePut(1, []byte("new")) }}
	e.commitMu.Lock()
	e.stageGroup([]*writeReq{r})
	e.applyGroup([]*writeReq{r}, errors.New("disk failed"))
	e.staging = stageState{}
	e.commitMu.Unlock()
	if r.err == nil {
		t.Fatal("write acknowledged after a failed fsync")
	}
	if v := readString(t, e, 1); v != "old" {
		t.Fatalf("read %q", v)
	}
	if err := e.Put(2, []byte("x")); err == nil {
		t.Fatal("a halted engine accepted a write")
	}
}

// Counters bumped by compare-and-swap from many goroutines lose no update.
func TestCompareAndSwapCountersUnderReaders(t *testing.T) {
	e, _, _ := stageEngine(t)
	defer e.Close()
	if err := e.Put(1, []byte{0}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				for {
					cur, _, err := e.Get(1)
					if err != nil {
						t.Error(err)
						return
					}
					err = e.PutIf(1, []byte{cur[0] + 1}, Condition{Kind: CondValueEquals, Value: cur})
					if err == nil {
						break
					}
					if !errors.Is(err, ErrConditionFailed) {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if v := readString(t, e, 1); v[0] != 160 {
		t.Fatalf("counter is %d, want 160", v[0])
	}
}
