package archive

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The source may restart or replace its log while a restore reads it. Whatever
// is replayed must be the log the history check was made for.
func TestLiveLogChangedDuringRestore(t *testing.T) {
	const other = `{"history":"0123456789abcdef"}`
	for name, change := range map[string]func(t *testing.T, live, marker string){
		"log and marker replaced": func(t *testing.T, live, marker string) {
			replaceFile(t, live)
			replaceFile(t, marker, other)
		},
		"new history over the same log": func(t *testing.T, _, marker string) {
			replaceFile(t, marker, other)
		},
		"log replaced, marker not yet written": func(t *testing.T, live, marker string) {
			replaceFile(t, live)
		},
		"marker removed": func(t *testing.T, _, marker string) {
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.HasPrefix(name, "log ") {
				t.Skip("Windows does not let an open log be replaced, which is itself the protection")
			}
			dir := t.TempDir()
			e, a := open(t, dir, true)
			fill(t, e, 3, true)
			fill(t, e, 2, false)
			history := a.Dir()
			shut(t, e, a)

			liveChecked = func() {
				change(t, filepath.Join(dir, "beast.wal"), filepath.Join(dir, DirName, currentName))
			}
			t.Cleanup(func() { liveChecked = func() {} })
			out := filepath.Join(t.TempDir(), "w")
			r, err := BuildLog(history, filepath.Join(dir, "beast.wal"), nil, 0, Target{}, out)
			if err == nil {
				t.Fatalf("restore succeeded after the source changed: %+v", r)
			}
			if !strings.Contains(err.Error(), "changed while it was being read") {
				t.Fatalf("failed for another reason: %v", err)
			}
		})
	}
}

// replaceFile puts a new file at path, as a replaced log or marker would be. It
// keeps the old content unless one is given.
func replaceFile(t *testing.T, path string, content ...string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(content) > 0 {
		b = []byte(content[0])
	}
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}
