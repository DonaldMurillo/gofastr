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

// mconn is a multicast UDP socket with the ipv4 or ipv6 controls that pick
// its outgoing interface and report a packet's incoming one.
type mconn struct {
	udp    *net.UDPConn
	grp    *net.UDPAddr
	ifaces []net.Interface
	setIf  func(*net.Interface) error
	readCM func(b []byte) (n, ifIndex int, src net.Addr, err error)
	mu     sync.Mutex
}

func open4(ifaces []net.Interface) (*mconn, error) {
	udp, err := net.ListenMulticastUDP("udp4", &ifaces[0], group4)
	if err != nil {
		return nil, err
	}
	pc := ipv4.NewPacketConn(udp)
	_ = pc.SetControlMessage(ipv4.FlagInterface, true)
	_ = pc.SetMulticastTTL(255)
	_ = pc.SetMulticastLoopback(true)
	return joinRest(&mconn{udp: udp, grp: group4, setIf: pc.SetMulticastInterface, readCM: func(b []byte) (int, int, net.Addr, error) {
		n, cm, src, err := pc.ReadFrom(b)
		if cm == nil {
			return n, 0, src, err
		}
		return n, cm.IfIndex, src, err
	}}, ifaces, func(ifc *net.Interface) error { return pc.JoinGroup(ifc, group4) }), nil
}

func open6(ifaces []net.Interface) (*mconn, error) {
	udp, err := net.ListenMulticastUDP("udp6", &ifaces[0], group6)
	if err != nil {
		return nil, err
	}
	pc := ipv6.NewPacketConn(udp)
	_ = pc.SetControlMessage(ipv6.FlagInterface, true)
	_ = pc.SetMulticastHopLimit(255)
	_ = pc.SetMulticastLoopback(true)
	return joinRest(&mconn{udp: udp, grp: group6, setIf: pc.SetMulticastInterface, readCM: func(b []byte) (int, int, net.Addr, error) {
		n, cm, src, err := pc.ReadFrom(b)
		if cm == nil {
			return n, 0, src, err
		}
		return n, cm.IfIndex, src, err
	}}, ifaces, func(ifc *net.Interface) error { return pc.JoinGroup(ifc, group6) }), nil
}

// joinRest records ifaces[0], which ListenMulticastUDP joined, and joins
// the group on every other interface that lets it.
func joinRest(c *mconn, ifaces []net.Interface, join func(*net.Interface) error) *mconn {
	c.ifaces = ifaces[:1:1]
	for _, ifc := range ifaces[1:] {
		if join(&ifc) == nil {
			c.ifaces = append(c.ifaces, ifc)
		}
	}
	return c
}

func (c *mconn) read(b []byte) (int, int, *net.UDPAddr, error) {
	n, idx, src, err := c.readCM(b)
	u, _ := src.(*net.UDPAddr)
	return n, idx, u, err
}

func (c *mconn) send(b []byte, ifIndex int, dst *net.UDPAddr) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ifc := byIndex(c.ifaces, ifIndex); ifc != nil {
		if err := c.setIf(ifc); err != nil {
			return err
		}
	}
	_, err := c.udp.WriteTo(b, dst)
	return err
}

func (c *mconn) group() *net.UDPAddr     { return c.grp }
func (c *mconn) joined() []net.Interface { return c.ifaces }
func (c *mconn) close() error            { return c.udp.Close() }

func byIndex(ifaces []net.Interface, idx int) *net.Interface {
	for i := range ifaces {
		if ifaces[i].Index == idx {
			return &ifaces[i]
		}
	}
	return nil
}
