package clientip

import (
	"net/http"
	"testing"
)

// A trusted proxy is one address however it is spelled: an IPv4 range or
// address covers the IPv4-mapped IPv6 form a dual-stack socket reports, and
// a peer may carry a port. An entry that names no address the list can hold
// (a port, brackets, a zone) is dropped, so it trusts nothing; a peer
// carrying a zone is no address the list names either.
func TestProxiesMatchEveryAddressSpelling(t *testing.T) {
	for _, tc := range []struct {
		entry, addr string
		want        bool
	}{
		{"10.0.0.0/8", "10.1.2.3:443", true},
		{"10.0.0.0/8", "[::ffff:10.1.2.3]:443", true},
		{"::ffff:10.0.0.0/104", "10.1.2.3", true},
		{"::ffff:10.0.0.1", "10.0.0.1:8443", true},
		{"10.0.0.1", "[::ffff:10.0.0.1]:8443", true},
		{"fe80::/10", "fe80::1", true},
		{"fe80::/10", "[fe80::1%eth0]:443", false},
		{"fe80::1%eth0", "fe80::1", false},
		{"10.0.0.1:8080", "10.0.0.1:8080", false},
		{"[2001:db8::1]", "[2001:db8::1]:443", false},
	} {
		if got := ParseProxies([]string{tc.entry}).ContainsAddr(tc.addr); got != tc.want {
			t.Errorf("ParseProxies(%q).ContainsAddr(%q) = %v, want %v", tc.entry, tc.addr, got, tc.want)
		}
	}
}

// The XFF walk skips a trusted hop in any spelling, so a client cannot make
// it stop one hop early with the mapped form of a proxy's address, and an
// untrusted mapped hop is keyed as the IPv4 address it names.
func TestForwardedSkipsTrustedHopSpellings(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	for _, hop := range []string{"10.0.0.1", "10.0.0.1:8443", "::ffff:10.0.0.1", "[::ffff:10.0.0.1]:8443"} {
		h := http.Header{}
		h.Set("X-Forwarded-For", "198.51.100.7, "+hop)
		if ip, ok := Forwarded(h, trusted); !ok || ip.String() != "198.51.100.7" {
			t.Errorf("trusted hop %q: Forwarded = %v, %v; want the client 198.51.100.7", hop, ip, ok)
		}
	}
	h := http.Header{}
	h.Set("X-Forwarded-For", "::ffff:198.51.100.7, 10.0.0.1")
	ip, ok := Forwarded(h, trusted)
	if !ok || RateKey(ip.String()) != "198.51.100.7" {
		t.Errorf("a mapped client hop keyed as %q, want 198.51.100.7", RateKey(ip.String()))
	}
}
