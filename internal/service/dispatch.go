package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/store"
)

// RunOptions tunes a single dispatch.
type RunOptions struct {
	// Retries is the number of extra attempts per device after the first. A
	// negative value falls back to the fleet default.
	Retries int
}

// RunModule creates a job that runs a module on every system matching the
// filter, fanning out one task per device. runtime tells each agent how to
// execute the module (native or python). It returns the job and the number of
// devices targeted.
func (f *Fleet) RunModule(ctx context.Context, tenantID, module string, runtime domain.Runtime, args []string, filter store.SystemFilter, opts RunOptions) (*domain.Job, error) {
	if strings.TrimSpace(module) == "" {
		return nil, fmt.Errorf("%w: module is required", domain.ErrValidation)
	}
	retries := opts.Retries
	if retries < 0 {
		retries = f.maxRetries
	}
	systems, err := f.systems.List(ctx, tenantID, filter)
	if err != nil {
		return nil, err
	}
	// Only dispatch to enrolled (active) devices.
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
	job := &domain.Job{
		ID:        f.id(),
		TenantID:  tenantID,
		Module:    module,
		Runtime:   runtime,
		Args:      args,
		Selector:  describeFilter(filter, len(targets)),
		Total:     len(targets),
		CreatedAt: now,
	}
	if err := f.work.CreateJob(ctx, job); err != nil {
		return nil, err
	}
	for _, s := range targets {
		task := &domain.Task{
			ID:         f.id(),
			JobID:      job.ID,
			TenantID:   tenantID,
			SystemID:   s.ID,
			Module:     module,
			Runtime:    runtime,
			Args:       args,
			Status:     domain.TaskScheduled,
			MaxRetries: retries,
			CreatedAt:  now,
		}
		if err := f.work.CreateTask(ctx, task); err != nil {
			return nil, err
		}
		// Wake the device to claim it now (push); harmless if it's offline —
		// the task waits and is delivered on its next poll/reconnect.
		f.notifier.NotifyTask(tenantID, s.ID)
	}
	return job, nil
}

// JobStatus returns a job and its per-device tasks.
func (f *Fleet) JobStatus(ctx context.Context, tenantID, jobID string) (*domain.Job, []*domain.Task, error) {
	job, err := f.work.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, nil, err
	}
	tasks, err := f.work.ListTasksByJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, nil, err
	}
	return job, tasks, nil
}

// ListJobs returns a tenant's jobs, newest first.
func (f *Fleet) ListJobs(ctx context.Context, tenantID string) ([]*domain.Job, error) {
	return f.work.ListJobs(ctx, tenantID)
}

// ClaimTasks is the agent poll: it returns (and marks in-progress) the tasks
// ready to run for the authenticated system — freshly scheduled ones and
// deferred ones whose backoff has elapsed.
func (f *Fleet) ClaimTasks(ctx context.Context, tenantID, systemID string) ([]*domain.Task, error) {
	return f.work.ClaimReadyForSystem(ctx, tenantID, systemID, f.now().UTC())
}

// GetTaskForAgent fetches a task and verifies it belongs to the calling agent's
// system, so an agent cannot post results for another device's task.
func (f *Fleet) GetTaskForAgent(ctx context.Context, tenantID, systemID, taskID string) (*domain.Task, error) {
	task, err := f.work.GetTask(ctx, tenantID, taskID)
	if err != nil {
		return nil, err
	}
	if task.SystemID != systemID {
		return nil, domain.ErrNotFound
	}
	return task, nil
}

// CompleteTask records an agent's result for one task and advances the state
// machine: exit 0 → completed; a failure with retries remaining → deferred with
// an exponential backoff; a failure with no retries left → failed.
func (f *Fleet) CompleteTask(ctx context.Context, tenantID, taskID string, exitCode int, output, errMsg string) error {
	task, err := f.work.GetTask(ctx, tenantID, taskID)
	if err != nil {
		return err
	}
	// A canceled task ignores late-arriving results.
	if task.Status == domain.TaskCanceled {
		return nil
	}
	now := f.now().UTC()
	task.ExitCode = exitCode
	task.Output = truncate(output, 64*1024)
	task.Error = errMsg

	if errMsg == "" && exitCode == 0 {
		task.Status = domain.TaskCompleted
		task.NextAttemptAt = nil
		task.FinishedAt = &now
	} else if task.Attempt <= task.MaxRetries {
		// Retries remaining (Attempt counts dispatches so far): defer with backoff.
		next := now.Add(f.backoff(task.Attempt))
		task.Status = domain.TaskDeferred
		task.NextAttemptAt = &next
		task.FinishedAt = nil
	} else {
		task.Status = domain.TaskFailed
		task.NextAttemptAt = nil
		task.FinishedAt = &now
	}
	return f.work.UpdateTask(ctx, task)
}

// backoff returns the delay before retry number `attempt` (1-based): an
// exponential base*2^(attempt-1), capped at backoffMax.
func (f *Fleet) backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := f.backoffBase
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= f.backoffMax {
			return f.backoffMax
		}
	}
	if d > f.backoffMax {
		d = f.backoffMax
	}
	return d
}

// CancelJob marks a job canceled and cancels its non-terminal tasks (in-flight
// results for those tasks are then ignored).
func (f *Fleet) CancelJob(ctx context.Context, tenantID, jobID string) (*domain.Job, error) {
	job, err := f.work.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	now := f.now().UTC()
	if job.CanceledAt == nil {
		job.CanceledAt = &now
		if err := f.work.UpdateJob(ctx, job); err != nil {
			return nil, err
		}
	}
	tasks, err := f.work.ListTasksByJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		if t.Terminal() {
			continue
		}
		t.Status = domain.TaskCanceled
		t.NextAttemptAt = nil
		t.FinishedAt = &now
		if err := f.work.UpdateTask(ctx, t); err != nil {
			return nil, err
		}
	}
	return job, nil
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
