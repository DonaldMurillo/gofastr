package mdns

import (
	"errors"
	"net"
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
	// read returns a packet and the index of the interface it came in on,
	// or 0 where the platform does not say.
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

// openConns opens the IPv4 and IPv6 sockets, returning those that opened
// and joined at least one interface.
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
	if len(out) == 0 {
		return nil, errors.Join(errs...)
	}
	return out, nil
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
	grp    *net.UDPAddr
	ifaces []net.Interface
	mu     sync.Mutex
}

func open4(ifaces []net.Interface) (*mconn, error) {
	return openGroup("udp4", group4, ifaces, func(u *net.UDPConn) (control, func(int) error) {
		pc := ipv4.NewPacketConn(u)
		return pc, pc.SetMulticastTTL
	})
}

func open6(ifaces []net.Interface) (*mconn, error) {
	return openGroup("udp6", group6, ifaces, func(u *net.UDPConn) (control, func(int) error) {
		pc := ipv6.NewPacketConn(u)
		return pc, pc.SetMulticastHopLimit
	})
}

// openGroup listens on grp, joined on ifaces[0] by ListenMulticastUDP and
// on every other interface that lets it, with the hop limit RFC 6762 asks.
func openGroup(network string, grp *net.UDPAddr, ifaces []net.Interface, wrap func(*net.UDPConn) (control, func(int) error)) (*mconn, error) {
	udp, err := net.ListenMulticastUDP(network, &ifaces[0], grp)
	if err != nil {
		return nil, err
	}
	ctl, setHops := wrap(udp)
	_ = setHops(255)
	_ = ctl.SetMulticastLoopback(true)
	c := &mconn{udp: udp, ctl: ctl, grp: grp, ifaces: ifaces[:1:1]}
	for _, ifc := range ifaces[1:] {
		if ctl.JoinGroup(&ifc, grp) == nil {
			c.ifaces = append(c.ifaces, ifc)
		}
	}
	return c, nil
}

func (c *mconn) read(b []byte) (int, int, *net.UDPAddr, error) {
	n, src, err := c.udp.ReadFromUDP(b)
	if err != nil {
		return n, 0, src, err
	}
	return n, arrivalIndex(src, c.ifaces), src, nil
}

func (c *mconn) send(b []byte, ifIndex int, dst *net.UDPAddr) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ifc := byIndex(c.ifaces, ifIndex); ifc != nil {
		if err := c.ctl.SetMulticastInterface(ifc); err != nil {
			return err
		}
	}
	_, err := c.udp.WriteTo(b, dst)
	return err
}

func (c *mconn) group() *net.UDPAddr     { return c.grp }
func (c *mconn) joined() []net.Interface { return c.ifaces }
func (c *mconn) close() error            { return c.udp.Close() }

// arrivalIndex is the interface a packet from src came in on: the zone of
// an IPv6 link-local sender, else the interface whose subnet holds src,
// else 0 (unknown).
func arrivalIndex(src *net.UDPAddr, ifaces []net.Interface) int {
	if src == nil {
		return 0
	}
	for _, ifc := range ifaces {
		if src.Zone != "" && src.Zone == ifc.Name || src.Zone == "" && onLink(ifc, src.IP) {
			return ifc.Index
		}
	}
	return 0
}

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
