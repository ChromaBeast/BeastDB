package main

import (
	"fmt"
	"net"
	"os"
	"strings"
)

// isLoopback determines if an address string resolves to a loopback interface.
func isLoopback(addr string) bool {
	trimmed := strings.TrimSpace(addr)
	if trimmed == "" {
		return true // not bound / disabled
	}

	host := trimmed
	if h, _, err := net.SplitHostPort(trimmed); err == nil {
		host = h
	}

	if host == "" || host == "0.0.0.0" || host == "::" {
		return false // wildcard bind to all external interfaces
	}

	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// validateSecurityConfig ensures that default credentials are not deployed in production
// or exposed on public network interfaces.
func validateSecurityConfig(password, webAddr, grpcAddr string, devMode, insecureAuth bool) error {
	if devMode || insecureAuth {
		return nil
	}

	if password == "admin" {
		isProd := strings.EqualFold(os.Getenv("BEASTDB_ENV"), "production")
		webPublic := webAddr != "" && !isLoopback(webAddr)
		grpcPublic := grpcAddr != "" && !isLoopback(grpcAddr)

		if isProd || webPublic || grpcPublic {
			return fmt.Errorf("insecure credentials detected: default password 'admin' is prohibited on non-loopback listeners (web=%s, grpc=%s) or production environments (BEASTDB_ENV=production). Set BEASTDB_ADMIN_PASSWORD or pass --dev for local sandbox", webAddr, grpcAddr)
		}
	}

	return nil
}

// plaintextTokenWarning returns the startup warning to log when bearer tokens
// would reach a non-loopback gRPC listener in clear text, or "" otherwise.
// TLS needs both certFile and keyFile, matching how main enables it.
func plaintextTokenWarning(grpcAddr, certFile, keyFile, apiToken string, storedTokens int) string {
	hasToken := strings.TrimSpace(apiToken) != "" || storedTokens > 0
	hasTLS := certFile != "" && keyFile != ""
	if !hasToken || hasTLS || isLoopback(grpcAddr) {
		return ""
	}
	return fmt.Sprintf("⚠  SECURITY WARNING: gRPC is listening on %s without TLS, so bearer tokens travel in clear text. Set -tls-cert and -tls-key (or BEASTDB_TLS_CERT and BEASTDB_TLS_KEY) to encrypt them.", grpcAddr)
}

// plaintextPeerTokenWarning is the same warning for a follower, which sends its
// token to the leader. The link is TLS when a certificate or CA is configured,
// matching loadClientTLS.
func plaintextPeerTokenWarning(leaderAddr, certFile, caFile, token string) string {
	if strings.TrimSpace(token) == "" || certFile != "" || caFile != "" || isLoopback(leaderAddr) {
		return ""
	}
	return fmt.Sprintf("⚠  SECURITY WARNING: connecting to the leader at %s without TLS, so this node's bearer token travels in clear text. Set -tls-ca (or BEASTDB_TLS_CA).", leaderAddr)
}
