package main

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/api"
)

const binary = "\x00\xff\xfe raw\n"

func expect(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPutSourcesAndGetFormats(t *testing.T) {
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "v")
	empty := filepath.Join(t.TempDir(), "empty")
	for path, content := range map[string]string{file: binary, empty: ""} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(binary))

	for name, c := range map[string]struct {
		stdin, want string
		flags       []string
	}{
		"literal":      {want: `{"a":"<b>"}`, flags: []string{"--value", `{"a":"<b>"}`}},
		"file":         {want: binary, flags: []string{"--value-file", file}},
		"stdin":        {stdin: binary, want: binary, flags: []string{"--value-file", "-"}},
		"base64":       {want: binary, flags: []string{"--value-base64", b64}},
		"empty value":  {want: "", flags: []string{"--value", ""}},
		"empty file":   {want: "", flags: []string{"--value-file", empty}},
		"empty stdin":  {want: "", flags: []string{"--value-file", "-"}},
		"empty base64": {want: "", flags: []string{"--value-base64="}},
	} {
		t.Run(name, func(t *testing.T) {
			r := s.run(t, c.stdin, append([]string{"put", "--key", "7"}, c.flags...)...)
			if r.code != 0 || r.stderr != "" {
				t.Fatalf("put: exit %d, %q", r.code, r.stderr)
			}
			expect(t, r.stdout, "✅ Stored key 7 in partition 0x00.\n")
			// --value-only is the bytes and nothing else.
			expect(t, s.ok(t, "get", "--key", "7", "--value-only"), c.want)
		})
	}

	// A key above 2^53 stays exact because it is a string.
	const big = "9223372036854775809"
	expect(t, s.ok(t, "put", "--key", big, "--value", `<é>`, "--json"), `{"key":"`+big+`","stored":true}`+"\n")
	expect(t, s.ok(t, "get", "--key", big, "--json"), `{"key":"`+big+`","value":"<é>"}`+"\n")
	expect(t, s.ok(t, "get", "--key", big),
		"🔑 Key:       9223372036854775809 (0x8000000000000001)\n📦 Partition: 0x80 (128)\n📄 Value:\n<é>\n")
	s.ok(t, "put", "--key", "8", "--value-base64", b64)
	expect(t, s.ok(t, "get", "--key", "8", "--json"), `{"key":"8","value_base64":"`+b64+`"}`+"\n")
	s.ok(t, "put", "--key", "9", "--value", "")
	expect(t, s.ok(t, "get", "--key", "9", "--json"), `{"key":"9","value":""}`+"\n")
}

func TestPutRejectsBadValueFlags(t *testing.T) {
	s := startServer(t)
	huge := filepath.Join(t.TempDir(), "huge")
	if err := os.WriteFile(huge, make([]byte, api.MaxValueSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		stderr string
		flags  []string
	}{
		"none":             {"exactly one of", nil},
		"value and file":   {"exactly one of", []string{"--value", "a", "--value-file", "-"}},
		"value and base64": {"exactly one of", []string{"--value", "", "--value-base64", ""}},
		"file and base64":  {"exactly one of", []string{"--value-file", "-", "--value-base64", "YQ=="}},
		"all three":        {"exactly one of", []string{"--value", "a", "--value-file", "-", "--value-base64", "YQ=="}},
		"bad base64":       {"--value-base64", []string{"--value-base64", "!!"}},
		"missing file":     {"--value-file", []string{"--value-file", huge + ".none"}},
		"too large":        {"limit", []string{"--value-file", huge}},
	} {
		t.Run(name, func(t *testing.T) {
			fails(t, s.run(t, "", append([]string{"put", "--key", "1"}, c.flags...)...), 1, c.stderr)
		})
	}
	fails(t, s.run(t, "", "get", "--key", "1"), 2, "key 1 not found") // nothing was written
}

func TestMissingKeysExit2(t *testing.T) {
	s := startServer(t)
	for _, args := range [][]string{
		{"get", "--key", "5"},
		{"get", "--key", "5", "--json"},
		{"get", "--key", "5", "--value-only"},
		{"delete", "--key", "5"},
		{"delete", "--key", "5", "--json"},
	} {
		fails(t, s.run(t, "", args...), 2, "Error: key 5 not found")
	}

	s.ok(t, "put", "--key", "5", "--value", "x")
	expect(t, s.ok(t, "delete", "--key", "5"), "🗑 Deleted key 5.\n")
	fails(t, s.run(t, "", "delete", "--key", "5"), 2, "not found")
	s.ok(t, "put", "--key", "5", "--value", "") // an empty record exists
	expect(t, s.ok(t, "delete", "--key", "5", "--json"), `{"key":"5","deleted":true}`+"\n")
}

func TestOtherErrorsExit1(t *testing.T) {
	s := startServer(t)
	system := "360287970189639680" // partition 0x05 is reserved
	fails(t, s.run(t, "", "get", "--key", system), 1, "PermissionDenied")
	fails(t, s.run(t, "", "delete", "--key", system), 1, "PermissionDenied")
	fails(t, s.run(t, "", "get", "--key", "1", "--json", "--value-only"), 1, "only one of")
	fails(t, s.run(t, "", "collections", "create", "--name", "a", "--json"), 1, "only supported with list")
	fails(t, s.run(t, "", "index", "drop", "--name", "a", "--json"), 1, "only supported with list")
	// The flag package would exit 2, which is reserved for "not found".
	fails(t, s.run(t, "", "get", "--no-such-flag"), 1, "flag provided but not defined")
	fails(t, s.run(t, "", "get", "--key", "abc"), 1, "invalid value")
	fails(t, s.run(t, "", "ping", "--timeout", "soon"), 1, "invalid value")
	fails(t, s.run(t, "", "ping", "--timeout", "0s"), 1, "--timeout must be positive")
	fails(t, cli(t, "", "verify", "--bogus"), 1, "flag provided but not defined")
	fails(t, cli(t, "", "collections"), 1, "Usage:")
	fails(t, cli(t, "", "nonsense"), 1, "Unknown command")
}

func TestHelp(t *testing.T) {
	r := cli(t, "", "help")
	for _, want := range []string{"Exit status:", "2  get or delete of a key that does not exist", "--value-file", "--timeout", "--json"} {
		if r.code != 0 || !strings.Contains(r.stdout, want) {
			t.Errorf("help: exit %d, missing %q", r.code, want)
		}
	}
	r = cli(t, "", "get", "-h")
	if r.code != 0 || !strings.Contains(r.stderr, "default 10s") {
		t.Errorf("get -h: exit %d, %q", r.code, r.stderr)
	}
}

func TestPingAndListsAndScan(t *testing.T) {
	s := startServer(t)

	if out := s.ok(t, "ping"); !strings.Contains(out, "is healthy") {
		t.Errorf("ping: %q", out)
	}
	ping := regexp.MustCompile(`^\{"address":"` + regexp.QuoteMeta(s.addr) + `","healthy":true,"latency_us":\d+\}\n$`)
	if out := s.ok(t, "ping", "--json"); !ping.MatchString(out) {
		t.Errorf("ping --json: %q", out)
	}

	expect(t, s.ok(t, "collections", "list", "--json"), `{"collections":[]}`+"\n")
	expect(t, s.ok(t, "index", "list", "--json"), `{"indexes":[]}`+"\n")
	expect(t, s.ok(t, "scan", "--json"), "")
	expect(t, s.ok(t, "scan"), "(0 records)\n")

	s.ok(t, "collections", "create", "--name", "users", "--prefix", "1")
	s.ok(t, "index", "create", "--name", "by-age", "--collection", "users", "--field", "age", "--type", "int")
	const k1, k2 = "72057594037927937", "72057594037927938" // prefix 1
	s.ok(t, "put", "--key", k1, "--value", `{"age":20}`)
	s.ok(t, "put", "--key", k2, "--value", `{"age":30}`)
	s.ok(t, "put", "--key", "3", "--value-base64", "/w==")

	cols := regexp.MustCompile(`^\{"collections":\[\{"name":"users","prefix":1,"created_at":\d+\}\]\}\n$`)
	if out := s.ok(t, "collections", "list", "--json"); !cols.MatchString(out) {
		t.Errorf("collections list --json: %q", out)
	}

	var list struct{ Indexes []map[string]any }
	for list.Indexes == nil || list.Indexes[0]["state"] != "ready" {
		if err := json.Unmarshal([]byte(s.ok(t, "index", "list", "--json")), &list); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]any{"name": "by-age", "collection": "users", "prefix": 1.0, "field": "age", "type": "int", "entries": 2.0, "skipped": 0.0} {
		if got := list.Indexes[0][name]; got != want {
			t.Errorf("index %s = %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"examined", "created_at"} {
		if _, ok := list.Indexes[0][name]; !ok {
			t.Errorf("index list --json lacks %s", name)
		}
	}

	r1 := `{"key":"` + k1 + `","value":"{\"age\":20}"}` + "\n"
	// The server also returns its catalog records (partition 0xFF) from a full
	// scan, so stop at the last user key.
	r2 := `{"key":"` + k2 + `","value":"{\"age\":30}"}` + "\n"
	expect(t, s.ok(t, "scan", "--json", "--end", k2), `{"key":"3","value_base64":"/w=="}`+"\n"+r1+r2)
	expect(t, s.ok(t, "scan", "--json", "--index", "by-age", "--gte", "25"), r2)
	expect(t, s.ok(t, "scan", "--json", "--index", "by-age", "--eq", "20"), r1)
	expect(t, s.ok(t, "scan", "--start", k2, "--end", k2), k2+"\t{\"age\":30}\n(1 records)\n")
	fails(t, s.run(t, "", "scan", "--json", "--index", "absent", "--eq", "1"), 1, "not found")
}

// Key 0 is valid, so leaving --key out must fail rather than act on it.
func TestCLIKeyIsRequired(t *testing.T) {
	for _, args := range [][]string{
		{"get", "--addr", "127.0.0.1:1"},
		{"put", "--addr", "127.0.0.1:1", "--value", "v"},
		{"delete", "--addr", "127.0.0.1:1"},
	} {
		if r := cli(t, "", args...); r.code != 1 || !strings.Contains(r.stderr, "--key is required") {
			t.Errorf("%v: exit %d, stderr %q", args, r.code, r.stderr)
		}
	}
}
