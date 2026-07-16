package agent

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"runtime"
	"time"

	"github.com/SbxTheDead/armada/internal/agent/inventory"
	"github.com/SbxTheDead/armada/internal/agent/nativerun"
	"github.com/SbxTheDead/armada/internal/agent/peer"
	"github.com/SbxTheDead/armada/internal/agent/pyrun"
	"github.com/SbxTheDead/armada/internal/config"
	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/tlsca"
	"github.com/SbxTheDead/armada/internal/wire"
)

// ProcTitle is the name the agent presents to process viewers (htop, ps, top)
// on Linux. Overridable at build time with:
//
//	go build -ldflags "-X github.com/SbxTheDead/armada/internal/agent.ProcTitle=..."
var ProcTitle = "MANAGEMENT AGENT"

// state is the small piece of identity the agent persists between runs so it
// need not re-enroll every restart.
//
// It holds the device's whole identity — bearer key plus, when the control
// plane runs a CA, the mTLS client certificate and the private key that proves
// it. The file is written 0600 for that reason.
type state struct {
	SystemID string `json:"system_id"`
	APIKey   string `json:"api_key"`
	// ClientCert/ClientKey are the agent's mTLS credentials, issued at join.
	// ClientKey is generated on this device and never transmitted.
	ClientCert string `json:"client_cert,omitempty"`
	ClientKey  string `json:"client_key,omitempty"`
	// CACert is the trust anchor for verifying the control plane, learned at
	// join so a re-install needs no out-of-band certificate distribution.
	CACert string `json:"ca_cert,omitempty"`
}

// Run boots the agent: ensure enrollment, then loop sending heartbeats and
// periodic inventory until the context is cancelled.
func Run(ctx context.Context, cfg config.Agent, log *slog.Logger, version string) error {
	// Present a stable, recognizable name to process viewers (htop/ps/top).
	// An explicit ARMADA_PROCTITLE (baked in by the installer) wins; otherwise a
	// local JSON config can organize the name per OS/arch; otherwise the default.
	setProcTitle(resolveProcTitle(cfg.ProcTitle, cfg.ProcTitleConfig, ProcTitle))

	// Bootstrap TLS: trust anchor from config (or the host roots) with no client
	// certificate yet — enough to verify the control plane while joining.
	bootstrapTLS, err := bootstrapTLSConfig(cfg)
	if err != nil {
		return err
	}
	if cfg.TLSInsecure {
		log.Warn("ARMADA_TLS_INSECURE is set: the control plane's certificate is NOT verified (development only)")
	}
	client := NewClient(cfg.ServerURL, cfg.APIKey, version, bootstrapTLS)

	st, err := ensureEnrolled(ctx, cfg, client, log)
	if err != nil {
		return err
	}
	client.SetAPIKey(st.APIKey)

	// Enrolled TLS: now that we hold a client certificate, present it on every
	// call so the control plane can authenticate us with mTLS rather than the
	// bearer key alone.
	if st.ClientCert != "" && st.ClientKey != "" {
		enrolledTLS, err := enrolledTLSConfig(cfg, st)
		if err != nil {
			return fmt.Errorf("build mTLS config: %w", err)
		}
		client.SetTLS(enrolledTLS)
		log.Info("agent transport: mTLS (client certificate)", "system_id", st.SystemID)
	}
	log.Info("agent ready", "system_id", st.SystemID, "server", cfg.ServerURL)
	client.SetLogger(log)

	// Peer relay (opt-in): provide a fallback path to the control plane for
	// fleet-mates, and/or use brokered peers when our own path is down. Both
	// halves are independent; each is off unless explicitly configured.
	startPeerRelay(ctx, cfg, client, log)
	if cfg.PeerFallback {
		client.EnablePeerFallback(true)
		// Fill the peer list now, while we can still reach the control plane, so
		// it is available if we later cannot.
		refreshPeers(ctx, client, log)
	}

	// Send an inventory snapshot immediately, then on its own slower cadence.
	sendInventory(ctx, client, st.SystemID, log)

	// Heartbeat channel: prefer the custom binary protocol if configured. It
	// reuses the HTTP client's TLS identity, so the binary channel is encrypted
	// and mutually authenticated on exactly the same terms.
	beater := &heartbeater{http: client, systemID: st.SystemID, version: version}
	if cfg.WireAddr != "" {
		if wc, err := wire.Dial(ctx, cfg.WireAddr, st.APIKey, version, client.TLSConfig()); err != nil {
			log.Warn("wire connect failed; using HTTP heartbeats", "err", err)
		} else {
			log.Info("heartbeat channel: binary protocol (wire)",
				"addr", cfg.WireAddr, "tls", client.TLSConfig() != nil)
			beater.wire = wc
			defer wc.Close()
		}
	}

	rs := runners{py: pyrun.New(cfg.PythonInterpreter), native: nativerun.New()}
	sup := newSupervisor(client, rs, cfg.RestartBackoffBase, cfg.RestartBackoffMax, log)
	// The modules are this agent's children: stop them on the way out rather
	// than orphaning them to the init system.
	defer sup.stopAll()

	hbTicker := time.NewTicker(cfg.HeartbeatInterval)
	defer hbTicker.Stop()
	invTicker := time.NewTicker(cfg.InventoryInterval)
	defer invTicker.Stop()
	syncTicker := time.NewTicker(cfg.ServicePollInterval)
	defer syncTicker.Stop()

	// Peer-list refresh runs only when fallback is enabled; a nil channel in the
	// select otherwise (a receive from nil blocks forever, so the case is inert).
	var peerC <-chan time.Time
	if cfg.PeerFallback {
		pt := time.NewTicker(cfg.PeerRefreshInterval)
		defer pt.Stop()
		peerC = pt.C
	}

	// Fire one heartbeat right away so the system flips healthy without waiting
	// a full interval, and reconcile desired services immediately.
	beater.send(ctx, log)
	sup.sync(ctx)

	// Push: hold an SSE connection and reconcile the instant desired state
	// changes. The ticker below remains a fallback if push is unavailable.
	go streamEvents(ctx, client, sup, log)

	for {
		select {
		case <-ctx.Done():
			log.Info("agent shutting down; stopping supervised services")
			return nil
		case <-hbTicker.C:
			beater.send(ctx, log)
		case <-invTicker.C:
			sendInventory(ctx, client, st.SystemID, log)
		case <-syncTicker.C:
			sup.sync(ctx)
		case <-peerC:
			refreshPeers(ctx, client, log)
		}
	}
}

// startPeerRelay runs this agent's peer-relay listener (if ARMADA_PEER_ADDR is
// set) and advertises it to the control plane so fleet-mates can be brokered it.
// It is a no-op when peer relaying is not configured.
func startPeerRelay(ctx context.Context, cfg config.Agent, client *Client, log *slog.Logger) {
	if cfg.PeerAddr == "" {
		return
	}
	proxy, err := peer.New(cfg.ServerURL, log)
	if err != nil {
		log.Warn("peer relay disabled: bad upstream", "err", err)
		return
	}
	advertise := cfg.PeerAdvertise
	if advertise == "" {
		advertise = derivePeerAdvertise(cfg)
	}
	if advertise == "" {
		log.Warn("peer relay disabled: could not derive a reachable address; set ARMADA_PEER_ADVERTISE",
			"peer_addr", cfg.PeerAddr)
		return
	}
	go func() {
		if err := proxy.Serve(ctx, cfg.PeerAddr); err != nil {
			log.Warn("peer relay listener stopped", "err", err)
		}
	}()
	if err := client.AdvertisePeer(ctx, advertise); err != nil {
		log.Warn("could not advertise peer relay to control plane", "err", err)
		return
	}
	log.Info("peer relay advertised to control plane", "addr", advertise)
}

// derivePeerAdvertise builds the address other agents dial from the listen
// address's port and the agent's FQDN/hostname.
func derivePeerAdvertise(cfg config.Agent) string {
	_, port, err := net.SplitHostPort(cfg.PeerAddr)
	if err != nil || port == "" {
		return ""
	}
	host := cfg.FQDN
	if host == "" {
		host, _ = os.Hostname()
	}
	if host == "" {
		return ""
	}
	return net.JoinHostPort(host, port)
}

// refreshPeers pulls the control plane's brokered peer list into the client. It
// is best-effort: a failure just leaves the previous list in place.
func refreshPeers(ctx context.Context, client *Client, log *slog.Logger) {
	peers, err := client.ListPeers(ctx)
	if err != nil {
		log.Debug("peer list refresh failed", "err", err)
		return
	}
	client.SetPeers(peers)
	log.Debug("peer relay list refreshed", "count", len(peers))
}

// ensureEnrolled loads persisted identity, or enrolls using the configured
// token and saves the result.
func ensureEnrolled(ctx context.Context, cfg config.Agent, client *Client, log *slog.Logger) (state, error) {
	// 1. Already have a key via env or persisted state?
	if cfg.APIKey != "" {
		return state{APIKey: cfg.APIKey}, nil
	}
	if st, ok := loadState(cfg.StatePath); ok {
		return st, nil
	}

	fqdn := cfg.FQDN
	if fqdn == "" {
		fqdn, _ = os.Hostname()
	}

	// 2. Zero-touch enrollment. A join key is optional right now: with one the
	//    device redeems it, without one it enrolls openly (the control plane is
	//    running with join keys not required). Either way it self-registers.
	if cfg.JoinToken == "" {
		log.Warn("no ARMADA_JOIN_TOKEN set; attempting keyless (open) enrollment")
	}
	hostname, _ := os.Hostname()
	mid := cfg.MachineID
	if mid == "" {
		mid = machineID()
	}
	facts := domain.DeviceFacts{
		MachineID: mid,
		Hostname:  hostname,
		FQDN:      fqdn,
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
	}
	// Generate a keypair and CSR for mTLS enrollment. The private key stays on
	// this device; only the CSR travels. The control plane ignores the subject
	// we request and names the certificate after the system it assigns us, so
	// there is nothing to gain by lying here.
	csrPEM, keyPEM, err := tlsca.NewCSR(fqdn)
	if err != nil {
		return state{}, fmt.Errorf("generate certificate request: %w", err)
	}

	mode := "join key"
	if cfg.JoinToken == "" {
		mode = "open enrollment (no key)"
	}
	log.Info("joining fleet", "mode", mode, "fqdn", fqdn, "machine_id", shortID(facts.MachineID))
	res, err := client.Join(ctx, cfg.JoinToken, facts, string(csrPEM))
	if err != nil {
		return state{}, fmt.Errorf("join failed: %w", err)
	}

	st := state{SystemID: res.SystemID, APIKey: res.APIKey}
	if res.ClientCertPEM != "" {
		st.ClientCert = res.ClientCertPEM
		st.ClientKey = string(keyPEM)
		st.CACert = res.CACertPEM
		log.Info("issued mTLS client certificate", "system_id", res.SystemID)
	}
	if err := saveState(cfg.StatePath, st); err != nil {
		log.Warn("could not persist agent state; will re-enroll on restart", "err", err)
	}
	return st, nil
}

// bootstrapTLSConfig builds the TLS configuration used before enrollment: it
// verifies the control plane but presents no client certificate (the device
// does not have one yet — that is what joining is for).
func bootstrapTLSConfig(cfg config.Agent) (*tls.Config, error) {
	caPEM, err := readIfSet(cfg.TLSCACert)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate: %w", err)
	}
	certPEM, err := readIfSet(cfg.TLSClientCert)
	if err != nil {
		return nil, fmt.Errorf("read client certificate: %w", err)
	}
	keyPEM, err := readIfSet(cfg.TLSClientKey)
	if err != nil {
		return nil, fmt.Errorf("read client key: %w", err)
	}
	// Nothing configured and no verification override: let the transport decide
	// (plain HTTP for an http:// server URL, host roots for https://).
	if len(caPEM) == 0 && len(certPEM) == 0 && !cfg.TLSInsecure {
		return nil, nil
	}
	return tlsca.ClientTLS(caPEM, certPEM, keyPEM, cfg.TLSInsecure)
}

// enrolledTLSConfig builds the post-enrollment TLS configuration: the client
// certificate the control plane issued us, and its CA as the trust anchor.
// An explicitly configured CA file wins over the one learned at join.
func enrolledTLSConfig(cfg config.Agent, st state) (*tls.Config, error) {
	caPEM, err := readIfSet(cfg.TLSCACert)
	if err != nil {
		return nil, err
	}
	if len(caPEM) == 0 {
		caPEM = []byte(st.CACert)
	}
	return tlsca.ClientTLS(caPEM, []byte(st.ClientCert), []byte(st.ClientKey), cfg.TLSInsecure)
}

// readIfSet reads a file path, treating the empty path as "not configured".
func readIfSet(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	return os.ReadFile(path)
}

func sendInventory(ctx context.Context, client *Client, systemID string, log *slog.Logger) {
	inv := inventory.Collect()
	inv.SystemID = systemID
	if err := client.SendInventory(ctx, inv); err != nil {
		log.Warn("inventory upload failed", "err", err)
	}
}

var processStart = time.Now()

// shortID truncates an identifier for log readability without panicking on
// short values (e.g. an operator-supplied ARMADA_MACHINE_ID).
func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

// --- state persistence ---

func loadState(path string) (state, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return state{}, false
	}
	var st state
	if err := json.Unmarshal(b, &st); err != nil {
		return state{}, false
	}
	if st.APIKey == "" {
		return state{}, false
	}
	return st, true
}

func saveState(path string, st state) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	// 0600: the API key is a secret; restrict to the owning user.
	return os.WriteFile(path, b, 0o600)
}
