package wal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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
// between cannot leave the new log under the old history. It succeeds only once
// the removal is durable.
func ForgetArchiveHistory(dataDir string) error {
	_, err := SuspendArchiveHistory(dataDir)
	return err
}

// SuspendArchiveHistory is ForgetArchiveHistory for a replacement that can fail.
// putBack makes the history current again; call it only if the log was not
// replaced. If SuspendArchiveHistory fails it has already tried to do so.
func SuspendArchiveHistory(dataDir string) (putBack func() error, err error) {
	dir := filepath.Join(dataDir, ArchiveDirName)
	marker := filepath.Join(dir, ArchiveCurrentName)
	keep := func() error { return nil }
	content, err := os.ReadFile(marker)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// An earlier attempt may have removed it without syncing.
		return keep, syncArchiveDir(dir)
	case err != nil:
		return nil, err
	}
	if err := os.Remove(marker); err != nil {
		return nil, err
	}
	putBack = func() error {
		if err := writeMarker(marker, content); err != nil {
			return fmt.Errorf("put %s back: %w", marker, err)
		}
		return nil
	}
	// The removal must be durable before the new log is.
	if err := syncArchiveDir(dir); err != nil {
		return nil, errors.Join(err, putBack())
	}
	return putBack, nil
}

// writeMarker replaces path through a synced temporary file.
func writeMarker(path string, content []byte) error {
	tmp := path + ".partial"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return syncArchiveDir(filepath.Dir(path))
}

// syncArchiveDir makes changes to dir's entries durable; a missing dir has none.
// Windows cannot fsync a directory, so nothing is done there (elsewhere in this
// repository directory syncs are best effort for the same reason).
func syncArchiveDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
