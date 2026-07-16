package service

import (
	"context"
	"strings"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/store"
)

// AutoSpec is one desired auto-deployment: a module that should run continuously
// on every enrolled device matching Filter, with Args. Key is a stable signature
// of the spec so the reconciler can tell when the manifest changed.
type AutoSpec struct {
	Module  string
	Runtime domain.Runtime
	Args    []string
	Filter  store.SystemFilter
	Key     string
}

// SpecKey builds the stable signature for an AutoSpec from its fields.
func SpecKey(module string, args []string, f store.SystemFilter) string {
	return strings.Join(append([]string{module, f.OS, f.Arch}, args...), "\x00")
}

// ReconcileAutoDeploys makes the fleet's auto-deployments match specs: it creates
// a deployment per module, fills in a Service for every newly-enrolled matching
// device, winds down services for devices that no longer match, replaces a
// deployment whose manifest spec changed, and removes auto-deployments whose
// module left the manifest. Manual deployments (Auto == false) are never touched.
//
// It is idempotent: running it on an unchanged manifest and fleet is a no-op, so
// it is safe to call on a timer. This is what makes "drop a module in the folder
// and it runs everywhere, forever" work without an operator ever calling deploy.
func (f *Fleet) ReconcileAutoDeploys(ctx context.Context, specs []AutoSpec) error {
	deps, err := f.deploys.ListDeployments(ctx)
	if err != nil {
		return err
	}
	active := map[string]*domain.Deployment{}
	for _, d := range deps {
		if d.Auto && d.Active() {
			active[d.Module] = d
		}
	}

	desired := make(map[string]AutoSpec, len(specs))
	for _, s := range specs {
		desired[s.Module] = s
	}

	// Withdraw auto-deployments whose module is no longer in the manifest.
	for module, d := range active {
		if _, ok := desired[module]; !ok {
			if _, err := f.RemoveDeployment(ctx, d.ID); err != nil {
				return err
			}
			delete(active, module)
		}
	}

	for _, spec := range specs {
		dep := active[spec.Module]
		// A changed spec (args/selector) is replaced wholesale so agents restart
		// with the new command rather than silently keep the old one.
		if dep != nil && dep.AutoKey != spec.Key {
			if _, err := f.RemoveDeployment(ctx, dep.ID); err != nil {
				return err
			}
			dep = nil
		}
		if err := f.reconcileSpec(ctx, dep, spec); err != nil {
			return err
		}
	}
	return nil
}

// reconcileSpec ensures a single spec's deployment exists and its per-device
// services match the current set of enrolled targets.
func (f *Fleet) reconcileSpec(ctx context.Context, dep *domain.Deployment, spec AutoSpec) error {
	systems, err := f.systems.List(ctx, spec.Filter)
	if err != nil {
		return err
	}
	targets := map[string]bool{}
	for _, s := range systems {
		if s.Lifecycle == domain.LifecycleEnrolled {
			targets[s.ID] = true
		}
	}

	now := f.now().UTC()
	if dep == nil {
		dep = &domain.Deployment{
			ID:        f.id(),
			Module:    spec.Module,
			Runtime:   spec.Runtime,
			Args:      spec.Args,
			Selector:  describeFilter(spec.Filter, len(targets)),
			Total:     len(targets),
			Auto:      true,
			AutoKey:   spec.Key,
			CreatedAt: now,
		}
		if err := f.deploys.CreateDeployment(ctx, dep); err != nil {
			return err
		}
	}

	// Index existing services for this deployment by device.
	svcs, err := f.deploys.ListServicesByDeployment(ctx, dep.ID)
	if err != nil {
		return err
	}
	have := map[string]*domain.Service{}
	for _, s := range svcs {
		have[s.SystemID] = s
	}

	// Add a desired service for every target that lacks one (new devices), or
	// re-desire one that was previously wound down but now matches again.
	for id := range targets {
		s := have[id]
		switch {
		case s == nil:
			svc := &domain.Service{
				ID:           f.id(),
				DeploymentID: dep.ID,
				SystemID:     id,
				Module:       spec.Module,
				Runtime:      spec.Runtime,
				Args:         spec.Args,
				Desired:      true,
				State:        domain.ServicePending,
				CreatedAt:    now,
			}
			if err := f.deploys.CreateService(ctx, svc); err != nil {
				return err
			}
			f.notifier.NotifyServices(id)
		case !s.Desired:
			s.Desired = true
			if err := f.deploys.UpdateService(ctx, s); err != nil {
				return err
			}
			f.notifier.NotifyServices(id)
		}
	}

	// Wind down services for devices that no longer match (unenrolled / retired).
	for _, s := range svcs {
		if s.Desired && !targets[s.SystemID] {
			s.Desired = false
			if err := f.deploys.UpdateService(ctx, s); err != nil {
				return err
			}
			f.notifier.NotifyServices(s.SystemID)
		}
	}

	if selector := describeFilter(spec.Filter, len(targets)); dep.Total != len(targets) || dep.Selector != selector {
		dep.Total = len(targets)
		dep.Selector = selector
		if err := f.deploys.UpdateDeployment(ctx, dep); err != nil {
			return err
		}
	}
	return nil
}
