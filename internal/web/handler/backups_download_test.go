package handler

import (
	"archive/tar"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/backup"
	"github.com/ChromaBeast/beastdb/internal/crypt"
)

// A downloaded encrypted backup must contain the keyring: without it the data
// key is lost and the backup cannot be restored, even with the master key.
func TestDownloadedEncryptedBackupIsComplete(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "master.key")
	if err := crypt.GenerateKeyFile(key); err != nil {
		t.Fatal(err)
	}
	eng, err := api.NewEngineWithOptions(filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal"), 32, api.Options{KeyFile: key})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if err := eng.Put(1, []byte("v")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "backups")
	info, err := backup.Create(eng, root, backup.KindManual, "test")
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(root, info.ID)
	files, err := backup.Files(bundle)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	streamBundle(w, bundle, info.ID, files)

	out := filepath.Join(dir, "downloaded")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	for tr := tar.NewReader(w.Body); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, filepath.Base(h.Name)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := backup.VerifyWith(out, eng.VerifyCipher()); err != nil {
		t.Fatal(err)
	}
	master, err := crypt.ReadMasterKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crypt.OpenKeyringFile(filepath.Join(out, backup.KeyringName), master); err != nil {
		t.Fatalf("the download cannot be decrypted: %v", err)
	}

	if err := os.Remove(filepath.Join(bundle, backup.KeyringName)); err != nil {
		t.Fatal(err)
	}
	if _, err := backup.Files(bundle); err == nil {
		t.Fatal("an encrypted backup without its keyring was offered as complete")
	}
}
