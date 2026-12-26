package main

import (
	"context"
	"fmt"
	"io"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
)

// receiveScan runs a scan and hands each record to each. --timeout bounds the
// wait for every record, not the whole stream, and excludes the time each takes.
func receiveScan(svc beastv1.BeastDBServiceClient, req *beastv1.ScanRequest, each func(*beastv1.KeyValueResponse) error) error {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	timedOut := fmt.Errorf("no record received within %v (--timeout)", connTimeout)
	timer := time.AfterFunc(connTimeout, func() { cancel(timedOut) })
	defer timer.Stop()

	// failed reports our own deadline rather than gRPC's "context canceled".
	failed := func(err error) error {
		if context.Cause(ctx) == timedOut {
			return timedOut
		}
		return err
	}
	stream, err := svc.Scan(ctx, req)
	if err != nil {
		return failed(err)
	}
	for {
		r, err := stream.Recv()
		timer.Stop()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return failed(err)
		}
		if err := each(r); err != nil {
			return err
		}
		timer.Reset(connTimeout)
	}
}
