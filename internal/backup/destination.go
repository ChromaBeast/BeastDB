package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Destination receives a finished, verified bundle so a copy exists off the
// database host. Put must be safe to call again for the same id.
type Destination interface {
	// Kind names the implementation ("dir" or "exec"); it is shown in Studio.
	Kind() string
	// Where is a non-secret description of the target.
	Where() string
	// Put copies the bundle in bundleDir under the given backup id.
	Put(ctx context.Context, id, bundleDir string) error
}

// Files lists the files of the bundle in dir in the order to copy them: the
// manifest last, since it marks a complete bundle. An encrypted bundle without
// its keyring is an error, because no copy of it could be restored.
func Files(dir string) ([]string, error) {
	b, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("invalid manifest JSON: %w", err)
	}
	if !m.Encrypted {
		return []string{"data.bin", "manifest.json"}, nil
	}
	st, err := os.Stat(filepath.Join(dir, KeyringName))
	if err == nil && !st.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", KeyringName)
	}
	if err != nil {
		return nil, fmt.Errorf("encrypted backup cannot be restored without its keyring: %w", err)
	}
	return []string{"data.bin", KeyringName, "manifest.json"}, nil
}

// DirDestination copies bundles into a local or mounted directory (an NFS
// share, a second disk). Each bundle is staged as <id>.partial, checked
// against its manifest and renamed into place, so a reader never sees a
// half-copied bundle under its final name.
type DirDestination struct{ Path string }

func (d DirDestination) Kind() string  { return "dir" }
func (d DirDestination) Where() string { return d.Path }

func (d DirDestination) Put(ctx context.Context, id, bundleDir string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	if err := os.MkdirAll(d.Path, 0o750); err != nil {
		return err
	}
	final := filepath.Join(d.Path, id)
	// Already copied, so the source is not needed. A copy lacking the keyring it
	// needs is not complete and is replaced below.
	if _, err := Files(final); err == nil {
		return nil
	}
	files, err := Files(bundleDir)
	if err != nil {
		return err
	}
	stage := final + ".partial"
	_ = os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o750); err != nil {
		return err
	}
	fail := func(err error) error { _ = os.RemoveAll(stage); return err }
	for _, name := range files {
		if err := copyBundleFile(ctx, filepath.Join(bundleDir, name), filepath.Join(stage, name)); err != nil {
			return fail(err)
		}
	}
	// Verify the copy itself (checksum and size; page authentication needs the key).
	if _, err := Verify(stage); err != nil {
		return fail(fmt.Errorf("copy failed verification: %w", err))
	}
	if err := os.RemoveAll(final); err != nil {
		return fail(err)
	}
	if err := os.Rename(stage, final); err != nil {
		return fail(err)
	}
	return nil
}

func copyBundleFile(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, ctxReader{ctx, in}); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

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

// ExecDestination runs an operator-supplied program to ship the bundle, so
// BeastDB itself never holds cloud credentials: the program (a wrapper around
// aws, rclone, scp, ...) owns them. It is run directly, not through a shell,
// as `program <bundle-dir> <backup-id>`, with a cleaned environment (PATH and
// HOME plus BEASTDB_BACKUP_DIR and BEASTDB_BACKUP_ID) so the server's own
// settings do not leak into it. A non-zero exit means the copy failed.
type ExecDestination struct {
	Program string
	Timeout time.Duration // 0 means 30 minutes
}

func (e ExecDestination) Kind() string { return "exec" }

// Where is the program path only; arguments and environment are never shown.
func (e ExecDestination) Where() string { return e.Program }

// maxHookOutput bounds how much of the program's output is kept for errors.
const maxHookOutput = 2048

func (e ExecDestination) Put(ctx context.Context, id, bundleDir string) error {
	if !ValidID(id) {
		return ErrNotFound
	}
	// The hook ships the whole directory; refuse a bundle it could not restore.
	if _, err := Files(bundleDir); err != nil {
		return err
	}
	return e.run(ctx, bundleDir, id, "BEASTDB_BACKUP_DIR="+bundleDir, "BEASTDB_BACKUP_ID="+id)
}

// PutFile runs the program for a single file, as `program <file> <name>` with
// BEASTDB_FILE and BEASTDB_NAME set. WAL archiving uses it with its own program.
func (e ExecDestination) PutFile(ctx context.Context, path, name string) error {
	return e.run(ctx, path, name, "BEASTDB_FILE="+path, "BEASTDB_NAME="+name)
}

func (e ExecDestination) run(ctx context.Context, path, name string, env ...string) error {
	timeout := e.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, e.Program, path, name)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}, env...)
	var out limitedBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		if msg != "" {
			return fmt.Errorf("copy hook failed: %v: %s", err, msg)
		}
		return fmt.Errorf("copy hook failed: %v", err)
	}
	return nil
}

// limitedBuffer keeps the first maxHookOutput bytes and discards the rest.
type limitedBuffer struct{ b bytes.Buffer }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := maxHookOutput - l.b.Len(); room > 0 {
		l.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (l *limitedBuffer) String() string { return l.b.String() }
