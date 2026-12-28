package clientip

import (
	"net/http"
	"strings"
	"testing"
)

func TestForwardedReadsTheLastLineFirst(t *testing.T) {
	h := http.Header{}
	h.Add("X-Forwarded-For", "198.51.100.66")
	h.Add("X-Forwarded-For", "203.0.113.7")
	ip, ok := Forwarded(h, Proxies{})
	if !ok || ip.String() != "203.0.113.7" {
		t.Fatalf("Forwarded = %v, %v; want the last line's hop", ip, ok)
	}
}

func TestParseProxiesDropsTypos(t *testing.T) {
	if p := ParseProxies([]string{"10.0.0.300", "proxy.internal", " "}); !p.Empty() {
		t.Fatalf("entries that are no IP or CIDR left %+v", p)
	}
	if p := ParseProxies([]string{"10.0.0.0/8", "192.0.2.1"}); !p.ContainsAddr("10.1.2.3:80") || !p.ContainsAddr("192.0.2.1") || p.ContainsAddr("192.0.2.2") {
		t.Fatal("a CIDR or a bare IP did not match as listed")
	}
}

// A typo in a configured proxy list stops the app at startup, naming the
// setting and the entry, instead of trusting nothing in silence (or, where
// an empty list falls back to another, trusting the wrong list). Blank
// entries, as a split empty variable leaves, are not typos.
func TestMustParseProxiesRefusesTypos(t *testing.T) {
	for _, bad := range []string{"10.0.0.300", "proxy.internal", "10.0.0.1:8080", "[2001:db8::1]", "fe80::1%eth0", "10.0.0.0/33"} {
		func() {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, "AppConfig.TrustedProxies") || !strings.Contains(msg, bad) {
					t.Errorf("MustParseProxies(%q) panic = %q, want one naming the setting and the entry", bad, msg)
				}
			}()
			MustParseProxies("framework: AppConfig.TrustedProxies", []string{"10.0.0.1", bad})
		}()
	}
	p := MustParseProxies("x", []string{"", " ", "10.0.0.0/8", " 192.0.2.1 ", "::ffff:10.0.0.1"})
	if !p.ContainsAddr("10.1.2.3:1") || !p.ContainsAddr("192.0.2.1:1") {
		t.Fatal("valid entries did not parse")
	}
	if !MustParseProxies("x", []string{"", " "}).Empty() {
		t.Fatal("blank entries trusted something")
	}
}
