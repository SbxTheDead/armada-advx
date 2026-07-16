package service_test

import (
	"context"
	"testing"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/store"
)

func specFor(module string, args []string, f store.SystemFilter) service.AutoSpec {
	return service.AutoSpec{
		Module:  module,
		Runtime: domain.RuntimePython,
		Args:    args,
		Filter:  f,
		Key:     service.SpecKey(module, args, f),
	}
}

// activeDeploys returns the non-removed deployments.
func activeDeploys(t *testing.T, f *service.Fleet) []*domain.Deployment {
	t.Helper()
	all, err := f.ListDeployments(context.Background())
	if err != nil {
		t.Fatalf("list deployments: %v", err)
	}
	var out []*domain.Deployment
	for _, d := range all {
		if d.Active() {
			out = append(out, d)
		}
	}
	return out
}

func TestReconcile_CreatesAndIsIdempotent(t *testing.T) {
	f, systems := deployFleet(t) // two enrolled devices
	ctx := context.Background()
	specs := []service.AutoSpec{specFor("http_status", []string{"--url", "x"}, store.SystemFilter{})}

	if err := f.ReconcileAutoDeploys(ctx, specs); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	deps := activeDeploys(t, f)
	if len(deps) != 1 {
		t.Fatalf("want 1 deployment, got %d", len(deps))
	}
	if !deps[0].Auto || deps[0].Total != len(systems) {
		t.Fatalf("deployment auto=%v total=%d, want auto total=%d", deps[0].Auto, deps[0].Total, len(systems))
	}
	_, svcs, _ := f.DeploymentStatus(ctx, deps[0].ID)
	if len(svcs) != len(systems) {
		t.Fatalf("want %d services, got %d", len(systems), len(svcs))
	}

	// Running it again must not create a second deployment or duplicate services.
	if err := f.ReconcileAutoDeploys(ctx, specs); err != nil {
		t.Fatalf("reconcile 2: %v", err)
	}
	if got := len(activeDeploys(t, f)); got != 1 {
		t.Fatalf("idempotency broken: %d deployments after second reconcile", got)
	}
	_, svcs2, _ := f.DeploymentStatus(ctx, deps[0].ID)
	if len(svcs2) != len(systems) {
		t.Fatalf("idempotency broken: %d services, want %d", len(svcs2), len(systems))
	}
}

func TestReconcile_WithdrawsWhenModuleLeavesManifest(t *testing.T) {
	f, _ := deployFleet(t)
	ctx := context.Background()
	specs := []service.AutoSpec{specFor("http_status", nil, store.SystemFilter{})}
	if err := f.ReconcileAutoDeploys(ctx, specs); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	dep := activeDeploys(t, f)[0]

	// Empty manifest -> the auto deployment is withdrawn and services un-desired.
	if err := f.ReconcileAutoDeploys(ctx, nil); err != nil {
		t.Fatalf("reconcile empty: %v", err)
	}
	if got := len(activeDeploys(t, f)); got != 0 {
		t.Fatalf("want 0 active deployments after withdrawal, got %d", got)
	}
	_, svcs, _ := f.DeploymentStatus(ctx, dep.ID)
	for _, s := range svcs {
		if s.Desired {
			t.Fatalf("service %s still desired after withdrawal", s.ID)
		}
	}
}

func TestReconcile_ReplacesOnSpecChange(t *testing.T) {
	f, _ := deployFleet(t)
	ctx := context.Background()
	if err := f.ReconcileAutoDeploys(ctx, []service.AutoSpec{specFor("http_status", []string{"--url", "a"}, store.SystemFilter{})}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	first := activeDeploys(t, f)[0]

	// Changed args -> old deployment withdrawn, a new one created in its place.
	if err := f.ReconcileAutoDeploys(ctx, []service.AutoSpec{specFor("http_status", []string{"--url", "b"}, store.SystemFilter{})}); err != nil {
		t.Fatalf("reconcile change: %v", err)
	}
	active := activeDeploys(t, f)
	if len(active) != 1 {
		t.Fatalf("want 1 active deployment, got %d", len(active))
	}
	if active[0].ID == first.ID {
		t.Fatal("spec change should replace the deployment, but ID is unchanged")
	}
	if len(active[0].Args) != 2 || active[0].Args[1] != "b" {
		t.Fatalf("new deployment args = %v, want [--url b]", active[0].Args)
	}
}

func TestReconcile_PicksUpNewlyEnrolledDevice(t *testing.T) {
	f, systems := deployFleet(t)
	ctx := context.Background()
	specs := []service.AutoSpec{specFor("http_status", nil, store.SystemFilter{})}
	if err := f.ReconcileAutoDeploys(ctx, specs); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	dep := activeDeploys(t, f)[0]

	// A device enrolls later; the next reconcile must give it a service too.
	joinOne(t, f, service.NewJoinTokenInput{Region: "ap"},
		domain.DeviceFacts{MachineID: "m-c", Hostname: "c", FQDN: "c.ex"})
	if err := f.ReconcileAutoDeploys(ctx, specs); err != nil {
		t.Fatalf("reconcile 2: %v", err)
	}
	_, svcs, _ := f.DeploymentStatus(ctx, dep.ID)
	if len(svcs) != len(systems)+1 {
		t.Fatalf("new device not picked up: %d services, want %d", len(svcs), len(systems)+1)
	}
}
