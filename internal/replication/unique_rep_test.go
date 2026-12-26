package replication

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/index"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestUniqueIndexOnFollower(t *testing.T) {
	dir := t.TempDir()
	open := func(name string) *api.Engine {
		e, err := api.NewEngine(filepath.Join(dir, name+".bin"), filepath.Join(dir, name+".wal"), 32)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = e.Close() })
		return e
	}
	leader, follower := open("leader"), open("follower")
	srv := NewLeaderServer(leader.WALPath())
	gs := grpc.NewServer()
	srv.RegisterService(gs)
	leader.SetCommitObserver(srv)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	follower.SetReadOnly(true)
	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = NewFollowerClient("unique-replica", follower, conn).SyncLoop(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	col, err := leader.CreateCollection("users", nil)
	if err != nil {
		t.Fatal(err)
	}
	ready := func(e *api.Engine) bool {
		infos, err := e.ListIndexes()
		return err == nil && len(infos) == 1 && infos[0].Unique && infos[0].State == api.IndexReady
	}
	if _, err := leader.CreateIndexWithOptions("u", "users", "email", index.KindString, api.IndexOptions{Unique: true}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return ready(leader) && ready(follower) })
	k1, _ := api.CollectionKey(col.Prefix, 1)
	k2, _ := api.CollectionKey(col.Prefix, 2)
	k3, _ := api.CollectionKey(col.Prefix, 3)
	doc := func(v string) []byte { return []byte(`{"email":"` + v + `"}`) }
	put := func(k uint64, v string) api.BatchOperation {
		return api.BatchOperation{Type: api.BatchOpPut, Key: k, Value: doc(v)}
	}
	for _, batch := range [][]api.BatchOperation{{put(k1, "a"), put(k2, "b")}, {put(k1, "b"), put(k2, "a")}} {
		if err := leader.BatchWrite(batch); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, func() bool { return follower.CurrentLSN() == leader.CurrentLSN() })
	if !ready(follower) {
		t.Fatal("follower index not ready after a swap")
	}
	follower.SetReadOnly(false) // promoted: it enforces from here
	cancel()
	<-done
	if err := follower.Put(k3, doc("a")); !errors.Is(err, api.ErrUniqueViolation) {
		t.Fatalf("promoted follower: %v", err)
	}
}
