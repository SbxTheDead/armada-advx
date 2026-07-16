package agent

import (
	"runtime"

	"github.com/SbxTheDead/armada/internal/proctitle"
)

// ProcTitleConfig is the per-OS/arch title mapping. It is an alias of the shared
// proctitle.Config so the agent and the control-plane installer resolve names
// through identical rules (see internal/proctitle).
type ProcTitleConfig = proctitle.Config

// resolveProcTitle returns the process title for this host: an explicit override
// wins; otherwise the JSON config at path is consulted; otherwise fallback.
func resolveProcTitle(override, path, fallback string) string {
	if override != "" {
		return override
	}
	return proctitle.ResolveFile(path, runtime.GOOS, runtime.GOARCH, fallback)
}
