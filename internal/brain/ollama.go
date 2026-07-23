package brain

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// ollama talks to a local Ollama server (https://ollama.com) over its HTTP API.
// This is the default, local-first brain: the model runs on the same machine, so
// prompts never leave the box. On a small host (like the Orange Pi this is built
// for) run a small model such as llama3.2:3b or qwen2.5:3b.
type ollama struct {
	url   string
	model string
}

func (o *ollama) Name() string { return "ollama:" + o.model }

func (o *ollama) Complete(ctx context.Context, system, user string) (string, error) {
	reqBody, _ := json.Marshal(map[string]any{
		"model":  o.model,
		"stream": false,
		"messages": []map[string]string{
			{"role": "system", "content": system},
			{"role": "user", "content": user},
		},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.url+"/api/chat", bytes.NewReader(reqBody))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("cannot reach a local model at %s — is Ollama running? (ollama serve): %w", o.url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ollama returned %s", resp.Status)
	}
	var out struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Message.Content, nil
}
