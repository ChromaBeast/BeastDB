package api

import (
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkReadDuringWrites measures point reads while writers keep a commit
// group in flight, and reports the read latency percentiles.
func BenchmarkReadDuringWrites(b *testing.B) {
	dir := b.TempDir()
	e, err := NewEngine(filepath.Join(dir, "b.bin"), filepath.Join(dir, "b.wal"), 1024)
	if err != nil {
		b.Fatal(err)
	}
	defer e.Close()
	payload := []byte(`{"name":"benchmark-record","val":12345}`)
	for k := uint64(1); k <= 100; k++ {
		if err := e.Put(k, payload); err != nil {
			b.Fatal(err)
		}
	}
	var stop atomic.Bool
	var wg sync.WaitGroup
	stopWriters := func() { stop.Store(true); wg.Wait() }
	defer stopWriters() // before the engine closes, on every path
	for w := uint64(1); w <= 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := uint64(0); !stop.Load(); i++ {
				if err := e.Put(w<<32|i%1000, payload); err != nil {
					b.Error(err)
					return
				}
			}
		}()
	}
	took := make([]time.Duration, b.N)
	b.ResetTimer()
	for i := range took {
		start := time.Now()
		if _, ok, err := e.Get(uint64(i%100) + 1); err != nil || !ok {
			b.Fatal(ok, err)
		}
		took[i] = time.Since(start)
	}
	b.StopTimer()
	stopWriters()
	sort.Slice(took, func(i, j int) bool { return took[i] < took[j] })
	b.ReportMetric(float64(took[len(took)/2].Nanoseconds()), "p50-ns")
	b.ReportMetric(float64(took[len(took)*99/100].Nanoseconds()), "p99-ns")
}
