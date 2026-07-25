package factory

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// LLM is a tiny OpenAI-compatible chat-completions client: plain HTTP, no SDK,
// keeping Armada standard-library-only. Any endpoint that speaks
// /chat/completions works — the local Ollama by default, or an external coding
// model when you point the env vars at one. Configuration:
//
//	ARMADA_FACTORY_BASE_URL  default http://127.0.0.1:11434/v1
//	ARMADA_FACTORY_API_KEY   default "ollama"
//	ARMADA_FACTORY_MODEL     default "qwen2.5:0.5b"
//	ARMADA_FACTORY_VISION    "1" = the model accepts image_url parts
type LLM struct {
	baseURL string
	key     string
	model   string
	vision  bool
	client  *http.Client
}

// LLMFromEnv builds the client from the environment; every field has a default
// aimed at a local Ollama, so the zero configuration works on the home box.
func LLMFromEnv() *LLM {
	return &LLM{
		baseURL: strings.TrimRight(envOr("ARMADA_FACTORY_BASE_URL", "http://127.0.0.1:11434/v1"), "/"),
		key:     envOr("ARMADA_FACTORY_API_KEY", "ollama"),
		model:   envOr("ARMADA_FACTORY_MODEL", "qwen2.5:0.5b"),
		vision:  os.Getenv("ARMADA_FACTORY_VISION") == "1",
		// Small local models are slow; a factory call writes a whole site.
		client: &http.Client{Timeout: 180 * time.Second},
	}
}

// Model reports which model the factory is talking to (for status output).
func (l *LLM) Model() string { return l.model }

// imageRef is the OpenAI multimodal image_url part.
type imageRef struct {
	URL string `json:"url"`
}

// contentPart is one piece of a multimodal message: text or an image.
type contentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageRef `json:"image_url,omitempty"`
}

// message is one chat turn. Content is a string for plain turns, or a
// []contentPart when an image rides along.
type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// Chat sends a plain system+user exchange and returns the reply text. One
// retry on failure — a hiccup should not kill a night-long run.
func (l *LLM) Chat(ctx context.Context, system, user string) (string, error) {
	msgs := []message{
		{Role: "system", Content: system},
		{Role: "user", Content: user},
	}
	return l.chatRetry(ctx, msgs)
}

// ChatVision sends a prompt plus a PNG screenshot for the model to look at.
// Only used when ARMADA_FACTORY_VISION=1; the image goes as a base64 data URL
// so nothing extra needs hosting.
func (l *LLM) ChatVision(ctx context.Context, system, prompt string, png []byte) (string, error) {
	msgs := []message{
		{Role: "system", Content: system},
		{Role: "user", Content: []contentPart{
			{Type: "text", Text: prompt},
			{Type: "image_url", ImageURL: &imageRef{URL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)}},
		}},
	}
	return l.chatRetry(ctx, msgs)
}

// Ping is a cheap reachability check used before accepting a run — better to
// fail the POST with a clear 503 than to start a run that dies at step one.
func (l *LLM) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err := l.do(ctx, []message{{Role: "user", Content: "reply with the word ok"}})
	return err
}

func (l *LLM) chatRetry(ctx context.Context, msgs []message) (string, error) {
	out, err := l.do(ctx, msgs)
	if err != nil {
		out, err = l.do(ctx, msgs)
	}
	return out, err
}

// do performs one chat-completions round trip.
func (l *LLM) do(ctx context.Context, msgs []message) (string, error) {
	reqBody, _ := json.Marshal(map[string]any{
		"model":    l.model,
		"messages": msgs,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.baseURL+"/chat/completions", bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+l.key)

	resp, err := l.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("model endpoint returned %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if len(out.Choices) == 0 || strings.TrimSpace(out.Choices[0].Message.Content) == "" {
		return "", fmt.Errorf("the model returned an empty reply")
	}
	return out.Choices[0].Message.Content, nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
