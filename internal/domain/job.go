package domain

import "time"

// Runtime identifies how a module is executed on the device.
type Runtime string

const (
	// RuntimeNative runs a natively-compiled binary matching the device's
	// OS/CPU. This is the primary runtime for C modules.
	RuntimeNative Runtime = "native"
	// RuntimePython runs a .py script via the device's Python interpreter.
	RuntimePython Runtime = "python"
)

// JobStatus is the aggregate state of a job, derived from its tasks.
type JobStatus string

const (
	JobScheduled  JobStatus = "scheduled"   // no task has started yet
	JobInProgress JobStatus = "in_progress" // at least one task is running
	JobCompleted  JobStatus = "completed"   // all tasks succeeded
	JobFailed     JobStatus = "failed"      // all tasks terminal, at least one failed
	JobCanceled   JobStatus = "canceled"    // operator canceled the job
)

// A Job is an operator-issued request to run a module across a set of devices.
// It fans out into one Task per matched system.
type Job struct {
	ID       string   `json:"id"`
	TenantID string   `json:"tenant_id"`
	Module   string   `json:"module"`
	Runtime  Runtime  `json:"runtime"`
	Args     []string `json:"args,omitempty"`
	Selector string   `json:"selector"`
	Total    int      `json:"total"`

	CreatedAt  time.Time  `json:"created_at"`
	CanceledAt *time.Time `json:"canceled_at,omitempty"`
}

// TaskStatus is the lifecycle of one device's execution of a job. The state
// machine is:
//
//	scheduled ──claim──▶ in_progress ──success──▶ completed
//	    ▲                     │
//	    │                     ├──fail, retries left──▶ deferred ──backoff elapsed──┐
//	    └─────────────────────┼──────────────────────────────────────────────────┘
//	                          └──fail, no retries left──▶ failed
//
//	any non-terminal ──operator cancel──▶ canceled
type TaskStatus string

const (
	TaskScheduled  TaskStatus = "scheduled"   // created, waiting to be claimed
	TaskInProgress TaskStatus = "in_progress" // claimed by the agent, executing
	TaskDeferred   TaskStatus = "deferred"    // failed; awaiting a backoff before retry
	TaskCompleted  TaskStatus = "completed"   // module exit code 0
	TaskFailed     TaskStatus = "failed"      // exhausted retries or terminal error
	TaskCanceled   TaskStatus = "canceled"    // operator canceled
)

// Task is the unit an agent executes: run Module (with Args) on one System and
// report the outcome.
type Task struct {
	ID       string     `json:"id"`
	JobID    string     `json:"job_id"`
	TenantID string     `json:"tenant_id"`
	SystemID string     `json:"system_id"`
	Module   string     `json:"module"`
	Runtime  Runtime    `json:"runtime"`
	Args     []string   `json:"args,omitempty"`
	Status   TaskStatus `json:"status"`
	ExitCode int        `json:"exit_code"`
	Output   string     `json:"output,omitempty"`
	Error    string     `json:"error,omitempty"`

	// Retry accounting.
	Attempt       int        `json:"attempt"`                   // times dispatched so far
	MaxRetries    int        `json:"max_retries"`               // extra attempts after the first
	NextAttemptAt *time.Time `json:"next_attempt_at,omitempty"` // when a deferred task becomes claimable

	CreatedAt  time.Time  `json:"created_at"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// Terminal reports whether the task has reached a final state.
func (t Task) Terminal() bool {
	switch t.Status {
	case TaskCompleted, TaskFailed, TaskCanceled:
		return true
	default:
		return false
	}
}

// Claimable reports whether the task is ready to be handed to an agent at time
// now: freshly scheduled, or deferred past its backoff.
func (t Task) Claimable(now time.Time) bool {
	switch t.Status {
	case TaskScheduled:
		return true
	case TaskDeferred:
		return t.NextAttemptAt == nil || !now.Before(*t.NextAttemptAt)
	default:
		return false
	}
}

// DeriveJobStatus computes a job's aggregate status from its tasks.
func DeriveJobStatus(job *Job, tasks []*Task) JobStatus {
	if job.CanceledAt != nil {
		return JobCanceled
	}
	if len(tasks) == 0 {
		return JobScheduled
	}
	allTerminal, anyFailed, anyStarted := true, false, false
	for _, t := range tasks {
		if !t.Terminal() {
			allTerminal = false
		}
		if t.Status == TaskFailed || t.Status == TaskCanceled {
			anyFailed = true
		}
		if t.Status != TaskScheduled {
			anyStarted = true
		}
	}
	switch {
	case allTerminal && anyFailed:
		return JobFailed
	case allTerminal:
		return JobCompleted
	case anyStarted:
		return JobInProgress
	default:
		return JobScheduled
	}
}
