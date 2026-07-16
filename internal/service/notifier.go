package service

// Notifier is the push seam: the service calls NotifyServices when a device's
// desired service set changes, so its agent can reconcile immediately rather
// than waiting for the next poll. The default in-process implementation is
// internal/eventbus.Hub; an external broker (NATS/Kafka) satisfies the same
// interface for multi-node scale.
type Notifier interface {
	NotifyServices(systemID string)
}

// nopNotifier is used when no notifier is configured (poll-only mode).
type nopNotifier struct{}

func (nopNotifier) NotifyServices(string) {}
