package archive

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
)

func open(t *testing.T, dir string, archiving bool) (*api.Engine, *Archive) {
	t.Helper()
	e, err := api.NewEngine(filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal"), 32)
	if err != nil {
		t.Fatal(err)
	}
	if !archiving {
		return e, nil
	}
	a, err := Open(filepath.Join(dir, DirName), e, "")
	if err != nil {
		t.Fatal(err)
	}
	return e, a
}

func shut(t *testing.T, e *api.Engine, a *Archive) {
	t.Helper()
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if a != nil {
		_ = a.Close()
	}
}

func fill(t *testing.T, e *api.Engine, n int, rotate bool) {
	t.Helper()
	for range n {
		if err := e.Put(1, []byte("v")); err != nil {
			t.Fatal(err)
		}
	}
	if rotate {
		if err := e.RotateWAL(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHistoryContinuesOnlyWithoutAGap(t *testing.T) {
	dir := t.TempDir()
	e, a := open(t, dir, true)
	h := a.History()
	fill(t, e, 5, true)
	fill(t, e, 3, false)
	shut(t, e, a)

	e, a = open(t, dir, true) // a plain restart, log still open
	if a.History() != h {
		t.Fatal("a restart started a new history")
	}
	fill(t, e, 2, true)
	shut(t, e, a)

	e, a = open(t, dir, true) // a restart with an empty log
	if a.History() != h {
		t.Fatal("a restart after a rotation started a new history")
	}
	segs, err := segments(a.Dir())
	if err != nil || len(segs) != 2 || segs[1].last != 10 {
		t.Fatalf("segments %v %v", segs, err)
	}
	shut(t, e, a)

	e, _ = open(t, dir, false) // a run without archiving discards a log
	fill(t, e, 2, true)
	shut(t, e, nil)
	e, a = open(t, dir, true)
	defer shut(t, e, a)
	if a.History() == h {
		t.Fatal("the history continued across a missing log")
	}
}

// If a log cannot be archived the checkpoint fails and the log is kept, so the
// next attempt archives everything.
func TestFailedArchiveKeepsTheLog(t *testing.T) {
	dir := t.TempDir()
	e, a := open(t, dir, true)
	e.SetWALArchiver(func(string, uint64) error { return errors.New("disk full") })
	fill(t, e, 4, false)
	if err := e.Checkpoint(); err == nil {
		t.Fatal("the checkpoint hid the archive failure")
	}
	fill(t, e, 3, false) // still writable
	e.SetWALArchiver(a.add)
	if err := e.RotateWAL(); err != nil {
		t.Fatal(err)
	}
	r, err := BuildLog(a.Dir(), "", nil, 0, Target{}, filepath.Join(t.TempDir(), "w"))
	if err != nil || r.Records != 7 {
		t.Fatalf("got %+v %v, want 7 records", r, err)
	}
	shut(t, e, a)
}

func TestJobShipsInOrderAndPrunes(t *testing.T) {
	dir, remote := t.TempDir(), t.TempDir()
	e, a := open(t, dir, true)
	defer shut(t, e, a)
	var bases []Base
	down := true
	var sent []string
	copyTo := CopyTo(remote) // stands for the destination ShipTo names
	job := Job{
		Archive: a, Keep: time.Hour, Rotate: e.RotateWAL,
		Bases:    func() ([]Base, error) { return bases, nil },
		MakeBase: func() error { bases = append(bases, Base{0, time.Now()}); return nil },
		Ship: func(ctx context.Context, p, n string) error {
			if down {
				return errors.New("share offline")
			}
			sent = append(sent, filepath.Base(n))
			return copyTo(ctx, p, n)
		},
	}
	fill(t, e, 5, false)
	if err := job.once(t.Context()); err == nil || len(bases) != 1 {
		t.Fatalf("err %v, bases %v", err, bases)
	}
	down = false
	fill(t, e, 5, false)
	if err := job.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	shipped := filepath.Join(remote, a.History())
	name := func(lsn int, ext string) string { return fmt.Sprintf("%020d%s", lsn, ext) }
	order := []string{name(5, ".times"), name(5, ".wal"), name(10, ".times"), name(10, ".wal")}
	if !slices.Equal(sent, order) {
		t.Fatalf("shipped %v, want %v", sent, order)
	}
	count := func(dir string, want int) {
		t.Helper()
		if s, err := segments(dir); err != nil || len(s) != want {
			t.Fatalf("%s: %v %v, want %d logs", dir, s, err, want)
		}
	}
	count(shipped, 2)
	if m, err := marks(shipped); err != nil || len(m) != 2 {
		t.Fatalf("times not shipped: %v %v", m, err)
	}

	// A new destination gets everything again.
	moved := t.TempDir()
	job.ShipTo, copyTo = "elsewhere", CopyTo(moved)
	if err := job.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sent, append(order, order...)) {
		t.Fatalf("shipped %v after changing the destination", sent)
	}
	count(filepath.Join(moved, a.History()), 2)
	if m, err := marks(filepath.Join(moved, a.History())); err != nil || len(m) != 2 {
		t.Fatalf("times not shipped to the new destination: %v %v", m, err)
	}

	// A backup inside the window does not make older logs disposable; one that
	// is older than the window does.
	bases = append(bases, Base{10, time.Now()})
	if err := job.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	count(a.Dir(), 2)
	bases[1] = Base{5, time.Now().Add(-2 * time.Hour)}
	if err := job.once(t.Context()); err != nil {
		t.Fatal(err)
	}
	count(a.Dir(), 1)
	count(shipped, 2)
	if left, _ := filepath.Glob(filepath.Join(a.Dir(), "*05.*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
	if _, err := os.Stat(filepath.Join(a.Dir(), activeTimes)); err != nil {
		t.Fatal(err)
	}
}

func TestCurrentHistoryRejectsInvalidValues(t *testing.T) {
	dir := t.TempDir()
	if h, err := CurrentHistory(dir); h != "" || err != nil {
		t.Fatalf("never archived: %q %v", h, err)
	}
	if err := os.MkdirAll(filepath.Join(dir, DirName), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{`{}`, `null`, `{"history":"../../etc"}`, `{"history":"abcd"}`, `{"history":"zzzzzzzzzzzzzzzz"}`, `{`} {
		if err := os.WriteFile(filepath.Join(dir, DirName, currentName), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if h, err := CurrentHistory(dir); h != "" || err == nil {
			t.Errorf("%s: got %q %v, want an error", content, h, err)
		}
	}
}
