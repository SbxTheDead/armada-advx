package daemon

import (
	"encoding/json"
	"net/http"
	"sync"
)

// BMO is the daemon's bridge to its body: the little Tuya T5AI board on the
// LAN that carries the face, mics, and speaker. The board polls /v1/bmo/next
// every few seconds and acts on whatever the brain queued for it — change the
// face, show a line of text. The queue lives in memory: BMO is an appliance,
// the daemon is the one that remembers.
type bmoCommand struct {
	ID     int64  `json:"id"`
	Action string `json:"action"`
	Arg    string `json:"arg"`
}

type bmoQueue struct {
	mu   sync.Mutex
	seq  int64
	cmds []bmoCommand
}

// bmoMaxQueued bounds the backlog. If nobody is listening, stale commands are
// not worth keeping — the board should show what matters now.
const bmoMaxQueued = 16

func (q *bmoQueue) push(action, arg string) bmoCommand {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.seq++
	c := bmoCommand{ID: q.seq, Action: action, Arg: arg}
	if len(q.cmds) >= bmoMaxQueued {
		q.cmds = q.cmds[1:]
	}
	q.cmds = append(q.cmds, c)
	return c
}

func (q *bmoQueue) pop() (bmoCommand, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.cmds) == 0 {
		return bmoCommand{}, false
	}
	c := q.cmds[0]
	q.cmds = q.cmds[1:]
	return c, true
}

// handleBmoSend queues a command for the board: `armada bmo face happy`,
// `armada bmo say "good morning"`, `armada bmo open trader`.
func (a *API) handleBmoSend(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		Arg    string `json:"arg"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Action == "" {
		writeErr(w, http.StatusBadRequest, "an action is required (face|say)")
		return
	}
	writeJSON(w, http.StatusCreated, a.bmo.push(req.Action, req.Arg))
}

// handleBmoNext is the board's side of the bridge: it polls, the daemon pops
// the oldest queued command. 204 means "nothing for you right now".
func (a *API) handleBmoNext(w http.ResponseWriter, _ *http.Request) {
	c, ok := a.bmo.pop()
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, c)
}
