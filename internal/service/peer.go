package service

import (
	"context"
	"strings"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/store"
)

// SetPeerAddr records (or clears, when addr is empty) the address at which a
// device offers its peer relay, so the control plane can broker it to other
// agents as a fallback path to reach the control plane.
func (f *Fleet) SetPeerAddr(ctx context.Context, systemID, addr string) error {
	sys, err := f.systems.Get(ctx, systemID)
	if err != nil {
		return err
	}
	sys.PeerAddr = strings.TrimSpace(addr)
	sys.UpdatedAt = f.now().UTC()
	return f.systems.Update(ctx, sys)
}

// ListPeers returns up to limit peer-relay addresses the calling agent may use
// to reach the control plane when its direct path is down.
//
// This is the brokering step that keeps peering under the control plane's
// authority: agents do not discover each other, they are handed a vetted list.
// Only healthy, enrolled devices that advertise a peer address are returned, and
// never the caller's own — a partitioned peer is useless as a relay, and a
// device relaying through itself is pointless.
func (f *Fleet) ListPeers(ctx context.Context, callerSystemID string, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 8
	}
	systems, err := f.systems.List(ctx, store.SystemFilter{Lifecycle: domain.LifecycleEnrolled})
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, limit)
	for _, s := range systems {
		if s.ID == callerSystemID || s.PeerAddr == "" {
			continue
		}
		f.refreshHealth(ctx, s)
		if s.Health != domain.HealthHealthy {
			continue
		}
		out = append(out, s.PeerAddr)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
