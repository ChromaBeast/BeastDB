package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

const Version = "0.1.0"

func printUsage() {
	fmt.Println("BeastDB CLI (beastctl) - High-Performance Database Tooling")
	fmt.Println()
	fmt.Println("Usage:")
	fmt.Println("  beastctl <command> [arguments]")
	fmt.Println()
	fmt.Println("Available Commands:")
	fmt.Println("  ping               Check database reachability and measure roundtrip latency")
	fmt.Println("  export             Export database or specific partition records to a JSON file")
	fmt.Println("  import             Bulk load records from an exported JSON file")
	fmt.Println("  seed               Seed database with fixture data and display partition stats")
	fmt.Println("  backup             Create an atomic physical database backup bundle with checksum")
	fmt.Println("  verify             Validate manifest and checksums of a backup bundle")
	fmt.Println("  restore            Restore a bundle: --new-dir <dir> into a fresh data directory (never overwrites), or --dest <dir> [--force]; add --wal-archive <dir> --to <time> to restore to a point in time")
	fmt.Println("  keygen             Write a new random master key file for encryption at rest")
	fmt.Println("  encrypt            Convert a stopped plaintext database to encrypted (--key-file)")
	fmt.Println("  decrypt            Convert a stopped encrypted database back to plaintext (--key-file)")
	fmt.Println("  rekey              Re-encrypt a stopped database under a new master key and data key (--key-file, --new-key-file); --rewrap-only changes just the master key, no data rewrite")
	fmt.Println("  rejoin             Rejoin a fenced node as a follower of the new leader (refused if it holds writes the leader lacks)")
	fmt.Println("  collections        list | create | drop named collections (key prefixes)")
	fmt.Println("  index              list | create | drop secondary indexes on JSON fields")
	fmt.Println("  scan               Stream records in a key range, optionally filtered by an index")
	fmt.Println("  get                Retrieve a record value by its 64-bit key")
	fmt.Println("  put                Store or update a key-value record")
	fmt.Println("  delete             Tombstone/delete a record by its 64-bit key")
	fmt.Println("  version            Show beastctl version")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  beastctl ping --addr 127.0.0.1:50051")
	fmt.Println("  beastctl export --out backup.json --partition 0x01")
	fmt.Println("  beastctl seed --file ./fixtures/seed.json")
	fmt.Println("  beastctl put --key 72057594037927936 --value '{\"username\":\"charlie\"}'")
	fmt.Println("  beastctl get --key 72057594037927936")
	fmt.Println("  beastctl collections create --name users")
	fmt.Println("  beastctl index create --name by-age --collection users --field age --type int")
	fmt.Println("  beastctl scan --index by-age --gte 21 --lte 30 --limit 50")
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "ping":
		fs := flag.NewFlagSet("ping", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		_ = fs.Parse(args)
		handleErr(runPing(*addr))

	case "export":
		fs := flag.NewFlagSet("export", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		out := fs.String("out", "export.json", "Output file path (or '-' for stdout)")
		partition := fs.String("partition", "", "Optional partition filter (e.g. 0x01 or 1)")
		_ = fs.Parse(args)
		handleErr(runExport(*addr, *out, *partition, "json"))

	case "import":
		fs := flag.NewFlagSet("import", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		file := fs.String("file", "", "JSON file to import")
		_ = fs.Parse(args)
		if *file == "" {
			fmt.Println("Error: --file argument is required.")
			os.Exit(1)
		}
		handleErr(runImport(*addr, *file, false))

	case "seed":
		fs := flag.NewFlagSet("seed", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		file := fs.String("file", "", "Fixture JSON file to seed")
		_ = fs.Parse(args)
		if *file == "" {
			fmt.Println("Error: --file argument is required.")
			os.Exit(1)
		}
		handleErr(runImport(*addr, *file, true))

	case "get":
		fs := flag.NewFlagSet("get", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		key := fs.Uint64("key", 0, "64-bit record key")
		_ = fs.Parse(args)
		handleErr(runGet(*addr, *key))

	case "put":
		fs := flag.NewFlagSet("put", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		key := fs.Uint64("key", 0, "64-bit record key")
		val := fs.String("value", "", "Record value (JSON or string)")
		_ = fs.Parse(args)
		if *val == "" {
			fmt.Println("Error: --value argument is required.")
			os.Exit(1)
		}
		handleErr(runPut(*addr, *key, *val))

	case "delete":
		fs := flag.NewFlagSet("delete", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		key := fs.Uint64("key", 0, "64-bit record key")
		_ = fs.Parse(args)
		handleErr(runDelete(*addr, *key))

	case "collections":
		fs := flag.NewFlagSet("collections", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		name := fs.String("name", "", "Collection name (create, drop)")
		prefix := fs.Int("prefix", -1, "create: bind to this key prefix 0-255 (default: first free)")
		if len(args) < 1 {
			fmt.Println("Usage: beastctl collections <list|create|drop> [flags]")
			os.Exit(1)
		}
		_ = fs.Parse(args[1:])
		handleErr(runCollections(*addr, args[0], *name, *prefix))

	case "index":
		fs := flag.NewFlagSet("index", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		name := fs.String("name", "", "Index name (create, drop)")
		collection := fs.String("collection", "", "create: collection to index")
		field := fs.String("field", "", "create: dotted JSON field path, e.g. address.city")
		typ := fs.String("type", "", `create: "int" or "string"`)
		if len(args) < 1 {
			fmt.Println("Usage: beastctl index <list|create|drop> [flags]")
			os.Exit(1)
		}
		_ = fs.Parse(args[1:])
		handleErr(runIndexCmd(*addr, args[0], *name, *collection, *field, *typ))

	case "scan":
		fs := flag.NewFlagSet("scan", flag.ExitOnError)
		addr := fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
		var a scanArgs
		fs.Uint64Var(&a.start, "start", 0, "First key of the range")
		fs.Uint64Var(&a.end, "end", ^uint64(0), "Last key of the range (inclusive)")
		fs.Uint64Var(&a.limit, "limit", 0, "Maximum records (0 = no limit)")
		fs.StringVar(&a.index, "index", "", "Filter through this secondary index")
		fs.StringVar(&a.eq, "eq", "", "With --index: field equals value")
		fs.StringVar(&a.gte, "gte", "", "With --index: field >= value")
		fs.StringVar(&a.lte, "lte", "", "With --index: field <= value")
		_ = fs.Parse(args)
		fs.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "eq":
				a.hasEq = true
			case "gte":
				a.hasGte = true
			case "lte":
				a.hasLte = true
			}
		})
		if a.index != "" && !a.hasEq && !a.hasGte && !a.hasLte {
			fmt.Println("Error: --index needs --eq, or --gte and/or --lte.")
			os.Exit(1)
		}
		if a.index == "" && (a.hasEq || a.hasGte || a.hasLte) {
			fmt.Println("Error: --eq/--gte/--lte need --index.")
			os.Exit(1)
		}
		handleErr(runScan(*addr, a))

	case "backup":
		fs := flag.NewFlagSet("backup", flag.ExitOnError)
		db := fs.String("db", "beast.bin", "Path to source database file")
		wal := fs.String("wal", "beast.wal", "Path to source WAL file")
		out := fs.String("out", "./backup", "Output directory for backup bundle")
		keyFile := fs.String("key-file", "", "Master key file (required if the database is encrypted)")
		_ = fs.Parse(args)
		handleErr(runBackupKey(*db, *wal, *out, *keyFile))

	case "verify":
		fs := flag.NewFlagSet("verify", flag.ExitOnError)
		backupDir := fs.String("backup", "./backup", "Path to backup directory")
		keyFile := fs.String("key-file", "", "Master key file: authenticates every page of an encrypted bundle")
		_ = fs.Parse(args)
		handleErr(runVerifyKey(*backupDir, *keyFile))

	case "restore":
		fs := flag.NewFlagSet("restore", flag.ExitOnError)
		backupDir := fs.String("backup", "./backup", "Path to backup directory")
		dest := fs.String("dest", "./restored", "Destination directory")
		force := fs.Bool("force", false, "Overwrite existing files in destination directory")
		keyFile := fs.String("key-file", "", "Master key file (required for an encrypted bundle)")
		newDir := fs.String("new-dir", "", "Restore into this NEW data directory instead of --dest: it must not exist (or be empty); never overwrites, verifies first, installs only a database that opened cleanly")
		archiveDir := fs.String("wal-archive", "", "Roll the backup forward with the logs in this WAL archive (<data-dir>/wal-archive or its copy)")
		liveWAL := fs.String("wal", "", "With --wal-archive: the source server's own beast.wal, for the latest changes not archived yet (its wal-archive/current must be beside it)")
		to := fs.String("to", "", "With --wal-archive: stop at this time, e.g. 2026-12-25T14:03:00+05:30 (default: the end of the archive)")
		toLSN := fs.Uint64("to-lsn", 0, "With --wal-archive: stop after this record number")
		_ = fs.Parse(args)
		rf, err := parseRollForward(*archiveDir, *liveWAL, *to, *toLSN)
		if err == nil && *toLSN == 0 && flagSet(fs, "to-lsn") {
			err = errors.New("--to-lsn must be at least 1")
		}
		handleErr(err)
		if *newDir != "" {
			if *force || flagSet(fs, "dest") {
				fmt.Println("Error: --new-dir cannot be combined with --dest or --force.")
				os.Exit(1)
			}
			handleErr(runRestoreNewTo(*backupDir, *newDir, *keyFile, rf))
			break
		}
		_, err = runRestoreTo(*backupDir, *dest, *force, *keyFile, rf)
		handleErr(err)

	case "rejoin":
		fs := flag.NewFlagSet("rejoin", flag.ExitOnError)
		web := fs.String("web", "http://127.0.0.1:8080", "Web (Studio) address of the fenced node")
		user := fs.String("user", "admin", "Admin username")
		pwFile := fs.String("password-file", "", "File holding the admin password (else BEASTDB_ADMIN_PASSWORD)")
		leader := fs.String("leader", "", "gRPC address (host:port) of the current leader")
		_ = fs.Parse(args)
		handleErr(runRejoin(*web, *user, *pwFile, *leader))

	case "keygen":
		fs := flag.NewFlagSet("keygen", flag.ExitOnError)
		out := fs.String("out", "", "Path of the key file to create (mode 0600; refuses to overwrite)")
		_ = fs.Parse(args)
		handleErr(runKeygen(*out))

	case "encrypt", "decrypt", "rekey":
		fs := flag.NewFlagSet(cmd, flag.ExitOnError)
		db := fs.String("db", "beast.bin", "Path to the database file (server must be stopped)")
		wal := fs.String("wal", "beast.wal", "Path to the WAL file")
		keyFile := fs.String("key-file", "", "Master key file (encrypt: the new key; decrypt/rekey: the current key)")
		newKey := fs.String("new-key-file", "", "rekey: the new master key file")
		rewrap := fs.Bool("rewrap-only", false, "rekey: change only the master key by re-wrapping the data key in <db>.keyring (no data rewrite, data key unchanged)")
		del := fs.Bool("delete-original", false, "Remove the replaced files instead of keeping *.pre*.bak copies")
		_ = fs.Parse(args)
		if *keyFile == "" {
			fmt.Println("Error: --key-file is required.")
			os.Exit(1)
		}
		switch cmd {
		case "encrypt":
			handleErr(runMigrate("Encrypt", *db, *wal, "", *keyFile, *del))
		case "decrypt":
			handleErr(runMigrate("Decrypt", *db, *wal, *keyFile, "", *del))
		default:
			if *newKey == "" {
				fmt.Println("Error: --new-key-file is required for rekey.")
				os.Exit(1)
			}
			if *rewrap {
				handleErr(runRewrap(*db, *keyFile, *newKey))
				return
			}
			handleErr(runMigrate("Rekey", *db, *wal, *keyFile, *newKey, *del))
		}

	case "version":
		fmt.Printf("beastctl v%s\n", Version)

	case "help", "-h", "--help":
		printUsage()

	default:
		fmt.Printf("Unknown command: %s\n\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func handleErr(err error) {
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
}
