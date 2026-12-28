package wsframe

import (
	"bytes"
	"errors"
	"testing"
)

// Property: ReadHeader rejects RFC 6455 reserved data (0x3-0x7) and control
// (0xB-0xF) opcodes with *ProtocolError before any caller reads payload bytes.
func TestWSFrameRejectsReservedOpcode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame []byte
	}{
		{"reserved data opcode 0x3", []byte{0x83, 0x00}},
		{"reserved data opcode 0x7", []byte{0x87, 0x05}},
		{"reserved control opcode 0xB", []byte{0x8B, 0x00}},
		{"reserved control opcode 0xF", []byte{0x8F, 0x00}},
	} {
		_, err := ReadHeader(bytes.NewReader(tc.frame))
		if _, ok := errors.AsType[*ProtocolError](err); !ok {
			t.Errorf("%s: ReadHeader = %v, want *ProtocolError", tc.name, err)
		}
	}
}

func TestReadHeaderRefusesWhatRFC6455Forbids(t *testing.T) {
	for _, tc := range []struct {
		name  string
		frame []byte
	}{
		{"reserved bit", []byte{0x80 | 0x40 | 0x1, 0x00}},
		{"fragmented ping", []byte{0x09, 0x00}},
		{"16-bit length under 126", []byte{0x81, 126, 0x00, 0x7D}},
		{"64-bit length under 65536", []byte{0x81, 127, 0, 0, 0, 0, 0, 0, 0xFF, 0xFF}},
		{"ping over 125 bytes", []byte{0x89, 126, 0x00, 0x7E}},
		{"64-bit length with its top bit set", []byte{0x81, 127, 0x80, 0, 0, 0, 0, 0, 0, 0x01}},
	} {
		_, err := ReadHeader(bytes.NewReader(tc.frame))
		if _, ok := errors.AsType[*ProtocolError](err); !ok {
			t.Errorf("%s: ReadHeader = %v, want a ProtocolError", tc.name, err)
		}
	}
}

func TestFramesRoundTrip(t *testing.T) {
	for _, n := range []int{0, 1, 125, 126, 0xFFFF, 0x10000, 70000} {
		payload := bytes.Repeat([]byte{'x'}, n)
		frame := append(AppendHeader(nil, 0x2, n), payload...)
		r := bytes.NewReader(frame)
		h, err := ReadHeader(r)
		if err != nil || !h.Fin || h.Opcode != 0x2 || h.Masked || h.Length != uint64(n) {
			t.Fatalf("%d bytes: header %+v, %v", n, h, err)
		}
		got, err := ReadPayload(r, h)
		if err != nil || !bytes.Equal(got, payload) || r.Len() != 0 {
			t.Fatalf("%d bytes: payload of %d, %v, %d left", n, len(got), err, r.Len())
		}
	}
	masked := []byte{0x81, 0x80 | 2, 1, 2, 3, 4, 'h' ^ 1, 'i' ^ 2}
	r := bytes.NewReader(masked)
	h, _ := ReadHeader(r)
	if got, err := ReadPayload(r, h); err != nil || string(got) != "hi" {
		t.Fatalf("masked frame read %q, %v", got, err)
	}
	if got := AcceptKey("dGhlIHNhbXBsZSBub25jZQ=="); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("AcceptKey = %q, want the RFC 6455 example", got)
	}
}
