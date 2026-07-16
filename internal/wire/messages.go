package wire

import (
	"encoding/binary"
	"errors"
	"math"
)

// errShort is returned when a payload is truncated.
var errShort = errors.New("wire: short payload")

// --- primitive buffer codec ---

type buf struct{ b []byte }

func (w *buf) u8(v uint8)    { w.b = append(w.b, v) }
func (w *buf) u64(v uint64)  { w.b = binary.BigEndian.AppendUint64(w.b, v) }
func (w *buf) i64(v int64)   { w.u64(uint64(v)) }
func (w *buf) f64(v float64) { w.u64(math.Float64bits(v)) }
func (w *buf) str(s string) {
	w.b = binary.BigEndian.AppendUint16(w.b, uint16(len(s)))
	w.b = append(w.b, s...)
}

type reader struct {
	b   []byte
	pos int
}

func (r *reader) u8() (uint8, error) {
	if r.pos+1 > len(r.b) {
		return 0, errShort
	}
	v := r.b[r.pos]
	r.pos++
	return v, nil
}

func (r *reader) u64() (uint64, error) {
	if r.pos+8 > len(r.b) {
		return 0, errShort
	}
	v := binary.BigEndian.Uint64(r.b[r.pos:])
	r.pos += 8
	return v, nil
}

func (r *reader) i64() (int64, error)   { v, err := r.u64(); return int64(v), err }
func (r *reader) f64() (float64, error) { v, err := r.u64(); return math.Float64frombits(v), err }

func (r *reader) str() (string, error) {
	if r.pos+2 > len(r.b) {
		return "", errShort
	}
	n := int(binary.BigEndian.Uint16(r.b[r.pos:]))
	r.pos += 2
	if r.pos+n > len(r.b) {
		return "", errShort
	}
	s := string(r.b[r.pos : r.pos+n])
	r.pos += n
	return s, nil
}

// --- Hello (agent → server) ---

type Hello struct {
	APIKey       string
	AgentVersion string
}

func (h Hello) Encode() []byte {
	var w buf
	w.str(h.APIKey)
	w.str(h.AgentVersion)
	return w.b
}

func DecodeHello(p []byte) (Hello, error) {
	r := reader{b: p}
	var h Hello
	var err error
	if h.APIKey, err = r.str(); err != nil {
		return h, err
	}
	if h.AgentVersion, err = r.str(); err != nil {
		return h, err
	}
	return h, nil
}

// --- HelloAck (server → agent) ---

type HelloAck struct {
	OK       bool
	SystemID string
	Message  string
}

func (a HelloAck) Encode() []byte {
	var w buf
	w.u8(b2i(a.OK))
	w.str(a.SystemID)
	w.str(a.Message)
	return w.b
}

func DecodeHelloAck(p []byte) (HelloAck, error) {
	r := reader{b: p}
	var a HelloAck
	ok, err := r.u8()
	if err != nil {
		return a, err
	}
	a.OK = ok == 1
	if a.SystemID, err = r.str(); err != nil {
		return a, err
	}
	if a.Message, err = r.str(); err != nil {
		return a, err
	}
	return a, nil
}

// --- Heartbeat (agent → server) ---

// Metrics mirrors the resource snapshot on the wire (kept independent of the
// domain package so wire stays a pure protocol library).
type Metrics struct {
	CPUPercent     float64
	MemUsedBytes   uint64
	MemTotalBytes  uint64
	DiskUsedBytes  uint64
	DiskTotalBytes uint64
	Load1          float64
	NetRxBytes     uint64
	NetTxBytes     uint64
	TempCelsius    float64
}

type Heartbeat struct {
	AgentVersion string
	Uptime       int64
	Metrics      Metrics
	Problem      bool
	Message      string
}

func (h Heartbeat) Encode() []byte {
	var w buf
	w.str(h.AgentVersion)
	w.i64(h.Uptime)
	m := h.Metrics
	w.f64(m.CPUPercent)
	w.u64(m.MemUsedBytes)
	w.u64(m.MemTotalBytes)
	w.u64(m.DiskUsedBytes)
	w.u64(m.DiskTotalBytes)
	w.f64(m.Load1)
	w.u64(m.NetRxBytes)
	w.u64(m.NetTxBytes)
	w.f64(m.TempCelsius)
	w.u8(b2i(h.Problem))
	w.str(h.Message)
	return w.b
}

func DecodeHeartbeat(p []byte) (Heartbeat, error) {
	r := reader{b: p}
	var h Heartbeat
	var err error
	if h.AgentVersion, err = r.str(); err != nil {
		return h, err
	}
	if h.Uptime, err = r.i64(); err != nil {
		return h, err
	}
	m := &h.Metrics
	if m.CPUPercent, err = r.f64(); err != nil {
		return h, err
	}
	if m.MemUsedBytes, err = r.u64(); err != nil {
		return h, err
	}
	if m.MemTotalBytes, err = r.u64(); err != nil {
		return h, err
	}
	if m.DiskUsedBytes, err = r.u64(); err != nil {
		return h, err
	}
	if m.DiskTotalBytes, err = r.u64(); err != nil {
		return h, err
	}
	if m.Load1, err = r.f64(); err != nil {
		return h, err
	}
	if m.NetRxBytes, err = r.u64(); err != nil {
		return h, err
	}
	if m.NetTxBytes, err = r.u64(); err != nil {
		return h, err
	}
	if m.TempCelsius, err = r.f64(); err != nil {
		return h, err
	}
	prob, err := r.u8()
	if err != nil {
		return h, err
	}
	h.Problem = prob == 1
	if h.Message, err = r.str(); err != nil {
		return h, err
	}
	return h, nil
}

// EncodeError builds an error payload.
func EncodeError(msg string) []byte {
	var w buf
	w.str(msg)
	return w.b
}

// DecodeError reads an error payload.
func DecodeError(p []byte) string {
	r := reader{b: p}
	s, _ := r.str()
	return s
}

func b2i(v bool) uint8 {
	if v {
		return 1
	}
	return 0
}
