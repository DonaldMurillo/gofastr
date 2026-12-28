package mdns

import (
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"sync"

	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const port = 5353

var (
	group4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: port}
	group6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: port}
)

// conn is one multicast socket: IPv4 or IPv6, joined on every interface
// that can carry multicast.
type conn interface {
	// read returns a packet and the index of the joined interface it came
	// in on, or 0 when its sender is not on that interface's link or the
	// interface cannot be told.
	read(b []byte) (n, ifIndex int, src *net.UDPAddr, err error)
	// send writes b to dst out of interface ifIndex (0: the default one).
	send(b []byte, ifIndex int, dst *net.UDPAddr) error
	group() *net.UDPAddr
	// joined lists the interfaces the socket listens on.
	joined() []net.Interface
	close() error
}

// multicastInterfaces are the up, multicast-capable, non-loopback
// interfaces.
func multicastInterfaces() []net.Interface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.Interface
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp != 0 && ifc.Flags&net.FlagMulticast != 0 && ifc.Flags&net.FlagLoopback == 0 {
			out = append(out, ifc)
		}
	}
	return out
}

// openConns opens the IPv4 and IPv6 sockets, returning those that opened,
// and an error naming each family that did not.
func openConns() ([]conn, error) {
	ifaces := multicastInterfaces()
	if len(ifaces) == 0 {
		return nil, errors.New("no up, multicast-capable network interface")
	}
	var out []conn
	var errs []error
	if c, err := open4(ifaces); err == nil {
		out = append(out, c)
	} else {
		errs = append(errs, err)
	}
	if c, err := open6(ifaces); err == nil {
		out = append(out, c)
	} else {
		errs = append(errs, err)
	}
	return out, errors.Join(errs...)
}

// control is what ipv4.PacketConn and ipv6.PacketConn both offer.
type control interface {
	JoinGroup(ifi *net.Interface, group net.Addr) error
	SetMulticastInterface(ifi *net.Interface) error
	SetMulticastLoopback(on bool) error
}

// mconn is a multicast UDP socket and the control that picks its
// outgoing interface.
type mconn struct {
	udp    *net.UDPConn
	ctl    control
	recv   recvFunc
	write  writeFunc
	grp    *net.UDPAddr
	ifaces []net.Interface
	mu     sync.Mutex
}

// recvFunc reads a packet and the index of the interface it came in on,
// 0 where the platform does not say.
type recvFunc func(b []byte) (n, ifIndex int, src net.Addr, err error)

// writeFunc sends b to dst, naming interface ifIndex (0: none) in the
// packet's control message.
type writeFunc func(b []byte, ifIndex int, dst net.Addr) error

// steerUnicast is whether a unicast reply names its outgoing interface in
// the control message, which IP_PKTINFO and IPV6_PKTINFO honour on Linux.
// Elsewhere none is sent (XNU before macOS 26 is reported to rebind a
// socket sent IP_PKTINFO without a source address) and the routing table
// picks; multicast is steered by IP_MULTICAST_IF everywhere.
var steerUnicast = runtime.GOOS == "linux"

// family is what openGroup needs from ipv4 or ipv6.
type family struct {
	ctl     control
	setHops func(int) error
	recv    recvFunc
	write   writeFunc
}

func open4(ifaces []net.Interface) (*mconn, error) { return openGroup("udp4", group4, ifaces) }

func open6(ifaces []net.Interface) (*mconn, error) { return openGroup("udp6", group6, ifaces) }

// wrap gives the ipv4 or ipv6 controls of u, asking for each packet's
// arrival interface.
func wrap(u *net.UDPConn, network string) family {
	if network == "udp6" {
		pc := ipv6.NewPacketConn(u)
		_ = pc.SetControlMessage(ipv6.FlagInterface, true)
		return family{pc, pc.SetMulticastHopLimit,
			recvWith(pc.ReadFrom, func(cm *ipv6.ControlMessage) int { return cm.IfIndex }),
			writeWith(pc.WriteTo, func(i int) *ipv6.ControlMessage { return &ipv6.ControlMessage{IfIndex: i} })}
	}
	pc := ipv4.NewPacketConn(u)
	_ = pc.SetControlMessage(ipv4.FlagInterface, true)
	return family{pc, pc.SetMulticastTTL,
		recvWith(pc.ReadFrom, func(cm *ipv4.ControlMessage) int { return cm.IfIndex }),
		writeWith(pc.WriteTo, func(i int) *ipv4.ControlMessage { return &ipv4.ControlMessage{IfIndex: i} })}
}

// writeWith adapts an ipv4 or ipv6 PacketConn's WriteTo, naming the
// outgoing interface in the control message when there is one.
func writeWith[M any](write func([]byte, *M, net.Addr) (int, error), cm func(int) *M) writeFunc {
	return func(b []byte, ifIndex int, dst net.Addr) error {
		var m *M
		if ifIndex != 0 {
			m = cm(ifIndex)
		}
		_, err := write(b, m, dst)
		return err
	}
}

// recvWith adapts an ipv4 or ipv6 PacketConn's ReadFrom, whose control
// message, when the platform gives one, names the arrival interface.
func recvWith[M any](read func([]byte) (int, *M, net.Addr, error), ifIndex func(*M) int) recvFunc {
	return func(b []byte) (int, int, net.Addr, error) {
		n, cm, src, err := read(b)
		if cm == nil {
			return n, 0, src, err
		}
		return n, ifIndex(cm), src, err
	}
}

// openGroup listens on grp, joined by ListenMulticastUDP on the first
// interface that lets it and then on every later one that lets it, with
// the hop limit RFC 6762 asks.
func openGroup(network string, grp *net.UDPAddr, ifaces []net.Interface) (*mconn, error) {
	udp, first, err := listenOnFirst(network, grp, ifaces)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", network, err)
	}
	f := wrap(udp, network)
	_ = f.setHops(255)
	_ = f.ctl.SetMulticastLoopback(true)
	c := &mconn{udp: udp, ctl: f.ctl, recv: f.recv, write: f.write, grp: grp, ifaces: ifaces[first : first+1 : first+1]}
	for _, ifc := range ifaces[first+1:] {
		if f.ctl.JoinGroup(&ifc, grp) == nil {
			c.ifaces = append(c.ifaces, ifc)
		}
	}
	return c, nil
}

// listenOnFirst opens grp on the first of ifaces that can join it, and
// returns that interface's position.
func listenOnFirst(network string, grp *net.UDPAddr, ifaces []net.Interface) (*net.UDPConn, int, error) {
	var errs []error
	for i := range ifaces {
		udp, err := net.ListenMulticastUDP(network, &ifaces[i], grp)
		if err == nil {
			return udp, i, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", ifaces[i].Name, err))
	}
	return nil, 0, errors.Join(errs...)
}

func (c *mconn) read(b []byte) (int, int, *net.UDPAddr, error) {
	n, idx, from, err := c.recv(b)
	src, _ := from.(*net.UDPAddr)
	if err != nil {
		return n, 0, src, err
	}
	return n, arrival(src, idx, c.ifaces), src, nil
}

func (c *mconn) send(b []byte, ifIndex int, dst *net.UDPAddr) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ifc := byIndex(c.ifaces, ifIndex); ifc != nil {
		if err := c.ctl.SetMulticastInterface(ifc); err != nil {
			return err
		}
	}
	if !steerUnicast || dst.IP.IsMulticast() {
		ifIndex = 0
	}
	return c.write(b, ifIndex, dst)
}

func (c *mconn) group() *net.UDPAddr     { return c.grp }
func (c *mconn) joined() []net.Interface { return c.ifaces }
func (c *mconn) close() error            { return c.udp.Close() }

// arrival is the joined interface a packet from src came in on, when src
// is on that interface's link (RFC 6762 section 11), else 0. The platform
// names the interface as idx where it can; else it is the one interface
// whose link holds src, and 0 when none or several do.
func arrival(src *net.UDPAddr, idx int, ifaces []net.Interface) int {
	if src == nil {
		return 0
	}
	if idx != 0 {
		// A link-local sender cannot be routed in, so the platform's index
		// places it even when the address carries no zone.
		if ifc := byIndex(ifaces, idx); ifc != nil && (onLinkFrom(*ifc, src) || src.Zone == "" && isLinkLocal6(src.IP)) {
			return idx
		}
		return 0
	}
	found := 0
	for _, ifc := range ifaces {
		if !onLinkFrom(ifc, src) {
			continue
		}
		if found != 0 {
			return 0
		}
		found = ifc.Index
	}
	return found
}

// onLinkFrom reports whether src is on ifc's link: an IPv6 link-local
// sender zoned to it, or an address in one of its subnets. An unzoned
// link-local address is on no link: every interface holds fe80::/64, and
// macOS gives loopback fe80::1.
func onLinkFrom(ifc net.Interface, src *net.UDPAddr) bool {
	if src.Zone != "" {
		return src.Zone == ifc.Name || src.Zone == strconv.Itoa(ifc.Index)
	}
	return !isLinkLocal6(src.IP) && onLink(ifc, src.IP)
}

func isLinkLocal6(ip net.IP) bool { return ip.To4() == nil && ip.IsLinkLocalUnicast() }

func onLink(ifc net.Interface, ip net.IP) bool {
	addrs, err := ifc.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.Contains(ip) {
			return true
		}
	}
	return false
}

func byIndex(ifaces []net.Interface, idx int) *net.Interface {
	for i := range ifaces {
		if ifaces[i].Index == idx {
			return &ifaces[i]
		}
	}
	return nil
}
