package client_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ChromaBeast/beastdb/client"
	"github.com/ChromaBeast/beastdb/client/clienttest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// everyCall exercises each RPC and requires each to fail with want.
func everyCall(t *testing.T, c *client.Client, want error) {
	t.Helper()
	ctx := context.Background()
	_, err := c.Get(ctx, 1)
	wantErr(t, err, want)
	wantErr(t, c.Put(ctx, 1, nil), want)
	wantErr(t, c.Delete(ctx, 1), want)
	wantErr(t, c.Batch(ctx, client.PutOp(1, nil)), want)
	for _, err := range c.Scan(ctx, client.ScanOptions{}) {
		wantErr(t, err, want)
	}
	_, err = c.CreateCollection(ctx, "x")
	wantErr(t, err, want)
	_, err = c.ListCollections(ctx)
	wantErr(t, err, want)
	wantErr(t, c.DropCollection(ctx, "x"), want)
	wantErr(t, c.CreateIndex(ctx, client.IndexSpec{Name: "i", Collection: "x", Field: "f", Type: client.IntIndex}), want)
	_, err = c.ListIndexes(ctx)
	wantErr(t, err, want)
	wantErr(t, c.DropIndex(ctx, "i"), want)
}

func TestToken(t *testing.T) {
	s := clienttest.Start(t, clienttest.WithToken("secret"))
	check(t, s.Dial(t).Put(context.Background(), 1, []byte("a")))
	everyCall(t, s.Dial(t, client.WithToken("wrong")), client.ErrUnauthenticated)
	everyCall(t, s.Dial(t, client.WithToken("")), client.ErrUnauthenticated)
}

func TestPermissionDenied(t *testing.T) {
	s := clienttest.Start(t, clienttest.WithRoleToken("view", clienttest.RoleViewer), clienttest.WithRoleToken("root", clienttest.RoleAdmin))
	viewer, ctx := s.Dial(t, client.WithToken("view")), context.Background()
	_, err := viewer.ListCollections(ctx)
	check(t, err)
	wantErr(t, viewer.Put(ctx, 1, nil), client.ErrPermissionDenied)
	_, err = viewer.CreateCollection(ctx, "x")
	wantErr(t, err, client.ErrPermissionDenied)
	_, err = s.Dial(t, client.WithToken("root")).Get(ctx, 0x05<<56)
	wantErr(t, err, client.ErrPermissionDenied)
}

type pki struct {
	caFile, certFile, keyFile string
	server                    tls.Certificate
	pool                      *x509.CertPool
}

func newPKI(t *testing.T) pki {
	t.Helper()
	dir := t.TempDir()
	newKey := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		check(t, err)
		return k
	}
	writePEM := func(name, kind string, der []byte) string {
		p := filepath.Join(dir, name)
		check(t, os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600))
		return p
	}
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caKey := newKey()
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	check(t, err)
	leaf := func(serial int64, usage x509.ExtKeyUsage) ([]byte, *ecdsa.PrivateKey) {
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "leaf"},
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, ExtKeyUsage: []x509.ExtKeyUsage{usage},
			DNSNames: []string{"db.test"}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		}
		k := newKey()
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &k.PublicKey, caKey)
		check(t, err)
		return der, k
	}
	sDER, sKey := leaf(2, x509.ExtKeyUsageServerAuth)
	cDER, cKey := leaf(3, x509.ExtKeyUsageClientAuth)
	cKeyDER, err := x509.MarshalPKCS8PrivateKey(cKey)
	check(t, err)
	p := pki{
		caFile:   writePEM("ca.pem", "CERTIFICATE", caDER),
		certFile: writePEM("client.pem", "CERTIFICATE", cDER),
		keyFile:  writePEM("client.key", "PRIVATE KEY", cKeyDER),
		server:   tls.Certificate{Certificate: [][]byte{sDER}, PrivateKey: sKey},
		pool:     x509.NewCertPool(),
	}
	parsed, err := x509.ParseCertificate(caDER)
	check(t, err)
	p.pool.AddCert(parsed)
	return p
}

func unavailable(t *testing.T, c *client.Client) {
	t.Helper()
	if _, err := c.ListCollections(context.Background()); status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v", err)
	}
}

func TestTLS(t *testing.T) {
	p := newPKI(t)
	s := clienttest.Start(t, clienttest.WithToken("secret"),
		clienttest.WithTLS(&tls.Config{Certificates: []tls.Certificate{p.server}, MinVersion: tls.VersionTLS13}))
	ctx := context.Background()
	check(t, s.Dial(t, client.WithCAFile(p.caFile)).Put(ctx, 1, []byte("a")))
	check(t, s.Dial(t, client.WithCAFile(p.caFile), client.WithServerName("db.test")).Put(ctx, 1, []byte("a")))
	check(t, s.Dial(t, client.WithTLSConfig(&tls.Config{RootCAs: p.pool})).Put(ctx, 1, []byte("a")))

	unavailable(t, s.Dial(t))                                                                   // system roots
	unavailable(t, s.Dial(t, client.WithCAFile(p.caFile), client.WithServerName("other.test"))) // wrong name
	unavailable(t, s.Dial(t, client.WithInsecure()))                                            // plaintext
}

func TestMutualTLS(t *testing.T) {
	p := newPKI(t)
	s := clienttest.Start(t, clienttest.WithTLS(&tls.Config{
		Certificates: []tls.Certificate{p.server}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: p.pool,
	}))
	c := s.Dial(t, client.WithCAFile(p.caFile), client.WithClientCertificate(p.certFile, p.keyFile))
	check(t, c.Put(context.Background(), 1, []byte("a")))
	unavailable(t, s.Dial(t, client.WithCAFile(p.caFile)))
}

func TestTLSMinimumVersion(t *testing.T) {
	p := newPKI(t)
	s := clienttest.Start(t, clienttest.WithTLS(&tls.Config{Certificates: []tls.Certificate{p.server}, MaxVersion: tls.VersionTLS12}))
	unavailable(t, s.Dial(t, client.WithTLSConfig(&tls.Config{RootCAs: p.pool, MinVersion: tls.VersionTLS12})))
}

func TestDialRejectsBadOptions(t *testing.T) {
	for name, opts := range map[string][]client.Option{
		"insecure+tls": {client.WithInsecure(), client.WithServerName("x")},
		"missing ca":   {client.WithCAFile("/nonexistent")},
		"empty cert":   {client.WithClientCertificate("", "")},
		"tls12 cap":    {client.WithTLSConfig(&tls.Config{MaxVersion: tls.VersionTLS12})},
	} {
		if _, err := client.Dial("127.0.0.1:1", opts...); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := client.Dial(""); err == nil {
		t.Error("empty address accepted")
	}
}
