package archive

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ChromaBeast/beastdb/internal/wal"
)

// Target is where a restore stops. The zero value means the end of the archive.
type Target struct {
	Time time.Time // everything known to be durable by then
	LSN  uint64    // up to and including this record
}

// Reached reports what BuildLog wrote.
type Reached struct {
	LSN     uint64
	Records int
	// Known is the latest moment at which LSN is known to have been the end of
	// the log's contents; zero if no time was recorded for it.
	Known time.Time
}

// ErrBeforeBackup: the target is older than the backup being rolled forward.
var ErrBeforeBackup = errors.New("the requested point is before this backup was made; restore an earlier backup")

// SegmentDir returns the directory of a history inside an archive root.
func SegmentDir(root, history string) (string, error) {
	if history == "" {
		return "", errors.New("this backup has no wal_history (WAL archiving was off, or the log had just been replaced), so no log can be shown to continue it: restore it without --wal-archive and --wal, or choose a backup that has one")
	}
	if !validHistory(history) {
		return "", fmt.Errorf("invalid WAL history %q in the backup's manifest", history)
	}
	dir := filepath.Join(root, history)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("the archive %s has no logs for this backup (expected %s)", root, dir)
	}
	return dir, nil
}

// SuspendCurrent makes the next server start on this data directory begin a new
// history. A restore calls it before it replaces the database in place, because
// the restored one will reuse LSNs that the archive already holds. putBack
// undoes it when nothing was replaced after all.
func SuspendCurrent(dataDir string) (putBack func() error, err error) {
	return wal.SuspendArchiveHistory(dataDir)
}

// BuildLog writes to dst one log holding every record after base (the backup's
// checkpoint LSN) up to the target. Opening the backup with that log replays
// it. live is the path of the source server's own log, for the records not
// archived yet, or ""; dir must be named after its history, and live is refused
// unless its data directory marks the same one before and after it is read. It fails on any gap or damage rather than skipping it.
func BuildLog(dir, live string, c *wal.Cipher, base uint64, target Target, dst string) (Reached, error) {
	// Read the live log first: records it loses to a rotation afterwards are
	// in the files listed below.
	liveCopy := dst + ".live"
	if live != "" {
		defer os.Remove(liveCopy)
		if err := snapshotLive(live, filepath.Base(dir), liveCopy); err != nil {
			return Reached{}, err
		}
	}
	times, err := marks(dir)
	if err != nil {
		return Reached{}, err
	}
	limit := ^uint64(0)
	if target.LSN > 0 {
		limit = target.LSN
	}
	if !target.Time.IsZero() {
		byTime := uint64(0)
		for _, m := range times { // LSN order: stop at the first one too late
			if m.at.After(target.Time) {
				break
			}
			byTime = m.lsn
		}
		limit = min(limit, byTime)
	}
	if limit < base {
		return Reached{}, ErrBeforeBackup
	}
	segs, err := segments(dir)
	if err != nil {
		return Reached{}, err
	}

	// Never append to what an interrupted restore left behind.
	for _, p := range []string{dst, dst + ".bak"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return Reached{}, err
		}
	}
	out, err := wal.OpenWALWithOptions(dst, false, wal.Options{Cipher: c})
	if err != nil {
		return Reached{}, err
	}
	defer out.Close()
	out.SetCurrentLSN(base)
	reached := Reached{LSN: base}
	add := func(r *wal.Record) error {
		switch {
		case r.LSN <= reached.LSN:
			return nil // in the backup, or in two files after a crash
		case r.LSN > limit:
			return errStop
		case r.LSN != reached.LSN+1:
			return fmt.Errorf("the log is missing records %d to %d", reached.LSN+1, r.LSN-1)
		}
		lsn, err := out.Append(r.Type, r.Key, r.Value)
		if err != nil {
			return err
		}
		reached.LSN = lsn
		reached.Records++
		return nil
	}
	for _, s := range segs {
		if s.last <= base || reached.LSN >= limit {
			continue
		}
		_, err := wal.ReplayWith(s.path, c, add)
		if err != nil && !errors.Is(err, errStop) {
			return reached, fmt.Errorf("%s: %w", s.path, err)
		}
		if reached.LSN < min(s.last, limit) {
			return reached, fmt.Errorf("%s is damaged: its records end at %d, expected %d", s.path, reached.LSN, s.last)
		}
	}
	if live != "" && reached.LSN < limit {
		if _, err := wal.ReplayWith(liveCopy, c, add); err != nil && !errors.Is(err, errStop) {
			return reached, fmt.Errorf("%s: %w", live, err)
		}
	}
	if limit == ^uint64(0) {
		// The times of a log are shipped before the log, so they can be there
		// alone. Say so instead of quietly stopping one log early.
		if last := lastClosed(dir); last > reached.LSN {
			return reached, fmt.Errorf("the log ending at record %d is missing (its copy may not have finished); to restore without it, stop at record %d", last, reached.LSN)
		}
	}
	if limit != ^uint64(0) && reached.LSN < limit {
		return reached, fmt.Errorf("the archive ends at record %d but the requested point is record %d; pass the server's own log too, if you still have it", reached.LSN, limit)
	}
	for _, m := range times {
		if m.lsn <= reached.LSN {
			reached.Known = m.at
		}
	}
	return reached, out.Sync()
}

// lastClosed is the last LSN of the newest closed log that dir has times for.
func lastClosed(dir string) uint64 {
	paths, _ := filepath.Glob(filepath.Join(dir, "*"+timesExt))
	var last uint64
	for _, p := range paths {
		if n, err := strconv.ParseUint(strings.TrimSuffix(filepath.Base(p), timesExt), 10, 64); err == nil {
			last = max(last, n)
		}
	}
	return last
}
