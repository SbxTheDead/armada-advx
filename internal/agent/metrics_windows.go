//go:build windows

package agent

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemoryStatus = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetSystemTimes     = kernel32.NewProc("GetSystemTimes")
	procGetDiskFreeSpaceEx = kernel32.NewProc("GetDiskFreeSpaceExW")
)

// memoryStatusEx mirrors the Win32 MEMORYSTATUSEX structure.
type memoryStatusEx struct {
	length               uint32
	memoryLoad           uint32
	totalPhys            uint64
	availPhys            uint64
	totalPageFile        uint64
	availPageFile        uint64
	totalVirtual         uint64
	availVirtual         uint64
	availExtendedVirtual uint64
}

type filetime struct {
	low  uint32
	high uint32
}

func (f filetime) u64() uint64 { return uint64(f.high)<<32 | uint64(f.low) }

// readCPUSample uses GetSystemTimes. Kernel time already includes idle time, so
// total = kernel + user and idle is reported separately.
func readCPUSample() (total, idle uint64, ok bool) {
	var idleT, kernelT, userT filetime
	r, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idleT)),
		uintptr(unsafe.Pointer(&kernelT)),
		uintptr(unsafe.Pointer(&userT)),
	)
	if r == 0 {
		return 0, 0, false
	}
	total = kernelT.u64() + userT.u64()
	idle = idleT.u64()
	if total == 0 {
		return 0, 0, false
	}
	return total, idle, true
}

// memInfo uses GlobalMemoryStatusEx for physical memory.
func memInfo() (used, total uint64, ok bool) {
	var ms memoryStatusEx
	ms.length = uint32(unsafe.Sizeof(ms))
	r, _, _ := procGlobalMemoryStatus.Call(uintptr(unsafe.Pointer(&ms)))
	if r == 0 || ms.totalPhys == 0 {
		return 0, 0, false
	}
	avail := ms.availPhys
	if avail > ms.totalPhys {
		avail = ms.totalPhys
	}
	return ms.totalPhys - avail, ms.totalPhys, true
}

// diskUsage reports usage of the system drive (%SystemDrive%, e.g. C:\).
func diskUsage() (used, total uint64, ok bool) {
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	path, err := syscall.UTF16PtrFromString(drive + `\`)
	if err != nil {
		return 0, 0, false
	}
	var freeAvail, totalBytes, totalFree uint64
	r, _, _ := procGetDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(path)),
		uintptr(unsafe.Pointer(&freeAvail)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if r == 0 || totalBytes == 0 {
		return 0, 0, false
	}
	free := totalFree
	if free > totalBytes {
		free = totalBytes
	}
	return totalBytes - free, totalBytes, true
}

// Windows has no 1-minute load average concept; report 0.
func loadAvg1() float64 { return 0 }

// Network byte counters and CPU temperature require iphlpapi/WMI plumbing not
// worth a syscall hand-roll here; report zero (CPU%, mem, disk still populate).
func netBytes() (rx, tx uint64) { return 0, 0 }
func cpuTemp() float64          { return 0 }
