package daemon

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Digest is the daemon's answer to "what did you do while I was away?" — the
// LiberNovo promise made concrete: you sleep, it works, you wake to a note.
type Digest struct {
	Since   time.Time `json:"since"`
	Ran     int       `json:"ran"`     // tasks that executed in the window
	Failed  int       `json:"failed"`  // tasks whose last run failed
	Raw     string    `json:"raw"`     // the factual rundown (always present)
	Summary string    `json:"summary"` // the brain's warm note (empty if no brain)
}

// buildDigest gathers what happened since cutoff into a factual rundown and,
// when a brain is available, a short human summary of it.
func (a *API) buildDigest(ctx context.Context, since time.Duration) Digest {
	if since <= 0 {
		since = 12 * time.Hour
	}
	cutoff := time.Now().UTC().Add(-since)

	tasks := a.store.List()
	sort.Slice(tasks, func(i, j int) bool { return lastActivity(tasks[i]).After(lastActivity(tasks[j])) })

	var b strings.Builder
	ran, failed := 0, 0
	for _, t := range tasks {
		la := lastActivity(t)
		if la.Before(cutoff) {
			continue
		}
		ran++
		status := string(t.State)
		if t.State == StateFailed {
			failed++
			status = fmt.Sprintf("FAILED (exit %d)", t.LastExit)
		}
		when := la.Local().Format("15:04")
		switch t.Kind {
		case KindScheduled:
			fmt.Fprintf(&b, "- %s: ran %d time(s), last at %s — %s\n", t.Name, t.Runs, when, status)
		default:
			fmt.Fprintf(&b, "- %s: %s (restarts %d), last active %s\n", t.Name, status, t.Restarts, when)
		}
		if tail := lastLine(t.Output); tail != "" {
			fmt.Fprintf(&b, "    last output: %s\n", tail)
		}
	}
	raw := b.String()
	if raw == "" {
		raw = "Nothing ran in this window — a quiet shift."
	}

	d := Digest{Since: cutoff, Ran: ran, Failed: failed, Raw: raw}
	if a.brain != nil {
		if s, err := a.brain.Summarize(ctx, raw); err == nil {
			d.Summary = strings.TrimSpace(s)
		}
	}
	return d
}

// digestTTL bounds how often the brain is asked to re-summarize. The board
// polls /v1/digest every few seconds; a local model needs ~20 s per summary,
// so without a cache the brain would run flat out forever.
const digestTTL = 10 * time.Minute

func (a *API) handleDigest(w http.ResponseWriter, r *http.Request) {
	since := 12 * time.Hour
	if v := r.URL.Query().Get("since"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			since = d
		}
	}
	a.digestMu.Lock()
	defer a.digestMu.Unlock()
	if !a.digestAt.IsZero() && a.digestSince == since && time.Since(a.digestAt) < digestTTL {
		writeJSON(w, http.StatusOK, a.digestCache)
		return
	}
	d := a.buildDigest(r.Context(), since)
	a.digestCache, a.digestAt, a.digestSince = d, time.Now(), since
	writeJSON(w, http.StatusOK, d)
}

// lastActivity is the most recent moment a task did anything.
func lastActivity(t *Task) time.Time {
	if t.LastRun != nil {
		return *t.LastRun
	}
	return t.CreatedAt
}

// lastLine returns the final non-empty line of a task's output tail.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			if len(l) > 120 {
				l = l[:119] + "…"
			}
			return l
		}
	}
	return ""
}
