package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
)

const lookupTimeout = 3 * time.Second

// ErrInternalTarget matches, through errors.Is, a refusal of a host that is
// an internal name or is or resolves to an internal address. Its message
// names the address; show a caller a fixed text instead.
var ErrInternalTarget = errors.New("netguard: internal target")

type internalTarget struct{ msg string }

func (e internalTarget) Error() string        { return e.msg }
func (e internalTarget) Is(target error) bool { return target == ErrInternalTarget }

// CheckOutboundURL refuses a URL that is not http(s), lacks a host or has
// userinfo and, unless allowPrivate, one whose host is an internal name or
// address; a DNS lookup that fails or passes 3s is allowed.
func CheckOutboundURL(raw, prefix string, allowPrivate bool) error {
	if raw == "" {
		return fmt.Errorf("%s: URL required", prefix)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: parse URL: %w", prefix, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%s: scheme %q not allowed (need http or https)", prefix, u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("%s: URL missing host", prefix)
	}
	if u.User != nil {
		return fmt.Errorf("%s: URL with embedded userinfo not allowed (credential leakage)", prefix)
	}
	if allowPrivate {
		return nil
	}
	if done, err := CheckHostLiteral(host, prefix); done {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if err := refuse(prefix, a.IP); err != nil {
			return err
		}
	}
	return nil
}

// IsInternalName reports whether host is localhost or ends in .localhost
// or .internal, in any case, with or without a trailing dot or Unicode
// compatibility spelling.
func IsInternalName(host string) bool {
	lower := normalizeHost(host)
	return lower == "localhost" || strings.HasSuffix(lower, ".localhost") || strings.HasSuffix(lower, ".internal")
}

var (
	idnaMapperOnce sync.Once
	idnaMapper     *idna.Profile
)

func getIDNAMapper() *idna.Profile {
	idnaMapperOnce.Do(func() {
		idnaMapper = idna.New(idna.MapForLookup())
	})
	return idnaMapper
}

func normalizeHost(host string) string {
	if hasNonASCII(host) {
		if ascii, err := getIDNAMapper().ToASCII(host); err == nil && ascii != "" {
			host = ascii
		}
	}
	return strings.TrimSuffix(strings.ToLower(host), ".")
}

func hasNonASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return true
		}
	}
	return false
}

// CheckHostLiteral checks host before DNS resolution. It returns (true, nil)
// only when host is a canonical public IP literal (accepted by
// netip.ParseAddr) that needs no lookup, (true, err) when host is an internal
// name, an internal IP literal in any spelling, or an ambiguous leading-zero
// IPv4 spelling (each matching ErrInternalTarget), and (false, nil) when the
// caller must still resolve host through DNS.
func CheckHostLiteral(host, prefix string) (done bool, err error) {
	if IsInternalName(host) {
		return true, internalTarget{fmt.Sprintf("%s: host %q targets internal infrastructure", prefix, host)}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return true, refuse(prefix, net.IP(addr.AsSlice()))
	}
	if hasLeadingZeroIPv4(normalizeHost(host)) {
		return true, internalTarget{fmt.Sprintf("%s: ambiguous leading-zero IPv4 host %q not allowed", prefix, host)}
	}
	if ip := ParseHostIP(host); ip != nil {
		if err := refuse(prefix, ip); err != nil {
			return true, err
		}
	}
	return false, nil
}

// ParseHostIP parses a host literal as an IP address, accepting standard
// IPv4/IPv6, IPv6 with a zone identifier, trailing-dot and Unicode/IDNA
// spellings, and legacy decimal, octal, hex or short IPv4 forms.
func ParseHostIP(host string) net.IP {
	if host == "" {
		return nil
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return net.IP(addr.AsSlice())
	}
	norm := normalizeHost(host)
	if addr, err := netip.ParseAddr(norm); err == nil {
		return net.IP(addr.AsSlice())
	}
	return parseLegacyIPv4(norm)
}

func hasLeadingZeroIPv4(s string) bool {
	if s == "" || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
		return false
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return false
	}
	leadingZero := false
	for _, p := range parts {
		lz, ok := classifyIPv4Part(p)
		if !ok {
			return false
		}
		leadingZero = leadingZero || lz
	}
	return leadingZero
}

func classifyIPv4Part(p string) (leadingZero, ok bool) {
	if p == "" {
		return false, false
	}
	if strings.HasPrefix(p, "0x") {
		return false, len(p) > 2 && isAllHex(p[2:])
	}
	if !isAllDigits(p) {
		return false, false
	}
	return len(p) > 1 && p[0] == '0', true
}

func isAllDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isAllHex(s string) bool {
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func parseLegacyIPv4(s string) net.IP {
	if s == "" || strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") {
		return nil
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 4 {
		return nil
	}
	vals := make([]uint64, len(parts))
	for i, part := range parts {
		v, ok := parseIPv4Part(part)
		if !ok {
			return nil
		}
		vals[i] = v
	}
	return assembleIPv4(vals)
}

func parseIPv4Part(part string) (uint64, bool) {
	if part == "" {
		return 0, false
	}
	base := 10
	digits := part
	switch {
	case strings.HasPrefix(part, "0x"):
		base = 16
		digits = part[2:]
	case len(part) > 1 && part[0] == '0':
		base = 8
		digits = part[1:]
	}
	if digits == "" {
		return 0, false
	}
	v, err := strconv.ParseUint(digits, base, 32)
	return v, err == nil
}

func assembleIPv4(vals []uint64) net.IP {
	last := len(vals) - 1
	for _, v := range vals[:last] {
		if v > 0xff {
			return nil
		}
	}
	tail := vals[last]
	maxTail := uint64(1)<<(8*(4-last)) - 1
	if tail > maxTail {
		return nil
	}
	var raw uint32
	for i, v := range vals[:last] {
		raw |= uint32(v) << (8 * (3 - i))
	}
	raw |= uint32(tail)
	return net.IPv4(byte(raw>>24), byte(raw>>16), byte(raw>>8), byte(raw))
}

func refuse(prefix string, ip net.IP) error {
	if reason := Reason(ip); reason != "" {
		return internalTarget{fmt.Sprintf("%s: %s %s not allowed", prefix, reason, ip)}
	}
	return nil
}

// GuardRoundTripper returns GuardedTransport for nil, the GuardPlainTransport
// clone of a plain transport, and rt wrapped in a *ResolveGuard otherwise.
func GuardRoundTripper(rt http.RoundTripper, prefix string) http.RoundTripper {
	if rt == nil {
		return GuardedTransport(false, prefix)
	}
	if tr, ok := rt.(*http.Transport); ok {
		if guarded, plain := GuardPlainTransport(tr, prefix); plain {
			return guarded
		}
	}
	return &ResolveGuard{Inner: rt, Prefix: prefix}
}

// ResolveGuard refuses a request whose host is or resolves to an internal
// address before Inner runs.
type ResolveGuard struct {
	Inner  http.RoundTripper
	Prefix string
}

// RoundTrip checks r's host, then delegates to Inner.
func (g *ResolveGuard) RoundTrip(r *http.Request) (*http.Response, error) {
	host := r.URL.Hostname()
	if done, err := CheckHostLiteral(host, g.Prefix); done {
		if err != nil {
			return nil, err
		}
		return g.Inner.RoundTrip(r)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(r.Context(), host)
	if err != nil {
		return nil, fmt.Errorf("%s: resolve %q: %w", g.Prefix, host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("%s: resolve %q: no addresses", g.Prefix, host)
	}
	for _, ip := range ips {
		if err := refuse(g.Prefix, ip.IP); err != nil {
			return nil, err
		}
	}
	//gofastr:allow(resolvedial) fallback for a transport with its own proxy or dialer, which cannot be swapped; a plain one gets GuardPlainTransport
	return g.Inner.RoundTrip(r)
}
