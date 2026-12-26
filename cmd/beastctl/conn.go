package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// tlsOptions says how to secure the connection to the server. Without any of
// them the connection is plaintext.
type tlsOptions struct {
	enabled       bool // verify against the system's trusted roots
	ca            string
	cert, key     string
	tlsServerName string
}

// connTLS holds the TLS flags of the command being run.
var connTLS tlsOptions

const defaultTimeout = 10 * time.Second

// connTimeout holds --timeout: the bound on connecting and on each call.
var connTimeout = defaultTimeout

// addrFlag registers the flags every command that talks to a server takes:
// --addr and --timeout, plus the TLS flags, named as in beastbench. Their defaults come from
// the same environment variables the server reads.
func addrFlag(fs *flag.FlagSet) *string {
	fs.BoolVar(&connTLS.enabled, "tls", false, "Use TLS, trusting the system's certificate authorities")
	fs.StringVar(&connTLS.ca, "tls-ca", os.Getenv("BEASTDB_TLS_CA"), "CA certificate that signed the server's certificate (PEM; implies --tls)")
	fs.StringVar(&connTLS.cert, "tls-cert", os.Getenv("BEASTDB_TLS_CERT"), "Client certificate for mutual TLS (PEM)")
	fs.StringVar(&connTLS.key, "tls-key", os.Getenv("BEASTDB_TLS_KEY"), "Client private key for mutual TLS (PEM)")
	fs.StringVar(&connTLS.tlsServerName, "tls-server-name", "", "Name to expect in the server's certificate, if it differs from --addr")
	fs.DurationVar(&connTimeout, "timeout", defaultTimeout, "Limit on connecting and on each call (scan, export: on each record)")
	return fs.String("addr", "127.0.0.1:50051", "BeastDB gRPC address")
}

// credentials builds the transport credentials the options ask for.
func (o tlsOptions) credentials() (credentials.TransportCredentials, error) {
	if (o.cert == "") != (o.key == "") {
		return nil, errors.New("--tls-cert and --tls-key must be given together")
	}
	if !o.enabled && o.ca == "" && o.cert == "" && o.tlsServerName == "" {
		return insecure.NewCredentials(), nil
	}

	// TLS 1.3 is the server's minimum.
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: o.tlsServerName}
	if o.ca != "" {
		pem, err := os.ReadFile(o.ca)
		if err != nil {
			return nil, fmt.Errorf("read CA certificate: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates found in %s", o.ca)
		}
		cfg.RootCAs = pool
	}
	if o.cert != "" {
		pair, err := tls.LoadX509KeyPair(o.cert, o.key)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return credentials.NewTLS(cfg), nil
}
