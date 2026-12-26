// Package archive keeps the write-ahead log that checkpoints would otherwise
// discard, so a backup can be rolled forward to a chosen moment (ADR 0009).
//
// Layout, under <data-dir>/wal-archive:
//
//	current                     the history being written, as JSON
//	<history>/<last LSN>.wal    a closed log file, exactly as the engine wrote it
//	<history>/<last LSN>.times  "unix-ms LSN" lines: every record up to LSN was
//	                            durable by that time
//	<history>/active.times      the same for the log still being written
//
// A history is one unbroken run of LSNs. A database that was restored, re-keyed
// or run without archiving starts a new one, so logs that disagree about an LSN
// never share a directory.
package archive

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ChromaBeast/beastdb/internal/wal"
)

const (
	// DirName is the archive's directory inside the data directory.
	DirName = wal.ArchiveDirName

	currentName = wal.ArchiveCurrentName
	activeTimes = "active.times"
	segmentExt  = ".wal"
	timesExt    = ".times"
)

// Engine is what the archive needs from the database.
type Engine interface {
	CurrentLSN() uint64
	DurableLSN() uint64
	WALPath() string
	WALCipher() *wal.Cipher
	SetWALArchiver(fn func(path string, lastLSN uint64) error)
}

// current is the content of the "current" file.
type current struct {
	History string `json:"history"`
	Start   uint64 `json:"start_lsn"` // LSN before the first archived record
	Key     string `json:"key"`       // identifies the log's encryption key
}

// Archive receives closed log files from one engine.
type Archive struct {
	root string
	cur  current
	eng  Engine

	mu       sync.Mutex // guards the active.times file and lastMark
	times    *os.File
	lastMark uint64
}

// Open continues the current history in root if the engine's log follows on
// from it, starts a new one otherwise, and begins archiving. Call it before the
// engine takes writes. key identifies the engine's encryption key ("" for a
// plaintext database).
func Open(root string, eng Engine, key string) (*Archive, error) {
	a := &Archive{root: root, eng: eng}
	first, err := firstLSN(eng)
	if err != nil {
		return nil, fmt.Errorf("wal archive: read the active log: %w", err)
	}
	b, err := os.ReadFile(filepath.Join(root, currentName))
	switch {
	case err == nil:
		// A damaged file means the history is unknown; a new one is always safe.
		if json.Unmarshal(b, &a.cur) != nil || !validHistory(a.cur.History) {
			a.cur = current{}
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if a.cur.History != "" {
		covered := a.cur.Start
		segs, err := segments(a.Dir())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if len(segs) > 0 {
			covered = max(covered, segs[len(segs)-1].last)
		}
		if err != nil || a.cur.Key != key || eng.CurrentLSN() < covered || first > covered+1 {
			a.cur = current{}
		}
	}
	if a.cur.History == "" {
		var id [8]byte
		if _, err := rand.Read(id[:]); err != nil {
			return nil, err
		}
		a.cur = current{History: hex.EncodeToString(id[:]), Start: first - 1, Key: key}
		if err := os.MkdirAll(a.Dir(), 0o750); err != nil {
			return nil, err
		}
		b, _ := json.Marshal(a.cur)
		if err := writeFileSynced(filepath.Join(root, currentName), b); err != nil {
			return nil, err
		}
	}
	if a.times, err = openTimes(a.Dir()); err != nil {
		return nil, err
	}
	eng.SetWALArchiver(a.add)
	return a, nil
}

// CurrentHistory reads the history a data directory is archiving into, or ""
// if it has never archived. A current file that does not name a valid history
// is an error. Offline tools use it; a server has History.
func CurrentHistory(dataDir string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dataDir, DirName, currentName))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	var c current
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return "", err
	}
	if !validHistory(c.History) {
		return "", fmt.Errorf("invalid WAL history %q in %s", c.History, currentName)
	}
	return c.History, nil
}

// History is the id of the history being written; backups record it.
func (a *Archive) History() string { return a.cur.History }

// Dir is the current history's directory.
func (a *Archive) Dir() string { return filepath.Join(a.root, a.cur.History) }

// Close stops archiving. Call it after the engine is closed, or before the
// engine writes more than its open log can hold.
func (a *Archive) Close() error {
	a.eng.SetWALArchiver(nil)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.times.Close()
}

// add archives the log file at path, whose last record is lastLSN. The engine
// calls it under its lock just before it replaces that log, and keeps the log
// if it fails.
func (a *Archive) add(path string, lastLSN uint64) error {
	if err := placeSegment(path, filepath.Join(a.Dir(), segmentName(lastLSN))); err != nil {
		return fmt.Errorf("wal archive: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Times only make a restore by clock time more precise, so losing them is
	// not a reason to stop the log from rotating.
	a.markLocked(lastLSN, time.Now())
	_ = a.times.Close()
	active := filepath.Join(a.Dir(), activeTimes)
	_ = os.Rename(active, filepath.Join(a.Dir(), fmt.Sprintf("%020d%s", lastLSN, timesExt)))
	var err error
	a.times, err = openTimes(a.Dir())
	return err
}

// Mark records that everything durable now was durable by this moment. It is
// called about once a second, which is the precision of a restore by time.
func (a *Archive) Mark() {
	lsn := a.eng.DurableLSN() // read before the clock, never after
	a.mu.Lock()
	defer a.mu.Unlock()
	a.markLocked(lsn, time.Now())
}

func (a *Archive) markLocked(lsn uint64, now time.Time) {
	if lsn <= a.lastMark {
		return
	}
	if _, err := fmt.Fprintf(a.times, "%d %d\n", now.UnixMilli(), lsn); err == nil {
		a.lastMark = lsn
	}
}

func openTimes(dir string) (*os.File, error) {
	return os.OpenFile(filepath.Join(dir, activeTimes), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

// placeSegment makes dst the same file as src with a hard link, or a synced
// copy where links are not possible.
func placeSegment(src, dst string) error {
	if a, err := os.Stat(src); err != nil {
		return err
	} else if b, err := os.Stat(dst); err == nil {
		// Left by a crash between archiving and rotating: same history and last
		// LSN, so the same records.
		if os.SameFile(a, b) || a.Size() == b.Size() {
			return nil
		}
		return fmt.Errorf("%s already exists with other content", dst)
	}
	if os.Link(src, dst) == nil {
		syncDir(filepath.Dir(dst))
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return copySynced(in, dst)
}

// copySynced writes r to dst through a temporary file, so dst is never partial.
func copySynced(r io.Reader, dst string) error {
	tmp := dst + ".partial"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	syncDir(filepath.Dir(dst)) // the rename itself must survive a crash
	return nil
}

func writeFileSynced(path string, b []byte) error {
	return copySynced(strings.NewReader(string(b)), path)
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}

var errStop = errors.New("stop")

// firstLSN is the LSN of the active log's first record, or the next LSN to be
// assigned when it is empty.
func firstLSN(eng Engine) (uint64, error) {
	first := eng.CurrentLSN() + 1
	_, err := wal.ReplayWith(eng.WALPath(), eng.WALCipher(), func(r *wal.Record) error {
		first = r.LSN
		return errStop
	})
	if err != nil && !errors.Is(err, errStop) {
		return 0, err
	}
	return first, nil
}

type segment struct {
	last uint64
	path string
}

func segmentName(last uint64) string { return fmt.Sprintf("%020d%s", last, segmentExt) }

// segments lists dir's log files, oldest first.
func segments(dir string) ([]segment, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []segment
	for _, e := range ents {
		base, ok := strings.CutSuffix(e.Name(), segmentExt)
		if !ok {
			continue
		}
		if last, err := strconv.ParseUint(base, 10, 64); err == nil {
			out = append(out, segment{last, filepath.Join(dir, e.Name())})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].last < out[j].last })
	return out, nil
}

// mark says that every record up to lsn was durable by at.
type mark struct {
	at  time.Time
	lsn uint64
}

// marks reads every times file in dir, in LSN order. Unreadable lines (a crash
// can tear the last one) are skipped.
func marks(dir string) ([]mark, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*"+timesExt))
	if err != nil {
		return nil, err
	}
	var out []mark
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			ms, lsn, ok := strings.Cut(sc.Text(), " ")
			t, err1 := strconv.ParseInt(ms, 10, 64)
			l, err2 := strconv.ParseUint(lsn, 10, 64)
			if ok && err1 == nil && err2 == nil {
				out = append(out, mark{time.UnixMilli(t), l})
			}
		}
		err = sc.Err()
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].lsn < out[j].lsn })
	return out, nil
}

func validHistory(h string) bool {
	_, err := hex.DecodeString(h)
	return err == nil && len(h) == 16
}
