package memory

// Snapshot persistence turns the in-memory store into a durable one without
// giving up RAM-speed reads and writes. The whole store lives in memory at
// runtime; a background snapshotter serializes it to a single JSON file on an
// interval (only when it actually changed) and once more on graceful shutdown,
// and reloads it on boot. This is the same approach Redis's RDB snapshots take:
// memory is the working set, disk is the durable log.
//
// A hard crash (power loss) loses at most one snapshot interval of writes; a
// clean restart/reboot loses nothing, because shutdown flushes synchronously.

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
)

// snapshot is the on-disk representation of the entire store. Slices (not maps)
// keep the encoding stable and let the credential hashes — which the domain
// types deliberately omit from JSON — be carried explicitly.
type snapshot struct {
	Systems     []*domain.System     `json:"systems,omitempty"`
	JoinTokens  []persistToken       `json:"join_tokens,omitempty"`
	Identities  []persistIdentity    `json:"identities,omitempty"`
	Heartbeats  []*domain.Heartbeat  `json:"heartbeats,omitempty"`
	Inventory   []*domain.Inventory  `json:"inventory,omitempty"`
	Deployments []*domain.Deployment `json:"deployments,omitempty"`
	Services    []*domain.Service    `json:"services,omitempty"`
}

// persistToken carries a JoinToken together with its Hash, which the domain
// type marks json:"-" (never exposed over the API) but which is the store key
// and must survive a restart or every device's join key stops resolving.
type persistToken struct {
	Token *domain.JoinToken `json:"token"`
	Hash  string            `json:"hash"`
}

// persistIdentity carries an AgentIdentity together with its APIKeyHash, also
// json:"-" on the domain type. Without it, every enrolled agent would fail
// authentication after a reload.
type persistIdentity struct {
	Identity   *domain.AgentIdentity `json:"identity"`
	APIKeyHash string                `json:"api_key_hash"`
}

// marshal serializes the whole store to deterministic JSON under a read lock.
// The lock is held across the encode because agent status reports mutate service
// records in place; a concurrent report must not race the encoder. Entries are
// sorted so identical state always produces identical bytes — that is what lets
// the snapshotter skip a disk write when nothing changed.
func (c *core) marshal() ([]byte, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	var snap snapshot
	for _, s := range c.systems {
		snap.Systems = append(snap.Systems, s)
	}
	sort.Slice(snap.Systems, func(i, j int) bool { return snap.Systems[i].ID < snap.Systems[j].ID })
	for hash, t := range c.joinTokens {
		snap.JoinTokens = append(snap.JoinTokens, persistToken{Token: t, Hash: hash})
	}
	sort.Slice(snap.JoinTokens, func(i, j int) bool { return snap.JoinTokens[i].Hash < snap.JoinTokens[j].Hash })
	for _, id := range c.identities {
		snap.Identities = append(snap.Identities, persistIdentity{Identity: id, APIKeyHash: id.APIKeyHash})
	}
	sort.Slice(snap.Identities, func(i, j int) bool {
		return snap.Identities[i].Identity.SystemID < snap.Identities[j].Identity.SystemID
	})
	for _, hb := range c.heartbeats {
		snap.Heartbeats = append(snap.Heartbeats, hb)
	}
	sort.Slice(snap.Heartbeats, func(i, j int) bool { return snap.Heartbeats[i].SystemID < snap.Heartbeats[j].SystemID })
	for _, inv := range c.inventory {
		snap.Inventory = append(snap.Inventory, inv)
	}
	sort.Slice(snap.Inventory, func(i, j int) bool { return snap.Inventory[i].SystemID < snap.Inventory[j].SystemID })
	for _, d := range c.deployments {
		snap.Deployments = append(snap.Deployments, d)
	}
	sort.Slice(snap.Deployments, func(i, j int) bool { return snap.Deployments[i].ID < snap.Deployments[j].ID })
	for _, svc := range c.services {
		snap.Services = append(snap.Services, svc)
	}
	sort.Slice(snap.Services, func(i, j int) bool { return snap.Services[i].ID < snap.Services[j].ID })

	return json.Marshal(snap)
}

// load replaces the store's contents with a snapshot, rebuilding the derived
// api-key index. It reattaches the credential hashes that marshal carried out
// of band.
func (c *core) load(data []byte) error {
	var snap snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	c.systems = make(map[string]*domain.System, len(snap.Systems))
	c.joinTokens = make(map[string]*domain.JoinToken, len(snap.JoinTokens))
	c.identities = make(map[string]*domain.AgentIdentity, len(snap.Identities))
	c.byAPIKey = make(map[string]string, len(snap.Identities))
	c.heartbeats = make(map[string]*domain.Heartbeat, len(snap.Heartbeats))
	c.inventory = make(map[string]*domain.Inventory, len(snap.Inventory))
	c.deployments = make(map[string]*domain.Deployment, len(snap.Deployments))
	c.services = make(map[string]*domain.Service, len(snap.Services))

	for _, s := range snap.Systems {
		if s != nil {
			c.systems[s.ID] = s
		}
	}
	for _, pt := range snap.JoinTokens {
		if pt.Token == nil {
			continue
		}
		pt.Token.Hash = pt.Hash
		c.joinTokens[pt.Hash] = pt.Token
	}
	for _, pi := range snap.Identities {
		if pi.Identity == nil {
			continue
		}
		pi.Identity.APIKeyHash = pi.APIKeyHash
		c.identities[pi.Identity.SystemID] = pi.Identity
		c.byAPIKey[pi.APIKeyHash] = pi.Identity.SystemID
	}
	for _, hb := range snap.Heartbeats {
		if hb != nil {
			c.heartbeats[hb.SystemID] = hb
		}
	}
	for _, inv := range snap.Inventory {
		if inv != nil {
			c.inventory[inv.SystemID] = inv
		}
	}
	for _, d := range snap.Deployments {
		if d != nil {
			c.deployments[d.ID] = d
		}
	}
	for _, svc := range snap.Services {
		if svc != nil {
			// Reported runtime state does not survive the control plane's
			// restart: the agent owns it and re-reports on its next status
			// push. What must survive is the operator's intent (Desired).
			c.services[svc.ID] = svc
		}
	}
	return nil
}

// counts is a small summary logged after a restore so the operator can see the
// fleet came back.
type counts struct{ Systems, Tokens, Deployments, Services int }

func (c *core) counts() counts {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return counts{
		Systems:     len(c.systems),
		Tokens:      len(c.joinTokens),
		Deployments: len(c.deployments),
		Services:    len(c.services),
	}
}

// Snapshotter persists a DB to a single file: load on boot, flush on an
// interval and on shutdown. It writes only when the serialized state changed,
// so an idle fleet does no disk I/O beyond the first snapshot.
type Snapshotter struct {
	db       *DB
	path     string
	interval time.Duration
	log      *slog.Logger
	lastSum  [32]byte
}

// NewSnapshotter binds a snapshotter to a DB and a file path. interval bounds
// how much recent state a hard crash can lose; a clean shutdown loses nothing.
func NewSnapshotter(db *DB, path string, interval time.Duration, log *slog.Logger) *Snapshotter {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	if log == nil {
		log = slog.Default()
	}
	return &Snapshotter{db: db, path: path, interval: interval, log: log}
}

// Load restores state from the snapshot file into the store. A missing file is
// a fresh start, not an error. A corrupt file is moved aside (…\.corrupt) so
// the server still boots instead of wedging on unreadable state.
func (s *Snapshotter) Load() error {
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		s.log.Info("no existing state file; starting with an empty fleet", "path", s.path)
		return nil
	}
	if err != nil {
		return fmt.Errorf("read state file: %w", err)
	}
	if len(data) == 0 {
		return nil
	}
	if err := s.db.core.load(data); err != nil {
		bak := s.path + ".corrupt"
		if renameErr := os.Rename(s.path, bak); renameErr != nil {
			return fmt.Errorf("state file unreadable and could not be moved aside: %w", err)
		}
		s.log.Error("state file unreadable; moved aside and starting empty", "path", s.path, "backup", bak, "err", err)
		return nil
	}
	s.lastSum = sha256.Sum256(data)
	n := s.db.core.counts()
	s.log.Info("fleet state restored", "path", s.path,
		"systems", n.Systems, "join_tokens", n.Tokens, "deployments", n.Deployments, "services", n.Services)
	return nil
}

// Flush writes the current state to disk if it changed since the last write.
// The write is atomic (temp file in the same directory, then rename) so a crash
// mid-write can never truncate the live snapshot. Reports whether it wrote.
func (s *Snapshotter) Flush() (bool, error) {
	data, err := s.db.core.marshal()
	if err != nil {
		return false, fmt.Errorf("serialize state: %w", err)
	}
	sum := sha256.Sum256(data)
	if sum == s.lastSum {
		return false, nil // unchanged since last flush; skip the write
	}
	if err := writeFileAtomic(s.path, data); err != nil {
		return false, err
	}
	s.lastSum = sum
	return true, nil
}

// Run flushes on every interval tick until ctx is canceled. The caller is
// responsible for a final Flush after draining connections (see the server's
// shutdown path) so shutdown persistence is deterministic rather than racing
// this goroutine's exit.
func (s *Snapshotter) Run(ctx context.Context) {
	t := time.NewTicker(s.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if wrote, err := s.Flush(); err != nil {
				s.log.Error("state snapshot failed", "path", s.path, "err", err)
			} else if wrote {
				s.log.Debug("state snapshot written", "path", s.path)
			}
		}
	}
}

// writeFileAtomic writes data to path via a temp file and a rename, creating the
// parent directory if needed. os.Rename replaces the destination atomically on
// both POSIX and Windows (MoveFileEx with replace-existing).
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".armada-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("sync temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace state file: %w", err)
	}
	return nil
}
