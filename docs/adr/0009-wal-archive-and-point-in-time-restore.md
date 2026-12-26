# ADR 0009: WAL archive and point-in-time restore

**Status:** accepted, 25 December 2026. Builds on [ADR 0005](0005-online-snapshot-and-offsite-backups.md).

## Context

A backup holds the database as of one checkpoint. Everything written since the last backup was lost with the host, and a bad delete could only be undone by going back to that backup. The log that could close the gap was thrown away: each checkpoint kept one old generation (`.bak`) and deleted the one before.

## Decision

With `-wal-archive` (off by default), a checkpoint hands each closed log file to an archive before replacing it. A restore starts from a backup and replays archived records up to a chosen time or record.

- **Files.** `<data-dir>/wal-archive/<history>/<last LSN>.wal` is the log file exactly as the engine wrote it, placed by hard link (or a synced copy). Encrypted logs stay encrypted. The WAL format does not change.
- **Failure.** If a log cannot be archived, the checkpoint returns an error and the log stays in use. It grows, but nothing is lost, and the next checkpoint tries again.
- **Time.** Records carry no clock time, and adding one would change the WAL and replication formats. Instead a small text file notes, about once a second, "everything up to LSN n was durable by time t". Restoring to time T stops at the last note at or before T, so the result never contains a write made after T, and can miss up to about a second before it.
- **Histories.** A history is one unbroken run of LSNs. A restored database reuses LSNs the archive already holds for other writes, so it must not continue the old history. The server starts a new one, with its own directory, when its log does not follow on from the archive, when the encryption keyring changed, or after `beastctl` replaced the log (`restore`, `encrypt`, `decrypt`, a full `rekey`, or an automatic format migration). A backup's manifest records the history that continues it (`wal_history`).
- **The server's own log.** `restore --wal` replays it only if it is named `beast.wal` and the `current` file in `wal-archive` beside it names the backup's `wal_history`. Record numbers cannot prove this, because a replaced log restarts them and can join onto an older backup without a gap. Every `beastctl` command that replaces the log removes `current` first, and puts it back if it fails before the log changes. The log is copied through one open file, and the restore fails unless `current` and the file at that path are unchanged afterwards. A missing, damaged or different `current` is refused, and there is no override: a log copied elsewhere needs its `current` copied with it.
- **Base backup.** An archive is useless without a backup to replay it on, so the server makes one when a history has none.
- **Leaving the host.** The open log is closed and archived every `-wal-archive-interval` (default 5 minutes). Files are copied to `-backup-copy-dir`, or handed to the `-wal-archive-exec` program. The existing backup program is not reused for this: it expects a directory, and would break on a file.
- **Pruning.** Local logs go once they are contained in a backup older than `-wal-archive-keep` (default 7 days), or are older than every local backup, and have been shipped if shipping is on. Copies elsewhere, and directories of past histories, are never deleted.

`beastctl restore` builds one log with the records after the backup's checkpoint and lets the engine's normal crash recovery replay it, so there is no second way of applying records. A gap, a damaged file, a record past the end or a point before the backup is an error, never a partial restore.

## Alternatives

- **Ship every record as it commits.** That is what a follower does; run one if losing minutes with the host is too much.
- **Timestamps in WAL records.** Exact, but a format change for the log, the backups and mixed-version replication.

## Limits

- The `--wal` check trusts `current`. It does not detect a `beast.wal` or `current` swapped by hand.
- A lost host loses the writes not copied off it yet: up to one interval plus the copy time while shipping works, and everything since the last success while it does not. With no destination set, the archive is lost with the host.
- A time after the end of the archive is not an error, since the server may simply have been idle. The restore goes to the end and prints the time it reached.
- Restores need `beastctl` and a stopped or new target. Studio neither starts one nor shows archive status; failures are in the server log.
- A second history directory for the same database is normal after a restore. Remove old ones by hand once no backup you keep names them.
