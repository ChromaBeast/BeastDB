package api

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/storage"
	"github.com/ChromaBeast/beastdb/internal/wal"
)

// benchWriteEngine opens an engine without per-commit fsync, so that the write
// path's own cost is not hidden behind the disk.
func benchWriteEngine(b *testing.B) *Engine {
	b.Helper()
	dir := b.TempDir()
	dbPath := filepath.Join(dir, "bench.bin")
	disk, err := storage.OpenDiskManager(dbPath)
	if err != nil {
		b.Fatal(err)
	}
	e, err := openEngine(disk, dbPath, filepath.Join(dir, "bench.wal"), 256, false, Options{})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = e.Close() })
	return e
}

// BenchmarkWriteNoWatcher is the cost of a write when nobody watches.
func BenchmarkWriteNoWatcher(b *testing.B) {
	e := benchWriteEngine(b)
	payload := []byte(`{"name":"benchmark-record","val":12345}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := e.Put(uint64(i%1000+1), payload); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkWriteWithWatcher is the same write with one watcher keeping up.
func BenchmarkWriteWithWatcher(b *testing.B) {
	e := benchWriteEngine(b)
	w, err := e.Watch(0, 0)
	if err != nil {
		b.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			if _, err := w.Next(context.Background()); err != nil {
				// An overflow would leave the rest of the run unwatched.
				if errors.Is(err, ErrWatchOverflow) {
					b.Error(err)
				}
				return
			}
		}
	}()
	payload := []byte(`{"name":"benchmark-record","val":12345}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := e.Put(uint64(i%1000+1), payload); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	w.Close()
	<-done
}

// TestPublishWithNoWatcherDoesNotAllocate pins the cost the change feed adds to
// the write path when nobody watches, including after a watcher has left.
func TestPublishWithNoWatcherDoesNotAllocate(t *testing.T) {
	e, _, _ := stageEngine(t)
	defer e.Close()
	records := []stagedRecord{{opType: wal.OpPut, one: stagedOp{key: 1, value: []byte("v")}}}
	check := func() {
		t.Helper()
		if n := testing.AllocsPerRun(100, func() { e.publish(records) }); n != 0 {
			t.Fatalf("publish with no watcher allocates %v times", n)
		}
	}
	check()
	w, err := e.Watch(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	check()
}
