package mdns

import (
	"context"
	"log/slog"
	"net"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// On a machine with a multicast-capable interface, the responder answers
// a real one-shot query sent to 224.0.0.251:5353 from another socket. It
// skips only where the network shows it cannot carry the test: a send the
// system refuses, no multicast interface, or a query a second listener on
// the group never hears.
func TestRealMulticastQuery(t *testing.T) {
	if testing.Short() {
		t.Skip("uses the network")
	}
	// macOS refuses the first send, not the socket or the join, when the app
	// behind the test has no Local Network permission.
	check := listen4(t)
	if _, err := check.WriteTo(query(t, 30, "gofastr-mdns-check.local.", dnsmessage.TypeA, dnsmessage.ClassINET), group4); err != nil {
		t.Skipf("cannot send multicast here: %v", err)
	}
	c := listen4(t)
	conns, err := openConns()
	if len(conns) == 0 {
		t.Skipf("no multicast here: %v", err)
	}
	r := newResponder("gofastr-mdns-test.local.", conns, func(int) []netip.Addr { return []netip.Addr{lanIP} }, slog.New(slog.NewTextHandler(t.Output(), nil)))
	r.interval = 10 * time.Millisecond
	if err := r.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer r.stop()
	watch, err := net.ListenMulticastUDP("udp4", nil, group4)
	if err != nil {
		t.Skipf("cannot listen on the IPv4 group here: %v", err)
	}
	defer watch.Close()
	if _, err := c.WriteTo(query(t, 31, "gofastr-mdns-test.local.", dnsmessage.TypeA, dnsmessage.ClassINET), group4); err != nil {
		t.Fatal(err)
	}
	if !hears(watch, 31) {
		t.Skip("this host does not loop multicast back to its own sockets")
	}
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 1500)
	n, _, err := c.ReadFrom(buf)
	if err != nil {
		t.Fatalf("the query reached the group but the responder did not answer: %v", err)
	}
	m := parse(t, buf[:n])
	if m.hdr.ID != 31 || len(m.answers) != 1 || addrOf(m.answers[0]) != lanIP {
		t.Errorf("reply %+v", m)
	}
}

func listen4(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// hears reports whether the query with id reaches l within two seconds.
func hears(l *net.UDPConn, id uint16) bool {
	_ = l.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 9000)
	for {
		n, _, err := l.ReadFrom(buf)
		if err != nil {
			return false
		}
		var p dnsmessage.Parser
		if h, err := p.Start(buf[:n]); err == nil && !h.Response && h.ID == id {
			return true
		}
	}
}

// One interface that cannot join the group does not keep the socket from
// opening on the next.
func TestOpenSkipsAnInterfaceThatCannotJoin(t *testing.T) {
	ifaces := multicastInterfaces()
	if len(ifaces) == 0 {
		t.Skip("no multicast interface here")
	}
	plain, err := open4(ifaces)
	if err != nil {
		t.Skipf("no IPv4 multicast here: %v", err)
	}
	_ = plain.close()
	bogus := net.Interface{Index: 1 << 20, Name: "gofastr-none", Flags: net.FlagUp | net.FlagMulticast}
	c, err := open4(append([]net.Interface{bogus}, ifaces...))
	if err != nil {
		t.Fatalf("an interface that cannot join stopped the socket: %v", err)
	}
	defer c.close()
	if j := c.joined(); len(j) == 0 || j[0].Index == bogus.Index {
		t.Errorf("joined %v", j)
	}
}
