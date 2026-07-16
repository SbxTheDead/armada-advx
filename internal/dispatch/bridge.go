// Package dispatch routes service-wake notifications between control-plane
// nodes.
//
// A "wake" carries no payload beyond the addressed system: it means "your
// desired services changed, reconcile now". The service set itself is still
// fetched over the authenticated API, so a duplicated or spurious wake is
// harmless — the agent re-reads the same desired state. That idempotence is what
// lets this layer stay simple.
//
// Single node: internal/eventbus delivers wakes in-process and this package is
// not needed. Multiple nodes: an agent holds its push connection to exactly one
// node, but the deployment that targets it may be created on any node. A broker
// (NATS) fans each wake to every node, and whichever one holds that agent's
// connection delivers it locally.
//
//	operator -> node A  (creates deployment, publishes wake)
//	                |
//	              NATS
//	           /        \
//	      node A        node B  (holds the agent's SSE stream -> delivers)
//
// Broker support is compiled in with -tags nats, so the default build keeps the
// project's zero-dependency, standard-library-only promise and a fleet that
// does not need multi-node dispatch pays nothing for it.
package dispatch

import (
	"errors"
	"log/slog"
)

// Local is the in-process hub that actually wakes connected agents; it is
// satisfied by *eventbus.Hub.
type Local interface {
	NotifyServices(systemID string)
}

// Broker is a cross-node wake transport.
type Broker interface {
	// Publish fans a wake out to every control-plane node, including this one.
	Publish(systemID string) error
	// Close releases the broker connection.
	Close() error
}

// wake is the published message. The system travels in the payload rather than
// in the subject, keeping the subject a fixed, known-safe token.
type wake struct {
	SystemID string `json:"system_id"`
}

// newBroker is installed by the broker build (-tags nats). It stays nil in the
// default build, which is how Connect reports that support is absent.
var newBroker func(url, prefix string, deliver func(systemID string), log *slog.Logger) (Broker, error)

// ErrBrokerUnavailable is returned when a broker is configured but this binary
// was built without broker support.
var ErrBrokerUnavailable = errors.New("dispatch: binary built without broker support; rebuild with -tags nats (see make server-nats)")

// Bridge is a service.Notifier that publishes wakes to a broker and delivers
// broker-received wakes to the local hub.
type Bridge struct {
	local  Local
	broker Broker
	log    *slog.Logger
}

// Connect dials the broker and subscribes it to deliver into local. The
// returned Bridge is the Notifier to hand the service layer.
func Connect(url, prefix string, local Local, log *slog.Logger) (*Bridge, error) {
	if newBroker == nil {
		return nil, ErrBrokerUnavailable
	}
	if local == nil {
		return nil, errors.New("dispatch: local hub is required")
	}
	if log == nil {
		log = slog.Default()
	}
	if prefix == "" {
		prefix = "armada"
	}
	b := &Bridge{local: local, log: log}
	broker, err := newBroker(url, prefix, local.NotifyServices, log)
	if err != nil {
		return nil, err
	}
	b.broker = broker
	return b, nil
}

// NotifyServices publishes the wake to every node. This node's own subscription
// delivers it locally, so there is no separate local call on the happy path.
//
// If publishing fails the wake is delivered locally anyway: a broker outage
// must not stop an agent connected to *this* node from reconciling. The agent's
// poll ticker remains the backstop for every other node.
func (b *Bridge) NotifyServices(systemID string) {
	if err := b.broker.Publish(systemID); err != nil {
		b.log.Warn("broker publish failed; delivering wake locally only",
			"system_id", systemID, "err", err)
		b.local.NotifyServices(systemID)
	}
}

// Close releases the broker connection.
func (b *Bridge) Close() error {
	if b.broker == nil {
		return nil
	}
	return b.broker.Close()
}
