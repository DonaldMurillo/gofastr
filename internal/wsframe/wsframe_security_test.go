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
