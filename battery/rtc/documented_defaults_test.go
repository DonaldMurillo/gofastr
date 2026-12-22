package rtc

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The numbers are rtc.md's, written out.

func TestDefaultRoomHolds8Peers(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	for i := range 8 {
		c, _ := join(t, base, "room1", "p"+strconv.Itoa(i))
		defer c.close()
	}
	// A refused socket is accepted, then closed with the reason's code.
	c := wsDial(t, base+"/ws/room1?peer=p8")
	defer c.close()
	if _, err := c.recv(5 * time.Second); !errors.Is(err, errClosed) || c.closeCode != 4409 {
		t.Errorf("a ninth peer: %v with close code %d, want 4409", err, c.closeCode)
	}
}

func TestDefaultSignalIsUpTo48KiB(t *testing.T) {
	base := startSignaler(t, newTestSignaler(t, Config{}))
	a, _ := join(t, base, "room1", "pA")
	defer a.close()
	b, _ := join(t, base, "room1", "pB")
	defer b.close()
	send := func(size int) { // the payload is a JSON string, quotes included
		a.send(map[string]any{"kind": "signal", "to": "pB", "type": "offer", "data": strings.Repeat("x", size-2)})
	}
	send(48 << 10)
	b.expectEnv(t, "signal")
	send(48<<10 + 1)
	for {
		if _, err := a.recv(5 * time.Second); err != nil {
			if !errors.Is(err, errClosed) {
				t.Errorf("the sender of 48 KiB and a byte: %v, want its socket closed", err)
			}
			return
		}
	}
}
