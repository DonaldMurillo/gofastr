package mdns

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// On a machine with a multicast-capable interface, the responder answers
// a real one-shot query sent to 224.0.0.251:5353 from another socket.
// Without one (a sandbox with only loopback) it skips.
func TestRealMulticastQuery(t *testing.T) {
	if testing.Short() {
		t.Skip("uses the network")
	}
	conns, err := openConns()
	if err != nil {
		t.Skipf("no multicast here: %v", err)
	}
	r := newResponder("gofastr-mdns-test.local.", conns, func(int) []netip.Addr { return []netip.Addr{lanIP} }, quiet())
	r.interval = 10 * time.Millisecond
	if err := r.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer r.stop()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.WriteTo(query(t, 31, "gofastr-mdns-test.local.", dnsmessage.TypeA, dnsmessage.ClassINET), group4); err != nil {
		t.Skipf("cannot send multicast here: %v", err)
	}
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1500)
	n, _, err := c.ReadFrom(buf)
	if err != nil {
		t.Skipf("no multicast loopback here: %v", err)
	}
	m := parse(t, buf[:n])
	if m.hdr.ID != 31 || len(m.answers) != 1 || addrOf(m.answers[0]) != lanIP {
		t.Errorf("reply %+v", m)
	}
}
