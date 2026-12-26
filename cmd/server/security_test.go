package main

import (
	"os"
	"strings"
	"testing"
)

func TestIsLoopback(t *testing.T) {
	tests := []struct {
		addr string
		want bool
	}{
		{"127.0.0.1:50051", true},
		{"localhost:8080", true},
		{"127.0.0.5:80", true},
		{"[::1]:50051", true},
		{"", true},
		{":50051", false},
		{"0.0.0.0:8080", false},
		{"192.168.1.100:50051", false},
		{"10.0.0.1:8080", false},
	}

	for _, tt := range tests {
		got := isLoopback(tt.addr)
		if got != tt.want {
			t.Errorf("isLoopback(%q) = %v; want %v", tt.addr, got, tt.want)
		}
	}
}

func TestValidateSecurityConfig(t *testing.T) {
	// Dev mode allows admin/admin
	if err := validateSecurityConfig("admin", "0.0.0.0:8080", "0.0.0.0:50051", true, false); err != nil {
		t.Fatalf("dev mode should allow default password: %v", err)
	}

	// Insecure flag allows admin/admin
	if err := validateSecurityConfig("admin", "0.0.0.0:8080", "0.0.0.0:50051", false, true); err != nil {
		t.Fatalf("insecure-auth flag should allow default password: %v", err)
	}

	// Loopback allows admin/admin with warning
	if err := validateSecurityConfig("admin", "127.0.0.1:8080", "127.0.0.1:50051", false, false); err != nil {
		t.Fatalf("loopback should allow admin/admin: %v", err)
	}

	// Public web listener rejects admin/admin
	if err := validateSecurityConfig("admin", "0.0.0.0:8080", "127.0.0.1:50051", false, false); err == nil {
		t.Fatal("expected error on public web listener with default admin")
	}

	// Public gRPC listener rejects admin/admin
	if err := validateSecurityConfig("admin", "127.0.0.1:8080", ":50051", false, false); err == nil {
		t.Fatal("expected error on public grpc listener with default admin")
	}

	// Production environment rejects admin/admin even on loopback
	os.Setenv("BEASTDB_ENV", "production")
	defer os.Unsetenv("BEASTDB_ENV")
	if err := validateSecurityConfig("admin", "127.0.0.1:8080", "127.0.0.1:50051", false, false); err == nil {
		t.Fatal("expected error in production env with default admin")
	}

	// Custom strong password passes
	if err := validateSecurityConfig("super-secret-password-123", "0.0.0.0:8080", ":50051", false, false); err != nil {
		t.Fatalf("custom password should pass: %v", err)
	}
}

func TestPlaintextTokenWarning(t *testing.T) {
	tests := []struct {
		name         string
		addr         string
		cert, key    string
		apiToken     string
		storedTokens int
		warn         bool
	}{
		{name: "public plaintext with api token", addr: "0.0.0.0:50051", apiToken: "t", warn: true},
		{name: "public plaintext with stored token", addr: "10.0.0.1:50051", storedTokens: 1, warn: true},
		{name: "wildcard empty host", addr: ":50051", apiToken: "t", warn: true},
		{name: "certificate without key", addr: "0.0.0.0:50051", cert: "server.crt", apiToken: "t", warn: true},
		{name: "key without certificate", addr: "0.0.0.0:50051", key: "server.key", apiToken: "t", warn: true},
		{name: "loopback IPv4", addr: "127.0.0.1:50051", apiToken: "t"},
		{name: "loopback IPv6", addr: "[::1]:50051", apiToken: "t"},
		{name: "localhost", addr: "localhost:50051", storedTokens: 1},
		{name: "TLS", addr: "0.0.0.0:50051", cert: "server.crt", key: "server.key", apiToken: "t", storedTokens: 1},
		{name: "no token", addr: "0.0.0.0:50051"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := plaintextTokenWarning(tt.addr, tt.cert, tt.key, tt.apiToken, tt.storedTokens)
			if !tt.warn {
				if got != "" {
					t.Fatalf("expected no warning, got %q", got)
				}
				return
			}
			for _, want := range []string{"clear text", "-tls-cert", "-tls-key", tt.addr} {
				if !strings.Contains(got, want) {
					t.Errorf("warning %q does not mention %q", got, want)
				}
			}
		})
	}
}

func TestPlaintextPeerTokenWarning(t *testing.T) {
	for name, tt := range map[string]struct {
		addr, cert, ca, token string
		warn                  bool
	}{
		"remote leader":   {addr: "leader:50051", token: "t", warn: true},
		"with CA":         {addr: "leader:50051", ca: "ca.pem", token: "t"},
		"with cert":       {addr: "leader:50051", cert: "node.pem", token: "t"},
		"loopback leader": {addr: "127.0.0.1:50051", token: "t"},
		"no token":        {addr: "leader:50051"},
		"blank token":     {addr: "leader:50051", token: " "},
	} {
		got := plaintextPeerTokenWarning(tt.addr, tt.cert, tt.ca, tt.token)
		if (got != "") != tt.warn {
			t.Errorf("%s: warning = %q, want warning %v", name, got, tt.warn)
		}
		for _, want := range []string{"clear text", "-tls-ca", tt.addr} {
			if tt.warn && !strings.Contains(got, want) {
				t.Errorf("%s: warning %q does not mention %q", name, got, want)
			}
		}
	}
}
