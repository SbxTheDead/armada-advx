package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/service"
)

// openFleet builds a fleet with a fixed clock for the open-enrollment tests.
func openFleet(t *testing.T) *service.Fleet {
	t.Helper()
	f, _ := newFleet(t, &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()})
	return f
}

// A device with no join key enrolls and lands active.
func TestJoinOpen_EnrollsWithoutKey(t *testing.T) {
	f := openFleet(t)
	res, err := f.JoinOpen(context.Background(), domain.DeviceFacts{
		MachineID: "m-1", Hostname: "iot-1", OS: "linux", Arch: "arm64",
	})
	if err != nil {
		t.Fatalf("JoinOpen: %v", err)
	}
	if res.APIKey == "" {
		t.Error("no API key issued to the open-enrolled device")
	}
	if res.System.Lifecycle != domain.LifecycleEnrolled {
		t.Errorf("lifecycle = %q, want enrolled (auto-approval)", res.System.Lifecycle)
	}
	// The issued key must actually authenticate.
	id, err := f.AuthenticateAgent(context.Background(), res.APIKey)
	if err != nil {
		t.Fatalf("issued key does not authenticate: %v", err)
	}
	if id.SystemID != res.System.ID {
		t.Errorf("key resolved to %q, want %q", id.SystemID, res.System.ID)
	}
}

// Two DISTINCT machines that share a hostname (and thus FQDN) must enroll as two
// separate systems. Regression test: findDeviceSystem used to fall back to FQDN
// even when a machine id was present, so the second host was silently collapsed
// into the first's system instead of getting its own.
func TestJoinOpen_DistinctMachinesSameHostname(t *testing.T) {
	f := openFleet(t)
	a, err := f.JoinOpen(context.Background(), domain.DeviceFacts{
		MachineID: "m-a", Hostname: "localhost", FQDN: "localhost", OS: "linux", Arch: "amd64",
	})
	if err != nil {
		t.Fatalf("first JoinOpen: %v", err)
	}
	b, err := f.JoinOpen(context.Background(), domain.DeviceFacts{
		MachineID: "m-b", Hostname: "localhost", FQDN: "localhost", OS: "linux", Arch: "amd64",
	})
	if err != nil {
		t.Fatalf("second JoinOpen (same hostname, different machine): %v", err)
	}
	if a.System.ID == b.System.ID {
		t.Fatalf("two distinct machines collapsed into one system %q", a.System.ID)
	}
	// And each credential must resolve to its own system.
	if id, err := f.AuthenticateAgent(context.Background(), b.APIKey); err != nil || id.SystemID != b.System.ID {
		t.Fatalf("second machine's key did not resolve to its own system: %v", err)
	}
}

// Re-enrolling the same machine dedupes to one system, exactly like a keyed join.
func TestJoinOpen_DedupesByMachineID(t *testing.T) {
	f := openFleet(t)
	facts := domain.DeviceFacts{MachineID: "m-dup", Hostname: "iot", OS: "linux", Arch: "amd64"}
	first, err := f.JoinOpen(context.Background(), facts)
	if err != nil {
		t.Fatalf("first JoinOpen: %v", err)
	}
	second, err := f.JoinOpen(context.Background(), facts)
	if err != nil {
		t.Fatalf("second JoinOpen: %v", err)
	}
	if first.System.ID != second.System.ID {
		t.Errorf("same machine produced two systems (%s, %s)", first.System.ID, second.System.ID)
	}
}
