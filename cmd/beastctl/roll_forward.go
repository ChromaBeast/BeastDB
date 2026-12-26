package main

import (
	"errors"
	"fmt"
	"time"

	"github.com/ChromaBeast/beastdb/internal/archive"
	"github.com/ChromaBeast/beastdb/internal/wal"
)

// rollForward says how far past the backup a restore goes. The zero value
// restores the backup alone.
type rollForward struct {
	archiveDir string // the archive root, or "" for the backup alone
	liveWAL    string
	target     archive.Target
}

func parseRollForward(archiveDir, liveWAL, to string, toLSN uint64) (rollForward, error) {
	rf := rollForward{archiveDir: archiveDir, liveWAL: liveWAL}
	if archiveDir == "" {
		if liveWAL != "" || to != "" || toLSN != 0 {
			return rf, errors.New("--wal, --to and --to-lsn need --wal-archive")
		}
		return rf, nil
	}
	if to != "" && toLSN != 0 {
		return rf, errors.New("give only one of --to and --to-lsn")
	}
	rf.target.LSN = toLSN
	if to != "" {
		t, err := time.Parse(time.RFC3339, to)
		if err != nil {
			return rf, fmt.Errorf("--to must be a time with its zone, like 2026-12-25T14:03:00+05:30 or 2026-12-25T08:33:00Z: %w", err)
		}
		rf.target.Time = t
	}
	return rf, nil
}

// build writes the log to replay on top of the bundle to dst. It returns nil
// when only the backup is wanted.
func (rf rollForward) build(bundle string, m BackupManifest, keyFile, dst string) (*archive.Reached, error) {
	if rf.archiveDir == "" {
		return nil, nil
	}
	dir, err := archive.SegmentDir(rf.archiveDir, m.WALHistory)
	if err != nil {
		return nil, err
	}
	var c *wal.Cipher
	if m.Encrypted {
		keys, err := bundleKeys(bundle, keyFile)
		if err != nil {
			return nil, err
		}
		c = wal.NewCipher(keys.WALAEAD(), keys.ID)
	}
	r, err := archive.BuildLog(dir, rf.liveWAL, c, m.LastCheckpointLSN, rf.target, dst)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func printReached(r *archive.Reached) {
	if r == nil {
		return
	}
	known := "at an unrecorded time"
	if !r.Known.IsZero() {
		known = "as of " + r.Known.Format(time.RFC3339)
	}
	fmt.Printf("Rolled forward %d changes to record %d, %s.\n", r.Records, r.LSN, known)
}
