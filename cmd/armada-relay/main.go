// Command armada-relay is a relay node for a hierarchical fleet topology.
// Agents connect to it instead of the control plane; it forwards their traffic
// upstream (to the control plane or a parent relay) and caches module downloads.
//
// Deploy one per region/segment. Point downstream agents at it with
// ARMADA_SERVER_URL=http://<relay>:8090, and the relay at its upstream with
// ARMADA_RELAY_UPSTREAM. Relays chain: a relay's upstream can be another relay.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SbxTheDead/armada/internal/config"
	"github.com/SbxTheDead/armada/internal/relay"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)
	if err := run(log); err != nil {
		log.Error("relay exited with error", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg := config.LoadRelay()
	rl, err := relay.New(relay.Config{
		Upstream:    cfg.Upstream,
		ModuleCache: cfg.ModuleCache,
		Timeout:     cfg.Timeout,
		Logger:      log,
	})
	if err != nil {
		return err
	}

	srv := &http.Server{Addr: cfg.Addr, Handler: rl.Handler()}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Info("armada-relay listening", "addr", cfg.Addr, "upstream", cfg.Upstream)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutdown signal received")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}
