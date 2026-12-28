package devcmd

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/localca"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
)

func usableLANIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	addr = addr.Unmap()
	return ok && !addr.IsLoopback() && !addr.IsLinkLocalUnicast() && localca.CheckHost(addr.String()) == nil
}

func lanIPsFrom(bind string, addrs []netip.Addr) []string {
	if ip := net.ParseIP(bind); usableLANIP(ip) {
		return []string{bind}
	}
	var ips []string
	for _, addr := range addrs {
		if bind != "0.0.0.0" || addr.Is4() {
			ips = append(ips, addr.String())
		}
	}
	return ips
}

func lanIPs(bind string) []string {
	ips := lanIPsFrom(bind, localca.InterfaceAddrs())
	// Prefer the address selected by the route table so a wildcard bind's
	// first URL (and QR) usually lands on the connected network.
	if i := slices.Index(ips, defaultLANIP()); i > 0 {
		preferred := ips[i]
		copy(ips[1:i+1], ips[:i])
		ips[0] = preferred
	}
	return ips
}

func defaultLANIP() string {
	// Connecting a UDP socket selects the interface without sending a packet.
	remote := &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9}
	conn, err := net.DialUDP("udp4", nil, remote)
	if err != nil {
		return ""
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

func lanURLs(ctx context.Context, addr string, pid int) ([]string, error) {
	records, err := localrun.List()
	if err != nil {
		return nil, fmt.Errorf("read the LAN app's local run registry: %w", err)
	}
	for _, record := range records {
		if record.PID == pid {
			return urlsForLANRecord(ctx, addr, record.URL), nil
		}
	}
	return nil, nil
}

func urlsForLANRecord(ctx context.Context, addr, origin string) []string {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" {
		return nil
	}
	bind, port, _ := net.SplitHostPort(addr)
	if u.Port() != port {
		return nil
	}
	var urls []string
	dial := net.Dialer{Timeout: 250 * time.Millisecond}
	for _, ip := range lanIPs(bind) {
		target := net.JoinHostPort(ip, port)
		conn, err := dial.DialContext(ctx, "tcp", target)
		if err == nil {
			_ = conn.Close()
			urls = append(urls, (&url.URL{Scheme: u.Scheme, Host: target}).String())
		}
	}
	return urls
}
