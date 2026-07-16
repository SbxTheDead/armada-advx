package httpapi_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/httpapi"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/store/memory"
	"github.com/SbxTheDead/armada/internal/tlsca"
)

// bytesReader wraps a JSON body for a request.
func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

// readAll drains and closes a response body.
func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return data
}

// decode reads and unmarshals a JSON response body, closing it.
func decode(t *testing.T, resp *http.Response, v any) {
	t.Helper()
	data := readAll(t, resp)
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
}

// mtlsFixture is a control plane serving real TLS with mTLS enforced, plus the
// CA behind it.
type mtlsFixture struct {
	ts   *httptest.Server
	ca   *tlsca.CA
	pool *x509.CertPool
}

// newMTLSServer starts an httptest TLS server configured exactly as the real
// control plane is under ARMADA_TLS_REQUIRE_CLIENT_CERT: client certificates
// are verified if given (so join stays reachable), and the agent routes demand
// one that matches the caller's system.
func newMTLSServer(t *testing.T) *mtlsFixture {
	t.Helper()
	caCertPEM, caKeyPEM, err := tlsca.GenerateCA("Armada Test CA", tlsca.DefaultCATTL)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	ca, err := tlsca.LoadCA(caCertPEM, caKeyPEM)
	if err != nil {
		t.Fatalf("LoadCA: %v", err)
	}

	db := memory.New()
	fleet := service.NewFleet(db.Systems, db.JoinTokens, db.Identities, db.Telemetry, db.Work, service.Options{
		HeartbeatInterval: time.Minute,
	})
	srv := httpapi.New(httpapi.Config{Fleet: fleet, CA: ca, RequireClientCert: true})

	ts := httptest.NewUnstartedServer(srv.Handler())
	serverCertPEM, serverKeyPEM, err := ca.IssueServer([]string{"127.0.0.1", "example.com"}, tlsca.DefaultServerTTL)
	if err != nil {
		t.Fatalf("IssueServer: %v", err)
	}
	tlsCfg, err := tlsca.ServerTLS(serverCertPEM, serverKeyPEM, caCertPEM)
	if err != nil {
		t.Fatalf("ServerTLS: %v", err)
	}
	ts.TLS = tlsCfg
	ts.StartTLS()
	t.Cleanup(ts.Close)

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caCertPEM)
	return &mtlsFixture{ts: ts, ca: ca, pool: pool}
}

// client builds an HTTPS client trusting the fixture's CA, optionally presenting
// a client certificate.
func (f *mtlsFixture) client(cert *tls.Certificate) *http.Client {
	cfg := &tls.Config{RootCAs: f.pool, MinVersion: tls.VersionTLS12}
	if cert != nil {
		cfg.Certificates = []tls.Certificate{*cert}
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = cfg
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

// enroll runs the full join: creates a join key as the operator, then joins as a
// device submitting a CSR, and returns the credentials handed back.
func (f *mtlsFixture) enroll(t *testing.T, machineID string) (systemID, apiKey string, pair tls.Certificate) {
	t.Helper()
	op := f.client(nil)

	body, _ := json.Marshal(map[string]any{"name": "fleet"})
	req, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/api/v1/join-tokens", bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "acme")
	resp, err := op.Do(req)
	if err != nil {
		t.Fatalf("create join token: %v", err)
	}
	var jt struct {
		Token string `json:"token"`
	}
	decode(t, resp, &jt)
	if jt.Token == "" {
		t.Fatal("no join token returned")
	}

	csrPEM, keyPEM, err := tlsca.NewCSR("device.local")
	if err != nil {
		t.Fatalf("NewCSR: %v", err)
	}
	// Hostname/FQDN are derived into the system name, which is unique per
	// tenant — keep them distinct per device.
	body, _ = json.Marshal(map[string]any{
		"join_token": jt.Token,
		"csr":        string(csrPEM),
		"machine_id": machineID,
		"hostname":   machineID,
		"fqdn":       machineID + ".acme.internal",
		"os":         "linux",
		"arch":       "amd64",
	})
	req, _ = http.NewRequest(http.MethodPost, f.ts.URL+"/agent/v1/join", bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err = op.Do(req) // join is reachable without a client certificate
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	raw := readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("join = %d: %s", resp.StatusCode, raw)
	}
	var enr struct {
		SystemID   string `json:"system_id"`
		APIKey     string `json:"api_key"`
		ClientCert string `json:"client_cert"`
		CACert     string `json:"ca_cert"`
	}
	if err := json.Unmarshal(raw, &enr); err != nil {
		t.Fatalf("decode join response %s: %v", raw, err)
	}
	if enr.ClientCert == "" || enr.CACert == "" {
		t.Fatalf("join returned no certificate material: %s", raw)
	}
	pair, err = tls.X509KeyPair([]byte(enr.ClientCert), keyPEM)
	if err != nil {
		t.Fatalf("issued cert does not pair with the device's key: %v", err)
	}
	return enr.SystemID, enr.APIKey, pair
}

// heartbeat posts a heartbeat with the given client and bearer key.
func (f *mtlsFixture) heartbeat(t *testing.T, c *http.Client, apiKey string) (int, error) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"agent_version": "1.0.0"})
	req, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/agent/v1/heartbeat", bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}

// A device enrolls over TLS, receives a certificate, and can then use the
// authenticated agent API with it.
func TestMTLS_EnrolledAgentIsAccepted(t *testing.T) {
	f := newMTLSServer(t)
	_, apiKey, pair := f.enroll(t, "m-mtls-1")

	status, err := f.heartbeat(t, f.client(&pair), apiKey)
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if status != http.StatusAccepted {
		t.Fatalf("heartbeat with valid mTLS = %d, want %d", status, http.StatusAccepted)
	}
}

// The property the whole design rests on: a leaked API key is not enough. Without
// the device's private key the caller has no certificate, and the request dies.
func TestMTLS_StolenAPIKeyWithoutCertIsRejected(t *testing.T) {
	f := newMTLSServer(t)
	_, apiKey, _ := f.enroll(t, "m-mtls-2")

	status, err := f.heartbeat(t, f.client(nil), apiKey) // valid key, no cert
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("stolen API key without a client certificate = %d, want %d", status, http.StatusUnauthorized)
	}
}

// A valid certificate belonging to a *different* device must not authenticate
// this one: the certificate subject is bound to the system the key resolves to.
func TestMTLS_CertFromAnotherDeviceIsRejected(t *testing.T) {
	f := newMTLSServer(t)
	_, apiKeyA, _ := f.enroll(t, "m-mtls-a")
	_, _, pairB := f.enroll(t, "m-mtls-b")

	// Device A's API key presented with device B's certificate.
	status, err := f.heartbeat(t, f.client(&pairB), apiKeyA)
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("mismatched certificate/key pair = %d, want %d", status, http.StatusUnauthorized)
	}
}

// A certificate signed by some other CA must not be accepted even if it names a
// real system: crypto/tls rejects the chain before the handler ever runs.
func TestMTLS_ForeignCACertIsRejected(t *testing.T) {
	f := newMTLSServer(t)
	systemID, apiKey, _ := f.enroll(t, "m-mtls-3")

	foreignCertPEM, foreignKeyPEM, err := tlsca.GenerateCA("Evil CA", tlsca.DefaultCATTL)
	if err != nil {
		t.Fatalf("GenerateCA: %v", err)
	}
	foreign, err := tlsca.LoadCA(foreignCertPEM, foreignKeyPEM)
	if err != nil {
		t.Fatalf("LoadCA: %v", err)
	}
	// Forge a certificate naming the real system, from the wrong CA.
	forgedPEM, forgedKeyPEM, err := foreign.IssueClient(systemID, []string{"acme"}, tlsca.DefaultClientTTL)
	if err != nil {
		t.Fatalf("IssueClient: %v", err)
	}
	forged, err := tls.X509KeyPair(forgedPEM, forgedKeyPEM)
	if err != nil {
		t.Fatalf("keypair: %v", err)
	}

	status, err := f.heartbeat(t, f.client(&forged), apiKey)
	if err != nil {
		return // rejected at the TLS layer — the strongest outcome
	}
	if status != http.StatusUnauthorized {
		t.Fatalf("forged certificate from an untrusted CA = %d, want a rejection", status)
	}
}

// mTLS must not lock out onboarding: a device with no certificate yet still has
// to be able to reach /agent/v1/join. Covered implicitly by enroll(), asserted
// here so a regression is unambiguous.
func TestMTLS_JoinIsReachableWithoutClientCert(t *testing.T) {
	f := newMTLSServer(t)
	if _, _, pair := f.enroll(t, "m-mtls-4"); len(pair.Certificate) == 0 {
		t.Fatal("join over TLS without a client certificate did not yield one")
	}
}

// When mTLS is mandatory, a device that joins without submitting a CSR would
// enroll and then be refused on every authenticated call. Fail it at join.
func TestMTLS_JoinWithoutCSRIsRejected(t *testing.T) {
	f := newMTLSServer(t)
	c := f.client(nil)

	body, _ := json.Marshal(map[string]any{"name": "fleet"})
	req, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/api/v1/join-tokens", bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "acme")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("create join token: %v", err)
	}
	var jt struct {
		Token string `json:"token"`
	}
	decode(t, resp, &jt)

	body, _ = json.Marshal(map[string]any{
		"join_token": jt.Token, "machine_id": "m-no-csr", "hostname": "n", "os": "linux", "arch": "amd64",
	})
	req, _ = http.NewRequest(http.MethodPost, f.ts.URL+"/agent/v1/join", bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("join without a CSR under mandatory mTLS = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
}

// A malformed CSR must be refused rather than silently enrolling a device that
// can never authenticate.
func TestMTLS_JoinWithGarbageCSRIsRejected(t *testing.T) {
	f := newMTLSServer(t)
	c := f.client(nil)

	body, _ := json.Marshal(map[string]any{"name": "fleet"})
	req, _ := http.NewRequest(http.MethodPost, f.ts.URL+"/api/v1/join-tokens", bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Tenant-ID", "acme")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("create join token: %v", err)
	}
	var jt struct {
		Token string `json:"token"`
	}
	decode(t, resp, &jt)

	body, _ = json.Marshal(map[string]any{
		"join_token": jt.Token, "csr": "-----BEGIN CERTIFICATE REQUEST-----\nnonsense\n-----END CERTIFICATE REQUEST-----",
		"machine_id": "m-bad-csr", "hostname": "n", "os": "linux", "arch": "amd64",
	})
	req, _ = http.NewRequest(http.MethodPost, f.ts.URL+"/agent/v1/join", bytesReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err = c.Do(req)
	if err != nil {
		t.Fatalf("join: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("join with a malformed CSR = %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
}
