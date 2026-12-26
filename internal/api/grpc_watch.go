package api

import (
	"context"
	"errors"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// watchDrainTimeout bounds GracefulStop once a Watch has been served.
const watchDrainTimeout = 5 * time.Second

// Watch streams committed changes of a key range (ADR 0010). The first event is
// empty and tells the client the subscription is active.
func (s *GRPCServer) Watch(req *beastv1.WatchRequest, stream grpc.ServerStreamingServer[beastv1.WatchEvent]) error {
	if req.EndKey != 0 && req.StartKey > req.EndKey {
		return status.Error(codes.InvalidArgument, "start_key is greater than end_key")
	}
	if !s.admitWatch() {
		return status.Error(codes.Unavailable, "server is shutting down")
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	defer context.AfterFunc(s.stopping, cancel)()

	w, err := s.engine.Watch(req.StartKey, req.EndKey)
	if err != nil {
		return s.watchStatus(err)
	}
	defer w.Close()
	if err := stream.Send(&beastv1.WatchEvent{Lsn: w.LSN()}); err != nil {
		return err
	}
	for {
		set, err := w.Next(ctx)
		if err != nil {
			return s.watchStatus(err)
		}
		if err := stream.Send(watchEvent(set)); err != nil {
			return err
		}
	}
}

func (s *GRPCServer) watchStatus(err error) error {
	switch {
	case errors.Is(err, ErrWatchOverflow):
		return status.Error(codes.ResourceExhausted, "watcher fell behind the server's buffer; subscribe and read again")
	case s.stopping.Err() != nil:
		return status.Error(codes.Unavailable, "server is shutting down")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return status.FromContextError(err).Err()
	default:
		return status.Errorf(codes.Unavailable, "watch ended: %v", err)
	}
}

func watchEvent(set *ChangeSet) *beastv1.WatchEvent {
	ev := &beastv1.WatchEvent{Lsn: set.LSN, Changes: make([]*beastv1.BatchOperation, len(set.Changes))}
	for i, c := range set.Changes {
		op := &beastv1.BatchOperation{OpType: beastv1.BatchOpType_BATCH_OP_TYPE_PUT, Key: c.Key, Value: c.Value}
		if c.Delete {
			op.OpType = beastv1.BatchOpType_BATCH_OP_TYPE_DELETE
		}
		ev.Changes[i] = op
	}
	return ev
}
