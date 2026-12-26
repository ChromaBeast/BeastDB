package backup

import (
	"os"
	"path/filepath"
	"testing"
)

// encryptedBundle makes an encrypted bundle and returns its id and directory.
func encryptedBundle(t *testing.T) (string, string) {
	t.Helper()
	e, _ := newEncryptedEngine(t, 20)
	root := filepath.Join(t.TempDir(), "b")
	info, err := Create(e, root, KindManual, "root")
	if err != nil {
		t.Fatal(err)
	}
	return info.ID, filepath.Join(root, info.ID)
}

func removeKeyring(t *testing.T, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(dir, KeyringName)); err != nil {
		t.Fatal(err)
	}
}

func TestExecDestinationRefusesEncryptedBundleWithoutKeyring(t *testing.T) {
	id, src := encryptedBundle(t)
	removeKeyring(t, src)
	ran := filepath.Join(t.TempDir(), "ran")
	hook := writeHook(t, "touch '"+ran+"'\n")
	if err := (ExecDestination{Program: hook}).Put(t.Context(), id, src); err == nil {
		t.Fatal("an unrestorable bundle was reported as shipped")
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Fatalf("the hook must not run: %v", err)
	}
}

func TestFilesRejectsKeyringThatIsNotARegularFile(t *testing.T) {
	_, src := encryptedBundle(t)
	removeKeyring(t, src)
	if err := os.Mkdir(filepath.Join(src, KeyringName), 0o700); err != nil {
		t.Fatal(err)
	}
	if files, err := Files(src); err == nil {
		t.Fatalf("a directory was accepted as the keyring: %v", files)
	}
}

func TestDirDestinationCompleteCopyNeedsNoSource(t *testing.T) {
	id, src := encryptedBundle(t)
	d := DirDestination{Path: t.TempDir()}
	if err := d.Put(t.Context(), id, src); err != nil {
		t.Fatal(err)
	}
	removeKeyring(t, src)
	if err := d.Put(t.Context(), id, src); err != nil {
		t.Fatalf("source without keyring: %v", err)
	}
	if err := os.RemoveAll(src); err != nil {
		t.Fatal(err)
	}
	if err := d.Put(t.Context(), id, src); err != nil {
		t.Fatalf("source gone: %v", err)
	}
}

func TestDirDestinationRepairsCopyWithoutKeyring(t *testing.T) {
	id, src := encryptedBundle(t)
	d := DirDestination{Path: t.TempDir()}
	if err := d.Put(t.Context(), id, src); err != nil {
		t.Fatal(err)
	}
	final := filepath.Join(d.Path, id)
	removeKeyring(t, final) // as left by a copy made without the keyring
	if err := d.Put(t.Context(), id, src); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(final, KeyringName)); err != nil {
		t.Fatalf("keyring not restored: %v", err)
	}
	// With no usable keyring on either side the retry must fail.
	removeKeyring(t, final)
	removeKeyring(t, src)
	if err := d.Put(t.Context(), id, src); err == nil {
		t.Fatal("an incomplete copy was reported as complete")
	}
}
