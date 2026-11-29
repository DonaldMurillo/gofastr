package clientip

import (
	"net/http"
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
