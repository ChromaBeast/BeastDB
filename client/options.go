package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
)

// Option configures Dial.
type Option func(*config)

type config struct {
	token      string
	insecure   bool
	tlsConfig  *tls.Config
	caFile     string
	certFile   string
	keyFile    string
	serverName string
	hasCert    bool
}

// WithToken sends token as a Bearer token on every call. An empty token sends
// none.
func WithToken(token string) Option { return func(c *config) { c.token = token } }

// WithInsecure connects without TLS. Data and any token travel in clear text,
// so use it only on a trusted link such as loopback. It cannot be combined
// with a TLS option.
func WithInsecure() Option { return func(c *config) { c.insecure = true } }

// WithTLSConfig uses a copy of cfg as the base TLS configuration. The minimum
// version is raised to TLS 1.3; the other TLS options override its fields.
func WithTLSConfig(cfg *tls.Config) Option { return func(c *config) { c.tlsConfig = cfg } }

// WithCAFile verifies the server against the PEM certificates in path instead
// of the system roots.
func WithCAFile(path string) Option { return func(c *config) { c.caFile = path } }

// WithClientCertificate presents a PEM certificate and key for mutual TLS.
func WithClientCertificate(certFile, keyFile string) Option {
	return func(c *config) { c.certFile, c.keyFile, c.hasCert = certFile, keyFile, true }
}

// WithServerName overrides the name expected in the server certificate.
func WithServerName(name string) Option { return func(c *config) { c.serverName = name } }

func dialOptions(opts []Option) ([]grpc.DialOption, error) {
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	creds, err := cfg.credentials()
	if err != nil {
		return nil, err
	}
	out := []grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessageSize), grpc.MaxCallSendMsgSize(maxMessageSize)),
	}
	if cfg.token != "" {
		out = append(out, grpc.WithPerRPCCredentials(bearer{token: cfg.token, secure: !cfg.insecure}))
	}
	return out, nil
}

func (c *config) credentials() (credentials.TransportCredentials, error) {
	hasTLS := c.tlsConfig != nil || c.caFile != "" || c.hasCert || c.serverName != ""
	if c.insecure {
		if hasTLS {
			return nil, errors.New("WithInsecure cannot be combined with TLS options")
		}
		return insecure.NewCredentials(), nil
	}
	t := &tls.Config{}
	if c.tlsConfig != nil {
		t = c.tlsConfig.Clone()
	}
	if t.MaxVersion != 0 && t.MaxVersion < tls.VersionTLS13 {
		return nil, errors.New("TLS config caps the version below 1.3")
	}
	t.MinVersion = max(t.MinVersion, tls.VersionTLS13)
	if c.serverName != "" {
		t.ServerName = c.serverName
	}
	if c.caFile != "" {
		pem, err := os.ReadFile(c.caFile)
		if err != nil {
			return nil, fmt.Errorf("read CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("no certificates in CA file %s", c.caFile)
		}
		t.RootCAs = pool
	}
	if c.hasCert {
		cert, err := tls.LoadX509KeyPair(c.certFile, c.keyFile)
		if err != nil {
			return nil, fmt.Errorf("load client certificate: %w", err)
		}
		t.Certificates = []tls.Certificate{cert}
		t.GetClientCertificate = nil
	}
	return credentials.NewTLS(t), nil
}

type bearer struct {
	token  string
	secure bool
}

func (b bearer) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + b.token}, nil
}

func (b bearer) RequireTransportSecurity() bool { return b.secure }
