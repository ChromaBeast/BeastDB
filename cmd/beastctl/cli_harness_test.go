package main

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
	"google.golang.org/grpc"
)

// The test binary doubles as beastctl, so tests see real exit statuses and
// exactly what reaches stdout and stderr.
const asCLI = "BEASTCTL_TEST_AS_CLI"

func TestMain(m *testing.M) {
	if os.Getenv(asCLI) == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type result struct {
	code           int
	stdout, stderr string
}

func cli(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	// atexit_sleep_ms: a race-built child otherwise sleeps 1s on every exit.
	cmd.Env = append(os.Environ(), asCLI+"=1", "GORACE=atexit_sleep_ms=0",
		"BEASTDB_API_TOKEN=", "BEASTDB_TLS_CA=", "BEASTDB_TLS_CERT=", "BEASTDB_TLS_KEY=")
	var out, errOut bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run %v: %v", args, err)
	}
	return result{cmd.ProcessState.ExitCode(), out.String(), errOut.String()}
}

// testServer is a real server; the delays slow it down for --timeout tests.
type testServer struct {
	addr                    string
	unaryDelay, recordDelay atomic.Int64 // nanoseconds
}

// run runs a server command against s.
func (s *testServer) run(t *testing.T, stdin string, args ...string) result {
	t.Helper()
	at := 1 // the flags follow the command, and the action of collections and index
	if args[0] == "collections" || args[0] == "index" {
		at = 2
	}
	full := append(append(append([]string{}, args[:at]...), "--addr", s.addr), args[at:]...)
	return cli(t, stdin, full...)
}

// ok runs a command that must succeed quietly on stderr and returns stdout.
func (s *testServer) ok(t *testing.T, args ...string) string {
	t.Helper()
	r := s.run(t, "", args...)
	if r.code != 0 || r.stderr != "" {
		t.Fatalf("%v: exit %d, stderr %q", args, r.code, r.stderr)
	}
	return r.stdout
}

// fails checks the status, that stdout stayed empty, and what stderr says.
func fails(t *testing.T, r result, code int, stderr string) {
	t.Helper()
	if r.code != code || r.stdout != "" || !strings.Contains(r.stderr, stderr) {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit %d, no stdout, stderr containing %q",
			r.code, r.stdout, r.stderr, code, stderr)
	}
}

type slowStream struct {
	grpc.ServerStream
	delay *atomic.Int64
}

func (s slowStream) SendMsg(m any) error {
	time.Sleep(time.Duration(s.delay.Load()))
	return s.ServerStream.SendMsg(m)
}

func startServer(t *testing.T) *testServer {
	t.Helper()
	dir := t.TempDir()
	eng, err := api.NewEngine(filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal"), 64)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testServer{addr: lis.Addr().String()}
	srv := api.NewGRPCServer(eng,
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			select {
			case <-time.After(time.Duration(s.unaryDelay.Load())):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return next(ctx, req)
		}),
		grpc.ChainStreamInterceptor(func(impl any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			return next(impl, slowStream{ss, &s.recordDelay})
		}),
	)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = eng.Close()
	})
	return s
}
