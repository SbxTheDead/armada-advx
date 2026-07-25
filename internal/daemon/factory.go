package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/SbxTheDead/armada/internal/factory"
)

// The factory is the daemon's night shift: hand it one requirement and it
// writes a site, draws its own art, looks at the result, and fixes itself
// until the site is done. The manager lives on its own — it knows nothing
// about tasks, stores, or runners; the API just starts runs and reports on
// them. Runs are remembered in memory only: a daemon restart forgets them,
// but everything they built stays on disk.

// handleFactoryStart accepts a requirement and starts a run in the background.
// The reply comes back immediately with the run id; the work takes as long as
// it takes.
func (a *API) handleFactoryStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Goal string `json:"goal"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Goal) == "" {
		writeErr(w, http.StatusBadRequest, "a goal is required")
		return
	}
	run, err := a.factory.Start(r.Context(), req.Goal)
	switch {
	case errors.Is(err, factory.ErrNoModel):
		writeErr(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, factory.ErrBusy):
		writeErr(w, http.StatusConflict, err.Error())
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err.Error())
	default:
		writeJSON(w, http.StatusCreated, run)
	}
}

// handleFactoryStatus reports where a run stands: state, iterations so far,
// issues per pass, artifacts, and whether the final site passed clean.
func (a *API) handleFactoryStatus(w http.ResponseWriter, r *http.Request) {
	run, ok := a.factory.Get(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "no such factory run")
		return
	}
	writeJSON(w, http.StatusOK, run)
}

// handleFactoryLog serves the run's journal — what it wrote, drew, saw, fixed.
func (a *API) handleFactoryLog(w http.ResponseWriter, r *http.Request) {
	b, ok := a.factory.Log(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusNotFound, "no such factory run")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write(b)
}

// handleFactorySite serves the finished site over HTTP so the result is
// viewable in a browser the moment the run completes.
func (a *API) handleFactorySite(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	dir, ok := a.factory.SiteDir(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "no finished site for that run (yet)")
		return
	}
	prefix := "/v1/factory/" + id + "/site/"
	http.StripPrefix(prefix, http.FileServer(http.Dir(dir))).ServeHTTP(w, r)
}
