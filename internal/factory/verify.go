package factory

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The "it looks" step. Two kinds of eyes: a cheap mechanical check that always
// runs (files exist, references resolve, nothing is empty), and a real look —
// a headless-browser screenshot fed back to the model when one is available.
// Detection is by PATH lookup and well-known install locations only; there are
// no OS-specific syscalls here, so this compiles and runs everywhere.

// mechanicalCheck inspects an iteration directory without any model involved.
func mechanicalCheck(dir string) []string {
	var issues []string
	for _, f := range []string{"index.html", "style.css", "app.js"} {
		fi, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			issues = append(issues, f+" is missing")
			continue
		}
		if fi.Size() == 0 {
			issues = append(issues, f+" is empty")
		}
	}
	html, err := os.ReadFile(filepath.Join(dir, "index.html"))
	if err != nil {
		return issues
	}
	for _, ref := range localRefs(string(html)) {
		fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(ref)))
		if err != nil {
			issues = append(issues, "index.html references "+ref+" which does not exist")
			continue
		}
		if fi.Size() == 0 {
			issues = append(issues, ref+" is an empty file")
		}
	}
	return issues
}

var refRe = regexp.MustCompile(`(?:src|href)="([^"]+)"`)

// localRefs extracts the local file references from an HTML document, skipping
// anything remote, inline, or in-page.
func localRefs(html string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range refRe.FindAllStringSubmatch(html, -1) {
		ref := m[1]
		if strings.Contains(ref, "://") || strings.HasPrefix(ref, "data:") ||
			strings.HasPrefix(ref, "#") || strings.HasPrefix(ref, "mailto:") ||
			strings.HasPrefix(ref, "/") {
			continue
		}
		if !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

// findBrowser locates a headless-capable browser: first on PATH, then the
// usual Windows install spots (harmless to probe on other systems — the stat
// simply fails).
func findBrowser() (string, bool) {
	for _, name := range []string{"chrome", "chromium", "chromium-browser", "google-chrome", "msedge"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, true
		}
	}
	for _, p := range []string{
		`C:\Program Files\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Google\Chrome\Application\chrome.exe`,
		`C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`,
		`C:\Program Files\Microsoft\Edge\Application\msedge.exe`,
	} {
		if _, err := os.Stat(p); err == nil {
			return p, true
		}
	}
	return "", false
}

// screenshot renders index.html in a headless browser and saves a PNG.
func screenshot(ctx context.Context, browser, indexPath, pngPath string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	url := "file:///" + filepath.ToSlash(indexPath)
	cmd := exec.CommandContext(ctx, browser,
		"--headless", "--disable-gpu",
		"--screenshot="+pngPath,
		"--window-size=1280,800",
		url)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("browser screenshot failed: %w (%s)", err, trunc(strings.TrimSpace(string(out)), 200))
	}
	if fi, err := os.Stat(pngPath); err != nil || fi.Size() == 0 {
		return fmt.Errorf("the browser produced no screenshot")
	}
	return nil
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
