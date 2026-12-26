package client

import (
	"context"
	"errors"
	"fmt"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
	"google.golang.org/grpc"
)

// Size limits enforced by the server.
const (
	// MaxValueSize is the largest value a single record may hold.
	MaxValueSize = 2 << 20
	// MaxBatchBytes bounds one Batch: its values plus 15 bytes per operation.
	MaxBatchBytes = 8 << 20
	// maxMessageSize mirrors the server's gRPC message limit.
	maxMessageSize = MaxBatchBytes + 1<<20
)

// Client is a connection to a BeastDB server. Create one with Dial.
type Client struct {
	conn *grpc.ClientConn
	rpc  beastv1.BeastDBServiceClient
	hash func(id string) uint64 // used by Named; replaced only in tests
}

// Dial creates a client for the server at addr (host:port). It does not block
// or contact the server: connection, certificate and token problems are
// reported by the first call.
//
// TLS with the system roots is the default. Use the TLS options to change how
// the server is verified, or WithInsecure to connect without TLS.
func Dial(addr string, opts ...Option) (*Client, error) {
	if addr == "" {
		return nil, errors.New("beastdb: dial: empty address")
	}
	dialOpts, err := dialOptions(opts)
	if err != nil {
		return nil, fmt.Errorf("beastdb: dial: %w", err)
	}
	conn, err := grpc.NewClient(addr, dialOpts...)
	if err != nil {
		return nil, fmt.Errorf("beastdb: dial %s: %w", addr, err)
	}
	return &Client{conn: conn, rpc: beastv1.NewBeastDBServiceClient(conn), hash: hashID}, nil
}

// Close releases the connection.
func (c *Client) Close() error { return c.conn.Close() }

// Get returns the value stored at key, or an error matching ErrNotFound.
func (c *Client) Get(ctx context.Context, key uint64) ([]byte, error) {
	res, err := c.rpc.Get(ctx, &beastv1.GetRequest{Key: key})
	if err != nil {
		return nil, wrap(ctx, "get", err)
	}
	if !res.GetFound() {
		return nil, fmt.Errorf("beastdb: get key %d: %w", key, ErrNotFound)
	}
	return res.GetValue(), nil
}
