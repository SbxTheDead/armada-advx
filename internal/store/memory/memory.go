// Package memory is an in-process implementation of the store ports. It is the
// default backend for local development and the substrate for unit tests: no
// external services, deterministic, and safe for concurrent use. Production
// deployments swap in the PostgreSQL adapter behind the same interfaces.
//
// One type cannot implement Create for both SystemStore and JoinTokenStore, so
// the backend is a shared data core (`core`) fronted by small adapter types,
// one per port. All adapters share the same mutex and maps.
package memory

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/store"
)

// core holds the actual data behind one lock. The fleet is small (hosts, not
// events) so coarse locking is appropriate.
type core struct {
	mu          sync.RWMutex
	systems     map[string]*domain.System        // key: id
	joinTokens  map[string]*domain.JoinToken     // key: hash
	identities  map[string]*domain.AgentIdentity // key: systemID
	byAPIKey    map[string]string                // apiKeyHash -> systemID
	heartbeats  map[string]*domain.Heartbeat     // key: systemID (latest only)
	inventory   map[string]*domain.Inventory     // key: systemID
	deployments map[string]*domain.Deployment    // key: id
	services    map[string]*domain.Service       // key: id
}

// DB is the set of port adapters returned by New. Wire each field into the
// service that needs it.
type DB struct {
	Systems    *SystemStore
	JoinTokens *JoinTokenStore
	Identities *IdentityStore
	Telemetry  *TelemetryStore
	Deploys    *DeployStore

	// core is the shared data backing every adapter. It is exposed to the
	// snapshot persistence layer (persist.go) so the whole store can be
	// serialized and restored as one consistent unit.
	core *core
}

// New constructs an initialised in-memory DB.
func New() *DB {
	c := &core{
		systems:     make(map[string]*domain.System),
		joinTokens:  make(map[string]*domain.JoinToken),
		identities:  make(map[string]*domain.AgentIdentity),
		byAPIKey:    make(map[string]string),
		heartbeats:  make(map[string]*domain.Heartbeat),
		inventory:   make(map[string]*domain.Inventory),
		deployments: make(map[string]*domain.Deployment),
		services:    make(map[string]*domain.Service),
	}
	return &DB{
		Systems:    &SystemStore{c},
		JoinTokens: &JoinTokenStore{c},
		Identities: &IdentityStore{c},
		Telemetry:  &TelemetryStore{c},
		Deploys:    &DeployStore{c},
		core:       c,
	}
}

// --- SystemStore ---

type SystemStore struct{ c *core }

var _ store.SystemStore = (*SystemStore)(nil)

func (s *SystemStore) Create(ctx context.Context, sys *domain.System) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	// Create does not reject on FQDN. A device's identity is its machine id, which
	// the enrollment layer resolves (dedupe or create) before Create is ever
	// reached; the FQDN is only a weak, non-unique hint — distinct hosts can share
	// a hostname, and many report none at all. An FQDN-uniqueness guard here used
	// to block same-hostname machines and every second FQDN-less device (an empty
	// FQDN matched an empty FQDN) from enrolling at all.
	cp := *sys
	s.c.systems[sys.ID] = &cp
	return nil
}

func (s *SystemStore) Get(ctx context.Context, id string) (*domain.System, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	sys, ok := s.c.systems[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *sys
	return &cp, nil
}

func (s *SystemStore) GetByFQDN(ctx context.Context, fqdn string) (*domain.System, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	for _, sys := range s.c.systems {
		if strings.EqualFold(sys.FQDN, fqdn) {
			cp := *sys
			return &cp, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *SystemStore) GetByMachineID(ctx context.Context, machineID string) (*domain.System, error) {
	if machineID == "" {
		return nil, domain.ErrNotFound
	}
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	for _, sys := range s.c.systems {
		if sys.MachineID == machineID {
			cp := *sys
			return &cp, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *SystemStore) List(ctx context.Context, f store.SystemFilter) ([]*domain.System, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()

	var out []*domain.System
	for _, sys := range s.c.systems {
		if !matches(sys, f) {
			continue
		}
		cp := *sys
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return paginate(out, f.Offset, f.Limit), nil
}

func (s *SystemStore) Update(ctx context.Context, sys *domain.System) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if _, ok := s.c.systems[sys.ID]; !ok {
		return domain.ErrNotFound
	}
	cp := *sys
	s.c.systems[sys.ID] = &cp
	return nil
}

func matches(sys *domain.System, f store.SystemFilter) bool {
	if f.Project != "" && sys.Project != f.Project {
		return false
	}
	if f.Region != "" && sys.Region != f.Region {
		return false
	}
	if f.Environment != "" && sys.Environment != f.Environment {
		return false
	}
	if f.Provider != "" && sys.Provider != f.Provider {
		return false
	}
	if f.Lifecycle != "" && sys.Lifecycle != f.Lifecycle {
		return false
	}
	if f.Health != "" && sys.Health != f.Health {
		return false
	}
	if f.Arch != "" && sys.Arch != f.Arch {
		return false
	}
	if f.OS != "" && !strings.Contains(strings.ToLower(sys.OS), strings.ToLower(f.OS)) {
		return false
	}
	if f.Tag != "" && !containsTag(sys.Tags, f.Tag) {
		return false
	}
	for _, tag := range f.Tags {
		if !containsTag(sys.Tags, tag) {
			return false
		}
	}
	return true
}

func containsTag(tags []string, want string) bool {
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}

func paginate[T any](items []T, offset, limit int) []T {
	if offset < 0 {
		offset = 0
	}
	if offset >= len(items) {
		return []T{}
	}
	items = items[offset:]
	if limit > 0 && limit < len(items) {
		items = items[:limit]
	}
	return items
}

// --- JoinTokenStore ---

type JoinTokenStore struct{ c *core }

var _ store.JoinTokenStore = (*JoinTokenStore)(nil)

func (s *JoinTokenStore) Create(ctx context.Context, t *domain.JoinToken) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	cp := *t
	s.c.joinTokens[t.Hash] = &cp
	return nil
}

func (s *JoinTokenStore) GetByHash(ctx context.Context, hash string) (*domain.JoinToken, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	t, ok := s.c.joinTokens[hash]
	if !ok {
		return nil, domain.ErrJoinToken
	}
	cp := *t
	return &cp, nil
}

func (s *JoinTokenStore) GetByID(ctx context.Context, id string) (*domain.JoinToken, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	for _, t := range s.c.joinTokens {
		if t.ID == id {
			cp := *t
			return &cp, nil
		}
	}
	return nil, domain.ErrNotFound
}

func (s *JoinTokenStore) List(ctx context.Context) ([]*domain.JoinToken, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	var out []*domain.JoinToken
	for _, t := range s.c.joinTokens {
		cp := *t
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

func (s *JoinTokenStore) Update(ctx context.Context, t *domain.JoinToken) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if _, ok := s.c.joinTokens[t.Hash]; !ok {
		return domain.ErrNotFound
	}
	cp := *t
	s.c.joinTokens[t.Hash] = &cp
	return nil
}

// --- IdentityStore ---

type IdentityStore struct{ c *core }

var _ store.IdentityStore = (*IdentityStore)(nil)

func (s *IdentityStore) Create(ctx context.Context, id *domain.AgentIdentity) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	cp := *id
	s.c.identities[id.SystemID] = &cp
	s.c.byAPIKey[id.APIKeyHash] = id.SystemID
	return nil
}

func (s *IdentityStore) GetBySystem(ctx context.Context, systemID string) (*domain.AgentIdentity, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	id, ok := s.c.identities[systemID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *id
	return &cp, nil
}

func (s *IdentityStore) GetByAPIKeyHash(ctx context.Context, hash string) (*domain.AgentIdentity, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	key, ok := s.c.byAPIKey[hash]
	if !ok {
		return nil, domain.ErrUnauthorized
	}
	id, ok := s.c.identities[key]
	if !ok {
		return nil, domain.ErrUnauthorized
	}
	cp := *id
	return &cp, nil
}

// --- DeployStore ---

type DeployStore struct{ c *core }

var _ store.DeployStore = (*DeployStore)(nil)

func (s *DeployStore) CreateDeployment(ctx context.Context, d *domain.Deployment) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	cp := *d
	s.c.deployments[d.ID] = &cp
	return nil
}

func (s *DeployStore) GetDeployment(ctx context.Context, id string) (*domain.Deployment, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	d, ok := s.c.deployments[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *d
	return &cp, nil
}

func (s *DeployStore) ListDeployments(ctx context.Context) ([]*domain.Deployment, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	var out []*domain.Deployment
	for _, d := range s.c.deployments {
		cp := *d
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out, nil
}

func (s *DeployStore) UpdateDeployment(ctx context.Context, d *domain.Deployment) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if _, ok := s.c.deployments[d.ID]; !ok {
		return domain.ErrNotFound
	}
	cp := *d
	s.c.deployments[d.ID] = &cp
	return nil
}

func (s *DeployStore) CreateService(ctx context.Context, svc *domain.Service) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	cp := *svc
	s.c.services[svc.ID] = &cp
	return nil
}

func (s *DeployStore) GetService(ctx context.Context, id string) (*domain.Service, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	svc, ok := s.c.services[id]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *svc
	return &cp, nil
}

func (s *DeployStore) ListServicesByDeployment(ctx context.Context, deploymentID string) ([]*domain.Service, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	var out []*domain.Service
	for _, svc := range s.c.services {
		if svc.DeploymentID == deploymentID {
			cp := *svc
			out = append(out, &cp)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ListForSystem returns the services a device needs to act on: everything it
// must keep running, plus the ones it must still wind down (un-desired but not
// yet confirmed stopped). Services it has already reported stopped are omitted —
// there is nothing left for the agent to do about them.
func (s *DeployStore) ListForSystem(ctx context.Context, systemID string) ([]*domain.Service, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	var out []*domain.Service
	for _, svc := range s.c.services {
		if svc.SystemID != systemID {
			continue
		}
		if !svc.Desired && svc.State == domain.ServiceStopped {
			continue
		}
		cp := *svc
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (s *DeployStore) UpdateService(ctx context.Context, svc *domain.Service) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	if _, ok := s.c.services[svc.ID]; !ok {
		return domain.ErrNotFound
	}
	cp := *svc
	s.c.services[svc.ID] = &cp
	return nil
}

// --- TelemetryStore ---

type TelemetryStore struct{ c *core }

var _ store.TelemetryStore = (*TelemetryStore)(nil)

func (s *TelemetryStore) AppendHeartbeat(ctx context.Context, hb *domain.Heartbeat) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	cp := *hb
	s.c.heartbeats[hb.SystemID] = &cp
	return nil
}

func (s *TelemetryStore) LatestHeartbeat(ctx context.Context, systemID string) (*domain.Heartbeat, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	hb, ok := s.c.heartbeats[systemID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *hb
	return &cp, nil
}

func (s *TelemetryStore) PutInventory(ctx context.Context, inv *domain.Inventory) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	cp := *inv
	s.c.inventory[inv.SystemID] = &cp
	return nil
}

func (s *TelemetryStore) GetInventory(ctx context.Context, systemID string) (*domain.Inventory, error) {
	s.c.mu.RLock()
	defer s.c.mu.RUnlock()
	inv, ok := s.c.inventory[systemID]
	if !ok {
		return nil, domain.ErrNotFound
	}
	cp := *inv
	return &cp, nil
}
