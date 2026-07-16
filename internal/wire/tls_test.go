package wire_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"testing"

	"github.com/SbxTheDead/armada/internal/tlsca"
	"github.com/SbxTheDead/armada/internal/wire"
)

// tlsFixture holds a CA and the certificate material for a wire-over-TLS test.
type tlsFixture struct {
	caPEM     []byte
	pool      *x509.CertPool
	serverCfg *tls.Config
	ca        *tlsca.CA
}

func newTLSFixture(t *testing.T) *tlsFixture {
	t.Helper()
	caCertPEM, caKeyPEM, err := tlsca.GenerateCA("Wire Test CA", tlsca.DefaultCATTL)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	ca, err := tlsca.LoadCA(caCertPEM, caKeyPEM)
	if err != nil {
		t.Fatalf("LoadCA: %v", err)
	}
	serverCertPEM, serverKeyPEM, err := ca.IssueServer([]string{"127.0.0.1"}, tlsca.DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	serverCfg, err := tlsca.ServerTLS(serverCertPEM, serverKeyPEM, caCertPEM)
	if err != nil {
		t.Fatalf("ServerTLS: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCertPEM)
	return &tlsFixture{caPEM: caCertPEM, pool: pool, serverCfg: serverCfg, ca: ca}
}

// serve starts a TLS wire listener and returns its address.
func (f *tlsFixture) serve(t *testing.T, ctx context.Context, h wire.Handler, opts wire.Options) string {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ln := tls.NewListener(raw, f.serverCfg)
	go wire.Serve(ctx, ln, h, discardLogger(), opts)
	return ln.Addr().String()
}

// clientTLS builds an agent TLS config presenting the given client identity.
func (f *tlsFixture) clientTLS(t *testing.T, cn string) *tls.Config {
	t.Helper()
	certPEM, keyPEM, err := f.ca.IssueClient(cn, []string{"acme"}, tlsca.DefaultClientTTL)
	if err != nil {
		t.Fatalf("IssueClient: %v", err)
	}
	cfg, err := tlsca.ClientTLS(f.caPEM, certPEM, keyPEM, false)
	if err != nil {
		t.Fatalf("ClientTLS: %v", err)
	}
	return cfg
}

// The binary channel carries heartbeats over TLS with a matching client
// certificate: encrypted, and mutually authenticated.
func TestWireOverTLS_MutualAuthSucceeds(t *testing.T) {
	f := newTLSFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &fakeHandler{beats: make(chan wire.Heartbeat, 1)}
	addr := f.serve(t, ctx, h, wire.Options{RequireClientCert: true})

	// fakeHandler maps "good-key" to system "sys-1"; the certificate must name it.
	c, err := wire.Dial(ctx, addr, "good-key", "1.0", f.clientTLS(t, "sys-1"))
	if err != nil {
		t.Fatalf("dial over TLS: %v", err)
	}
	defer c.Close()
	if c.SystemID != "sys-1" {
		t.Fatalf("system = %q, want sys-1", c.SystemID)
	}
	if err := c.Heartbeat(wire.Heartbeat{AgentVersion: "1.0", Uptime: 7}); err != nil {
		t.Fatalf("heartbeat over TLS: %v", err)
	}
	select {
	case hb := <-h.beats:
		if hb.Uptime != 7 {
			t.Fatalf("server got wrong heartbeat: %+v", hb)
		}
	default:
		t.Fatal("server did not receive the heartbeat")
	}
}

// A valid API key with a certificate naming a different system must be refused:
// the same binding the REST channel enforces.
func TestWireOverTLS_CertMustMatchSystem(t *testing.T) {
	f := newTLSFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &fakeHandler{beats: make(chan wire.Heartbeat, 1)}
	addr := f.serve(t, ctx, h, wire.Options{RequireClientCert: true})

	// "good-key" resolves to sys-1, but the certificate claims sys-other.
	if _, err := wire.Dial(ctx, addr, "good-key", "1.0", f.clientTLS(t, "sys-other")); err == nil {
		t.Fatal("wire accepted a certificate naming a different system")
	}
}

// With mTLS required, a bare TLS connection carrying no client certificate is
// refused even with a valid API key.
func TestWireOverTLS_NoClientCertIsRejected(t *testing.T) {
	f := newTLSFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &fakeHandler{beats: make(chan wire.Heartbeat, 1)}
	addr := f.serve(t, ctx, h, wire.Options{RequireClientCert: true})

	certless, err := tlsca.ClientTLS(f.caPEM, nil, nil, false)
	if err != nil {
		t.Fatalf("ClientTLS: %v", err)
	}
	if _, err := wire.Dial(ctx, addr, "good-key", "1.0", certless); err == nil {
		t.Fatal("wire accepted a connection with no client certificate while mTLS was required")
	}
}

// An agent that does not trust the control plane's CA must refuse to connect —
// this is what stops a man-in-the-middle from terminating the binary channel.
func TestWireOverTLS_AgentRejectsUntrustedServer(t *testing.T) {
	f := newTLSFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	h := &fakeHandler{beats: make(chan wire.Heartbeat, 1)}
	addr := f.serve(t, ctx, h, wire.Options{})

	// A client trusting some unrelated CA.
	otherCAPEM, _, err := tlsca.GenerateCA("Unrelated CA", tlsca.DefaultCATTL)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	cfg, err := tlsca.ClientTLS(otherCAPEM, nil, nil, false)
	if err != nil {
		t.Fatalf("ClientTLS: %v", err)
	}
	if _, err := wire.Dial(ctx, addr, "good-key", "1.0", cfg); err == nil {
		t.Fatal("agent connected to a control plane it does not trust")
	}
}
