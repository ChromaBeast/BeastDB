# ADR 0011: Unique secondary indexes

**Status:** accepted. Extends [ADR 0006](0006-secondary-indexes.md) (secondary indexes) and relies on the commit pipeline of [ADR 0008](0008-sync-before-apply.md).

## Context

ADR 0006 indexes are derived, in-memory and rebuilt from the records. Applications also need the database to refuse two records with the same value in a field (for example one account per e-mail address). No WAL, page or replication format change is wanted, and the protocol may only grow.

## Decision

An index definition gains a `unique` flag (`CreateIndexRequest.unique`, `IndexInfo.unique`, `beastctl index create --unique`). A unique index constrains only the records it can index: a value that is not a JSON object, lacks the field, or holds another type (including `null` and strings over 256 bytes) is never rejected for uniqueness, and any number of such records may exist. Strings are compared byte for byte after JSON unescaping; there is no case folding or Unicode normalisation.

### Where the check runs

The check runs while a client write is staged, before its WAL record is appended. A rejected write logs nothing and returns gRPC `ALREADY_EXISTS`. Staging is serialised by the commit group, so no two writers can both pass.

A write is judged on its **final state**: for a batch, the last operation on each key counts, and the keys the batch writes no longer hold their old values. Swapping two values in one batch is allowed; giving two keys the same value in one batch is not. A batch is rejected as a whole.

The holders of a value are the applied index entries, overlaid with the writes staged earlier in the same commit group and not yet applied. The overlay is a small per-group index, so the check stays logarithmic however large the group is. An index creation staged earlier in the group counts too: it is treated as a unique index that is still building.

### Building

Entries live in memory, so a unique index is rebuilt after every restart, and until the build finishes it cannot tell whether a value is taken. **While a unique index is building, a client put of an indexable value into its collection is rejected with `UNAVAILABLE`.** Deletes and puts of records that are not indexable are accepted, because they cannot create a duplicate. A batch containing one refused put is refused whole.

The trade-off: after creation, a restart or a promotion, the collection does not accept indexed records for as long as the scan takes, which grows with the size of the collection. Clients should retry with backoff. The alternatives were worse or larger: accepting writes and checking later breaks the guarantee; checking each write by scanning the collection costs O(n) per write; persisting the entries (ADR 0006, option A) removes the window but needs a new storage format.

If the scan finishes and some value has more than one holder, the index becomes **`failed`**. `ListIndexes` reports the state and an `error` naming two of the keys. A failed index enforces nothing, holds no entries and cannot be queried (`FAILED_PRECONDITION`), and writes are accepted again. To recover, remove the duplicates, drop the index and create it again. The failed state is not persisted: a restart runs the build again, which fails again if the duplicates remain and otherwise ends `ready` and enforcing.

A build that stops on a read error leaves the index `building`, with the error reported. Writes stay refused, because nothing shows that the values are unique.

### Replication

Followers apply the leader's records without checking them: the leader already decided, and refusing one would make the follower diverge. A follower builds its own entries. If a replicated write ever gives a `ready` unique index two holders of one value (possible only when the leader did not enforce the index), the follower marks its index `failed` instead of claiming a guarantee that does not hold. A promoted follower enforces from the moment its index is `ready`.

Nothing is checked during WAL replay. Indexes are `building` then, and the scan that follows judges the result.

## Catalog compatibility

The catalog record of ADR 0006 gets version `2`: each entry has one extra flags byte after the type byte (bit 0 = unique; other bits are rejected). The engine writes version `2` only while at least one unique index exists, and otherwise writes version `1`, byte for byte as before. Version `1` catalogs load unchanged.

A binary that predates this ADR cannot read a version `2` catalog. Its decoder is strict, so it:

- logs the error at open and loads **no** indexes, unique or not;
- fails `ListIndexes`, `CreateIndex`, `DropIndex` and `DropCollection`, and leaves the record untouched;
- **accepts every data write, including duplicates**;
- as a follower, keeps applying records and keeps whatever indexes it had in memory.

Before downgrading, drop the unique indexes (the catalog returns to version `1`). If duplicates are written by an old binary, the next build on a new one ends `failed`. In a rolling upgrade, upgrade followers before creating the first unique index.

## Limits

- Single field, `int` or `string`, within one collection, as in ADR 0006. No composite or partial constraints.
- The guarantee covers only indexable records. It is not a required-field or type constraint.
- Indexed records are refused while the index builds (above).
