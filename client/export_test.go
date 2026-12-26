package client

import "context"

// SetHash replaces the Named ID hash so tests can force collisions.
func SetHash(c *Client, h func(string) uint64) { c.hash = h }

// Exposed for tests.
var (
	Wrap           = func(err error) error { return wrap(context.Background(), "test", err) }
	DecodeEnvelope = decodeEnvelope
	EncodeEnvelope = encodeEnvelope
	HashID         = hashID
)

const MaxMessageSize = maxMessageSize
