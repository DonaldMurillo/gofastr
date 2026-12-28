package netguard

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func assertInternalVerdict(t *testing.T, label string, ip net.IP, want bool) {
	t.Helper()
	if got := IsInternal(ip); got != want {
		t.Errorf("%s: IsInternal(%v) = %v, want %v", label, ip, got, want)
	}
	if got := Reason(ip); (got != "") != want {
		t.Errorf("%s: Reason(%v) = %q, want non-empty=%v", label, ip, got, want)
	}
}

func TestIsInternalTranslationPrefixes(t *testing.T) {
	for _, c := range []struct {
		name     string
		ip       net.IP
		internal bool
	}{
		{"NAT64 metadata 64:ff9b::a9fe:a9fe", net.ParseIP("64:ff9b::a9fe:a9fe"), true},
		{"NAT64-local metadata 64:ff9b:1:a9fe:a9:fe00::", net.ParseIP("64:ff9b:1:a9fe:a9:fe00::"), true},
		{"NAT64 private 64:ff9b::a00:1", net.ParseIP("64:ff9b::a00:1"), true},
		{"compat loopback ::127.0.0.2", net.ParseIP("::127.0.0.2"), true},
		{"6to4 private 2002:a00:1::", net.ParseIP("2002:a00:1::"), true},
		{"NAT64 public 64:ff9b::808:808", net.ParseIP("64:ff9b::808:808"), false},
		{"6to4 public 2002:808:808::", net.ParseIP("2002:808:808::"), false},
		{"non-canonical /48 suffix 64:ff9b:1:a9fe:a9:fe00:0:1", net.ParseIP("64:ff9b:1:a9fe:a9:fe00:0:1"), false},
	} {
		t.Run(c.name, func(t *testing.T) { assertInternalVerdict(t, c.name, c.ip, c.internal) })
	}
}

func TestRangeBoundariesExact(t *testing.T) {
	for _, f := range []struct {
		name                          string
		first, last, before, after    string
		beforeInternal, afterInternal bool
	}{
		{"loopback v4 127.0.0.0/8", "127.0.0.0", "127.255.255.255", "126.255.255.255", "128.0.0.0", false, false},
		{"private v4 10.0.0.0/8", "10.0.0.0", "10.255.255.255", "9.255.255.255", "11.0.0.0", false, false},
		{"private v4 172.16.0.0/12", "172.16.0.0", "172.31.255.255", "172.15.255.255", "172.32.0.0", false, false},
		{"private v4 192.168.0.0/16", "192.168.0.0", "192.168.255.255", "192.167.255.255", "192.169.0.0", false, false},
		{"link-local v4 169.254.0.0/16", "169.254.0.0", "169.254.255.255", "169.253.255.255", "169.255.0.0", false, false},
		{"CGNAT 100.64.0.0/10", "100.64.0.0", "100.127.255.255", "100.63.255.255", "100.128.0.0", false, false},
		{"unique-local fc00::/7", "fc00::", "fdff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fbff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fe00::", false, false},
		{"link-local v6 fe80::/10", "fe80::", "febf:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fe7f:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fec0::", false, true},
		{"site-local v6 fec0::/10", "fec0::", "feff:ffff:ffff:ffff:ffff:ffff:ffff:ffff", "fe00::", "ff00::", false, true},
	} {
		t.Run(f.name, func(t *testing.T) {
			assertInternalVerdict(t, f.name+" first", net.ParseIP(f.first), true)
			assertInternalVerdict(t, f.name+" last", net.ParseIP(f.last), true)
			assertInternalVerdict(t, f.name+" before", net.ParseIP(f.before), f.beforeInternal)
			assertInternalVerdict(t, f.name+" after", net.ParseIP(f.after), f.afterInternal)
		})
	}
}

func TestIsInternalSiteLocalV6(t *testing.T) {
	for _, s := range []string{"fec0::1", "feff:ffff:ffff::1", "fed0::dead:beef"} {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("unparsable %q", s)
		}
		assertInternalVerdict(t, s, ip, true)
	}
}

func TestMappedMatchesPlainClassification(t *testing.T) {
	for _, p := range []struct {
		plain, mapped string
		internal      bool
	}{
		{"169.254.169.254", "::ffff:169.254.169.254", true},
		{"100.64.0.1", "::ffff:100.64.0.1", true},
		{"10.1.2.3", "::ffff:10.1.2.3", true},
		{"127.0.0.1", "::ffff:127.0.0.1", true},
		{"8.8.8.8", "::ffff:8.8.8.8", false},
	} {
		assertInternalVerdict(t, p.plain, net.ParseIP(p.plain), p.internal)
		assertInternalVerdict(t, p.mapped, net.ParseIP(p.mapped), p.internal)
	}
	for _, c := range []struct {
		ip       net.IP
		internal bool
	}{
		{net.IP{169, 254, 169, 254}, true}, {net.IP{100, 64, 0, 1}, true},
		{net.IPv4(100, 64, 0, 1), true}, {net.IP{8, 8, 8, 8}, false},
	} {
		assertInternalVerdict(t, c.ip.String(), c.ip, c.internal)
	}
}

func TestIsInternalReservedIPv4Ranges(t *testing.T) {
	for _, ip := range []net.IP{
		net.IPv4(0, 0, 0, 1), net.IPv4(0, 1, 2, 3), net.IPv4(240, 0, 0, 1),
		net.IPv4(255, 255, 255, 254), net.IPv4(255, 255, 255, 255),
	} {
		assertInternalVerdict(t, ip.String(), ip, true)
	}
	for _, ip := range []net.IP{net.IPv4(8, 8, 8, 8), net.IPv4(1, 1, 1, 1)} {
		assertInternalVerdict(t, ip.String(), ip, false)
	}
}

func TestNAT64Local96AndSIITClassified(t *testing.T) {
	for _, tc := range []struct {
		name, addr string
		internal   bool
	}{
		{"RFC8215 /96 metadata", "64:ff9b:1::a9fe:a9fe", true},
		{"RFC8215 /96 loopback", "64:ff9b:1::7f00:1", true},
		{"SIIT loopback", "::ffff:0:127.0.0.1", true},
		{"SIIT metadata", "::ffff:0:169.254.169.254", true},
		{"RFC8215 /96 public", "64:ff9b:1::808:808", false},
		{"SIIT public", "::ffff:0:8.8.8.8", false},
	} {
		assertInternalVerdict(t, tc.name, net.ParseIP(tc.addr), tc.internal)
	}
}

func TestHostSpellingsRefusedAcrossSurfaces(t *testing.T) {
	stubResolver(t, map[string]string{"ok.example.test": "8.8.8.8", "metadata.google.internal": "8.8.8.8"})
	urls := []string{
		"http://metadata.google.internal./latest", "http://2130706433/secret", "http://0177.0.0.1/secret",
		"http://0x7f000001/secret", "http://127.1/secret", "http://[fe80::1%25eth0]/secret",
		"http://\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54/secret",
	}
	inner := &countRT{}
	g := &ResolveGuard{Inner: inner, Prefix: "probe"}
	for _, raw := range urls {
		if err := CheckOutboundURL(raw, "probe", false); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%q) = %v", raw, err)
		}
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if _, err := g.RoundTrip(req); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("ResolveGuard(%q) = %v", raw, err)
		}
	}
	if err := CheckOutboundURL("https://ok.example.test/hook", "probe", false); err != nil {
		t.Errorf("CheckOutboundURL(public) = %v", err)
	}
	for _, host := range []string{"localhost.", "app.localhost.", "metadata.google.internal.", "\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54", "app\u3002localhost"} {
		if !IsInternalName(host) {
			t.Errorf("IsInternalName(%q) = false", host)
		}
	}
	reqInternal, _ := http.NewRequest(http.MethodGet, "http://metadata.google.internal/latest", nil)
	if _, err := g.RoundTrip(reqInternal); !errors.Is(err, ErrInternalTarget) || inner.calls != 0 {
		t.Errorf("split-horizon internal: err=%v calls=%d", err, inner.calls)
	}
	if err := dialCheck("probe")("tcp6", "[fe80::1%eth0]:80", nil); !errors.Is(err, ErrInternalTarget) {
		t.Errorf("dialCheck zone ID = %v", err)
	}
}

func TestLegacyPublicSpellingsStillResolve(t *testing.T) {
	stubResolver(t, map[string]string{"0xdeadbeef": "10.1.2.3"})
	for _, raw := range []string{"http://0xdeadbeef/secret", "http://010.0.0.1/secret", "http://0127.0.0.1/secret", "http://0169.254.169.254/secret"} {
		if err := CheckOutboundURL(raw, "probe", false); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%q) = %v", raw, err)
		}
	}
	inner := &countRT{}
	g := &ResolveGuard{Inner: inner, Prefix: "probe"}
	for _, raw := range []string{"http://0xdeadbeef/secret", "http://010.0.0.1/secret", "http://0127.0.0.1/secret", "http://134744072/secret"} {
		req, _ := http.NewRequest(http.MethodGet, raw, nil)
		if _, err := g.RoundTrip(req); err == nil {
			t.Errorf("ResolveGuard(%q) accepted", raw)
		}
	}
	reqPub, _ := http.NewRequest(http.MethodGet, "http://8.8.8.8/hook", nil)
	_, _ = g.RoundTrip(reqPub)
	if inner.calls != 1 {
		t.Errorf("inner calls = %d, want 1", inner.calls)
	}
}

func TestLegacyIPv4SpellingParsesExactlyOrNothing(t *testing.T) {
	for _, tc := range []struct{ host, want string }{
		{"", "<nil>"}, {"127.0.0.1", "127.0.0.1"}, {"127.0.0.1.", "127.0.0.1"}, {"FE80::1", "fe80::1"},
		{"\uff11\uff12\uff17.0.0.1", "127.0.0.1"}, {"2130706433", "127.0.0.1"}, {"0x7f.1", "127.0.0.1"},
		{"0x7f.0x0.0x0.0x1", "127.0.0.1"}, {"0300.0250.0.1", "192.168.0.1"}, {"1.16777215", "1.255.255.255"},
		{"1.16777216", "<nil>"}, {"300.1.1.1", "<nil>"}, {"1.2.3.4.5", "<nil>"}, {".1.2.3", "<nil>"},
		{"1.2.3..", "<nil>"}, {"1..2.3", "<nil>"}, {"0x.1.2.3", "<nil>"}, {"0xzz.1.2.3", "<nil>"},
	} {
		if got := ParseHostIP(tc.host); got.String() != tc.want {
			t.Errorf("ParseHostIP(%q) = %v, want %s", tc.host, got, tc.want)
		}
	}
	for host, want := range map[string]bool{
		"": false, ".1.2.3": false, "1.2.3.": false, "1.2.3.4.5": false, "1..2": false,
		"0xzz.1": false, "0x10.1.1.1": false, "010.1.1.1": true,
	} {
		if got := hasLeadingZeroIPv4(host); got != want {
			t.Errorf("hasLeadingZeroIPv4(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestLoopbackGuardsPinHost(t *testing.T) {
	hosts, origins := LoopbackGuards("127.0.0.1:41234")
	for _, want := range []string{"127.0.0.1:41234", "localhost:41234"} {
		if !HostAllowed(want, hosts) {
			t.Errorf("%q refused: %v", want, hosts)
		}
	}
	for _, bad := range []string{"attacker.example:41234", "evil.test:41234", "127.0.0.1:9999", ""} {
		if HostAllowed(bad, hosts) {
			t.Errorf("%q allowed: %v", bad, hosts)
		}
	}
	if len(origins) == 0 {
		t.Fatal("no Origins pinned")
	}
	for _, o := range origins {
		if o[:7] != "http://" {
			t.Errorf("origin %q not http", o)
		}
	}
}

func TestLoopbackGuardsExplicitBind(t *testing.T) {
	hosts, _ := LoopbackGuards("192.168.1.50:8080")
	if !HostAllowed("192.168.1.50:8080", hosts) {
		t.Fatalf("explicit bind rejected: %v", hosts)
	}
	for _, bad := range []string{"localhost:8080", "127.0.0.1:8080", "attacker.example:8080"} {
		if HostAllowed(bad, hosts) {
			t.Errorf("%q allowed", bad)
		}
	}
}

func TestLoopbackGuardsKeepTheBoundLoopbackAuthority(t *testing.T) {
	hosts, origins := LoopbackGuards("127.0.0.2:41234")
	if !HostAllowed("127.0.0.2:41234", hosts) || !slices.Contains(origins, "http://127.0.0.2:41234") {
		t.Fatalf("bound loopback refused: %v %v", hosts, origins)
	}
	for _, want := range []string{"127.0.0.1:41234", "localhost:41234"} {
		if !HostAllowed(want, hosts) {
			t.Errorf("%q refused", want)
		}
	}
	for _, bad := range []string{"127.0.0.3:41234", "127.0.0.2:9999", "attacker.example:41234"} {
		if HostAllowed(bad, hosts) {
			t.Errorf("%q allowed", bad)
		}
	}
}

func TestLoopbackGuardsWildcardBindsKeepStandardAliases(t *testing.T) {
	wantHosts := []string{"127.0.0.1:41234", "localhost:41234", "[::1]:41234"}
	wantOrigins := []string{"http://127.0.0.1:41234", "http://localhost:41234", "http://[::1]:41234"}
	for _, addr := range []string{":41234", "0.0.0.0:41234", "[::]:41234"} {
		hosts, origins := LoopbackGuards(addr)
		if !slices.Equal(hosts, wantHosts) || !slices.Equal(origins, wantOrigins) {
			t.Errorf("LoopbackGuards(%q) = %v, %v", addr, hosts, origins)
		}
	}
}

func TestHostAllowedIgnoresCase(t *testing.T) {
	if hosts, _ := LoopbackGuards("127.0.0.1:41234"); !HostAllowed("LocalHost:41234", hosts) {
		t.Fatalf("LocalHost refused: %v", hosts)
	}
}

func TestHostAllowedFailsClosed(t *testing.T) {
	if HostAllowed("127.0.0.1:1", nil) {
		t.Fatal("empty allow-list admitted host")
	}
}

func TestLoopbackGuardsKeepSpecificLoopbackAddress(t *testing.T) {
	if hosts, origins := LoopbackGuards("127.0.0.2:41234"); !HostAllowed("127.0.0.2:41234", hosts) || len(origins) == 0 {
		t.Fatalf("bound address missing: %v %v", hosts, origins)
	}
}

func TestOriginRefusesMultiAndNonHTTP(t *testing.T) {
	for _, tc := range []struct {
		name    string
		origins []string
		want    bool
	}{
		{"same-origin https", []string{"https://app.example"}, true},
		{"empty first line then cross-origin", []string{"", "https://evil.example"}, false},
		{"same-origin then cross-origin", []string{"https://app.example", "https://evil.example"}, false},
		{"scheme-relative carrying host", []string{"//app.example"}, false},
		{"javascript scheme carrying host", []string{"javascript://app.example"}, false},
		{"userinfo carrying host", []string{"https://evil@app.example"}, false},
		{"path on origin", []string{"https://app.example/evil"}, false},
		{"explicit empty origin header", []string{""}, false},
		{"trailing hash on origin", []string{"https://app.example#"}, false},
		{"trailing query on origin", []string{"https://app.example?"}, false},
	} {
		r := httptest.NewRequest(http.MethodPost, "http://app.example/rpc", nil)
		r.Header["Origin"] = tc.origins
		if got := OriginAllowed(r, nil); got != tc.want {
			t.Errorf("OriginAllowed(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !OriginAllowed(httptest.NewRequest(http.MethodPost, "http://app.example/rpc", nil), nil) {
		t.Errorf("absent Origin refused")
	}
}

func TestGuardedTransportIgnoresEnvProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://proxy.example:3128")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	if tr := GuardedTransport(false, "netguard-test"); tr.Proxy != nil {
		t.Fatal("guarded transport kept env proxy")
	}
	if GuardedTransport(true, "netguard-test").Proxy == nil {
		t.Error("allowPrivate transport dropped env proxy")
	}
}

func TestTeredoChecksBothIPv4Addresses(t *testing.T) {
	teredo := func(server, client string) net.IP {
		ip := net.ParseIP("2001:0::").To16()
		copy(ip[4:8], net.ParseIP(server).To4())
		for i, b := range net.ParseIP(client).To4() {
			ip[12+i] = ^b
		}
		return ip
	}
	for _, internal := range []string{"127.0.0.2", "10.3.4.5", "172.20.1.2", "192.168.2.3", "169.254.169.254", "100.64.1.2", "0.1.2.3", "224.1.2.3", "240.1.2.3"} {
		assertInternalVerdict(t, "teredo-server "+internal, teredo(internal, "8.8.8.8"), true)
		assertInternalVerdict(t, "teredo-client "+internal, teredo("8.8.8.8", internal), true)
	}
	for _, ip := range []net.IP{teredo("8.8.8.8", "1.1.1.1"), net.ParseIP("2001:1::1")} {
		assertInternalVerdict(t, ip.String(), ip, false)
	}
}
