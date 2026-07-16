package wire_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"testing"

	"github.com/SbxTheDead/armada/internal/wire"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestFrameRoundTrip(t *testing.T) {
	var b bytes.Buffer
	payload := []byte("hello-payload")
	if err := wire.WriteFrame(&b, wire.TypeHeartbeat, payload); err != nil {
		t.Fatalf("write: %v", err)
	}
	typ, got, err := wire.ReadFrame(&b)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if typ != wire.TypeHeartbeat || !bytes.Equal(got, payload) {
		t.Fatalf("round-trip mismatch: type=%d payload=%q", typ, got)
	}
}

func TestFrame_BadMagic(t *testing.T) {
	if _, _, err := wire.ReadFrame(bytes.NewReader([]byte("XXnothing"))); err == nil {
		t.Fatal("expected bad-magic error")
	}
}

func TestHeartbeatCodec(t *testing.T) {
	in := wire.Heartbeat{
		AgentVersion: "1.2.3",
		Uptime:       98765,
		Problem:      true,
		Message:      "degraded",
		Metrics: wire.Metrics{
			CPUPercent:    42.5,
			MemUsedBytes:  1 << 30,
			MemTotalBytes: 8 << 30,
			Load1:         1.75,
			TempCelsius:   55.5,
		},
	}
	out, err := wire.DecodeHeartbeat(in.Encode())
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out != in {
		t.Fatalf("heartbeat codec mismatch:\n in=%+v\nout=%+v", in, out)
	}
}

// fakeHandler records what the server received.
type fakeHandler struct {
	gotKey string
	beats  chan wire.Heartbeat
}

func (h *fakeHandler) Authenticate(apiKey string) (string, string, error) {
	h.gotKey = apiKey
	if apiKey != "good-key" {
		return "", "", fmt.Errorf("nope")
	}
	return "sys-1", "tenant-1", nil
}

func (h *fakeHandler) RecordHeartbeat(tenantID, systemID string, hb wire.Heartbeat) error {
	h.beats <- hb
	return nil
}

func TestServerClient_EndToEnd(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	h := &fakeHandler{beats: make(chan wire.Heartbeat, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go wire.Serve(ctx, ln, h, discardLogger(), wire.Options{})

	// Reject a bad key.
	if _, err := wire.Dial(ctx, ln.Addr().String(), "bad-key", "1.0", nil); err == nil {
		t.Fatal("expected auth rejection for bad key")
	}

	// Good key connects and heartbeats.
	c, err := wire.Dial(ctx, ln.Addr().String(), "good-key", "1.0", nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	if c.SystemID != "sys-1" {
		t.Fatalf("want system sys-1, got %q", c.SystemID)
	}
	if err := c.Heartbeat(wire.Heartbeat{AgentVersion: "1.0", Uptime: 5}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	select {
	case hb := <-h.beats:
		if hb.Uptime != 5 {
			t.Fatalf("server got wrong heartbeat: %+v", hb)
		}
	default:
		t.Fatal("server did not receive heartbeat")
	}
}
