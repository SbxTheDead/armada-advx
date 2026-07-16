// Package autodeploy loads the modules manifest: the operator's declaration of
// which modules should run on the fleet automatically, so a module is deployed
// by dropping it in the modules directory (and listing it here for args), never
// by an explicit `deploy` call. The control-plane reconciler reads this and
// keeps the fleet's deployments matching it.
package autodeploy

import (
	"encoding/json"
	"os"
	"strings"
)

// Manifest is the whole config file.
type Manifest struct {
	// Enabled turns the auto-deploy reconciler on. When false, nothing here has
	// any effect and modules deploy only via explicit `armada deploy`.
	Enabled bool `json:"enabled"`

	// All, when true, auto-deploys EVERY module found in the modules directory
	// (with no args) in addition to the explicit entries below. An explicit entry
	// for a module overrides the argless default (e.g. to pass args or narrow the
	// target OS/arch).
	All bool `json:"all"`

	// Modules are explicit per-module settings.
	Modules []Module `json:"modules"`
}

// Module is one module's auto-deploy settings.
type Module struct {
	// Module is the module name (the file in the modules dir without extension,
	// or the native module's directory name).
	Module string `json:"module"`
	// Args are passed to the module process verbatim, e.g. ["--port","21"].
	Args []string `json:"args,omitempty"`
	// OS/Arch narrow the target set to devices of that platform. Empty = all.
	OS   string `json:"os,omitempty"`
	Arch string `json:"arch,omitempty"`
}

// Load reads and parses the manifest at path. A missing path yields a disabled
// zero manifest with ok=false, so callers cleanly treat "no manifest" as "auto-
// deploy off" without it being an error.
func Load(path string) (m Manifest, ok bool, err error) {
	if strings.TrimSpace(path) == "" {
		return Manifest{}, false, nil
	}
	b, rerr := os.ReadFile(path)
	if rerr != nil {
		return Manifest{}, false, rerr
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return Manifest{}, false, err
	}
	return m, true, nil
}

// ByModule indexes the explicit entries by module name.
func (m Manifest) ByModule() map[string]Module {
	out := make(map[string]Module, len(m.Modules))
	for _, mod := range m.Modules {
		out[mod.Module] = mod
	}
	return out
}
