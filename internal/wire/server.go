package wire

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"time"
)

// Handler is the application behind the wire server. It is an interface so the
// wire package stays free of service/domain dependencies (the control plane
// supplies an adapter over its Fleet service).
type Handler interface {
	// Authenticate resolves an agent's API key to its identity, or returns an
	// error to reject the connection.
	Authenticate(apiKey string) (systemID, tenantID string, err error)
	// RecordHeartbeat ingests a heartbeat for an authenticated system.
	RecordHeartbeat(tenantID, systemID string, hb Heartbeat) error
}

// Serve accepts connections on ln and handles the wire protocol until ctx is
// cancelled. Each connection: one Hello (auth), then any number of Heartbeats.
func Serve(ctx context.Context, ln net.Listener, h Handler, log *slog.Logger) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go handleConn(ctx, conn, h, log)
	}
}

func handleConn(ctx context.Context, conn net.Conn, h Handler, log *slog.Logger) {
	defer conn.Close()

	// First frame must be Hello, within a short deadline.
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	typ, payload, err := ReadFrame(conn)
	if err != nil {
		return
	}
	if typ != TypeHello {
		_ = WriteFrame(conn, TypeError, EncodeError("expected hello"))
		return
	}
	hello, err := DecodeHello(payload)
	if err != nil {
		_ = WriteFrame(conn, TypeError, EncodeError("bad hello"))
		return
	}
	systemID, tenantID, err := h.Authenticate(hello.APIKey)
	if err != nil {
		_ = WriteFrame(conn, TypeHelloAck, HelloAck{OK: false, Message: "unauthorized"}.Encode())
		return
	}
	if err := WriteFrame(conn, TypeHelloAck, HelloAck{OK: true, SystemID: systemID}.Encode()); err != nil {
		return
	}
	log.Debug("wire agent connected", "system_id", systemID)

	// Then a stream of heartbeats.
	for {
		if ctx.Err() != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Minute))
		typ, payload, err := ReadFrame(conn)
		if err != nil {
			if !errors.Is(err, io.EOF) && ctx.Err() == nil {
				log.Debug("wire connection closed", "system_id", systemID, "err", err)
			}
			return
		}
		switch typ {
		case TypeHeartbeat:
			hb, err := DecodeHeartbeat(payload)
			if err != nil {
				_ = WriteFrame(conn, TypeError, EncodeError("bad heartbeat"))
				continue
			}
			status := uint8(1) // accepted
			if err := h.RecordHeartbeat(tenantID, systemID, hb); err != nil {
				status = 0
			}
			_ = WriteFrame(conn, TypeAck, []byte{status})
		default:
			_ = WriteFrame(conn, TypeError, EncodeError("unexpected frame"))
		}
	}
}
