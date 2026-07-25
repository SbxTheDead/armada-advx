package factory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseFiles(t *testing.T) {
	reply := "here you go:\n=== index.html ===\n<html>hi</html>\n=== style.css ===\nbody{}\n=== app.js ===\nconsole.log(1)\n"
	files := parseFiles(reply)
	if files["index.html"] != "<html>hi</html>\n" {
		t.Errorf("index.html = %q", files["index.html"])
	}
	if files["style.css"] != "body{}\n" || files["app.js"] != "console.log(1)\n" {
		t.Errorf("unexpected files: %v", files)
	}
}

func TestSanitizeAssetName(t *testing.T) {
	if got := sanitizeAssetName("../Hero Banner!", 0); got != "hero-banner" {
		t.Errorf("got %q", got)
	}
	if got := sanitizeAssetName("", 2); got != "art-3" {
		t.Errorf("got %q", got)
	}
}

func TestDrawAssetsDeterministic(t *testing.T) {
	palette := []string{"#111111", "#38bdf8"}
	a := generateSVG("hero", palette)
	b := generateSVG("hero", palette)
	if a != b {
		t.Error("same name and palette must draw the same svg")
	}
	if !strings.HasPrefix(a, `<svg `) || !strings.HasSuffix(a, `</svg>`) {
		t.Error("not a complete svg document")
	}
}

func TestMechanicalCheck(t *testing.T) {
	dir := t.TempDir()
	// Nothing written yet: all three files missing.
	if got := mechanicalCheck(dir); len(got) != 3 {
		t.Fatalf("missing files should give 3 issues, got %v", got)
	}
	for name, body := range map[string]string{
		"index.html": `<link href="style.css"><script src="app.js"></script><img src="assets/hero.svg">`,
		"style.css":  "body{}",
		"app.js":     "// x",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// index.html references an asset that does not exist.
	if got := mechanicalCheck(dir); len(got) != 1 || !strings.Contains(got[0], "hero.svg") {
		t.Fatalf("expected a dangling-reference issue, got %v", got)
	}
	if _, err := drawAssets(dir, []string{"hero"}, nil); err != nil {
		t.Fatal(err)
	}
	// Everything present and non-empty: clean.
	if got := mechanicalCheck(dir); len(got) != 0 {
		t.Fatalf("expected no issues, got %v", got)
	}
}
