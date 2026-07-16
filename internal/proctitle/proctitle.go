// Package proctitle resolves the name a management agent presents to process
// viewers, organized per OS/CPU in one JSON file.
//
// The same name is realized differently on each platform, because the tools
// that display it read from different places:
//
//   - Linux: the agent rewrites argv[0] and the kernel comm at runtime, so
//     htop/ps/top show the resolved title directly.
//   - macOS / Windows: there is no supported API to rename a running process,
//     so ps / Activity Monitor / Task Manager show the executable's FILENAME.
//     The name therefore has to be applied by installing the binary under that
//     name — which the /manage installer does using Resolve here.
//
// One config, two application points; this package is the single source of
// truth for the resolution rules so the agent and the installer never diverge.
package proctitle

import (
	"encoding/json"
	"os"
	"strings"
)

// Config maps a device's OS/CPU to the name the agent presents. Resolution
// precedence, most specific first: os_arch["<goos>/<goarch>"] > arch["<goarch>"]
// > os["<goos>"] > Default.
type Config struct {
	Default string            `json:"default"`
	OS      map[string]string `json:"os"`
	Arch    map[string]string `json:"arch"`
	OSArch  map[string]string `json:"os_arch"`
}

// Resolve applies the precedence rules for a given os/arch, returning fallback
// when nothing matches and no default is set.
func (c Config) Resolve(goos, goarch, fallback string) string {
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

// Load reads and parses a config file. A missing path or unreadable/invalid file
// yields the zero Config and ok=false, so callers cleanly fall back to a
// built-in default without treating "no config" as an error.
func Load(path string) (cfg Config, ok bool) {
	if path == "" {
		return Config{}, false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, false
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return Config{}, false
	}
	return cfg, true
}

// ResolveFile loads path (if any) and resolves the title for the current host,
// returning fallback on any error or empty match.
func ResolveFile(path, goos, goarch, fallback string) string {
	cfg, ok := Load(path)
	if !ok {
		return fallback
	}
	return cfg.Resolve(goos, goarch, fallback)
}

// FileName reduces a display title to a safe single-segment file name for use as
// the installed binary's name (what macOS/Windows show). Runs of characters
// outside [A-Za-z0-9._-] collapse to a single '-'; leading/trailing separators
// are trimmed. Returns fallback if nothing usable remains.
func FileName(title, fallback string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range title {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
			prevDash = false
		default:
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	name := strings.Trim(b.String(), "-._")
	if name == "" {
		return fallback
	}
	return name
}
