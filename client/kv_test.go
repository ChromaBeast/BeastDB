package client_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/client"
	"github.com/ChromaBeast/beastdb/client/clienttest"
	"github.com/ChromaBeast/beastdb/internal/api"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got error %v, want %v", err, target)
	}
}

func scanKeys(t *testing.T, c *client.Client, o client.ScanOptions) []uint64 {
	t.Helper()
	var keys []uint64
	for r, err := range c.Scan(context.Background(), o) {
		check(t, err)
		keys = append(keys, r.Key)
	}
	return keys
}

func TestLimitsMatchServer(t *testing.T) {
	if client.MaxValueSize != api.MaxValueSize || client.MaxBatchBytes != api.MaxBatchBytes || client.MaxMessageSize != api.MaxGRPCMessageSize {
		t.Fatal("client limits drifted from the server's")
	}
}

func TestGetPutDeleteAndConditions(t *testing.T) {
	c, ctx := clienttest.New(t), context.Background()
	_, err := c.Get(ctx, 1)
	wantErr(t, err, client.ErrNotFound)
	check(t, c.Put(ctx, 1, []byte("a")))
	v, err := c.Get(ctx, 1)
	check(t, err)
	if string(v) != "a" {
		t.Fatalf("value %q", v)
	}

	wantErr(t, c.PutIf(ctx, 1, []byte("x"), client.IfAbsent()), client.ErrPreconditionFailed)
	wantErr(t, c.PutIf(ctx, 2, []byte("x"), client.IfPresent()), client.ErrPreconditionFailed)
	wantErr(t, c.PutIf(ctx, 1, []byte("x"), client.IfValueEquals([]byte("no"))), client.ErrPreconditionFailed)
	check(t, c.PutIf(ctx, 2, []byte("b"), client.IfAbsent()))
	check(t, c.PutIf(ctx, 2, []byte("c"), client.IfPresent()))
	check(t, c.PutIf(ctx, 2, []byte("d"), client.IfValueEquals([]byte("c"))))
	if err := c.PutIf(ctx, 2, []byte("z"), client.Condition{}); err == nil {
		t.Fatal("zero Condition accepted")
	}

	wantErr(t, c.DeleteIf(ctx, 2, client.IfValueEquals([]byte("no"))), client.ErrPreconditionFailed)
	check(t, c.DeleteIf(ctx, 2, client.IfValueEquals([]byte("d"))))
	check(t, c.Delete(ctx, 1))
	check(t, c.Delete(ctx, 1)) // missing key
	wantErr(t, c.DeleteIf(ctx, 1, client.IfPresent()), client.ErrPreconditionFailed)
	_, err = c.Get(ctx, 1)
	wantErr(t, err, client.ErrNotFound)
}

func TestBatch(t *testing.T) {
	c, ctx := clienttest.New(t), context.Background()
	check(t, c.Put(ctx, 1, []byte("a")))
	err := c.Batch(ctx, client.PutOp(2, []byte("b")), client.DeleteOp(1), client.Require(3, client.IfPresent()))
	wantErr(t, err, client.ErrPreconditionFailed)
	if got := scanKeys(t, c, client.ScanOptions{}); !slices.Equal(got, []uint64{1}) {
		t.Fatalf("failed batch wrote: %v", got)
	}
	check(t, c.Batch(ctx, client.PutOp(2, []byte("b")), client.DeleteOp(1), client.Require(1, client.IfValueEquals([]byte("a")))))
	if got := scanKeys(t, c, client.ScanOptions{}); !slices.Equal(got, []uint64{2}) {
		t.Fatalf("keys %v", got)
	}
	if status.Code(c.Batch(ctx)) != codes.InvalidArgument {
		t.Fatal("empty batch should be refused")
	}
	if c.Batch(ctx, client.Op{}) == nil || c.Batch(ctx, client.PutOp(1, nil), client.Require(1, client.Condition{})) == nil {
		t.Fatal("zero Op or Condition accepted")
	}
}

func TestLargeMessages(t *testing.T) {
	c, ctx := clienttest.New(t), context.Background()
	big := bytes.Repeat([]byte{'x'}, client.MaxValueSize)
	check(t, c.Put(ctx, 1, big))
	got, err := c.Get(ctx, 1)
	check(t, err)
	if !bytes.Equal(got, big) {
		t.Fatal("value differs")
	}
	// A batch above gRPC's 4 MiB default, then a conditional write carrying two 2 MiB values.
	check(t, c.Batch(ctx, client.PutOp(2, big), client.PutOp(3, big), client.PutOp(4, big)))
	check(t, c.PutIf(ctx, 1, big, client.IfValueEquals(big)))
	if n := len(scanKeys(t, c, client.ScanOptions{})); n != 4 {
		t.Fatalf("%d records", n)
	}
	if status.Code(c.Put(ctx, 1, append(big, 'y'))) != codes.InvalidArgument {
		t.Fatal("oversized value should be refused by the server")
	}
}

func TestScan(t *testing.T) {
	c, ctx := clienttest.New(t), context.Background()
	for k := uint64(0); k < 600; k++ { // more than one server chunk
		check(t, c.Put(ctx, k, []byte("v")))
	}
	check(t, c.Put(ctx, ^uint64(0)>>1, []byte("high")))
	if n := len(scanKeys(t, c, client.ScanOptions{})); n != 601 {
		t.Fatalf("full scan: %d", n)
	}
	if got := scanKeys(t, c, client.ScanOptions{Start: 10, End: 12}); !slices.Equal(got, []uint64{10, 11, 12}) {
		t.Fatalf("range: %v", got)
	}
	if got := scanKeys(t, c, client.ScanOptions{Start: 5, Limit: 3}); !slices.Equal(got, []uint64{5, 6, 7}) {
		t.Fatalf("limit: %v", got)
	}
	seq := c.Scan(ctx, client.ScanOptions{})
	for range 2 { // break early, then range again
		n := 0
		for _, err := range seq {
			check(t, err)
			if n++; n == 2 {
				break
			}
		}
		if n != 2 {
			t.Fatalf("early break read %d", n)
		}
	}
}

func TestContext(t *testing.T) {
	c := clienttest.New(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	check(t, c.Put(ctx, 1, bytes.Repeat([]byte("v"), 1<<20)))
	for k := uint64(2); k < 20; k++ {
		check(t, c.Put(ctx, k, bytes.Repeat([]byte("v"), 1<<20)))
	}

	var scanErr error
	n := 0
	for _, err := range c.Scan(ctx, client.ScanOptions{}) {
		if err != nil {
			scanErr = err
			break
		}
		n++
		cancel()
	}
	wantErr(t, scanErr, context.Canceled)

	_, err := c.Get(ctx, 1)
	wantErr(t, err, context.Canceled)
	wantErr(t, c.Put(ctx, 1, nil), context.Canceled)
	wantErr(t, c.Named("x").Put(ctx, "a", nil), context.Canceled)

	expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	wantErr(t, c.Delete(expired, 1), context.DeadlineExceeded)
}

func TestReadOnly(t *testing.T) {
	s := clienttest.Start(t)
	c, ctx := s.Dial(t), context.Background()
	check(t, c.Put(ctx, 1, []byte("a")))
	s.SetReadOnly(true)
	wantErr(t, c.Put(ctx, 1, nil), client.ErrReadOnly)
	wantErr(t, c.PutIf(ctx, 2, nil, client.IfAbsent()), client.ErrReadOnly)
	wantErr(t, c.Delete(ctx, 1), client.ErrReadOnly)
	wantErr(t, c.DeleteIf(ctx, 1, client.IfPresent()), client.ErrReadOnly)
	wantErr(t, c.Batch(ctx, client.PutOp(1, nil)), client.ErrReadOnly)
	_, err := c.CreateCollection(ctx, "x")
	wantErr(t, err, client.ErrReadOnly)
	_, err = c.Get(ctx, 1)
	check(t, err)
}

func TestErrorMapping(t *testing.T) {
	// Index builds finish too fast to observe reliably, so check the mapping.
	building := client.Wrap(status.Error(codes.FailedPrecondition, api.ErrIndexBuilding.Error()))
	wantErr(t, building, client.ErrIndexBuilding)
	other := client.Wrap(status.Error(codes.FailedPrecondition, api.ErrCollectionNotEmpty.Error()))
	if errors.Is(other, client.ErrReadOnly) || status.Code(other) != codes.FailedPrecondition {
		t.Fatalf("mapping: %v", other)
	}
}
