package dispatch

import (
	"errors"
	"io"
	"log/slog"
	"testing"
)

// fakeLocal records wakes delivered to the in-process hub.
type fakeLocal struct{ got []wake }

func (f *fakeLocal) NotifyTask(tenantID, systemID string) {
	f.got = append(f.got, wake{TenantID: tenantID, SystemID: systemID})
}

// fakeBroker captures published wakes and can be made to fail.
type fakeBroker struct {
	published []wake
	err       error
	closed    bool
}

func (b *fakeBroker) Publish(tenantID, systemID string) error {
	if b.err != nil {
		return b.err
	}
	b.published = append(b.published, wake{TenantID: tenantID, SystemID: systemID})
	return nil
}

func (b *fakeBroker) Close() error {
	b.closed = true
	return nil
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// On the happy path the wake goes to the broker only: this node's own
// subscription is what delivers it locally, so publishing *and* calling the hub
// directly would double-deliver.
func TestNotifyTaskPublishesToBroker(t *testing.T) {
	local, broker := &fakeLocal{}, &fakeBroker{}
	b := &Bridge{local: local, broker: broker, log: quietLogger()}

	b.NotifyTask("acme", "sys-1")

	if len(broker.published) != 1 {
		t.Fatalf("published %d wakes, want 1", len(broker.published))
	}
	if got := broker.published[0]; got.TenantID != "acme" || got.SystemID != "sys-1" {
		t.Errorf("published %+v, want {acme sys-1}", got)
	}
	if len(local.got) != 0 {
		t.Errorf("delivered locally as well as publishing (%+v); that double-delivers", local.got)
	}
}

// A broker outage must not strand an agent connected to this node.
func TestNotifyTaskFallsBackToLocalOnPublishError(t *testing.T) {
	local := &fakeLocal{}
	broker := &fakeBroker{err: errors.New("broker down")}
	b := &Bridge{local: local, broker: broker, log: quietLogger()}

	b.NotifyTask("acme", "sys-2")

	if len(local.got) != 1 {
		t.Fatalf("local deliveries = %d, want 1 (fallback did not fire)", len(local.got))
	}
	if got := local.got[0]; got.TenantID != "acme" || got.SystemID != "sys-2" {
		t.Errorf("local got %+v, want {acme sys-2}", got)
	}
}

func TestCloseReleasesBroker(t *testing.T) {
	broker := &fakeBroker{}
	b := &Bridge{local: &fakeLocal{}, broker: broker, log: quietLogger()}
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !broker.closed {
		t.Error("Close did not release the broker")
	}
}

func TestCloseWithoutBrokerIsSafe(t *testing.T) {
	b := &Bridge{local: &fakeLocal{}, log: quietLogger()}
	if err := b.Close(); err != nil {
		t.Errorf("Close on a broker-less bridge: %v", err)
	}
}

// Without -tags nats there is no broker implementation registered, and Connect
// must say so plainly rather than silently degrading to poll-only dispatch.
func TestConnectWithoutBrokerSupport(t *testing.T) {
	if newBroker != nil {
		t.Skip("built with broker support (-tags nats)")
	}
	_, err := Connect("nats://localhost:4222", "armada", &fakeLocal{}, quietLogger())
	if !errors.Is(err, ErrBrokerUnavailable) {
		t.Fatalf("Connect error = %v, want ErrBrokerUnavailable", err)
	}
}

func TestConnectRequiresLocalHub(t *testing.T) {
	if newBroker == nil {
		t.Skip("no broker support built in; Connect fails earlier")
	}
	if _, err := Connect("nats://localhost:4222", "armada", nil, quietLogger()); err == nil {
		t.Fatal("Connect accepted a nil local hub")
	}
}
