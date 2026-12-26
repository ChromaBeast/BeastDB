package client_test

import (
	"context"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/client"
	"github.com/ChromaBeast/beastdb/client/clienttest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func waitReady(t *testing.T, c *client.Client, name string) client.IndexInfo {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		list, err := c.ListIndexes(context.Background())
		check(t, err)
		for _, i := range list {
			if i.Name == name && i.Ready {
				return i
			}
		}
	}
	t.Fatalf("index %s never became ready", name)
	return client.IndexInfo{}
}

func TestCollections(t *testing.T) {
	c, ctx := clienttest.New(t), context.Background()
	users, err := c.CreateCollection(ctx, "users")
	check(t, err)
	fixed, err := c.CreateCollection(ctx, "fixed", client.WithPrefix(0x80))
	check(t, err)
	if fixed.Prefix != 0x80 || users.CreatedAt.IsZero() {
		t.Fatalf("%+v %+v", users, fixed)
	}
	_, err = c.CreateCollection(ctx, "users")
	wantErr(t, err, client.ErrAlreadyExists)
	list, err := c.ListCollections(ctx)
	check(t, err)
	if len(list) != 2 || list[0].Name != "users" || list[1].Name != "fixed" {
		t.Fatalf("%+v", list)
	}

	key, err := users.Key(7)
	check(t, err)
	if start, end := users.Range(); key < start || key > end {
		t.Fatal("key outside range")
	}
	if _, err := users.Key(1 << 56); err == nil {
		t.Fatal("57-bit local key accepted")
	}
	check(t, c.Put(ctx, key, []byte("x")))
	if status.Code(c.DropCollection(ctx, "users")) != codes.FailedPrecondition {
		t.Fatal("dropped a non-empty collection")
	}
	check(t, c.Delete(ctx, key))
	check(t, c.DropCollection(ctx, "users"))
	wantErr(t, c.DropCollection(ctx, "users"), client.ErrNotFound)
}

func TestIndexesAndFilteredScan(t *testing.T) {
	c, ctx := clienttest.New(t), context.Background()
	col, err := c.CreateCollection(ctx, "people")
	check(t, err)
	var keys []uint64
	for i, doc := range []string{`{"age":10,"city":"a"}`, `{"age":20,"city":"b"}`, `{"age":30,"city":"a"}`} {
		k, err := col.Key(uint64(i + 1))
		check(t, err)
		keys = append(keys, k)
		check(t, c.Put(ctx, k, []byte(doc)))
	}
	check(t, c.CreateIndex(ctx, client.IndexSpec{Name: "age", Collection: "people", Field: "age", Type: client.IntIndex}))
	check(t, c.CreateIndex(ctx, client.IndexSpec{Name: "city", Collection: "people", Field: "city", Type: client.StringIndex}))
	if i := waitReady(t, c, "age"); i.Entries != 3 || i.Type != client.IntIndex || i.Field != "age" || i.Collection != "people" {
		t.Fatalf("%+v", i)
	}
	waitReady(t, c, "city")

	for name, tc := range map[string]struct {
		f    *client.Filter
		want []uint64
	}{
		"equal":   {client.Equal("city", client.String("a")), []uint64{keys[0], keys[2]}},
		"between": {client.Between("age", client.Int(15), client.Int(25)), keys[1:2]},
		"atleast": {client.AtLeast("age", client.Int(20)), keys[1:]},
		"atmost":  {client.AtMost("age", client.Int(20)), keys[:2]},
	} {
		got := scanKeys(t, c, client.ScanOptions{Filter: tc.f})
		if len(got) != len(tc.want) || got[0] != tc.want[0] || got[len(got)-1] != tc.want[len(tc.want)-1] {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if got := scanKeys(t, c, client.ScanOptions{Filter: client.AtLeast("age", client.Int(0)), Limit: 1}); len(got) != 1 {
		t.Fatalf("filtered limit: %v", got)
	}
	for _, err := range c.Scan(ctx, client.ScanOptions{Filter: client.Equal("nope", client.Int(1))}) {
		wantErr(t, err, client.ErrNotFound)
	}

	err = c.CreateIndex(ctx, client.IndexSpec{Name: "age", Collection: "people", Field: "age", Type: client.IntIndex})
	wantErr(t, err, client.ErrAlreadyExists)
	err = c.CreateIndex(ctx, client.IndexSpec{Name: "z", Collection: "missing", Field: "age", Type: client.IntIndex})
	wantErr(t, err, client.ErrNotFound)
	check(t, c.DropIndex(ctx, "age"))
	wantErr(t, c.DropIndex(ctx, "age"), client.ErrNotFound)
}

// The server refuses this as a precondition, not as an internal failure.
func TestDropCollectionWithIndexesIsNotInternal(t *testing.T) {
	c := clienttest.New(t)
	ctx := t.Context()
	if _, err := c.CreateCollection(ctx, "indexed"); err != nil {
		t.Fatal(err)
	}
	if err := c.CreateIndex(ctx, client.IndexSpec{Name: "by_age", Collection: "indexed", Field: "age", Type: client.IntIndex}); err != nil {
		t.Fatal(err)
	}
	if got := status.Code(c.DropCollection(ctx, "indexed")); got != codes.FailedPrecondition {
		t.Fatalf("code = %v, want FailedPrecondition", got)
	}
}
