package agent

import "testing"

func TestProcTitleResolvePrecedence(t *testing.T) {
	cfg := ProcTitleConfig{
		Default: "DEFAULT",
		OS:      map[string]string{"linux": "LINUX"},
		Arch:    map[string]string{"arm64": "ARM64"},
		OSArch:  map[string]string{"linux/amd64": "LINUX-AMD64"},
	}
	cases := []struct {
		goos, goarch, want string
	}{
		{"linux", "amd64", "LINUX-AMD64"}, // os_arch is most specific, wins
		{"linux", "arm64", "ARM64"},       // arch beats os (documented precedence)
		{"windows", "amd64", "DEFAULT"},   // no arch/os_arch match, no os -> default
		{"darwin", "386", "DEFAULT"},      // nothing matches -> default
	}
	for _, c := range cases {
		if got := cfg.Resolve(c.goos, c.goarch, "FALLBACK"); got != c.want {
			t.Errorf("resolve(%s/%s) = %q, want %q", c.goos, c.goarch, got, c.want)
		}
	}
}

func TestProcTitleResolve_EmptyFallsBack(t *testing.T) {
	var cfg ProcTitleConfig
	if got := cfg.Resolve("linux", "amd64", "FALLBACK"); got != "FALLBACK" {
		t.Fatalf("empty config should fall back, got %q", got)
	}
}

func TestResolveProcTitle_OverrideWins(t *testing.T) {
	if got := resolveProcTitle("EXPLICIT", "/nonexistent.json", "FALLBACK"); got != "EXPLICIT" {
		t.Fatalf("override should win, got %q", got)
	}
	if got := resolveProcTitle("", "/nonexistent.json", "FALLBACK"); got != "FALLBACK" {
		t.Fatalf("missing file should fall back, got %q", got)
	}
}
