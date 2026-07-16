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

// A device with no join key enrolls and lands active in the default tenant.
func TestJoinOpen_EnrollsWithoutKey(t *testing.T) {
	f := openFleet(t)
	res, err := f.JoinOpen(context.Background(), "default", domain.DeviceFacts{
		MachineID: "m-1", Hostname: "iot-1", OS: "linux", Arch: "arm64",
	})
	if err != nil {
		t.Fatalf("JoinOpen: %v", err)
	}
	if res.APIKey == "" {
		t.Error("no API key issued to the open-enrolled device")
	}
	if res.System.TenantID != "default" {
		t.Errorf("tenant = %q, want default", res.System.TenantID)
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

// Re-enrolling the same machine dedupes to one system, exactly like a keyed join.
func TestJoinOpen_DedupesByMachineID(t *testing.T) {
	f := openFleet(t)
	facts := domain.DeviceFacts{MachineID: "m-dup", Hostname: "iot", OS: "linux", Arch: "amd64"}
	first, err := f.JoinOpen(context.Background(), "default", facts)
	if err != nil {
		t.Fatalf("first JoinOpen: %v", err)
	}
	second, err := f.JoinOpen(context.Background(), "default", facts)
	if err != nil {
		t.Fatalf("second JoinOpen: %v", err)
	}
	if first.System.ID != second.System.ID {
		t.Errorf("same machine produced two systems (%s, %s)", first.System.ID, second.System.ID)
	}
}

func TestJoinOpen_RequiresTenant(t *testing.T) {
	f := openFleet(t)
	if _, err := f.JoinOpen(context.Background(), "", domain.DeviceFacts{MachineID: "m"}); err == nil {
		t.Fatal("JoinOpen accepted an empty tenant")
	}
}
