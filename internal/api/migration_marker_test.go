package api

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/crypt"
)

// A replacement that fails before the log changes leaves the history current;
// otherwise the server would start a new one and --wal would refuse a good log.
func TestFailedInstallKeepsWALHistory(t *testing.T) {
	const content = `{"history":"0123456789abcdef"}`
	setup := func(t *testing.T) (dir, marker string) {
		dir = t.TempDir()
		marker = filepath.Join(dir, "wal-archive", "current")
		if err := os.MkdirAll(filepath.Dir(marker), 0o750); err != nil {
			t.Fatal(err)
		}
		for path, data := range map[string]string{marker: content, filepath.Join(dir, "beast.bin"): "db"} {
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir, marker
	}
	check := func(t *testing.T, marker string, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("the install did not fail")
		}
		if b, rerr := os.ReadFile(marker); rerr != nil || string(b) != content {
			t.Fatalf("marker %q %v", b, rerr)
		}
	}
	t.Run("format migration", func(t *testing.T) {
		dir, marker := setup(t)
		err := installMigratedFiles(filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal"),
			filepath.Join(dir, "missing"), filepath.Join(dir, "missing.wal"), ".bak")
		check(t, marker, err)
	})
	t.Run("encryption migration", func(t *testing.T) {
		dir, marker := setup(t)
		db, walPath := filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal")
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
		e, err := NewEngine(db, walPath, 32)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Close(); err != nil {
			t.Fatal(err)
		}
		key := filepath.Join(t.TempDir(), "key")
		if err := crypt.GenerateKeyFile(key); err != nil {
			t.Fatal(err)
		}
		// The original cannot be preserved where a directory is in the way, so
		// the swap fails before replacing anything.
		if err := os.MkdirAll(filepath.Join(db+".preenc.bak", "x"), 0o750); err != nil {
			t.Fatal(err)
		}
		_, err = MigrateEncryption(db, walPath, MigrateOptions{DstKeyFile: key})
		check(t, marker, err)
	})
}
