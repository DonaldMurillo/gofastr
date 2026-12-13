// Package wsframe reads and writes RFC 6455 frames for core/stream's
// WebSocketConn and the harness control socket, so both parse alike.
package wsframe

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"io"
)

// Header is one frame's header up to its mask key.
type Header struct {
	Fin    bool
	Opcode byte
	Masked bool
	Length uint64
}

// IsControl reports whether the frame is a close, ping or pong.
func (h Header) IsControl() bool { return h.Opcode >= 0x8 }

// ProtocolError is a header RFC 6455 forbids; the socket closes with 1002.
type ProtocolError struct{ Reason string }

func (e *ProtocolError) Error() string { return "protocol error: " + e.Reason }

// ReadHeader reads a frame header, refusing reserved bits, reserved
// opcodes, a fragmented or oversized control frame, a length not in its
// minimal encoding and a 64-bit length with its most significant bit set.
func ReadHeader(r io.Reader) (Header, error) {
	var b [2]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return Header{}, err
	}
	h := Header{
		Fin:    b[0]&0x80 != 0,
		Opcode: b[0] & 0x0F,
		Masked: b[1]&0x80 != 0,
		Length: uint64(b[1] & 0x7F),
	}
	if b[0]&0x70 != 0 {
		return Header{}, &ProtocolError{"reserved bits set"}
	}
	if isReservedOpcode(h.Opcode) {
		return Header{}, &ProtocolError{"reserved opcode"}
	}
	if h.IsControl() && !h.Fin {
		return Header{}, &ProtocolError{"fragmented control frame"}
	}
	n, err := readLength(r, h.Length)
	if err != nil {
		return Header{}, err
	}
	h.Length = n
	if h.IsControl() && h.Length > 125 {
		return Header{}, &ProtocolError{"oversized control frame"}
	}
	return h, nil
}

func isReservedOpcode(op byte) bool {
	return (op >= 0x3 && op <= 0x7) || op >= 0xB
}

func readLength(r io.Reader, raw uint64) (uint64, error) {
	var b [8]byte
	switch raw {
	case 126:
		if _, err := io.ReadFull(r, b[:2]); err != nil {
			return 0, err
		}
		n := uint64(binary.BigEndian.Uint16(b[:2]))
		if n < 126 {
			return 0, &ProtocolError{"non-minimal 16-bit payload length"}
		}
		return n, nil
	case 127:
		if _, err := io.ReadFull(r, b[:8]); err != nil {
			return 0, err
		}
		n := binary.BigEndian.Uint64(b[:8])
		if n <= 0xFFFF {
			return 0, &ProtocolError{"non-minimal 64-bit payload length"}
		}
		if n>>63 != 0 {
			return 0, &ProtocolError{"64-bit payload length with its most significant bit set"}
		}
		return n, nil
	default:
		return raw, nil
	}
}

// RequireMask refuses a frame a client sent unmasked, which RFC 6455 5.1
// says the server must close the connection on.
func RequireMask(h Header) error {
	if !h.Masked {
		return &ProtocolError{"client frame must be masked"}
	}
	return nil
}

// Close status codes of RFC 6455 7.4.1 that both servers send.
const (
	CloseProtocolError   uint16 = 1002
	ClosePolicyViolation uint16 = 1008
	CloseMessageTooBig   uint16 = 1009
)

// ClosePayload is the body of a Close frame carrying code.
func ClosePayload(code uint16) []byte {
	return binary.BigEndian.AppendUint16(nil, code)
}

const payloadChunk = 32 << 10

// ReadPayload reads h's mask key and payload, in chunks of at most 32 KiB
// so a claimed length allocates only what arrives, and unmasks it.
func ReadPayload(r io.Reader, h Header) ([]byte, error) {
	var mask [4]byte
	if h.Masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return nil, err
		}
	}
	var payload []byte
	if h.Length > 0 {
		chunk := int(min(h.Length, payloadChunk))
		payload = make([]byte, 0, chunk)
		buf := make([]byte, chunk)
		for uint64(len(payload)) < h.Length {
			want := int(min(h.Length-uint64(len(payload)), uint64(len(buf))))
			n, err := io.ReadFull(r, buf[:want])
			if err != nil {
				return nil, err
			}
			payload = append(payload, buf[:n]...)
		}
	}
	if h.Masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return payload, nil
}

// AppendHeader appends the unmasked final-frame header for opcode and an
// n-byte payload, its length in the minimal encoding.
func AppendHeader(b []byte, opcode byte, n int) []byte {
	b = append(b, 0x80|opcode)
	switch {
	case n <= 125:
		return append(b, byte(n))
	case n <= 0xFFFF:
		return binary.BigEndian.AppendUint16(append(b, 126), uint16(n))
	default:
		return binary.BigEndian.AppendUint64(append(b, 127), uint64(n))
	}
}

// AcceptKey is the Sec-WebSocket-Accept value for a Sec-WebSocket-Key.
func AcceptKey(key string) string {
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(h[:])
}
