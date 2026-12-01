package wstest

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestMaskedTextFrameIsAValidClientFrame(t *testing.T) {
	for _, n := range []int{0, 1, 125, 126, 0xFFFF, 0x10000} {
		payload := bytes.Repeat([]byte("xyz"), n/3+1)[:n]
		f := MaskedTextFrame(payload)
		if f[0] != 0x81 {
			t.Fatalf("len %d: first byte %#x, want FIN and the text opcode", n, f[0])
		}
		if f[1]&0x80 == 0 {
			t.Fatalf("len %d: mask bit not set", n)
		}
		length, off := int(f[1]&0x7F), 2
		switch length {
		case 126:
			length, off = int(binary.BigEndian.Uint16(f[2:4])), 4
		case 127:
			length, off = int(binary.BigEndian.Uint64(f[2:10])), 10
		}
		wantOff := map[bool]int{n < 126: 2, n >= 126 && n <= 0xFFFF: 4, n > 0xFFFF: 10}[true]
		if length != n || off != wantOff {
			t.Fatalf("len %d: header says %d with payload at %d, want %d at %d", n, length, off, n, wantOff)
		}
		mask, body := f[off:off+4], f[off+4:]
		if len(body) != n {
			t.Fatalf("len %d: body is %d bytes", n, len(body))
		}
		for i := range body {
			body[i] ^= mask[i%4]
		}
		if !bytes.Equal(body, payload) {
			t.Fatalf("len %d: unmasked body differs from the payload", n)
		}
	}
}
