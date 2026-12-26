package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/archive"
)

// A --wal log is replayed only when the data directory it is in still marks it
// as part of the backup's history.
func TestRestoreRefusesForeignLiveLog(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "beast.bin")
	key := filepath.Join(t.TempDir(), "k")
	if err := runKeygen(key); err != nil {
		t.Fatal(err)
	}
	d := openArchived(t, dir, api.Options{})
	d.put(t, 1, 20)
	d.backup(t)
	d.rotate(t)
	if err := d.eng.Close(); err != nil {
		t.Fatal(err)
	}
	_ = d.arch.Close()
	if err := runMigrate("Encrypt", db, d.wal, "", key, true); err != nil {
		t.Fatal(err)
	}
	if err := runMigrate("Decrypt", db, d.wal, key, "", true); err != nil {
		t.Fatal(err)
	}

	refused := func(what, live string) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "restored")
		err := runRestoreNewTo(d.bundle, out, "", rollForward{archiveDir: d.root, liveWAL: live})
		if err == nil {
			t.Errorf("%s: a log from another history was replayed onto the backup", what)
		} else {
			t.Logf("%s: %v", what, err)
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) && !t.Failed() {
			t.Errorf("%s: a refused restore left a data directory", what)
		}
	}

	// The new database runs without archiving, so there is no marker. Its record
	// numbers pass the end of the old archive, so they would join up.
	e, err := api.NewEngineWithOptions(db, d.wal, 32, api.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	for i := uint64(101); i <= 200; i++ {
		if err := e.Put(i, []byte("other history")); err != nil {
			t.Fatal(err)
		}
	}
	refused("no marker", d.wal)
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}

	// With archiving on again the marker names the new history.
	r := openArchived(t, dir, api.Options{})
	r.put(t, 201, 210)
	refused("other marker", r.wal)
}

// The log copied off a dead disk is accepted together with its marker, under
// the server's file name only: other files beside the marker (saved by a
// migration) are not the log it describes.
func TestRestoreCopiedLiveLog(t *testing.T) {
	d := openArchived(t, t.TempDir(), api.Options{})
	d.put(t, 1, 10)
	d.backup(t)
	d.rotate(t)
	d.put(t, 11, 20)

	saved := t.TempDir()
	copyFile := func(from, to string) {
		t.Helper()
		b, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	live := filepath.Join(saved, "beast.wal")
	copyFile(d.wal, live)
	try := func(path string) error {
		return runRestoreNewTo(d.bundle, filepath.Join(t.TempDir(), "out"), "", rollForward{archiveDir: d.root, liveWAL: path})
	}
	if err := try(live); err == nil {
		t.Error("a log without its marker was accepted")
	}
	marker := filepath.Join(saved, archive.DirName, "current")
	copyFile(filepath.Join(d.root, "current"), marker)
	d.restore(t, rollForward{liveWAL: live}, 20)

	other := filepath.Join(saved, "beast.wal.pre-encrypt")
	copyFile(live, other)
	if err := try(other); err == nil {
		t.Error("a file that is not beast.wal was accepted")
	}
	if err := os.WriteFile(marker, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := try(live); err == nil {
		t.Error("a log with a damaged marker was accepted")
	}
}
