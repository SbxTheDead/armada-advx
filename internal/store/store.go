// Package store defines the persistence ports for the platform. Concrete
// adapters (in-memory for tests/dev, PostgreSQL for production) implement these
// interfaces. Keeping them here — depended on by the service layer, satisfied
// by infrastructure — is the dependency-inversion seam of the architecture.
package store

import (
	"context"

	"github.com/SbxTheDead/armada/internal/domain"
)

// SystemStore persists System aggregates.
type SystemStore interface {
	Create(ctx context.Context, s *domain.System) error
	Get(ctx context.Context, id string) (*domain.System, error)
	GetByFQDN(ctx context.Context, fqdn string) (*domain.System, error)
	// GetByMachineID resolves a system by its stable machine identifier, used to
	// deduplicate zero-touch joins. Returns ErrNotFound if none matches.
	GetByMachineID(ctx context.Context, machineID string) (*domain.System, error)
	List(ctx context.Context, f SystemFilter) ([]*domain.System, error)
	Update(ctx context.Context, s *domain.System) error
}

// SystemFilter narrows a List query. Zero-value fields are ignored, so the
// empty filter returns every system in the fleet. Multiple dimensions combine
// with AND; Tags requires every listed tag to be present (AND).
type SystemFilter struct {
	Project     string
	Region      string
	Environment string
	Provider    string
	Tag         string   // single-tag shorthand (still ANDed)
	Tags        []string // require all of these tags
	Arch        string   // exact CPU architecture, e.g. arm64
	OS          string   // case-insensitive substring of the OS label
	Lifecycle   domain.Lifecycle
	Health      domain.Health
	Limit       int
	Offset      int
}

// JoinTokenStore persists reusable join tokens.
type JoinTokenStore interface {
	Create(ctx context.Context, t *domain.JoinToken) error
	GetByHash(ctx context.Context, hash string) (*domain.JoinToken, error)
	GetByID(ctx context.Context, id string) (*domain.JoinToken, error)
	List(ctx context.Context) ([]*domain.JoinToken, error)
	Update(ctx context.Context, t *domain.JoinToken) error
}

// IdentityStore persists per-system agent credentials.
type IdentityStore interface {
	Create(ctx context.Context, id *domain.AgentIdentity) error
	GetBySystem(ctx context.Context, systemID string) (*domain.AgentIdentity, error)
	// GetByAPIKeyHash resolves an authenticating agent from its presented key.
	GetByAPIKeyHash(ctx context.Context, hash string) (*domain.AgentIdentity, error)
}

// DeployStore persists deployments and the per-device services they fan out
// into.
//
// Unlike a task queue there is nothing to claim: a service is desired state, not
// a work item handed out once. ListForSystem is a pure read that tells an agent
// what it should be running; the agent reports back what it observes via
// UpdateService.
type DeployStore interface {
	CreateDeployment(ctx context.Context, d *domain.Deployment) error
	GetDeployment(ctx context.Context, id string) (*domain.Deployment, error)
	ListDeployments(ctx context.Context) ([]*domain.Deployment, error)
	UpdateDeployment(ctx context.Context, d *domain.Deployment) error

	CreateService(ctx context.Context, s *domain.Service) error
	GetService(ctx context.Context, id string) (*domain.Service, error)
	ListServicesByDeployment(ctx context.Context, deploymentID string) ([]*domain.Service, error)
	// ListForSystem returns every service assigned to a device that the agent
	// still needs to know about: those it must keep running (Desired) and those
	// it must stop (recently un-desired but not yet reported stopped).
	ListForSystem(ctx context.Context, systemID string) ([]*domain.Service, error)
	UpdateService(ctx context.Context, s *domain.Service) error
}

// TelemetryStore persists the append-only heartbeat and inventory streams.
// Implementations may down-sample or retain a rolling window.
type TelemetryStore interface {
	AppendHeartbeat(ctx context.Context, hb *domain.Heartbeat) error
	LatestHeartbeat(ctx context.Context, systemID string) (*domain.Heartbeat, error)
	PutInventory(ctx context.Context, inv *domain.Inventory) error
	GetInventory(ctx context.Context, systemID string) (*domain.Inventory, error)
}
