package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/archive"
	"github.com/ChromaBeast/beastdb/internal/backup"
	"github.com/ChromaBeast/beastdb/internal/crypt"
)

type archivedDB struct {
	dir, bundle, wal, root string
	eng                    *api.Engine
	arch                   *archive.Archive
	opts                   api.Options
}

func openArchived(t *testing.T, dir string, opts api.Options) *archivedDB {
	t.Helper()
	d := &archivedDB{dir: dir, wal: filepath.Join(dir, "beast.wal"), root: filepath.Join(dir, archive.DirName), opts: opts}
	var err error
	if d.eng, err = api.NewEngineWithOptions(filepath.Join(dir, "beast.bin"), d.wal, 32, opts); err != nil {
		t.Fatal(err)
	}
	if d.arch, err = archive.Open(d.root, d.eng, opts.KeyFile); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.eng.Close(); _ = d.arch.Close() })
	return d
}

func (d *archivedDB) backup(t *testing.T) {
	t.Helper()
	m := backup.NewManager(d.eng, filepath.Join(d.dir, "backups"))
	m.SetWALHistory(d.arch.History())
	info, err := m.Create(backup.KindManual, "test")
	if err != nil {
		t.Fatal(err)
	}
	d.bundle = filepath.Join(d.dir, "backups", info.ID)
}

func (d *archivedDB) put(t *testing.T, from, to uint64) {
	t.Helper()
	for i := from; i <= to; i++ {
		if err := d.eng.Put(i, []byte(fmt.Sprintf("payload-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
}

func (d *archivedDB) rotate(t *testing.T) {
	t.Helper()
	if err := d.eng.RotateWAL(); err != nil {
		t.Fatal(err)
	}
}

// moment marks the log and returns a time safely after it and before any later mark.
func (d *archivedDB) moment() time.Time {
	d.arch.Mark()
	time.Sleep(3 * time.Millisecond)
	now := time.Now()
	time.Sleep(3 * time.Millisecond)
	return now
}

// restore rolls the bundle forward into a new directory and checks that keys
// 1..n are there and n+1 is not.
func (d *archivedDB) restore(t *testing.T, rf rollForward, n uint64) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "restored")
	rf.archiveDir = d.root
	if err := runRestoreNewTo(d.bundle, out, d.opts.KeyFile, rf); err != nil {
		t.Fatal(err)
	}
	openRestored(t, out, d.opts, int(n))
	e, err := api.NewEngineWithOptions(filepath.Join(out, "beast.bin"), filepath.Join(out, "beast.wal"), 32, d.opts)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if _, ok, _ := e.Get(n + 1); ok {
		t.Fatalf("record %d is past the restore point but was restored", n+1)
	}
}

func testRestoreToPoint(t *testing.T, opts api.Options) {
	d := openArchived(t, t.TempDir(), opts)
	d.put(t, 1, 20)
	d.backup(t)
	d.put(t, 21, 40)
	at40 := d.moment()
	d.put(t, 41, 60)
	d.rotate(t)
	d.put(t, 61, 80)
	at80 := d.moment()
	// The mistake a restore must be able to undo.
	if err := d.eng.BatchWrite([]api.BatchOperation{{Type: api.BatchOpDelete, Key: 1}, {Type: api.BatchOpPut, Key: 81, Value: []byte("bad")}}); err != nil {
		t.Fatal(err)
	}
	d.moment()

	d.restore(t, rollForward{target: archive.Target{Time: at40}}, 40)
	d.restore(t, rollForward{target: archive.Target{LSN: 55}}, 55)
	d.restore(t, rollForward{}, 60) // the end of the archive
	d.restore(t, rollForward{target: archive.Target{Time: at80}, liveWAL: d.wal}, 80)
	d.rotate(t)
	d.restore(t, rollForward{target: archive.Target{Time: at80}}, 80)
}

func TestRestoreToPoint(t *testing.T) { testRestoreToPoint(t, api.Options{}) }

func TestRestoreToPointEncrypted(t *testing.T) {
	key := filepath.Join(t.TempDir(), "master.key")
	if err := crypt.GenerateKeyFile(key); err != nil {
		t.Fatal(err)
	}
	testRestoreToPoint(t, api.Options{KeyFile: key})
}

func TestRestoreToPointRefusals(t *testing.T) {
	d := openArchived(t, t.TempDir(), api.Options{})
	d.put(t, 1, 5)
	early := d.moment()
	d.put(t, 6, 10)
	d.backup(t)
	for _, n := range []uint64{20, 30, 40} {
		d.put(t, n-9, n)
		d.rotate(t)
	}
	out := filepath.Join(t.TempDir(), "restored")
	try := func(target archive.Target) error {
		return runRestoreNewTo(d.bundle, out, "", rollForward{archiveDir: d.root, target: target})
	}
	if err := try(archive.Target{Time: early}); !errors.Is(err, archive.ErrBeforeBackup) {
		t.Fatalf("a point before the backup: %v", err)
	}
	if err := try(archive.Target{LSN: 41}); err == nil {
		t.Fatal("a point past the end of the archive was accepted")
	}
	newest := filepath.Join(d.arch.Dir(), fmt.Sprintf("%020d.wal", 40))
	if err := os.Rename(newest, newest+".away"); err != nil {
		t.Fatal(err)
	}
	if err := try(archive.Target{}); err == nil {
		t.Fatal("a missing newest log was not reported")
	}
	if err := os.Rename(newest+".away", newest); err != nil {
		t.Fatal(err)
	}
	mid := filepath.Join(d.arch.Dir(), fmt.Sprintf("%020d.wal", 30))
	b, err := os.ReadFile(mid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mid, b[:len(b)-7], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := try(archive.Target{}); err == nil {
		t.Fatal("a damaged log was accepted")
	}
	if err := os.Remove(mid); err != nil {
		t.Fatal(err)
	}
	if err := try(archive.Target{}); err == nil {
		t.Fatal("a missing log was accepted")
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("a refused restore left a data directory")
	}
	noStaging(t, filepath.Dir(out))
}

// Restoring over the source's own directory reads its log before replacing it,
// and the database then archives into a new history.
func TestRestoreToPointInPlace(t *testing.T) {
	dir := t.TempDir()
	d := openArchived(t, dir, api.Options{})
	d.put(t, 1, 10)
	d.backup(t)
	d.put(t, 11, 20)
	d.rotate(t)
	d.put(t, 21, 30)
	at30 := d.moment()
	d.put(t, 31, 35)
	d.moment()
	if err := d.eng.Close(); err != nil {
		t.Fatal(err)
	}
	_ = d.arch.Close()
	// Left by a restore that was killed; it must not be appended to.
	if b, err := os.ReadFile(d.wal); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(d.wal+".restore", b, 0o600); err != nil {
		t.Fatal(err)
	}
	rf := rollForward{archiveDir: d.root, liveWAL: d.wal, target: archive.Target{Time: at30}}
	if _, err := runRestoreTo(d.bundle, dir, true, "", rf); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(d.wal + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("the replaced database's old log is still there: %v", err)
	}
	r := openArchived(t, dir, api.Options{})
	if v, ok, err := r.eng.Get(30); err != nil || !ok || string(v) != "payload-30" {
		t.Fatalf("record 30: %q %v %v", v, ok, err)
	}
	if _, ok, _ := r.eng.Get(31); ok {
		t.Fatal("record 31 is past the restore point")
	}
	if r.arch.History() == d.arch.History() {
		t.Fatal("the restored database reuses the old history, whose LSNs it will repeat")
	}
}

func TestOfflineBackupCanRollForward(t *testing.T) {
	dir := t.TempDir()
	d := openArchived(t, dir, api.Options{})
	d.put(t, 1, 10)
	if err := d.eng.Close(); err != nil {
		t.Fatal(err)
	}
	_ = d.arch.Close()
	d.bundle = filepath.Join(t.TempDir(), "offline")
	if err := runBackup(filepath.Join(dir, "beast.bin"), d.wal, d.bundle); err != nil {
		t.Fatal(err)
	}
	r := openArchived(t, dir, api.Options{})
	r.bundle = d.bundle
	r.put(t, 11, 20)
	r.rotate(t)
	r.restore(t, rollForward{}, 20)
}
