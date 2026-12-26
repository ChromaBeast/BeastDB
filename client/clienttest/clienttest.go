// Package clienttest runs a real BeastDB server in process for tests.
package clienttest

import (
	"crypto/subtle"
	"crypto/tls"
	"net"
	"path/filepath"
	"testing"

	"github.com/ChromaBeast/beastdb/client"
	"github.com/ChromaBeast/beastdb/internal/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// Roles accepted by WithRoleToken.
const (
	RoleAdmin  = api.RoleAdmin
	RoleWriter = api.RoleWriter
	RoleViewer = api.RoleViewer
)

// Option configures the test server.
type Option func(*config)

type config struct {
	token string
	roles roleTokens
	tls   *tls.Config
}

// WithToken makes the server require a Bearer token; token has the admin role
// and clients returned by New and Server.Dial send it.
func WithToken(token string) Option { return func(c *config) { c.token = token } }

// WithRoleToken makes the server require a Bearer token and accept token with
// the given role. Clients must pass it with client.WithToken.
func WithRoleToken(token, role string) Option {
	return func(c *config) {
		if c.roles == nil {
			c.roles = roleTokens{}
		}
		c.roles[token] = role
	}
}

// WithTLS serves TLS with cfg. Set cfg.ClientAuth for mutual TLS. Clients must
// be given the matching TLS options, so use Start and Server.Dial.
// A nil config panics, so that a test meant to cover TLS cannot silently run
// in plaintext.
func WithTLS(cfg *tls.Config) Option {
	if cfg == nil {
		panic("clienttest: WithTLS needs a TLS config")
	}
	return func(c *config) { c.tls = cfg }
}

// Server is a running test server.
type Server struct {
	Addr string // loopback host:port

	cfg    config
	engine *api.Engine
}

// New starts a server and returns a client connected to it. Both are closed
// through t.Cleanup. With WithTLS use Start instead.
func New(t testing.TB, opts ...Option) *client.Client {
	t.Helper()
	s := Start(t, opts...)
	if s.cfg.tls != nil {
		t.Fatal("clienttest: New cannot dial a TLS server; use Start and Server.Dial")
	}
	return s.Dial(t)
}

// Start runs a server on a fresh database in t.TempDir, stopped by t.Cleanup.
func Start(t testing.TB, opts ...Option) *Server {
	t.Helper()
	var cfg config
	for _, o := range opts {
		o(&cfg)
	}
	dir := t.TempDir()
	engine, err := api.NewEngine(filepath.Join(dir, "beast.bin"), filepath.Join(dir, "beast.wal"), 128)
	if err != nil {
		t.Fatalf("clienttest: open engine: %v", err)
	}
	t.Cleanup(func() {
		if err := engine.Close(); err != nil {
			t.Errorf("clienttest: close engine: %v", err)
		}
	})

	// Stop must wait for handlers, because the engine closes right after.
	grpcOpts := append(api.MessageSizeServerOptions(), grpc.WaitForHandlers(true))
	if cfg.tls != nil {
		grpcOpts = append(grpcOpts, grpc.Creds(credentials.NewTLS(cfg.tls.Clone())))
	}
	if cfg.token != "" || cfg.roles != nil {
		var auth *api.AuthInterceptor
		if cfg.roles != nil {
			auth = api.NewAuthInterceptor(cfg.token, cfg.roles)
		} else {
			auth = api.NewAuthInterceptor(cfg.token)
		}
		grpcOpts = append(grpcOpts, grpc.ChainUnaryInterceptor(auth.Unary()), grpc.ChainStreamInterceptor(auth.Stream()))
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("clienttest: listen: %v", err)
	}
	srv := api.NewGRPCServer(engine, grpcOpts...)
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() {
		srv.Stop()
		<-served
	})
	return &Server{Addr: lis.Addr().String(), cfg: cfg, engine: engine}
}

// Dial returns a new client for the server, closed through t.Cleanup. It uses
// the WithToken token and, for a server without TLS, client.WithInsecure; opts
// are applied afterwards.
func (s *Server) Dial(t testing.TB, opts ...client.Option) *client.Client {
	t.Helper()
	base := []client.Option{client.WithToken(s.cfg.token)}
	if s.cfg.tls == nil {
		base = append(base, client.WithInsecure())
	}
	c, err := client.Dial(s.Addr, append(base, opts...)...)
	if err != nil {
		t.Fatalf("clienttest: dial: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// SetReadOnly makes the server reject writes, as a read replica does.
func (s *Server) SetReadOnly(readOnly bool) { s.engine.SetReadOnly(readOnly) }

type roleTokens map[string]string

func (r roleTokens) ValidateRole(raw string) (string, bool) {
	for token, role := range r {
		if subtle.ConstantTimeCompare([]byte(token), []byte(raw)) == 1 {
			return role, true
		}
	}
	return "", false
}

func (r roleTokens) Validate(raw string) bool {
	_, ok := r.ValidateRole(raw)
	return ok
}
