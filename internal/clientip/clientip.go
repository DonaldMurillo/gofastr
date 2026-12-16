// Package clientip reads the client address out of X-Forwarded-For from
// the right, past the trusted proxies.
package clientip

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync/atomic"

	"github.com/DonaldMurillo/gofastr/internal/asciicase"
)

// Proxies is a parsed trusted-proxy list. The zero value trusts nothing.
type Proxies struct {
	ips  []net.IP
	nets []*net.IPNet
}

// ParseProxies parses entries as IPs or CIDRs, dropping any that is neither.
func ParseProxies(entries []string) Proxies {
	var p Proxies
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if _, n, err := net.ParseCIDR(e); err == nil {
			p.nets = append(p.nets, n)
			continue
		}
		if ip := net.ParseIP(e); ip != nil {
			p.ips = append(p.ips, ip)
		}
	}
	return p
}

// MustParseProxies is ParseProxies for configuration: it panics, naming
// setting, on an entry that is neither blank nor an IP or CIDR, so a typo
// stops the app at startup instead of quietly trusting nothing.
func MustParseProxies(setting string, entries []string) Proxies {
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(e); err != nil && net.ParseIP(e) == nil {
			panic(fmt.Sprintf("%s: %q is neither an IP address nor a CIDR", setting, e))
		}
	}
	return ParseProxies(entries)
}

type trustedKey struct{}

// WithTrusted returns ctx carrying p; an empty p returns ctx unchanged.
func WithTrusted(ctx context.Context, p Proxies) context.Context {
	if p.Empty() {
		return ctx
	}
	return context.WithValue(ctx, trustedKey{}, p)
}

// TrustedFrom returns the Proxies WithTrusted stored on ctx, or the zero
// value.
func TrustedFrom(ctx context.Context) Proxies {
	p, _ := ctx.Value(trustedKey{}).(Proxies)
	return p
}

// Empty reports whether no proxy is trusted.
func (p Proxies) Empty() bool { return len(p.ips) == 0 && len(p.nets) == 0 }

// Contains reports whether ip is one of the trusted proxies.
func (p Proxies) Contains(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, n := range p.nets {
		if n.Contains(ip) {
			return true
		}
	}
	for _, t := range p.ips {
		if t.Equal(ip) {
			return true
		}
	}
	return false
}

// ContainsAddr is Contains for a textual address, with or without a port.
func (p Proxies) ContainsAddr(addr string) bool {
	return p.Contains(ParseHop(addr))
}

// Forwarded returns the first hop of h's X-Forwarded-For lines, read from
// the right, that trusted does not hold. It reports false when the header
// is absent, every hop is trusted, or a non-IP entry comes first.
func Forwarded(h http.Header, trusted Proxies) (net.IP, bool) {
	lines := h.Values("X-Forwarded-For")
	for li := len(lines) - 1; li >= 0; li-- {
		hops := strings.Split(lines[li], ",")
		for i := len(hops) - 1; i >= 0; i-- {
			hop := strings.TrimSpace(hops[i])
			if hop == "" {
				continue
			}
			ip := ParseHop(hop)
			if ip == nil {
				return nil, false
			}
			if trusted.Contains(ip) {
				continue
			}
			return ip, true
		}
	}
	return nil, false
}

// ParseHop parses one address as an IP, with or without a port, or nil.
func ParseHop(s string) net.IP {
	s = strings.TrimSpace(s)
	if ip := net.ParseIP(s); ip != nil {
		return ip
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		return net.ParseIP(host)
	}
	return nil
}

// RateKey turns a client address into a per-client rate-limit key: an
// IPv4 address itself, an IPv6 address its /64 prefix, anything else
// unchanged.
func RateKey(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	ip = ip.Unmap()
	if ip.Is4() {
		return ip.String()
	}
	p, err := ip.WithZone("").Prefix(64)
	if err != nil {
		return addr
	}
	return p.String()
}

// Scheme is https over TLS and http otherwise, unless a trusted peer sends
// X-Forwarded-Proto; ok is false when that header is not exactly http or
// https, a header whose lines disagree included.
func Scheme(r *http.Request, trusted Proxies) (scheme string, ok bool) {
	scheme = "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if !trusted.ContainsAddr(r.RemoteAddr) {
		if r.TLS == nil {
			hintIgnoredHTTPS(r)
		}
		return scheme, true
	}
	p, single := forwardedProto(r, func(a, b string) bool { return a == b })
	if !single {
		return scheme, false
	}
	switch p {
	case "":
		return scheme, true
	case "http", "https":
		return p, true
	default:
		return scheme, false
	}
}

// IsHTTPS reports whether r arrived over direct TLS, or via a peer listed in
// trusted whose X-Forwarded-Proto header is exactly "https" (ASCII
// case-insensitive, rejecting non-ASCII homoglyphs, comma-separated lists and
// a header whose lines disagree).
func IsHTTPS(r *http.Request, trusted Proxies) bool {
	if r.TLS != nil {
		return true
	}
	if !trusted.ContainsAddr(r.RemoteAddr) {
		hintIgnoredHTTPS(r)
		return false
	}
	p, single := forwardedProto(r, asciicase.EqualFold)
	return single && asciicase.EqualFold(p, "https")
}

// ProxyHint logs, at most once, that a peer may be a reverse proxy missing
// from the trusted list, and names the settings that list it. The zero value
// is ready.
type ProxyHint struct{ logged atomic.Bool }

// Warn logs what went wrong, followed by the fix, the first time it is
// called on h.
func (h *ProxyHint) Warn(what string, args ...any) {
	if h.logged.Load() || !h.logged.CompareAndSwap(false, true) {
		return
	}
	slog.Default().Warn(what+"; if peer is your reverse proxy, list it in AppConfig.TrustedProxies or uihost.WithTrustedProxies", args...)
}

var ignoredHTTPSHint ProxyHint

func hintIgnoredHTTPS(r *http.Request) {
	if ignoredHTTPSHint.logged.Load() {
		return
	}
	if p, single := forwardedProto(r, asciicase.EqualFold); !single || !asciicase.EqualFold(p, "https") {
		return
	}
	peer := "unknown"
	if ip := ParseHop(r.RemoteAddr); ip != nil {
		peer = ip.String()
	}
	ignoredHTTPSHint.Warn("gofastr: ignored X-Forwarded-Proto: https from peer, which is not a trusted proxy; requests through an unlisted proxy get no HSTS, no Secure or __Host- CSRF and session cookies, and http:// URLs",
		"peer", peer)
}

// forwardedProto is r's X-Forwarded-Proto as one value: absent, or every line
// matching the first under same. A header sent as a list that disagrees is
// not one value, so single is false: reading only its first line would let a
// client's own line stand in for the one a proxy appended.
func forwardedProto(r *http.Request, same func(a, b string) bool) (proto string, single bool) {
	lines := r.Header.Values("X-Forwarded-Proto")
	if len(lines) == 0 {
		return "", true
	}
	for _, line := range lines[1:] {
		if !same(line, lines[0]) {
			return "", false
		}
	}
	return lines[0], true
}
