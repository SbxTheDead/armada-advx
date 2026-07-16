package agent

import (
	"runtime"
	"testing"
	"time"
)

// TestCollectMetrics exercises the real collector on the host. On Linux and
// Windows it must report non-zero total memory and disk; CPU percent must always
// fall in [0,100]. The first sample seeds the CPU baseline, so utilization is
// read from the second.
func TestCollectMetrics(t *testing.T) {
	_ = collectMetrics() // seed CPU baseline
	time.Sleep(50 * time.Millisecond)
	m := collectMetrics()

	if m.CPUPercent < 0 || m.CPUPercent > 100 {
		t.Errorf("CPUPercent out of range: %v", m.CPUPercent)
	}
	if m.MemUsedBytes > m.MemTotalBytes && m.MemTotalBytes != 0 {
		t.Errorf("mem used (%d) exceeds total (%d)", m.MemUsedBytes, m.MemTotalBytes)
	}
	if m.DiskUsedBytes > m.DiskTotalBytes && m.DiskTotalBytes != 0 {
		t.Errorf("disk used (%d) exceeds total (%d)", m.DiskUsedBytes, m.DiskTotalBytes)
	}

	switch runtime.GOOS {
	case "linux", "windows":
		if m.MemTotalBytes == 0 {
			t.Error("expected non-zero total memory on this platform")
		}
		if m.DiskTotalBytes == 0 {
			t.Error("expected non-zero total disk on this platform")
		}
	}
}
