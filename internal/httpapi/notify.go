package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/SbxTheDead/armada/internal/domain"
)

// notifier posts device-join notifications to an operator-configured webhook.
// The URL is supplied by the operator (e.g. a Slack/Discord/Teams incoming
// webhook); it is never hardcoded. Notifications are best-effort and never block
// or fail an enrollment.
type notifier struct {
	url  string
	http *http.Client
}

func newNotifier(url string) *notifier {
	if url == "" {
		return nil
	}
	return &notifier{url: url, http: &http.Client{Timeout: 10 * time.Second}}
}

// joinPayload is the message body. The `content` field renders in Discord/Slack;
// the structured fields are there for generic consumers (both ignore fields they
// don't use).
type joinPayload struct {
	Content  string            `json:"content"`
	Event    string            `json:"event"`
	SystemID string            `json:"system_id"`
	Name     string            `json:"name"`
	FQDN     string            `json:"fqdn"`
	OS       string            `json:"os"`
	Arch     string            `json:"arch"`
	Region   string            `json:"region,omitempty"`
	Tags     []string          `json:"tags,omitempty"`
	IP       string            `json:"ip,omitempty"`
	Extra    map[string]string `json:"extra,omitempty"`
}

// NotifyJoin sends a best-effort join notification. It runs in the caller's
// goroutine budget via a short-lived context and swallows errors (logged by the
// caller's recover/log path is not needed — this is fire-and-forget).
func (s *Server) notifyJoin(sys *domain.System, ip string) {
	if s.notify == nil {
		return
	}
	p := joinPayload{
		Event:    "device.join",
		SystemID: sys.ID,
		Name:     sys.Name,
		FQDN:     sys.FQDN,
		OS:       sys.OS,
		Arch:     sys.Arch,
		Region:   sys.Region,
		Tags:     sys.Tags,
		IP:       ip,
	}
	p.Content = fmt.Sprintf("🟢 Device joined: **%s** (%s/%s) region=%s ip=%s tags=%s",
		nonEmpty(sys.Name, sys.FQDN), dashOr(sys.OS), dashOr(sys.Arch),
		dashOr(sys.Region), dashOr(ip), strings.Join(sys.Tags, ","))

	body, err := json.Marshal(p)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.notify.url, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.notify.http.Do(req)
	if err != nil {
		s.log.Warn("join webhook failed", "err", err)
		return
	}
	_ = resp.Body.Close()
}

func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func dashOr(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
