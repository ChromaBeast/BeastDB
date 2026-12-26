package client

import (
	"context"
	"fmt"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
)

const maxLocalKey = uint64(1)<<56 - 1

// Collection is a name bound to the top 8 bits of a key range.
type Collection struct {
	Name      string
	Prefix    uint8
	CreatedAt time.Time
}

// Key returns the key for a local ID, which must be below 2^56.
func (c Collection) Key(local uint64) (uint64, error) {
	if local > maxLocalKey {
		return 0, fmt.Errorf("beastdb: local key %d exceeds 56 bits", local)
	}
	return uint64(c.Prefix)<<56 | local, nil
}

// Range returns the first and last key of the collection.
func (c Collection) Range() (start, end uint64) {
	start = uint64(c.Prefix) << 56
	return start, start | maxLocalKey
}

func collectionFrom(p *beastv1.Collection) Collection {
	return Collection{Name: p.GetName(), Prefix: uint8(p.GetPrefix()), CreatedAt: time.Unix(p.GetCreatedAt(), 0)}
}

// CollectionOption configures CreateCollection.
type CollectionOption func(*beastv1.CreateCollectionRequest)

// WithPrefix binds an explicit prefix, adopting records already under it. By
// default the server allocates an empty one.
func WithPrefix(prefix uint8) CollectionOption {
	return func(r *beastv1.CreateCollectionRequest) {
		p := uint32(prefix)
		r.Prefix = &p
	}
}

// CreateCollection binds name to a key prefix. Names are 1-64 characters of
// [a-z0-9_-] starting with a letter or digit. Requires the admin role.
func (c *Client) CreateCollection(ctx context.Context, name string, opts ...CollectionOption) (Collection, error) {
	req := &beastv1.CreateCollectionRequest{Name: name}
	for _, o := range opts {
		o(req)
	}
	res, err := c.rpc.CreateCollection(ctx, req)
	if err != nil {
		return Collection{}, wrap(ctx, "create collection", err)
	}
	return collectionFrom(res.GetCollection()), nil
}

// ListCollections returns every collection ordered by prefix.
func (c *Client) ListCollections(ctx context.Context) ([]Collection, error) {
	res, err := c.rpc.ListCollections(ctx, &beastv1.ListCollectionsRequest{})
	if err != nil {
		return nil, wrap(ctx, "list collections", err)
	}
	out := make([]Collection, len(res.GetCollections()))
	for i, p := range res.GetCollections() {
		out[i] = collectionFrom(p)
	}
	return out, nil
}

// DropCollection unbinds name. The server refuses while the collection holds
// records or indexes. Requires the admin role.
func (c *Client) DropCollection(ctx context.Context, name string) error {
	if _, err := c.rpc.DropCollection(ctx, &beastv1.DropCollectionRequest{Name: name}); err != nil {
		return wrap(ctx, "drop collection", err)
	}
	return nil
}
