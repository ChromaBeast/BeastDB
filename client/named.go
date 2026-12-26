package client

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"math/rand/v2"
	"sync"
	"time"
	"unicode/utf8"
)

// Named stores documents by string ID in one collection.
//
// The key is prefix<<56 | the top 56 bits of SHA-256(id). The stored value is
// a JSON envelope holding the full ID, so two IDs that hash to the same key
// are detected (ErrCollision) and never overwrite each other. A colliding ID
// cannot be stored at all while the other one exists.
//
// A JSON value is stored as {"id":"...","value":<value>}; anything else as
// {"id":"...","data":"<base64>"}. Whitespace around a JSON value is dropped;
// all other bytes are returned unchanged. Secondary indexes see the envelope,
// so index a field of a JSON value as "value.<field>" (for example
// "value.age"), or the ID as "id". Values stored as "data" are not indexable.
//
// The envelope counts towards MaxValueSize, and base64 adds a third.
//
// The collection must already exist (see CreateCollection). Its prefix is
// looked up once per handle: get a new handle if the collection is dropped and
// recreated.
type Named struct {
	c    *Client
	name string

	mu  sync.Mutex
	col *Collection
}

// Document is one record of a Named collection.
type Document struct {
	ID    string
	Value []byte
}

// ListOptions narrows List.
type ListOptions struct {
	Limit  uint32  // maximum documents; 0 means no limit
	Filter *Filter // optional index filter; the index must be on this collection
}

// Named returns a handle for string IDs in the named collection.
func (c *Client) Named(collection string) *Named { return &Named{c: c, name: collection} }

const casAttempts = 64

func (n *Named) collection(ctx context.Context) (Collection, error) {
	n.mu.Lock()
	cached := n.col
	n.mu.Unlock()
	if cached != nil {
		return *cached, nil
	}
	cols, err := n.c.ListCollections(ctx)
	if err != nil {
		return Collection{}, err
	}
	for _, col := range cols {
		if col.Name == n.name {
			n.mu.Lock()
			n.col = &col
			n.mu.Unlock()
			return col, nil
		}
	}
	return Collection{}, fmt.Errorf("beastdb: collection %q: %w", n.name, ErrNotFound)
}

func (n *Named) key(ctx context.Context, id string) (uint64, error) {
	if id == "" || !utf8.ValidString(id) {
		return 0, errors.New("beastdb: ID must be non-empty valid UTF-8")
	}
	col, err := n.collection(ctx)
	if err != nil {
		return 0, err
	}
	return col.Key(n.c.hash(id) & maxLocalKey)
}

// read returns the stored envelope (nil if the key is empty) and, if it
// belongs to id, the value.
func (n *Named) read(ctx context.Context, key uint64, id string) (raw, value []byte, err error) {
	raw, err = n.c.Get(ctx, key)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	stored, value, ok := decodeEnvelope(raw)
	if !ok {
		return nil, nil, fmt.Errorf("beastdb: key %d: %w", key, ErrNotEnvelope)
	}
	if stored != id {
		return nil, nil, fmt.Errorf("beastdb: %q and %q share key %d: %w", id, stored, key, ErrCollision)
	}
	return raw, value, nil
}

// Create stores a new document. It returns ErrPreconditionFailed if id already
// exists; of concurrent creators exactly one succeeds.
func (n *Named) Create(ctx context.Context, id string, value []byte) error {
	key, err := n.key(ctx, id)
	if err != nil {
		return err
	}
	err = n.c.PutIf(ctx, key, encodeEnvelope(id, value), IfAbsent())
	if errors.Is(err, ErrPreconditionFailed) {
		if _, _, rerr := n.read(ctx, key, id); rerr != nil {
			return rerr
		}
	}
	return err
}

// Put creates or replaces a document. The last writer wins; use Update when
// the new value depends on the old one.
func (n *Named) Put(ctx context.Context, id string, value []byte) error {
	return n.Update(ctx, id, func([]byte, bool) ([]byte, error) { return value, nil })
}

// Update replaces a document with fn(current value), atomically: if another
// writer intervenes, fn runs again on the newer value, so it must be safe to
// repeat. exists is false if there is no document yet. An error from fn aborts
// without writing. After repeated conflicts it returns ErrPreconditionFailed.
func (n *Named) Update(ctx context.Context, id string, fn func(old []byte, exists bool) ([]byte, error)) error {
	key, err := n.key(ctx, id)
	if err != nil {
		return err
	}
	return retry(ctx, func() error {
		raw, old, err := n.read(ctx, key, id)
		if err != nil {
			return err
		}
		value, err := fn(old, raw != nil)
		if err != nil {
			return err
		}
		cond := IfAbsent()
		if raw != nil {
			cond = IfValueEquals(raw)
		}
		return n.c.PutIf(ctx, key, encodeEnvelope(id, value), cond)
	})
}

// Get returns the value of a document, or ErrNotFound.
func (n *Named) Get(ctx context.Context, id string) ([]byte, error) {
	key, err := n.key(ctx, id)
	if err != nil {
		return nil, err
	}
	raw, value, err := n.read(ctx, key, id)
	if err == nil && raw == nil {
		err = fmt.Errorf("beastdb: document %q: %w", id, ErrNotFound)
	}
	return value, err
}

// Delete removes a document, or returns ErrNotFound.
func (n *Named) Delete(ctx context.Context, id string) error {
	key, err := n.key(ctx, id)
	if err != nil {
		return err
	}
	return retry(ctx, func() error {
		raw, _, err := n.read(ctx, key, id)
		if err != nil {
			return err
		}
		if raw == nil {
			return fmt.Errorf("beastdb: document %q: %w", id, ErrNotFound)
		}
		return n.c.DeleteIf(ctx, key, IfValueEquals(raw))
	})
}

// List iterates documents in hash order, which is unrelated to ID order. A
// record not written by Named ends the iteration with ErrNotEnvelope.
func (n *Named) List(ctx context.Context, opts ListOptions) iter.Seq2[Document, error] {
	return func(yield func(Document, error) bool) {
		col, err := n.collection(ctx)
		if err != nil {
			yield(Document{}, err)
			return
		}
		start, end := col.Range()
		for rec, err := range n.c.Scan(ctx, ScanOptions{Start: start, End: end, Limit: opts.Limit, Filter: opts.Filter}) {
			if err != nil {
				yield(Document{}, err)
				return
			}
			id, value, ok := decodeEnvelope(rec.Value)
			if !ok {
				yield(Document{}, fmt.Errorf("beastdb: key %d: %w", rec.Key, ErrNotEnvelope))
				return
			}
			if !yield(Document{ID: id, Value: value}, nil) {
				return
			}
		}
	}
}

// retry repeats a read-then-conditional-write while it loses races.
func retry(ctx context.Context, attempt func() error) error {
	var err error
	for i := range casAttempts {
		if err = attempt(); !errors.Is(err, ErrPreconditionFailed) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(rand.N(time.Duration(min(i+1, 10)) * time.Millisecond)):
		}
	}
	return err
}
