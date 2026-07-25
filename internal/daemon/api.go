package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/SbxTheDead/armada/internal/brain"
	"github.com/SbxTheDead/armada/internal/factory"
)

// API is the daemon's local control surface. It is bound to loopback only: the
// daemon answers to you, on your machine, and to nothing on the network. The CLI
// and TUI are just clients of this.
type API struct {
	store   *Store
	runner  *Runner
	brain   *brain.Brain // may be nil when no model is configured
	bmo     *bmoQueue
	factory *factory.Manager
	version string
	started time.Time

	digestMu    sync.Mutex
	digestCache Digest
	digestAt    time.Time
	digestSince time.Duration
}

// NewAPI builds the local HTTP handler. brain may be nil.
func NewAPI(store *Store, runner *Runner, b *brain.Brain, f *factory.Manager, version string, started time.Time) *API {
	return &API{store: store, runner: runner, brain: b, bmo: &bmoQueue{}, factory: f, version: version, started: started}
}

// Handler returns the routed http.Handler.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", a.handleStatus)
	mux.HandleFunc("GET /v1/tasks", a.handleList)
	mux.HandleFunc("POST /v1/tasks", a.handleCreate)
	mux.HandleFunc("GET /v1/tasks/{id}", a.handleGet)
	mux.HandleFunc("DELETE /v1/tasks/{id}", a.handleDelete)
	mux.HandleFunc("POST /v1/plan", a.handlePlan)
	mux.HandleFunc("GET /v1/digest", a.handleDigest)
	mux.HandleFunc("POST /v1/bmo", a.handleBmoSend)
	mux.HandleFunc("GET /v1/bmo/next", a.handleBmoNext)
	mux.HandleFunc("POST /v1/factory", a.handleFactoryStart)
	mux.HandleFunc("GET /v1/factory/{id}", a.handleFactoryStatus)
	mux.HandleFunc("GET /v1/factory/{id}/log", a.handleFactoryLog)
	mux.HandleFunc("GET /v1/factory/{id}/site/", a.handleFactorySite)
	return mux
}

// Status is the daemon's at-a-glance health, for `armada status` and the TUI.
type Status struct {
	Version   string        `json:"version"`
	StartedAt time.Time     `json:"started_at"`
	Uptime    string        `json:"uptime"`
	Brain     string        `json:"brain"`
	Tasks     int           `json:"tasks"`
	ByState   map[State]int `json:"by_state"`
}

func (a *API) handleStatus(w http.ResponseWriter, _ *http.Request) {
	tasks := a.store.List()
	by := make(map[State]int)
	for _, t := range tasks {
		by[t.State]++
	}
	writeJSON(w, http.StatusOK, Status{
		Version:   a.version,
		StartedAt: a.started,
		Uptime:    time.Since(a.started).Round(time.Second).String(),
		Brain:     a.brain.Provider(),
		Tasks:     len(tasks),
		ByState:   by,
	})
}

// handlePlan turns a plain-language goal into a task via the brain, then stores
// and starts it — "tell the daemon what you want in words."
func (a *API) handlePlan(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Goal string `json:"goal"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Goal == "" {
		writeErr(w, http.StatusBadRequest, "a goal is required")
		return
	}
	planned, err := a.brain.Plan(context.Background(), req.Goal)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	t := &Task{
		Name:     planned.Name,
		Kind:     Kind(planned.Kind),
		Runtime:  Runtime(planned.Runtime),
		Body:     planned.Body,
		Interval: time.Duration(planned.IntervalSeconds) * time.Second,
	}
	if t.Kind == "" {
		t.Kind = KindService
	}
	if t.Runtime == "" {
		t.Runtime = RuntimeCommand
	}
	created, err := a.store.Add(t)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.runner.Sync()
	writeJSON(w, http.StatusCreated, created)
}

func (a *API) handleList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.store.List())
}

func (a *API) handleGet(w http.ResponseWriter, r *http.Request) {
	t, ok := a.store.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "no such task")
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func (a *API) handleCreate(w http.ResponseWriter, r *http.Request) {
	var t Task
	if err := json.NewDecoder(r.Body).Decode(&t); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid task json")
		return
	}
	if t.Body == "" {
		writeErr(w, http.StatusBadRequest, "task body is required")
		return
	}
	if t.Kind == "" {
		t.Kind = KindService
	}
	if t.Runtime == "" {
		t.Runtime = RuntimeCommand
	}
	created, err := a.store.Add(&t)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	a.runner.Sync()
	writeJSON(w, http.StatusCreated, created)
}

func (a *API) handleDelete(w http.ResponseWriter, r *http.Request) {
	if !a.store.Remove(r.PathValue("id")) {
		writeErr(w, http.StatusNotFound, "no such task")
		return
	}
	a.runner.Sync()
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
