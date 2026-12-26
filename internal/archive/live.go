package archive

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// liveName is the server's log file name in its data directory.
const liveName = "beast.wal"

// liveChecked runs after the live log was checked; tests change the source there.
var liveChecked = func() {}

// snapshotLive copies the live log to dst, and succeeds only if the copy is
// known to belong to history. The source server may restart or replace its log
// at any moment, so the log is opened once, and after reading it the marker must
// still name history and the path must still be that same file. A replacement
// removes the marker before it touches the log, and never brings an old history
// id back once the log has changed.
func snapshotLive(live, history, dst string) error {
	f, err := os.Open(live)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := checkLive(live, history); err != nil {
		return err
	}
	liveChecked()
	// A leftover or planted file at dst must not be written through.
	if err := os.Remove(dst); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, f)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("copy %s: %w", live, err)
	}
	const changed = "%s changed while it was being read; run the restore again: %w"
	if err := checkLive(live, history); err != nil {
		return fmt.Errorf(changed, live, err)
	}
	read, err := f.Stat()
	if err != nil {
		return err
	}
	now, err := os.Stat(live)
	if err != nil {
		return fmt.Errorf(changed, live, err)
	}
	if !os.SameFile(read, now) {
		return fmt.Errorf(changed, live, errors.New("the log was rotated or replaced"))
	}
	return nil
}

// checkLive accepts live only if the data directory holding it still marks its
// log as part of history. Record numbers cannot show that: a log that was
// replaced (restore, encrypt, decrypt, rekey, format migration) restarts them,
// and can join onto an older backup without a gap.
func checkLive(live, history string) error {
	if _, err := os.Stat(live); err != nil {
		return err
	}
	const skip = "leave out --wal to restore from the archive alone, without the changes that were not archived yet"
	// Migrations leave the logs they replaced beside the current one.
	if filepath.Base(live) != liveName {
		return fmt.Errorf("refusing --wal %s: only the data directory's own %s can be replayed; if this is a renamed copy of it, give it that name again, otherwise %s", live, liveName, skip)
	}
	dir := filepath.Dir(live)
	marker := filepath.Join(dir, DirName, currentName)
	got, err := CurrentHistory(dir)
	switch {
	case err != nil:
		return fmt.Errorf("refusing --wal %s: cannot read %s: %w; %s", live, marker, err, skip)
	case got == "":
		return fmt.Errorf("refusing --wal %s: there is no %s, so nothing shows that this log continues the backup (history %s). If you copied the log from the source data directory, copy that directory's %s/%s to %s too (never write it by hand); if the source has none, its log was replaced or never archived, so %s", live, marker, history, DirName, currentName, marker, skip)
	case got != history:
		return fmt.Errorf("refusing --wal %s: it belongs to history %s, but this backup is continued by history %s. Restore a backup whose wal_history is %s, or %s", live, got, history, got, skip)
	}
	return nil
}
