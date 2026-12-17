package clientip

import (
	"net/http"
	"net/http/httptest"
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
