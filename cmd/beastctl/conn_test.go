package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"flag"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/internal/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// selfSigned writes a certificate and key valid for 127.0.0.1, usable both as a
// server and as a client certificate, and as its own CA.
func selfSigned(t *testing.T, name string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	for file, block := range map[string]*pem.Block{
		certFile: {Type: "CERTIFICATE", Bytes: der},
		keyFile:  {Type: "EC PRIVATE KEY", Bytes: keyDER},
	} {
		if err := os.WriteFile(file, pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return certFile, keyFile
}

// serveTLS starts a server over TLS; with a client CA it requires mutual TLS.
func serveTLS(t *testing.T, certFile, keyFile, clientCA string) string {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
	if clientCA != "" {
		caPEM, err := os.ReadFile(clientCA)
		if err != nil {
			t.Fatal(err)
		}
		cfg.ClientCAs = x509.NewCertPool()
		cfg.ClientCAs.AppendCertsFromPEM(caPEM)
		cfg.ClientAuth = tls.RequireAndVerifyClientCert
	}
	dir := t.TempDir()
	eng, err := api.NewEngine(filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal"), 32)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := api.NewGRPCServer(eng, grpc.Creds(credentials.NewTLS(cfg)))
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Stop()
		_ = eng.Close()
	})
	return lis.Addr().String()
}

// parseConn parses args as a command would, clearing the TLS environment first.
func parseConn(t *testing.T, args ...string) {
	t.Helper()
	for _, name := range []string{"BEASTDB_TLS_CA", "BEASTDB_TLS_CERT", "BEASTDB_TLS_KEY"} {
		t.Setenv(name, "")
	}
	t.Cleanup(func() { connTLS, connTimeout = tlsOptions{}, defaultTimeout })
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	addrFlag(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
}

func TestConnectsToTLSServer(t *testing.T) {
	cert, key := selfSigned(t, "server")
	otherCert, _ := selfSigned(t, "other")
	addr := serveTLS(t, cert, key, "")

	parseConn(t, "--tls-ca", cert)
	if err := runPing(addr); err != nil {
		t.Fatalf("ping with the server's CA: %v", err)
	}
	if err := runPut(addr, 7, []byte("over tls")); err != nil {
		t.Fatalf("put over TLS: %v", err)
	}

	for name, args := range map[string][]string{
		"plaintext":               nil,
		"untrusted certificate":   {"--tls"},
		"wrong CA":                {"--tls-ca", otherCert},
		"unexpected server name":  {"--tls-ca", cert, "--tls-server-name", "elsewhere.test"},
		"certificate without key": {"--tls-ca", cert, "--tls-cert", cert},
		"CA file that is not one": {"--tls-ca", key},
	} {
		t.Run(name, func(t *testing.T) {
			// Some failures are retried until the deadline; no need to wait 10s.
			parseConn(t, append([]string{"--timeout", "2s"}, args...)...)
			if err := runPing(addr); err == nil {
				t.Fatal("ping succeeded, want an error")
			}
		})
	}
}

func TestConnectsWithMutualTLS(t *testing.T) {
	cert, key := selfSigned(t, "server")
	clientCert, clientKey := selfSigned(t, "client")
	addr := serveTLS(t, cert, key, clientCert)

	parseConn(t, "--tls-ca", cert, "--tls-cert", clientCert, "--tls-key", clientKey)
	if err := runPing(addr); err != nil {
		t.Fatalf("ping with a client certificate: %v", err)
	}
	parseConn(t, "--tls-ca", cert)
	if err := runPing(addr); err == nil {
		t.Fatal("ping without a client certificate succeeded")
	}
}

func TestTLSDefaultsFromEnvironment(t *testing.T) {
	cert, key := selfSigned(t, "server")
	addr := serveTLS(t, cert, key, "")

	t.Cleanup(func() { connTLS = tlsOptions{} })
	t.Setenv("BEASTDB_TLS_CA", cert)
	t.Setenv("BEASTDB_TLS_CERT", "")
	t.Setenv("BEASTDB_TLS_KEY", "")
	addrFlag(flag.NewFlagSet("test", flag.ContinueOnError))
	if err := runPing(addr); err != nil {
		t.Fatalf("ping with BEASTDB_TLS_CA: %v", err)
	}
}
