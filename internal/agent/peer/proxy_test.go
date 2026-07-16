package peer_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/SbxTheDead/armada/internal/agent/peer"
)

// clientVia builds an HTTP client whose transport proxies through proxyURL.
func clientVia(proxyURL string) *http.Client {
	pu, _ := url.Parse(proxyURL)
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = http.ProxyURL(pu)
	return &http.Client{Transport: t}
}

// A request for the relay's own upstream is forwarded (the http/plaintext path,
// where Go proxies in absolute form).
func TestProxy_ForwardsToUpstream(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "reached upstream")
	}))
	defer upstream.Close()

	p, err := peer.New(upstream.URL, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	relay := httptest.NewServer(p)
	defer relay.Close()

	resp, err := clientVia(relay.URL).Get(upstream.URL + "/anything")
	if err != nil {
		t.Fatalf("request through relay: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "reached upstream" {
		t.Fatalf("relay did not forward to upstream: %d %q", resp.StatusCode, body)
	}
}

// The whole safety argument: the relay is not an open proxy. A request for any
// host other than its own upstream is refused, so it cannot be used to reach
// arbitrary destinations.
func TestProxy_RefusesForeignTarget(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	// A second server that must never be reachable through the relay.
	forbidden := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("relay forwarded to a target that is not its upstream")
		w.WriteHeader(http.StatusOK)
	}))
	defer forbidden.Close()

	p, _ := peer.New(upstream.URL, nil)
	relay := httptest.NewServer(p)
	defer relay.Close()

	resp, err := clientVia(relay.URL).Get(forbidden.URL + "/")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("relay to a foreign target = %d, want 403", resp.StatusCode)
	}
}

func TestProxy_RejectsBadUpstream(t *testing.T) {
	if _, err := peer.New("://not-a-url", nil); err == nil {
		t.Error("New accepted a malformed upstream URL")
	}
	if _, err := peer.New("http://", nil); err == nil {
		t.Error("New accepted an upstream URL with no host")
	}
}
