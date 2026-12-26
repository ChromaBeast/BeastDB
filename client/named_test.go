package client_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync"
	"testing"

	"github.com/ChromaBeast/beastdb/client"
	"github.com/ChromaBeast/beastdb/client/clienttest"
)

func named(t *testing.T) (*client.Client, *client.Named) {
	t.Helper()
	c := clienttest.New(t)
	_, err := c.CreateCollection(context.Background(), "docs")
	check(t, err)
	return c, c.Named("docs")
}

func listIDs(t *testing.T, n *client.Named, o client.ListOptions) []string {
	t.Helper()
	var ids []string
	for d, err := range n.List(context.Background(), o) {
		check(t, err)
		ids = append(ids, d.ID)
	}
	return ids
}

func TestNamedCRUD(t *testing.T) {
	c, n := named(t)
	ctx := context.Background()
	_, err := n.Get(ctx, "a")
	wantErr(t, err, client.ErrNotFound)
	wantErr(t, n.Delete(ctx, "a"), client.ErrNotFound)

	// Every value shape survives a round trip.
	for i, v := range [][]byte{
		[]byte(`{ "n": 1, "s": "<&>" }`), []byte(`[1,2]`), []byte(`"str"`), []byte(`null`),
		[]byte("plain text"), {0, 255, 1}, {},
	} {
		id := `id "<` + strconv.Itoa(i) + `>" é` + "\u2028"
		check(t, n.Create(ctx, id, v))
		got, err := n.Get(ctx, id)
		check(t, err)
		if !bytes.Equal(got, v) {
			t.Fatalf("round trip %q -> %q", v, got)
		}
		check(t, n.Delete(ctx, id))
	}

	check(t, n.Create(ctx, "a", []byte("1")))
	wantErr(t, n.Create(ctx, "a", []byte("2")), client.ErrPreconditionFailed)
	check(t, n.Put(ctx, "a", []byte("3")))
	check(t, n.Put(ctx, "b", []byte("4")))
	got, err := n.Get(ctx, "a")
	check(t, err)
	if string(got) != "3" {
		t.Fatalf("got %s", got)
	}
	ids := listIDs(t, n, client.ListOptions{})
	slices.Sort(ids)
	if !slices.Equal(ids, []string{"a", "b"}) || len(listIDs(t, n, client.ListOptions{Limit: 1})) != 1 {
		t.Fatalf("list %v", ids)
	}
	for range n.List(ctx, client.ListOptions{}) {
		break
	}
	stop := errors.New("stop")
	wantErr(t, n.Update(ctx, "a", func([]byte, bool) ([]byte, error) { return nil, stop }), stop)

	if n.Put(ctx, "", nil) == nil || n.Put(ctx, "\xff", nil) == nil {
		t.Fatal("bad ID accepted")
	}
	wantErr(t, c.Named("missing").Put(ctx, "a", nil), client.ErrNotFound)
}

func TestNamedKeyAndIndexes(t *testing.T) {
	c, n := named(t)
	ctx := context.Background()
	check(t, c.CreateIndex(ctx, client.IndexSpec{Name: "age", Collection: "docs", Field: "value.age", Type: client.IntIndex}))
	check(t, c.CreateIndex(ctx, client.IndexSpec{Name: "id", Collection: "docs", Field: "id", Type: client.StringIndex}))
	check(t, n.Put(ctx, "young", []byte(`{"age":5}`)))
	check(t, n.Put(ctx, "<old>", []byte("{\"age\":50}\n")))
	waitReady(t, c, "age")
	waitReady(t, c, "id")
	if got := listIDs(t, n, client.ListOptions{Filter: client.AtLeast("age", client.Int(18))}); !slices.Equal(got, []string{"<old>"}) {
		t.Fatalf("by field: %v", got)
	}
	if got := listIDs(t, n, client.ListOptions{Filter: client.Equal("id", client.String("<old>"))}); !slices.Equal(got, []string{"<old>"}) {
		t.Fatalf("by id: %v", got)
	}

	cols, err := c.ListCollections(ctx)
	check(t, err)
	key, err := cols[0].Key(client.HashID("young"))
	check(t, err)
	raw, err := c.Get(ctx, key)
	check(t, err)
	if string(raw) != `{"id":"young","value":{"age":5}}` {
		t.Fatalf("envelope %s", raw)
	}
	// SHA-256("abc") starts ba7816bf8f01cfea.
	if client.HashID("abc") != 0xba7816bf8f01cf {
		t.Fatalf("hash %x", client.HashID("abc"))
	}
}

func TestNamedCollision(t *testing.T) {
	c, n := named(t)
	ctx := context.Background()
	client.SetHash(c, func(string) uint64 { return 42 })
	check(t, n.Create(ctx, "first", []byte("1")))
	wantErr(t, n.Create(ctx, "second", []byte("2")), client.ErrCollision)
	wantErr(t, n.Put(ctx, "second", []byte("2")), client.ErrCollision)
	wantErr(t, n.Update(ctx, "second", func([]byte, bool) ([]byte, error) {
		t.Error("fn ran for a colliding ID")
		return nil, nil
	}), client.ErrCollision)
	_, err := n.Get(ctx, "second")
	wantErr(t, err, client.ErrCollision)
	wantErr(t, n.Delete(ctx, "second"), client.ErrCollision)
	got, err := n.Get(ctx, "first")
	check(t, err)
	if string(got) != "1" {
		t.Fatalf("overwritten: %s", got)
	}
}

func TestNamedForeignRecord(t *testing.T) {
	c, n := named(t)
	ctx := context.Background()
	client.SetHash(c, func(string) uint64 { return 7 })
	cols, err := c.ListCollections(ctx)
	check(t, err)
	key, err := cols[0].Key(7)
	check(t, err)
	check(t, c.Put(ctx, key, []byte(`{"id":"a"}`)))
	wantErr(t, n.Put(ctx, "a", nil), client.ErrNotEnvelope)
	wantErr(t, n.Create(ctx, "a", nil), client.ErrNotEnvelope)
	reported := false
	for _, err := range n.List(ctx, client.ListOptions{}) {
		reported = true
		wantErr(t, err, client.ErrNotEnvelope)
	}
	if !reported {
		t.Fatal("List did not report the foreign record")
	}
	// A repeated member is foreign too: indexes and Named would read it differently.
	check(t, c.Put(ctx, key, []byte(`{"id":"b","id":"a","value":1}`)))
	_, err = n.Get(ctx, "a")
	wantErr(t, err, client.ErrNotEnvelope)
}

func TestNamedConcurrency(t *testing.T) {
	_, n := named(t)
	ctx := context.Background()
	const writers = 16
	run := func(f func(i int)) {
		var wg sync.WaitGroup
		for i := range writers {
			wg.Go(func() { f(i) })
		}
		wg.Wait()
	}

	var mu sync.Mutex
	var winners []int
	run(func(i int) {
		err := n.Create(ctx, "one", []byte(strconv.Itoa(i)))
		if err == nil {
			mu.Lock()
			winners = append(winners, i)
			mu.Unlock()
		} else if !errors.Is(err, client.ErrPreconditionFailed) {
			t.Error(err)
		}
	})
	if len(winners) != 1 {
		t.Fatalf("winners %v", winners)
	}
	got, err := n.Get(ctx, "one")
	check(t, err)
	if string(got) != strconv.Itoa(winners[0]) {
		t.Fatalf("value %s, winner %d", got, winners[0])
	}

	run(func(int) { // no lost increments
		err := n.Update(ctx, "count", func(old []byte, exists bool) ([]byte, error) {
			v := 0
			if exists {
				v, _ = strconv.Atoi(string(old))
			}
			return []byte(strconv.Itoa(v + 1)), nil
		})
		if err != nil {
			t.Error(err)
		}
	})
	got, err = n.Get(ctx, "count")
	check(t, err)
	if string(got) != strconv.Itoa(writers) {
		t.Fatalf("count %s", got)
	}
}
