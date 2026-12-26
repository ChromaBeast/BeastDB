package main

import (
	"context"
	"fmt"
	"os"
	"time"

	beastv1 "github.com/ChromaBeast/beastdb/api/proto"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// callContext bounds one unary call by --timeout.
func callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), connTimeout)
}

func runPing(addr string) error {
	t0 := time.Now()
	client, err := Dial(addr)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, cancel := callContext()
	defer cancel()

	// Query key 0 to test roundtrip
	_, err = client.Service().Get(ctx, &beastv1.GetRequest{Key: 0})
	latency := time.Since(t0).Round(time.Microsecond)
	if err != nil {
		return fmt.Errorf("ping failed: %w", err)
	}

	if jsonOutput {
		return printJSON(jsonPing{Address: addr, Healthy: true, LatencyUS: latency.Microseconds()})
	}
	fmt.Printf("⚡ BeastDB at %s is healthy (latency: %v)\n", addr, latency)
	return nil
}

func runGet(addr string, key uint64, valueOnly bool) error {
	client, err := Dial(addr)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, cancel := callContext()
	defer cancel()
	resp, err := client.Service().Get(ctx, &beastv1.GetRequest{Key: key})
	if err != nil {
		return fmt.Errorf("get error: %w", err)
	}

	if !resp.Found {
		return fmt.Errorf("key %d %w", key, errNotFound)
	}
	if valueOnly {
		_, err := os.Stdout.Write(resp.Value)
		return err
	}
	if jsonOutput {
		return printJSON(newJSONRecord(resp.Key, resp.Value))
	}

	fmt.Printf("🔑 Key:       %d (0x%016X)\n", resp.Key, resp.Key)
	fmt.Printf("📦 Partition: 0x%02X (%d)\n", uint8(resp.Key>>56), uint8(resp.Key>>56))
	fmt.Printf("📄 Value:\n%s\n", string(resp.Value))
	return nil
}

func runPut(addr string, key uint64, value []byte) error {
	client, err := Dial(addr)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, cancel := callContext()
	defer cancel()
	resp, err := client.Service().Put(ctx, &beastv1.PutRequest{Key: key, Value: value})
	if err != nil {
		return fmt.Errorf("put error: %w", err)
	}

	if !resp.Success {
		return fmt.Errorf("server rejected write for key %d", key)
	}

	if jsonOutput {
		return printJSON(jsonStored{Key: keyString(key), Stored: true})
	}
	fmt.Printf("✅ Stored key %d in partition 0x%02X.\n", key, uint8(key>>56))
	return nil
}

func runDelete(addr string, key uint64) error {
	client, err := Dial(addr)
	if err != nil {
		return err
	}
	defer client.Close()

	ctx, cancel := callContext()
	defer cancel()
	// The condition makes a missing key visible; a plain delete succeeds on one.
	resp, err := client.Service().Delete(ctx, &beastv1.DeleteRequest{
		Key:       key,
		Condition: &beastv1.Condition{Kind: beastv1.ConditionKind_CONDITION_KIND_PRESENT},
	})
	if status.Code(err) == codes.Aborted {
		return fmt.Errorf("key %d %w", key, errNotFound)
	}
	if err != nil {
		return fmt.Errorf("delete error: %w", err)
	}

	if !resp.Success {
		return fmt.Errorf("delete failed for key %d", key)
	}

	if jsonOutput {
		return printJSON(jsonDeleted{Key: keyString(key), Deleted: true})
	}
	fmt.Printf("🗑 Deleted key %d.\n", key)
	return nil
}
