package clientip

import (
	"bytes"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestForwardedWalksFromTheRight(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.0/8", "192.0.2.1", "not-an-ip", ""})
	cases := []struct {
		name  string
		lines []string
		want  string
		ok    bool
	}{
		{"single", []string{"203.0.113.7"}, "203.0.113.7", true},
		{"appended", []string{"198.51.100.1, 203.0.113.7"}, "203.0.113.7", true},
		{"skips trusted tiers", []string{"1.1.1.1, 203.0.113.7, 10.1.1.1, 192.0.2.1"}, "203.0.113.7", true},
		{"split lines", []string{"1.1.1.1, 203.0.113.7", "10.1.1.1"}, "203.0.113.7", true},
		{"port form", []string{"[2001:db8::1]:443"}, "2001:db8::1", true},
		{"junk before untrusted", []string{"203.0.113.7, junk"}, "", false},
		{"all trusted", []string{"10.0.0.2, 192.0.2.1"}, "", false},
		{"absent", nil, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			for _, l := range c.lines {
				h.Add("X-Forwarded-For", l)
			}
			ip, ok := Forwarded(h, trusted)
			if ok != c.ok || (ok && ip.String() != c.want) {
				t.Fatalf("Forwarded = %v, %v; want %q, %v", ip, ok, c.want, c.ok)
			}
		})
	}
}

func TestProxiesZeroValueTrustsNothing(t *testing.T) {
	var p Proxies
	if !p.Empty() || p.ContainsAddr("10.0.0.1:80") {
		t.Fatal("zero Proxies must trust nothing")
	}
	if !ParseProxies([]string{"10.0.0.1"}).ContainsAddr("10.0.0.1:80") {
		t.Fatal("bare IP with a port must match")
	}
}

func TestMustParseProxiesPanicsOnMalformed(t *testing.T) {
	if p := MustParseProxies("test", []string{"", " ", "10.0.0.1"}); !p.ContainsAddr("10.0.0.1:80") {
		t.Fatal("blank entries should be skipped while valid entries parse")
	}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic on malformed proxy entry")
		}
		if s, ok := r.(string); !ok || s != `test.TrustedProxies: "not-an-ip" is neither an IP address nor a CIDR` {
			t.Fatalf("unexpected panic: %v", r)
		}
	}()
	MustParseProxies("test.TrustedProxies", []string{"10.0.0.1", "not-an-ip"})
}

func TestSchemeFoldsASCIICaseAndEmitsLowercase(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	cases := []struct {
		name   string
		protos []string
		want   string
		ok     bool
	}{
		{"lowercase https", []string{"https"}, "https", true},
		{"uppercase HTTPS", []string{"HTTPS"}, "https", true},
		{"mixed Https", []string{"Https"}, "https", true},
		{"uppercase HTTP", []string{"HTTP"}, "http", true},
		{"matching mixed lines", []string{"HTTPS", "https"}, "https", true},
		{"disagreeing lines", []string{"HTTPS", "http"}, "http", false},
		{"non-ASCII homoglyph", []string{"http\u017f"}, "http", false},
		{"padded", []string{" https"}, "http", false},
		{"list", []string{"https,http"}, "http", false},
		{"non-http scheme", []string{"ftp"}, "http", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.RemoteAddr = "10.0.0.1:4444"
			for _, p := range tc.protos {
				r.Header.Add("X-Forwarded-Proto", p)
			}
			got, ok := Scheme(r, trusted)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("Scheme(%v) = %q, %v; want %q, %v", tc.protos, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// X-Forwarded-Proto is one value. A header that arrives as several lines is
// a list, and a list is not "exactly https": Scheme and IsHTTPS read only
// its first line, so behind a proxy that appends its own line instead of
// replacing the client's, the client chose the verdict for its own request
// (a plaintext request read as TLS; a TLS request read as plaintext).
func TestForwardedProtoListIsNotHTTPS(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	request := func(lines ...string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "10.0.0.1:1"
		for _, l := range lines {
			r.Header.Add("X-Forwarded-Proto", l)
		}
		return r
	}
	for _, lines := range [][]string{
		{"https", "http"}, // the client's line first, the proxy's appended
		{"http", "https"}, // the reverse: a downgrade claimed on a TLS request
		{"https", "https", "http"},
		{"https", "https, http"},
	} {
		r := request(lines...)
		if IsHTTPS(r, trusted) {
			t.Fatalf("SECURITY: [xff-proto-list] IsHTTPS accepted X-Forwarded-Proto lines %q from a trusted peer", lines)
		}
		if scheme, ok := Scheme(r, trusted); ok || scheme != "http" {
			t.Fatalf("SECURITY: [xff-proto-list] Scheme accepted X-Forwarded-Proto lines %q as %q, %v; want \"http\", false", lines, scheme, ok)
		}
	}
	// Lines that repeat one value stay that value, whatever their count.
	for _, h := range []struct {
		lines []string
		want  string
	}{{[]string{"https"}, "https"}, {[]string{"https", "https"}, "https"}, {[]string{"http", "http"}, "http"}} {
		r := request(h.lines...)
		if scheme, ok := Scheme(r, trusted); !ok || scheme != h.want {
			t.Errorf("lines %q: Scheme = %q, %v; want %q, true", h.lines, scheme, ok, h.want)
		}
		if got := IsHTTPS(r, trusted); got != (h.want == "https") {
			t.Errorf("lines %q: IsHTTPS = %v", h.lines, got)
		}
	}
	// IsHTTPS folds case, as it does for a single line.
	if !IsHTTPS(request("https", "HTTPS"), trusted) {
		t.Error("lines https and HTTPS agree under ASCII case folding: IsHTTPS refused them")
	}
}

// Behind a TLS-terminating proxy nobody listed, HSTS, Secure cookies and
// https URLs all turn off without an error: the first X-Forwarded-Proto:
// https from an unlisted peer says which setting to fill in, once per
// process. A trusted peer, plain HTTP and direct TLS log nothing. Scheme and
// IsHTTPS each warn on their own, since a caller may use only one of them.
func TestIgnoredForwardedHTTPSIsLoggedOnce(t *testing.T) {
	t.Run("IsHTTPS", func(t *testing.T) {
		assertHintLoggedOnce(t, func(r *http.Request, p Proxies) { IsHTTPS(r, p) })
	})
	t.Run("Scheme", func(t *testing.T) {
		assertHintLoggedOnce(t, func(r *http.Request, p Proxies) { Scheme(r, p) })
	})
}

func assertHintLoggedOnce(t *testing.T, read func(*http.Request, Proxies)) {
	t.Helper()
	buf := captureHint(t)
	trusted := ParseProxies([]string{"10.0.0.1"})
	request := func(peer string, overTLS bool, protos ...string) {
		read(hintRequest(peer, overTLS, protos...), trusted)
	}
	request("10.0.0.1:1", false, "https")          // trusted peer
	request("192.0.2.9:1", false)                  // plain HTTP
	request("192.0.2.9:1", false, "http")          // plain HTTP, said so
	request("192.0.2.9:1", true, "https")          // direct TLS: nothing is lost
	request("192.0.2.9:1", false, "https, x")      // not one https value
	request("192.0.2.9:1", false, "https", "http") // lines that disagree
	if buf.Len() != 0 {
		t.Fatalf("logged for a trusted peer, plain HTTP, direct TLS or no single https: %s", buf.String())
	}
	request("192.0.2.9:1", false, "HTTPS")
	request("192.0.2.9:2", false, "https")
	request("198.51.100.4:1", false, "https")
	out := buf.String()
	if n := strings.Count(out, "X-Forwarded-Proto"); n != 1 {
		t.Fatalf("hint logged %d times, want once: %s", n, out)
	}
	for _, want := range []string{"if peer is your reverse proxy", "AppConfig.TrustedProxies", "uihost.WithTrustedProxies", "peer=192.0.2.9", "level=WARN"} {
		if !strings.Contains(out, want) {
			t.Errorf("hint lacks %q: %s", want, out)
		}
	}
}

// captureHint rearms the once-only hint and sends slog's default output to
// the returned buffer for the rest of the test.
func captureHint(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	ignoredHTTPSHint.logged.Store(false)
	t.Cleanup(func() { ignoredHTTPSHint.logged.Store(false) })
	return &buf
}

func hintRequest(peer string, overTLS bool, protos ...string) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = peer
	for _, p := range protos {
		r.Header.Add("X-Forwarded-Proto", p)
	}
	if overTLS {
		r.TLS = &tls.ConnectionState{}
	}
	return r
}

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

func TestSchemeTakesExactForwardedProtoFromTrustedPeer(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	for _, c := range []struct {
		peer, proto string
		tls         bool
		want        string
		ok          bool
	}{
		{"10.0.0.1:1", "", false, "http", true},
		{"10.0.0.1:1", "", true, "https", true},
		{"10.0.0.1:1", "https", false, "https", true},
		{"10.0.0.1:1", "http", true, "http", true},
		{"10.0.0.1:1", "HTTPS", false, "https", true},
		{"10.0.0.1:1", "http\u017f", false, "http", false},
		{"10.0.0.1:1", "https, http", true, "https", false},
		{"10.0.0.1:1", "javascript", false, "http", false},
		{"192.0.2.9:1", "https", false, "http", true},
		{"192.0.2.9:1", "bogus", true, "https", true},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got, ok := Scheme(r, trusted); got != c.want || ok != c.ok {
			t.Errorf("peer %s proto %q tls %v: Scheme = %q, %v; want %q, %v", c.peer, c.proto, c.tls, got, ok, c.want, c.ok)
		}
	}
}

func TestIsHTTPSRequiresTrustedPeer(t *testing.T) {
	trusted := ParseProxies([]string{"10.0.0.1"})
	for _, c := range []struct {
		peer, proto string
		tls         bool
		proxies     Proxies
		want        bool
	}{
		{"192.0.2.9:1", "", true, Proxies{}, true},
		{"192.0.2.9:1", "http", true, trusted, true},
		{"10.0.0.1:1", "https", false, trusted, true},
		{"10.0.0.1:1", "HTTPS", false, trusted, true},
		{"10.0.0.1:1", "http\u017f", false, trusted, false},
		{"10.0.0.1:1", "https, http", false, trusted, false},
		{"10.0.0.1:1", "http", false, trusted, false},
		{"192.0.2.9:1", "https", false, trusted, false},
		{"10.0.0.1:1", "https", false, Proxies{}, false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.peer
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if c.tls {
			r.TLS = &tls.ConnectionState{}
		}
		if got := IsHTTPS(r, c.proxies); got != c.want {
			t.Errorf("peer %s proto %q tls %v trusted=%v: IsHTTPS = %v, want %v", c.peer, c.proto, c.tls, !c.proxies.Empty(), got, c.want)
		}
	}
}
