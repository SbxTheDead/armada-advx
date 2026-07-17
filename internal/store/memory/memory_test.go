package memory

import (
	"context"
	"testing"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/store"
)

// TestSystemCreate_EmptyFQDNDoesNotCollide is a regression test for the bug
// where the second device that reported no FQDN was rejected with
// ErrAlreadyExists. An empty FQDN is "unknown", not an identity, so many
// devices (notably Windows hosts enrolling via the installer) legitimately
// share it and must all be able to enroll.
func TestSystemCreate_EmptyFQDNDoesNotCollide(t *testing.T) {
	ctx := context.Background()
	db := New()

	for _, id := range []string{"sys-a", "sys-b", "sys-c"} {
		if err := db.Systems.Create(ctx, &domain.System{
			ID:        id,
			MachineID: "machine-" + id, // distinct real identities
			// FQDN deliberately left empty, as a Windows installer join reports.
			Lifecycle: domain.LifecycleEnrolled,
		}); err != nil {
			t.Fatalf("create system %s with empty FQDN: %v", id, err)
		}
	}

	got, err := db.Systems.List(ctx, store.SystemFilter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("want 3 enrolled systems, got %d", len(got))
	}
}

// TestSystemCreate_SameFQDNDistinctMachines confirms that two distinct machines
// (different machine ids) that happen to report the SAME FQDN both persist as
// separate systems. A hostname is not a unique identity — cloned templates and
// NAT'd hosts routinely share one — so Create must not reject on it. Real
// per-machine dedupe is the enrollment layer's job, keyed on the machine id.
func TestSystemCreate_SameFQDNDistinctMachines(t *testing.T) {
	ctx := context.Background()
	db := New()

	if err := db.Systems.Create(ctx, &domain.System{
		ID: "sys-1", FQDN: "host.example.com", MachineID: "m1",
	}); err != nil {
		t.Fatalf("first create: %v", err)
	}
	if err := db.Systems.Create(ctx, &domain.System{
		ID: "sys-2", FQDN: "host.example.com", MachineID: "m2",
	}); err != nil {
		t.Fatalf("second create with shared FQDN: %v", err)
	}
	got, err := db.Systems.List(ctx, store.SystemFilter{})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 systems for 2 distinct machines, got %d", len(got))
	}
}
