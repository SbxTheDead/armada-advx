// Package wire implements Armada's custom binary protocol for the high-frequency
// agent channel (authenticate + heartbeat). It is a compact, framed, versioned
// alternative to the JSON/REST channel and coexists with it — REST remains the
// operator/CLI API; wire is an option for telemetry at scale.
//
// Frame layout (all integers big-endian):
//
//	+--------+--------+--------+------------------+------------------+
//	| magic  |version | type   |     length (u32) |    payload...    |
//	| 2 B    | 1 B    | 1 B    |     4 B          |   length bytes   |
//	+--------+--------+--------+------------------+------------------+
//
// The package is pure protocol (standard library only, no domain/service deps);
// callers map wire messages to/from their own types at the boundary.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Protocol constants.
const (
	magic0     = 'A'
	magic1     = 'R'
	Version    = 1
	maxPayload = 1 << 20 // 1 MiB frame cap
	headerLen  = 8
)

// Message types.
const (
	TypeHello     uint8 = 1 // agent → server: credentials
	TypeHelloAck  uint8 = 2 // server → agent: enrollment result
	TypeHeartbeat uint8 = 3 // agent → server: liveness + metrics
	TypeAck       uint8 = 4 // server → agent: heartbeat accepted
	TypeError     uint8 = 5 // either direction: error string
)

// ErrBadMagic indicates the stream is not an Armada wire stream.
var ErrBadMagic = errors.New("wire: bad magic")

// ErrVersion indicates an unsupported protocol version.
var ErrVersion = errors.New("wire: unsupported version")

// WriteFrame writes one framed message.
func WriteFrame(w io.Writer, typ uint8, payload []byte) error {
	if len(payload) > maxPayload {
		return fmt.Errorf("wire: payload too large (%d > %d)", len(payload), maxPayload)
	}
	var hdr [headerLen]byte
	hdr[0] = magic0
	hdr[1] = magic1
	hdr[2] = Version
	hdr[3] = typ
	binary.BigEndian.PutUint32(hdr[4:8], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// ReadFrame reads one framed message, returning its type and payload.
func ReadFrame(r io.Reader) (typ uint8, payload []byte, err error) {
	var hdr [headerLen]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	if hdr[0] != magic0 || hdr[1] != magic1 {
		return 0, nil, ErrBadMagic
	}
	if hdr[2] != Version {
		return 0, nil, ErrVersion
	}
	typ = hdr[3]
	n := binary.BigEndian.Uint32(hdr[4:8])
	if n > maxPayload {
		return 0, nil, fmt.Errorf("wire: payload too large (%d)", n)
	}
	if n > 0 {
		payload = make([]byte, n)
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return typ, payload, nil
}
