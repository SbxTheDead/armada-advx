// Package proc runs a module as a long-lived child process and exposes the
// handle the agent's supervisor needs: its PID, a bounded tail of its output,
// a channel that closes when it exits, and a graceful stop.
//
// It deliberately does not bound the process's lifetime: a module here is a
// daemon that is expected to keep running, so an exit is an event the
// supervisor reacts to (by restarting) rather than a completion.
package proc

import (
	"os/exec"
	"sync"
	"time"
)

// tailBytes is how much of a process's most recent output is retained. A module
// that logs forever must not grow the agent's memory without bound, so the
// buffer keeps only the newest bytes and discards the rest.
const tailBytes = 8 << 10

// tailBuffer is an io.Writer that remembers only the last tailBytes written. It
// is written by the process's output pump and read by the supervisor's status
// reporter, so every access is under the mutex.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// Process is a running module process.
type Process struct {
	cmd     *exec.Cmd
	tail    *tailBuffer
	cleanup func()

	// done closes once the process has exited and exitCode/waitErr are final.
	// Writing them before the close and reading them only after it is what makes
	// them safe to touch from another goroutine without a lock.
	done     chan struct{}
	exitCode int
	waitErr  error
}

// Start launches path with args and begins reaping it in the background.
// cleanup, if non-nil, runs once the process has exited — it is how the caller
// removes the on-disk artifact without having to wait for the exit itself.
func Start(path string, args []string, cleanup func()) (*Process, error) {
	cmd := exec.Command(path, args...)
	t := &tailBuffer{max: tailBytes}
	cmd.Stdout = t
	cmd.Stderr = t

	if err := cmd.Start(); err != nil {
		if cleanup != nil {
			cleanup()
		}
		return nil, err
	}

	p := &Process{cmd: cmd, tail: t, cleanup: cleanup, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		err := cmd.Wait()
		if ee, ok := err.(*exec.ExitError); ok {
			p.exitCode = ee.ExitCode()
		} else if err != nil {
			p.waitErr = err
		}
		if p.cleanup != nil {
			p.cleanup()
		}
	}()
	return p, nil
}

// PID reports the process id, or 0 once it has been reaped.
func (p *Process) PID() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}

// Done returns a channel that closes when the process exits.
func (p *Process) Done() <-chan struct{} { return p.done }

// Result returns the exit code and any error from reaping. It is only valid
// once Done has closed.
func (p *Process) Result() (int, error) { return p.exitCode, p.waitErr }

// Tail returns the most recent output the process produced.
func (p *Process) Tail() string { return p.tail.String() }

// Stop asks the process to exit and escalates to a kill if it has not gone
// within grace. It returns once the process is reaped, so a caller that returns
// from Stop knows nothing of the module is still running.
func (p *Process) Stop(grace time.Duration) {
	select {
	case <-p.done:
		return // already exited
	default:
	}
	if p.cmd.Process == nil {
		return
	}
	// terminate is the polite signal where the platform has one; a process that
	// ignores it gets killed below.
	if err := terminate(p.cmd.Process); err != nil {
		_ = p.cmd.Process.Kill()
		<-p.done
		return
	}
	select {
	case <-p.done:
	case <-time.After(grace):
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}
