package api

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The automatic format migrations replace the WAL too.
func TestFormatMigrationEndsWALHistory(t *testing.T) {
	for name, create := range map[string]func(t *testing.T, dir string) (string, string){
		"v0": func(t *testing.T, dir string) (string, string) {
			db := filepath.Join(dir, "beast.bin")
			createLegacyV0Database(t, db, map[uint64][]byte{1: []byte("v")})
			return db, filepath.Join(dir, "beast.wal")
		},
		"v1": createV1Database,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			db, walPath := create(t, dir)
			marker := filepath.Join(dir, "wal-archive", "current")
			if err := os.MkdirAll(filepath.Dir(marker), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(marker, []byte(`{"history":"0123456789abcdef"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			e, err := NewEngine(db, walPath, 32)
			if err != nil {
				t.Fatal(err)
			}
			if err := e.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the old history is still current: %v", err)
			}
		})
	}
}
