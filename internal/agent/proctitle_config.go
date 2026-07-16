package agent

import (
	"encoding/json"
	"os"
	"runtime"
)

// ProcTitleConfig maps a device's OS/CPU to the name the agent presents to
// process viewers (htop/ps/top). It is loaded from a JSON file so the name can
// be organized per platform in one place without rebuilding.
//
// Resolution precedence (most specific wins):
//
//	os_arch["<goos>/<goarch>"]  >  arch["<goarch>"]  >  os["<goos>"]  >  default
type ProcTitleConfig struct {
	Default string            `json:"default"`
	OS      map[string]string `json:"os"`
	Arch    map[string]string `json:"arch"`
	OSArch  map[string]string `json:"os_arch"`
}

// resolveProcTitle returns the process title for this host. It reads the config
// file at path (if any) and resolves by precedence; on any error or empty match
// it returns fallback (the built-in ProcTitle).
func resolveProcTitle(path, fallback string) string {
	if path == "" {
		return fallback
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fallback
	}
	var cfg ProcTitleConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return fallback
	}
	return cfg.resolve(runtime.GOOS, runtime.GOARCH, fallback)
}

// resolve applies the precedence rules for a given os/arch.
func (c ProcTitleConfig) resolve(goos, goarch, fallback string) string {
	if v := c.OSArch[goos+"/"+goarch]; v != "" {
		return v
	}
	if v := c.Arch[goarch]; v != "" {
		return v
	}
	if v := c.OS[goos]; v != "" {
		return v
	}
	if c.Default != "" {
		return c.Default
	}
	return fallback
}
