package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/SbxTheDead/armada/internal/brain"
	"github.com/SbxTheDead/armada/internal/factory"
)

// Config configures a daemon instance. Every field has a sane default so the
// zero value (plus a logger) is a working personal daemon.
type Config struct {
	Addr              string // loopback listen address for the local API
	StatePath         string // task state file (defaults to ~/.armada/tasks.json)
	PythonInterpreter string // override for python-runtime tasks
	Version           string
}

// DefaultStatePath is where the daemon keeps your tasks: under your home
// directory, readable only by you. Your data stays on your machine.
func DefaultStatePath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "armada-tasks.json"
	}
	return filepath.Join(home, ".armada", "tasks.json")
}

// Run boots the daemon and blocks until ctx is cancelled: it loads your tasks,
// brings services and schedules back to life exactly where they left off, and
// serves the local API. Nothing here reaches the network.
func Run(ctx context.Context, cfg Config, log *slog.Logger) error {
	if cfg.Addr == "" {
		cfg.Addr = "127.0.0.1:8099"
	}
	if cfg.StatePath == "" {
		cfg.StatePath = DefaultStatePath()
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}

	store, err := OpenStore(cfg.StatePath)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	log.Info("state loaded", "path", cfg.StatePath, "tasks", len(store.List()))

	runner := NewRunner(store, cfg.PythonInterpreter, log)
	runner.Start(ctx)
	defer runner.StopAll()

	// The brain is optional: no model configured means add/ls/rm still work, only
	// the plain-language `armada do` needs it.
	b, err := brain.FromEnv()
	if err != nil {
		log.Warn("brain disabled", "err", err)
	}
	log.Info("brain", "provider", b.Provider())

	// The factory writes and verifies whole sites on its own; its output lives
	// next to the state file under factory/.
	factoryMgr := factory.NewManager(filepath.Join(filepath.Dir(cfg.StatePath), "factory"), factory.LLMFromEnv())

	api := NewAPI(store, runner, b, factoryMgr, cfg.Version, time.Now().UTC())
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	// Bind loopback explicitly so the daemon can never be reached off-box.
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Addr, err)
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("armada personal daemon ready", "api", cfg.Addr)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting down; stopping tasks")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
