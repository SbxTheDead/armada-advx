package main

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// client is a minimal REST client for the operator API. It carries the operator
// bearer token on every request and turns non-2xx responses into apiError.
type client struct {
	baseURL string
	token   string
	http    *http.Client
}

func newClient(cfg config) (*client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.Insecure {
		// Development only: accept any control-plane certificate. Mirrors the
		// agent's ARMADA_TLS_INSECURE escape hatch.
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &client{
		baseURL: cfg.URL,
		token:   cfg.Token,
		http:    &http.Client{Timeout: cfg.Timeout, Transport: tr},
	}, nil
}

// apiError is a non-2xx response, carrying the server's {"error":"..."} message
// when present.
type apiError struct {
	Status int
	Msg    string
}

func (e *apiError) Error() string {
	if e.Msg != "" {
		return fmt.Sprintf("%s (HTTP %d)", e.Msg, e.Status)
	}
	return fmt.Sprintf("HTTP %d", e.Status)
}

// do performs a request and returns the raw response body on success. body may
// be nil for GET/DELETE; when non-nil it is sent as JSON.
func (c *client) do(method, path string, body any) (json.RawMessage, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rdr = bytes.NewReader(b)
	}

	req, err := http.NewRequest(method, c.baseURL+path, rdr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, connError(c.baseURL, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20)) // 8 MiB cap
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &apiError{Status: resp.StatusCode, Msg: decodeErrMsg(raw)}
	}
	return raw, nil
}

// decodeErrMsg extracts the server's {"error":"..."} message, falling back to a
// trimmed snippet of the raw body.
func decodeErrMsg(raw []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		return e.Error
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

// connError gives a friendlier message for the common connection failures,
// which otherwise surface as noisy net/url wrapper text.
func connError(url string, err error) error {
	msg := err.Error()
	switch {
	// "connection refused" on Unix; "actively refused"/"connectex" on Windows.
	case strings.Contains(msg, "connection refused"),
		strings.Contains(msg, "actively refused"),
		strings.Contains(msg, "connectex"):
		return fmt.Errorf("cannot reach control plane at %s: connection refused (is armada-server running?)", url)
	case strings.Contains(msg, "no such host"):
		return fmt.Errorf("cannot resolve control-plane host in %s", url)
	case strings.Contains(msg, "certificate"):
		return fmt.Errorf("TLS verification failed for %s: %v (use --insecure only for self-signed dev certs)", url, err)
	case strings.Contains(msg, "Client.Timeout"):
		return fmt.Errorf("request to %s timed out", url)
	default:
		return err
	}
}
