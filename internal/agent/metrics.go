package agent

// Real host metrics collection. collectMetrics builds the resource snapshot
// carried on every heartbeat from platform-specific readers implemented in the
// metrics_<os>.go files. Each reader degrades gracefully: a metric a platform
// can't supply is reported as its zero value rather than failing the heartbeat.
//
// Coverage by platform:
//
//	           cpu%  mem  disk  load1  net  temp
//	linux       ✓    ✓    ✓     ✓      ✓    ✓
//	windows     ✓    ✓    ✓     -      -    -
//	darwin/bsd  -    -    -     -      -    -   (heartbeats only; gauges read 0)
//
// CPU percent is a rate, so it is computed from the delta between two samples
// (this call and the previous one) — over the heartbeat interval that is the
// average utilization for the period.

import (
	"sync"

	"github.com/SbxTheDead/armada/internal/domain"
)

// cpuSample is a point-in-time reading of cumulative CPU jiffies/ticks: total
// busy+idle, and the idle portion. Utilization is derived from consecutive
// samples.
type cpuSample struct {
	total uint64
	idle  uint64
}

var (
	cpuMu   sync.Mutex
	prevCPU cpuSample
	haveCPU bool
)

// collectMetrics gathers a real resource snapshot for the heartbeat.
func collectMetrics() domain.Metrics {
	m := domain.Metrics{}

	if used, total, ok := memInfo(); ok {
		m.MemUsedBytes = used
		m.MemTotalBytes = total
	}
	m.CPUPercent = cpuPercent()
	if used, total, ok := diskUsage(); ok {
		m.DiskUsedBytes = used
		m.DiskTotalBytes = total
	}
	m.Load1 = loadAvg1()
	m.NetRxBytes, m.NetTxBytes = netBytes()
	m.TempCelsius = cpuTemp()
	return m
}

// cpuPercent turns two cumulative CPU samples into a 0–100 utilization figure.
// The first call after start has no prior sample and reports 0.
func cpuPercent() float64 {
	total, idle, ok := readCPUSample()
	if !ok {
		return 0
	}
	cpuMu.Lock()
	defer cpuMu.Unlock()
	prev, had := prevCPU, haveCPU
	prevCPU, haveCPU = cpuSample{total: total, idle: idle}, true
	if !had || total <= prev.total {
		return 0 // no baseline yet, or counters reset
	}
	dTotal := float64(total - prev.total)
	dIdle := float64(idle - prev.idle)
	busy := (dTotal - dIdle) / dTotal * 100
	if busy < 0 {
		return 0
	}
	if busy > 100 {
		return 100
	}
	return busy
}
