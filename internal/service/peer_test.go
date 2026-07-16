package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/service"
)

// contains reports whether want is in got.
func contains(got []string, want string) bool {
	for _, g := range got {
		if g == want {
			return true
		}
	}
	return false
}

func TestListPeers_BrokersHealthyAdvertisedPeersExceptCaller(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	ctx := context.Background()

	a := joinOne(t, f, service.NewJoinTokenInput{}, domain.DeviceFacts{MachineID: "m-a", Hostname: "a", FQDN: "a.ex"})
	b := joinOne(t, f, service.NewJoinTokenInput{}, domain.DeviceFacts{MachineID: "m-b", Hostname: "b", FQDN: "b.ex"})
	c := joinOne(t, f, service.NewJoinTokenInput{}, domain.DeviceFacts{MachineID: "m-c", Hostname: "c", FQDN: "c.ex"})

	// All three beacon, so all read healthy.
	for _, s := range []*domain.System{a, b, c} {
		if err := f.RecordHeartbeat(ctx, &domain.Heartbeat{SystemID: s.ID}); err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
	}
	// a and b run a peer relay; c does not.
	if err := f.SetPeerAddr(ctx, a.ID, "10.0.0.1:9000"); err != nil {
		t.Fatalf("advertise a: %v", err)
	}
	if err := f.SetPeerAddr(ctx, b.ID, "10.0.0.2:9000"); err != nil {
		t.Fatalf("advertise b: %v", err)
	}

	// Caller c is brokered a and b, never itself, never the non-advertiser.
	peers, err := f.ListPeers(ctx, c.ID, 8)
	if err != nil {
		t.Fatalf("ListPeers: %v", err)
	}
	if len(peers) != 2 || !contains(peers, "10.0.0.1:9000") || !contains(peers, "10.0.0.2:9000") {
		t.Fatalf("caller c got %v, want the two advertised relays", peers)
	}

	// Caller a is brokered only b (not itself; c advertises nothing).
	peersA, err := f.ListPeers(ctx, a.ID, 8)
	if err != nil {
		t.Fatalf("ListPeers(a): %v", err)
	}
	if len(peersA) != 1 || peersA[0] != "10.0.0.2:9000" {
		t.Fatalf("caller a got %v, want only b's relay", peersA)
	}
}

// A peer that has stopped beaconing is useless as a relay and must not be
// brokered.
func TestListPeers_ExcludesOfflineAdvertisers(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk) // heartbeatInterval = 1m

	ctx := context.Background()
	a := joinOne(t, f, service.NewJoinTokenInput{}, domain.DeviceFacts{MachineID: "m-a", Hostname: "a", FQDN: "a.ex"})
	b := joinOne(t, f, service.NewJoinTokenInput{}, domain.DeviceFacts{MachineID: "m-b", Hostname: "b", FQDN: "b.ex"})
	caller := joinOne(t, f, service.NewJoinTokenInput{}, domain.DeviceFacts{MachineID: "m-x", Hostname: "x", FQDN: "x.ex"})

	_ = f.SetPeerAddr(ctx, a.ID, "10.0.0.1:9000")
	_ = f.SetPeerAddr(ctx, b.ID, "10.0.0.2:9000")

	// Both beacon at t0.
	for _, s := range []*domain.System{a, b, caller} {
		_ = f.RecordHeartbeat(ctx, &domain.Heartbeat{SystemID: s.ID})
	}
	// Advance well past the offline window, then only b re-beacons.
	clk.t = clk.t.Add(4 * time.Minute)
	_ = f.RecordHeartbeat(ctx, &domain.Heartbeat{SystemID: b.ID})
	_ = f.RecordHeartbeat(ctx, &domain.Heartbeat{SystemID: caller.ID})

	peers, err := f.ListPeers(ctx, caller.ID, 8)
	if err != nil {
		t.Fatalf("ListPeers: %v", err)
	}
	if len(peers) != 1 || peers[0] != "10.0.0.2:9000" {
		t.Fatalf("got %v, want only the still-healthy relay b", peers)
	}
}

func TestListPeers_RespectsLimit(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	ctx := context.Background()

	caller := joinOne(t, f, service.NewJoinTokenInput{}, domain.DeviceFacts{MachineID: "caller", Hostname: "z", FQDN: "z.ex"})
	_ = f.RecordHeartbeat(ctx, &domain.Heartbeat{SystemID: caller.ID})
	for i := 0; i < 5; i++ {
		id := string(rune('a' + i))
		s := joinOne(t, f, service.NewJoinTokenInput{},
			domain.DeviceFacts{MachineID: "m-" + id, Hostname: id, FQDN: id + ".ex"})
		_ = f.RecordHeartbeat(ctx, &domain.Heartbeat{SystemID: s.ID})
		_ = f.SetPeerAddr(ctx, s.ID, "10.0.0.1:900"+string(rune('0'+i)))
	}

	peers, err := f.ListPeers(ctx, caller.ID, 3)
	if err != nil {
		t.Fatalf("ListPeers: %v", err)
	}
	if len(peers) != 3 {
		t.Fatalf("limit not respected: got %d peers, want 3", len(peers))
	}
}

func TestSetPeerAddr_UnknownSystem(t *testing.T) {
	clk := &fixedClock{t: time.Unix(1_700_000_000, 0).UTC()}
	f, _ := newFleet(t, clk)
	if err := f.SetPeerAddr(context.Background(), "no-such-system", "1.2.3.4:9000"); err == nil {
		t.Fatal("SetPeerAddr accepted an unknown system")
	}
}
