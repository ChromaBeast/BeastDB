package api

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type watchRig struct {
	engine *Engine
	server *GRPCServer
	client beastv1.BeastDBServiceClient
}

func newWatchRig(t *testing.T, opts ...grpc.ServerOption) watchRig {
	t.Helper()
	dir := t.TempDir()
	engine, err := NewEngine(filepath.Join(dir, "w.bin"), filepath.Join(dir, "w.wal"), 64)
	if err != nil {
		t.Fatal(err)
	}
	server := NewGRPCServer(engine, opts...)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(lis) }()
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()), MessageSizeDialOption(),
		// A fixed window, so a client that does not read stalls the server soon.
		grpc.WithInitialWindowSize(64<<10))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		server.Stop()
		_ = engine.Close()
	})
	return watchRig{engine, server, beastv1.NewBeastDBServiceClient(conn)}
}

// watch opens a stream and consumes the initial event.
func (r watchRig) watch(t *testing.T, ctx context.Context, start, end uint64) grpc.ServerStreamingClient[beastv1.WatchEvent] {
	t.Helper()
	stream, err := r.client.Watch(ctx, &beastv1.WatchRequest{StartKey: start, EndKey: end})
	if err != nil {
		t.Fatal(err)
	}
	first := recvEvent(t, stream)
	if len(first.Changes) != 0 || first.Lsn != r.engine.CurrentLSN() {
		t.Fatalf("initial event = %v, want empty at LSN %d", first, r.engine.CurrentLSN())
	}
	return stream
}

func recvEvent(t *testing.T, stream grpc.ServerStreamingClient[beastv1.WatchEvent]) *beastv1.WatchEvent {
	t.Helper()
	ev, err := stream.Recv()
	if err != nil {
		t.Fatalf("recv: %v", err)
	}
	return ev
}

func testContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// describe renders an event's changes compactly, for comparison.
func describe(ev *beastv1.WatchEvent) []string {
	out := []string{}
	for _, c := range ev.Changes {
		if c.OpType == beastv1.BatchOpType_BATCH_OP_TYPE_DELETE {
			out = append(out, fmt.Sprintf("del %d %q", c.Key, c.Value))
		} else {
			out = append(out, fmt.Sprintf("put %d %q", c.Key, c.Value))
		}
	}
	return out
}

func waitForWatchers(t *testing.T, e *Engine, n int32) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); e.watch.count.Load() != n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("watchers = %d, want %d", e.watch.count.Load(), n)
		}
	}
}

func TestWatchReplayMatchesDatabaseUnderConcurrentWriters(t *testing.T) {
	r := newWatchRig(t)
	stream := r.watch(t, testContext(t), 0, 0)

	const writers, writes, keys = 8, 60, 16
	var wg sync.WaitGroup
	for n := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(n)))
			for i := range writes {
				k, v := uint64(1+rng.Intn(keys)), []byte(fmt.Sprintf("%d-%d", n, i))
				var err error
				switch rng.Intn(3) {
				case 0:
					err = r.engine.Put(k, v)
				case 1:
					err = r.engine.DeleteIf(k, Condition{})
				default:
					err = r.engine.BatchWrite([]BatchOperation{
						{Type: BatchOpPut, Key: k, Value: v},
						{Type: BatchOpDelete, Key: k%keys + 1},
					})
				}
				if err != nil {
					t.Errorf("write: %v", err)
				}
				// Reuse of the caller's buffer must not reach watchers.
				for j := range v {
					v[j] = 'x'
				}
			}
		}()
	}

	replay := map[uint64]string{}
	last := uint64(0)
	for i := range writers * writes { // each write is one record, so one event
		ev := recvEvent(t, stream)
		if ev.Lsn <= last {
			t.Fatalf("event %d: LSN %d after %d", i, ev.Lsn, last)
		}
		last = ev.Lsn
		for _, c := range ev.Changes {
			if c.OpType == beastv1.BatchOpType_BATCH_OP_TYPE_DELETE {
				delete(replay, c.Key)
			} else {
				replay[c.Key] = string(c.Value)
			}
		}
	}
	wg.Wait()
	if last != r.engine.CurrentLSN() {
		t.Fatalf("last event LSN %d, engine at %d", last, r.engine.CurrentLSN())
	}
	stored := map[uint64]string{}
	for k := uint64(1); k <= keys; k++ {
		if v, ok, err := r.engine.Get(k); err != nil {
			t.Fatal(err)
		} else if ok {
			stored[k] = string(v)
		}
	}
	if !reflect.DeepEqual(replay, stored) {
		t.Fatalf("replay differs from database:\n%v\n%v", replay, stored)
	}
}

func TestWatchBatchesArriveWholeAndRangeFiltered(t *testing.T) {
	r := newWatchRig(t)
	ctx := testContext(t)
	all := r.watch(t, ctx, 0, 0)
	ranged := r.watch(t, ctx, 10, 20)
	open := r.watch(t, ctx, 20, 0)

	if err := r.engine.BatchWrite([]BatchOperation{
		{Type: BatchOpPut, Key: 9, Value: []byte("a")},
		{Type: BatchOpPut, Key: 10, Value: []byte("b")},
		{Type: BatchOpDelete, Key: 20, Value: []byte("ignored")},
		{Type: BatchOpPut, Key: 21, Value: []byte("c")},
		{Type: BatchOpPut, Key: ^uint64(0), Value: nil},
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.Put(1, []byte("outside")); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.Put(15, []byte("inside")); err != nil {
		t.Fatal(err)
	}

	max := fmt.Sprintf(`put %d ""`, ^uint64(0))
	check := func(stream grpc.ServerStreamingClient[beastv1.WatchEvent], want ...string) {
		t.Helper()
		if got := describe(recvEvent(t, stream)); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	check(all, `put 9 "a"`, `put 10 "b"`, `del 20 ""`, `put 21 "c"`, max)
	check(ranged, `put 10 "b"`, `del 20 ""`)
	check(ranged, `put 15 "inside"`) // the put of key 1 emitted nothing
	check(open, `del 20 ""`, `put 21 "c"`, max)
}

func TestWatchEmitsNothingForRejectedWrites(t *testing.T) {
	r := newWatchRig(t)
	ctx := testContext(t)
	if err := r.engine.Put(1, []byte("v")); err != nil {
		t.Fatal(err)
	}
	stream := r.watch(t, ctx, 0, 0)

	absent := &beastv1.Condition{Kind: beastv1.ConditionKind_CONDITION_KIND_ABSENT}
	if _, err := r.client.Put(ctx, &beastv1.PutRequest{Key: 1, Value: []byte("no"), Condition: absent}); status.Code(err) != codes.Aborted {
		t.Fatalf("put: %v", err)
	}
	if _, err := r.client.BatchWrite(ctx, &beastv1.BatchWriteRequest{
		Operations: []*beastv1.BatchOperation{{OpType: beastv1.BatchOpType_BATCH_OP_TYPE_PUT, Key: 2, Value: []byte("no")}},
		Conditions: []*beastv1.KeyCondition{{Key: 1, Condition: absent}},
	}); status.Code(err) != codes.Aborted {
		t.Fatalf("batch: %v", err)
	}
	r.engine.SetReadOnly(true)
	if _, err := r.client.Delete(ctx, &beastv1.DeleteRequest{Key: 1}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("delete on read-only: %v", err)
	}
	if err := r.engine.Put(3, []byte("no")); !errors.Is(err, ErrReadOnlyReplica) {
		t.Fatalf("put on read-only: %v", err)
	}
	r.engine.SetReadOnly(false)
	if err := r.engine.Put(4, []byte("yes")); err != nil {
		t.Fatal(err)
	}
	if got := describe(recvEvent(t, stream)); !reflect.DeepEqual(got, []string{`put 4 "yes"`}) {
		t.Fatalf("got %v", got)
	}
}

func TestWatchShowsNothingBeforeSyncAndNothingAfterFailedSync(t *testing.T) {
	e, _, _ := stageEngine(t)
	defer e.Close()
	w, err := e.Watch(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	entered, release := make(chan struct{}), make(chan struct{})
	e.syncHook = func() { close(entered); <-release }
	done := make(chan error, 1)
	go func() { done <- e.Put(1, []byte("v")) }()
	<-entered
	if len(w.ch) != 0 {
		t.Fatal("event published before the group was applied")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if set, err := w.Next(testContext(t)); err != nil || set.Changes[0].Key != 1 {
		t.Fatalf("%v %v", set, err)
	}

	e.syncHook = nil
	_ = e.wal.Close() // makes the next append or fsync fail
	if err := e.Put(2, []byte("v")); err == nil {
		t.Fatal("write on a closed log succeeded")
	}
	if len(w.ch) != 0 {
		t.Fatal("a failed write was published")
	}
	if _, err := e.Watch(0, 0); err == nil {
		t.Fatal("subscribed to a halted engine")
	}
}

func TestWatchHidesSystemPartition(t *testing.T) {
	r := newWatchRig(t)
	ctx := testContext(t)
	system := uint64(SystemPartition)<<56 | 1
	all := r.watch(t, ctx, 0, 0)
	r.watch(t, ctx, system, system)

	if err := r.engine.Put(system, []byte("secret")); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.BatchWrite([]BatchOperation{
		{Type: BatchOpPut, Key: system, Value: []byte("secret")},
		{Type: BatchOpPut, Key: 1, Value: []byte("public")},
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.DeleteIf(system, Condition{}); err != nil {
		t.Fatal(err)
	}
	if err := r.engine.Put(2, []byte("next")); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`put 1 "public"`, `put 2 "next"`} {
		if got := describe(recvEvent(t, all)); !reflect.DeepEqual(got, []string{want}) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	e := r.engine
	e.watch.mu.Lock()
	defer e.watch.mu.Unlock()
	for w := range e.watch.watchers {
		if w.start == system && (len(w.ch) != 0 || w.queued.Load() != 0) {
			t.Fatal("system key queued for a watcher")
		}
	}
}

func TestSlowWatcherIsDisconnectedWhileWritesContinue(t *testing.T) {
	r := newWatchRig(t)
	r.engine.watch.maxEvents = 4
	ctx := testContext(t)
	stream := r.watch(t, ctx, 0, 0) // then never read while writing

	// Far more than gRPC's flow-control window, so the handler's Send blocks.
	value := make([]byte, 64<<10)
	const writes = 40
	for i := range writes {
		if err := r.engine.Put(uint64(i+1), value); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	waitForWatchers(t, r.engine, 0)
	received := 0
	for {
		ev, err := stream.Recv()
		if err != nil {
			if status.Code(err) != codes.ResourceExhausted {
				t.Fatalf("stream ended with %v", err)
			}
			break
		}
		// What did arrive has no gap.
		if received++; ev.Changes[0].Key != uint64(received) {
			t.Fatalf("event %d carries key %d", received, ev.Changes[0].Key)
		}
	}
	if received >= writes {
		t.Fatal("nothing was dropped")
	}
}

func TestWatcherByteLimit(t *testing.T) {
	e, _, _ := stageEngine(t)
	defer e.Close()
	e.watch.maxBytes = 1000
	w, err := e.Watch(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := e.Put(1, make([]byte, 600)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.Next(context.Background()); !errors.Is(err, ErrWatchOverflow) {
		t.Fatalf("got %v", err)
	}
	if e.watch.count.Load() != 0 {
		t.Fatal("watcher still registered")
	}
}

func TestCancelledWatchFreesItsSubscription(t *testing.T) {
	r := newWatchRig(t)
	ctx, cancel := context.WithCancel(testContext(t))
	r.watch(t, ctx, 0, 0)
	r.watch(t, ctx, 5, 9)
	waitForWatchers(t, r.engine, 2)
	cancel()
	waitForWatchers(t, r.engine, 0)
}

func TestWatchRejectsInvertedRange(t *testing.T) {
	r := newWatchRig(t)
	stream, err := r.client.Watch(testContext(t), &beastv1.WatchRequest{StartKey: 2, EndKey: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("got %v", err)
	}
}

func stopWithin(t *testing.T, s *GRPCServer, d time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { s.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatal("GracefulStop hung")
	}
}

func TestGracefulStopEndsIdleWatch(t *testing.T) {
	r := newWatchRig(t)
	stream := r.watch(t, testContext(t), 0, 0)
	stopWithin(t, r.server, 3*time.Second) // well before the forced stop
	if _, err := stream.Recv(); status.Code(err) != codes.Unavailable {
		t.Fatalf("got %v", err)
	}
	waitForWatchers(t, r.engine, 0)
}

func TestGracefulStopDoesNotHangOnStalledWatch(t *testing.T) {
	r := newWatchRig(t)
	r.server.drainTimeout = 200 * time.Millisecond
	r.watch(t, testContext(t), 0, 0) // never read again
	for i := range 20 {
		if err := r.engine.Put(uint64(i+1), make([]byte, 64<<10)); err != nil {
			t.Fatal(err)
		}
	}
	stopWithin(t, r.server, 5*time.Second)
	waitForWatchers(t, r.engine, 0)
}

func TestEngineCloseEndsWatchers(t *testing.T) {
	e, _, _ := stageEngine(t)
	defer e.Close()
	w, err := e.Watch(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Next(context.Background()); !errors.Is(err, ErrEngineClosed) {
		t.Fatalf("got %v", err)
	}
	w.Close()
	if _, err := e.Watch(0, 0); err == nil {
		t.Fatal("subscribed to a closed engine")
	}
}

func TestWatchRoles(t *testing.T) {
	tokens := fakeRoleValidator{"v": RoleViewer, "w": RoleWriter, "a": RoleAdmin, "r": RoleReplication, "x": "bogus"}
	auth := NewAuthInterceptor("", tokens)
	r := newWatchRig(t, grpc.ChainStreamInterceptor(auth.Stream()))
	for token, want := range map[string]codes.Code{
		"v": codes.OK, "w": codes.OK, "a": codes.OK,
		"r": codes.PermissionDenied, "x": codes.PermissionDenied, "nope": codes.Unauthenticated, "": codes.Unauthenticated,
	} {
		ctx := testContext(t)
		if token != "" {
			ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+token)
		}
		stream, err := r.client.Watch(ctx, &beastv1.WatchRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Recv(); status.Code(err) != want {
			t.Errorf("token %q: got %v, want %v", token, err, want)
		}
	}
}
