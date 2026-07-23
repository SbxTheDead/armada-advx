package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/SbxTheDead/armada/internal/agent/proc"
	"github.com/SbxTheDead/armada/internal/agent/pyrun"
)

const (
	stopGrace       = 10 * time.Second
	restartBackoff  = 5 * time.Second
	defaultInterval = time.Hour
)

// Runner keeps the store's tasks in the state they were declared: service tasks
// stay alive (restarted with backoff when they exit), scheduled tasks run on
// their interval. It owns one goroutine per active task and reports every
// transition back into the store, so the on-disk state always reflects reality.
type Runner struct {
	store *Store
	log   *slog.Logger
	py    *pyrun.Runner

	mu      sync.Mutex
	active  map[string]*handle
	baseCtx context.Context
}

type handle struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// NewRunner builds a runner over store. pythonInterpreter may be empty to use
// the platform default.
func NewRunner(store *Store, pythonInterpreter string, log *slog.Logger) *Runner {
	return &Runner{
		store:  store,
		log:    log,
		py:     pyrun.New(pythonInterpreter),
		active: make(map[string]*handle),
	}
}

// Start reconciles once and returns; the caller drives further reconciles via
// Sync (e.g. after adding/removing a task). ctx bounds every task's lifetime.
func (r *Runner) Start(ctx context.Context) {
	r.mu.Lock()
	r.baseCtx = ctx
	r.mu.Unlock()
	r.Sync()
}

// Sync starts supervision for any task in the store that is not yet active, and
// stops supervision for tasks that have been removed.
func (r *Runner) Sync() {
	r.mu.Lock()
	base := r.baseCtx
	r.mu.Unlock()
	if base == nil {
		return
	}

	live := make(map[string]bool)
	for _, t := range r.store.List() {
		live[t.ID] = true
		r.ensure(base, t)
	}

	r.mu.Lock()
	var stale []string
	for id := range r.active {
		if !live[id] {
			stale = append(stale, id)
		}
	}
	r.mu.Unlock()
	for _, id := range stale {
		r.stop(id)
	}
}

// ensure begins supervising t if it is not already active.
func (r *Runner) ensure(base context.Context, t *Task) {
	r.mu.Lock()
	if _, ok := r.active[t.ID]; ok {
		r.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(base))
	h := &handle{cancel: cancel, done: make(chan struct{})}
	r.active[t.ID] = h
	r.mu.Unlock()

	r.log.Info("supervising task", "id", t.ID, "name", t.Name, "kind", t.Kind, "runtime", t.Runtime)
	go func() {
		defer close(h.done)
		switch t.Kind {
		case KindScheduled:
			r.runScheduled(ctx, t.ID)
		default:
			r.runService(ctx, t.ID)
		}
		r.mu.Lock()
		if cur, ok := r.active[t.ID]; ok && cur == h {
			delete(r.active, t.ID)
		}
		r.mu.Unlock()
	}()
}

// stop cancels a task's supervision and waits for it to wind down.
func (r *Runner) stop(id string) {
	r.mu.Lock()
	h, ok := r.active[id]
	if ok {
		delete(r.active, id)
	}
	r.mu.Unlock()
	if !ok {
		return
	}
	h.cancel()
	<-h.done
}

// StopAll tears down every active task. It is the daemon's shutdown path.
func (r *Runner) StopAll() {
	r.mu.Lock()
	ids := make([]string, 0, len(r.active))
	for id := range r.active {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	for _, id := range ids {
		r.stop(id)
	}
}

// runService keeps one service task alive: start, watch, restart on exit.
func (r *Runner) runService(ctx context.Context, id string) {
	restarts := 0
	for {
		if ctx.Err() != nil {
			r.mark(id, func(t *Task) { t.State = StateStopped })
			return
		}
		t, ok := r.store.Get(id)
		if !ok {
			return
		}
		p, err := r.launch(ctx, t)
		if err != nil {
			r.log.Warn("service failed to start", "id", id, "err", err)
			r.mark(id, func(t *Task) {
				t.State = StateFailed
				t.Restarts = restarts
				t.Output = err.Error()
			})
			if !sleepCtx(ctx, restartBackoff) {
				return
			}
			restarts++
			continue
		}
		now := time.Now().UTC()
		r.mark(id, func(t *Task) {
			t.State = StateRunning
			t.PID = p.PID()
			t.Restarts = restarts
			t.LastRun = &now
		})

		select {
		case <-ctx.Done():
			p.Stop(stopGrace)
			r.mark(id, func(t *Task) {
				t.State = StateStopped
				t.PID = 0
				t.Output = p.Tail()
			})
			return
		case <-p.Done():
			code, _ := p.Result()
			r.log.Info("service exited; restarting", "id", id, "exit", code, "restarts", restarts)
			r.mark(id, func(t *Task) {
				t.State = StateFailed
				t.PID = 0
				t.LastExit = code
				t.Restarts = restarts
				t.Output = p.Tail()
			})
			if !sleepCtx(ctx, restartBackoff) {
				return
			}
			restarts++
		}
	}
}

// runScheduled runs a task to completion, then waits out its interval and runs
// it again — the daemon working while you are away.
func (r *Runner) runScheduled(ctx context.Context, id string) {
	runs := 0
	for {
		t, ok := r.store.Get(id)
		if !ok {
			return
		}
		interval := t.Interval
		if interval <= 0 {
			interval = defaultInterval
		}
		r.runOnce(ctx, id, &runs)

		next := time.Now().UTC().Add(interval)
		r.mark(id, func(t *Task) {
			t.State = StateIdle
			t.NextRun = &next
		})
		if !sleepCtx(ctx, interval) {
			r.mark(id, func(t *Task) { t.State = StateStopped })
			return
		}
	}
}

// runOnce executes a scheduled task's body a single time and records the result.
func (r *Runner) runOnce(ctx context.Context, id string, runs *int) {
	t, ok := r.store.Get(id)
	if !ok {
		return
	}
	p, err := r.launch(ctx, t)
	if err != nil {
		r.mark(id, func(t *Task) {
			t.State = StateFailed
			t.Output = err.Error()
		})
		return
	}
	now := time.Now().UTC()
	r.mark(id, func(t *Task) {
		t.State = StateRunning
		t.PID = p.PID()
		t.LastRun = &now
	})
	select {
	case <-ctx.Done():
		p.Stop(stopGrace)
	case <-p.Done():
	}
	code, _ := p.Result()
	*runs++
	r.mark(id, func(t *Task) {
		t.PID = 0
		t.Runs = *runs
		t.LastExit = code
		t.Output = p.Tail()
		if code == 0 {
			t.State = StateExited
		} else {
			t.State = StateFailed
		}
	})
}

// launch starts a task's body under the right runtime and returns the process.
func (r *Runner) launch(ctx context.Context, t *Task) (*proc.Process, error) {
	switch t.Runtime {
	case RuntimePython:
		return r.py.Start(ctx, []byte(t.Body), t.Args)
	case RuntimeBinary:
		return proc.Start(t.Body, t.Args, nil)
	case RuntimeCommand, "":
		shell, flag := "/bin/sh", "-c"
		if runtime.GOOS == "windows" {
			shell, flag = "cmd", "/C"
		}
		return proc.Start(shell, append([]string{flag, t.Body}, t.Args...), nil)
	default:
		return nil, fmt.Errorf("unsupported runtime %q", t.Runtime)
	}
}

func (r *Runner) mark(id string, fn func(*Task)) { r.store.Update(id, fn) }

// sleepCtx waits for d or until ctx is cancelled. It reports false if cancelled.
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
