// Package agent implements the management agent's control-plane client and run
// loop. The agent's job is strictly observe-and-report plus supervising
// administrator-approved modules; it holds no persistence, stealth, or evasion
// behaviour by design.
package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
)

// Client talks to armada-server over HTTPS (HTTP in dev). It carries the
// agent's bearer API key on authenticated calls and, once enrolled, presents
// its client certificate for mTLS.
type Client struct {
	baseURL string
	apiKey  string
	http    *http.Client
	stream  *http.Client // no timeout: for the long-lived SSE connection
	version string
	tlsCfg  *tls.Config
	log     *slog.Logger

	// peer fallback: when a direct request cannot reach the control plane, the
	// client retries through a brokered peer relay (see send). Off unless
	// EnablePeerFallback is set; peers come only from the control plane.
	peerFallback bool
	peerMu       sync.Mutex
	peers        []string
}

// NewClient constructs a control-plane client. A nil tlsCfg leaves TLS to the
// transport default (plain HTTP when baseURL is http://).
func NewClient(baseURL, apiKey, version string, tlsCfg *tls.Config) *Client {
	c := &Client{
		baseURL: baseURL,
		apiKey:  apiKey,
		version: version,
		log:     slog.Default(),
	}
	c.SetTLS(tlsCfg)
	return c
}

// SetLogger sets the logger used for peer-fallback diagnostics.
func (c *Client) SetLogger(log *slog.Logger) {
	if log != nil {
		c.log = log
	}
}

// EnablePeerFallback turns on (or off) retrying failed control-plane requests
// through a brokered peer relay.
func (c *Client) EnablePeerFallback(v bool) { c.peerFallback = v }

// SetPeers replaces the known peer-relay addresses (host:port), as brokered by
// the control plane. The agent refreshes these while it can still reach the
// control plane, so they are available if it later cannot.
func (c *Client) SetPeers(peers []string) {
	c.peerMu.Lock()
	c.peers = append([]string(nil), peers...)
	c.peerMu.Unlock()
}

func (c *Client) snapshotPeers() []string {
	c.peerMu.Lock()
	defer c.peerMu.Unlock()
	return append([]string(nil), c.peers...)
}

// SetTLS swaps the TLS configuration and rebuilds the underlying transports.
// The agent calls this after enrollment, once the control plane has issued it a
// client certificate, so subsequent calls authenticate with mTLS.
func (c *Client) SetTLS(tlsCfg *tls.Config) {
	c.tlsCfg = tlsCfg
	c.http = &http.Client{Timeout: 30 * time.Second, Transport: newTransport(tlsCfg)}
	// A dedicated client with no timeout so the SSE stream is not torn down by
	// the request timeout.
	c.stream = &http.Client{Timeout: 0, Transport: newTransport(tlsCfg)}
}

// TLSConfig returns the client's current TLS configuration (nil when plaintext),
// so the caller can reuse the same identity on the binary wire channel.
func (c *Client) TLSConfig() *tls.Config { return c.tlsCfg }

// newTransport clones the stdlib default transport (keeping its connection
// pooling and proxy behaviour) and applies our TLS configuration.
func newTransport(tlsCfg *tls.Config) http.RoundTripper {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = tlsCfg
	return t
}

// SetAPIKey updates the bearer key after enrollment.
func (c *Client) SetAPIKey(key string) { c.apiKey = key }

// JoinResult is what a device receives once, at enrollment.
type JoinResult struct {
	SystemID string
	APIKey   string
	// ClientCertPEM and CACertPEM are populated when the control plane runs an
	// internal CA: the device's signed client certificate and the trust anchor
	// to verify the control plane. Empty when certificate enrollment is off.
	ClientCertPEM string
	CACertPEM     string
}

// Join redeems a reusable join token, self-registering the device from its
// reported facts. csrPEM is optional: when supplied, the control plane signs it
// into a client certificate bound to the system ID it assigns, which the agent
// then uses for mTLS. The matching private key never leaves the device.
func (c *Client) Join(ctx context.Context, joinToken string, facts domain.DeviceFacts, csrPEM string) (JoinResult, error) {
	if facts.AgentVersion == "" {
		facts.AgentVersion = c.version
	}
	body := struct {
		JoinToken string `json:"join_token"`
		CSR       string `json:"csr,omitempty"`
		domain.DeviceFacts
	}{JoinToken: joinToken, CSR: csrPEM, DeviceFacts: facts}
	var resp struct {
		SystemID   string `json:"system_id"`
		APIKey     string `json:"api_key"`
		ClientCert string `json:"client_cert"`
		CACert     string `json:"ca_cert"`
	}
	if err := c.do(ctx, http.MethodPost, "/agent/v1/join", body, false, &resp); err != nil {
		return JoinResult{}, err
	}
	return JoinResult{
		SystemID:      resp.SystemID,
		APIKey:        resp.APIKey,
		ClientCertPEM: resp.ClientCert,
		CACertPEM:     resp.CACert,
	}, nil
}

// SendHeartbeat posts a liveness beacon with current metrics.
func (c *Client) SendHeartbeat(ctx context.Context, hb domain.Heartbeat) error {
	hb.AgentVersion = c.version
	return c.do(ctx, http.MethodPost, "/agent/v1/heartbeat", hb, true, nil)
}

// SendInventory uploads a full inventory snapshot.
func (c *Client) SendInventory(ctx context.Context, inv domain.Inventory) error {
	return c.do(ctx, http.MethodPost, "/agent/v1/inventory", inv, true, nil)
}

// ListServices reads this device's desired services: what it must keep running
// and what it must stop. It is a pure read — nothing is claimed — so it is safe
// to call as often as a wake arrives.
func (c *Client) ListServices(ctx context.Context) ([]domain.Service, error) {
	var resp struct {
		Services []domain.Service `json:"services"`
	}
	if err := c.do(ctx, http.MethodGet, "/agent/v1/services", nil, true, &resp); err != nil {
		return nil, err
	}
	return resp.Services, nil
}

// ReportServiceStatus reports this device's observation of one supervised
// service: whether it is running, its pid, how often it has restarted, and the
// tail of its output.
func (c *Client) ReportServiceStatus(ctx context.Context, serviceID string, st agentStatus) error {
	body := map[string]any{
		"state":          st.State,
		"pid":            st.PID,
		"restarts":       st.Restarts,
		"last_exit_code": st.LastExitCode,
		"output":         st.Output,
		"error":          st.Error,
	}
	if st.StartedAt != nil {
		body["started_at"] = st.StartedAt
	}
	return c.do(ctx, http.MethodPost, "/agent/v1/services/"+serviceID+"/status", body, true, nil)
}

// OpenEventStream opens a long-lived SSE connection for push wakes. The caller
// owns closing resp.Body. It uses the client's no-timeout stream transport so
// the connection is not torn down by the request timeout.
func (c *Client) OpenEventStream(ctx context.Context) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/agent/v1/events", nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Accept", "text/event-stream")
	return c.stream.Do(req)
}

// ListPeers fetches the vetted peer-relay addresses the control plane brokers to
// this agent as fallback paths back to the control plane.
func (c *Client) ListPeers(ctx context.Context) ([]string, error) {
	var resp struct {
		Peers []string `json:"peers"`
	}
	if err := c.do(ctx, http.MethodGet, "/agent/v1/peers", nil, true, &resp); err != nil {
		return nil, err
	}
	return resp.Peers, nil
}

// AdvertisePeer registers (or, with an empty addr, withdraws) the address at
// which this agent offers its own peer relay, so the control plane can broker it
// to fleet-mates.
func (c *Client) AdvertisePeer(ctx context.Context, addr string) error {
	return c.do(ctx, http.MethodPost, "/agent/v1/peer", map[string]string{"addr": addr}, true, nil)
}

// FetchModule downloads a Python module by name.
func (c *Client) FetchModule(ctx context.Context, name string) ([]byte, error) {
	return c.fetchModule(ctx, "/agent/v1/modules/"+name)
}

// FetchNativeBinary downloads the native module build matching the given
// OS/arch (the caller passes its own runtime.GOOS/GOARCH).
func (c *Client) FetchNativeBinary(ctx context.Context, name, goos, goarch string) ([]byte, error) {
	q := url.Values{"os": {goos}, "arch": {goarch}}
	return c.fetchModule(ctx, "/agent/v1/modules/"+name+"?"+q.Encode())
}

func (c *Client) fetchModule(ctx context.Context, path string) ([]byte, error) {
	newReq := func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
		if err != nil {
			return nil, fmt.Errorf("build request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
		return req, nil
	}
	resp, err := c.send(newReq)
	if err != nil {
		return nil, fmt.Errorf("fetch module: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("fetch module: server returned %d: %s", resp.StatusCode, bytes.TrimSpace(msg))
	}
	return io.ReadAll(resp.Body)
}

// do performs a JSON request, optionally authenticated, and decodes a JSON
// response into out (which may be nil).
func (c *Client) do(ctx context.Context, method, path string, in any, auth bool, out any) error {
	var body []byte
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("marshal request: %w", err)
		}
		body = b
	}
	newReq := func() (*http.Request, error) {
		var r io.Reader
		if body != nil {
			r = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, r)
		if err != nil {
			return nil, fmt.Errorf("build request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json")
		if auth {
			if c.apiKey == "" {
				return nil, fmt.Errorf("no API key set for authenticated call to %s", path)
			}
			req.Header.Set("Authorization", "Bearer "+c.apiKey)
		}
		return req, nil
	}

	resp, err := c.send(newReq)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("%s %s: server returned %d: %s", method, path, resp.StatusCode, bytes.TrimSpace(msg))
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decode response: %w", err)
		}
	}
	return nil
}

// send executes a request against the control plane, and — if the direct
// connection fails and peer fallback is enabled — retries it through each
// brokered peer relay in turn until one gets through.
//
// newReq builds a fresh request per attempt because a request body can only be
// read once. Only a transport failure (the request never reached the control
// plane) triggers fallback; any HTTP response, even an error status, is returned
// as-is — a peer would not have changed it. End-to-end TLS is preserved on the
// retry, so the control plane still authenticates the origin and the origin
// still verifies the control plane; the peer only carries ciphertext.
func (c *Client) send(newReq func() (*http.Request, error)) (*http.Response, error) {
	req, err := newReq()
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err == nil {
		return resp, nil
	}

	peers := c.snapshotPeers()
	if !c.peerFallback || len(peers) == 0 {
		return nil, err
	}
	for _, peer := range peers {
		req2, berr := newReq()
		if berr != nil {
			return nil, berr
		}
		resp, perr := c.proxiedClient(peer).Do(req2)
		if perr == nil {
			c.log.Warn("direct path to control plane failed; reached it through a peer relay",
				"peer", peer)
			return resp, nil
		}
	}
	// Every path failed; report the original direct error, which is the most
	// informative about why the primary route is down.
	return nil, err
}

// proxiedClient builds a client that tunnels through peer (host:port). It reuses
// the base TLS config, so for an https control plane the TLS handshake is still
// end-to-end with the control plane — the peer cannot impersonate it.
func (c *Client) proxiedClient(peer string) *http.Client {
	proxyURL := &url.URL{Scheme: "http", Host: peer}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = c.tlsCfg
	t.Proxy = http.ProxyURL(proxyURL)
	return &http.Client{Timeout: 30 * time.Second, Transport: t}
}
