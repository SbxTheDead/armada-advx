//go:build nats

// This file is compiled only with -tags nats. It is the single place in the
// tree that imports a third-party package, which is what keeps the default
// build standard-library-only.

package dispatch

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	nats "github.com/nats-io/nats.go"
)

// init registers the NATS broker with the build-tag-agnostic Connect path.
func init() { newBroker = newNATSBroker }

// natsBroker fans task wakes across control-plane nodes over a single subject.
//
// Every node subscribes to the same subject and receives every wake, then hands
// it to its local hub, which no-ops unless that agent is connected here. Fanning
// to all nodes rather than routing per-system keeps the design free of dynamic
// per-agent subscription bookkeeping; wakes are tiny, idempotent, and rare next
// to heartbeat traffic, so the extra chatter is not worth optimising away.
type natsBroker struct {
	nc      *nats.Conn
	sub     *nats.Subscription
	subject string
}

func newNATSBroker(url, prefix string, deliver func(tenantID, systemID string), log *slog.Logger) (Broker, error) {
	nc, err := nats.Connect(url,
		nats.Name("armada-server"),
		// Never give up: a control plane that outlives a broker restart must
		// resume dispatch on its own.
		nats.MaxReconnects(-1),
		nats.ReconnectWait(2*time.Second),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			log.Warn("NATS disconnected; wakes are local-only until it returns", "err", err)
		}),
		nats.ReconnectHandler(func(c *nats.Conn) {
			log.Info("NATS reconnected", "url", c.ConnectedUrl())
		}),
		nats.ErrorHandler(func(_ *nats.Conn, s *nats.Subscription, err error) {
			subject := ""
			if s != nil {
				subject = s.Subject
			}
			log.Warn("NATS error", "subject", subject, "err", err)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("connect NATS at %s: %w", url, err)
	}

	b := &natsBroker{nc: nc, subject: prefix + ".tasks"}
	b.sub, err = nc.Subscribe(b.subject, func(m *nats.Msg) {
		var w wake
		if err := json.Unmarshal(m.Data, &w); err != nil {
			log.Warn("dropping malformed wake", "subject", m.Subject, "err", err)
			return
		}
		if w.SystemID == "" {
			return
		}
		deliver(w.TenantID, w.SystemID)
	})
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("subscribe %s: %w", b.subject, err)
	}
	log.Info("NATS dispatch ready", "url", nc.ConnectedUrl(), "subject", b.subject)
	return b, nil
}

// Publish sends the wake. It does not wait for a flush: nats.go's own flusher
// pushes it out sub-millisecond, and blocking a job-creation request on a
// broker round-trip would trade the latency this whole path exists to avoid.
func (b *natsBroker) Publish(tenantID, systemID string) error {
	data, err := json.Marshal(wake{TenantID: tenantID, SystemID: systemID})
	if err != nil {
		return err
	}
	return b.nc.Publish(b.subject, data)
}

func (b *natsBroker) Close() error {
	if b.sub != nil {
		_ = b.sub.Unsubscribe()
	}
	// Drain flushes anything still buffered before closing.
	return b.nc.Drain()
}
