# ADR 0008: Commit groups sync before they apply

**Status:** accepted, 25 December 2026. Changes the group commit described in [architecture](../architecture.md).

## Context

A commit group used to run entirely under the exclusive engine lock: check conditions, append to the WAL, change pages in memory, `fsync`, notify replication, unlock. The lock had to cover the `fsync` because memory already held writes that were not durable yet, and readers must never see those. So every read waited for the disk whenever a write was in flight.

## Decision

Reorder the group so that memory changes only after the `fsync`:

1. **Stage**, under a read lock. Check each write's conditions and append its record. Memory does not change, so a condition must also see the earlier writes of its own group: they are kept in a small map for the length of the group.
2. **Sync**, with no engine lock. One `fsync` for the group. Reads carry on.
3. **Apply**, under the exclusive lock. Change pages and indexes and notify the replication observer in LSN order. Then acknowledge.

Between 1 and 3 the log is ahead of memory. A checkpoint in that window would record an LSN whose writes are not in the pages, and rotate away the only copy of them. A new mutex, `commitMu`, is held for the whole group, and by `Checkpoint`, `CreateSnapshot` and `SetReadOnly`, so none of them can run there. Lock order: `imageMu`, `commitMu`, `mu`.

## What stays the same

- The WAL, page, replication and backup formats, and the API.
- A write is acknowledged only once it is durable and visible. Readers and replicas never see a write that is not durable.
- Groups run one at a time, so queue order is LSN order, and conditional writes are still atomic.
- A failed `fsync` halts the engine. It is now also true that memory never held the failed writes.

## Alternatives

- **MVCC** would also let long scans run beside the apply step. It needs versioned records, garbage collection and probably a format change. Not needed to remove the disk wait.
- **Latch coupling** in the B+ tree would let applies overlap reads of other pages. The apply step is short, so the gain is small next to its risk.

## Limits that remain

- Reads wait for the apply step, and for a checkpoint's page flush, which still runs under the exclusive lock.
- A write waits for a scan chunk that is being read.
- One group runs at a time, so a write that just missed a group waits for that group's `fsync` and then its own.

## Evidence

`BenchmarkReadDuringWrites` (point reads beside 8 writers), Apple M6 laptop, external SSD, 2,000 reads, 3 runs each:

| | Before | After |
|---|---|---|
| p50 | 0.17-0.79 us | 0.58 us |
| p99 | 3.9-4.0 ms | 0.8-1.1 us |

Tests in `internal/api/engine_stage_test.go` hold a group in the window and check that reads are served with the old value while a checkpoint, a snapshot and `SetReadOnly` wait, and that the write survives a crash after them.
