package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/SbxTheDead/armada/internal/agent/peer"
)

// failingRT makes every direct request fail at the transport level, standing in
// for a control plane the agent cannot reach.
type failingRT struct{}

func (failingRT) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("simulated partition: control plane unreachable")
}

// When the direct path is down and fallback is on, a request succeeds through a
// brokered peer relay — the point of the whole feature.
func TestClient_PeerFallback_ReachesControlPlaneThroughPeer(t *testing.T) {
	var served bool
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer cp.Close()

	// A peer relay that only forwards to the control plane.
	p, _ := peer.New(cp.URL, nil)
	relay := httptest.NewServer(p)
	defer relay.Close()

	c := NewClient(cp.URL, "key", "test", nil)
	c.http = &http.Client{Transport: failingRT{}} // direct path is dead
	c.EnablePeerFallback(true)
	c.SetPeers([]string{relayHostPort(t, relay.URL)})

	var out struct {
		OK bool `json:"ok"`
	}
	if err := c.do(context.Background(), http.MethodGet, "/agent/v1/services", nil, true, &out); err != nil {
		t.Fatalf("request should have succeeded via the peer relay: %v", err)
	}
	if !served || !out.OK {
		t.Fatalf("control plane was not actually reached through the peer (served=%v ok=%v)", served, out.OK)
	}
}

// With fallback disabled, a dead direct path is a hard failure — peers are never
// used unless the operator opted in.
func TestClient_PeerFallback_DisabledByDefault(t *testing.T) {
	cp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	}))
	defer cp.Close()
	p, _ := peer.New(cp.URL, nil)
	relay := httptest.NewServer(p)
	defer relay.Close()

	c := NewClient(cp.URL, "key", "test", nil)
	c.http = &http.Client{Transport: failingRT{}}
	c.SetPeers([]string{relayHostPort(t, relay.URL)}) // known, but fallback off

	if err := c.do(context.Background(), http.MethodGet, "/agent/v1/services", nil, true, nil); err == nil {
		t.Fatal("request succeeded with peer fallback disabled; peers must not be used unless enabled")
	}
}

func relayHostPort(t *testing.T, rawURL string) string {
	t.Helper()
	// httptest URLs are http://127.0.0.1:PORT — strip the scheme for host:port.
	return rawURL[len("http://"):]
}
