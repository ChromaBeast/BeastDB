package api

import (
	"context"
	"net"
	"sync"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// GRPCServer exposes the BeastDB database engine over high-performance gRPC.
type GRPCServer struct {
	beastv1.UnimplementedBeastDBServiceServer
	engine     *Engine
	grpcServer *grpc.Server

	// stopping is cancelled by GracefulStop to end open watches.
	stopping     context.Context
	beginStop    context.CancelFunc
	watchGate    sync.Mutex // orders watch admission against GracefulStop
	servedWatch  bool       // guarded by watchGate
	drainTimeout time.Duration
}

// NewGRPCServer initializes a new gRPC service wrapping the engine.
func NewGRPCServer(engine *Engine, opts ...grpc.ServerOption) *GRPCServer {
	s := &GRPCServer{
		engine:       engine,
		grpcServer:   grpc.NewServer(opts...),
		drainTimeout: watchDrainTimeout,
	}
	s.stopping, s.beginStop = context.WithCancel(context.Background())
	beastv1.RegisterBeastDBServiceServer(s.grpcServer, s)
	return s
}

// Serve starts accepting gRPC requests on listener.
func (s *GRPCServer) Serve(lis net.Listener) error {
	return s.grpcServer.Serve(lis)
}

// GracefulStop shuts down the gRPC server gracefully. Open watches are ended
// with UNAVAILABLE. A watcher that has stopped reading can keep its connection
// from draining, so a server that has served a Watch is stopped hard if it has
// not drained within watchDrainTimeout.
func (s *GRPCServer) GracefulStop() {
	s.watchGate.Lock()
	s.beginStop()
	served := s.servedWatch
	s.watchGate.Unlock()
	if served {
		t := time.AfterFunc(s.drainTimeout, s.grpcServer.Stop)
		defer t.Stop()
	}
	s.grpcServer.GracefulStop()
}

// Stop terminates the gRPC server immediately.
func (s *GRPCServer) Stop() {
	s.grpcServer.Stop()
}

// RawServer returns the underlying grpc.Server instance for registering additional services.
func (s *GRPCServer) RawServer() *grpc.Server {
	return s.grpcServer
}

// Get handles unary key lookup requests.
func (s *GRPCServer) Get(ctx context.Context, req *beastv1.GetRequest) (*beastv1.GetResponse, error) {
	if IsSystemKey(req.Key) {
		return nil, systemKeyStatus()
	}
	val, found, err := s.engine.Get(req.Key)
	if err != nil {
		return nil, status.Errorf(codes.Internal, "get error: %v", err)
	}
	return &beastv1.GetResponse{
		Key:   req.Key,
		Value: val,
		Found: found,
	}, nil
}

// Put handles unary key insertion/update requests.
func (s *GRPCServer) Put(ctx context.Context, req *beastv1.PutRequest) (*beastv1.PutResponse, error) {
	if IsCatalogKey(req.Key) {
		return nil, status.Error(codes.InvalidArgument, ErrCatalogKey.Error())
	}
	if s.engine.IsReadOnly() {
		return nil, status.Errorf(codes.FailedPrecondition, "writes are not permitted on read replica")
	}
	if IsSystemKey(req.Key) {
		return nil, systemKeyStatus()
	}
	if len(req.Value) > MaxValueSize {
		return nil, status.Errorf(codes.InvalidArgument, "record value exceeds max %d bytes: %d bytes provided", MaxValueSize, len(req.Value))
	}
	cond, err := conditionFromProto(req.GetCondition())
	if err != nil {
		return nil, err
	}
	if err := s.engine.PutIf(req.Key, req.Value, cond); err != nil {
		return nil, writeStatus(err, "put")
	}
	return &beastv1.PutResponse{Success: true}, nil
}

// Delete handles unary key deletion requests.
func (s *GRPCServer) Delete(ctx context.Context, req *beastv1.DeleteRequest) (*beastv1.DeleteResponse, error) {
	if IsCatalogKey(req.Key) {
		return nil, status.Error(codes.InvalidArgument, ErrCatalogKey.Error())
	}
	if s.engine.IsReadOnly() {
		return nil, status.Errorf(codes.FailedPrecondition, "writes are not permitted on read replica")
	}
	if IsSystemKey(req.Key) {
		return nil, systemKeyStatus()
	}
	cond, err := conditionFromProto(req.GetCondition())
	if err != nil {
		return nil, err
	}
	if err := s.engine.DeleteIf(req.Key, cond); err != nil {
		return nil, writeStatus(err, "delete")
	}
	return &beastv1.DeleteResponse{Success: true}, nil
}

// Scan chunk limits: the engine lock is held only while one chunk is read
// into memory, never while it is sent to the client.
const (
	scanChunkItems = 256
	scanChunkBytes = 4 << 20
)

// Scan handles server-streaming range scan requests. Records are read in
// chunks and the engine lock is released between chunks, so writes committed
// during a long scan may or may not appear in it. Keys in the reserved system
// partition are skipped.
func (s *GRPCServer) Scan(req *beastv1.ScanRequest, stream grpc.ServerStreamingServer[beastv1.KeyValueResponse]) error {
	if req.Filter != nil {
		return s.scanFiltered(req, stream)
	}
	start := req.StartKey
	var sent uint32
	for {
		if err := stream.Context().Err(); err != nil {
			return err
		}
		want := scanChunkItems
		if req.Limit != 0 && int(req.Limit-sent) < want {
			want = int(req.Limit - sent)
		}
		items, next, more, err := s.engine.ScanChunk(start, req.EndKey, want, scanChunkBytes)
		if err != nil {
			return status.Errorf(codes.Internal, "scan error: %v", err)
		}
		for _, it := range items {
			if IsSystemKey(it.Key) {
				continue
			}
			if err := stream.Send(&beastv1.KeyValueResponse{Key: it.Key, Value: it.Value}); err != nil {
				return err
			}
			sent++
			if req.Limit != 0 && sent >= req.Limit {
				return nil
			}
		}
		if !more {
			return nil
		}
		start = next
	}
}

// BatchWrite executes an atomic batch of put/delete mutations.
func (s *GRPCServer) BatchWrite(ctx context.Context, req *beastv1.BatchWriteRequest) (*beastv1.BatchWriteResponse, error) {
	if len(req.Operations) == 0 {
		return nil, status.Errorf(codes.InvalidArgument, "operations list cannot be empty")
	}

	ops := make([]BatchOperation, len(req.Operations))
	for i, op := range req.Operations {
		var opType BatchOpType
		switch op.OpType {
		case beastv1.BatchOpType_BATCH_OP_TYPE_PUT:
			opType = BatchOpPut
		case beastv1.BatchOpType_BATCH_OP_TYPE_DELETE:
			opType = BatchOpDelete
		default:
			return nil, status.Errorf(codes.InvalidArgument, "unsupported operation type: %v", op.OpType)
		}

		if IsCatalogKey(op.Key) {
			return nil, status.Error(codes.InvalidArgument, ErrCatalogKey.Error())
		}
		if IsSystemKey(op.Key) {
			return nil, systemKeyStatus()
		}
		ops[i] = BatchOperation{Type: opType, Key: op.Key, Value: op.Value}
	}

	if s.engine.IsReadOnly() {
		return nil, status.Errorf(codes.FailedPrecondition, "writes are not permitted on read replica")
	}

	conds := make([]KeyCondition, 0, len(req.Conditions))
	for _, kc := range req.Conditions {
		if IsSystemKey(kc.GetKey()) {
			return nil, systemKeyStatus()
		}
		cond, err := conditionFromProto(kc.GetCondition())
		if err != nil {
			return nil, err
		}
		conds = append(conds, KeyCondition{Key: kc.GetKey(), Cond: cond})
	}

	if err := s.engine.BatchWriteIf(ops, conds); err != nil {
		return nil, writeStatus(err, "batch write")
	}

	return &beastv1.BatchWriteResponse{
		Success:      true,
		AppliedCount: uint32(len(ops)),
	}, nil
}

// conditionFromProto converts a wire Condition (nil means no check) to an engine Condition.
func conditionFromProto(c *beastv1.Condition) (Condition, error) {
	if c == nil {
		return Condition{}, nil
	}
	switch c.Kind {
	case beastv1.ConditionKind_CONDITION_KIND_NONE:
		return Condition{}, nil
	case beastv1.ConditionKind_CONDITION_KIND_ABSENT:
		return Condition{Kind: CondAbsent}, nil
	case beastv1.ConditionKind_CONDITION_KIND_PRESENT:
		return Condition{Kind: CondPresent}, nil
	case beastv1.ConditionKind_CONDITION_KIND_VALUE_EQUALS:
		return Condition{Kind: CondValueEquals, Value: c.Value}, nil
	default:
		return Condition{}, status.Errorf(codes.InvalidArgument, "unsupported condition kind: %v", c.Kind)
	}
}

// admitWatch records that a watch is being served, or refuses it because the
// server is stopping. A watch admitted here is one GracefulStop knows about.
func (s *GRPCServer) admitWatch() bool {
	s.watchGate.Lock()
	defer s.watchGate.Unlock()
	if s.stopping.Err() != nil {
		return false
	}
	s.servedWatch = true
	return true
}
