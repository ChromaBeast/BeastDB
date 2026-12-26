# ADR 0010: Change feed (`Watch`)

**Status:** accepted.

## Context

A client that wants to follow changes can only poll. Replication already streams the WAL, but it is for followers: it needs the `replication` role, it carries raw records (including the system partition), and it is not filtered.

## Decision

`BeastDBService.Watch(start_key, end_key)` streams one `WatchEvent` per committed record that changes a key in the range.

- **Where events come from.** The committer publishes after the apply step of a commit group ([ADR 0008](0008-sync-before-apply.md)), so an event is durable (as far as the engine's sync setting goes) and visible to reads. Publishing happens under `commitMu` and after `mu` is released, so events are in LSN order and reads do not wait for it. Followers apply through the same committer and so emit the leader's changes.
- **Subscribing** takes `commitMu`, so it falls between two groups. The first event is empty and carries the applied LSN; every later change with a higher LSN that touches the range follows. A subscription may therefore wait for the group in flight.
- **Events.** A change is a `BatchOperation`: a put with key and value, or a delete with key. A batch is one event, cut down to the range. A record with nothing in range sends no event, so LSNs have gaps. An unconditional delete of a missing key is still logged, and is reported.
- **Visibility.** Keys in the reserved system partition (`0x05`) are never reported, as in `Scan`. The catalog records at `0xFF..` are reported, as `Scan` returns them. Roles are those of `Get` and `Scan`.
- **Backpressure.** Publishing never waits. Each watcher may queue 1024 events and 64 MiB. A watcher that exceeds either is removed, its queue is discarded, and its stream ends with `RESOURCE_EXHAUSTED`. The status is sent once the send in progress returns, so a client that reads nothing sees it when it reads again.
- **Cost.** With no watcher, the write path does one atomic load and allocates nothing. With watchers, each record costs a range check per changed key per watcher, one copy of the values if any watcher matches, and an event per matching watcher.
- **Shutdown.** `GracefulStop` ends watches with `UNAVAILABLE`. A client that has stopped reading can stop its connection from draining, so once a server has served a `Watch`, `GracefulStop` closes all connections if draining takes over 5 seconds. That also cuts off other RPCs still running then.

## Using it

Subscribe, wait for the first event, then read. Apply events in order on top of what was read. A read may already include some of them; applying them again gives the same state. After any stream error, subscribe and read again.

## Alternatives

- **Resume from an LSN**, replaying the WAL as replication does. It would survive reconnects, but only as far back as checkpoint rotation keeps the log, and needs a handoff between replay and live events. Not included.
- **Hooking the `CommitObserver`** used by replication. It has one slot and runs under the exclusive lock.
- **Blocking a slow watcher's writers**, or dropping events and carrying on. The first lets a client stall writes; the second loses changes without telling it.
