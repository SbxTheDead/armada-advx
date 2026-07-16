// Package config loads runtime configuration from the environment with sane
// defaults. Twelve-factor style: all config comes from env vars so the same
// binary runs unchanged across dev, staging, and prod.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// Server holds the control-plane configuration.
type Server struct {
	Addr              string        // listen address, e.g. ":8080"
	HeartbeatInterval time.Duration // expected agent beacon period
	ReadTimeout       time.Duration
	WriteTimeout      time.Duration
	// DatabaseURL selects the PostgreSQL DSN. When empty, the in-memory store
	// is used (development only).
	DatabaseURL string

	// StateFile enables durable snapshot persistence for the in-memory store.
	// When set, the whole fleet state is served from RAM but flushed to this
	// file on an interval and on shutdown, and reloaded on boot — so a restart
	// or reboot keeps every device, join key, and deployment. Empty = ephemeral.
	StateFile string

	// SnapshotInterval bounds how much recent state a hard crash (power loss)
	// can lose; a clean shutdown flushes synchronously and loses nothing.
	SnapshotInterval time.Duration

	// AgentDistDir is the directory of cross-compiled agent binaries the
	// control plane serves from /manage/bin/... . Populate it with `make agents`.
	AgentDistDir string

	// ModuleDir is the directory of modules the control plane
	// serves to agents to run as services.
	ModuleDir string

	// ProcTitleConfig is a JSON file mapping os/arch -> agent process name. The
	// control plane bakes the resolved name into each /manage installer, so a
	// device shows that name in its process viewer (Task Manager / ps / htop).
	ProcTitleConfig string

	// AutoDeployConfig is a JSON modules manifest. When it enables auto-deploy,
	// the control plane keeps a deployment running for each listed module on
	// every matching device — no manual `deploy` and new devices get it too.
	AutoDeployConfig string

	// AutoDeployInterval is how often the auto-deploy reconciler runs, catching
	// newly-enrolled devices and newly-published modules.
	AutoDeployInterval time.Duration

	// JoinWebhookURL, if set, receives a notification each time a device joins
	// (operator-configured; e.g. a Slack/Discord/Teams incoming webhook).
	JoinWebhookURL string

	// WireAddr, if set, enables the custom binary protocol listener for the
	// high-frequency agent channel alongside REST. It is TLS-wrapped whenever
	// TLS is enabled, exactly like the REST listener.
	WireAddr string

	// --- Encrypted transport (TLS/mTLS) ---
	//
	// TLSDir is the one-setting path: point it at a directory and the control
	// plane provisions a CA and a server certificate there on first boot (and
	// reuses them afterwards), serving HTTPS and issuing each joining agent a
	// client certificate. Explicit TLSCert/TLSKey/TLSCACert/TLSCAKey override it
	// for operators bringing their own PKI.
	TLSDir     string
	TLSCert    string
	TLSKey     string
	TLSCACert  string
	TLSCAKey   string
	TLSHosts   []string // SANs for the auto-provisioned server certificate
	TLSCATTL   time.Duration
	TLSCertTTL time.Duration

	// TLSRequireClientCert enforces mTLS on the authenticated agent routes: an
	// agent must present a CA-issued certificate whose subject matches the
	// system its API key resolves to. Join and /manage stay reachable without a
	// certificate, since a new device does not have one yet.
	TLSRequireClientCert bool

	// NATSURL, if set, routes service-wake notifications through NATS instead of
	// the in-process hub, so any control-plane node can wake an agent connected
	// to any other node. Requires a binary built with -tags nats.
	NATSURL string
	// NATSSubjectPrefix namespaces this fleet's subjects on a shared NATS
	// cluster (default "armada").
	NATSSubjectPrefix string
}

// TLSEnabled reports whether the control plane should serve TLS.
func (s Server) TLSEnabled() bool {
	return s.TLSDir != "" || (s.TLSCert != "" && s.TLSKey != "")
}

// LoadServer reads server config from the environment.
func LoadServer() Server {
	return Server{
		Addr:               env("ARMADA_ADDR", ":8080"),
		HeartbeatInterval:  envDuration("ARMADA_HEARTBEAT_INTERVAL", 60*time.Second),
		ReadTimeout:        envDuration("ARMADA_READ_TIMEOUT", 15*time.Second),
		WriteTimeout:       envDuration("ARMADA_WRITE_TIMEOUT", 15*time.Second),
		DatabaseURL:        os.Getenv("ARMADA_DATABASE_URL"),
		StateFile:          os.Getenv("ARMADA_STATE_FILE"),
		SnapshotInterval:   envDuration("ARMADA_SNAPSHOT_INTERVAL", 5*time.Second),
		AgentDistDir:       env("ARMADA_AGENT_DIST_DIR", "bin/agents"),
		ModuleDir:          env("ARMADA_MODULE_DIR", "modules/dist"),
		ProcTitleConfig:    os.Getenv("ARMADA_PROCTITLE_CONFIG"),
		AutoDeployConfig:   os.Getenv("ARMADA_AUTODEPLOY_CONFIG"),
		AutoDeployInterval: envDuration("ARMADA_AUTODEPLOY_INTERVAL", 20*time.Second),
		JoinWebhookURL:     os.Getenv("ARMADA_JOIN_WEBHOOK"),
		WireAddr:           os.Getenv("ARMADA_WIRE_ADDR"),

		TLSDir:               os.Getenv("ARMADA_TLS_DIR"),
		TLSCert:              os.Getenv("ARMADA_TLS_CERT"),
		TLSKey:               os.Getenv("ARMADA_TLS_KEY"),
		TLSCACert:            os.Getenv("ARMADA_TLS_CA_CERT"),
		TLSCAKey:             os.Getenv("ARMADA_TLS_CA_KEY"),
		TLSHosts:             splitNonEmpty(os.Getenv("ARMADA_TLS_HOSTS")),
		TLSCATTL:             envDuration("ARMADA_TLS_CA_TTL", 0),
		TLSCertTTL:           envDuration("ARMADA_TLS_CERT_TTL", 0),
		TLSRequireClientCert: envBool("ARMADA_TLS_REQUIRE_CLIENT_CERT", false),

		NATSURL:           os.Getenv("ARMADA_NATS_URL"),
		NATSSubjectPrefix: env("ARMADA_NATS_SUBJECT_PREFIX", "armada"),
	}
}

// Relay holds the configuration for a relay node: agents connect to it instead
// of directly to the control plane, and it forwards their traffic upstream (to
// the control plane or a parent relay), caching module downloads.
type Relay struct {
	Addr        string        // listen address for downstream agents
	Upstream    string        // control-plane or parent-relay base URL
	ModuleCache string        // dir for cached module/binary downloads
	Timeout     time.Duration // upstream request timeout (non-streaming)
}

// LoadRelay reads relay config from the environment.
func LoadRelay() Relay {
	return Relay{
		Addr:        env("ARMADA_RELAY_ADDR", ":8090"),
		Upstream:    env("ARMADA_RELAY_UPSTREAM", "http://localhost:8080"),
		ModuleCache: env("ARMADA_RELAY_CACHE", "relay-cache"),
		Timeout:     envDuration("ARMADA_RELAY_TIMEOUT", 30*time.Second),
	}
}

// Agent holds the management-agent configuration.
type Agent struct {
	ServerURL         string
	JoinToken         string // reusable join key (zero-touch onboarding)
	MachineID         string // override the auto-derived machine id (cloned images/containers)
	FQDN              string
	APIKey            string // populated after enrollment
	StatePath         string // where the agent persists its identity
	ModuleCacheDir    string // where the agent caches downloaded modules
	PythonInterpreter string // override Python interpreter for .py modules
	WireAddr          string // if set, send heartbeats over the binary protocol
	ProcTitleConfig   string // path to a JSON mapping os/arch -> process name
	ProcTitle         string // explicit process-title override (wins over the config file)

	// --- Peer relay fallback (opt-in) ---
	//
	// PeerAddr, when set, runs a peer-relay listener on this address so
	// fleet-mates can tunnel through this device to reach the control plane if
	// their own path is down. PeerAdvertise is the address others dial for it
	// (derived from PeerAddr + FQDN when empty). PeerFallback makes this agent
	// *use* brokered peers when its own path to the control plane fails. Both
	// halves are off by default, and peers only ever come from the control plane.
	PeerAddr            string
	PeerAdvertise       string
	PeerFallback        bool
	PeerRefreshInterval time.Duration

	// --- Encrypted transport (TLS/mTLS) ---
	//
	// TLSCACert is the trust anchor used to verify the control plane. When the
	// agent enrols over TLS it also receives the CA and its own client
	// certificate from the join response and persists both in its state file,
	// so these usually need not be set by hand.
	TLSCACert     string
	TLSClientCert string
	TLSClientKey  string
	// TLSInsecure disables control-plane verification. Development only: it
	// defeats the point of TLS by accepting any certificate.
	TLSInsecure bool

	HeartbeatInterval time.Duration
	InventoryInterval time.Duration
	// ServicePollInterval is how often the agent re-reads its desired services.
	// It is only a fallback: the SSE push wakes it the moment they change.
	ServicePollInterval time.Duration

	// RestartBackoffBase/Max bound the supervisor's exponential backoff between
	// restarts of a module that keeps exiting, so a module that crashes on every
	// start cannot spin the CPU.
	RestartBackoffBase time.Duration
	RestartBackoffMax  time.Duration
}

// LoadAgent reads agent config from the environment.
func LoadAgent() Agent {
	return Agent{
		ServerURL:         env("ARMADA_SERVER_URL", "http://localhost:8080"),
		JoinToken:         os.Getenv("ARMADA_JOIN_TOKEN"),
		MachineID:         os.Getenv("ARMADA_MACHINE_ID"),
		FQDN:              os.Getenv("ARMADA_FQDN"),
		APIKey:            os.Getenv("ARMADA_API_KEY"),
		StatePath:         env("ARMADA_AGENT_STATE", "armada-agent.json"),
		ModuleCacheDir:    env("ARMADA_MODULE_CACHE", "armada-modules"),
		PythonInterpreter: os.Getenv("ARMADA_PYTHON"),
		WireAddr:          os.Getenv("ARMADA_WIRE_ADDR"),
		ProcTitleConfig:   os.Getenv("ARMADA_PROCTITLE_CONFIG"),
		ProcTitle:         os.Getenv("ARMADA_PROCTITLE"),

		PeerAddr:            os.Getenv("ARMADA_PEER_ADDR"),
		PeerAdvertise:       os.Getenv("ARMADA_PEER_ADVERTISE"),
		PeerFallback:        envBool("ARMADA_PEER_FALLBACK", false),
		PeerRefreshInterval: envDuration("ARMADA_PEER_REFRESH_INTERVAL", 60*time.Second),

		TLSCACert:         os.Getenv("ARMADA_TLS_CA_CERT"),
		TLSClientCert:     os.Getenv("ARMADA_TLS_CLIENT_CERT"),
		TLSClientKey:      os.Getenv("ARMADA_TLS_CLIENT_KEY"),
		TLSInsecure:       envBool("ARMADA_TLS_INSECURE", false),
		HeartbeatInterval: envDuration("ARMADA_HEARTBEAT_INTERVAL", 60*time.Second),
		InventoryInterval: envDuration("ARMADA_INVENTORY_INTERVAL", 30*time.Minute),

		ServicePollInterval: envDuration("ARMADA_SERVICE_POLL_INTERVAL", 30*time.Second),
		RestartBackoffBase:  envDuration("ARMADA_RESTART_BACKOFF_BASE", 5*time.Second),
		RestartBackoffMax:   envDuration("ARMADA_RESTART_BACKOFF_MAX", 5*time.Minute),
	}
}

// splitNonEmpty splits a comma-separated env value, trimming spaces and
// dropping empty entries.
func splitNonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(s, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "armada: invalid int for %s=%q, using default %d\n", key, v, def)
		return def
	}
	return n
}

func envDuration(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "armada: invalid duration for %s=%q, using default %s\n", key, v, def)
		return def
	}
	return d
}

func envBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "armada: invalid bool for %s=%q, using default %t\n", key, v, def)
		return def
	}
	return b
}
