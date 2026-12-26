package wal

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A removal that may not survive a crash must not be reported as done.
func TestForgetArchiveHistoryReportsUnsyncedRemoval(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that can be changed but not opened")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, ArchiveDirName)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ArchiveCurrentName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o700) })
	if err := os.Chmod(root, 0o300); err != nil {
		t.Fatal(err)
	}
	if err := ForgetArchiveHistory(dir); err == nil {
		t.Fatal("success although the directory could not be synced")
	}
	if _, err := os.Stat(filepath.Join(root, ArchiveCurrentName)); err != nil {
		t.Fatalf("marker not put back after the unsynced removal: %v", err)
	}
	// Still failing on a retry, when the marker is already gone.
	if err := os.Remove(filepath.Join(root, ArchiveCurrentName)); err != nil {
		t.Fatal(err)
	}
	if err := ForgetArchiveHistory(dir); err == nil {
		t.Fatal("a retry reported success without syncing")
	}
}

func TestForgetArchiveHistoryWithoutArchive(t *testing.T) {
	if err := ForgetArchiveHistory(t.TempDir()); err != nil {
		t.Fatal(err)
	}
}
