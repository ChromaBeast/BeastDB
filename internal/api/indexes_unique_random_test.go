package api

import (
	"errors"
	"fmt"
	"math/rand"
	"testing"

	"github.com/ChromaBeast/beastdb/internal/index"
)

type refDoc struct{ email, id int } // -1 means the field is absent

func (d refDoc) json() []byte {
	switch {
	case d.email < 0 && d.id < 0:
		return []byte("opaque")
	case d.email < 0:
		return []byte(fmt.Sprintf(`{"id":%d}`, d.id))
	case d.id < 0:
		return []byte(fmt.Sprintf(`{"email":"e%d"}`, d.email))
	}
	return []byte(fmt.Sprintf(`{"email":"e%d","id":%d}`, d.email, d.id))
}

func refValid(m map[uint64]refDoc) bool {
	emails, ids := map[int]bool{}, map[int]bool{}
	for _, d := range m {
		if d.email >= 0 && emails[d.email] || d.id >= 0 && ids[d.id] {
			return false
		}
		emails[d.email], ids[d.id] = true, true
	}
	return true
}

// Random puts, deletes and batches against two unique indexes, checked against
// a map that applies a write only if its final state has no duplicates.
func TestUniqueRandomizedAgainstReference(t *testing.T) {
	dir := t.TempDir()
	e, key := uniqueFixture(t, dir)
	defer func() { _ = e.Close() }()
	if _, err := e.CreateIndexWithOptions("by-id", "users", "id", index.KindInt, IndexOptions{Unique: true}); err != nil {
		t.Fatal(err)
	}
	waitReady(t, e, "by-id")
	rng := rand.New(rand.NewSource(1))
	ref := map[uint64]refDoc{}
	accepted, rejected := 0, 0
	for step := 1; step <= 900; step++ {
		var ops []BatchOperation
		next := map[uint64]refDoc{}
		for k, v := range ref {
			next[k] = v
		}
		for range 1 + rng.Intn(5)*rng.Intn(2) {
			k := key(uint64(1 + rng.Intn(20)))
			if rng.Intn(4) == 0 {
				ops = append(ops, del(k))
				delete(next, k)
				continue
			}
			d := refDoc{rng.Intn(30) - 4, rng.Intn(30) - 4}
			d.email, d.id = max(d.email, -1), max(d.id, -1)
			ops = append(ops, BatchOperation{Type: BatchOpPut, Key: k, Value: d.json()})
			next[k] = d
		}
		var err error
		switch {
		case len(ops) > 1 || rng.Intn(2) == 0:
			err = e.BatchWrite(ops)
		case ops[0].Type == BatchOpDelete:
			err = e.Delete(ops[0].Key)
		default:
			err = e.Put(ops[0].Key, ops[0].Value)
		}
		if refValid(next) {
			if err != nil {
				t.Fatalf("step %d: valid write refused: %v", step, err)
			}
			ref = next
			accepted++
		} else {
			if !errors.Is(err, ErrUniqueViolation) {
				t.Fatalf("step %d: duplicate accepted or wrong error: %v", step, err)
			}
			rejected++
		}
		if step%300 == 0 {
			mustOK(t, e.Close())
			e = openCollEngine(t, dir)
			waitReady(t, e, "by-email")
			waitReady(t, e, "by-id")
		}
		if step%50 != 0 {
			continue
		}
		for n := uint64(1); n <= 20; n++ {
			got, found, err := e.Get(key(n))
			mustOK(t, err)
			want, ok := ref[key(n)]
			if found != ok || ok && string(got) != string(want.json()) {
				t.Fatalf("step %d key %d: got %q, want %+v", step, n, got, want)
			}
		}
		for v := 0; v < 26; v++ {
			var emails, ids int
			for _, d := range ref {
				if d.email == v {
					emails++
				}
				if d.id == v {
					ids++
				}
			}
			a := len(matchKeys(t, e, IndexFilter{Index: "by-email", Eq: str(fmt.Sprintf("e%d", v))}))
			b := len(matchKeys(t, e, IndexFilter{Index: "by-id", Eq: i64(int64(v))}))
			if a != emails || b != ids {
				t.Fatalf("step %d value %d: index %d/%d, reference %d/%d", step, v, a, b, emails, ids)
			}
		}
	}
	if accepted < 100 || rejected < 100 {
		t.Fatalf("weak mix: %d accepted, %d rejected", accepted, rejected)
	}
}
