// Package peer implements the agent's peer relay: a deliberately narrow proxy
// that lets a fleet-mate reach the control plane when its own path to it is down.
//
// It is not a general proxy. It forwards to exactly one destination — this
// agent's own upstream (the control plane, or the relay it uses) — and refuses
// every other target, so it can never be an open relay. Because that upstream is
// something a caller who can already reach this agent's network could reach
// directly, the relay grants no access the caller lacked; it only bridges a
// network partition.
//
// For an https upstream the relay tunnels the connection blindly via HTTP
// CONNECT: the caller's TLS handshake is end-to-end with the control plane, so
// the relay sees only ciphertext and can neither read the traffic nor inject or
// alter a command. The control plane stays the sole authority; a peer is a dumb
// pipe. This is the safe counterpart to an autonomous agent-to-agent command
// mesh, which Armada does not implement.
package peer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
)

// Proxy forwards requests to a single fixed upstream and nothing else.
type Proxy struct {
	authority string // host:port of the upstream; the only permitted target
	reverse   *httputil.ReverseProxy
	log       *slog.Logger
}

// New builds a Proxy that forwards only to upstreamURL (the agent's own
// ServerURL — its control plane or relay).
func New(upstreamURL string, log *slog.Logger) (*Proxy, error) {
	u, err := url.Parse(upstreamURL)
	if err != nil {
		return nil, fmt.Errorf("parse upstream: %w", err)
	}
	if u.Host == "" {
		return nil, errors.New("peer: upstream URL has no host")
	}
	if log == nil {
		log = slog.Default()
	}
	p := &Proxy{authority: canonicalHostPort(u.Host, u.Scheme), log: log}
	// The reverse proxy handles a plaintext (http) upstream, where Go proxies in
	// absolute-form rather than tunnelling. It can read the traffic in that mode,
	// which is why plaintext is dev-only; an https upstream takes the blind
	// CONNECT tunnel below and the relay sees only ciphertext.
	p.reverse = &httputil.ReverseProxy{
		Director: func(r *http.Request) {
			r.URL.Scheme = u.Scheme
			r.URL.Host = u.Host
			r.Host = u.Host
		},
	}
	return p, nil
}

// ServeHTTP forwards a request to the upstream, refusing any other target.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	// Absolute-form proxied request (used for an http:// upstream). Only the
	// upstream may be targeted.
	if r.URL.Host != "" && canonicalHostPort(r.URL.Host, r.URL.Scheme) != p.authority {
		p.deny(w, r.URL.Host)
		return
	}
	p.reverse.ServeHTTP(w, r)
}

// handleConnect tunnels a CONNECT to the upstream, and only the upstream. The
// bytes are copied blindly, so with end-to-end TLS the relay cannot read or
// alter them.
func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	if canonicalHostPort(r.Host, "https") != p.authority {
		p.deny(w, r.Host)
		return
	}
	upstream, err := net.DialTimeout("tcp", p.authority, 15*time.Second)
	if err != nil {
		http.Error(w, "upstream unreachable", http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		upstream.Close()
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	client, _, err := hj.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		client.Close()
		upstream.Close()
		return
	}
	p.log.Info("peer relay: tunnelling a fleet-mate to the control plane",
		"from", client.RemoteAddr().String(), "upstream", p.authority)
	go blindCopy(upstream, client)
	go blindCopy(client, upstream)
}

func (p *Proxy) deny(w http.ResponseWriter, target string) {
	p.log.Warn("peer relay: refused a non-upstream target",
		"target", target, "only_allowed", p.authority)
	http.Error(w, "peer relay forwards only to its own control plane", http.StatusForbidden)
}

// Serve runs the relay listener on addr until ctx is cancelled. The listener is
// plaintext HTTP/1 (CONNECT hijacking needs HTTP/1); confidentiality comes from
// the tunnelled end-to-end TLS, not from this hop.
func (p *Proxy) Serve(ctx context.Context, addr string) error {
	srv := &http.Server{Addr: addr, Handler: p}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	p.log.Info("peer relay listening", "addr", addr, "upstream", p.authority)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// blindCopy streams src into dst and closes both when the stream ends, so a
// half-closed tunnel tears the whole pair down.
func blindCopy(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	_, _ = io.Copy(dst, src)
}

// canonicalHostPort returns host:port, filling in the scheme's default port when
// the host has none, so "cp.example.com" and "cp.example.com:443" compare equal
// for an https target.
func canonicalHostPort(host, scheme string) string {
	if _, _, err := net.SplitHostPort(host); err == nil {
		return host
	}
	port := "80"
	if scheme == "https" {
		port = "443"
	}
	return net.JoinHostPort(host, port)
}
