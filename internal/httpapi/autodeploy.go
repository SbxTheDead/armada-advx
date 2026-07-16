package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/SbxTheDead/armada/internal/autodeploy"
	"github.com/SbxTheDead/armada/internal/service"
	"github.com/SbxTheDead/armada/internal/store"
)

// AutoDeployEnabled reports whether the modules manifest turns auto-deploy on.
func (s *Server) AutoDeployEnabled() bool { return s.autoManifest.Enabled }

// ReconcileAutoDeploys resolves the modules manifest against the modules on disk
// and reconciles the fleet's auto-deployments to match. It is safe to call on a
// timer; it is a no-op when nothing changed. Called by the control-plane loop.
func (s *Server) ReconcileAutoDeploys(ctx context.Context) error {
	if !s.autoManifest.Enabled {
		return nil
	}
	specs := s.autoSpecs()
	return s.fleet.ReconcileAutoDeploys(ctx, specs)
}

// autoSpecs turns the manifest into concrete specs, resolving each module's
// runtime from disk and dropping any module that is not actually published.
func (s *Server) autoSpecs() []service.AutoSpec {
	explicit := s.autoManifest.ByModule()

	// The set of modules to deploy: every explicit entry, plus (when All) every
	// module found on disk. A module map dedups the two sources.
	names := map[string]bool{}
	for name := range explicit {
		names[name] = true
	}
	if s.autoManifest.All {
		for _, name := range s.publishedModuleNames() {
			names[name] = true
		}
	}

	var specs []service.AutoSpec
	for name := range names {
		runtime, ok := s.moduleRuntime(name)
		if !ok {
			// Listed in the manifest but not present on disk yet — skip until it
			// is published, rather than creating a deployment that can't run.
			s.log.Warn("auto-deploy: module not published; skipping", "module", name)
			continue
		}
		m := explicit[name] // zero value when only present via All
		filter := store.SystemFilter{OS: m.OS, Arch: m.Arch}
		specs = append(specs, service.AutoSpec{
			Module:  name,
			Runtime: runtime,
			Args:    m.Args,
			Filter:  filter,
			Key:     service.SpecKey(name, m.Args, filter),
		})
	}
	return specs
}

// publishedModuleNames lists the module names currently on disk: <name>.py files
// and native module directories.
func (s *Server) publishedModuleNames() []string {
	entries, err := os.ReadDir(s.moduleDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			if len(s.nativeTargets(e.Name())) > 0 {
				out = append(out, e.Name())
			}
			continue
		}
		if _, ok := moduleExt[strings.ToLower(filepath.Ext(e.Name()))]; ok {
			out = append(out, strings.TrimSuffix(e.Name(), filepath.Ext(e.Name())))
		}
	}
	return out
}

// loadAutoManifest loads the manifest at path, logging (but not failing) on error.
func (s *Server) loadAutoManifest(path string) {
	m, ok, err := autodeploy.Load(path)
	if err != nil {
		s.log.Warn("could not load auto-deploy manifest; auto-deploy disabled", "path", path, "err", err)
		return
	}
	if ok && m.Enabled {
		s.log.Info("auto-deploy enabled", "path", path, "explicit_modules", len(m.Modules), "all", m.All)
	}
	s.autoManifest = m
}
