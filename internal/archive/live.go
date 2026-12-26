package archive

import (
	"fmt"
	"os"
	"path/filepath"
)

// liveName is the server's log file name in its data directory.
const liveName = "beast.wal"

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
