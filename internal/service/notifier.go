package service

// Notifier is the push seam: the service calls NotifyTask when a task becomes
// available for a system, so agents can be woken to claim it immediately rather
// than waiting for their next poll. The default in-process implementation is
// internal/eventbus.Hub; an external broker (NATS/Kafka) satisfies the same
// interface for multi-node scale.
type Notifier interface {
	NotifyTask(tenantID, systemID string)
}

// nopNotifier is used when no notifier is configured (poll-only mode).
type nopNotifier struct{}

func (nopNotifier) NotifyTask(string, string) {}
