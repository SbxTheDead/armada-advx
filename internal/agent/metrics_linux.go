//go:build linux

package agent

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// readCPUSample reads aggregate CPU time from the first line of /proc/stat:
//
//	cpu  user nice system idle iowait irq softirq steal guest guest_nice
//
// total is the sum of all fields; idle is idle+iowait.
func readCPUSample() (total, idle uint64, ok bool) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return 0, 0, false
	}
	fields := strings.Fields(sc.Text())
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, false
	}
	var idleTime uint64
	for i, v := range fields[1:] {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			continue
		}
		total += n
		// index 3 = idle, index 4 = iowait (0-based within fields[1:])
		if i == 3 || i == 4 {
			idleTime += n
		}
	}
	if total == 0 {
		return 0, 0, false
	}
	return total, idleTime, true
}

// memInfo reads /proc/meminfo. Used is total minus available (the kernel's own
// estimate of memory obtainable without swapping), which matches what `free`
// and most dashboards call "used".
func memInfo() (used, total uint64, ok bool) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()

	var memTotal, memAvail uint64
	var haveTotal, haveAvail bool
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		// values are in kibibytes
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			memTotal, haveTotal = kb*1024, true
		case "MemAvailable:":
			memAvail, haveAvail = kb*1024, true
		}
		if haveTotal && haveAvail {
			break
		}
	}
	if !haveTotal {
		return 0, 0, false
	}
	if memAvail > memTotal {
		memAvail = memTotal
	}
	return memTotal - memAvail, memTotal, true
}

// diskUsage reports usage of the root filesystem via statfs.
func diskUsage() (used, total uint64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err != nil {
		return 0, 0, false
	}
	bs := uint64(st.Bsize)
	total = st.Blocks * bs
	free := st.Bavail * bs // available to unprivileged users
	if total == 0 {
		return 0, 0, false
	}
	if free > total {
		free = total
	}
	return total - free, total, true
}

// loadAvg1 reads the 1-minute load average from /proc/loadavg.
func loadAvg1() float64 {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(b))
	if len(fields) == 0 {
		return 0
	}
	v, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0
	}
	return v
}

// netBytes sums received and transmitted bytes across all real interfaces
// (skipping loopback) from /proc/net/dev. These are cumulative since boot.
func netBytes() (rx, tx uint64) {
	f, err := os.Open("/proc/net/dev")
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		colon := strings.IndexByte(line, ':')
		if colon < 0 {
			continue // header lines
		}
		iface := strings.TrimSpace(line[:colon])
		if iface == "lo" {
			continue
		}
		fields := strings.Fields(line[colon+1:])
		if len(fields) < 9 {
			continue
		}
		if r, err := strconv.ParseUint(fields[0], 10, 64); err == nil {
			rx += r
		}
		if t, err := strconv.ParseUint(fields[8], 10, 64); err == nil {
			tx += t
		}
	}
	return rx, tx
}

// cpuTemp returns the highest CPU/SoC temperature (°C) exposed under
// /sys/class/thermal, or 0 if none is readable. This is the common path on
// SBCs and many servers; virtualized guests usually have none.
func cpuTemp() float64 {
	zones, err := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	if err != nil {
		return 0
	}
	var max float64
	for _, z := range zones {
		b, err := os.ReadFile(z)
		if err != nil {
			continue
		}
		milli, err := strconv.ParseFloat(strings.TrimSpace(string(b)), 64)
		if err != nil {
			continue
		}
		c := milli / 1000.0 // sysfs reports millidegrees
		if c > max {
			max = c
		}
	}
	return max
}
