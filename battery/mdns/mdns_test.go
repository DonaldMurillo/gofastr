package mdns

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// fakeConn is a socket on an in-memory network: in carries packets to the
// responder, and every packet it sends is recorded.
type fakeConn struct {
	in     chan packet
	mu     sync.Mutex
	sent   []packet
	closed chan struct{}
	once   sync.Once
}

type packet struct {
	b       []byte
	ifIndex int
	addr    *net.UDPAddr
}

var testIface = net.Interface{Index: 7, Name: "lan0"}

func newFakeConn() *fakeConn {
	return &fakeConn{in: make(chan packet, 16), closed: make(chan struct{})}
}

func (f *fakeConn) read(b []byte) (int, int, *net.UDPAddr, error) {
	select {
	case p := <-f.in:
		return copy(b, p.b), p.ifIndex, p.addr, nil
	case <-f.closed:
		return 0, 0, nil, net.ErrClosed
	}
}

func (f *fakeConn) send(b []byte, ifIndex int, dst *net.UDPAddr) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, packet{b: slices.Clone(b), ifIndex: ifIndex, addr: dst})
	return nil
}

func (f *fakeConn) group() *net.UDPAddr     { return group4 }
func (f *fakeConn) joined() []net.Interface { return []net.Interface{testIface} }
func (f *fakeConn) close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (f *fakeConn) take() []packet {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.sent
	f.sent = nil
	return out
}

var (
	lanIP  = netip.MustParseAddr("192.168.1.20")
	lanIP6 = netip.MustParseAddr("fd00::20")
	peer   = &net.UDPAddr{IP: net.ParseIP("192.168.1.30"), Port: port}
)

func ourAddrs(int) []netip.Addr { return []netip.Addr{lanIP, lanIP6} }

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func query(t *testing.T, id uint16, name string, typ dnsmessage.Type, class dnsmessage.Class) []byte {
	t.Helper()
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: id})
	_ = b.StartQuestions()
	if err := b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: typ, Class: class}); err != nil {
		t.Fatal(err)
	}
	msg, err := b.Finish()
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

type parsed struct {
	hdr       dnsmessage.Header
	questions []dnsmessage.Question
	answers   []dnsmessage.Resource
	extra     []dnsmessage.Resource
}

func parse(t *testing.T, b []byte) parsed {
	t.Helper()
	var m dnsmessage.Message
	if err := m.Unpack(b); err != nil {
		t.Fatal(err)
	}
	return parsed{m.Header, m.Questions, m.Answers, m.Additionals}
}

func addrOf(r dnsmessage.Resource) netip.Addr {
	switch b := r.Body.(type) {
	case *dnsmessage.AResource:
		return netip.AddrFrom4(b.A)
	case *dnsmessage.AAAAResource:
		return netip.AddrFrom16(b.AAAA)
	}
	return netip.Addr{}
}

// A multicast query for the name, in any letter case, gets a multicast
// response with no ID or questions, the asked type in answers, the other
// in additionals, a 120s TTL and the cache-flush bit.
func TestReplyToMulticastQuery(t *testing.T) {
	rec := records{name: "shop.local.", addr: []netip.Addr{lanIP, lanIP6}}
	for _, tc := range []struct {
		typ          dnsmessage.Type
		answer, more netip.Addr
	}{{dnsmessage.TypeA, lanIP, lanIP6}, {dnsmessage.TypeAAAA, lanIP6, lanIP}} {
		out, unicast := reply(query(t, 99, "SHOP.local.", tc.typ, dnsmessage.ClassINET|unicastResponse), false, rec)
		if out == nil || !unicast {
			t.Fatalf("%v: reply %x, unicast %v", tc.typ, out, unicast)
		}
		m := parse(t, out)
		if !m.hdr.Response || !m.hdr.Authoritative || m.hdr.ID != 0 || len(m.questions) != 0 {
			t.Errorf("%v: header %+v, questions %v", tc.typ, m.hdr, m.questions)
		}
		if len(m.answers) != 1 || addrOf(m.answers[0]) != tc.answer || len(m.extra) != 1 || addrOf(m.extra[0]) != tc.more {
			t.Errorf("%v: answers %v extra %v", tc.typ, m.answers, m.extra)
		}
		if a := m.answers[0].Header; a.TTL != hostTTL || a.Class != dnsmessage.ClassINET|cacheFlush {
			t.Errorf("%v: answer header %+v", tc.typ, a)
		}
	}
	out, unicast := reply(query(t, 0, "shop.local.", dnsmessage.TypeALL, dnsmessage.ClassINET), false, rec)
	if any := parse(t, out); len(any.answers) != 2 || unicast {
		t.Errorf("ANY: answers %v, unicast %v", any.answers, unicast)
	}
}

// A one-shot querier (not on port 5353) gets its ID and every question
// back, a TTL of at most 10s and no cache-flush bit.
func TestReplyToLegacyQuery(t *testing.T) {
	rec := records{name: "shop.local.", addr: []netip.Addr{lanIP}}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 4242})
	_ = b.StartQuestions()
	for _, name := range []string{"printer.local.", "shop.local."} {
		_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	}
	q, _ := b.Finish()
	out, unicast := reply(q, true, rec)
	m := parse(t, out)
	if !unicast || m.hdr.ID != 4242 || len(m.questions) != 2 || m.questions[0].Name.String() != "printer.local." || m.questions[1].Name.String() != "shop.local." {
		t.Errorf("unicast %v header %+v questions %v", unicast, m.hdr, m.questions)
	}
	if len(m.answers) != 1 || m.answers[0].Header.TTL != legacyTTL || m.answers[0].Header.Class != dnsmessage.ClassINET {
		t.Errorf("answers %v", m.answers)
	}
}

// Queries for another name, for a type the name has no record of, and
// responses get no reply.
func TestNoReplyToWhatWeDoNotOwn(t *testing.T) {
	rec := records{name: "shop.local.", addr: []netip.Addr{lanIP}}
	for name, msg := range map[string][]byte{
		"other name": query(t, 0, "printer.local.", dnsmessage.TypeA, dnsmessage.ClassINET),
		"no AAAA":    query(t, 0, "shop.local.", dnsmessage.TypeAAAA, dnsmessage.ClassINET),
		"TXT":        query(t, 0, "shop.local.", dnsmessage.TypeTXT, dnsmessage.ClassINET),
		"a response": announcement(rec, hostTTL),
		"a response that repeats the question": func() []byte {
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{Response: true})
			_ = b.StartQuestions()
			_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName("shop.local."), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
			msg, _ := b.Finish()
			return msg
		}(),
		"not a packet": []byte("hello"),
	} {
		if out, _ := reply(msg, false, rec); out != nil {
			t.Errorf("%s: replied %x", name, out)
		}
	}
}

// The responder probes three times, then announces twice; it answers
// queries only after it has claimed the name, and gives the name up
// with TTL 0 when it stops.
func TestResponderProbesAnnouncesAnswersAndSaysGoodbye(t *testing.T) {
	c := newFakeConn()
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.interval = 5 * time.Millisecond
	if err := r.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	checkProbesThenAnnouncement(t, c.take())
	time.Sleep(r.interval * (announceGap / probeInterval) * 2)
	if again := c.take(); len(again) != 1 || !parse(t, again[0].b).hdr.Response {
		t.Errorf("second announcement: %d packets", len(again))
	}

	c.in <- packet{b: query(t, 0, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), ifIndex: testIface.Index, addr: peer}
	legacy := &net.UDPAddr{IP: peer.IP, Port: 40000}
	c.in <- packet{b: query(t, 7, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), ifIndex: testIface.Index, addr: legacy}
	// A QU question so soon after the announcement is answered to the
	// querier alone.
	c.in <- packet{b: query(t, 0, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET|unicastResponse), ifIndex: testIface.Index, addr: peer}
	replies := awaitSent(c, 3)
	if len(replies) != 3 || replies[0].addr != group4 || replies[1].addr.String() != legacy.String() || parse(t, replies[1].b).hdr.ID != 7 || replies[2].addr != peer {
		t.Fatalf("replies %+v", replies)
	}

	r.stop()
	if bye := c.take(); len(bye) != 1 || !sawGoodbye(t, bye) {
		t.Errorf("goodbye: %+v", bye)
	}
	select {
	case <-c.closed:
	default:
		t.Error("stop left the socket open")
	}
}

func checkProbesThenAnnouncement(t *testing.T, sent []packet) {
	t.Helper()
	if len(sent) != probes+1 {
		t.Fatalf("sent %d packets, want %d probes and an announcement", len(sent), probes)
	}
	for _, p := range sent[:probes] {
		if m := parse(t, p.b); m.hdr.Response || len(m.questions) != 1 || m.questions[0].Type != dnsmessage.TypeALL {
			t.Errorf("probe %+v", m)
		}
	}
	ann := sent[probes]
	if m := parse(t, ann.b); !m.hdr.Response || len(m.answers) != 2 || m.answers[0].Header.TTL != hostTTL {
		t.Errorf("announcement %+v", m)
	}
	if ann.ifIndex != testIface.Index || ann.addr != group4 {
		t.Errorf("announced on interface %d to %v", ann.ifIndex, ann.addr)
	}
}

// awaitSent collects what c sends until it has n packets or two seconds pass.
func awaitSent(c *fakeConn, n int) []packet {
	var out []packet
	for deadline := time.Now().Add(2 * time.Second); len(out) < n && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		out = append(out, c.take()...)
	}
	return out
}

// A response that gives the name other addresses while it is being
// probed makes start fail with ErrNameTaken, announce nothing and close
// the sockets; a response for another name, or one that gives the name
// this machine's own addresses, does not.
func TestResponderBacksOffATakenName(t *testing.T) {
	other := announcement(records{name: "printer.local.", addr: []netip.Addr{netip.MustParseAddr("192.168.1.9")}}, hostTTL)
	same := announcement(records{name: "SHOP.local.", addr: []netip.Addr{lanIP}}, hostTTL)
	theirs := announcement(records{name: "Shop.local.", addr: []netip.Addr{netip.MustParseAddr("192.168.1.9")}}, hostTTL)
	if err := probeAgainst(t, other, same); err != nil {
		t.Fatalf("start = %v beside another name and its own addresses", err)
	}
	if err := probeAgainst(t, other, theirs); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("start = %v, want ErrNameTaken", err)
	}
}

// A slow host-address lookup (as on Windows GetAdaptersAddresses) must be
// warmed before probing starts so serve never misses a conflict inside the
// probe window.
func TestProbeConflictNotMissedBySlowHostAddrs(t *testing.T) {
	c := newFakeConn()
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.interval = 20 * time.Millisecond
	var calls atomic.Int32
	r.hostAddrs = func() []netip.Addr {
		calls.Add(1)
		time.Sleep(100 * time.Millisecond)
		return nil
	}
	theirs := announcement(records{name: "shop.local.", addr: []netip.Addr{netip.MustParseAddr("192.168.1.9")}}, hostTTL)
	c.in <- packet{b: theirs, ifIndex: testIface.Index, addr: peer}
	err := r.start(context.Background())
	defer r.stop()
	if !errors.Is(err, ErrNameTaken) {
		t.Fatalf("start = %v, want ErrNameTaken", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("hostAddrs calls = %d, want 1 (warmed before probe and reused)", got)
	}
}

// Two devices probing for one name at once: the one whose sorted
// addresses compare lower gives way (RFC 6762 section 8.2), and a copy of
// this machine's own probe is no rival.
func TestSimultaneousProbesBreakTheTie(t *testing.T) {
	rival := func(a string) []byte {
		return probe(records{name: "shop.local.", addr: []netip.Addr{netip.MustParseAddr(a)}})
	}
	if err := probeAgainst(t, rival("192.168.1.10")); err != nil {
		t.Errorf("lost to a lower probe: %v", err)
	}
	if err := probeAgainst(t, rival("192.168.1.30")); !errors.Is(err, ErrNameTaken) {
		t.Errorf("start = %v against a higher probe, want ErrNameTaken", err)
	}
	if err := probeAgainst(t, probe(records{name: "shop.local.", addr: ourAddrs(0)})); err != nil {
		t.Errorf("lost to its own probe: %v", err)
	}
	for _, tc := range []struct {
		ours, theirs []string
		want         int
	}{
		{[]string{"fd00::1", "10.0.0.9"}, []string{"10.0.0.9", "fd00::1"}, 0},
		{[]string{"10.0.0.9"}, []string{"fd00::1"}, -1},
		{[]string{"10.0.0.9"}, []string{"10.0.0.9", "fd00::1"}, -1},
	} {
		if got := rank(addrs(tc.ours...), addrs(tc.theirs...)); got != tc.want {
			t.Errorf("rank(%v, %v) = %d, want %d", tc.ours, tc.theirs, got, tc.want)
		}
	}
}

func addrs(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

// probeAgainst starts a responder that hears msgs while it probes, and
// checks that one that fails announced nothing and closed its sockets.
func probeAgainst(t *testing.T, msgs ...[]byte) error {
	t.Helper()
	c := newFakeConn()
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.interval = 20 * time.Millisecond
	for _, m := range msgs {
		c.in <- packet{b: m, ifIndex: testIface.Index, addr: peer}
	}
	err := r.start(context.Background())
	defer r.stop()
	if err == nil {
		return nil
	}
	for _, p := range c.take() {
		if parse(t, p.b).hdr.Response {
			t.Error("announced a name another device holds")
		}
	}
	select {
	case <-c.closed:
	default:
		t.Error("the sockets were left open")
	}
	return err
}

// A device that announces the name with other addresses after it was
// claimed takes it over: the responder stops answering, and sends no
// goodbye that would flush the other device's records.
func TestResponderGivesUpANameTakenLater(t *testing.T) {
	c := newFakeConn()
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.claimed.Store(true)
	r.handle(c, announcement(records{name: "shop.local.", addr: ourAddrs(0)}, hostTTL), testIface.Index, peer)
	if !r.claimed.Load() {
		t.Fatal("its own announcement, looped back, took the name away")
	}
	r.handle(c, announcement(records{name: "shop.local.", addr: addrs("192.168.1.9")}, hostTTL), testIface.Index, peer)
	r.handle(c, query(t, 0, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), testIface.Index, peer)
	r.stop()
	if sent := c.take(); r.claimed.Load() || len(sent) != 0 {
		t.Errorf("still claimed %v, sent %d packets after another device took the name", r.claimed.Load(), len(sent))
	}
}

func TestNewValidatesTheName(t *testing.T) {
	for in, want := range map[string]string{"shop": "shop.local", "Shop.local": "shop.local", "my-app.local.": "my-app.local"} {
		b, err := New(Config{Name: in})
		if err != nil || b.Host() != want {
			t.Errorf("New(%q) = %v, %v; want %s", in, b, err, want)
		}
	}
	for _, bad := range []string{"", "shop.lan", "a.b", "-shop", "shop-", "sh op", "shöp", strings.Repeat("a", 64)} {
		if _, err := New(Config{Name: bad}); err == nil {
			t.Errorf("New(%q) passed", bad)
		}
	}
}

func TestBoundAddr(t *testing.T) {
	for addr, want := range map[string]string{
		"[::]:8080":           "invalid IP",
		"0.0.0.0:8080":        "invalid IP",
		":8080":               "invalid IP",
		"192.168.1.20:8080":   "192.168.1.20",
		"[::ffff:10.0.0.5]:1": "10.0.0.5",
		"[fe80::1%lan0]:8080": "fe80::1",
	} {
		ip, _, ok := boundAddr(addr)
		if !ok || ip.String() != want {
			t.Errorf("boundAddr(%q) = %v %v, want %s", addr, ip, ok, want)
		}
	}
	if ip := addrsFor(lanIP)(3); len(ip) != 1 || ip[0] != lanIP {
		t.Errorf("bound to one address, answered %v", ip)
	}
	// Bound to a link-local address, the battery's own records, read back
	// off the wire without a zone, are still its own.
	ll, _, _ := boundAddr("[fe80::1%lan0]:8080")
	r := newResponder("shop.local.", nil, addrsFor(ll), quiet())
	r.probing.Store(true)
	own := []netip.Addr{netip.MustParseAddr("fe80::1")}
	if r.contested(announcement(records{name: "shop.local.", addr: own}, hostTTL), testIface.Index) ||
		r.contested(probe(records{name: "shop.local.", addr: own}), testIface.Index) {
		t.Error("a responder bound to a link-local address took its own records for another device's")
	}
}

// A responder that does not hold the name (before it is claimed, or once
// stop has sent the goodbye) answers nothing, so no device caches the
// name again after the goodbye.
func TestNoAnswerWithoutTheName(t *testing.T) {
	c := newFakeConn()
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.handle(c, query(t, 0, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), testIface.Index, peer)
	if sent := c.take(); len(sent) != 0 {
		t.Errorf("answered %d times without the name", len(sent))
	}
	r.claimed.Store(true)
	r.handle(c, query(t, 0, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), testIface.Index, peer)
	if sent := c.take(); len(sent) != 1 {
		t.Errorf("answered %d times holding the name", len(sent))
	}
}

// A panic while answering one packet is logged, and the read loop goes
// on to answer the next.
func TestPanicInOnePacketKeepsServing(t *testing.T) {
	c := newFakeConn()
	calls := 0
	r := newResponder("shop.local.", []conn{c}, func(int) []netip.Addr {
		calls++
		if calls == 1 {
			panic("bad interface")
		}
		return []netip.Addr{lanIP}
	}, quiet())
	r.claimed.Store(true)
	r.wg.Go(func() { r.serve(c) })
	defer r.closeAll()
	for range 2 {
		c.in <- packet{b: query(t, 0, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), ifIndex: testIface.Index, addr: peer}
	}
	var sent []packet
	for deadline := time.Now().Add(2 * time.Second); len(sent) == 0 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		sent = c.take()
	}
	if len(sent) != 1 {
		t.Errorf("answered %d packets after a panic, want 1", len(sent))
	}
}

// A packet's interface is the one the platform names when the sender is
// on its link, else the one interface whose link holds the sender; a
// sender on no joined link, or on several, gets 0.
func TestArrival(t *testing.T) {
	ifaces, _ := net.Interfaces()
	var lo net.Interface
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagLoopback != 0 {
			lo = ifc
		}
	}
	zoned := net.Interface{Index: 42, Name: "wlan9"}
	list := []net.Interface{zoned, lo}
	for _, tc := range []struct {
		src  *net.UDPAddr
		idx  int
		want int
	}{
		{&net.UDPAddr{IP: net.ParseIP("fe80::1"), Zone: "wlan9", Port: port}, 0, 42},
		{&net.UDPAddr{IP: net.ParseIP("fe80::1"), Zone: "42", Port: port}, 42, 42},
		{&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: port}, 0, 0},
		{&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: port}, 42, 42},
		{&net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: port}, 7, 0},
		{&net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: port}, 0, 0},
		{&net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: port}, 42, 0},
		{nil, 0, 0},
	} {
		if got := arrival(tc.src, tc.idx, list); got != tc.want {
			t.Errorf("arrival(%v, %d) = %d, want %d", tc.src, tc.idx, got, tc.want)
		}
	}
	if lo.Index == 0 {
		return
	}
	local := &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port}
	if got := arrival(local, 0, list); got != lo.Index {
		t.Errorf("a loopback sender came in on %d, want %d", got, lo.Index)
	}
	if got := arrival(local, 0, []net.Interface{lo, lo}); got != 0 {
		t.Errorf("a sender on two joined links came in on %d, want 0", got)
	}
}

// A packet from a sender on no joined link (ifIndex 0) is ignored: no
// answer to reflect, and no conflict that could keep the name.
func TestOffLinkPacketsAreIgnored(t *testing.T) {
	far := &net.UDPAddr{IP: net.ParseIP("203.0.113.9"), Port: 40000}
	c := newFakeConn()
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.claimed.Store(true)
	r.handle(c, query(t, 7, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET), 0, far)
	r.handle(c, announcement(records{name: "shop.local.", addr: addrs("203.0.113.9")}, hostTTL), 0, far)
	if sent := c.take(); len(sent) != 0 || !r.claimed.Load() {
		t.Errorf("an off-link sender got %d replies, claimed %v", len(sent), r.claimed.Load())
	}
	c2 := newFakeConn()
	r2 := newResponder("shop.local.", []conn{c2}, ourAddrs, quiet())
	r2.interval = 10 * time.Millisecond
	c2.in <- packet{b: announcement(records{name: "shop.local.", addr: addrs("203.0.113.9")}, hostTTL), addr: far}
	if err := r2.start(context.Background()); err != nil {
		t.Errorf("an off-link claim kept the name: %v", err)
	}
	r2.stop()
}

// A TTL 0 goodbye for the name gives it up: it is no conflict.
func TestGoodbyeIsNoClaim(t *testing.T) {
	if err := probeAgainst(t, announcement(records{name: "shop.local.", addr: addrs("192.168.1.9")}, 0)); err != nil {
		t.Errorf("a goodbye kept the name: %v", err)
	}
}

// Probes leave the QU bit clear, so a device that holds the name answers
// by multicast, which reaches this responder even beside the OS's.
func TestProbesAskForMulticastAnswers(t *testing.T) {
	m := parse(t, probe(records{name: "shop.local.", addr: []netip.Addr{lanIP}}))
	if len(m.questions) != 1 || m.questions[0].Class != dnsmessage.ClassINET {
		t.Errorf("probe questions %+v", m.questions)
	}
}

// A responder claims the name only when every one of the three probe
// rounds got a probe out, not when the network fails part way.
func TestNoClaimWithoutAProbe(t *testing.T) {
	for ok := range probes {
		c := &failingConn{fakeConn: newFakeConn()}
		c.sends.Store(int64(ok))
		r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
		r.interval = time.Millisecond
		if err := r.start(context.Background()); !errors.Is(err, errNoProbe) {
			t.Errorf("with %d probes sent: start = %v, want errNoProbe", ok, err)
			r.stop()
		}
	}
}

// failingConn sends only its first sends packets, and fails every read
// until it is closed.
type failingConn struct {
	*fakeConn
	reads atomic.Int64
	sends atomic.Int64
}

func (f *failingConn) send(b []byte, ifIndex int, dst *net.UDPAddr) error {
	if f.sends.Add(-1) < 0 {
		return errors.New("network is down")
	}
	return f.fakeConn.send(b, ifIndex, dst)
}

func (f *failingConn) read([]byte) (int, int, *net.UDPAddr, error) {
	f.reads.Add(1)
	select {
	case <-f.closed:
		return 0, 0, nil, net.ErrClosed
	default:
		return 0, 0, nil, errors.New("network is down")
	}
}

// A socket that keeps failing is read again only after a pause.
func TestReadErrorsDoNotSpin(t *testing.T) {
	c := &failingConn{fakeConn: newFakeConn()}
	r := newResponder("shop.local.", []conn{c}, ourAddrs, quiet())
	r.wg.Go(func() { r.serve(c) })
	time.Sleep(3 * readBackoff)
	r.stop()
	if n := c.reads.Load(); n > 10 {
		t.Errorf("%d reads of a failing socket in %s", n, 3*readBackoff)
	}
}

// A ready hook that runs after OnStop starts nothing.
func TestReadyAfterStopStartsNothing(t *testing.T) {
	b, err := New(Config{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	b.logger = quiet()
	opened := make(chan struct{}, 1)
	b.open = func() ([]conn, error) {
		opened <- struct{}{}
		return []conn{newFakeConn()}, nil
	}
	if err := b.OnStop(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.ready("192.168.1.20:8080")
	select {
	case <-opened:
		t.Error("the responder started after the app stopped")
	case <-time.After(100 * time.Millisecond):
	}
}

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

func TestMalformedNamesAndMessagesProduceNothing(t *testing.T) {
	long := records{name: strings.Repeat("a", 300) + ".local.", addr: []netip.Addr{lanIP}}
	if probe(long) != nil || announcement(long, hostTTL) != nil {
		t.Error("built a message for a name over 255 octets")
	}
	rec := records{name: "shop.local.", addr: []netip.Addr{lanIP, lanIP6}}
	whole := announcement(rec, hostTTL)
	if h, ok := hear(whole, "shop.local."); !ok || !h.response || !slices.Equal(h.claimed, rec.addr) {
		t.Fatalf("whole announcement heard as %+v, %v", h, ok)
	}
	for name, c := range map[string]struct {
		msg   []byte
		owner string
	}{
		"not a packet":                     {[]byte("hello"), "shop.local."},
		"our record cut short":             {whole[:len(whole)-3], "shop.local."},
		"another name's record cut short":  {whole[:len(whole)-3], "printer.local."},
		"header that promises more answer": {whole[:12], "shop.local."},
	} {
		if h, ok := hear(c.msg, c.owner); ok || len(h.claimed) > 1 || len(h.proposed) != 0 {
			t.Errorf("%s: heard %+v, ok %v", name, h, ok)
		}
	}
	q := query(t, 7, "shop.local.", dnsmessage.TypeA, dnsmessage.ClassINET)
	if out, _ := reply(q, false, rec); out == nil {
		t.Fatal("the whole query got no reply")
	}
	if out, unicast := reply(q[:len(q)-2], false, rec); out != nil || unicast {
		t.Errorf("replied %x to a query with a cut question", out)
	}
	for _, addr := range []string{"localhost:8080", "192.168.1.20:http", "192.168.1.20", "/run/app.sock"} {
		if ip, port, ok := boundAddr(addr); ok || ip.IsValid() || port != "" {
			t.Errorf("boundAddr(%q) = %v %q %v", addr, ip, port, ok)
		}
	}
}

func TestBatteryLogsWhyItDoesNotAnnounce(t *testing.T) {
	b, err := New(Config{Name: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	b.logger = slog.New(slog.NewTextHandler(&log, nil))
	b.open = func() ([]conn, error) {
		t.Error("opened sockets for an address that cannot be announced")
		return nil, errors.New("unreachable")
	}
	for want, emit := range map[string]func(){
		"":                                 func() { b.logStartFailure(context.Canceled) },
		"another device already answers":   func() { b.logStartFailure(ErrNameTaken) },
		`msg="mdns: not announcing" name=`: func() { b.logStartFailure(errors.New("socket gone")) },
		"the app is not on a TCP address":  func() { b.ready("/run/app.sock") },
		"the app listens on loopback only": func() { b.ready("127.0.0.1:8080") },
	} {
		log.Reset()
		emit()
		if got := log.String(); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("log %q, want it to contain %q", got, want)
		}
	}
	if b.started != nil || b.cancel != nil {
		t.Error("a responder was started")
	}
}
