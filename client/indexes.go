package client

import (
	"context"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
)

// IndexType is the type of an indexed field.
type IndexType int

// Supported index types.
const (
	IntIndex    = IndexType(beastv1.IndexType_INDEX_TYPE_INT)
	StringIndex = IndexType(beastv1.IndexType_INDEX_TYPE_STRING)
)

// IndexSpec declares a secondary index on one JSON field of a collection.
type IndexSpec struct {
	Name       string
	Collection string
	Field      string // dotted object path, such as "value.age"
	Type       IndexType
}

// IndexInfo is the server's report on an index.
type IndexInfo struct {
	IndexSpec
	Prefix    uint8
	Ready     bool // false while the background build runs
	Entries   uint64
	Skipped   uint64 // records that could not be indexed
	Examined  uint64 // records read by the build
	CreatedAt time.Time
}

func indexFrom(p *beastv1.IndexInfo) IndexInfo {
	return IndexInfo{
		IndexSpec: IndexSpec{Name: p.GetName(), Collection: p.GetCollection(), Field: p.GetField(), Type: IndexType(p.GetType())},
		Prefix:    uint8(p.GetPrefix()),
		Ready:     p.GetState() == "ready",
		Entries:   p.GetEntries(),
		Skipped:   p.GetSkipped(),
		Examined:  p.GetExamined(),
		CreatedAt: time.Unix(p.GetCreatedAt(), 0),
	}
}

// CreateIndex declares an index and starts building it in the background.
// Poll ListIndexes until it is Ready. Requires the admin role.
func (c *Client) CreateIndex(ctx context.Context, spec IndexSpec) error {
	_, err := c.rpc.CreateIndex(ctx, &beastv1.CreateIndexRequest{
		Name: spec.Name, Collection: spec.Collection, Field: spec.Field, Type: beastv1.IndexType(spec.Type),
	})
	if err != nil {
		return wrap(ctx, "create index", err)
	}
	return nil
}

// ListIndexes reports every index and its state.
func (c *Client) ListIndexes(ctx context.Context) ([]IndexInfo, error) {
	res, err := c.rpc.ListIndexes(ctx, &beastv1.ListIndexesRequest{})
	if err != nil {
		return nil, wrap(ctx, "list indexes", err)
	}
	out := make([]IndexInfo, len(res.GetIndexes()))
	for i, p := range res.GetIndexes() {
		out[i] = indexFrom(p)
	}
	return out, nil
}

// DropIndex removes an index. Requires the admin role.
func (c *Client) DropIndex(ctx context.Context, name string) error {
	if _, err := c.rpc.DropIndex(ctx, &beastv1.DropIndexRequest{Name: name}); err != nil {
		return wrap(ctx, "drop index", err)
	}
	return nil
}
