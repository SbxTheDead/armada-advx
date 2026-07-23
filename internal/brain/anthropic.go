package brain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// anthropic is the opt-in cloud brain: it calls the Claude Messages API directly
// over HTTP (no SDK, to keep Armada dependency-free and small on the host it runs
// on). Use it when you want more capable planning than a small local model can
// give — with the understanding that, unlike the Ollama backend, prompts leave
// the machine.
//
// Wire format per the Messages API: POST /v1/messages with x-api-key and
// anthropic-version headers; the reply's content is a list of blocks, and the
// text lives in the "text" blocks.
type anthropic struct {
	key   string
	model string
}

func (a *anthropic) Name() string { return "anthropic:" + a.model }

func (a *anthropic) Complete(ctx context.Context, system, user string) (string, error) {
	reqBody, _ := json.Marshal(map[string]any{
		"model":      a.model,
		"max_tokens": 1024,
		"system":     system,
		"messages": []map[string]string{
			{"role": "user", "content": user},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages", bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", a.key)
	req.Header.Set("anthropic-version", "2023-06-01")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("anthropic returned %s: %s", resp.Status, string(b))
	}
	var out struct {
		StopReason string `json:"stop_reason"`
		Content    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	if out.StopReason == "refusal" {
		return "", fmt.Errorf("the model declined this request")
	}
	var sb bytes.Buffer
	for _, c := range out.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	return sb.String(), nil
}
