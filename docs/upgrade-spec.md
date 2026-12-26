# BeastDB upgrade spec (security, usability, performance)

Source: review of 2026-11-12. Complements [ROADMAP.md](../ROADMAP.md) and [v1-semantics.md](v1-semantics.md). Claims here are goals, not shipped features.

## Findings that drive the work

| Area | Finding | Evidence |
|---|---|---|
| Perf | WAL fsyncs inside its mutex on every write; ~4 ms/write | `internal/wal/wal.go` Write |
| Perf | One global `sync.RWMutex`; scans hold it for the cursor lifetime (since ADR 0008 a commit no longer holds it exclusively during `fsync`) | `internal/api/engine_ops.go` Scan |
| Perf | Benchmarks are in-process, 1 MB pool, 2k records; no competitor comparison | `docs/benchmarks.md` |
| Sec | gRPC auth checks token validity only; roles ignored | `internal/api/grpc_auth.go` |
| Sec | Encryption at rest is opt-in (WP5); off by default, key sources other than a key file are not built | [ADR 0003](adr/0003-encryption-at-rest.md) |
| Sec | Static token has no expiry/rotation | `grpc_auth.go` |
| UX | uint64 keys only, no namespaces, one Python example, no /metrics | proto, `examples/` |

## Work packages

| WP | Scope | Status |
|---|---|---|
| WP1 | **WAL group commit** (`internal/wal`, `internal/api/engine_commit.go`): concurrent writers share one fsync with unchanged durability. Reported ~15x on a concurrent-write benchmark; a single sequential writer is unchanged. Includes a **WAL barrier** in the buffer pool so a data page never reaches disk ahead of its log record. | Merged |
| WP2 | **gRPC role authorization** (`internal/api/grpc_auth.go`, token store): deny-by-default per-method roles `viewer`/`writer`/`admin`/`replication`, optional token expiry. | Merged. No handler test yet for `expires_in_seconds`; Studio has no expiry field. |
| WP3 | **`beastbench`** (`cmd/beastbench`): YCSB-style workloads A–F over gRPC, latency histogram, JSON output, self-contained smoke mode, [benchmarking guide](benchmarking.md). | Merged. No competitor comparison has been run. |
| WP5 | **Encryption at rest, opt-in** (`internal/crypt`, `internal/storage/page_crypt.go`, `internal/wal/crypt.go`): AES-256-GCM per page and per WAL record, key file plus wrapped data key, `beastctl encrypt/decrypt/rekey`, encrypted backups. Design and threat model in [ADR 0003](adr/0003-encryption-at-rest.md). | Merged as a first slice; see the ADR for what is not built. |
| WP4 | **Prometheus `/metrics`**: request counts and latency, WAL size and LSN, checkpoint age, buffer pool, disk free. Never anonymous; accepts an admin session or a metrics/static bearer token. See the [operator guide](runbooks/operator-guide.md). | Merged |

## Known limits of what shipped

- Readers no longer wait for a group's fsync ([ADR 0008](adr/0008-sync-before-apply.md)). They still wait for its short in-memory apply step and for a checkpoint's page flush, because the engine keeps one global lock. Lifting that needs MVCC or latch coupling.
- Evicted dirty pages go to a non-durable spill file until the next checkpoint, so the spill file grows with the number of distinct pages dirtied since then. Auto-checkpoint bounds it along with the WAL.
- `LeaderServer.StreamWAL` replays the WAL file from disk and can briefly read a record that is appended but not yet fsynced.
- `TestEngineSystemWorkloadBenchmark` has a fixed 1000 ops/s floor and is timing-sensitive on a loaded machine.
- Checkpoint LSN/age metrics only appear after the first checkpoint since process start; the buffer pool hit ratio is cumulative.

## Next wave (not started)

KMS and online key rotation, string keys + namespaces, MVCC/latch-coupling to remove what is left of the global lock, SDKs (Go/TS/Python), PITR via WAL archive, CDC feed, tamper-evident audit log, Studio expiry field and token-API handler tests.

## Studio dashboard design

A Firestore/Supabase-style console for non-experts is designed in Figma; the implementation in `studio/` has not been changed. See [Studio design system](studio.md#design-system-and-planned-screens).
