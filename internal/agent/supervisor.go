package agent

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/SbxTheDead/armada/internal/agent/nativerun"
	"github.com/SbxTheDead/armada/internal/agent/proc"
	"github.com/SbxTheDead/armada/internal/domain"
)

// runners bundles the per-runtime executors so the supervisor can start a
// module by its declared runtime.
type runners struct {
	py     pyStarter
	native *nativerun.Runner
}

// pyStarter is the slice of pyrun.Runner the supervisor needs, named as an
// interface so the loop can be exercised without a Python interpreter present.
type pyStarter interface {
	Start(ctx context.Context, script []byte, args []string) (*proc.Process, error)
}

// stopGrace is how long a module gets to exit after being asked politely,
// before it is killed.
const stopGrace = 10 * time.Second

// supervisor keeps this device's desired services running. It owns one
// goroutine per service; that goroutine starts the module, watches it, restarts
// it with backoff when it exits, and reports every transition upstream.
//
// The control plane declares intent and the supervisor reconciles toward it:
// nothing is claimed, and a service is never "done" — reconcile is safe to call
// as often as a wake or a poll arrives.
type supervisor struct {
	client *Client
	rs     runners
	log    *slog.Logger

	// restartBase/restartMax bound the exponential backoff between restarts, so
	// a module that crashes instantly on every start cannot spin the CPU.
	restartBase time.Duration
	restartMax  time.Duration

	mu      sync.Mutex
	running map[string]*supervised // serviceID -> its supervision
}

// supervised is one service's supervision: the goroutine's cancel func plus a
// channel that closes when the goroutine has fully wound down.
type supervised struct {
	cancel context.CancelFunc
	done   chan struct{}
}

func newSupervisor(client *Client, rs runners, restartBase, restartMax time.Duration, log *slog.Logger) *supervisor {
	if restartBase <= 0 {
		restartBase = 5 * time.Second
	}
	if restartMax <= 0 {
		restartMax = 5 * time.Minute
	}
	return &supervisor{
		client:      client,
		rs:          rs,
		log:         log,
		restartBase: restartBase,
		restartMax:  restartMax,
		running:     make(map[string]*supervised),
	}
}

// sync fetches this device's desired services from the control plane and
// reconciles the supervisor to match. It is the agent's whole control loop —
// called on a wake (push) and on the poll ticker (fallback).
func (s *supervisor) sync(ctx context.Context) {
	services, err := s.client.ListServices(ctx)
	if err != nil {
		s.log.Warn("service sync failed", "err", err)
		return
	}
	s.reconcile(ctx, services)
}

// reconcile starts supervision for newly desired services and stops it for
// services that are no longer desired.
func (s *supervisor) reconcile(ctx context.Context, services []domain.Service) {
	desired := make(map[string]bool, len(services))
	for _, svc := range services {
		if svc.Desired {
			desired[svc.ID] = true
			s.ensure(ctx, svc)
		}
	}

	// Anything supervised but no longer desired is torn down. Snapshot the ids
	// under the lock, then stop outside it: stop blocks on the goroutine's exit,
	// and that goroutine takes the same lock on its way out.
	s.mu.Lock()
	var stale []string
	for id := range s.running {
		if !desired[id] {
			stale = append(stale, id)
		}
	}
	s.mu.Unlock()
	for _, id := range stale {
		s.stop(id)
	}
}

// ensure starts supervising svc if it is not already supervised.
func (s *supervisor) ensure(ctx context.Context, svc domain.Service) {
	s.mu.Lock()
	if _, ok := s.running[svc.ID]; ok {
		s.mu.Unlock()
		return // already supervised; its own loop keeps it alive
	}
	// ctx here is the agent's lifetime, not the caller's request: supervision
	// must outlive the sync that started it.
	sctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	sup := &supervised{cancel: cancel, done: make(chan struct{})}
	s.running[svc.ID] = sup
	s.mu.Unlock()

	s.log.Info("supervising service", "service", svc.ID, "module", svc.Module, "runtime", svc.Runtime)
	go func() {
		defer close(sup.done)
		s.supervise(sctx, svc)
		s.mu.Lock()
		// Only forget this supervision if it is still the current one — a
		// restart of the same service id would have replaced it.
		if cur, ok := s.running[svc.ID]; ok && cur == sup {
			delete(s.running, svc.ID)
		}
		s.mu.Unlock()
	}()
}

// stop cancels a service's supervision and waits for the process to be gone.
func (s *supervisor) stop(id string) {
	s.mu.Lock()
	sup, ok := s.running[id]
	if ok {
		delete(s.running, id)
	}
	s.mu.Unlock()
	if !ok {
		return
	}
	s.log.Info("stopping service", "service", id)
	sup.cancel()
	<-sup.done
}

// stopAll tears down every supervised service. It is the agent's shutdown path:
// the modules are the agent's children, so it does not leave them behind.
func (s *supervisor) stopAll() {
	s.mu.Lock()
	ids := make([]string, 0, len(s.running))
	for id := range s.running {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.stop(id)
	}
}

// supervise is one service's whole life: start the module, watch it, restart it
// when it exits, until the context is canceled. Every transition is reported.
func (s *supervisor) supervise(ctx context.Context, svc domain.Service) {
	restarts := 0
	for {
		if ctx.Err() != nil {
			s.report(ctx, svc.ID, agentStatus{State: domain.ServiceStopped, Restarts: restarts})
			return
		}

		p, err := s.startModule(ctx, svc)
		if err != nil {
			// Could not even get the module running (fetch failed, no
			// interpreter, bad binary). That is a crash like any other: report
			// it and back off rather than dropping the service on the floor.
			s.log.Warn("service failed to start", "service", svc.ID, "module", svc.Module, "err", err)
			s.report(ctx, svc.ID, agentStatus{
				State: domain.ServiceCrashed, Restarts: restarts, Error: err.Error(),
			})
			if !s.backoff(ctx, restarts) {
				s.report(ctx, svc.ID, agentStatus{State: domain.ServiceStopped, Restarts: restarts})
				return
			}
			restarts++
			continue
		}

		startedAt := time.Now().UTC()
		s.report(ctx, svc.ID, agentStatus{
			State: domain.ServiceRunning, PID: p.PID(), Restarts: restarts, StartedAt: &startedAt,
		})

		select {
		case <-ctx.Done():
			// Operator withdrew the deployment (or the agent is shutting down):
			// stop the process and confirm it stopped.
			p.Stop(stopGrace)
			s.report(context.WithoutCancel(ctx), svc.ID, agentStatus{
				State: domain.ServiceStopped, Restarts: restarts, Output: p.Tail(),
			})
			return

		case <-p.Done():
			code, werr := p.Result()
			errMsg := ""
			if werr != nil {
				errMsg = werr.Error()
			}
			s.log.Warn("service exited; restarting",
				"service", svc.ID, "module", svc.Module, "exit_code", code, "restarts", restarts)
			s.report(ctx, svc.ID, agentStatus{
				State: domain.ServiceCrashed, Restarts: restarts,
				LastExitCode: code, Output: p.Tail(), Error: errMsg,
			})
			if !s.backoff(ctx, restarts) {
				s.report(context.WithoutCancel(ctx), svc.ID, agentStatus{
					State: domain.ServiceStopped, Restarts: restarts,
				})
				return
			}
			restarts++
		}
	}
}

// startModule fetches the module and launches it under the right runtime.
func (s *supervisor) startModule(ctx context.Context, svc domain.Service) (*proc.Process, error) {
	switch svc.Runtime {
	case domain.RuntimeNative:
		// Native fetches the build for this device's own OS/arch.
		body, err := s.client.FetchNativeBinary(ctx, svc.Module, runtime.GOOS, runtime.GOARCH)
		if err != nil {
			return nil, fmt.Errorf("fetch module: %w", err)
		}
		return s.rs.native.Start(body, svc.Args)
	case domain.RuntimePython:
		body, err := s.client.FetchModule(ctx, svc.Module)
		if err != nil {
			return nil, fmt.Errorf("fetch module: %w", err)
		}
		return s.rs.py.Start(ctx, body, svc.Args)
	default:
		return nil, fmt.Errorf("unsupported runtime %q", svc.Runtime)
	}
}

// backoff waits out the delay before restart number n (0-based). It reports
// false if the context was canceled while waiting, meaning: stop, don't restart.
func (s *supervisor) backoff(ctx context.Context, n int) bool {
	d := s.restartBase
	for i := 0; i < n; i++ {
		d *= 2
		if d >= s.restartMax {
			d = s.restartMax
			break
		}
	}
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

// agentStatus is one observation to send upstream.
type agentStatus struct {
	State        domain.ServiceState
	PID          int
	Restarts     int
	LastExitCode int
	Output       string
	Error        string
	StartedAt    *time.Time
}

func (s *supervisor) report(ctx context.Context, serviceID string, st agentStatus) {
	if err := s.client.ReportServiceStatus(ctx, serviceID, st); err != nil {
		s.log.Warn("failed to report service status", "service", serviceID, "state", st.State, "err", err)
	}
}
