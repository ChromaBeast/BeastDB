package main

import (
	"errors"
	"flag"
)

// runAdminCommand parses and runs the offline and node-administration commands.
func runAdminCommand(cmd string, args []string) {
	switch cmd {
	case "backup":
		fs := flag.NewFlagSet("backup", flag.ContinueOnError)
		db := fs.String("db", "beast.bin", "Path to source database file")
		wal := fs.String("wal", "beast.wal", "Path to source WAL file")
		out := fs.String("out", "./backup", "Output directory for backup bundle")
		keyFile := fs.String("key-file", "", "Master key file (required if the database is encrypted)")
		parseFlags(fs, args)
		handleErr(runBackupKey(*db, *wal, *out, *keyFile))

	case "verify":
		fs := flag.NewFlagSet("verify", flag.ContinueOnError)
		backupDir := fs.String("backup", "./backup", "Path to backup directory")
		keyFile := fs.String("key-file", "", "Master key file: authenticates every page of an encrypted bundle")
		parseFlags(fs, args)
		handleErr(runVerifyKey(*backupDir, *keyFile))

	case "restore":
		fs := flag.NewFlagSet("restore", flag.ContinueOnError)
		backupDir := fs.String("backup", "./backup", "Path to backup directory")
		dest := fs.String("dest", "./restored", "Destination directory")
		force := fs.Bool("force", false, "Overwrite existing files in destination directory")
		keyFile := fs.String("key-file", "", "Master key file (required for an encrypted bundle)")
		newDir := fs.String("new-dir", "", "Restore into this NEW data directory instead of --dest: it must not exist (or be empty); never overwrites, verifies first, installs only a database that opened cleanly")
		archiveDir := fs.String("wal-archive", "", "Roll the backup forward with the logs in this WAL archive (<data-dir>/wal-archive or its copy)")
		liveWAL := fs.String("wal", "", "With --wal-archive: the source server's own beast.wal, for the latest changes not archived yet (its wal-archive/current must be beside it)")
		to := fs.String("to", "", "With --wal-archive: stop at this time, e.g. 2026-12-25T14:03:00+05:30 (default: the end of the archive)")
		toLSN := fs.Uint64("to-lsn", 0, "With --wal-archive: stop after this record number")
		parseFlags(fs, args)
		rf, err := parseRollForward(*archiveDir, *liveWAL, *to, *toLSN)
		if err == nil && *toLSN == 0 && flagSet(fs, "to-lsn") {
			err = errors.New("--to-lsn must be at least 1")
		}
		handleErr(err)
		if *newDir != "" {
			if *force || flagSet(fs, "dest") {
				handleErr(errors.New("--new-dir cannot be combined with --dest or --force."))
			}
			handleErr(runRestoreNewTo(*backupDir, *newDir, *keyFile, rf))
			return
		}
		_, err = runRestoreTo(*backupDir, *dest, *force, *keyFile, rf)
		handleErr(err)

	case "rejoin":
		fs := flag.NewFlagSet("rejoin", flag.ContinueOnError)
		web := fs.String("web", "http://127.0.0.1:8080", "Web (Studio) address of the fenced node")
		user := fs.String("user", "admin", "Admin username")
		pwFile := fs.String("password-file", "", "File holding the admin password (else BEASTDB_ADMIN_PASSWORD)")
		leader := fs.String("leader", "", "gRPC address (host:port) of the current leader")
		parseFlags(fs, args)
		handleErr(runRejoin(*web, *user, *pwFile, *leader))

	case "keygen":
		fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
		out := fs.String("out", "", "Path of the key file to create (mode 0600; refuses to overwrite)")
		parseFlags(fs, args)
		handleErr(runKeygen(*out))

	case "encrypt", "decrypt", "rekey":
		fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
		db := fs.String("db", "beast.bin", "Path to the database file (server must be stopped)")
		wal := fs.String("wal", "beast.wal", "Path to the WAL file")
		keyFile := fs.String("key-file", "", "Master key file (encrypt: the new key; decrypt/rekey: the current key)")
		newKey := fs.String("new-key-file", "", "rekey: the new master key file")
		rewrap := fs.Bool("rewrap-only", false, "rekey: change only the master key by re-wrapping the data key in <db>.keyring (no data rewrite, data key unchanged)")
		del := fs.Bool("delete-original", false, "Remove the replaced files instead of keeping *.pre*.bak copies")
		parseFlags(fs, args)
		if *keyFile == "" {
			handleErr(errors.New("--key-file is required."))
		}
		switch cmd {
		case "encrypt":
			handleErr(runMigrate("Encrypt", *db, *wal, "", *keyFile, *del))
		case "decrypt":
			handleErr(runMigrate("Decrypt", *db, *wal, *keyFile, "", *del))
		default:
			if *newKey == "" {
				handleErr(errors.New("--new-key-file is required for rekey."))
			}
			if *rewrap {
				handleErr(runRewrap(*db, *keyFile, *newKey))
				return
			}
			handleErr(runMigrate("Rekey", *db, *wal, *keyFile, *newKey, *del))
		}
	}
}
