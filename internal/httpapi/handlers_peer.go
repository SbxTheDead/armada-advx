package httpapi

import "net/http"

// --- Agent: peer relay brokering ---
//
// An agent that runs a peer relay advertises its address here; other agents ask
// for a vetted list of such addresses to use as a fallback path to the control
// plane. The control plane is the only source of peers — agents never discover
// each other — which keeps the peer topology under operator authority.

type advertisePeerRequest struct {
	// Addr is the address other agents dial to reach this device's peer relay.
	// Empty withdraws a previously advertised relay.
	Addr string `json:"addr"`
}

func (s *Server) handleAdvertisePeer(w http.ResponseWriter, r *http.Request) {
	id := agentFrom(r.Context())
	var req advertisePeerRequest
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if err := s.fleet.SetPeerAddr(r.Context(), id.SystemID, req.Addr); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "recorded"})
}

func (s *Server) handleListPeers(w http.ResponseWriter, r *http.Request) {
	id := agentFrom(r.Context())
	peers, err := s.fleet.ListPeers(r.Context(), id.SystemID, 8)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"peers": peers})
}
