package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

const Version = "0.1.0"

// Exit statuses, documented in the help text and the README.
const (
	exitError    = 1
	exitNotFound = 2
)

// errNotFound marks a get or delete of a key that does not exist.
var errNotFound = errors.New("not found")

func main() {
	if len(os.Args) < 2 {
		printUsage(os.Stderr)
		os.Exit(exitError)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "ping", "export", "import", "seed", "get", "put", "delete", "collections", "index", "scan":
		runServerCommand(cmd, args)

	case "backup", "verify", "restore", "rejoin", "keygen", "encrypt", "decrypt", "rekey":
		runAdminCommand(cmd, args)

	case "version":
		fmt.Printf("beastctl v%s\n", Version)

	case "help", "-h", "--help":
		printUsage(os.Stdout)

	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", cmd)
		printUsage(os.Stderr)
		os.Exit(exitError)
	}
}

// parseFlags parses a command's flags. A bad flag exits with exitError: the
// flag package's own ExitOnError status is 2, which here means "not found".
func parseFlags(fs *flag.FlagSet, args []string) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			os.Exit(0)
		}
		os.Exit(exitError) // fs has already reported it on stderr
	}
}

func handleErr(err error) {
	if err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	if errors.Is(err, errNotFound) {
		os.Exit(exitNotFound)
	}
	os.Exit(exitError)
}
