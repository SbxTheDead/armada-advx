package httpapi

import (
	"fmt"
	"net/http"
	"time"
)

// EventSource lets an agent subscribe to "wake" signals for its system. It is
// satisfied by internal/eventbus.Hub (default) or a broker adapter.
type EventSource interface {
	Subscribe(systemID string) (<-chan struct{}, func())
}

// handleEvents streams Server-Sent Events to a subscribed agent. Each "wake"
// event tells the agent to reconcile its desired services immediately (push),
// turning the poll loop into a fallback. The agent still fetches its service set
// over the authenticated API, so a spurious wake is harmless.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if s.events == nil {
		writeError(w, http.StatusNotImplemented, "push is not enabled on this server")
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	// SSE connections are long-lived; clear the server's write deadline for
	// this response so the WriteTimeout doesn't tear it down.
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	id := agentFrom(r.Context())
	ch, unsub := s.events.Subscribe(id.SystemID)
	defer unsub()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	flusher.Flush()

	// Keepalive comments hold the connection open through idle periods/proxies.
	keepalive := time.NewTicker(25 * time.Second)
	defer keepalive.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			fmt.Fprint(w, "event: wake\ndata: {}\n\n")
			flusher.Flush()
		case <-keepalive.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
