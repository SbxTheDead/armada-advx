package agent

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"
)

// streamEvents holds a long-lived SSE connection to the control plane and runs
// tasks the instant a "wake" arrives — turning the poll loop into a fallback.
// It reconnects with backoff if the connection drops. Push is best-effort: if
// the server doesn't support it (501) or the network is flaky, the periodic
// poll still delivers work.
func streamEvents(ctx context.Context, client *Client, rs runners, log *slog.Logger) {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return
		}
		if err := connectAndStream(ctx, client, rs, log); err != nil && ctx.Err() == nil {
			log.Debug("event stream disconnected; will retry", "err", err, "in", backoff)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

func connectAndStream(ctx context.Context, client *Client, rs runners, log *slog.Logger) error {
	resp, err := client.OpenEventStream(ctx)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("event stream returned %d", resp.StatusCode)
	}
	log.Info("push connected (SSE)")

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		// A "wake" event means: claim and run your tasks now.
		if sc.Text() == "event: wake" {
			pollAndRunTasks(ctx, client, rs, log)
		}
		if ctx.Err() != nil {
			return nil
		}
	}
	return sc.Err()
}
