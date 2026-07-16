// Package pyrun starts Python module scripts on the device using its installed
// Python interpreter, as long-lived processes for the supervisor to keep alive.
// Python modules run with the agent's full privileges (no sandbox) and require
// Python to be present — if none is found the service fails with a clear
// message. For devices without Python, use a native module.
package pyrun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/SbxTheDead/armada/internal/agent/ephemeral"
	"github.com/SbxTheDead/armada/internal/agent/proc"
)

// Runner starts Python scripts.
type Runner struct {
	// Interpreter overrides auto-discovery when set (e.g. from ARMADA_PYTHON).
	Interpreter string
	// candidates is the discovery order; overridable in tests.
	candidates []string
}

// New returns a Runner with default discovery order. If interpreter is
// non-empty it is used verbatim.
func New(interpreter string) *Runner {
	return &Runner{
		Interpreter: interpreter,
		// python3/python may be Windows Store stubs; py (the launcher) and a
		// concrete python3 are tried too. discover() verifies each actually runs.
		candidates: []string{"python3", "python", "py"},
	}
}

// Start writes the script to an ephemeral file and launches it with the
// discovered interpreter, passing args as script arguments. The returned process
// runs until it exits or is stopped; the script is removed when it does.
//
// ctx bounds only interpreter discovery, not the process: the module is a daemon
// and outlives the call.
func (rn *Runner) Start(ctx context.Context, script []byte, args []string) (*proc.Process, error) {
	interp, err := rn.discover(ctx)
	if err != nil {
		return nil, err
	}

	// RAM-backed where available (spares flash, faster); scripts don't need to
	// be marked executable, so noexec tmpfs is not a concern here.
	dir, err := os.MkdirTemp(ephemeral.Dir(), "armada-py-*")
	if err != nil {
		return nil, fmt.Errorf("temp dir: %w", err)
	}
	scriptPath := filepath.Join(dir, "module.py")
	if err := os.WriteFile(scriptPath, script, 0o600); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("write script: %w", err)
	}
	cmdArgs := append([]string{scriptPath}, args...)
	return proc.Start(interp, cmdArgs, func() { os.RemoveAll(dir) })
}

// discover returns the first interpreter that reports a Python version. This
// skips the Windows "python3.exe" App Execution Alias stub, which exits with an
// error instead of a version.
func (rn *Runner) discover(ctx context.Context) (string, error) {
	if rn.Interpreter != "" {
		return rn.Interpreter, nil
	}
	for _, cand := range rn.candidates {
		vctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := exec.CommandContext(vctx, cand, "--version").CombinedOutput()
		cancel()
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "Python") {
			return cand, nil
		}
	}
	return "", fmt.Errorf("no Python interpreter found on this device (set ARMADA_PYTHON, or install python3)")
}
