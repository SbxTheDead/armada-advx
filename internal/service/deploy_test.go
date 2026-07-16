package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/store"
)

// deployFleet builds a fleet with two enrolled devices in different regions.
func deployFleet(t *testing.T) (*service.Fleet, []*domain.System) {
	t.Helper()
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)

	a := joinOne(t, f, service.NewJoinTokenInput{Region: "eu"},
		domain.DeviceFacts{MachineID: "m-a", Hostname: "a", FQDN: "a.ex"})
	b := joinOne(t, f, service.NewJoinTokenInput{Region: "us"},
		domain.DeviceFacts{MachineID: "m-b", Hostname: "b", FQDN: "b.ex"})
	return f, []*domain.System{a, b}
}

func TestDeploy_FansOutOneServicePerMatchingDevice(t *testing.T) {
	f, systems := deployFleet(t)
	ctx := context.Background()

	dep, err := f.Deploy(ctx, "ftp", domain.RuntimeNative, []string{"--port", "21"},
		store.SystemFilter{Region: "eu"})
	if err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if dep.Total != 1 {
		t.Fatalf("targeted %d devices, want 1 (region filter)", dep.Total)
	}
	if !dep.Active() {
		t.Error("a fresh deployment must be active")
	}

	_, svcs, err := f.DeploymentStatus(ctx, dep.ID)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if len(svcs) != 1 {
		t.Fatalf("created %d services, want 1", len(svcs))
	}
	svc := svcs[0]
	if svc.SystemID != systems[0].ID {
		t.Errorf("service bound to %s, want the eu device %s", svc.SystemID, systems[0].ID)
	}
	// Desired state, not a queued job: it starts pending-but-wanted.
	if !svc.Desired || svc.State != domain.ServicePending {
		t.Errorf("new service = {desired:%v state:%s}, want {true pending}", svc.Desired, svc.State)
	}
	if len(svc.Args) != 2 || svc.Args[0] != "--port" {
		t.Errorf("args not carried to the service: %v", svc.Args)
	}
}

// The agent's read of desired state must be a pure read: asking twice returns
// the same set, because nothing is claimed.
func TestServicesForAgent_IsRepeatable(t *testing.T) {
	f, systems := deployFleet(t)
	ctx := context.Background()

	if _, err := f.Deploy(ctx, "ftp", domain.RuntimeNative, nil, store.SystemFilter{}); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	first, err := f.ServicesForAgent(ctx, systems[0].ID)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	second, err := f.ServicesForAgent(ctx, systems[0].ID)
	if err != nil {
		t.Fatalf("second read: %v", err)
	}
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("reads returned %d then %d services, want 1 each (a read must not consume)", len(first), len(second))
	}
}

func TestReportServiceStatus_RecordsObservationWithoutChangingIntent(t *testing.T) {
	f, systems := deployFleet(t)
	ctx := context.Background()

	dep, _ := f.Deploy(ctx, "ftp", domain.RuntimeNative, nil, store.SystemFilter{Region: "eu"})
	_, svcs, _ := f.DeploymentStatus(ctx, dep.ID)
	svc := svcs[0]

	started := time.Unix(1_700_000_100, 0).UTC()
	err := f.ReportServiceStatus(ctx, systems[0].ID, svc.ID, service.ServiceStatus{
		State: domain.ServiceRunning, PID: 4242, Restarts: 2, Output: "listening", StartedAt: &started,
	})
	if err != nil {
		t.Fatalf("report: %v", err)
	}

	_, svcs, _ = f.DeploymentStatus(ctx, dep.ID)
	got := svcs[0]
	if got.State != domain.ServiceRunning || got.PID != 4242 || got.Restarts != 2 {
		t.Errorf("observation not recorded: %+v", got)
	}
	if got.OutputTail != "listening" {
		t.Errorf("output tail = %q, want %q", got.OutputTail, "listening")
	}
	if got.ReportedAt == nil {
		t.Error("report did not stamp ReportedAt")
	}
	// The agent reports observation; it must never flip the operator's intent.
	if !got.Desired {
		t.Error("a status report cleared Desired; only the operator may do that")
	}
}

// An agent must not be able to report on another device's service.
func TestReportServiceStatus_RejectsForeignService(t *testing.T) {
	f, systems := deployFleet(t)
	ctx := context.Background()

	dep, _ := f.Deploy(ctx, "ftp", domain.RuntimeNative, nil, store.SystemFilter{Region: "eu"})
	_, svcs, _ := f.DeploymentStatus(ctx, dep.ID)

	// systems[1] is the us device; the service belongs to the eu device.
	err := f.ReportServiceStatus(ctx, systems[1].ID, svcs[0].ID, service.ServiceStatus{
		State: domain.ServiceRunning,
	})
	if err == nil {
		t.Fatal("an agent reported status for another device's service")
	}
}

func TestReportServiceStatus_RejectsUnknownState(t *testing.T) {
	f, systems := deployFleet(t)
	ctx := context.Background()

	dep, _ := f.Deploy(ctx, "ftp", domain.RuntimeNative, nil, store.SystemFilter{Region: "eu"})
	_, svcs, _ := f.DeploymentStatus(ctx, dep.ID)

	err := f.ReportServiceStatus(ctx, systems[0].ID, svcs[0].ID, service.ServiceStatus{State: "sprinting"})
	if err == nil {
		t.Fatal("accepted an unknown service state")
	}
}

// Removing a deployment withdraws intent: the services flip to un-desired so
// their agents stop the processes.
func TestRemoveDeployment_WithdrawsDesiredState(t *testing.T) {
	f, systems := deployFleet(t)
	ctx := context.Background()

	dep, _ := f.Deploy(ctx, "ftp", domain.RuntimeNative, nil, store.SystemFilter{Region: "eu"})

	removed, err := f.RemoveDeployment(ctx, dep.ID)
	if err != nil {
		t.Fatalf("remove: %v", err)
	}
	if removed.Active() {
		t.Error("a removed deployment must not read as active")
	}

	svcs, err := f.ServicesForAgent(ctx, systems[0].ID)
	if err != nil {
		t.Fatalf("agent read: %v", err)
	}
	// Still listed (the agent must be told to stop it), but no longer desired.
	if len(svcs) != 1 {
		t.Fatalf("agent sees %d services, want 1 (it must learn to stop it)", len(svcs))
	}
	if svcs[0].Desired {
		t.Error("service still desired after its deployment was removed")
	}

	// Once the agent confirms it stopped, there is nothing left to act on.
	if err := f.ReportServiceStatus(ctx, systems[0].ID, svcs[0].ID, service.ServiceStatus{
		State: domain.ServiceStopped,
	}); err != nil {
		t.Fatalf("report stopped: %v", err)
	}
	svcs, _ = f.ServicesForAgent(ctx, systems[0].ID)
	if len(svcs) != 0 {
		t.Errorf("agent still sees %d services after confirming stopped, want 0", len(svcs))
	}
}

func TestRemoveDeployment_IsIdempotent(t *testing.T) {
	f, _ := deployFleet(t)
	ctx := context.Background()

	dep, _ := f.Deploy(ctx, "ftp", domain.RuntimeNative, nil, store.SystemFilter{})
	first, err := f.RemoveDeployment(ctx, dep.ID)
	if err != nil {
		t.Fatalf("first remove: %v", err)
	}
	second, err := f.RemoveDeployment(ctx, dep.ID)
	if err != nil {
		t.Fatalf("second remove: %v", err)
	}
	if !first.RemovedAt.Equal(*second.RemovedAt) {
		t.Error("re-removing moved the removal timestamp")
	}
}

func TestDeploy_RequiresModuleAndTargets(t *testing.T) {
	f, _ := deployFleet(t)
	ctx := context.Background()

	if _, err := f.Deploy(ctx, "  ", domain.RuntimeNative, nil, store.SystemFilter{}); err == nil {
		t.Error("accepted an empty module name")
	}
	if _, err := f.Deploy(ctx, "ftp", domain.RuntimeNative, nil,
		store.SystemFilter{Region: "antarctica"}); err == nil {
		t.Error("accepted a selector matching no devices")
	}
}

func TestSummarizeDeployment_CountsByState(t *testing.T) {
	got := domain.SummarizeDeployment([]*domain.Service{
		{State: domain.ServiceRunning},
		{State: domain.ServiceRunning},
		{State: domain.ServiceCrashed},
		{State: domain.ServiceStopped},
		{State: domain.ServicePending},
	})
	want := domain.DeploymentSummary{Total: 5, Running: 2, Crashed: 1, Stopped: 1, Pending: 1}
	if got != want {
		t.Errorf("summary = %+v, want %+v", got, want)
	}
}
