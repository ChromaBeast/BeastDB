package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/archive"
	"github.com/ChromaBeast/beastdb/internal/backup"
)

type walArchiveConfig struct {
	root           string
	interval, keep time.Duration
	copyDir, exec  string // where else to put the files; at most one is used
	execTimeout    time.Duration
}

// startWALArchive keeps closed WAL files so backups can be rolled forward, and
// makes sure there is a backup to roll forward. Call it before the server
// accepts writes and before the backup schedule starts.
func startWALArchive(ctx context.Context, engine *api.Engine, backups *backup.Manager, cfg walArchiveConfig) error {
	if cfg.interval < time.Second || cfg.keep <= 0 {
		return errors.New("-wal-archive-interval must be at least 1s and -wal-archive-keep more than 0")
	}
	key := ""
	if p := engine.KeyringPath(); p != "" {
		// Key IDs repeat after a decrypt and encrypt, so identify the keyring by
		// content. Re-wrapping it starts a new history too, which is harmless.
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		key = fmt.Sprintf("%x", sha256.Sum256(b))
	}
	a, err := archive.Open(cfg.root, engine, key)
	if err != nil {
		return err
	}
	backups.SetWALHistory(a.History())

	job := archive.Job{
		Archive: a, Interval: cfg.interval, Keep: cfg.keep, Rotate: engine.RotateWAL,
		Bases: func() ([]archive.Base, error) {
			infos, err := backups.List()
			if err != nil {
				return nil, err
			}
			var out []archive.Base
			for _, in := range infos {
				created, err := time.Parse(time.RFC3339, in.CreatedAt)
				if err != nil || in.WALHistory != a.History() {
					continue
				}
				// Logs are deleted because a backup holds their changes, so a
				// damaged backup must not count. Checked once per process.
				if in.Verified == nil {
					if r, err := backups.Verify(in.ID); err == nil {
						in.Verified = &r
					}
				}
				if in.Verified != nil && in.Verified.OK {
					out = append(out, archive.Base{LSN: in.LastCheckpointLSN, Created: created})
				}
			}
			return out, nil
		},
		MakeBase: func() error {
			_, err := backups.Create(backup.KindScheduled, "wal-archive")
			return err
		},
	}
	where := "this host only"
	switch {
	case cfg.exec != "":
		job.ShipTo = "exec:" + cfg.exec
		job.Ship = backup.ExecDestination{Program: cfg.exec, Timeout: cfg.execTimeout}.PutFile
		where = cfg.exec
	case cfg.copyDir != "":
		job.ShipTo = "dir:" + cfg.copyDir
		job.Ship = archive.CopyTo(filepath.Join(cfg.copyDir, archive.DirName))
		where = cfg.copyDir
	}
	job.Run(ctx)
	log.Printf("WAL archiving is on (history %s, every %v, copied to: %s).", a.History(), cfg.interval, where)
	return nil
}
