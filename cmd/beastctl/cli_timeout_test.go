package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestTimeoutBoundsConnect(t *testing.T) {
	// Accepts TCP connections (in the backlog) and never answers.
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	s := &testServer{addr: lis.Addr().String()}

	start := time.Now()
	fails(t, s.run(t, "", "get", "--key", "1", "--timeout", "300ms"), 1, "could not connect")
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("took %v, so --timeout did not bound the connect", took)
	}
}

func TestTimeoutBoundsEachCall(t *testing.T) {
	s := startServer(t)
	file := filepath.Join(t.TempDir(), "in.json")
	if err := os.WriteFile(file, []byte(`[{"key":1,"value":1}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.unaryDelay.Store(int64(time.Minute))
	for _, args := range [][]string{
		{"ping"},
		{"get", "--key", "1"},
		{"put", "--key", "1", "--value", "x"},
		{"delete", "--key", "1"},
		{"collections", "list"},
		{"index", "list"},
		{"scan", "--index", "i", "--eq", "1"},
		{"import", "--file", file},
		{"seed", "--file", file},
	} {
		t.Run(args[0], func(t *testing.T) {
			r := s.run(t, "", append(args, "--timeout", "500ms")...)
			if args[0] == "import" || args[0] == "seed" {
				r.stdout = "" // they announce the batch before sending it
			}
			fails(t, r, 1, "DeadlineExceeded")
		})
	}
}

func TestTimeoutAppliesPerRecordInScanAndExport(t *testing.T) {
	s := startServer(t)
	const n = 8
	for i := 1; i <= n; i++ {
		s.ok(t, "put", "--key", strconv.Itoa(i), "--value", "1")
	}
	out := filepath.Join(t.TempDir(), "out.json")

	// Each record is well inside the timeout; all of them together are not.
	s.recordDelay.Store(int64(250 * time.Millisecond))
	start := time.Now()
	expect(t, s.ok(t, "scan", "--limit", "8", "--timeout", "1500ms"),
		"1\t1\n2\t1\n3\t1\n4\t1\n5\t1\n6\t1\n7\t1\n8\t1\n(8 records)\n")
	s.ok(t, "export", "--out", out, "--timeout", "1500ms")
	if took := time.Since(start); took < 3*time.Second {
		t.Fatalf("took %v: the server was not slow enough to test anything", took)
	}
	var records []DumpRecord
	b, err := os.ReadFile(out)
	if err == nil {
		err = json.Unmarshal(b, &records)
	}
	if err != nil || len(records) != n {
		t.Fatalf("export: %d records, %v", len(records), err)
	}

	s.recordDelay.Store(int64(3 * time.Second))
	fails(t, s.run(t, "", "scan", "--timeout", "500ms"), 1, "no record received within 500ms")
	r := s.run(t, "", "export", "--out", out, "--timeout", "500ms")
	fails(t, r, 1, "no record received within 500ms")
}
