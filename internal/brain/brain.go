// Package brain turns a plain-language goal into a concrete task the daemon can
// run, and summarizes what the daemon did while you were away. It is the only
// part of Armada that talks to a language model, and it is deliberately
// pluggable: the default provider is a model running locally (Ollama), so on the
// machine that is yours, your words never have to leave the box. A cloud
// provider is available as an opt-in for when you want more capable output.
//
// Both providers are spoken to over plain HTTP with no SDK, keeping Armada's
// zero-dependency, standard-library-only footprint intact — which matters on the
// small always-on host this is built to live on.
package brain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// Provider is a minimal text-completion backend. Anything that can turn a
// system + user prompt into text can be a brain.
type Provider interface {
	Complete(ctx context.Context, system, user string) (string, error)
	Name() string
}

// Brain plans and summarizes using a Provider.
type Brain struct{ p Provider }

// PlannedTask is the brain's structured proposal for a task. The daemon maps it
// onto its own task model; keeping it separate keeps the brain free of any
// dependency on the daemon.
type PlannedTask struct {
	Name            string `json:"name"`
	Runtime         string `json:"runtime"`          // "command" | "python"
	Kind            string `json:"kind"`             // "service" | "scheduled"
	Body            string `json:"body"`             // shell command or python source
	IntervalSeconds int    `json:"interval_seconds"` // for scheduled tasks (0 = daemon default)
}

// FromEnv builds a Brain from the environment, or returns (nil, nil) when no
// brain is configured — the daemon runs fine without one.
//
//	ARMADA_BRAIN            "ollama" (default) | "anthropic" | "off"
//	ARMADA_BRAIN_MODEL      model name (defaults per provider)
//	ARMADA_OLLAMA_URL       local Ollama endpoint (default http://127.0.0.1:11434)
//	ANTHROPIC_API_KEY       required when ARMADA_BRAIN=anthropic
func FromEnv() (*Brain, error) {
	switch strings.ToLower(os.Getenv("ARMADA_BRAIN")) {
	case "", "ollama":
		model := envOr("ARMADA_BRAIN_MODEL", "llama3.2:3b")
		url := envOr("ARMADA_OLLAMA_URL", "http://127.0.0.1:11434")
		return &Brain{p: &ollama{url: url, model: model}}, nil
	case "anthropic":
		key := os.Getenv("ANTHROPIC_API_KEY")
		if key == "" {
			return nil, fmt.Errorf("ARMADA_BRAIN=anthropic but ANTHROPIC_API_KEY is not set")
		}
		model := envOr("ARMADA_BRAIN_MODEL", "claude-opus-4-8")
		return &Brain{p: &anthropic{key: key, model: model}}, nil
	case "off", "none":
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown ARMADA_BRAIN %q (want ollama, anthropic, or off)", os.Getenv("ARMADA_BRAIN"))
	}
}

// Provider reports which backend is in use (for status output).
func (b *Brain) Provider() string {
	if b == nil {
		return "none"
	}
	return b.p.Name()
}

const planSystem = `You turn a person's plain-language request into ONE task for a personal always-on daemon to run on their own computer.

Reply with ONLY a JSON object, no prose, no code fences, matching:
{"name": string, "runtime": "command"|"python", "kind": "service"|"scheduled", "body": string, "interval_seconds": integer}

Rules:
- "runtime": "command" means body is a POSIX shell command line; "python" means body is a self-contained Python 3 script.
- "kind": "service" for something that should stay running; "scheduled" for something that runs, finishes, and repeats.
- "interval_seconds": for scheduled tasks, how often to run (e.g. 3600 for hourly). Use 0 for service tasks.
- "name": a short human label.
- Keep body safe and non-destructive. Never delete files, never run as root, never touch anything outside the user's home.`

// Plan asks the model to turn a goal into a concrete task proposal.
func (b *Brain) Plan(ctx context.Context, goal string) (*PlannedTask, error) {
	if b == nil {
		return nil, fmt.Errorf("no brain configured (set ARMADA_BRAIN and, for cloud, ANTHROPIC_API_KEY)")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	out, err := b.p.Complete(ctx, planSystem, goal)
	if err != nil {
		return nil, err
	}
	var pt PlannedTask
	if err := json.Unmarshal([]byte(extractJSON(out)), &pt); err != nil {
		return nil, fmt.Errorf("could not parse a task from the model's reply: %w\nreply was: %s", err, out)
	}
	if pt.Body == "" {
		return nil, fmt.Errorf("the model did not produce a runnable task from that goal")
	}
	if pt.Runtime == "" {
		pt.Runtime = "command"
	}
	if pt.Kind == "" {
		pt.Kind = "service"
	}
	if pt.Name == "" {
		pt.Name = goal
	}
	return &pt, nil
}

const digestSystem = `You are the voice of a person's personal daemon writing them a short morning note about what it did while they were away. Be warm, plain, and brief. Lead with what got done. Use at most a few sentences. No preamble, no headings.`

// Summarize writes a short human digest of the given run notes.
func (b *Brain) Summarize(ctx context.Context, notes string) (string, error) {
	if b == nil {
		return "", fmt.Errorf("no brain configured")
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	return b.p.Complete(ctx, digestSystem, notes)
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

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
