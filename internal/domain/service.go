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

// ServiceState is the live state of one device's supervised module process, as
// last reported by its agent. Unlike a one-shot task there is no success
// terminal state: a service is expected to keep running, and an exit is an
// event the supervisor reacts to rather than a completion.
//
//	pending ──agent starts it──▶ running ──process exits──▶ crashed
//	                               ▲                           │
//	                               └────restart (backoff)──────┘
//
//	any state ──operator removes the deployment──▶ stopped
type ServiceState string

const (
	// ServicePending is declared but not yet started by the agent (or the
	// device has not reported since it was declared).
	ServicePending ServiceState = "pending"
	// ServiceRunning means the agent has the module process up.
	ServiceRunning ServiceState = "running"
	// ServiceCrashed means the process exited on its own; the agent's
	// supervisor is backing off before restarting it.
	ServiceCrashed ServiceState = "crashed"
	// ServiceStopped means the agent has stopped the process because the
	// operator removed its deployment. This is the only resting end state.
	ServiceStopped ServiceState = "stopped"
)

// A Deployment is an operator declaration of desired state: module Module must
// run continuously on every device matching Selector. It fans out into one
// Service per matched device and stays in force until it is removed — there is
// no completion.
type Deployment struct {
	ID       string   `json:"id"`
	Module   string   `json:"module"`
	Runtime  Runtime  `json:"runtime"`
	Args     []string `json:"args,omitempty"`
	Selector string   `json:"selector"`
	Total    int      `json:"total"`

	// Auto marks a deployment created and maintained by the auto-deploy
	// reconciler (from the modules manifest) rather than an explicit operator
	// `deploy` call. AutoKey is the manifest signature it was built from, so the
	// reconciler can detect a changed spec and replace it. Both are empty for
	// manual deployments, which the reconciler never touches.
	Auto    bool   `json:"auto,omitempty"`
	AutoKey string `json:"auto_key,omitempty"`

	CreatedAt time.Time  `json:"created_at"`
	RemovedAt *time.Time `json:"removed_at,omitempty"`
}

// Active reports whether the deployment still expresses desired state. A removed
// deployment's services are wound down by their agents.
func (d Deployment) Active() bool { return d.RemovedAt == nil }

// Service is one device's supervised instance of a deployment's module. The
// control plane owns Desired (intent); the agent owns every reported field
// below it (observation), refreshed by periodic status reports.
type Service struct {
	ID           string   `json:"id"`
	DeploymentID string   `json:"deployment_id"`
	SystemID     string   `json:"system_id"`
	Module       string   `json:"module"`
	Runtime      Runtime  `json:"runtime"`
	Args         []string `json:"args,omitempty"`

	// Desired is the control plane's intent: true means the agent must keep the
	// module running, false means it must stop it. It flips to false when the
	// deployment is removed.
	Desired bool `json:"desired"`

	// --- reported by the agent ---

	State        ServiceState `json:"state"`
	PID          int          `json:"pid,omitempty"`
	Restarts     int          `json:"restarts"`
	LastExitCode int          `json:"last_exit_code"`
	OutputTail   string       `json:"output_tail,omitempty"`
	Error        string       `json:"error,omitempty"`

	// StartedAt is when the currently-running process started, so uptime is
	// derivable. ReportedAt is the last time the agent said anything about it.
	StartedAt  *time.Time `json:"started_at,omitempty"`
	ReportedAt *time.Time `json:"reported_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// Uptime returns how long the current process has been up at time now, or 0 if
// it is not running.
func (s Service) Uptime(now time.Time) time.Duration {
	if s.State != ServiceRunning || s.StartedAt == nil {
		return 0
	}
	return now.Sub(*s.StartedAt)
}

// DeploymentSummary is the aggregate view of a deployment's services. A
// continuous deployment has no single status, so it is reported as a census of
// its instances.
type DeploymentSummary struct {
	Total   int `json:"total"`
	Running int `json:"running"`
	Crashed int `json:"crashed"`
	Pending int `json:"pending"`
	Stopped int `json:"stopped"`
}

// SummarizeDeployment counts a deployment's services by state.
func SummarizeDeployment(services []*Service) DeploymentSummary {
	sum := DeploymentSummary{Total: len(services)}
	for _, s := range services {
		switch s.State {
		case ServiceRunning:
			sum.Running++
		case ServiceCrashed:
			sum.Crashed++
		case ServiceStopped:
			sum.Stopped++
		default:
			sum.Pending++
		}
	}
	return sum
}
