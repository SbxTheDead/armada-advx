package wire

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"sync"
	"time"
)

// Client is an agent-side connection over the binary protocol. It authenticates
// once with Hello, then streams heartbeats. It is safe for a single writer.
type Client struct {
	mu       sync.Mutex
	conn     net.Conn
	SystemID string
}

// Dial connects to a wire server, authenticates, and returns the client.
//
// When tlsCfg is non-nil the connection is TLS: the agent verifies the control
// plane against its trust anchor and presents its own client certificate, so
// the binary channel gets the same confidentiality and mutual authentication as
// the REST channel. A nil tlsCfg dials plaintext TCP and should only be used on
// a trusted local network.
func Dial(ctx context.Context, addr, apiKey, agentVersion string, tlsCfg *tls.Config) (*Client, error) {
	var (
		conn net.Conn
		err  error
	)
	netDialer := &net.Dialer{Timeout: 15 * time.Second}
	if tlsCfg != nil {
		conn, err = (&tls.Dialer{NetDialer: netDialer, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = netDialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("wire dial: %w", err)
	}
	c := &Client{conn: conn}

	if err := WriteFrame(conn, TypeHello, Hello{APIKey: apiKey, AgentVersion: agentVersion}.Encode()); err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	typ, payload, err := ReadFrame(conn)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if typ != TypeHelloAck {
		conn.Close()
		return nil, fmt.Errorf("wire: expected hello-ack, got type %d", typ)
	}
	ack, err := DecodeHelloAck(payload)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if !ack.OK {
		conn.Close()
		return nil, fmt.Errorf("wire: authentication rejected: %s", ack.Message)
	}
	c.SystemID = ack.SystemID
	return c, nil
}

// Heartbeat sends one heartbeat and waits for the server's ack.
func (c *Client) Heartbeat(hb Heartbeat) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := WriteFrame(c.conn, TypeHeartbeat, hb.Encode()); err != nil {
		return err
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	typ, payload, err := ReadFrame(c.conn)
	if err != nil {
		return err
	}
	switch typ {
	case TypeAck:
		if len(payload) >= 1 && payload[0] != 1 {
			return fmt.Errorf("wire: server rejected heartbeat")
		}
		return nil
	case TypeError:
		return fmt.Errorf("wire: %s", DecodeError(payload))
	default:
		return fmt.Errorf("wire: unexpected reply type %d", typ)
	}
}

// Close terminates the connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn.Close()
}
