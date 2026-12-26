package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/archive"
	"github.com/ChromaBeast/beastdb/internal/crypt"
	"github.com/ChromaBeast/beastdb/internal/storage"
	"github.com/ChromaBeast/beastdb/internal/wal"
)

// RestoreResult captures recovery timing and metadata from a restore drill.
type RestoreResult struct {
	Duration    time.Duration
	DestDB      string
	DestWAL     string
	RecordCount int
	Reached     *archive.Reached // nil when only the backup was restored
}

func runRestore(backupDir, destDir string, force bool) (*RestoreResult, error) {
	return runRestoreKey(backupDir, destDir, force, "")
}

func runRestoreKey(backupDir, destDir string, force bool, keyFile string) (*RestoreResult, error) {
	return runRestoreTo(backupDir, destDir, force, keyFile, rollForward{})
}

func runRestoreTo(backupDir, destDir string, force bool, keyFile string, rf rollForward) (*RestoreResult, error) {
	res, err := restoreInto(backupDir, destDir, force, keyFile, rf)
	if err != nil {
		return nil, err
	}
	printReached(res.Reached)
	fmt.Printf("Restore completed successfully in %v:\n  Destination DB: %s\n  Records loaded: %d\n", res.Duration, res.DestDB, res.RecordCount)
	return res, nil
}

// restoreInto does the work of runRestoreKey without printing a summary.
func restoreInto(backupDir, destDir string, force bool, keyFile string, rf rollForward) (*RestoreResult, error) {
	if backupDir == "" {
		return nil, errors.New("backup directory is required (--backup)")
	}
	if destDir == "" {
		return nil, errors.New("destination directory is required (--dest)")
	}

	startTime := time.Now()

	// 1. Verify backup integrity before touching destination
	if err := runVerifyKey(backupDir, keyFile); err != nil {
		return nil, fmt.Errorf("backup verification failed before restore: %w", err)
	}

	manifest, err := readManifest(backupDir)
	if err != nil {
		return nil, err
	}
	if manifest.Encrypted && keyFile == "" {
		return nil, errors.New("backup is encrypted: --key-file is required to restore it")
	}
	if !manifest.Encrypted && keyFile != "" {
		return nil, errors.New("backup is not encrypted but --key-file was given")
	}

	destDB := filepath.Join(destDir, "beast.bin")
	destWAL := filepath.Join(destDir, "beast.wal")

	// 2. Safety check: avoid silent overwrite unless --force is specified
	if !force {
		if _, err := os.Stat(destDB); err == nil {
			return nil, fmt.Errorf("destination file %s already exists; use --force to overwrite", destDB)
		}
	}

	if err := os.MkdirAll(destDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create destination dir: %w", err)
	}

	// Build the log to replay first: it can fail, and with --dest it may read the
	// very log that is about to be replaced.
	newWAL := destWAL + ".restore"
	defer os.Remove(newWAL)
	reached, err := rf.build(backupDir, manifest, keyFile, newWAL)
	if err != nil {
		return nil, fmt.Errorf("roll forward: %w", err)
	}

	// 3. Copy data.bin to destDB
	srcPath := filepath.Join(backupDir, "data.bin")
	src, err := os.Open(srcPath)
	if err != nil {
		return nil, err
	}
	defer src.Close()

	// The copy is staged, so a failure to write it leaves the target as it was.
	newDB := destDB + ".restore"
	defer os.Remove(newDB)
	if err := stageFile(src, newDB, destDB); err != nil {
		return nil, fmt.Errorf("copy to destDB failed: %w", err)
	}

	// End the history before the database or its log changes, so a crash from
	// here on cannot leave the restored ones under it.
	putBack, err := archive.SuspendCurrent(destDir)
	if err != nil {
		return nil, fmt.Errorf("end the WAL archive's history: %w", err)
	}
	if err := os.Rename(newDB, destDB); err != nil {
		return nil, errors.Join(fmt.Errorf("replace destDB: %w", err), putBack())
	}
	if err := wal.SyncDir(destDir); err != nil {
		return nil, fmt.Errorf("make the restored database durable: %w", err)
	}

	// The archived generation goes too: the engine falls back to it for its LSN.
	for _, p := range []string{destWAL, destWAL + ".bak"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove the replaced log: %w", err)
		}
	}
	// A journal left by the previous database (e.g. a crash mid-checkpoint)
	// belongs to that database; applied to the restored file it would corrupt it.
	if err := os.Remove(storage.JournalPath(destDB)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale journal: %w", err)
	}

	// The keyring belongs to the data file: install the bundle's, or drop a
	// stale one left by the database this replaces.
	destKeyring := crypt.KeyringPath(destDB)
	if err := os.Remove(destKeyring); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if manifest.Encrypted {
		kr, err := os.ReadFile(filepath.Join(backupDir, "keyring.json"))
		if err != nil {
			return nil, fmt.Errorf("encrypted backup has no keyring.json: %w", err)
		}
		if err := stageFileMode(bytes.NewReader(kr), destKeyring, "", 0o600); err != nil {
			return nil, fmt.Errorf("write the restored keyring: %w", err)
		}
		if err := wal.SyncDir(destDir); err != nil {
			return nil, fmt.Errorf("make the restored keyring durable: %w", err)
		}
	}

	if reached != nil {
		if err := os.Rename(newWAL, destWAL); err != nil {
			return nil, err
		}
		if err := wal.SyncDir(destDir); err != nil {
			return nil, fmt.Errorf("make the restored log durable: %w", err)
		}
	}

	// 4. Verify that restored database can be opened cleanly by engine
	engine, err := api.NewEngineWithOptions(destDB, destWAL, 20, api.Options{KeyFile: keyFile})
	if err != nil {
		return nil, fmt.Errorf("failed opening restored database with engine: %w", err)
	}
	defer engine.Close()
	if reached != nil && engine.CurrentLSN() != reached.LSN {
		return nil, fmt.Errorf("restored database ends at record %d, expected %d", engine.CurrentLSN(), reached.LSN)
	}

	cursor, err := engine.Scan(0, ^uint64(0))
	recordCount := 0
	if err == nil {
		for {
			_, _, ok, sErr := cursor.Next()
			if sErr != nil || !ok {
				break
			}
			recordCount++
		}
		cursor.Close()
	}

	elapsed := time.Since(startTime)

	return &RestoreResult{
		Duration:    elapsed,
		DestDB:      destDB,
		DestWAL:     destWAL,
		RecordCount: recordCount,
		Reached:     reached,
	}, nil
}

// stageFile writes src to path, synced, with the mode of the file at replaces if
// there is one.
func stageFile(src io.Reader, path, replaces string) error {
	return stageFileMode(src, path, replaces, 0o644)
}

// stageFileMode is stageFile with the mode of a file that replaces nothing.
func stageFileMode(src io.Reader, path, replaces string, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if old, serr := os.Stat(replaces); serr == nil && old.Mode().IsRegular() {
		err = f.Chmod(old.Mode().Perm())
		if runtime.GOOS == "windows" {
			err = nil // modes are not supported there
		}
	}
	if err == nil {
		_, err = io.Copy(f, src)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func readManifest(dir string) (BackupManifest, error) {
	var m BackupManifest
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return m, fmt.Errorf("missing or unreadable manifest.json: %w", err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("invalid manifest JSON: %w", err)
	}
	return m, nil
}
