package archive

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Base is a backup that this archive's logs can roll forward.
type Base struct {
	LSN     uint64
	Created time.Time
}

// Job is the background work of an archive.
type Job struct {
	Archive *Archive
	// Interval is how often the open log is closed and archived. With Ship it
	// bounds how much a lost host can lose.
	Interval time.Duration
	// Keep is how far back a restore must be able to reach.
	Keep time.Duration

	// Rotate closes the open log if it holds anything (a checkpoint).
	Rotate func() error
	// Bases lists the local backups of this history.
	Bases func() ([]Base, error)
	// MakeBase creates a backup; it is called when there is none to roll forward.
	MakeBase func() error
	// Ship copies one file off this host as <history>/<name>; nil keeps the
	// archive local. It may be called again for a file already copied.
	Ship func(ctx context.Context, path, name string) error
	// ShipTo identifies the destination. Logs shipped somewhere else are sent
	// again when it changes.
	ShipTo string
}

// Run works until ctx ends. Failures are logged and retried next time.
func (j Job) Run(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				j.Archive.Mark()
			}
		}
	}()
	go func() {
		t := time.NewTicker(j.Interval)
		defer t.Stop()
		for {
			if err := j.once(ctx); err != nil && ctx.Err() == nil {
				log.Printf("wal archive: %v", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// once runs every step even if an earlier one fails: a full disk must not stop
// the logs already archived from being shipped.
func (j Job) once(ctx context.Context) error {
	var errs []error
	bases, err := j.Bases()
	if err == nil && len(bases) == 0 {
		if err = j.MakeBase(); err == nil {
			bases, err = j.Bases()
		}
	}
	errs = append(errs, err, j.Rotate(), j.ship(ctx))
	errs = append(errs, j.prune(bases, time.Now()))
	return errors.Join(errs...)
}

// shippedExt marks a log that was shipped; the file holds the destination.
const shippedExt = ".shipped"

func (j Job) shipped(s segment) bool {
	b, err := os.ReadFile(s.path + shippedExt)
	return err == nil && string(b) == j.ShipTo
}

func (j Job) ship(ctx context.Context) error {
	if j.Ship == nil {
		return nil
	}
	segs, err := segments(j.Archive.Dir())
	if err != nil {
		return err
	}
	for _, s := range segs {
		if j.shipped(s) {
			continue
		}
		// The times go first, so a log that has arrived always has them.
		times := strings.TrimSuffix(s.path, segmentExt) + timesExt
		for _, p := range []string{times, s.path} {
			if _, err := os.Stat(p); p == times && errors.Is(err, os.ErrNotExist) {
				continue // times are optional
			} else if err != nil {
				return err
			}
			if err := j.Ship(ctx, p, j.Archive.History()+"/"+filepath.Base(p)); err != nil {
				return err // keep order: a later log is useless without this one
			}
		}
		if err := os.WriteFile(s.path+shippedExt, []byte(j.ShipTo), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// prune deletes logs that no restore inside Keep needs: those already contained
// in the newest backup that is older than Keep, and those older than every
// backup. Without a backup it deletes nothing. Copies elsewhere are untouched.
func (j Job) prune(bases []Base, now time.Time) error {
	if len(bases) == 0 {
		return nil
	}
	floor := bases[0].LSN
	for _, b := range bases {
		floor = min(floor, b.LSN)
	}
	for _, b := range bases {
		if b.Created.Before(now.Add(-j.Keep)) {
			floor = max(floor, b.LSN)
		}
	}
	segs, err := segments(j.Archive.Dir())
	if err != nil {
		return err
	}
	for _, s := range segs {
		if s.last > floor {
			break
		}
		if j.Ship != nil && !j.shipped(s) {
			break
		}
		if err := os.Remove(s.path); err != nil {
			return err
		}
		_ = os.Remove(s.path + shippedExt)
		_ = os.Remove(strings.TrimSuffix(s.path, segmentExt) + timesExt)
	}
	return nil
}

// CopyTo returns a Ship that copies into root (a mounted share or second disk),
// in the same layout as the local archive.
func CopyTo(root string) func(context.Context, string, string) error {
	return func(ctx context.Context, path, name string) error {
		dst := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		return copySynced(ctxReader{ctx, in}, dst)
	}
}

// ctxReader stops a copy when its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
