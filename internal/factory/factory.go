// Package factory is Armada's unattended self-evolving frontend factory: give
// it one requirement and it writes a site, draws its own art, looks at the
// result, and fixes itself — looping without a human until a finished site
// comes out. It talks to any OpenAI-compatible model endpoint and holds no
// daemon internals; the daemon just hands it a goal and asks for status.
package factory

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Run states.
const (
	StateRunning = "running"
	StateDone    = "done"
	StateFailed  = "failed"
)

// maxIterations bounds the write → look → fix loop.
const maxIterations = 3

// Sentinel errors mapped onto HTTP statuses by the API layer.
var (
	ErrBusy    = errors.New("a factory run is already active — wait for it or check armada factory-status")
	ErrNoModel = errors.New("no model reachable at the factory endpoint")
)

// Manager owns factory runs. Runs live in memory only: a daemon restart
// forgets them, though everything they produced stays on disk under root.
type Manager struct {
	llm  *LLM
	root string

	mu   sync.Mutex
	busy bool
	runs map[string]*Run
}

// NewManager creates a factory whose runs write under root (one directory per
// run). llm must not be nil — use LLMFromEnv.
func NewManager(root string, llm *LLM) *Manager {
	return &Manager{llm: llm, root: root, runs: make(map[string]*Run)}
}

// Iteration is one pass of write → draw → look.
type Iteration struct {
	N         int      `json:"n"`
	Issues    []string `json:"issues"`
	Artifacts []string `json:"artifacts"`
}

// Run is one factory job: one requirement in, one site out.
type Run struct {
	ID         string      `json:"id"`
	Goal       string      `json:"goal"`
	State      string      `json:"state"`
	Iterations []Iteration `json:"iterations"`
	Artifacts  []string    `json:"artifacts"`
	OK         bool        `json:"ok"`
	Err        string      `json:"error,omitempty"`
	StartedAt  time.Time   `json:"started_at"`
	FinishedAt time.Time   `json:"finished_at,omitempty"`

	mu  sync.Mutex
	dir string
	log *os.File
}

// snapshot returns a copy safe to read while the run is working.
func (r *Run) snapshot() *Run {
	r.mu.Lock()
	defer r.mu.Unlock()
	return &Run{
		ID:         r.ID,
		Goal:       r.Goal,
		State:      r.State,
		Iterations: append([]Iteration(nil), r.Iterations...),
		Artifacts:  append([]string(nil), r.Artifacts...),
		OK:         r.OK,
		Err:        r.Err,
		StartedAt:  r.StartedAt,
		FinishedAt: r.FinishedAt,
	}
}

// logf appends one timestamped line to the run's journal, factory.log — the
// human-readable record of what it wrote, drew, saw, and fixed.
func (r *Run) logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.log == nil {
		return
	}
	line := fmt.Sprintf(format, args...)
	fmt.Fprintf(r.log, "[%s] %s\n", time.Now().Format("15:04:05"), line)
}

// Start preflights the model, then kicks off a run in the background. It
// returns immediately with the run in StateRunning.
func (m *Manager) Start(ctx context.Context, goal string) (*Run, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return nil, errors.New("a goal is required")
	}
	if err := m.llm.Ping(ctx); err != nil {
		return nil, fmt.Errorf("%w (%s): %v", ErrNoModel, m.llm.baseURL, err)
	}

	m.mu.Lock()
	if m.busy {
		m.mu.Unlock()
		return nil, ErrBusy
	}
	m.busy = true
	m.mu.Unlock()

	var b [6]byte
	_, _ = rand.Read(b[:])
	run := &Run{
		ID:        hex.EncodeToString(b[:]),
		Goal:      goal,
		State:     StateRunning,
		StartedAt: time.Now().UTC(),
		dir:       filepath.Join(m.root, hex.EncodeToString(b[:])),
	}
	if err := os.MkdirAll(run.dir, 0o755); err != nil {
		m.finish()
		return nil, err
	}
	f, err := os.Create(filepath.Join(run.dir, "factory.log"))
	if err != nil {
		m.finish()
		return nil, err
	}
	run.log = f

	m.mu.Lock()
	m.runs[run.ID] = run
	m.mu.Unlock()

	go m.execute(run)
	return run.snapshot(), nil
}

// Get returns a snapshot of a run.
func (m *Manager) Get(id string) (*Run, bool) {
	m.mu.Lock()
	run, ok := m.runs[id]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	return run.snapshot(), true
}

// Log returns the run's journal text.
func (m *Manager) Log(id string) ([]byte, bool) {
	m.mu.Lock()
	run, ok := m.runs[id]
	m.mu.Unlock()
	if !ok {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(run.dir, "factory.log"))
	if err != nil {
		return nil, false
	}
	return b, true
}

// SiteDir returns the finished site's directory for static serving. It exists
// only once the run has finished.
func (m *Manager) SiteDir(id string) (string, bool) {
	m.mu.Lock()
	run, ok := m.runs[id]
	m.mu.Unlock()
	if !ok {
		return "", false
	}
	dir := filepath.Join(run.dir, "site")
	if _, err := os.Stat(dir); err != nil {
		return "", false
	}
	return dir, true
}

// finish releases the one-run-at-a-time slot.
func (m *Manager) finish() {
	m.mu.Lock()
	m.busy = false
	m.mu.Unlock()
}

// sitePlan is the one-line plan the model turns a requirement into.
type sitePlan struct {
	Title    string   `json:"title"`
	Sections []string `json:"sections"`
	Palette  []string `json:"palette"`
	Assets   []string `json:"assets"`
}

// execute is the whole pipeline, run in its own goroutine: plan once, then
// write → draw → look → fix up to maxIterations times, keeping the best pass.
func (m *Manager) execute(run *Run) {
	ctx := context.Background()
	defer func() {
		m.finish()
		run.mu.Lock()
		run.FinishedAt = time.Now().UTC()
		if run.State == StateRunning {
			run.State = StateDone
		}
		run.mu.Unlock()
		run.logf("run %s", run.State)
		_ = run.log.Sync()
		run.log.Close()
		m.writeMeta(run)
	}()

	run.logf("goal: %s", run.Goal)
	run.logf("model: %s", m.llm.Model())

	plan := m.plan(ctx, run)
	run.logf("plan: %q — sections [%s], palette %s, assets %s",
		plan.Title, strings.Join(plan.Sections, ", "), strings.Join(plan.Palette, " "), strings.Join(plan.Assets, ", "))

	best := -1
	bestIssues := int(^uint(0) >> 1)
	files := map[string]string{}
	var lastIssues []string

	for i := 1; i <= maxIterations; i++ {
		iterDir := filepath.Join(run.dir, fmt.Sprintf("iter-%d", i))
		if err := os.MkdirAll(iterDir, 0o755); err != nil {
			m.fail(run, err)
			return
		}

		// Write (first pass) or fix (later passes).
		var err error
		if i == 1 {
			files, err = m.write(ctx, run, plan)
		} else {
			run.logf("iteration %d: fixing %d issue(s)", i, len(lastIssues))
			files, err = m.fix(ctx, run, plan, files, lastIssues)
		}
		if err != nil {
			m.fail(run, fmt.Errorf("iteration %d: %w", i, err))
			return
		}
		var artifacts []string
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(iterDir, name), []byte(body), 0o644); err != nil {
				m.fail(run, err)
				return
			}
			artifacts = append(artifacts, name)
		}
		run.logf("iteration %d: wrote %s", i, strings.Join(artifacts, ", "))

		// Draw: original generative SVG art from the plan's palette.
		drawn, err := drawAssets(iterDir, plan.Assets, plan.Palette)
		if err != nil {
			m.fail(run, err)
			return
		}
		artifacts = append(artifacts, drawn...)
		run.logf("iteration %d: drew %s", i, strings.Join(drawn, ", "))

		// Look: mechanical check, then screenshot + model critique.
		issues := m.verify(ctx, run, iterDir, files)
		for _, issue := range issues {
			run.logf("  - %s", issue)
		}

		run.mu.Lock()
		run.Iterations = append(run.Iterations, Iteration{N: i, Issues: issues, Artifacts: artifacts})
		run.Artifacts = artifacts
		run.mu.Unlock()

		if len(issues) < bestIssues {
			best, bestIssues = i, len(issues)
		}
		if len(issues) == 0 {
			break
		}
		lastIssues = issues
	}

	// Keep the best pass as the final site.
	siteDir := filepath.Join(run.dir, "site")
	if err := copyTree(filepath.Join(run.dir, fmt.Sprintf("iter-%d", best)), siteDir); err != nil {
		m.fail(run, err)
		return
	}
	run.mu.Lock()
	run.OK = bestIssues == 0
	run.mu.Unlock()
	run.logf("done: kept iteration %d (%d issue(s)); site is ready in %s", best, bestIssues, siteDir)
}

// fail marks the run failed and journals why.
func (m *Manager) fail(run *Run, err error) {
	run.mu.Lock()
	run.State = StateFailed
	run.Err = err.Error()
	run.mu.Unlock()
	run.logf("failed: %s", err)
}

const planSystem = `You plan small single-page websites. Reply with ONLY a JSON object, no prose, no code fences:
{"title": string, "sections": [string], "palette": ["#hex", ... up to 5 colors], "assets": [2 or 3 short art asset names like "hero", "texture", "badge"]}
The palette sets the whole mood of the site. The assets are original SVG artworks that will be generated from the palette.`

// plan turns the requirement into the one-line site plan.
func (m *Manager) plan(ctx context.Context, run *Run) *sitePlan {
	out, err := m.llm.Chat(ctx, planSystem, "Requirement: "+run.Goal)
	if err == nil {
		var p sitePlan
		if json.Unmarshal([]byte(extractJSON(out)), &p) == nil && p.Title != "" {
			if len(p.Palette) == 0 {
				p.Palette = fallbackPalette
			}
			return &p
		}
	}
	// A weak plan is no reason to stop the night shift — fall back and go on.
	if err != nil {
		run.logf("plan: model unreachable (%v) — using a fallback plan", err)
	} else {
		run.logf("plan: could not parse the model's plan — using a fallback")
	}
	return &sitePlan{Title: run.Goal, Sections: []string{"hero", "about", "contact"}, Palette: fallbackPalette, Assets: []string{"hero", "texture"}}
}

const writeSystem = `You write complete, self-contained single-page websites. Output exactly three files in this format and nothing else:

=== index.html ===
(full html)
=== style.css ===
(full css)
=== app.js ===
(full js)

Rules:
- index.html links style.css and app.js and the listed asset files under assets/.
- No external URLs of any kind: no CDN, no web fonts, no remote images.
- The site must be complete and polished: real copy, working buttons, responsive layout.`

// write produces the initial three site files.
func (m *Manager) write(ctx context.Context, run *Run, plan *sitePlan) (map[string]string, error) {
	user := fmt.Sprintf("Requirement: %s\nPlan: title %q, sections [%s], palette %s.\nArt assets available: %s (SVG files under assets/).",
		run.Goal, plan.Title, strings.Join(plan.Sections, ", "), strings.Join(plan.Palette, " "), strings.Join(assetPaths(plan), ", "))
	out, err := m.llm.Chat(ctx, writeSystem, user)
	if err != nil {
		return nil, err
	}
	return completeFiles(parseFiles(out), out, run), nil
}

// fix asks the model to revise the files in light of what was seen.
func (m *Manager) fix(ctx context.Context, run *Run, plan *sitePlan, files map[string]string, issues []string) (map[string]string, error) {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Requirement: %s\nPlan title: %q\n\nThese problems were found in the current version:\n", run.Goal, plan.Title)
	for _, issue := range issues {
		fmt.Fprintf(&sb, "- %s\n", issue)
	}
	sb.WriteString("\nCurrent files:\n")
	for _, name := range []string{"index.html", "style.css", "app.js"} {
		fmt.Fprintf(&sb, "\n=== %s ===\n%s\n", name, files[name])
	}
	sb.WriteString("\nFix the problems and output all three files again, complete.")
	out, err := m.llm.Chat(ctx, writeSystem, sb.String())
	if err != nil {
		return nil, err
	}
	return completeFiles(parseFiles(out), out, run), nil
}

// markerRe finds the "=== filename ===" lines the model is asked to emit.
var markerRe = regexp.MustCompile(`^===\s*([A-Za-z0-9._/-]+)\s*===\s*$`)

// parseFiles splits a model reply into files by the marker format.
func parseFiles(out string) map[string]string {
	files := map[string]string{}
	var cur strings.Builder
	name := ""
	flush := func() {
		if name != "" {
			files[name] = strings.TrimSpace(cur.String()) + "\n"
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if m := markerRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			flush()
			name = filepath.Base(m[1])
			cur.Reset()
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			continue // stray code fence around a file
		}
		cur.WriteString(line + "\n")
	}
	flush()
	return files
}

// completeFiles guarantees the trio exists: a missing index.html gets the raw
// reply (models sometimes skip the markers), missing css/js get minimal stubs
// so the page at least stands up while the fix loop improves it.
func completeFiles(files map[string]string, raw string, run *Run) map[string]string {
	if files["index.html"] == "" {
		run.logf("the model skipped the file markers — treating its whole reply as index.html")
		files["index.html"] = raw
	}
	if files["style.css"] == "" {
		run.logf("no style.css in the reply — writing a minimal one")
		files["style.css"] = "body{font-family:system-ui,sans-serif;margin:0;}\n"
	}
	if files["app.js"] == "" {
		run.logf("no app.js in the reply — writing an empty script")
		files["app.js"] = "// interactivity goes here\n"
	}
	return map[string]string{
		"index.html": files["index.html"],
		"style.css":  files["style.css"],
		"app.js":     files["app.js"],
	}
}

// critiqueSystem is the eye the factory looks through.
const critiqueSystem = `You are QA for a single-page website. Judge what you are given: does the layout render, do buttons and controls exist, do images fit, what is broken?
Reply with ONLY a JSON object {"ok": true|false, "issues": [string]}. List only real, fixable problems; an empty issues list means the site is finished.`

// verify looks at an iteration and returns its issues: the mechanical check
// always runs; on top of that the model critiques the screenshot when a
// browser and a vision model are available, otherwise the source.
func (m *Manager) verify(ctx context.Context, run *Run, dir string, files map[string]string) []string {
	issues := mechanicalCheck(dir)

	pngPath := filepath.Join(dir, "shot.png")
	tookShot := false
	if browser, ok := findBrowser(); ok {
		if err := screenshot(ctx, browser, filepath.Join(dir, "index.html"), pngPath); err != nil {
			run.logf("look: screenshot failed (%v) — judging from source", err)
		} else {
			tookShot = true
			run.logf("look: screenshot taken with %s", filepath.Base(browser))
		}
	} else {
		run.logf("look: no headless browser found — judging from source")
	}

	var reply string
	var err error
	if tookShot && m.llm.vision {
		png, rerr := os.ReadFile(pngPath)
		if rerr == nil {
			reply, err = m.llm.ChatVision(ctx, critiqueSystem, "Here is a screenshot of the page. "+critiqueAsk(), png)
		} else {
			err = rerr
		}
	} else {
		reply, err = m.llm.Chat(ctx, critiqueSystem, sourceForCritique(files))
	}
	if err != nil {
		run.logf("look: model critique failed (%v) — keeping the mechanical check only", err)
		return issues
	}

	var verdict struct {
		OK     bool     `json:"ok"`
		Issues []string `json:"issues"`
	}
	if json.Unmarshal([]byte(extractJSON(reply)), &verdict) != nil {
		run.logf("look: could not parse the critique — keeping the mechanical check only")
		return issues
	}
	return append(issues, verdict.Issues...)
}

func critiqueAsk() string {
	return "Does the layout render, do buttons exist, do images fit, what's broken? Answer as JSON {ok:bool, issues:[...]}."
}

// sourceForCritique packs the three files into one prompt, bounded so a
// rambling model cannot blow the context window.
func sourceForCritique(files map[string]string) string {
	var sb strings.Builder
	sb.WriteString("Here is the site's source. " + critiqueAsk() + "\n")
	for _, name := range []string{"index.html", "style.css", "app.js"} {
		fmt.Fprintf(&sb, "\n=== %s ===\n%s\n", name, trunc(files[name], 8000))
	}
	return sb.String()
}

// writeMeta records the run's meta.json beside the journal.
func (m *Manager) writeMeta(run *Run) {
	snap := run.snapshot()
	meta := map[string]any{
		"id":          snap.ID,
		"goal":        snap.Goal,
		"state":       snap.State,
		"model":       m.llm.Model(),
		"ok":          snap.OK,
		"started_at":  snap.StartedAt,
		"finished_at": snap.FinishedAt,
	}
	iters := make([]map[string]any, 0, len(snap.Iterations))
	for _, it := range snap.Iterations {
		iters = append(iters, map[string]any{"n": it.N, "issues": len(it.Issues)})
	}
	meta["iterations"] = iters
	b, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(run.dir, "meta.json"), b, 0o644)
}

// copyTree copies a directory recursively; screenshots stay behind in the
// iteration dirs since they are evidence, not site content.
func copyTree(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == "shot.png" {
			continue
		}
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.IsDir() {
			if err := copyTree(from, to); err != nil {
				return err
			}
			continue
		}
		b, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		if err := os.WriteFile(to, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// assetPaths lists the planned asset file paths as the site will reference them.
func assetPaths(plan *sitePlan) []string {
	out := make([]string, 0, len(plan.Assets))
	for i, a := range plan.Assets {
		out = append(out, "assets/"+sanitizeAssetName(a, i)+".svg")
	}
	return out
}

// extractJSON pulls the first {...} object out of a reply, tolerating models
// that wrap it in prose or code fences.
func extractJSON(s string) string {
	start := strings.IndexByte(s, '{')
	end := strings.LastIndexByte(s, '}')
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}
