package mdns

import (
	"context"
	"net"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/ipv4"
)

// A reply already on its way out when stop is called leaves before the
// goodbye, and nothing that asserts the name follows the goodbye.
func TestGoodbyeGoesLast(t *testing.T) {
	c := &gatedConn{fakeConn: newFakeConn(), entered: make(chan struct{}, 1)}
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.interval = time.Millisecond
	if err := r.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := awaitSent(c.fakeConn, probes+2); len(got) != probes+2 {
		t.Fatalf("probes and announcements: %d packets", len(got))
	}
	release := make(chan struct{})
	c.gate.Store(&release)
	c.in <- packet{b: query(t, 0, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), ifIndex: testIface.Index, addr: peer}
	select {
	case <-c.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the query was not answered")
	}
	stopped := make(chan struct{})
	go func() { r.stop(); close(stopped) }()
	time.Sleep(50 * time.Millisecond)
	if early := c.take(); sawGoodbye(t, early) {
		t.Error("the goodbye left while a reply for the name was still going out")
	}
	close(release)
	<-stopped
	rest := c.take()
	if len(rest) != 2 || firstTTL(t, rest[0]) != hostTTL || firstTTL(t, rest[1]) != 0 {
		t.Errorf("after stop: %d packets, want the reply and then the goodbye", len(rest))
	}
}

// gatedConn holds the first send after a gate is set until the gate
// closes, so a test can stop the responder while a reply is going out.
type gatedConn struct {
	*fakeConn
	gate    atomic.Pointer[chan struct{}]
	entered chan struct{}
}

func (g *gatedConn) send(b []byte, ifIndex int, dst *net.UDPAddr) error {
	if gate := g.gate.Swap(nil); gate != nil {
		g.entered <- struct{}{}
		<-*gate
	}
	return g.fakeConn.send(b, ifIndex, dst)
}

func firstTTL(t *testing.T, p packet) uint32 {
	t.Helper()
	m := parse(t, p.b)
	if !m.hdr.Response || len(m.answers) == 0 {
		t.Fatalf("not an answer: %+v", m)
	}
	return m.answers[0].Header.TTL
}

// Every packet names its outgoing interface in the write's control
// message, so a unicast reply leaves by the interface its query came in
// on: IP_MULTICAST_IF steers only multicast.
func TestSendsNameTheOutgoingInterface(t *testing.T) {
	var got []int
	c := &mconn{ctl: nopControl{}, ifaces: []net.Interface{testIface}, write: func(_ []byte, ifIndex int, _ net.Addr) error {
		got = append(got, ifIndex)
		return nil
	}}
	_ = c.send([]byte{0}, testIface.Index, peer)
	_ = c.send([]byte{0}, testIface.Index, group4)
	if !slices.Equal(got, []int{testIface.Index, testIface.Index}) {
		t.Errorf("writes named interfaces %v", got)
	}

	var cm *ipv4.ControlMessage
	w := writeWith(func(_ []byte, m *ipv4.ControlMessage, _ net.Addr) (int, error) {
		cm = m
		return 0, nil
	}, func(i int) *ipv4.ControlMessage { return &ipv4.ControlMessage{IfIndex: i} })
	if _ = w([]byte{0}, testIface.Index, peer); cm == nil || cm.IfIndex != testIface.Index {
		t.Errorf("control message %+v, want interface %d", cm, testIface.Index)
	}
	if _ = w([]byte{0}, 0, peer); cm != nil {
		t.Errorf("control message %+v for no interface, want none", cm)
	}
}

type nopControl struct{}

func (nopControl) JoinGroup(*net.Interface, net.Addr) error   { return nil }
func (nopControl) SetMulticastInterface(*net.Interface) error { return nil }
func (nopControl) SetMulticastLoopback(bool) error            { return nil }
