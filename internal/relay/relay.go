// Package relay implements a relay node for a hierarchical fleet topology.
//
// Agents connect to a relay instead of directly to the control plane. The relay
// forwards their traffic upstream — to the control plane or a parent relay, so
// relays chain into a tree — and caches module/binary downloads so many agents
// in a region fetch from the nearby relay instead of hammering the core.
//
// Security posture: this enables segmentation. A leaf agent is configured only
// with its relay's address and holds only its own bearer key, so a compromised
// leaf cannot reach or enumerate the central control plane — it only knows its
// relay. Relays are operator-deployed infrastructure, not autonomous peers.
package relay

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"time"
)

// Relay is an http.Handler that reverse-proxies to an upstream with a
// module-download cache.
type Relay struct {
	upstream *url.URL
	proxy    *httputil.ReverseProxy
	client   *http.Client
	cacheDir string
	log      *slog.Logger
}

// Config configures a Relay.
type Config struct {
	Upstream    string
	ModuleCache string
	Timeout     time.Duration
	Logger      *slog.Logger
}

// New builds a Relay.
func New(cfg Config) (*Relay, error) {
	u, err := url.Parse(cfg.Upstream)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream %q: %w", cfg.Upstream, err)
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	proxy := httputil.NewSingleHostReverseProxy(u)
	// FlushInterval -1 streams responses as they arrive, which SSE (the agent
	// event channel) requires.
	proxy.FlushInterval = -1
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Warn("upstream proxy error", "path", r.URL.Path, "err", err)
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}
	if cfg.ModuleCache != "" {
		_ = os.MkdirAll(cfg.ModuleCache, 0o755)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Relay{
		upstream: u,
		proxy:    proxy,
		client:   &http.Client{Timeout: timeout},
		cacheDir: cfg.ModuleCache,
		log:      log,
	}, nil
}

// Handler returns the relay's routes: cached module/binary downloads, everything
// else proxied straight through.
func (rl *Relay) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"status":"ok","role":"relay"}`)
	})
	// Cache the large, identical-across-agents downloads.
	mux.HandleFunc("GET /agent/v1/modules/{name}", rl.cachedGet)
	mux.HandleFunc("GET /manage/bin/{os}/{arch}", rl.cachedGet)
	// Everything else (join, heartbeat, services, events/SSE, ...) is proxied.
	mux.Handle("/", rl.proxy)
	return mux
}

// cachedGet serves a download from the local cache, fetching and caching it from
// upstream on a miss. Cache entries are keyed by the full request path+query, so
// per-arch native builds cache separately.
func (rl *Relay) cachedGet(w http.ResponseWriter, r *http.Request) {
	if rl.cacheDir == "" {
		rl.proxy.ServeHTTP(w, r)
		return
	}
	key := cacheKey(r.URL.Path, r.URL.RawQuery)
	path := filepath.Join(rl.cacheDir, key)

	if f, err := os.Open(path); err == nil {
		defer f.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Armada-Relay-Cache", "hit")
		_, _ = io.Copy(w, f)
		return
	}

	// Miss: fetch from upstream, forwarding the agent's auth, then tee to cache.
	upReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, rl.upstream.String()+r.URL.RequestURI(), nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusInternalServerError)
		return
	}
	upReq.Header = r.Header.Clone()
	resp, err := rl.client.Do(upReq)
	if err != nil {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		// Pass the upstream error straight through (e.g. 404/401).
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, "read upstream", http.StatusBadGateway)
		return
	}
	// Write cache atomically (temp + rename).
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o644); err == nil {
		_ = os.Rename(tmp, path)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("X-Armada-Relay-Cache", "miss")
	_, _ = w.Write(body)
}

func cacheKey(path, query string) string {
	sum := sha256.Sum256([]byte(path + "?" + query))
	return hex.EncodeToString(sum[:])
}
