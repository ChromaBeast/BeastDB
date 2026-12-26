package replication

import (
	"context"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
)

// A follower's watchers see what it applies from the leader, at the leader's
// LSNs, with batches whole.
func TestFollowerWatchEmitsReplicatedChanges(t *testing.T) {
	leader := startTNode(t, "leader", t.TempDir(), RoleLeader, "")
	follower := startTNode(t, "follower", t.TempDir(), RoleFollower, "")
	f := follower.follow(leader.addr)
	caughtUp(t, f, leader)

	w, err := follower.engine.Watch(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if err := leader.engine.Put(1, []byte("one")); err != nil {
		t.Fatal(err)
	}
	putLSN := leader.engine.CurrentLSN()
	if err := leader.engine.BatchWrite([]api.BatchOperation{
		{Type: api.BatchOpPut, Key: 2, Value: []byte("two")},
		{Type: api.BatchOpDelete, Key: 1},
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first, err := w.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if first.LSN != putLSN || len(first.Changes) != 1 || first.Changes[0].Key != 1 || string(first.Changes[0].Value) != "one" {
		t.Fatalf("first = %+v", first)
	}
	second, err := w.Next(ctx)
	if err != nil {
		t.Fatal(err)
	}
	c := second.Changes
	if second.LSN != putLSN+1 || len(c) != 2 || c[0].Key != 2 || string(c[0].Value) != "two" || c[1].Key != 1 || !c[1].Delete {
		t.Fatalf("second = %+v", second)
	}
}
