//go:build !linux && !windows

package agent

// Fallback metrics readers for platforms without a dedicated collector (macOS,
// the BSDs, and anything else in the cross-compile matrix). They report zero so
// the agent still heartbeats and stays visible in the fleet; only the resource
// gauges read empty. Add a metrics_<os>.go with a matching build tag to light
// them up on a specific platform.

func readCPUSample() (total, idle uint64, ok bool) { return 0, 0, false }
func memInfo() (used, total uint64, ok bool)       { return 0, 0, false }
func diskUsage() (used, total uint64, ok bool)     { return 0, 0, false }
func loadAvg1() float64                            { return 0 }
func netBytes() (rx, tx uint64)                    { return 0, 0 }
func cpuTemp() float64                             { return 0 }
