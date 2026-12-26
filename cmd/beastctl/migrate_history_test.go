package main

import (
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/archive"
)

// An offline encrypt, rekey or decrypt replaces the WAL, so a backup made before
// the server runs again must not name the history of the replaced database.
func TestMigrationEndsWALHistory(t *testing.T) {
	dir := t.TempDir()
	db, wal := filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal")
	k1, k2 := filepath.Join(t.TempDir(), "k1"), filepath.Join(t.TempDir(), "k2")
	for _, k := range []string{k1, k2} {
		if err := runKeygen(k); err != nil {
			t.Fatal(err)
		}
	}
	key := ""
	for _, step := range []struct{ verb, dst string }{{"Encrypt", k1}, {"Rekey", k2}, {"Decrypt", ""}} {
		// A server run, leaving a current history behind.
		d := openArchived(t, dir, api.Options{KeyFile: key})
		old := d.arch.History()
		d.put(t, 1, 5)
		d.rotate(t)
		if err := d.eng.Close(); err != nil {
			t.Fatal(err)
		}
		_ = d.arch.Close()

		if err := runMigrate(step.verb, db, wal, key, step.dst, true); err != nil {
			t.Fatal(err)
		}
		key = step.dst
		bundle := filepath.Join(t.TempDir(), "bundle")
		if err := runBackupKey(db, wal, bundle, key); err != nil {
			t.Fatal(err)
		}
		m, err := readManifest(bundle)
		if err != nil || m.WALHistory != "" {
			t.Fatalf("%s: backup names history %q of the replaced database (%v)", step.verb, m.WALHistory, err)
		}
		r := openArchived(t, dir, api.Options{KeyFile: key})
		if h := r.arch.History(); h == old || h == "" {
			t.Fatalf("%s: history %q continued as %q", step.verb, old, h)
		}
		if err := r.eng.Close(); err != nil {
			t.Fatal(err)
		}
		_ = r.arch.Close()
		if h, err := archive.CurrentHistory(dir); err != nil || h == old {
			t.Fatalf("%s: current history %q %v", step.verb, h, err)
		}
	}
}
