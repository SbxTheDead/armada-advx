// Package nativerun starts a natively-compiled module binary on the device.
// The control plane serves the build matching the device's OS/CPU (the agent
// requests its own GOOS/GOARCH); this package writes it to a temp file, marks it
// executable, and launches it as a long-lived process for the supervisor to
// keep alive.
//
// Native modules run with the agent's full privileges and no sandbox — they are
// the fastest, most capable runtime and the primary path for C modules. (The
// Python runtime trades native access for needing an interpreter on the device.)
package nativerun

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/SbxTheDead/armada/internal/agent/ephemeral"
	"github.com/SbxTheDead/armada/internal/agent/proc"
)

// Runner starts native module binaries.
type Runner struct{}

// New returns a Runner.
func New() *Runner { return &Runner{} }

// Start writes bin to an ephemeral (RAM-backed where possible) executable and
// launches it with args. If the RAM-backed location can't execute (e.g. a noexec
// tmpfs), it falls back once to the OS temp dir. The returned process runs until
// it exits or is stopped; the on-disk artifact is removed when it does.
func (rn *Runner) Start(bin []byte, args []string) (*proc.Process, error) {
	p, err := rn.startIn(ephemeral.Dir(), bin, args)
	// A RAM-backed dir mounted noexec fails to exec; retry from the default
	// temp dir once before giving up.
	if err != nil && ephemeral.Dir() != "" && isExecDenied(err) {
		return rn.startIn("", bin, args)
	}
	return p, err
}

func (rn *Runner) startIn(baseDir string, bin []byte, args []string) (*proc.Process, error) {
	dir, err := os.MkdirTemp(baseDir, "armada-native-*")
	if err != nil {
		return nil, fmt.Errorf("temp dir: %w", err)
	}
	name := "module"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(dir, name)
	// 0755: the file must be executable by the agent's user.
	if err := os.WriteFile(path, bin, 0o755); err != nil {
		os.RemoveAll(dir)
		return nil, fmt.Errorf("write binary: %w", err)
	}
	return proc.Start(path, args, func() { os.RemoveAll(dir) })
}

// isExecDenied reports whether an error looks like the filesystem refused to
// execute (noexec mount / permission), warranting a fallback location.
func isExecDenied(err error) bool {
	return errors.Is(err, os.ErrPermission) || strings.Contains(err.Error(), "permission denied") || strings.Contains(err.Error(), "exec format error")
}
