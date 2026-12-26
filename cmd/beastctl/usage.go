package main

import (
	"fmt"
	"io"
	"strings"
)

var usageLines = []string{
	"BeastDB CLI (beastctl) - High-Performance Database Tooling",
	"",
	"Usage:",
	"  beastctl <command> [arguments]",
	"",
	"Available Commands:",
	"  ping               Check database reachability and measure roundtrip latency",
	"  export             Export database or specific partition records to a JSON file",
	"  import             Bulk load records from an exported JSON file",
	"  seed               Seed database with fixture data and display partition stats",
	"  backup             Create an atomic physical database backup bundle with checksum",
	"  verify             Validate manifest and checksums of a backup bundle",
	"  restore            Restore a bundle: --new-dir <dir> into a fresh data directory (never overwrites), or --dest <dir> [--force]; add --wal-archive <dir> --to <time> to restore to a point in time",
	"  keygen             Write a new random master key file for encryption at rest",
	"  encrypt            Convert a stopped plaintext database to encrypted (--key-file)",
	"  decrypt            Convert a stopped encrypted database back to plaintext (--key-file)",
	"  rekey              Re-encrypt a stopped database under a new master key and data key (--key-file, --new-key-file); --rewrap-only changes just the master key, no data rewrite",
	"  rejoin             Rejoin a fenced node as a follower of the new leader (refused if it holds writes the leader lacks)",
	"  collections        list | create | drop named collections (key prefixes)",
	"  index              list | create | drop secondary indexes on JSON fields",
	"  scan               Stream records in a key range, optionally filtered by an index",
	"  get                Retrieve a record value by its 64-bit key; --value-only writes just its bytes",
	"  put                Store or update a record from --value, --value-file (- for stdin) or --value-base64",
	"  delete             Tombstone/delete a record by its 64-bit key",
	"  version            Show beastctl version",
	"",
	"gRPC commands that connect to BeastDB take --addr, --timeout, --tls, --tls-ca,",
	"--tls-cert, --tls-key and --tls-server-name, and read BEASTDB_API_TOKEN.",
	"--timeout (default 10s) bounds connecting and each call; for scan and export it",
	"bounds the wait for each record, not the whole stream.",
	"",
	"get, put, delete, scan, ping, collections list and index list take --json.",
	"Keys are JSON strings; a value is \"value\" if valid UTF-8, else \"value_base64\".",
	"scan --json writes one object per line.",
	"",
	"Exit status:",
	"  0  success",
	"  1  any other error",
	"  2  get or delete of a key that does not exist",
	"",
	"Examples:",
	"  beastctl ping --addr 127.0.0.1:50051",
	"  beastctl ping --addr db.example.com:50051 --tls-ca ca.pem",
	"  beastctl export --out backup.json --partition 0x01",
	"  beastctl seed --file ./fixtures/seed.json",
	"  beastctl put --key 72057594037927936 --value '{\"username\":\"charlie\"}'",
	"  beastctl put --key 72057594037927936 --value-file - < record.json",
	"  beastctl get --key 72057594037927936 --value-only > record.json",
	"  beastctl collections create --name users",
	"  beastctl index create --name by-age --collection users --field age --type int",
	"  beastctl scan --index by-age --gte 21 --lte 30 --limit 50",
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, strings.Join(usageLines, "\n"))
}
