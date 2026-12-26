package wal

import (
	"errors"
	"os"
	"path/filepath"
)

// Where internal/archive keeps archived logs inside a data directory, and the
// file naming the history being written. They live here so that code replacing
// a log can end the history without importing the archive.
const (
	ArchiveDirName     = "wal-archive"
	ArchiveCurrentName = "current"
)

// ForgetArchiveHistory makes the next server start on dataDir begin a new
// archive history, and backups made until then record none. Call it before
// replacing a database's log with one that does not continue it, so a crash in
// between cannot leave the new log under the old history.
func ForgetArchiveHistory(dataDir string) error {
	dir := filepath.Join(dataDir, ArchiveDirName)
	err := os.Remove(filepath.Join(dir, ArchiveCurrentName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// The removal must be durable before the new log is.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
