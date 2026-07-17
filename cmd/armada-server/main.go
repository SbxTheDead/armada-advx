// Command armada-server is the control-plane API for the fleet-management
// platform. It exposes the operator REST API and the agent ingestion API.
//
// This scaffold uses the in-memory store by default so it runs with zero
// external dependencies; set ARMADA_DATABASE_URL to point at PostgreSQL once
// the pgx adapter is wired in (see internal/store).
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SbxTheDead/armada/internal/banner"
	"github.com/SbxTheDead/armada/internal/config"
	"github.com/SbxTheDead/armada/internal/dispatch"
	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/eventbus"
	"github.com/SbxTheDead/armada/internal/httpapi"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/store/memory"
	"github.com/SbxTheDead/armada/internal/tlsca"
	"github.com/SbxTheDead/armada/internal/wire"
)

func main() {
	// Evil startup banner on stderr, so stdout stays pure JSON logs. Operator-
	// facing only; the agent never prints this.
	banner.Show(os.Stderr, "control plane")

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

	// Encrypted transport. TLS is what gives both channels confidentiality,
	// integrity, and peer authentication; the binary wire format carries no
	// security properties of its own.
	tlsCfg, ca, err := setupTLS(cfg, log)
	if err != nil {
		return err
	}

	// Push hub: wakes agents the instant their desired services change (SSE).
	// Zero-dep and single-node on its own; with ARMADA_NATS_URL the same wakes
	// fan across every control-plane node behind the identical Notifier
	// interface.
	hub := eventbus.New()
	var notifier service.Notifier = hub
	if cfg.NATSURL != "" {
		bridge, err := dispatch.Connect(cfg.NATSURL, cfg.NATSSubjectPrefix, hub, log)
		if err != nil {
			return fmt.Errorf("service dispatch: %w", err)
		}
		defer bridge.Close()
		notifier = bridge
		log.Info("service dispatch: NATS (multi-node)",
			"url", cfg.NATSURL, "subject_prefix", cfg.NATSSubjectPrefix)
	} else {
		log.Info("service dispatch: in-process push hub (single node)")
	}

	fleet := service.NewFleet(db.Systems, db.JoinTokens, db.Identities, db.Telemetry, db.Deploys, service.Options{
		Notifier:          notifier,
		HeartbeatInterval: cfg.HeartbeatInterval,
	})

	srv := httpapi.New(httpapi.Config{
		Fleet:             fleet,
		Logger:            log,
		OperatorToken:     os.Getenv("ARMADA_OPERATOR_TOKEN"),
		AgentDistDir:      cfg.AgentDistDir,
		ModuleDir:         cfg.ModuleDir,
		ProcTitleConfig:   cfg.ProcTitleConfig,
		AutoDeployConfig:  cfg.AutoDeployConfig,
		JoinWebhookURL:    cfg.JoinWebhookURL,
		Events:            hub,
		CA:                ca,
		RequireClientCert: cfg.TLSRequireClientCert,
	})
	warnIfNoAgents(log, cfg.AgentDistDir)

	// Join keys are not required right now: any device can enroll without one.
	// Make that impossible to miss in the logs so it can't quietly reach
	// production. Re-require keys by restoring the empty-token rejection in
	// httpapi.handleJoin.
	log.Warn("OPEN ENROLLMENT: join keys are NOT required; any device that can reach this server will be enrolled")

	httpServer := &http.Server{
		Addr:         cfg.Addr,
		Handler:      srv.Handler(),
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
		TLSConfig:    tlsCfg,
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

	// Auto-deploy reconciler: keeps a deployment running for every module in the
	// manifest, on every matching device, so operators never call `deploy` by
	// hand and newly-enrolled devices pick up the modules on the next tick.
	if srv.AutoDeployEnabled() {
		go runAutoDeploy(ctx, srv, cfg.AutoDeployInterval, log)
	}

	// Optional custom binary protocol listener for the high-frequency agent
	// channel (auth + heartbeat), alongside REST. It is TLS-wrapped whenever
	// REST is, so the two channels have identical security properties.
	if cfg.WireAddr != "" {
		ln, err := net.Listen("tcp", cfg.WireAddr)
		if err != nil {
			return fmt.Errorf("wire listen: %w", err)
		}
		if tlsCfg != nil {
			ln = tls.NewListener(ln, tlsCfg)
		}
		go func() {
			log.Info("armada-server wire protocol listening",
				"addr", cfg.WireAddr, "tls", tlsCfg != nil, "mtls", cfg.TLSRequireClientCert)
			if err := wire.Serve(ctx, ln, wireHandler{fleet}, log,
				wire.Options{RequireClientCert: cfg.TLSRequireClientCert}); err != nil {
				log.Error("wire server error", "err", err)
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		scheme := "http"
		if tlsCfg != nil {
			scheme = "https"
		}
		log.Info("armada-server listening",
			"addr", cfg.Addr, "scheme", scheme, "mtls", cfg.TLSRequireClientCert)
		// Certificates come from TLSConfig, so the paths here are empty.
		serve := httpServer.ListenAndServe
		if tlsCfg != nil {
			serve = func() error { return httpServer.ListenAndServeTLS("", "") }
		}
		if err := serve(); err != nil && !errors.Is(err, http.ErrServerClosed) {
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

// setupTLS resolves the control plane's TLS material and returns the listener
// configuration plus the CA used to issue agent client certificates at join.
// It returns (nil, nil, nil) when TLS is not configured.
//
// Material comes either from ARMADA_TLS_DIR — provisioned on first boot and
// reused thereafter — or from explicit cert/key/CA paths for operators with
// their own PKI. Explicit paths win over the directory.
func setupTLS(cfg config.Server, log *slog.Logger) (*tls.Config, *tlsca.CA, error) {
	if !cfg.TLSEnabled() {
		if cfg.TLSRequireClientCert {
			return nil, nil, errors.New("ARMADA_TLS_REQUIRE_CLIENT_CERT is set but TLS is not configured; set ARMADA_TLS_DIR (or ARMADA_TLS_CERT/ARMADA_TLS_KEY)")
		}
		log.Warn("TLS is not configured: agent and operator traffic is UNENCRYPTED. Set ARMADA_TLS_DIR to enable it")
		return nil, nil, nil
	}

	files := tlsca.Files{
		CACert:     cfg.TLSCACert,
		CAKey:      cfg.TLSCAKey,
		ServerCert: cfg.TLSCert,
		ServerKey:  cfg.TLSKey,
	}
	if cfg.TLSDir != "" {
		provisioned, err := tlsca.EnsureFiles(cfg.TLSDir, cfg.TLSHosts, cfg.TLSCATTL, cfg.TLSCertTTL)
		if err != nil {
			return nil, nil, fmt.Errorf("provision TLS material: %w", err)
		}
		log.Info("TLS material ready", "dir", cfg.TLSDir, "hosts", cfg.TLSHosts)
		// Explicit settings override the provisioned defaults.
		if files.CACert == "" {
			files.CACert = provisioned.CACert
		}
		if files.CAKey == "" {
			files.CAKey = provisioned.CAKey
		}
		if files.ServerCert == "" {
			files.ServerCert = provisioned.ServerCert
		}
		if files.ServerKey == "" {
			files.ServerKey = provisioned.ServerKey
		}
	}
	if files.ServerCert == "" || files.ServerKey == "" {
		return nil, nil, errors.New("TLS requires both ARMADA_TLS_CERT and ARMADA_TLS_KEY (or ARMADA_TLS_DIR)")
	}

	certPEM, err := os.ReadFile(files.ServerCert)
	if err != nil {
		return nil, nil, fmt.Errorf("read server certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(files.ServerKey)
	if err != nil {
		return nil, nil, fmt.Errorf("read server key: %w", err)
	}

	// The CA doubles as the client-certificate trust anchor and, when its key is
	// present, as the issuer for joining agents.
	var caCertPEM []byte
	if files.CACert != "" {
		if caCertPEM, err = os.ReadFile(files.CACert); err != nil {
			return nil, nil, fmt.Errorf("read CA certificate: %w", err)
		}
	}
	var ca *tlsca.CA
	if files.CACert != "" && files.CAKey != "" {
		if ca, err = tlsca.LoadCAFiles(files.CACert, files.CAKey); err != nil {
			return nil, nil, fmt.Errorf("load CA: %w", err)
		}
	}
	if cfg.TLSRequireClientCert {
		if ca == nil {
			return nil, nil, errors.New("mTLS requires a CA certificate and key so agents can be issued client certificates at join (ARMADA_TLS_DIR, or ARMADA_TLS_CA_CERT + ARMADA_TLS_CA_KEY)")
		}
		log.Info("mTLS enforced: agents must present a client certificate matching their system")
	}

	tlsCfg, err := tlsca.ServerTLS(certPEM, keyPEM, caCertPEM)
	if err != nil {
		return nil, nil, err
	}
	return tlsCfg, ca, nil
}

// wireHandler adapts the Fleet service to the binary-protocol Handler interface,
// keeping the wire package free of service/domain imports.
type wireHandler struct{ fleet *service.Fleet }

func (h wireHandler) Authenticate(apiKey string) (systemID string, err error) {
	id, err := h.fleet.AuthenticateAgent(context.Background(), apiKey)
	if err != nil {
		return "", err
	}
	return id.SystemID, nil
}

func (h wireHandler) RecordHeartbeat(systemID string, hb wire.Heartbeat) error {
	return h.fleet.RecordHeartbeat(context.Background(), &domain.Heartbeat{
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

// runAutoDeploy reconciles auto-deployments at startup and then on an interval
// until the context is cancelled. Each pass is idempotent, so a steady state is
// a no-op; a new device or a new module is picked up on the next tick.
func runAutoDeploy(ctx context.Context, srv *httpapi.Server, interval time.Duration, log *slog.Logger) {
	if interval <= 0 {
		interval = 20 * time.Second
	}
	reconcile := func() {
		if err := srv.ReconcileAutoDeploys(ctx); err != nil {
			log.Warn("auto-deploy reconcile failed", "err", err)
		}
	}
	reconcile() // once at startup
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcile()
		}
	}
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
