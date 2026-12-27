package netguard

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

type ipCase struct {
	name     string
	ip       net.IP
	internal bool
}

func checkIPCases(t *testing.T, cases []ipCase, wantInternal bool) {
	t.Helper()
	for _, c := range cases {
		if c.internal != wantInternal {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			if got := IsInternal(c.ip); got != wantInternal {
				t.Fatalf("IsInternal(%v) = %v, want %v", c.ip, got, wantInternal)
			}
		})
	}
}

func TestIsInternal(t *testing.T) {
	cases := []ipCase{
		{"loopback v4 127.0.0.1", net.ParseIP("127.0.0.1"), true},
		{"loopback v6 ::1", net.ParseIP("::1"), true},
		{"private 10.0.0.1", net.ParseIP("10.0.0.1"), true},
		{"private 172.16.0.1", net.ParseIP("172.16.0.1"), true},
		{"private 192.168.1.1", net.ParseIP("192.168.1.1"), true},
		{"unique-local fc00::1", net.ParseIP("fc00::1"), true},
		{"link-local v4 169.254.0.1", net.ParseIP("169.254.0.1"), true},
		{"link-local v6 fe80::1", net.ParseIP("fe80::1"), true},
		{"cloud instance-metadata 169.254.169.254", net.ParseIP("169.254.169.254"), true},
		{"CGNAT 100.64.0.1", net.ParseIP("100.64.0.1"), true},
		{"unspecified v4 0.0.0.0", net.ParseIP("0.0.0.0"), true},
		{"unspecified v6 ::", net.ParseIP("::"), true},
		{"multicast v4 224.0.0.1", net.ParseIP("224.0.0.1"), true},
		{"multicast v6 ff02::1", net.ParseIP("ff02::1"), true},
		{"mapped loopback ::ffff:127.0.0.1", net.ParseIP("::ffff:127.0.0.1"), true},
		{"mapped public ::ffff:8.8.8.8", net.ParseIP("::ffff:8.8.8.8"), false},
		{"public 8.8.8.8", net.ParseIP("8.8.8.8"), false},
		{"public 1.1.1.1", net.ParseIP("1.1.1.1"), false},
		{"public 2606:4700:4700::1111", net.ParseIP("2606:4700:4700::1111"), false},
		{"nil address", nil, true},
	}
	t.Run("internal addresses", func(t *testing.T) { checkIPCases(t, cases, true) })
	t.Run("external addresses", func(t *testing.T) { checkIPCases(t, cases, false) })
	t.Run("CGNAT not covered by stdlib IsPrivate", func(t *testing.T) {
		cg := net.ParseIP("100.64.0.1")
		if cg.IsPrivate() || !IsInternal(cg) {
			t.Fatalf("CGNAT IsPrivate=%v IsInternal=%v", cg.IsPrivate(), IsInternal(cg))
		}
	})
	t.Run("Reason agrees with IsInternal", func(t *testing.T) {
		for _, c := range cases {
			if IsInternal(c.ip) != (Reason(c.ip) != "") {
				t.Errorf("IsInternal(%v) disagrees with Reason(%q)", c.ip, Reason(c.ip))
			}
		}
	})
	t.Run("Reason text", func(t *testing.T) {
		if Reason(nil) != "nil address" || Reason(net.ParseIP("8.8.8.8")) != "" || Reason(net.ParseIP("169.254.169.254")) == "" {
			t.Error("Reason text mismatch")
		}
	})
	t.Run("hostname literals are not this predicate's concern", func(t *testing.T) {
		if ip := net.ParseIP("example.com"); ip != nil {
			t.Fatalf("net.ParseIP(example.com) = %v", ip)
		}
	})
}

func TestIsLoopbackAuthority(t *testing.T) {
	for _, c := range []struct {
		authority string
		want      bool
	}{
		{"localhost", true}, {"LOCALHOST:8080", true}, {"127.0.0.1", true}, {"127.0.0.1:8765", true},
		{"127.1.2.3:80", true}, {"[::1]:443", true}, {"::1", true}, {"10.0.0.1:80", false},
		{"192.168.1.1", false}, {"example.com:443", false}, {"localhost.evil.example", false}, {"", false}, {"[fe80::1]:80", false},
	} {
		if got := IsLoopbackAuthority(c.authority); got != c.want {
			t.Errorf("IsLoopbackAuthority(%q) = %v, want %v", c.authority, got, c.want)
		}
	}
}

func TestInternalTargetRefusalsAreMarked(t *testing.T) {
	for _, raw := range []string{"https://localhost/h", "https://db.internal/h", "https://127.0.0.1/h", "https://[::1]/h", "https://10.0.0.1/h"} {
		if err := CheckOutboundURL(raw, "test", false); !errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%q) = %v, want ErrInternalTarget", raw, err)
		}
	}
	for _, raw := range []string{"", "ftp://example.com/h", "https://user:pw@example.com/h", "https:///h"} {
		if err := CheckOutboundURL(raw, "test", false); err == nil || errors.Is(err, ErrInternalTarget) {
			t.Errorf("CheckOutboundURL(%q) = %v, want non-internal refusal", raw, err)
		}
	}
	if err := dialCheck("test")("tcp", "127.0.0.1:80", nil); !errors.Is(err, ErrInternalTarget) {
		t.Errorf("dial check = %v", err)
	}
}

func TestLoopbackGuardsAcceptAWildcardBind(t *testing.T) {
	for _, addr := range []string{"[::]:8090", "0.0.0.0:8090", ":8090"} {
		hosts, origins := LoopbackGuards(addr)
		joined := strings.Join(hosts, " ")
		if !strings.Contains(joined, "localhost:8090") || !strings.Contains(joined, "127.0.0.1:8090") || !HostAllowed("localhost:8090", hosts) || len(origins) == 0 {
			t.Errorf("LoopbackGuards(%q) = %v, %v", addr, hosts, origins)
		}
	}
	if hosts, _ := LoopbackGuards("192.168.1.10:8090"); len(hosts) != 1 || hosts[0] != "192.168.1.10:8090" {
		t.Errorf("explicit host = %v", hosts)
	}
}

func TestOriginAllowed(t *testing.T) {
	for _, c := range []struct {
		origin  string
		allowed []string
		want    bool
	}{
		{"", nil, true},
		{"https://App.example", nil, true},
		{"https://evil.example", nil, false},
		{"null", nil, false},
		{"https://evil.example", []string{"HTTPS://EVIL.example"}, true},
		{"https://evil.example", []string{"https://other.example"}, false},
	} {
		r := httptest.NewRequest(http.MethodPost, "http://app.example/rpc", nil)
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if got := OriginAllowed(r, c.allowed); got != c.want {
			t.Errorf("OriginAllowed(%q, %v) = %v, want %v", c.origin, c.allowed, got, c.want)
		}
	}
}

func TestGuardedTransportRefusesLoopback(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	dialCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if conn, err := GuardedTransport(false, "netguard-test").DialContext(dialCtx, "tcp", ln.Addr().String()); err == nil {
		_ = conn.Close()
		t.Fatal("guarded transport dialed loopback")
	}
	conn2, err := GuardedTransport(true, "netguard-test").DialContext(dialCtx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("allowPrivate transport failed: %v", err)
	}
	_ = conn2.Close()
}

func TestGuardPlainKeepsHTTP2(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Proto) }))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	guarded, ok := withDialer(&http.Transport{}, (&net.Dialer{}).DialContext)
	if !ok {
		t.Fatal("plain transport refused")
	}
	guarded.TLSClientConfig.InsecureSkipVerify = true
	resp, err := (&http.Client{Transport: guarded}).Get(srv.URL)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "HTTP/2.0" {
		t.Errorf("proto = %q, want HTTP/2.0", body)
	}
}

func TestGuardPlainRefusesCustomDialers(t *testing.T) {
	dial := func(context.Context, string, string) (net.Conn, error) { return nil, nil }
	plainDial := func(string, string) (net.Conn, error) { return nil, nil }
	for name, tr := range map[string]*http.Transport{
		"proxy":          {Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.internal:3128"})},
		"DialContext":    {DialContext: dial},
		"DialTLSContext": {DialTLSContext: dial},
		"Dial":           {Dial: plainDial},
		"DialTLS":        {DialTLS: plainDial},
	} {
		if guarded, ok := GuardPlainTransport(tr, "test"); ok || guarded != nil {
			t.Errorf("%s: guarded in place", name)
		}
	}
}

func TestGuardPlainTakesDefaultClone(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.MaxIdleConns = 7
	guarded, ok := GuardPlainTransport(tr, "test")
	if !ok || guarded.Proxy != nil || guarded.MaxIdleConns != 7 {
		t.Fatalf("clone failed: ok=%v proxy=%v maxIdle=%d", ok, guarded != nil && guarded.Proxy != nil, tr.MaxIdleConns)
	}
	if resp, err := (&http.Client{Transport: guarded}).Get(srv.URL); err == nil {
		_ = resp.Body.Close()
		t.Fatal("guarded clone reached loopback")
	}
}

func TestGuardPlainRefusesOwnNetDialer(t *testing.T) {
	for name, d := range map[string]*net.Dialer{
		"resolver":  {Resolver: &net.Resolver{PreferGo: true}},
		"localaddr": {LocalAddr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 5)}},
		"plain":     {},
	} {
		if _, ok := GuardPlainTransport(&http.Transport{DialContext: d.DialContext}, "test"); ok {
			t.Errorf("%s: custom net.Dialer swapped", name)
		}
	}
}

func TestGuardPlainBlocksLoopback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	guarded, ok := GuardPlainTransport(&http.Transport{}, "test")
	if !ok {
		t.Fatal("plain transport refused")
	}
	if resp, err := (&http.Client{Transport: guarded}).Get(srv.URL); err == nil {
		_ = resp.Body.Close()
		t.Fatal("guarded clone reached loopback")
	}
}

func TestGuardPlainKeepsHTTP1Config(t *testing.T) {
	guarded, ok := withDialer(&http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}}, (&net.Dialer{}).DialContext)
	if !ok || guarded.ForceAttemptHTTP2 {
		t.Fatalf("ok=%v ForceAttemptHTTP2=%v", ok, guarded != nil && guarded.ForceAttemptHTTP2)
	}
}

func TestSweepCheckOutboundURLRefusals(t *testing.T) {
	for _, raw := range []string{
		"", "ftp://example.com/x", "http://", "https://user:pw@example.com/x",
		"http://localhost/x", "http://LocalHost:8080/x", "http://app.localhost/x",
		"http://metadata.google.internal/x", "http://svc.cluster.INTERNAL/x",
		"http://127.0.0.1/x", "http://[::1]/x", "http://169.254.169.254/latest",
		"http://10.0.0.1/x", "http://[64:ff9b::a9fe:a9fe]/x", "http://:8080/x",
	} {
		if err := CheckOutboundURL(raw, "probe", false); err == nil || !strings.HasPrefix(err.Error(), "probe: ") {
			t.Errorf("CheckOutboundURL(%q) = %v", raw, err)
		}
	}
	for _, raw := range []string{"https://93.184.216.34/hook", "http://8.8.8.8:8080/x"} {
		if err := CheckOutboundURL(raw, "probe", false); err != nil {
			t.Errorf("CheckOutboundURL(%q) = %v", raw, err)
		}
	}
	for _, raw := range []string{"http://localhost/x", "http://127.0.0.1/x", "http://a.internal/x", "http://10.0.0.5:8080/x", "http://[::1]:9000/x"} {
		if err := CheckOutboundURL(raw, "probe", true); err != nil {
			t.Errorf("allowPrivate(%q) = %v", raw, err)
		}
	}
	for _, raw := range []string{"ftp://localhost/x", "http://u:p@localhost/x", "http://", "http://:8080/x"} {
		if CheckOutboundURL(raw, "probe", true) == nil {
			t.Errorf("allowPrivate accepted %q", raw)
		}
	}
}

func hangingResolver(t *testing.T) {
	t.Helper()
	prev := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	t.Cleanup(func() { net.DefaultResolver = prev })
}

func TestSweepCheckOutboundURLLookupBounded(t *testing.T) {
	hangingResolver(t)
	start := time.Now()
	if err := CheckOutboundURL("https://hangs.example.test/x", "probe", false); err != nil {
		t.Fatalf("hanging lookup refused: %v", err)
	}
	if d := time.Since(start); d > lookupTimeout+time.Second {
		t.Fatalf("waited %s > %s", d, lookupTimeout)
	}
}

type countRT struct{ calls int }

func (c *countRT) RoundTrip(*http.Request) (*http.Response, error) {
	c.calls++
	return nil, context.Canceled
}

func TestSweepGuardRoundTripperShapes(t *testing.T) {
	if tr, ok := GuardRoundTripper(nil, "probe").(*http.Transport); !ok || tr.Proxy != nil || tr.DialContext == nil {
		t.Fatalf("nil -> %T", GuardRoundTripper(nil, "probe"))
	}
	plain := &http.Transport{MaxIdleConns: 7}
	if got, ok := GuardRoundTripper(plain, "probe").(*http.Transport); !ok || got == plain || got.MaxIdleConns != 7 || plain.DialContext != nil {
		t.Fatalf("plain clone mismatch: %T", got)
	}
	proxied := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.test:3128"})}
	if g, ok := GuardRoundTripper(proxied, "probe").(*ResolveGuard); !ok || g.Inner != http.RoundTripper(proxied) {
		t.Fatal("proxied transport not wrapped")
	}
	inner := &countRT{}
	rt := GuardRoundTripper(inner, "probe")
	for _, target := range []string{"http://127.0.0.1:1/x", "http://[::ffff:169.254.169.254]/x"} {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		if _, err := rt.RoundTrip(req); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("ResolveGuard let %s through: %v", target, err)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, "http://8.8.8.8/x", nil)
	_, _ = rt.RoundTrip(req)
	if inner.calls != 1 {
		t.Fatalf("inner calls = %d, want 1", inner.calls)
	}
}

func TestSweepDialCheckRefusesUnresolvedAndInternal(t *testing.T) {
	check := dialCheck("probe")
	for _, addr := range []string{"example.com:443", "not-an-ip", "127.0.0.1:80", "[::1]:443"} {
		if check("tcp", addr, nil) == nil {
			t.Errorf("dialCheck accepted %q", addr)
		}
	}
	if err := check("tcp", "8.8.8.8:443", nil); err != nil {
		t.Errorf("dialCheck refused public: %v", err)
	}
}

func TestSweepLoopbackAuthorityBracketsWithoutPort(t *testing.T) {
	for _, a := range []string{"[::1]", "[LOCALHOST]"} {
		if !IsLoopbackAuthority(a) {
			t.Errorf("IsLoopbackAuthority(%q) = false", a)
		}
	}
}

func TestSweepOriginWithoutHostRefusedOnHostlessRequest(t *testing.T) {
	r, _ := http.NewRequest(http.MethodPost, "/x", nil)
	r.Host = ""
	for _, o := range []string{"null", "file://", "https://"} {
		r.Header.Set("Origin", o)
		if OriginAllowed(r, nil) {
			t.Errorf("Origin %q admitted on hostless request", o)
		}
	}
}

func stubResolver(t *testing.T, addrs map[string]string) {
	t.Helper()
	prev := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go serveStubDNS(server, addrs)
		return client, nil
	}}
	t.Cleanup(func() { net.DefaultResolver = prev })
}

func buildStubDNSResp(q dnsmessage.Message, addrs map[string]string) ([]byte, error) {
	qq := q.Questions[0]
	resp := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, Authoritative: true}, Questions: q.Questions}
	ip, ok := addrs[strings.TrimSuffix(qq.Name.String(), ".")]
	if !ok {
		resp.RCode = dnsmessage.RCodeNameError
	} else if qq.Type == dnsmessage.TypeA {
		var a [4]byte
		copy(a[:], net.ParseIP(ip).To4())
		resp.Answers = []dnsmessage.Resource{{
			Header: dnsmessage.ResourceHeader{Name: qq.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
			Body:   &dnsmessage.AResource{A: a},
		}}
	}
	return resp.Pack()
}

func serveStubDNS(c net.Conn, addrs map[string]string) {
	defer c.Close()
	for {
		var n [2]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			return
		}
		buf := make([]byte, binary.BigEndian.Uint16(n[:]))
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		var q dnsmessage.Message
		if q.Unpack(buf) != nil || len(q.Questions) == 0 {
			return
		}
		out, err := buildStubDNSResp(q, addrs)
		if err != nil {
			return
		}
		binary.BigEndian.PutUint16(n[:], uint16(len(out)))
		if _, err := c.Write(append(n[:], out...)); err != nil {
			return
		}
	}
}

func TestSweepResolvedNamesAreCheckedByAddress(t *testing.T) {
	stubResolver(t, map[string]string{"evil.example.test": "10.1.2.3", "ok.example.test": "8.8.8.8"})
	if err := CheckOutboundURL("https://evil.example.test/x", "probe", false); err == nil || !strings.HasPrefix(err.Error(), "probe: ") {
		t.Fatalf("private name accepted: %v", err)
	}
	if err := CheckOutboundURL("https://ok.example.test/x", "probe", false); err != nil {
		t.Fatalf("public name refused: %v", err)
	}
	if err := CheckOutboundURL("http://%zz/x", "probe", false); err == nil || !strings.Contains(err.Error(), "parse URL") {
		t.Fatalf("unparsable URL: %v", err)
	}
	inner := &countRT{}
	g := &ResolveGuard{Inner: inner, Prefix: "probe"}
	for _, target := range []string{"http://evil.example.test/x", "http://missing.example.test/x"} {
		req, _ := http.NewRequest(http.MethodGet, target, nil)
		if _, err := g.RoundTrip(req); err == nil || !strings.HasPrefix(err.Error(), "probe: ") {
			t.Fatalf("ResolveGuard let %s through: %v", target, err)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, "http://ok.example.test/x", nil)
	_, _ = g.RoundTrip(req)
	if inner.calls != 1 {
		t.Fatalf("inner calls = %d, want 1", inner.calls)
	}
}
