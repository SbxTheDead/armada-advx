//go:build windows

package proc

import "os"

// terminate ends the process. Windows has no SIGTERM equivalent that a plain
// child process is guaranteed to receive — os.Interrupt is unimplemented for
// Process.Signal here — so the kill is the termination, and Process.Stop's
// grace period simply never elapses.
func terminate(p *os.Process) error {
	return p.Kill()
}
