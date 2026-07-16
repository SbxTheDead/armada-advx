// Package eventbus is an in-process publish/subscribe hub used to push desired
// state to agents the instant it changes, instead of waiting for the next poll.
//
// It is the default, zero-dependency Notifier for a single control-plane node.
// For a multi-node deployment at large scale, the same Notifier interface is
// satisfied by an external broker (e.g. NATS) keyed the same way (system);
// swapping this hub for that adapter is transparent to the service layer.
package eventbus

import "sync"

// Hub fans "wake" signals out to per-system subscribers. A signal carries no
// payload: it just tells a subscribed agent "your desired services changed,
// reconcile now". The service set itself is still fetched over the
// authenticated API, so a spurious or duplicated wake is harmless (the agent
// re-reads the same desired state and finds nothing to do).
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[int]chan struct{} // systemID -> subscriberID -> channel
	next int
}

// New returns an empty Hub.
func New() *Hub {
	return &Hub{subs: make(map[string]map[int]chan struct{})}
}

// NotifyServices wakes every agent subscribed for the given system. It never
// blocks: a subscriber whose buffer is full already has a pending wake, which is
// sufficient.
func (h *Hub) NotifyServices(systemID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, ch := range h.subs[systemID] {
		select {
		case ch <- struct{}{}:
		default: // a wake is already queued for this subscriber
		}
	}
}

// Subscribe registers interest in a system's wakes and returns a receive channel
// plus an unsubscribe function that must be called when done.
func (h *Hub) Subscribe(systemID string) (<-chan struct{}, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.subs[systemID] == nil {
		h.subs[systemID] = make(map[int]chan struct{})
	}
	id := h.next
	h.next++
	ch := make(chan struct{}, 1)
	h.subs[systemID][id] = ch

	unsub := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if m := h.subs[systemID]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(h.subs, systemID)
			}
		}
	}
	return ch, unsub
}
