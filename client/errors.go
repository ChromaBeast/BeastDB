package client

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Errors reported by this package; test for them with errors.Is.
var (
	// ErrNotFound: the record, document, collection or index does not exist.
	ErrNotFound = errors.New("not found")
	// ErrPreconditionFailed: a write condition did not hold, or a collection
	// or index catalog changed concurrently. Nothing was written.
	ErrPreconditionFailed = errors.New("precondition failed")
	// ErrReadOnly: the server is a read replica or a fenced leader.
	ErrReadOnly = errors.New("server is read-only")
	// ErrUnauthenticated: the token is missing or invalid.
	ErrUnauthenticated = errors.New("unauthenticated")
	// ErrPermissionDenied: the token's role does not allow the call, or the
	// key is in the reserved system partition.
	ErrPermissionDenied = errors.New("permission denied")
	// ErrAlreadyExists: the collection name or prefix, or index name, is taken.
	ErrAlreadyExists = errors.New("already exists")
	// ErrIndexBuilding: the index cannot be queried yet; retry later.
	ErrIndexBuilding = errors.New("index is still building")
	// ErrCollision: two IDs of a Named collection hash to the same key.
	ErrCollision = errors.New("ID hash collision")
	// ErrNotEnvelope: a record in a Named collection was not written by Named.
	ErrNotEnvelope = errors.New("record is not a named document")
)

// wrap adds the matching sentinel to a gRPC error.
func wrap(ctx context.Context, op string, err error) error {
	st := status.Convert(err)
	var sentinel error
	switch st.Code() {
	case codes.NotFound:
		sentinel = ErrNotFound
	case codes.Aborted:
		sentinel = ErrPreconditionFailed
	case codes.Unauthenticated:
		sentinel = ErrUnauthenticated
	case codes.PermissionDenied:
		sentinel = ErrPermissionDenied
	case codes.AlreadyExists:
		sentinel = ErrAlreadyExists
	case codes.FailedPrecondition:
		// The server uses this code for several conditions, told apart only by
		// message. Anything else (collection not empty) gets no sentinel.
		switch {
		case strings.Contains(st.Message(), "read replica"):
			sentinel = ErrReadOnly
		case strings.Contains(st.Message(), "still building"):
			sentinel = ErrIndexBuilding
		}
	case codes.DeadlineExceeded:
		sentinel = context.DeadlineExceeded
	case codes.Canceled:
		sentinel = ctx.Err()
	}
	if sentinel == nil {
		return fmt.Errorf("beastdb: %s: %w", op, err)
	}
	return fmt.Errorf("beastdb: %s: %w: %w", op, sentinel, err)
}
