package agent

import (
	"context"
	"log/slog"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
	"github.com/SbxTheDead/armada/internal/wire"
)

// heartbeater sends heartbeats over the custom binary protocol when a wire
// connection is available, falling back to the HTTP/JSON channel otherwise. If a
// wire send fails, it drops to HTTP for that beat and stops using wire (the next
// process start re-dials).
type heartbeater struct {
	http     *Client
	wire     *wire.Client
	systemID string
	version  string
}

func (h *heartbeater) send(ctx context.Context, log *slog.Logger) {
	uptime := int64(time.Since(processStart).Seconds())
	m := collectMetrics()

	if h.wire != nil {
		err := h.wire.Heartbeat(wire.Heartbeat{
			AgentVersion: h.version,
			Uptime:       uptime,
			Metrics:      toWireMetrics(m),
		})
		if err == nil {
			return
		}
		log.Warn("wire heartbeat failed; falling back to HTTP", "err", err)
		_ = h.wire.Close()
		h.wire = nil
	}

	hb := domain.Heartbeat{SystemID: h.systemID, AgentVersion: h.version, Uptime: uptime, Metrics: m}
	if err := h.http.SendHeartbeat(ctx, hb); err != nil {
		log.Warn("heartbeat failed", "err", err)
	}
}

func toWireMetrics(m domain.Metrics) wire.Metrics {
	return wire.Metrics{
		CPUPercent:     m.CPUPercent,
		MemUsedBytes:   m.MemUsedBytes,
		MemTotalBytes:  m.MemTotalBytes,
		DiskUsedBytes:  m.DiskUsedBytes,
		DiskTotalBytes: m.DiskTotalBytes,
		Load1:          m.Load1,
		NetRxBytes:     m.NetRxBytes,
		NetTxBytes:     m.NetTxBytes,
		TempCelsius:    m.TempCelsius,
	}
}
