package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
	"github.com/ChromaBeast/beastdb/internal/index"
	"github.com/ChromaBeast/beastdb/internal/wal"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func emailDoc(v string) []byte { return []byte(fmt.Sprintf(`{"email":%q}`, v)) }

// uniqueFixture opens an engine in dir with collection "users" and a ready
// unique index "by-email"; key(n) is the n-th key of the collection.
func uniqueFixture(t *testing.T, dir string) (*Engine, func(uint64) uint64) {
	t.Helper()
	e := openCollEngine(t, dir)
	col, err := e.CreateCollection("users", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.CreateIndexWithOptions("by-email", "users", "email", index.KindString, IndexOptions{Unique: true}); err != nil {
		t.Fatal(err)
	}
	waitReady(t, e, "by-email")
	return e, func(n uint64) uint64 { k, _ := CollectionKey(col.Prefix, n); return k }
}

func put(k uint64, v string) BatchOperation {
	return BatchOperation{Type: BatchOpPut, Key: k, Value: emailDoc(v)}
}

func del(k uint64) BatchOperation { return BatchOperation{Type: BatchOpDelete, Key: k} }

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// mustReject requires err to be want and nothing to have been logged since lsn.
func mustReject(t *testing.T, e *Engine, lsn uint64, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
	if got := e.CurrentLSN(); got != lsn {
		t.Fatalf("rejected write was logged: LSN %d -> %d", lsn, got)
	}
}

func indexInfo(t *testing.T, e *Engine, name string) IndexInfo {
	t.Helper()
	infos, err := e.ListIndexes()
	mustOK(t, err)
	for _, i := range infos {
		if i.Name == name {
			return i
		}
	}
	t.Fatalf("no index %q", name)
	return IndexInfo{}
}

func TestUniqueSingleAndBatchWrites(t *testing.T) {
	e, key := uniqueFixture(t, t.TempDir())
	defer e.Close()
	mustOK(t, e.Put(key(1), emailDoc("a")))
	mustOK(t, e.Put(key(2), emailDoc("b")))

	lsn := e.CurrentLSN()
	mustReject(t, e, lsn, e.Put(key(3), emailDoc("a")), ErrUniqueViolation)
	mustReject(t, e, lsn, e.Put(key(3), []byte(`{"email":"\u0061"}`)), ErrUniqueViolation)
	mustReject(t, e, lsn, e.PutIfAbsent(key(3), emailDoc("a")), ErrUniqueViolation)
	mustReject(t, e, lsn, e.PutIf(key(2), emailDoc("a"), Condition{Kind: CondPresent}), ErrUniqueViolation)
	// A duplicate inside one batch, and one against a stored record: the whole
	// batch is refused, including its harmless operations.
	mustReject(t, e, lsn, e.BatchWrite([]BatchOperation{put(key(3), "c"), put(key(4), "c")}), ErrUniqueViolation)
	mustReject(t, e, lsn, e.BatchWrite([]BatchOperation{put(key(5), "free"), put(key(6), "b")}), ErrUniqueViolation)

	// Keeping your own value.
	mustOK(t, e.Put(key(1), emailDoc("a")))
	mustOK(t, e.BatchWrite([]BatchOperation{put(key(1), "a"), put(key(2), "b")}))
	// Swap, move within a batch, and last-op-wins.
	mustOK(t, e.BatchWrite([]BatchOperation{put(key(1), "b"), put(key(2), "a")}))
	mustOK(t, e.BatchWrite([]BatchOperation{put(key(3), "b"), del(key(1))}))
	mustOK(t, e.BatchWrite([]BatchOperation{put(key(4), "a"), put(key(4), "d")}))
	// Delete and change of value free the old value.
	mustOK(t, e.Delete(key(2)))
	mustOK(t, e.Put(key(5), emailDoc("a")))
	mustOK(t, e.Put(key(5), emailDoc("e")))
	mustOK(t, e.Put(key(6), emailDoc("a")))

	// Unindexable records are not constrained.
	for i, v := range []string{"not json", "not json", `{}`, `{}`, `{"email":7}`, `{"email":7}`, `{"email":null}`, `{"email":null}`} {
		mustOK(t, e.Put(key(uint64(100+i)), []byte(v)))
	}
	if i := indexInfo(t, e, "by-email"); !i.Unique || i.State != IndexReady || i.Entries != 4 || i.Error != "" {
		t.Fatalf("info %+v", i)
	}
}

// groupOf runs writes so that they share one commit group, in order.
func groupOf(t *testing.T, e *Engine, writes ...func() error) []error {
	t.Helper()
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.syncHook = func() { once.Do(func() { close(entered); <-release }) }
	defer func() { e.syncHook = nil }()
	blocker := make(chan error, 1)
	go func() { blocker <- e.Put(1, []byte("blocker")) }()
	<-entered

	errs := make([]error, len(writes))
	var wg sync.WaitGroup
	for i, w := range writes {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = w() }()
		deadline := time.Now().Add(5 * time.Second)
		for queued := 0; queued != i+1; {
			e.cq.mu.Lock()
			queued = len(e.cq.queue)
			e.cq.mu.Unlock()
			if time.Now().After(deadline) {
				t.Fatal("write never queued")
			}
			time.Sleep(time.Millisecond)
		}
	}
	close(release)
	wg.Wait()
	mustOK(t, <-blocker)
	return errs
}

func TestUniqueSeesStagedWritesOfItsGroup(t *testing.T) {
	e, key := uniqueFixture(t, t.TempDir())
	defer e.Close()
	mustOK(t, e.Put(key(1), emailDoc("held")))
	w := func(n uint64, v string) func() error { return func() error { return e.Put(key(n), emailDoc(v)) } }

	errs := groupOf(t, e,
		w(2, "x"), // ok
		w(3, "x"), // taken by the staged write above
		func() error { return e.Delete(key(1)) },
		w(4, "held"), // freed by the staged delete
		w(5, "held"), // taken again
		w(2, "y"),    // frees x
		w(6, "x"),    // ok
		func() error { return e.BatchWrite([]BatchOperation{put(key(7), "y")}) },
	)
	for i, want := range []error{nil, ErrUniqueViolation, nil, nil, ErrUniqueViolation, nil, nil, ErrUniqueViolation} {
		if !errors.Is(errs[i], want) {
			t.Errorf("write %d: got %v, want %v", i, errs[i], want)
		}
	}
}

func TestUniqueIndexCreatedEarlierInGroup(t *testing.T) {
	e := openCollEngine(t, t.TempDir())
	defer e.Close()
	col, err := e.CreateCollection("users", nil)
	mustOK(t, err)
	k, _ := CollectionKey(col.Prefix, 1)
	errs := groupOf(t, e,
		func() error {
			_, err := e.CreateIndexWithOptions("u", "users", "email", index.KindString, IndexOptions{Unique: true})
			return err
		},
		func() error { return e.Put(k, emailDoc("a")) },
	)
	mustOK(t, errs[0])
	if !errors.Is(errs[1], ErrUniqueBuilding) {
		t.Fatalf("got %v", errs[1])
	}
}

func TestUniqueConcurrentRace(t *testing.T) {
	e, key := uniqueFixture(t, t.TempDir())
	defer e.Close()
	const writers = 24
	for round := 0; round < 15; round++ {
		v := fmt.Sprintf("v%d", round)
		errs := make(chan error, writers)
		start := make(chan struct{})
		for w := 0; w < writers; w++ {
			go func() {
				<-start
				k := key(uint64(round*writers + w + 1))
				switch w % 3 {
				case 0:
					errs <- e.Put(k, emailDoc(v))
				case 1:
					errs <- e.PutIfAbsent(k, emailDoc(v))
				default:
					errs <- e.BatchWrite([]BatchOperation{put(k, v)})
				}
			}()
		}
		close(start)
		wins := 0
		for range writers {
			if err := <-errs; err == nil {
				wins++
			} else if !errors.Is(err, ErrUniqueViolation) {
				t.Fatal(err)
			}
		}
		if wins != 1 || len(matchKeys(t, e, IndexFilter{Index: "by-email", Eq: str(v)})) != 1 {
			t.Fatalf("round %d: %d winners", round, wins)
		}
	}
}

func TestUniqueWhileBuildingAndAfterRestart(t *testing.T) {
	dir := t.TempDir()
	e, key := uniqueFixture(t, dir)
	putMany(t, e, uint8(key(0)>>56), 1, 5000, func(n uint64) []byte { return emailDoc(fmt.Sprint(n)) })

	// The building rules, held still.
	li := e.idx.byName["by-email"]
	li.state.Store(stateBuilding)
	lsn := e.CurrentLSN()
	mustReject(t, e, lsn, e.Put(key(9000), emailDoc("new")), ErrUniqueBuilding)
	mustReject(t, e, lsn, e.BatchWrite([]BatchOperation{del(key(1)), put(key(9000), "new")}), ErrUniqueBuilding)
	mustOK(t, e.Put(key(9001), []byte("not indexable")))
	mustOK(t, e.Delete(key(2)))
	li.state.Store(stateReady)
	mustOK(t, e.Close())

	// A real restart: from the first moment no duplicate gets in.
	e = openCollEngine(t, dir)
	defer e.Close()
	for {
		err := e.Put(key(9002), emailDoc("5000"))
		if errors.Is(err, ErrUniqueViolation) {
			break
		}
		if !errors.Is(err, ErrUniqueBuilding) {
			t.Fatalf("duplicate after restart: %v", err)
		}
		time.Sleep(time.Millisecond)
	}
	mustOK(t, e.Put(key(9002), emailDoc("2")))
}

func TestUniqueBuildOverDuplicatesFails(t *testing.T) {
	dir := t.TempDir()
	e := openCollEngine(t, dir)
	col, err := e.CreateCollection("users", nil)
	mustOK(t, err)
	key := func(n uint64) uint64 { k, _ := CollectionKey(col.Prefix, n); return k }
	mustOK(t, e.BatchWrite([]BatchOperation{put(key(1), "a"), put(key(2), "a"), put(key(3), "b")}))
	create := func() {
		_, err := e.CreateIndexWithOptions("u", "users", "email", index.KindString, IndexOptions{Unique: true})
		mustOK(t, err)
	}
	waitFailed := func() IndexInfo {
		deadline := time.Now().Add(10 * time.Second)
		for {
			i := indexInfo(t, e, "u")
			if i.State == IndexFailed {
				return i
			}
			if i.State == IndexReady || time.Now().After(deadline) {
				t.Fatalf("want failed, got %+v", i)
			}
			time.Sleep(time.Millisecond)
		}
	}
	create()
	for range 2 { // before and after a restart
		if i := waitFailed(); !i.Unique || i.Entries != 0 || i.Error == "" {
			t.Fatalf("info %+v", i)
		}
		if _, _, err := e.ScanIndexed(IndexFilter{Index: "u", Eq: str("b")}, 0, ^uint64(0), 0); !errors.Is(err, ErrIndexFailed) {
			t.Fatalf("query: %v", err)
		}
		mustOK(t, e.Put(key(4), emailDoc("b"))) // nothing is enforced
		mustOK(t, e.Close())
		e = openCollEngine(t, dir)
	}
	defer e.Close()
	waitFailed()
	mustOK(t, e.Delete(key(2)))
	mustOK(t, e.Delete(key(4)))
	mustOK(t, e.DropIndex("u"))
	create()
	waitReady(t, e, "u")
	if err := e.Put(key(5), emailDoc("a")); !errors.Is(err, ErrUniqueViolation) {
		t.Fatal(err)
	}
}

func TestUniqueFollowerAppliesWithoutRejecting(t *testing.T) {
	e, key := uniqueFixture(t, t.TempDir())
	defer e.Close()
	mustOK(t, e.Put(key(1), emailDoc("a")))
	mustOK(t, e.Put(key(2), emailDoc("b")))
	e.SetReadOnly(true)
	replicate := func(k uint64, v string) wal.BatchOp {
		raw := []byte{byte(k), byte(k >> 8), byte(k >> 16), byte(k >> 24), byte(k >> 32), byte(k >> 40), byte(k >> 48), byte(k >> 56)}
		return wal.BatchOp{Type: wal.OpPut, Key: raw, Value: emailDoc(v)}
	}
	// A swap is a legal leader batch and leaves the follower's index ready.
	payload, err := wal.EncodeBatchPayload([]wal.BatchOp{replicate(key(1), "b"), replicate(key(2), "a")})
	mustOK(t, err)
	mustOK(t, e.ApplyReplicatedRecord(wal.OpBatch, nil, payload))
	if s := indexInfo(t, e, "by-email").State; s != IndexReady {
		t.Fatal(s)
	}
	// A duplicate from a leader that did not enforce is applied, and the
	// follower stops claiming to enforce.
	dup := replicate(key(3), "a")
	mustOK(t, e.ApplyReplicatedRecord(wal.OpPut, dup.Key, dup.Value))
	if _, found, _ := e.Get(key(3)); !found {
		t.Fatal("replicated record dropped")
	}
	if s := indexInfo(t, e, "by-email").State; s != IndexFailed {
		t.Fatal(s)
	}
}

func TestIndexCatalogCompatibility(t *testing.T) {
	// Bytes as written before unique indexes existed (version 1).
	old := []byte("BIDX\x01\x02\x01a\x10\x01\x03age\x05\x00\x00\x00\x00\x00\x00\x00\x01b\x11\x02\x03x.y\x06\x00\x00\x00\x00\x00\x00\x00")
	want := []IndexDef{{Name: "a", Prefix: 0x10, Field: "age", Kind: index.KindInt, CreatedAt: 5},
		{Name: "b", Prefix: 0x11, Field: "x.y", Kind: index.KindString, CreatedAt: 6}}
	got, err := decodeIndexCatalog(old)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("old catalog: %+v %v", got, err)
	}
	if !reflect.DeepEqual(encodeIndexCatalog(want), old) {
		t.Fatal("a catalog without unique indexes must stay byte-identical")
	}
	want[1].Unique = true
	raw := encodeIndexCatalog(want)
	if got, err = decodeIndexCatalog(raw); err != nil || raw[4] != 2 || !reflect.DeepEqual(got, want) {
		t.Fatalf("version 2: %+v %v", got, err)
	}
	raw[10] = 0x02 // unknown flag bit of the first entry
	if _, err := decodeIndexCatalog(raw); !errors.Is(err, ErrCorruptIndexCatalog) {
		t.Fatalf("unknown flag: %v", err)
	}
}

func TestGRPCUniqueIndex(t *testing.T) {
	client, cleanup := setupTestGRPCServer(t)
	defer cleanup()
	ctx := context.Background()
	col, err := client.CreateCollection(ctx, &beastv1.CreateCollectionRequest{Name: "users"})
	mustOK(t, err)
	_, err = client.CreateIndex(ctx, &beastv1.CreateIndexRequest{Name: "u", Collection: "users", Field: "email",
		Type: beastv1.IndexType_INDEX_TYPE_STRING, Unique: true})
	mustOK(t, err)
	for i := 0; ; i++ {
		list, err := client.ListIndexes(ctx, &beastv1.ListIndexesRequest{})
		mustOK(t, err)
		if li := list.Indexes[0]; li.State == IndexReady && li.Unique {
			break
		}
		if i > 1000 {
			t.Fatalf("not ready: %v", list)
		}
		time.Sleep(5 * time.Millisecond)
	}
	k1, _ := CollectionKey(uint8(col.Collection.Prefix), 1)
	k2, _ := CollectionKey(uint8(col.Collection.Prefix), 2)
	_, err = client.Put(ctx, &beastv1.PutRequest{Key: k1, Value: emailDoc("a")})
	mustOK(t, err)
	if _, err = client.Put(ctx, &beastv1.PutRequest{Key: k2, Value: emailDoc("a")}); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("put: %v", err)
	}
	_, err = client.BatchWrite(ctx, &beastv1.BatchWriteRequest{Operations: []*beastv1.BatchOperation{
		{OpType: beastv1.BatchOpType_BATCH_OP_TYPE_PUT, Key: k2, Value: emailDoc("a")}}})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("batch: %v", err)
	}
	if got := status.Code(writeStatus(ErrUniqueBuilding, "put")); got != codes.Unavailable {
		t.Fatal(got)
	}
}

// A scan opened while the index was ready must not carry on after it fails.
func TestIndexScanStopsWhenItsIndexFails(t *testing.T) {
	e, key := uniqueFixture(t, t.TempDir())
	defer e.Close()
	mustOK(t, e.BatchWrite([]BatchOperation{put(key(1), "a"), put(key(2), "b")}))
	sc, err := e.NewIndexScan(IndexFilter{Index: "by-email", Eq: str("a")}, 0, ^uint64(0))
	mustOK(t, err)
	e.mu.RLock()
	e.idx.byName["by-email"].fail(key(1), key(2))
	e.mu.RUnlock()
	if _, _, err := sc.Next(10, 1<<20); !errors.Is(err, ErrIndexFailed) {
		t.Fatalf("next: %v", err)
	}
}
