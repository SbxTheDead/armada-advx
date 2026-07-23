// Package daemon is Armada's personal always-on core: a single local process
// that owns your data on disk, supervises the work you ask it to keep running,
// and runs scheduled jobs on their own cadence — no control plane, no cloud, no
// account. It is the machine on your desk that never sleeps.
package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// Kind is how a task is meant to live.
type Kind string

const (
	// KindService is kept alive: if it exits, the runner restarts it (with
	// backoff) until you remove it.
	KindService Kind = "service"
	// KindScheduled runs to completion on an interval, then waits for the next
	// tick. This is the "does work while you sleep" shape.
	KindScheduled Kind = "scheduled"
)

// Runtime is how a task's body is executed.
type Runtime string

const (
	RuntimeCommand Runtime = "command" // Body is a shell command line
	RuntimePython  Runtime = "python"  // Body is inline Python source
	RuntimeBinary  Runtime = "binary"  // Body is a filesystem path to an executable
)

// State is the last observed lifecycle state of a task.
type State string

const (
	StatePending State = "pending" // accepted, not yet started
	StateRunning State = "running" // process is up
	StateIdle    State = "idle"    // scheduled task waiting for its next run
	StateExited  State = "exited"  // finished cleanly (exit 0)
	StateFailed  State = "failed"  // exited non-zero or could not start
	StateStopped State = "stopped" // removed / daemon shutting down
)

// Task is one unit of work the daemon owns. The first block is intent (what you
// declared); the second is observation (what the runner sees) and is only ever
// written by the runner.
type Task struct {
	ID        string        `json:"id"`
	Name      string        `json:"name"`
	Kind      Kind          `json:"kind"`
	Runtime   Runtime       `json:"runtime"`
	Body      string        `json:"body"`               // command line, python source, or binary path
	Args      []string      `json:"args,omitempty"`     // arguments passed to the body
	Interval  time.Duration `json:"interval,omitempty"` // KindScheduled: time between runs
	CreatedAt time.Time     `json:"created_at"`

	// --- observation (runner-owned) ---
	State    State      `json:"state"`
	PID      int        `json:"pid,omitempty"`
	Restarts int        `json:"restarts,omitempty"`
	Runs     int        `json:"runs,omitempty"`
	LastExit int        `json:"last_exit"`
	LastRun  *time.Time `json:"last_run,omitempty"`
	NextRun  *time.Time `json:"next_run,omitempty"`
	Output   string     `json:"output,omitempty"` // bounded tail of the most recent run
}

// newID returns a short, collision-resistant task id.
func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
