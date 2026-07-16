// Package ephemeral picks a working directory for short-lived module artifacts.
// On Linux it prefers a RAM-backed tmpfs (/dev/shm) so downloaded modules run
// from memory instead of being written to persistent storage — faster, and it
// spares the limited write endurance of SD/eMMC flash common on fleet SBCs/IoT.
//
// This is transparent, not stealthy: the artifact is a normal (RAM-backed) file
// for the lifetime of the run and is removed afterward. It is not a hidden
// fileless-execution technique.
package ephemeral

import (
	"os"
	"runtime"
)

// Dir returns the base directory for ephemeral files. An empty string means
// "use the OS default temp dir" (os.MkdirTemp's zero value). On Linux it returns
// /dev/shm when that RAM-backed tmpfs is present and writable.
func Dir() string {
	if runtime.GOOS == "linux" {
		const shm = "/dev/shm"
		if writableDir(shm) {
			return shm
		}
	}
	return ""
}

// RAMBacked reports whether Dir() resolved to a RAM-backed location (for logs).
func RAMBacked() bool { return Dir() != "" }

func writableDir(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	// Confirm we can actually create there (some systems restrict /dev/shm).
	f, err := os.CreateTemp(path, ".armada-probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}
