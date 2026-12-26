package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

// runServerCommand parses and runs the commands that talk to a server over gRPC.
func runServerCommand(cmd string, args []string) {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	addr := addrFlag(fs)

	// parse also checks what every server command shares.
	parse := func(args []string) {
		parseFlags(fs, args)
		if connTimeout <= 0 {
			handleErr(errors.New("--timeout must be positive"))
		}
	}

	// Key 0 is a valid key, so a forgotten --key must not mean it.
	requireKey := func() {
		if !flagSet(fs, "key") {
			handleErr(errors.New("--key is required"))
		}
	}

	switch cmd {
	case "ping":
		jsonFlag(fs)
		parse(args)
		handleErr(runPing(*addr))

	case "export":
		out := fs.String("out", "export.json", "Output file path (or '-' for stdout)")
		partition := fs.String("partition", "", "Optional partition filter (e.g. 0x01 or 1)")
		parse(args)
		handleErr(runExport(*addr, *out, *partition, "json"))

	case "import", "seed":
		file := fs.String("file", "", "JSON file to import")
		parse(args)
		if *file == "" {
			handleErr(errors.New("--file argument is required."))
		}
		handleErr(runImport(*addr, *file, cmd == "seed"))

	case "get":
		key := fs.Uint64("key", 0, "64-bit record key")
		valueOnly := fs.Bool("value-only", false, "Write the raw value bytes and nothing else")
		jsonFlag(fs)
		parse(args)
		requireKey()
		if *valueOnly && jsonOutput {
			handleErr(errors.New("give only one of --json and --value-only"))
		}
		handleErr(runGet(*addr, *key, *valueOnly))

	case "put":
		key := fs.Uint64("key", 0, "64-bit record key")
		src := valueFlags(fs)
		jsonFlag(fs)
		parse(args)
		requireKey()
		value, err := src.read(fs, os.Stdin)
		handleErr(err)
		handleErr(runPut(*addr, *key, value))

	case "delete":
		key := fs.Uint64("key", 0, "64-bit record key")
		jsonFlag(fs)
		parse(args)
		requireKey()
		handleErr(runDelete(*addr, *key))

	case "collections":
		name := fs.String("name", "", "Collection name (create, drop)")
		prefix := fs.Int("prefix", -1, "create: bind to this key prefix 0-255 (default: first free)")
		jsonFlag(fs)
		action := subcommand(cmd, args)
		parse(args[1:])
		handleErr(jsonOnlyForList(action))
		handleErr(runCollections(*addr, action, *name, *prefix))

	case "index":
		name := fs.String("name", "", "Index name (create, drop)")
		collection := fs.String("collection", "", "create: collection to index")
		field := fs.String("field", "", "create: dotted JSON field path, e.g. address.city")
		typ := fs.String("type", "", `create: "int" or "string"`)
		jsonFlag(fs)
		action := subcommand(cmd, args)
		parse(args[1:])
		handleErr(jsonOnlyForList(action))
		handleErr(runIndexCmd(*addr, action, *name, *collection, *field, *typ))

	case "scan":
		var a scanArgs
		fs.Uint64Var(&a.start, "start", 0, "First key of the range")
		fs.Uint64Var(&a.end, "end", ^uint64(0), "Last key of the range (inclusive)")
		fs.Uint64Var(&a.limit, "limit", 0, "Maximum records (0 = no limit)")
		fs.StringVar(&a.index, "index", "", "Filter through this secondary index")
		fs.StringVar(&a.eq, "eq", "", "With --index: field equals value")
		fs.StringVar(&a.gte, "gte", "", "With --index: field >= value")
		fs.StringVar(&a.lte, "lte", "", "With --index: field <= value")
		jsonFlag(fs)
		parse(args)
		a.hasEq, a.hasGte, a.hasLte = flagSet(fs, "eq"), flagSet(fs, "gte"), flagSet(fs, "lte")
		if a.index != "" && !a.hasEq && !a.hasGte && !a.hasLte {
			handleErr(errors.New("--index needs --eq, or --gte and/or --lte."))
		}
		if a.index == "" && (a.hasEq || a.hasGte || a.hasLte) {
			handleErr(errors.New("--eq/--gte/--lte need --index."))
		}
		handleErr(runScan(*addr, a))
	}
}

// subcommand returns the action of `beastctl <cmd> <action>`.
func subcommand(cmd string, args []string) string {
	if len(args) < 1 {
		fmt.Fprintf(os.Stderr, "Usage: beastctl %s <list|create|drop> [flags]\n", cmd)
		os.Exit(exitError)
	}
	return args[0]
}

func jsonOnlyForList(action string) error {
	if jsonOutput && action != "list" {
		return errors.New("--json is only supported with list")
	}
	return nil
}
