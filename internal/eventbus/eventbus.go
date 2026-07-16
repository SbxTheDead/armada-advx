// Package eventbus is an in-process publish/subscribe hub used to push work to
// agents the instant it is created, instead of waiting for the next poll.
//
// It is the default, zero-dependency Notifier for a single control-plane node.
// For a multi-node deployment at large scale, the same Notifier interface is
// satisfied by an external broker (e.g. NATS) whose subjects are keyed the same
// way (tenant/system); swapping this hub for that adapter is transparent to the
// service layer.
package eventbus

import "sync"

// Hub fans "wake" signals out to per-system subscribers. A signal carries no
// payload: it just tells a subscribed agent "you have work, claim it now". The
// task itself is still fetched over the authenticated task API, so a spurious or
// duplicated wake is harmless (the agent simply finds nothing to claim).
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[int]chan struct{} // key -> subscriberID -> channel
	next int
}

// New returns an empty Hub.
func New() *Hub {
	return &Hub{subs: make(map[string]map[int]chan struct{})}
}

func key(tenantID, systemID string) string { return tenantID + "/" + systemID }

// NotifyTask wakes every agent subscribed for the given system. It never blocks:
// a subscriber whose buffer is full already has a pending wake, which is
// sufficient.
func (h *Hub) NotifyTask(tenantID, systemID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs[key(tenantID, systemID)] {
		select {
		case ch <- struct{}{}:
		default: // a wake is already queued for this subscriber
		}
	}
}

// Subscribe registers interest in a system's wakes and returns a receive channel
// plus an unsubscribe function that must be called when done.
func (h *Hub) Subscribe(tenantID, systemID string) (<-chan struct{}, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()

	k := key(tenantID, systemID)
	if h.subs[k] == nil {
		h.subs[k] = make(map[int]chan struct{})
	}
	id := h.next
	h.next++
	ch := make(chan struct{}, 1)
	h.subs[k][id] = ch

	unsub := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if m := h.subs[k]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(h.subs, k)
			}
		}
	}
	return ch, unsub
}
