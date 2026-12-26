package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/archive"
	"github.com/ChromaBeast/beastdb/internal/backup"
	"github.com/ChromaBeast/beastdb/internal/crypt"
	"github.com/ChromaBeast/beastdb/internal/logbuf"
	"github.com/ChromaBeast/beastdb/internal/replication"
	"github.com/ChromaBeast/beastdb/internal/runtimecfg"
	"github.com/ChromaBeast/beastdb/internal/web"
	"github.com/ChromaBeast/beastdb/internal/web/handler"
	"google.golang.org/grpc"
)

const Version = "0.1.0-release"

func main() {
	role := flag.String("role", getEnv("BEASTDB_ROLE", "leader"), "Node cluster role: leader or follower")
	bindAddr := flag.String("bind-addr", getEnv("BEASTDB_BIND_ADDR", "127.0.0.1"), "Bind address for gRPC service")
	port := flag.Int("port", getEnvInt("BEASTDB_PORT", 50051), "Port for gRPC service")
	leaderAddr := flag.String("leader-addr", getEnv("BEASTDB_LEADER_ADDR", "127.0.0.1:50051"), "Leader node address for replication")
	dataDir := flag.String("data-dir", getEnv("BEASTDB_DATA_DIR", "./data"), "Directory to store data and WAL files")
	poolSize := flag.Int("pool-size", getEnvInt("BEASTDB_POOL_SIZE", 128), "Buffer pool frame capacity (4KB blocks)")
	replicaID := flag.String("replica-id", getEnv("BEASTDB_REPLICA_ID", "replica-1"), "Unique identifier for this replica node")
	webAddr := flag.String("web-addr", getEnv("BEASTDB_WEB_ADDR", "127.0.0.1:8080"), "Address for the web admin console (empty to disable)")
	adminPassword := flag.String("admin-password", getEnv("BEASTDB_ADMIN_PASSWORD", "admin"), "Initial admin user password (or BEASTDB_ADMIN_PASSWORD)")
	resetAdmin2FA := flag.Bool("reset-admin-2fa", false, "Remove the admin account's two-factor sign-in at startup (lost device and recovery codes)")
	partitionConfig := flag.String("partition-config", getEnv("BEASTDB_PARTITION_CONFIG", ""), "Path to partitions.json defining Studio partition labels (optional)")
	apiToken := flag.String("api-token", getEnv("BEASTDB_API_TOKEN", ""), "Bearer token for gRPC authentication (or BEASTDB_API_TOKEN)")
	leaderToken := flag.String("leader-token", getEnv("BEASTDB_LEADER_TOKEN", ""), "Bearer token this node presents to a leader for replication and rejoin (admin or replication-role token; or BEASTDB_LEADER_TOKEN). Defaults to -api-token, so nodes that share one token need not set it")
	tlsCert := flag.String("tls-cert", getEnv("BEASTDB_TLS_CERT", ""), "Path to TLS server/client certificate file (PEM)")
	tlsKey := flag.String("tls-key", getEnv("BEASTDB_TLS_KEY", ""), "Path to TLS server/client private key file (PEM)")
	tlsCA := flag.String("tls-ca", getEnv("BEASTDB_TLS_CA", ""), "Path to TLS CA certificate file (PEM)")
	insecureAuth := flag.Bool("insecure-auth", false, "Permit default credentials on public interfaces (unsafe, for testing only)")
	devMode := flag.Bool("dev", false, "Run in ephemeral emulator mode with temporary storage auto-purged on exit")
	walCheckpointMB := flag.Int("wal-checkpoint-mb", getEnvInt("BEASTDB_WAL_CHECKPOINT_MB", 64), "Checkpoint and rotate the WAL once it exceeds this many MiB")
	encKeyFile := flag.String("encryption-key-file", getEnv("BEASTDB_ENCRYPTION_KEY_FILE", ""), "Master key file (32 raw bytes or 64 hex chars; env:NAME and exec:CMD specs also accepted) enabling encryption at rest; see docs/adr/0003-encryption-at-rest.md")
	encKeyEnv := flag.String("encryption-key-env", getEnv("BEASTDB_ENCRYPTION_KEY_ENV", ""), "NAME of an environment variable holding the master key (32 raw bytes or 64 hex chars); the key file or command is preferred, see the encryption runbook")
	encKeyCmd := flag.String("encryption-key-cmd", getEnv("BEASTDB_ENCRYPTION_KEY_CMD", ""), "Command whose stdout is the master key (run without a shell; a JSON array gives exact argv): the hook for a KMS wrapper")
	walTruncateCorrupt := flag.Bool("wal-truncate-corrupt", getEnv("BEASTDB_WAL_TRUNCATE_CORRUPT", "") == "true", "Open even if the WAL is damaged in the middle, cutting it at the damage (acknowledged writes after it are lost; the cut bytes are saved to <wal>.discarded)")
	copyDir := flag.String("backup-copy-dir", getEnv("BEASTDB_BACKUP_COPY_DIR", ""), "Also copy each finished backup into this directory (a mounted share or second disk)")
	copyExec := flag.String("backup-copy-exec", getEnv("BEASTDB_BACKUP_COPY_EXEC", ""), "Program run as `program <bundle-dir> <backup-id>` after each backup to ship it off this host (aws, rclone, scp wrapper); it holds any credentials")
	copyTimeout := flag.Duration("backup-copy-timeout", 30*time.Minute, "Time limit for -backup-copy-exec")
	walArchive := flag.Bool("wal-archive", getEnv("BEASTDB_WAL_ARCHIVE", "") == "true", "Keep closed WAL files in <data-dir>/wal-archive so a backup can be restored to a chosen time (see docs/runbooks/disaster-recovery.md)")
	walArchiveInterval := flag.Duration("wal-archive-interval", getEnvDuration("BEASTDB_WAL_ARCHIVE_INTERVAL", 5*time.Minute), "With -wal-archive: close and archive the open WAL file at least this often")
	walArchiveKeep := flag.Duration("wal-archive-keep", getEnvDuration("BEASTDB_WAL_ARCHIVE_KEEP", 7*24*time.Hour), "With -wal-archive: how far back a restore must be able to reach; older local files are deleted once a backup covers them")
	walArchiveExec := flag.String("wal-archive-exec", getEnv("BEASTDB_WAL_ARCHIVE_EXEC", ""), "With -wal-archive: program run as `program <file> <history>/<name>` to ship each archived WAL file off this host (-backup-copy-dir copies them there without it)")
	flag.Parse()

	keySpec, err := crypt.SpecFromParts(*encKeyFile, *encKeyEnv, *encKeyCmd)
	if err != nil {
		log.Fatalf("%v", err)
	}

	// Tee the std logger into an in-memory tail for Studio; stderr output is unchanged.
	logs := logbuf.New(logbuf.DefaultCapacity)
	for _, secret := range []string{*apiToken, *leaderToken, os.Getenv("BEASTDB_METRICS_TOKEN"), nonDefault(*adminPassword)} {
		logs.AddSecret(secret)
	}
	log.SetOutput(logs.Tee(os.Stderr))

	grpcBind := fmt.Sprintf("%s:%d", *bindAddr, *port)
	if *devMode {
		cleanup := setupDevMode(dataDir, webAddr, adminPassword, *port)
		defer cleanup()
	} else {
		if err := validateSecurityConfig(*adminPassword, *webAddr, grpcBind, *devMode, *insecureAuth); err != nil {
			log.Fatalf("FATAL: %v", err)
		}
		if *adminPassword == "admin" {
			log.Println("⚠️  SECURITY WARNING: Using default password 'admin' on loopback. Set BEASTDB_ADMIN_PASSWORD in production!")
		}
	}

	log.Printf("Starting BeastDB v%s [Role: %s] on %s...", Version, *role, grpcBind)
	if err := os.MkdirAll(*dataDir, 0755); err != nil {
		log.Fatalf("Failed to create data directory: %v", err)
	}

	engine, err := api.NewEngineWithOptions(filepath.Join(*dataDir, "beast.bin"), filepath.Join(*dataDir, "beast.wal"), *poolSize, api.Options{TruncateCorruptWAL: *walTruncateCorrupt, KeyFile: keySpec})
	if err != nil {
		log.Fatalf("Failed to initialize database engine: %v", err)
	}

	ckptCtx, stopCkpt := context.WithCancel(context.Background())
	defer stopCkpt()

	// Settings an admin can change in Studio without a restart; saved values
	// in runtime-settings.json override the matching flags.
	runtimeCfg, rtErr := runtimecfg.Load(*dataDir, runtimecfg.Values{WALCheckpointMB: *walCheckpointMB, LoginMaxAttempts: 5, LoginWindowSeconds: 30, BackupKeep: 7, BackupOffsite: 1})
	if rtErr != nil {
		log.Printf("Warning: ignoring runtime settings file: %v", rtErr)
	}

	// Server-managed backups (create, verify, download, optional schedule).
	backups := backup.NewManager(engine, filepath.Join(*dataDir, "backups"))
	switch {
	case *copyDir != "" && *copyExec != "":
		log.Fatal("FATAL: set only one of -backup-copy-dir and -backup-copy-exec")
	case *copyDir != "":
		backups.SetDestination(backup.DirDestination{Path: *copyDir})
	case *copyExec != "":
		backups.SetDestination(backup.ExecDestination{Program: *copyExec, Timeout: *copyTimeout})
	}
	runtimeCfg.Subscribe(func(v runtimecfg.Values) {
		backups.SetOffsite(v.BackupOffsite == 1)
		backups.Configure(time.Duration(v.BackupIntervalMinutes)*time.Minute, v.BackupKeep)
	})
	if *walArchive {
		if err := startWALArchive(ckptCtx, engine, backups, walArchiveConfig{
			root: filepath.Join(*dataDir, archive.DirName), interval: *walArchiveInterval, keep: *walArchiveKeep,
			copyDir: *copyDir, exec: *walArchiveExec, execTimeout: *copyTimeout,
		}); err != nil {
			log.Fatalf("FATAL: %v", err)
		}
	} else if *walArchiveExec != "" {
		log.Fatal("FATAL: -wal-archive-exec needs -wal-archive")
	}
	// After the archive is set up: a checkpoint before that would discard a log.
	engine.StartAutoCheckpoint(ckptCtx, 10*time.Second, int64(*walCheckpointMB)<<20)
	runtimeCfg.Subscribe(func(v runtimecfg.Values) { engine.SetCheckpointThreshold(int64(v.WALCheckpointMB) << 20) })
	backups.Start(ckptCtx)

	tokenStore := initTokenStore(engine)
	grpcOpts := api.MessageSizeServerOptions()
	// Metrics interceptors run first so they also observe auth rejections.
	grpcOpts = append(grpcOpts, grpc.ChainUnaryInterceptor(api.MetricsUnaryInterceptor()), grpc.ChainStreamInterceptor(api.MetricsStreamInterceptor()))
	if *tlsCert != "" && *tlsKey != "" {
		creds, err := loadServerTLS(*tlsCert, *tlsKey, *tlsCA)
		if err != nil {
			log.Fatalf("Failed to initialize server TLS: %v", err)
		}
		grpcOpts = append(grpcOpts, grpc.Creds(creds))
		log.Printf("🔒 gRPC service secured with TLS transport credentials.")
	}
	if *apiToken != "" || tokenStore != nil {
		authInterceptor := api.NewAuthInterceptor(*apiToken, tokenStore)
		grpcOpts = append(grpcOpts, grpc.ChainUnaryInterceptor(authInterceptor.Unary()), grpc.ChainStreamInterceptor(authInterceptor.Stream()))
		if *apiToken != "" {
			log.Printf("🔐 gRPC service protected with Bearer token authentication.")
		}
	}
	if msg := plaintextTokenWarning(grpcBind, *tlsCert, *tlsKey, *apiToken, len(tokenStore.List())); msg != "" {
		log.Println(msg)
	}

	grpcServer := api.NewGRPCServer(engine, grpcOpts...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Every node serves the replication service; it hands out WAL only while the
	// node is a leader (or a fenced former leader). The persisted epoch and role
	// in <data-dir>/cluster-state.json decide the starting role, so a restart
	// cannot undo a promotion or un-fence an old leader.
	flagRole := replication.RoleFollower
	if *role == "leader" {
		flagRole = replication.RoleLeader
	}
	repServer := replication.NewLeaderServer(engine.WALPath())
	repServer.SetWALCipher(engine.WALCipher())
	repServer.SetDurableLSN(engine.DurableLSN)
	repServer.RegisterService(grpcServer.RawServer())
	cluster, err := replication.NewCluster(engine, *dataDir, *replicaID, flagRole, repServer)
	if err != nil {
		log.Fatalf("FATAL: %v", err)
	}
	replicaSource = repServer
	clusterControl = cluster
	clientCreds, err := loadClientTLS(*tlsCert, *tlsKey, *tlsCA)
	if err != nil {
		log.Fatalf("Failed to initialize replication client TLS: %v", err)
	}
	peerToken := *leaderToken
	if peerToken == "" {
		peerToken = *apiToken
	}
	dialLeader := func(addr string) (*grpc.ClientConn, error) {
		opts := []grpc.DialOption{grpc.WithTransportCredentials(clientCreds), api.MessageSizeDialOption()}
		if peerToken != "" {
			opts = append(opts, grpc.WithPerRPCCredentials(bearerToken(peerToken)))
		}
		return grpc.NewClient(addr, opts...)
	}
	cluster.SetRejoinSupport(ctx, dialLeader)
	switch cluster.Role() {
	case replication.RoleFollower:
		log.Printf("🔒 Node running in follower mode at epoch %d: engine write path set to read-only.", cluster.Epoch())
		if msg := plaintextPeerTokenWarning(*leaderAddr, *tlsCert, *tlsCA, peerToken); msg != "" {
			log.Println(msg)
		}
		conn, err := dialLeader(*leaderAddr)
		if err != nil {
			log.Fatalf("Failed to dial leader node: %v", err)
		}
		defer conn.Close()
		// Tokens arrive through replication, so refresh the in-memory index
		// periodically; otherwise a token revoked on the leader stays valid
		// here until this node restarts.
		go reloadTokens(ctx, tokenStore, 15*time.Second)
		cluster.RunFollower(ctx, replication.NewFollowerClient(*replicaID, engine, conn))
	case replication.RoleFenced:
		log.Printf("🔒 Node was fenced at epoch %d: it stays read-only. Rejoin it as a follower with `beastctl rejoin` (refused if it holds writes the new leader lacks), or wipe its data directory to reseed it.", cluster.Epoch())
	}

	var partitions []handler.PartitionEntry
	cfgPath := *partitionConfig
	if cfgPath == "" {
		for _, c := range []string{"partitions.json", "beastdb-partitions.json", filepath.Join(*dataDir, "partitions.json")} {
			if _, err := os.Stat(c); err == nil {
				cfgPath = c
				break
			}
		}
	}
	if cfgPath != "" {
		if data, err := os.ReadFile(cfgPath); err == nil {
			if err := json.Unmarshal(data, &partitions); err == nil {
				log.Printf("[Studio] Loaded %d partition definitions from %s", len(partitions), cfgPath)
			} else {
				log.Printf("[Studio] Warning: failed to parse %s: %v", cfgPath, err)
			}
		} else {
			log.Printf("[Studio] Warning: failed to read %s: %v", cfgPath, err)
		}
	}

	logs.AddSecret(nonDefault(*adminPassword)) // dev mode generates its password after flag parsing
	webOpts := web.Options{
		Logs:    logs,
		Runtime: runtimeCfg,
		Backups: backups,
		Settings: handler.RuntimeSettings{
			GRPCAddr: grpcBind, WebAddr: *webAddr, DataDir: *dataDir, PoolSize: *poolSize,
			WALCheckpointMB: *walCheckpointMB, ReplicaID: *replicaID, LeaderAddr: *leaderAddr,
			TLSEnabled: *tlsCert != "" && *tlsKey != "", MutualTLS: *tlsCA != "",
			APITokenConfigured: *apiToken != "", MetricsTokenSet: os.Getenv("BEASTDB_METRICS_TOKEN") != "",
			PartitionConfigPath: cfgPath, DevMode: *devMode, InsecureAuthOverride: *insecureAuth,
			Encryption: engine.Encryption(),
		},
	}
	webOpts.Cluster = clusterControl
	resetAdminTwoFactor = *resetAdmin2FA
	stopWeb := startWebServer(*webAddr, *dataDir, *role, *adminPassword, engine, partitions, tokenStore, webOpts, *apiToken, os.Getenv("BEASTDB_METRICS_TOKEN"))
	defer stopWeb()

	lis, err := net.Listen("tcp", grpcBind)
	if err != nil {
		log.Fatalf("Failed to listen on %s: %v", grpcBind, err)
	}
	go func() {
		log.Printf("BeastDB gRPC server listening on %s", lis.Addr().String())
		if err := grpcServer.Serve(lis); err != nil {
			log.Printf("gRPC server terminated: %v", err)
		}
	}()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	sig := <-sigChan
	log.Printf("Received signal %s. Initiating graceful shutdown...", sig)

	cancel()
	stopCkpt()
	grpcServer.GracefulStop()
	if err := engine.Close(); err != nil {
		log.Printf("Error flushing engine to disk: %v", err)
	}
	log.Println("BeastDB stopped cleanly. Goodbye!")
}

// nonDefault returns "" for the well-known default password so ordinary log
// text containing the word is not masked; any real password is redacted.
func nonDefault(pw string) string {
	if pw == "admin" {
		return ""
	}
	return pw
}
