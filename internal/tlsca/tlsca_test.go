package tlsca

import (
	"crypto/tls"
	"crypto/x509"
	"testing"
	"time"
)

// newCA is a test helper returning a loaded CA plus its PEM material.
func newCA(t *testing.T) (*CA, []byte, []byte) {
	t.Helper()
	certPEM, keyPEM, err := GenerateCA("Armada Test CA", DefaultCATTL)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	ca, err := LoadCA(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("LoadCA: %v", err)
	}
	return ca, certPEM, keyPEM
}

func TestGenerateCAIsUsableAuthority(t *testing.T) {
	ca, certPEM, _ := newCA(t)
	cert, err := ParseCert(certPEM)
	if err != nil {
		t.Fatalf("ParseCert: %v", err)
	}
	if !cert.IsCA {
		t.Error("generated CA certificate is not marked IsCA")
	}
	if cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Error("CA certificate cannot sign certificates")
	}
	if got := string(ca.CertPEM()); got != string(certPEM) {
		t.Error("CertPEM() did not round-trip the CA certificate")
	}
}

func TestLoadCARejectsNonCACertificate(t *testing.T) {
	ca, _, _ := newCA(t)
	leafCert, leafKey, err := ca.IssueServer([]string{"example.test"}, DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	if _, err := LoadCA(leafCert, leafKey); err == nil {
		t.Fatal("LoadCA accepted a non-CA leaf certificate")
	}
}

// A server certificate must chain to the CA and be valid for the exact hosts it
// was issued for — this is what makes the agent's TLS verification meaningful.
func TestIssueServerVerifiesForItsHosts(t *testing.T) {
	ca, caCertPEM, _ := newCA(t)
	certPEM, _, err := ca.IssueServer([]string{"armada.example.test", "127.0.0.1"}, DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	cert, err := ParseCert(certPEM)
	if err != nil {
		t.Fatalf("ParseCert: %v", err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caCertPEM) {
		t.Fatal("could not add CA to pool")
	}
	for _, host := range []string{"armada.example.test", "127.0.0.1"} {
		if _, err := cert.Verify(x509.VerifyOptions{
			Roots:     pool,
			DNSName:   host,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}); err != nil {
			t.Errorf("server cert does not verify for host %q: %v", host, err)
		}
	}
	// A host it was not issued for must fail.
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		DNSName:   "attacker.example.test",
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err == nil {
		t.Error("server cert wrongly verified for a host it was not issued for")
	}
}

func TestIssueServerRequiresHost(t *testing.T) {
	ca, _, _ := newCA(t)
	if _, _, err := ca.IssueServer(nil, DefaultServerTTL); err == nil {
		t.Fatal("IssueServer accepted an empty host list")
	}
}

func TestIssueClientProducesUsableKeyPair(t *testing.T) {
	ca, caCertPEM, _ := newCA(t)
	certPEM, keyPEM, err := ca.IssueClient("sys-123", []string{"acme"}, DefaultClientTTL)
	if err != nil {
		t.Fatalf("IssueClient: %v", err)
	}
	// It must load as a TLS keypair (i.e. cert and key actually match).
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("issued client cert/key are not a valid pair: %v", err)
	}
	cert, err := ParseCert(certPEM)
	if err != nil {
		t.Fatalf("ParseCert: %v", err)
	}
	if cert.Subject.CommonName != "sys-123" {
		t.Errorf("client CN = %q, want %q", cert.Subject.CommonName, "sys-123")
	}
	if len(cert.Subject.Organization) != 1 || cert.Subject.Organization[0] != "acme" {
		t.Errorf("client O = %v, want [acme]", cert.Subject.Organization)
	}

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCertPEM)
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Errorf("client cert does not verify for client auth: %v", err)
	}
}

// A client certificate must not be usable as a server certificate, and vice
// versa — the ExtKeyUsage split is what stops a compromised agent credential
// from impersonating the control plane.
func TestLeafKeyUsagesAreSeparated(t *testing.T) {
	ca, caCertPEM, _ := newCA(t)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCertPEM)

	clientPEM, _, err := ca.IssueClient("sys-1", []string{"acme"}, DefaultClientTTL)
	if err != nil {
		t.Fatalf("IssueClient: %v", err)
	}
	clientCert, _ := ParseCert(clientPEM)
	if _, err := clientCert.Verify(x509.VerifyOptions{
		Roots:     pool,
		DNSName:   "armada.example.test",
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err == nil {
		t.Error("client certificate wrongly usable for server auth")
	}

	serverPEM, _, err := ca.IssueServer([]string{"armada.example.test"}, DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	serverCert, _ := ParseCert(serverPEM)
	if _, err := serverCert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err == nil {
		t.Error("server certificate wrongly usable for client auth")
	}
}

func TestSignClientCSRIssuesVerifiableCert(t *testing.T) {
	ca, caCertPEM, _ := newCA(t)
	csrPEM, keyPEM, err := NewCSR("whatever-the-device-says")
	if err != nil {
		t.Fatalf("NewCSR: %v", err)
	}
	certPEM, err := ca.SignClientCSR(csrPEM, "sys-456", []string{"acme"}, DefaultClientTTL)
	if err != nil {
		t.Fatalf("SignClientCSR: %v", err)
	}
	// The device's own key must pair with the cert the server signed.
	if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
		t.Fatalf("signed cert does not pair with the CSR's key: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCertPEM)
	cert, _ := ParseCert(certPEM)
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:     pool,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		t.Errorf("CSR-signed cert does not verify: %v", err)
	}
}

// Security-critical: the control plane names the certificate, not the device.
// A device that asks to be "sys-admin" must still be issued the identity the
// server assigned it.
func TestSignClientCSRIgnoresRequestedSubject(t *testing.T) {
	ca, _, _ := newCA(t)
	csrPEM, _, err := NewCSR("sys-admin-impersonation-attempt")
	if err != nil {
		t.Fatalf("NewCSR: %v", err)
	}
	certPEM, err := ca.SignClientCSR(csrPEM, "sys-assigned", []string{"tenant-assigned"}, DefaultClientTTL)
	if err != nil {
		t.Fatalf("SignClientCSR: %v", err)
	}
	cert, err := ParseCert(certPEM)
	if err != nil {
		t.Fatalf("ParseCert: %v", err)
	}
	if cert.Subject.CommonName != "sys-assigned" {
		t.Errorf("CN = %q; the device's requested subject leaked into the cert", cert.Subject.CommonName)
	}
	if len(cert.Subject.Organization) != 1 || cert.Subject.Organization[0] != "tenant-assigned" {
		t.Errorf("O = %v, want [tenant-assigned]", cert.Subject.Organization)
	}
}

func TestSignClientCSRRejectsGarbage(t *testing.T) {
	ca, _, _ := newCA(t)
	for name, in := range map[string][]byte{
		"empty":     nil,
		"not PEM":   []byte("hello"),
		"wrong PEM": mustCAPEM(t),
	} {
		if _, err := ca.SignClientCSR(in, "sys-1", nil, DefaultClientTTL); err == nil {
			t.Errorf("SignClientCSR(%s) accepted invalid input", name)
		}
	}
}

// mustCAPEM returns a CERTIFICATE PEM block (not a CSR) for negative testing.
func mustCAPEM(t *testing.T) []byte {
	t.Helper()
	certPEM, _, err := GenerateCA("x", time.Hour)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	return certPEM
}

func TestSignClientCSRRequiresCommonName(t *testing.T) {
	ca, _, _ := newCA(t)
	csrPEM, _, err := NewCSR("device")
	if err != nil {
		t.Fatalf("NewCSR: %v", err)
	}
	if _, err := ca.SignClientCSR(csrPEM, "", nil, DefaultClientTTL); err == nil {
		t.Fatal("SignClientCSR accepted an empty common name")
	}
}

// An end-to-end mTLS handshake over a real TLS connection: server cert issued by
// the CA, client cert issued by the CA, each verifying the other.
func TestMutualTLSHandshake(t *testing.T) {
	ca, caCertPEM, _ := newCA(t)

	serverCertPEM, serverKeyPEM, err := ca.IssueServer([]string{"127.0.0.1"}, DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	clientCertPEM, clientKeyPEM, err := ca.IssueClient("sys-e2e", []string{"acme"}, DefaultClientTTL)
	if err != nil {
		t.Fatalf("IssueClient: %v", err)
	}
	serverPair, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	if err != nil {
		t.Fatalf("server keypair: %v", err)
	}
	clientPair, err := tls.X509KeyPair(clientCertPEM, clientKeyPEM)
	if err != nil {
		t.Fatalf("client keypair: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCertPEM)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{serverPair},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		MinVersion:   tls.VersionTLS13,
	})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	got := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- "accept error: " + err.Error()
			return
		}
		defer conn.Close()
		tc := conn.(*tls.Conn)
		if err := tc.Handshake(); err != nil {
			got <- "handshake error: " + err.Error()
			return
		}
		peers := tc.ConnectionState().PeerCertificates
		if len(peers) == 0 {
			got <- "no peer certificate"
			return
		}
		got <- peers[0].Subject.CommonName
	}()

	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		Certificates: []tls.Certificate{clientPair},
		RootCAs:      pool,
		ServerName:   "127.0.0.1",
		MinVersion:   tls.VersionTLS13,
	})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	select {
	case cn := <-got:
		if cn != "sys-e2e" {
			t.Errorf("server saw client identity %q, want %q", cn, "sys-e2e")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for handshake")
	}
}

// A client certificate from a *different* CA must be rejected — this is the
// property that stops a forged agent credential from connecting.
func TestMutualTLSRejectsForeignClientCert(t *testing.T) {
	ca, caCertPEM, _ := newCA(t)
	foreign, _, _ := newCA(t)

	serverCertPEM, serverKeyPEM, err := ca.IssueServer([]string{"127.0.0.1"}, DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	foreignCertPEM, foreignKeyPEM, err := foreign.IssueClient("sys-forged", nil, DefaultClientTTL)
	if err != nil {
		t.Fatalf("IssueClient: %v", err)
	}
	serverPair, _ := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	foreignPair, _ := tls.X509KeyPair(foreignCertPEM, foreignKeyPEM)

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCertPEM)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{serverPair},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pool,
		MinVersion:   tls.VersionTLS13,
	})
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.(*tls.Conn).Handshake() // expected to fail
	}()

	conn, err := tls.Dial("tcp", ln.Addr().String(), &tls.Config{
		Certificates: []tls.Certificate{foreignPair},
		RootCAs:      pool,
		ServerName:   "127.0.0.1",
		MinVersion:   tls.VersionTLS13,
	})
	if err == nil {
		// TLS 1.3 may only surface the rejection on first read.
		var b [1]byte
		_, err = conn.Read(b[:])
		conn.Close()
	}
	if err == nil {
		t.Fatal("server accepted a client certificate from an untrusted CA")
	}
	<-done
}
