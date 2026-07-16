package pyrun_test

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/agent/pyrun"
)

// findPython returns a working interpreter for the test, or "" if none.
func findPython() string {
	for _, c := range []string{"python3", "python", "py"} {
		out, err := exec.Command(c, "--version").CombinedOutput()
		if err == nil && strings.HasPrefix(strings.TrimSpace(string(out)), "Python") {
			return c
		}
	}
	return ""
}

// waitFor blocks until the process exits, failing the test if it hangs.
func waitFor(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("process did not exit")
	}
}

func TestPyRun_StartsScript(t *testing.T) {
	interp := findPython()
	if interp == "" {
		t.Skip("no Python interpreter available")
	}
	r := pyrun.New(interp)
	script := []byte("import sys\nprint('hello', sys.argv[1])\nsys.exit(0)\n")
	p, err := r.Start(context.Background(), script, []string{"world"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if p.PID() == 0 {
		t.Error("started process reported no pid")
	}
	waitFor(t, p.Done())

	code, err := p.Result()
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	if code != 0 {
		t.Fatalf("want exit 0, got %d (%s)", code, p.Tail())
	}
	if !strings.Contains(p.Tail(), "hello world") {
		t.Fatalf("script output/args not captured: %q", p.Tail())
	}
}

func TestPyRun_NonZeroExit(t *testing.T) {
	interp := findPython()
	if interp == "" {
		t.Skip("no Python interpreter available")
	}
	r := pyrun.New(interp)
	p, err := r.Start(context.Background(), []byte("import sys\nsys.exit(3)\n"), nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	waitFor(t, p.Done())

	code, err := p.Result()
	if err != nil {
		t.Fatalf("result: %v", err)
	}
	if code != 3 {
		t.Fatalf("want exit 3, got %d", code)
	}
}

// A module here is a daemon: it need not exit on its own, so the runner must
// hand back a live process the supervisor can stop.
func TestPyRun_StopEndsLongRunningScript(t *testing.T) {
	interp := findPython()
	if interp == "" {
		t.Skip("no Python interpreter available")
	}
	r := pyrun.New(interp)
	p, err := r.Start(context.Background(), []byte("import time\nwhile True: time.sleep(1)\n"), nil)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	select {
	case <-p.Done():
		t.Fatal("a script that loops forever exited on its own")
	case <-time.After(200 * time.Millisecond):
	}

	p.Stop(2 * time.Second)
	select {
	case <-p.Done():
	default:
		t.Fatal("Stop returned while the process was still running")
	}
}

func TestPyRun_MissingInterpreter(t *testing.T) {
	r := pyrun.New("definitely-not-python-xyz")
	if _, err := r.Start(context.Background(), []byte("print('x')"), nil); err == nil {
		t.Fatal("expected error for a missing interpreter")
	}
}
