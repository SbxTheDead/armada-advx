package memory

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
)

// TestSnapshotRoundTrip verifies that a fully-populated store survives a
// save-to-disk / load-into-a-fresh-store cycle, including the credential hashes
// that the domain types omit from JSON (JoinToken.Hash, AgentIdentity.APIKeyHash)
// and the derived api-key lookup index. Those are exactly what a reboot must
// keep, or every enrolled agent and every device's join key would break.
func TestSnapshotRoundTrip(t *testing.T) {
	ctx := context.Background()
	src := New()
	now := time.Now().UTC().Truncate(time.Second)

	if err := src.Systems.Create(ctx, &domain.System{
		ID: "sys-1", Name: "edge-cam-01", FQDN: "cam01.acme",
		MachineID: "m-abc", Region: "eu-west", Tags: []string{"iot", "camera"},
		Lifecycle: domain.LifecycleEnrolled, Health: domain.HealthHealthy,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("create system: %v", err)
	}
	if err := src.JoinTokens.Create(ctx, &domain.JoinToken{
		ID: "jt-1", Name: "fleet", Hash: "join-hash-xyz",
		Region: "eu-west", Approval: domain.ApprovalAuto, CreatedAt: now,
	}); err != nil {
		t.Fatalf("create token: %v", err)
	}
	if err := src.Identities.Create(ctx, &domain.AgentIdentity{
		SystemID: "sys-1", APIKeyHash: "api-hash-123", CreatedAt: now,
	}); err != nil {
		t.Fatalf("create identity: %v", err)
	}
	if err := src.Telemetry.AppendHeartbeat(ctx, &domain.Heartbeat{
		SystemID: "sys-1", AgentVersion: "1.0.0", Uptime: 42, SentAt: now,
		Metrics: domain.Metrics{CPUPercent: 12.5, MemUsedBytes: 100, MemTotalBytes: 200},
	}); err != nil {
		t.Fatalf("append heartbeat: %v", err)
	}
	dep := &domain.Deployment{ID: "dep-1", Module: "ftp", Runtime: domain.RuntimeNative, Total: 1, CreatedAt: now}
	if err := src.Deploys.CreateDeployment(ctx, dep); err != nil {
		t.Fatalf("create deployment: %v", err)
	}
	if err := src.Deploys.CreateService(ctx, &domain.Service{
		ID: "svc-1", DeploymentID: "dep-1", SystemID: "sys-1",
		Module: "ftp", Runtime: domain.RuntimeNative,
		Desired: true, State: domain.ServiceRunning, CreatedAt: now,
	}); err != nil {
		t.Fatalf("create service: %v", err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "state.json")
	snap := NewSnapshotter(src, path, time.Second, nil)

	wrote, err := snap.Flush()
	if err != nil || !wrote {
		t.Fatalf("first flush: wrote=%v err=%v", wrote, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("state file not written: %v", err)
	}

	// A second flush with no changes must not rewrite the file.
	if wrote, err := snap.Flush(); err != nil || wrote {
		t.Fatalf("idempotent flush: wrote=%v err=%v (expected no write)", wrote, err)
	}

	// Load into a brand-new store, as a reboot would.
	dst := New()
	loader := NewSnapshotter(dst, path, time.Second, nil)
	if err := loader.Load(); err != nil {
		t.Fatalf("load: %v", err)
	}

	gotSys, err := dst.Systems.Get(ctx, "sys-1")
	if err != nil || gotSys.Name != "edge-cam-01" || gotSys.MachineID != "m-abc" {
		t.Fatalf("system not restored: %+v err=%v", gotSys, err)
	}
	// Machine-id dedupe must still resolve after restore.
	if _, err := dst.Systems.GetByMachineID(ctx, "m-abc"); err != nil {
		t.Fatalf("machine-id index not restored: %v", err)
	}
	// Join key must still resolve by its hash.
	gotTok, err := dst.JoinTokens.GetByHash(ctx, "join-hash-xyz")
	if err != nil || gotTok.ID != "jt-1" {
		t.Fatalf("join token not restored by hash: %+v err=%v", gotTok, err)
	}
	// Agent auth must still resolve by api-key hash.
	gotID, err := dst.Identities.GetByAPIKeyHash(ctx, "api-hash-123")
	if err != nil || gotID.SystemID != "sys-1" {
		t.Fatalf("identity not restored by api-key hash: %+v err=%v", gotID, err)
	}
	gotHB, err := dst.Telemetry.LatestHeartbeat(ctx, "sys-1")
	if err != nil || gotHB.Metrics.CPUPercent != 12.5 {
		t.Fatalf("heartbeat not restored: %+v err=%v", gotHB, err)
	}
	// The operator's intent must survive a restart, so the agent is still told
	// to keep this module running after the control plane comes back.
	gotSvc, err := dst.Deploys.GetService(ctx, "svc-1")
	if err != nil || gotSvc.Module != "ftp" || !gotSvc.Desired {
		t.Fatalf("service not restored: %+v err=%v", gotSvc, err)
	}
	if _, err := dst.Deploys.GetDeployment(ctx, "dep-1"); err != nil {
		t.Fatalf("deployment not restored: %v", err)
	}
}

// TestSnapshotLoadMissingFile is a fresh start, not an error.
func TestSnapshotLoadMissingFile(t *testing.T) {
	db := New()
	snap := NewSnapshotter(db, filepath.Join(t.TempDir(), "does-not-exist.json"), time.Second, nil)
	if err := snap.Load(); err != nil {
		t.Fatalf("missing file should not error: %v", err)
	}
}

// TestSnapshotLoadCorruptFile moves a bad file aside and boots empty.
func TestSnapshotLoadCorruptFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := os.WriteFile(path, []byte("{not valid json"), 0o644); err != nil {
		t.Fatal(err)
	}
	db := New()
	snap := NewSnapshotter(db, path, time.Second, nil)
	if err := snap.Load(); err != nil {
		t.Fatalf("corrupt file should not block boot: %v", err)
	}
	if _, err := os.Stat(path + ".corrupt"); err != nil {
		t.Fatalf("corrupt file should be moved aside: %v", err)
	}
}
