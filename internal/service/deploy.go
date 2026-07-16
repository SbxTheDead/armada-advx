package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/store"
)

// Deploy declares desired state: module must run continuously on every enrolled
// device matching filter. It creates one Service per matched device and wakes
// those devices so their agents start supervising immediately.
//
// This is not a job: nothing here waits for or records a completion. The agents
// keep the module alive and report what they observe via ReportServiceStatus.
func (f *Fleet) Deploy(ctx context.Context, module string, runtime domain.Runtime, args []string, filter store.SystemFilter) (*domain.Deployment, error) {
	if strings.TrimSpace(module) == "" {
		return nil, fmt.Errorf("%w: module is required", domain.ErrValidation)
	}
	systems, err := f.systems.List(ctx, filter)
	if err != nil {
		return nil, err
	}
	// Only deploy to enrolled (active) devices.
	targets := systems[:0]
	for _, s := range systems {
		if s.Lifecycle == domain.LifecycleEnrolled {
			targets = append(targets, s)
		}
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("%w: no enrolled devices match the target", domain.ErrValidation)
	}

	now := f.now().UTC()
	dep := &domain.Deployment{
		ID:        f.id(),
		Module:    module,
		Runtime:   runtime,
		Args:      args,
		Selector:  describeFilter(filter, len(targets)),
		Total:     len(targets),
		CreatedAt: now,
	}
	if err := f.deploys.CreateDeployment(ctx, dep); err != nil {
		return nil, err
	}
	for _, s := range targets {
		svc := &domain.Service{
			ID:           f.id(),
			DeploymentID: dep.ID,
			SystemID:     s.ID,
			Module:       module,
			Runtime:      runtime,
			Args:         args,
			Desired:      true,
			State:        domain.ServicePending,
			CreatedAt:    now,
		}
		if err := f.deploys.CreateService(ctx, svc); err != nil {
			return nil, err
		}
		// Wake the device to pick it up now (push); harmless if it's offline —
		// the desired state waits and is read on its next poll/reconnect.
		f.notifier.NotifyServices(s.ID)
	}
	return dep, nil
}

// DeploymentStatus returns a deployment and its per-device services.
func (f *Fleet) DeploymentStatus(ctx context.Context, id string) (*domain.Deployment, []*domain.Service, error) {
	dep, err := f.deploys.GetDeployment(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	svcs, err := f.deploys.ListServicesByDeployment(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return dep, svcs, nil
}

// ListDeployments returns the fleet's deployments, newest first.
func (f *Fleet) ListDeployments(ctx context.Context) ([]*domain.Deployment, error) {
	return f.deploys.ListDeployments(ctx)
}

// ServicesForAgent is the agent's read of its desired state: everything this
// device should be running, plus anything it must wind down. It is a pure read —
// no claiming, no mutation — because a service is standing intent, not a work
// item that can be handed out once.
func (f *Fleet) ServicesForAgent(ctx context.Context, systemID string) ([]*domain.Service, error) {
	return f.deploys.ListForSystem(ctx, systemID)
}

// ServiceStatus is one device's observation of a supervised module process.
type ServiceStatus struct {
	State        domain.ServiceState
	PID          int
	Restarts     int
	LastExitCode int
	Output       string
	Error        string
	// StartedAt is when the current process started; nil when not running.
	StartedAt *time.Time
}

// ReportServiceStatus records an agent's observation of one of its services.
// The agent owns the reported state; the control plane owns Desired and never
// lets a report flip it.
func (f *Fleet) ReportServiceStatus(ctx context.Context, systemID, serviceID string, st ServiceStatus) error {
	svc, err := f.deploys.GetService(ctx, serviceID)
	if err != nil {
		return err
	}
	// An agent may only report on its own device's services.
	if svc.SystemID != systemID {
		return domain.ErrNotFound
	}
	switch st.State {
	case domain.ServicePending, domain.ServiceRunning, domain.ServiceCrashed, domain.ServiceStopped:
	default:
		return fmt.Errorf("%w: unknown service state %q", domain.ErrValidation, st.State)
	}

	now := f.now().UTC()
	svc.State = st.State
	svc.PID = st.PID
	svc.Restarts = st.Restarts
	svc.LastExitCode = st.LastExitCode
	svc.OutputTail = truncate(st.Output, 64*1024)
	svc.Error = st.Error
	svc.StartedAt = st.StartedAt
	svc.ReportedAt = &now
	return f.deploys.UpdateService(ctx, svc)
}

// GetServiceForAgent fetches a service and verifies it belongs to the calling
// agent's device, so an agent cannot read another device's service.
func (f *Fleet) GetServiceForAgent(ctx context.Context, systemID, serviceID string) (*domain.Service, error) {
	svc, err := f.deploys.GetService(ctx, serviceID)
	if err != nil {
		return nil, err
	}
	if svc.SystemID != systemID {
		return nil, domain.ErrNotFound
	}
	return svc, nil
}

// RemoveDeployment withdraws desired state: the deployment is marked removed and
// each of its services is flipped to un-desired, which tells the agents to stop
// the processes. The agents confirm by reporting the service stopped.
func (f *Fleet) RemoveDeployment(ctx context.Context, id string) (*domain.Deployment, error) {
	dep, err := f.deploys.GetDeployment(ctx, id)
	if err != nil {
		return nil, err
	}
	now := f.now().UTC()
	if dep.RemovedAt == nil {
		dep.RemovedAt = &now
		if err := f.deploys.UpdateDeployment(ctx, dep); err != nil {
			return nil, err
		}
	}
	svcs, err := f.deploys.ListServicesByDeployment(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, svc := range svcs {
		if !svc.Desired {
			continue
		}
		svc.Desired = false
		if err := f.deploys.UpdateService(ctx, svc); err != nil {
			return nil, err
		}
		// Wake the device so it tears the process down now rather than at its
		// next poll.
		f.notifier.NotifyServices(svc.SystemID)
	}
	return dep, nil
}

func describeFilter(f store.SystemFilter, n int) string {
	var parts []string
	add := func(k, v string) {
		if v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	add("project", f.Project)
	add("region", f.Region)
	add("environment", f.Environment)
	add("provider", f.Provider)
	add("arch", f.Arch)
	add("os", f.OS)
	add("tag", f.Tag)
	for _, t := range f.Tags {
		add("tag", t)
	}
	scope := "all devices"
	if len(parts) > 0 {
		scope = strings.Join(parts, ",")
	}
	return fmt.Sprintf("%s (%d)", scope, n)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n...[truncated]"
}
