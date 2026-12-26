// Package client is the official Go client for BeastDB.
//
// A Client is safe for concurrent use. Connections use TLS 1.3 unless
// WithInsecure is passed. Errors returned by the server can be tested with
// errors.Is against the sentinels in this package; the original gRPC status
// stays available through status.FromError.
//
// Records are addressed by uint64 keys whose top 8 bits select a collection.
// Named offers string IDs on top of a collection.
package client
