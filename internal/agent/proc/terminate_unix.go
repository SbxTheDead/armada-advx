//go:build !windows

package proc

import (
	"os"
	"syscall"
)

// terminate asks the process to shut down cleanly. SIGTERM is the convention a
// well-behaved daemon handles to flush and exit; Process.Stop kills it if it
// does not.
func terminate(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}
