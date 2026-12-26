package client

import (
	"context"
	"errors"
	"io"
	"iter"
	"math"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
)

// Record is one key and its value.
type Record struct {
	Key   uint64
	Value []byte
}

// ScanOptions selects records. The zero value scans every record.
type ScanOptions struct {
	Start  uint64  // first key, inclusive
	End    uint64  // last key, inclusive; 0 means no upper bound
	Limit  uint32  // maximum records; 0 means no limit
	Filter *Filter // optional secondary index filter
}

// IndexValue is a typed value compared against an index.
type IndexValue struct{ v *beastv1.IndexValue }

// Int is a value for an int index.
func Int(i int64) IndexValue {
	return IndexValue{&beastv1.IndexValue{Value: &beastv1.IndexValue_IntValue{IntValue: i}}}
}

// String is a value for a string index.
func String(s string) IndexValue {
	return IndexValue{&beastv1.IndexValue{Value: &beastv1.IndexValue_StringValue{StringValue: s}}}
}

// Filter selects records through a secondary index. Create one with Equal,
// Between, AtLeast or AtMost.
type Filter struct{ f *beastv1.IndexFilter }

// Equal matches records whose indexed field equals v.
func Equal(index string, v IndexValue) *Filter {
	return &Filter{&beastv1.IndexFilter{Index: index, Eq: v.v}}
}

// Between matches lo <= field <= hi.
func Between(index string, lo, hi IndexValue) *Filter {
	return &Filter{&beastv1.IndexFilter{Index: index, Gte: lo.v, Lte: hi.v}}
}

// AtLeast matches field >= v.
func AtLeast(index string, v IndexValue) *Filter {
	return &Filter{&beastv1.IndexFilter{Index: index, Gte: v.v}}
}

// AtMost matches field <= v.
func AtMost(index string, v IndexValue) *Filter {
	return &Filter{&beastv1.IndexFilter{Index: index, Lte: v.v}}
}

// Scan iterates records in ascending key order:
//
//	for rec, err := range c.Scan(ctx, client.ScanOptions{}) {
//		if err != nil {
//			return err
//		}
//		use(rec)
//	}
//
// An error is yielded once and ends the iteration. Breaking out cancels the
// stream. Each range over the result starts a new scan. A scan is not a
// snapshot: writes made while it runs may or may not appear.
func (c *Client) Scan(ctx context.Context, opts ScanOptions) iter.Seq2[Record, error] {
	return func(yield func(Record, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()

		req := &beastv1.ScanRequest{StartKey: opts.Start, EndKey: opts.End, Limit: opts.Limit}
		if req.EndKey == 0 {
			req.EndKey = math.MaxUint64
		}
		if opts.Filter != nil {
			req.Filter = opts.Filter.f
		}
		stream, err := c.rpc.Scan(ctx, req)
		if err != nil {
			yield(Record{}, wrap(ctx, "scan", err))
			return
		}
		for {
			res, err := stream.Recv()
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				yield(Record{}, wrap(ctx, "scan", err))
				return
			}
			if !yield(Record{Key: res.GetKey(), Value: res.GetValue()}, nil) {
				return
			}
		}
	}
}
