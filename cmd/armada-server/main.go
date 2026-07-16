// Command armada-server is the control-plane API for the fleet-management
// platform. It exposes the operator REST API and the agent ingestion API.
//
// This scaffold uses the in-memory store by default so it runs with zero
// external dependencies; set ARMADA_DATABASE_URL to point at PostgreSQL once
// the pgx adapter is wired in (see internal/store).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SbxTheDead/armada/internal/config"
	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/eventbus"
	"github.com/SbxTheDead/armada/internal/httpapi"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/store/memory"
	"github.com/SbxTheDead/armada/internal/wire"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(log)

	if err := run(log); err != nil {
		log.Error("server exited with error", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg := config.LoadServer()

	// Persistence. The in-memory store is the default backend; production may
	// swap in the PostgreSQL adapter behind the same interfaces. Set
	// ARMADA_STATE_FILE to keep the RAM store durable across restarts/reboots:
	// state is served from memory but snapshotted to that file and reloaded on
	// boot, so the fleet survives a reboot without giving up RAM speed.
	db := memory.New()
	if cfg.DatabaseURL != "" {
		log.Warn("ARMADA_DATABASE_URL set but the PostgreSQL adapter is not yet wired; using in-memory store")
	}

	var snapshotter *memory.Snapshotter
	if cfg.StateFile != "" {
		snapshotter = memory.NewSnapshotter(db, cfg.StateFile, cfg.SnapshotInterval, log)
		if err := snapshotter.Load(); err != nil {
			return fmt.Errorf("load persisted state: %w", err)
		}
		log.Info("durable state enabled", "path", cfg.StateFile, "snapshot_interval", cfg.SnapshotInterval)
	} else {
		log.Warn("no ARMADA_STATE_FILE set; fleet state is in-memory only and is lost on restart")
	}

	// Push hub: wakes agents the instant a task is created (SSE). Zero-dep,
	// single-node; swap for a broker adapter behind the same Notifier interface
	// for multi-node scale.
	hub := eventbus.New()

	fleet := service.NewFleet(db.Systems, db.JoinTokens, db.Identities, db.Telemetry, db.Work, service.Options{
		Notifier:          hub,
		HeartbeatInterval: cfg.HeartbeatInterval,
		MaxRetries:        cfg.TaskRetries,
		BackoffBase:       cfg.TaskBackoffBase,
		BackoffMax:        cfg.TaskBackoffMax,
	})

	srv := httpapi.New(httpapi.Config{
		Fleet:          fleet,
		Logger:         log,
		OperatorToken:  os.Getenv("ARMADA_OPERATOR_TOKEN"),
		AgentDistDir:   cfg.AgentDistDir,
		ModuleDir:      cfg.ModuleDir,
		JoinWebhookURL: cfg.JoinWebhookURL,
		Events:         hub,
	})
	warnIfNoAgents(log, cfg.AgentDistDir)

	httpServer := &http.Server{
		Addr:         cfg.Addr,
		Handler:      srv.Handler(),
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	// Graceful shutdown on SIGINT/SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Background snapshotter: periodic durable flushes while running. The final
	// flush happens explicitly in the shutdown path below so it is deterministic
	// (after connections drain) rather than racing this goroutine.
	if snapshotter != nil {
		go snapshotter.Run(ctx)
	}

	// Optional custom binary protocol listener for the high-frequency agent
	// channel (auth + heartbeat), alongside REST.
	if cfg.WireAddr != "" {
		ln, err := net.Listen("tcp", cfg.WireAddr)
		if err != nil {
			return fmt.Errorf("wire listen: %w", err)
		}
		go func() {
			log.Info("armada-server wire protocol listening", "addr", cfg.WireAddr)
			if err := wire.Serve(ctx, ln, wireHandler{fleet}, log); err != nil {
				log.Error("wire server error", "err", err)
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("armada-server listening", "addr", cfg.Addr)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		if snapshotter != nil {
			if _, ferr := snapshotter.Flush(); ferr != nil {
				log.Error("final state flush failed", "err", ferr)
			}
		}
		return err
	case <-ctx.Done():
		log.Info("shutdown signal received, draining connections")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		err := httpServer.Shutdown(shutdownCtx)
		if snapshotter != nil {
			if _, ferr := snapshotter.Flush(); ferr != nil {
				log.Error("final state flush failed", "path", cfg.StateFile, "err", ferr)
			} else {
				log.Info("fleet state persisted", "path", cfg.StateFile)
			}
		}
		return err
	}
}

// wireHandler adapts the Fleet service to the binary-protocol Handler interface,
// keeping the wire package free of service/domain imports.
type wireHandler struct{ fleet *service.Fleet }

func (h wireHandler) Authenticate(apiKey string) (systemID, tenantID string, err error) {
	id, err := h.fleet.AuthenticateAgent(context.Background(), apiKey)
	if err != nil {
		return "", "", err
	}
	return id.SystemID, id.TenantID, nil
}

func (h wireHandler) RecordHeartbeat(tenantID, systemID string, hb wire.Heartbeat) error {
	return h.fleet.RecordHeartbeat(context.Background(), tenantID, &domain.Heartbeat{
		SystemID:     systemID,
		AgentVersion: hb.AgentVersion,
		Uptime:       hb.Uptime,
		Problem:      hb.Problem,
		Message:      hb.Message,
		Metrics: domain.Metrics{
			CPUPercent:     hb.Metrics.CPUPercent,
			MemUsedBytes:   hb.Metrics.MemUsedBytes,
			MemTotalBytes:  hb.Metrics.MemTotalBytes,
			DiskUsedBytes:  hb.Metrics.DiskUsedBytes,
			DiskTotalBytes: hb.Metrics.DiskTotalBytes,
			Load1:          hb.Metrics.Load1,
			NetRxBytes:     hb.Metrics.NetRxBytes,
			NetTxBytes:     hb.Metrics.NetTxBytes,
			TempCelsius:    hb.Metrics.TempCelsius,
		},
	})
}

// warnIfNoAgents logs a hint at startup if the agent distribution directory has
// no binaries, since /manage installers will fail until it is populated.
func warnIfNoAgents(log *slog.Logger, dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		log.Warn("no agent binaries to serve; run 'make agents' so /manage can install devices",
			"dist_dir", dir)
	}
}
