// Package httpapi is the REST transport adapter. It translates HTTP requests
// into service calls and domain errors into HTTP status codes. It contains no
// business logic — that lives in internal/service.
package httpapi

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/SbxTheDead/armada/internal/autodeploy"
	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/proctitle"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/tlsca"
)

// Server wires the fleet service to an http.Handler.
type Server struct {
	fleet         *service.Fleet
	log           *slog.Logger
	operatorToken string              // optional static operator bearer (scaffold auth)
	distDir       string              // directory of cross-compiled agent binaries to serve
	moduleDir     string              // directory of modules to serve
	procTitles    proctitle.Config    // per os/arch agent process name baked into installers
	autoManifest  autodeploy.Manifest // modules to auto-deploy fleet-wide (empty = off)
	notify        *notifier
	events        EventSource // push hub for SSE (nil = poll-only)
	// ca, when set, issues each joining agent a client certificate bound to the
	// system ID the control plane assigns it (mTLS enrollment).
	ca *tlsca.CA
	// requireClientCert enforces mTLS on the authenticated agent routes: the
	// caller must present a CA-issued certificate whose CN matches the system
	// its bearer key resolves to.
	requireClientCert bool
}

// Config configures the HTTP server.
type Config struct {
	Fleet         *service.Fleet
	Logger        *slog.Logger
	OperatorToken string
	AgentDistDir  string
	ModuleDir     string
	// ProcTitleConfig is a JSON file mapping os/arch -> agent process name. When
	// set, the resolved name is baked into each /manage installer. Empty keeps
	// the built-in default ("management-agent").
	ProcTitleConfig string
	// AutoDeployConfig is a JSON manifest of modules to auto-deploy fleet-wide.
	// When it enables auto-deploy, the reconciler keeps a deployment running for
	// each listed module so operators never call `deploy` by hand. Empty = off.
	AutoDeployConfig string
	JoinWebhookURL   string
	Events           EventSource
	// CA issues agent client certificates at join. Nil disables certificate
	// enrollment (agents then authenticate with the bearer key alone).
	CA *tlsca.CA
	// RequireClientCert enforces mTLS on agent routes. Requires CA to be set and
	// the listener to be TLS with a client CA pool.
	RequireClientCert bool
}

// New builds a Server.
func New(cfg Config) *Server {
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	distDir := cfg.AgentDistDir
	if distDir == "" {
		distDir = "bin/agents"
	}
	moduleDir := cfg.ModuleDir
	if moduleDir == "" {
		moduleDir = "modules/dist"
	}
	procTitles, ok := proctitle.Load(cfg.ProcTitleConfig)
	if cfg.ProcTitleConfig != "" && !ok {
		log.Warn("could not load process-title config; installers use the default name",
			"path", cfg.ProcTitleConfig)
	}
	s := &Server{
		fleet:             cfg.Fleet,
		log:               log,
		operatorToken:     cfg.OperatorToken,
		distDir:           distDir,
		moduleDir:         moduleDir,
		procTitles:        procTitles,
		notify:            newNotifier(cfg.JoinWebhookURL),
		events:            cfg.Events,
		ca:                cfg.CA,
		requireClientCert: cfg.RequireClientCert,
	}
	s.loadAutoManifest(cfg.AutoDeployConfig)
	return s
}

// Handler returns the fully-wired http.Handler with all middleware applied.
//
// Route groups:
//   - /healthz, /readyz            unauthenticated liveness/readiness
//   - /api/v1/...                  operator API (operator token)
//   - /agent/v1/join               unauthenticated (join key in body) onboarding
//   - /agent/v1/...                agent API (bearer API key)
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// Health checks — no auth.
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /readyz", s.handleHealthz)

	// Operator API — requires operator auth.
	op := s.requireOperator
	mux.Handle("GET /api/v1/systems", op(http.HandlerFunc(s.handleListSystems)))
	mux.Handle("GET /api/v1/systems/{id}", op(http.HandlerFunc(s.handleGetSystem)))
	mux.Handle("GET /api/v1/systems/{id}/inventory", op(http.HandlerFunc(s.handleGetInventory)))
	mux.Handle("GET /api/v1/systems/{id}/metrics", op(http.HandlerFunc(s.handleGetMetrics)))
	mux.Handle("POST /api/v1/systems/{id}/approve", op(http.HandlerFunc(s.handleApproveSystem)))

	// Operator: reusable join tokens (zero-touch onboarding).
	mux.Handle("POST /api/v1/join-tokens", op(http.HandlerFunc(s.handleCreateJoinToken)))
	mux.Handle("GET /api/v1/join-tokens", op(http.HandlerFunc(s.handleListJoinTokens)))
	mux.Handle("DELETE /api/v1/join-tokens/{id}", op(http.HandlerFunc(s.handleRevokeJoinToken)))

	// Operator: continuous deployments + module catalog. A deployment is
	// standing desired state, so it is removed rather than canceled.
	mux.Handle("GET /api/v1/modules", op(http.HandlerFunc(s.handleListModules)))
	mux.Handle("POST /api/v1/deployments", op(http.HandlerFunc(s.handleCreateDeployment)))
	mux.Handle("GET /api/v1/deployments", op(http.HandlerFunc(s.handleListDeployments)))
	mux.Handle("GET /api/v1/deployments/{id}", op(http.HandlerFunc(s.handleGetDeployment)))
	mux.Handle("DELETE /api/v1/deployments/{id}", op(http.HandlerFunc(s.handleRemoveDeployment)))

	// Self-hosting agent distribution: /manage installer + binary downloads.
	s.registerManageRoutes(mux)

	// Agent join — the reusable join key in the body authorizes; no bearer yet.
	mux.HandleFunc("POST /agent/v1/join", s.handleJoin)

	// Agent API — requires a valid agent bearer key.
	ag := s.requireAgent
	mux.Handle("POST /agent/v1/heartbeat", ag(http.HandlerFunc(s.handleHeartbeat)))
	mux.Handle("POST /agent/v1/inventory", ag(http.HandlerFunc(s.handleInventory)))
	mux.Handle("GET /agent/v1/services", ag(http.HandlerFunc(s.handleListServices)))
	mux.Handle("POST /agent/v1/services/{id}/status", ag(http.HandlerFunc(s.handleServiceStatus)))
	mux.Handle("GET /agent/v1/modules/{name}", ag(http.HandlerFunc(s.handleDownloadModule)))
	mux.Handle("GET /agent/v1/events", ag(http.HandlerFunc(s.handleEvents))) // SSE push

	// Peer relay brokering: agents advertise their fallback relay and fetch a
	// vetted list of peers to reach the control plane through when partitioned.
	mux.Handle("POST /agent/v1/peer", ag(http.HandlerFunc(s.handleAdvertisePeer)))
	mux.Handle("GET /agent/v1/peers", ag(http.HandlerFunc(s.handleListPeers)))

	// Middleware chain (outermost first): recover -> log -> routes.
	return s.recoverer(s.logRequests(mux))
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// --- response helpers ---

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

type errorBody struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorBody{Error: msg})
}

// writeDomainError maps a domain sentinel to the right HTTP status.
func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrAlreadyExists):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrValidation):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, domain.ErrJoinToken):
		writeError(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, domain.ErrUnauthorized):
		writeError(w, http.StatusUnauthorized, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

// decodeJSON reads and strictly decodes a JSON request body.
func decodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20)) // 1 MiB cap
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func subtleEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
