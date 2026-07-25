package factory

import (
	"fmt"
	"hash/fnv"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
)

// The factory draws its own art. No image API, no stock photos: each asset is
// a deterministic generative SVG composed from the plan's palette — gradients,
// a geometric arrangement, and a noise texture made of many small shapes. Same
// plan in, same art out, and every file is genuinely original.

// fallbackPalette is used when the model's plan has no usable colors.
var fallbackPalette = []string{"#0f172a", "#1e293b", "#38bdf8", "#f472b6", "#facc15"}

// drawAssets renders one SVG per planned asset name into dir and returns the
// paths written (relative to dir).
func drawAssets(dir string, assets []string, palette []string) ([]string, error) {
	if len(assets) == 0 {
		assets = []string{"hero", "texture"}
	}
	assetsDir := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assetsDir, 0o755); err != nil {
		return nil, err
	}
	var written []string
	for i, name := range assets {
		name = sanitizeAssetName(name, i)
		svg := generateSVG(name, palette)
		rel := filepath.Join("assets", name+".svg")
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(svg), 0o644); err != nil {
			return written, err
		}
		written = append(written, filepath.ToSlash(rel))
	}
	return written, nil
}

// sanitizeAssetName keeps an asset name safe to use as a filename: lowercase,
// alphanumerics and dashes only, no path separators.
func sanitizeAssetName(name string, i int) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == '_' || r == ' ':
			b.WriteByte('-')
		}
	}
	name = strings.Trim(b.String(), "-")
	if name == "" {
		name = fmt.Sprintf("art-%d", i+1)
	}
	return name
}

// seedFor derives a stable seed from the asset name and palette, so the same
// plan always draws the same picture.
func seedFor(name string, palette []string) int64 {
	h := fnv.New64a()
	h.Write([]byte(name))
	for _, c := range palette {
		h.Write([]byte(c))
	}
	return int64(h.Sum64())
}

const (
	svgW = 1200
	svgH = 800
)

// generateSVG composes the artwork: a palette gradient background, a handful
// of large geometric shapes, and a noise layer of many small marks.
func generateSVG(name string, palette []string) string {
	if len(palette) == 0 {
		palette = fallbackPalette
	}
	r := rand.New(rand.NewSource(seedFor(name, palette)))
	pick := func() string { return palette[r.Intn(len(palette))] }

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d">`, svgW, svgH, svgW, svgH)
	fmt.Fprintf(&b, `<defs><linearGradient id="bg" x1="0" y1="0" x2="1" y2="1">`)
	fmt.Fprintf(&b, `<stop offset="0" stop-color="%s"/><stop offset="1" stop-color="%s"/>`, palette[0], palette[r.Intn(len(palette))])
	b.WriteString(`</linearGradient></defs>`)
	fmt.Fprintf(&b, `<rect width="%d" height="%d" fill="url(#bg)"/>`, svgW, svgH)

	// Large geometric composition: circles, rectangles, and triangles drifting
	// across the canvas at low opacity.
	shapes := 10 + r.Intn(8)
	for i := 0; i < shapes; i++ {
		x := float64(r.Intn(svgW))
		y := float64(r.Intn(svgH))
		op := 0.08 + r.Float64()*0.25
		switch r.Intn(3) {
		case 0:
			rad := 40 + r.Intn(220)
			fmt.Fprintf(&b, `<circle cx="%.0f" cy="%.0f" r="%d" fill="%s" opacity="%.2f"/>`, x, y, rad, pick(), op)
		case 1:
			w := 60 + r.Intn(320)
			h := 60 + r.Intn(320)
			rot := r.Intn(90)
			fmt.Fprintf(&b, `<rect x="%.0f" y="%.0f" width="%d" height="%d" fill="%s" opacity="%.2f" transform="rotate(%d %.0f %.0f)"/>`,
				x, y, w, h, pick(), op, rot, x, y)
		default:
			s := 60 + r.Intn(260)
			fmt.Fprintf(&b, `<polygon points="%.0f,%.0f %.0f,%.0f %.0f,%.0f" fill="%s" opacity="%.2f"/>`,
				x, y, x+float64(s), y, x+float64(s/2), y-float64(s), pick(), op)
		}
	}

	// Noise texture: many small shapes scattered over the whole canvas.
	dots := 120 + r.Intn(120)
	for i := 0; i < dots; i++ {
		x := r.Intn(svgW)
		y := r.Intn(svgH)
		s := 2 + r.Intn(6)
		op := 0.05 + r.Float64()*0.15
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" fill="%s" opacity="%.2f"/>`, x, y, s, s, pick(), op)
	}

	b.WriteString(`</svg>`)
	return b.String()
}
