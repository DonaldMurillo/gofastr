package ws

import (
	"bufio"
	"errors"
	"net"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/internal/wsframe"
)

func TestReadFrameRefusesRFC6455ProtocolErrors(t *testing.T) {
	for _, tc := range []struct {
		name     string
		frame    []byte
		protocol bool
	}{
		{"masked text", []byte{0x81, 0x80 | 2, 1, 2, 3, 4, 'h' ^ 1, 'i' ^ 2}, false},
		{"reserved bit", []byte{0x81 | 0x40, 0x80 | 2, 0, 0, 0, 0, 'h', 'i'}, true},
		{"16-bit length under 126", []byte{0x81, 0x80 | 126, 0, 2, 0, 0, 0, 0, 'h', 'i'}, true},
		{"64-bit length under 65536", []byte{0x81, 0x80 | 127, 0, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 'h', 'i'}, true},
		{"fragmented ping", []byte{0x09, 0x80, 0, 0, 0, 0}, true},
		{"unmasked text", []byte{0x81, 2, 'h', 'i'}, true},
		{"64-bit length with its top bit set", []byte{0x81, 0x80 | 127, 0x80, 0, 0, 0, 0, 0, 0, 2, 0, 0, 0, 0, 'h', 'i'}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()
			go client.Write(tc.frame)
			conn := &Conn{netConn: server, reader: bufio.NewReader(server)}
			_, _, payload, err := conn.readFrame(gate.MaxCommandBytes, false)
			_, protocol := errors.AsType[*wsframe.ProtocolError](err)
			if protocol != tc.protocol {
				t.Fatalf("readFrame = %q, %v; protocol error %v, want %v", payload, err, protocol, tc.protocol)
			}
			if !tc.protocol && string(payload) != "hi" {
				t.Fatalf("payload %q, want hi", payload)
			}
		})
	}
}
