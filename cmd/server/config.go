package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
	"github.com/ChromaBeast/beastdb/internal/web/auth"
)

// getEnv returns the environment variable value if non-empty, or the fallback.
func getEnv(key, fallback string) string {
	if v := os.Getenv(key); strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fallback
}

// getEnvInt returns the integer environment variable or the fallback.
func getEnvInt(key string, fallback int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// getEnvDuration returns the duration environment variable or the fallback.
func getEnvDuration(key string, fallback time.Duration) time.Duration {
	if d, err := time.ParseDuration(os.Getenv(key)); err == nil {
		return d
	}
	return fallback
}

// loadOrGenerateSessionSecret retrieves secret from env or persists to <dataDir>/session.key.
func loadOrGenerateSessionSecret(dataDir string) ([]byte, error) {
	// 1. Check BEASTDB_SESSION_SECRET env var
	if envSecret := os.Getenv("BEASTDB_SESSION_SECRET"); envSecret != "" {
		if decoded, err := hex.DecodeString(envSecret); err == nil && len(decoded) >= 32 {
			return decoded, nil
		}
		if len(envSecret) >= 32 {
			return []byte(envSecret[:32]), nil
		}
		log.Printf("Warning: BEASTDB_SESSION_SECRET should be at least 32 characters")
	}

	// 2. Check <dataDir>/session.key file
	keyPath := filepath.Join(dataDir, "session.key")
	if data, err := os.ReadFile(keyPath); err == nil && len(data) >= 32 {
		return data[:32], nil
	}

	// 3. Generate fresh cryptographically secure 32-byte secret
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}

	// Persist to session.key with restricted 0600 permissions
	if err := os.WriteFile(keyPath, secret, 0600); err != nil {
		log.Printf("Warning: could not persist session.key to %s: %v", keyPath, err)
	} else {
		log.Printf("Initialized and persisted session secret to %s", keyPath)
	}

	return secret, nil
}

// initTokenStore creates and loads persistent API tokens from partition 0x05.
func initTokenStore(engine *api.Engine) *auth.TokenStore {
	return auth.NewTokenStore(engine, func(start, end uint64) ([]auth.TokenRecord, error) {
		cursor, err := engine.Scan(start, end)
		if err != nil {
			return nil, err
		}
		defer cursor.Close()

		var records []auth.TokenRecord
		for {
			k, rid, ok, err := cursor.Next()
			if err != nil || !ok {
				break
			}
			val, err := engine.ReadTuple(rid)
			if err != nil {
				continue
			}
			records = append(records, auth.TokenRecord{Key: k, Value: val})
		}
		return records, nil
	})
}

// reloadTokens refreshes the token index from storage every interval until ctx ends.
func reloadTokens(ctx context.Context, ts *auth.TokenStore, interval time.Duration) {
	if ts == nil {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := ts.Reload(); err != nil {
				log.Printf("token reload failed: %v", err)
			}
		}
	}
}
