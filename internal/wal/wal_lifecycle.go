package wal

import (
	"os"
	"path/filepath"
)

// Close flushes buffered writes and closes the log file.
func (w *WAL) Close() error {
	w.syncMu.Lock()
	defer w.syncMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.file.Sync()
	return w.file.Close()
}

// SetArchiver registers fn to keep each log before Checkpoint replaces it. fn
// gets the synced file and its last LSN, and must link or copy it. If it fails,
// Checkpoint returns the error and the log stays in use, so no record is lost.
// It is not called for a log without records.
func (w *WAL) SetArchiver(fn func(path string, lastLSN uint64) error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.archiver = fn
}

// HasRecords reports whether anything was appended since the last rotation.
func (w *WAL) HasRecords() (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	info, err := w.file.Stat()
	return err == nil && info.Size() > w.headerSize(), err
}

func (w *WAL) headerSize() int64 {
	if w.cipher != nil {
		return encHeaderSize
	}
	return 0
}

// Checkpoint rotates the WAL: syncs the current file, archives it as <path>.bak,
// then opens a fresh append-only log starting from the next LSN.
// The caller MUST have flushed all dirty buffer pool pages to disk first so the
// archived WAL records are no longer needed for recovery.
func (w *WAL) Checkpoint() error {
	w.syncMu.Lock()
	defer w.syncMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()

	if err := w.file.Sync(); err != nil {
		return err
	}
	// Everything appended so far is now durable (and about to be archived).
	w.syncedLSN = w.currentLSN
	if w.archiver != nil {
		if info, err := w.file.Stat(); err != nil {
			return err
		} else if info.Size() > w.headerSize() {
			if err := w.archiver(w.path, w.currentLSN); err != nil {
				return err // keep the log: the next checkpoint tries again
			}
		}
	}
	if err := w.file.Close(); err != nil {
		return err
	}

	// Archive the old WAL; keep one generation for safety.
	archivePath := w.path + ".bak"
	_ = os.Remove(archivePath)
	if err := os.Rename(w.path, archivePath); err != nil {
		return err
	}

	// Open a fresh log file for subsequent writes.
	newFile, err := os.OpenFile(w.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	if w.cipher != nil {
		if err := writeHeader(newFile, w.path, w.cipher); err != nil {
			_ = newFile.Close()
			return err
		}
	}
	w.file = newFile

	// Persist the rename and the new file's directory entry.
	if dir, err := os.Open(filepath.Dir(w.path)); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	return nil
}
