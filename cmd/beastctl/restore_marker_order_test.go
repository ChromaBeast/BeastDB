package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/archive"
)

// A restore in place must end the history before it touches the database or its
// log: if that fails, or the process dies, neither may have changed.
func TestRestoreEndsHistoryBeforeReplacingAnything(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that cannot be written")
	}
	dir := t.TempDir()
	d := openArchived(t, dir, api.Options{})
	d.put(t, 1, 10)
	d.backup(t)
	d.put(t, 11, 20)
	if err := d.eng.Close(); err != nil {
		t.Fatal(err)
	}
	_ = d.arch.Close()
	db := filepath.Join(dir, "beast.bin")
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	wantDB, wantWAL := read(db), read(d.wal)

	t.Cleanup(func() { _ = os.Chmod(d.root, 0o700) })
	if err := os.Chmod(d.root, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, err := runRestoreTo(d.bundle, dir, true, "", rollForward{}); err == nil {
		t.Fatal("the restore ignored that the history could not be ended")
	}
	if read(db) != wantDB {
		t.Error("the database was changed")
	}
	if read(d.wal) != wantWAL {
		t.Error("the log was changed")
	}
}

// A restore that replaces nothing leaves the history current.
func TestRestoreThatReplacesNothingKeepsHistory(t *testing.T) {
	dir := t.TempDir()
	d := openArchived(t, dir, api.Options{})
	d.put(t, 1, 10)
	d.backup(t)
	want := d.arch.History()
	dest := t.TempDir()
	marker := filepath.Join(dest, archive.DirName, "current")
	if err := os.MkdirAll(filepath.Dir(marker), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte(`{"history":"`+want+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory where the database goes cannot be replaced.
	if err := os.Mkdir(filepath.Join(dest, "beast.bin"), 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := runRestoreTo(d.bundle, dest, true, "", rollForward{}); err == nil {
		t.Fatal("restored over a directory")
	}
	if got, err := archive.CurrentHistory(dest); err != nil || got != want {
		t.Fatalf("current history %q %v, want %q", got, err, want)
	}
}
