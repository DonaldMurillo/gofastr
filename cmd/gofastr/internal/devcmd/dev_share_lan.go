package devcmd

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/localrun"
)

var sharedCarrierNet = netip.MustParsePrefix("100.64.0.0/10")

func usableLANIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	return ok && (ip.IsPrivate() || sharedCarrierNet.Contains(addr.Unmap()))
}

func lanIPs(bind string) []string {
	if ip := net.ParseIP(bind); usableLANIP(ip) {
		return []string{bind}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ips []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 {
			ips = appendLANIPs(ips, iface, bind == "0.0.0.0")
		}
	}
	slices.Sort(ips)
	ips = slices.Compact(ips)
	// Prefer the address selected by the route table so a wildcard bind's
	// first URL (and QR) usually lands on the connected network.
	if i := slices.Index(ips, defaultLANIP()); i > 0 {
		preferred := ips[i]
		copy(ips[1:i+1], ips[:i])
		ips[0] = preferred
	}
	return ips
}

func appendLANIPs(ips []string, iface net.Interface, ipv4Only bool) []string {
	addrs, err := iface.Addrs()
	if err != nil {
		return ips
	}
	for _, addr := range addrs {
		ip, _, err := net.ParseCIDR(addr.String())
		if err == nil && usableLANIP(ip) && (!ipv4Only || ip.To4() != nil) {
			ips = append(ips, ip.String())
		}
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
