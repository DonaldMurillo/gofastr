package webbotauth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type testTLSServer struct {
	srv     *httptest.Server
	pool    *x509.CertPool
	mu      sync.Mutex
	handler http.HandlerFunc
}

func (s *testTLSServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	h := s.handler
	s.mu.Unlock()
	if h == nil {
		http.NotFound(w, r)
		return
	}
	h(w, r)
}

func startTLSServer(t *testing.T, h http.HandlerFunc) *testTLSServer {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "*.test"},
		DNSNames:     []string{"*.test", "*.slow.test", "test", "signature-agent.test", "localhost"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	s := &testTLSServer{pool: pool, handler: h}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}}
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

func resolverForServer(t *testing.T, srv *testTLSServer) *directoryResolver {
	t.Helper()
	tr := guardedTransport(true)
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{RootCAs: srv.pool}
	addr := srv.srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
	res := newDirectoryResolver(nil)
	res.client = &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return res
}

func freshWindow() string {
	now := time.Now().Unix()
	return "created=" + strconv.FormatInt(now, 10) + ";expires=" + strconv.FormatInt(now+60, 10)
}

func saturateDNS(t *testing.T) {
	t.Helper()
	for range maxConcurrentLookups {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxConcurrentLookups {
			<-dnsSem
		}
	})
}

func signedOver(t *testing.T) func(r *http.Request, component, value string) Result {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	res, _ := directoryServer(t, "bot.example", fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q,"use":"sig"}]}`, x))
	now := time.Unix(1735689600, 0)
	ver := testVerifier(res, now, false)
	return func(r *http.Request, component, value string) Result {
		params := fmt.Sprintf(`("@authority" %s "signature-agent";key="sig1");created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`,
			component, now.Unix(), now.Unix()+60, okpThumbprint("Ed25519", "OKP", x))
		base := "\"@authority\": app.example\n" + component + ": " + value + "\n" +
			"\"signature-agent\";key=\"sig1\": \"https://bot.example\"\n\"@signature-params\": " + params
		r.Host = "app.example"
		r.Header.Set("Signature-Agent", `sig1="https://bot.example"`)
		r.Header.Set("Signature-Input", "sig1="+params)
		r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(base)))+":")
		return ver.VerifyRequest(r)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type signedAgent struct{ x, params, sig string }

func newSignedAgent(t *testing.T) signedAgent {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	params := fmt.Sprintf(`("@authority" "signature-agent";key="sig1");created=1735689600;expires=1735689660;keyid=%q;alg="ed25519";tag="web-bot-auth"`,
		okpThumbprint("Ed25519", "OKP", x))
	sig := ed25519.Sign(priv, []byte("\"@authority\": app.example\n\"signature-agent\";key=\"sig1\": \"https://1.1.1.1\"\n\"@signature-params\": "+params))
	return signedAgent{x: x, params: params, sig: base64.StdEncoding.EncodeToString(sig)}
}

func (a signedAgent) send(ctx context.Context, h http.Handler) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	go func() {
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/orders", nil)
		r.Host = "app.example"
		r.Header.Set("Signature-Agent", `sig1="https://1.1.1.1"`)
		r.Header.Set("Signature-Input", "sig1="+a.params)
		r.Header.Set("Signature", "sig1=:"+a.sig+":")
		h.ServeHTTP(rec, r)
	}()
	return rec
}

func (a signedAgent) directory(stallFirst bool) http.RoundTripper {
	keys := directoryOf(fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q}]}`, a.x))
	fetches := 0
	return roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if fetches++; stallFirst && fetches == 1 {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		return keys(r)
	})
}

func directoryOf(body string) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK, Request: r,
			Header: http.Header{"Content-Type": {"application/json"}},
			Body:   io.NopCloser(strings.NewReader(body)),
		}, nil
	}
}

type mutableDirectory struct {
	srv  *testTLSServer
	body atomic.Value
	fail atomic.Bool
	hits atomic.Int32
}

func newMutableDirectory(t *testing.T, body string) *mutableDirectory {
	md := &mutableDirectory{}
	md.body.Store(body)
	md.srv = startTLSServer(t, func(w http.ResponseWriter, r *http.Request) {
		md.hits.Add(1)
		if md.fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, md.body.Load().(string))
	})
	return md
}

func (md *mutableDirectory) resolver(t *testing.T) *directoryResolver {
	t.Helper()
	return resolverForServer(t, md.srv)
}

func TestParseAgentRef_SchemeAndShapeRules(t *testing.T) {
	cases := []struct {
		raw  string
		typ  discoveryType
		want string
	}{
		{"https://agent.example", discoveryDirectory, ""},
		{"https://agent.example/", discoveryDirectory, ""},
		{"https://agent.example/jwks.json", discoveryJWKS, ""},
		{"http://agent.example", discoveryDirectory, "scheme must be https"},
		{"file:///etc/passwd", discoveryDirectory, "scheme must be https"},
		{"https://agent.example/keys", discoveryDirectory, "must be an origin"},
		{"https://agent.example?q=1", discoveryDirectory, "query or fragment"},
		{"https://user:pw@agent.example", discoveryDirectory, "userinfo"},
		{"https://agent.example", "cimd", "unsupported signature-agent discovery type"},
	}
	for _, tc := range cases {
		_, err := parseAgentRef(t.Context(), tc.raw, tc.typ)
		if tc.want == "" && err != nil {
			t.Errorf("parseAgentRef(%q, %q): unexpected error %v", tc.raw, tc.typ, err)
		}
		if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("parseAgentRef(%q, %q): got %v, want %q", tc.raw, tc.typ, err, tc.want)
		}
	}
	ref, err := parseAgentRef(t.Context(), "https://Agent.Example", discoveryDirectory)
	if err != nil || ref.identifier != "https://agent.example"+directoryWellKnown {
		t.Fatalf("ref=%+v err=%v", ref, err)
	}
}

func TestCheckHostPublic_RefusesInternal(t *testing.T) {
	for _, h := range []string{
		"localhost", "foo.localhost", "svc.internal", "metadata.google.internal",
		"127.0.0.1", "169.254.169.254", "10.0.0.1", "192.168.1.1", "172.16.0.1",
		"100.64.0.1", "::1", "fe80::1", "fd00::1", "::ffff:127.0.0.1",
		"64:ff9b::a9fe:a9fe", "64:ff9b:1:a9fe:a9:fe00::", "2002:7f00:1::",
	} {
		if err := checkHostPublic(t.Context(), h); err == nil {
			t.Errorf("checkHostPublic(%q) = nil, want refusal", h)
		}
	}
	if err := checkHostPublic(t.Context(), "8.8.8.8"); err != nil {
		t.Errorf("checkHostPublic(8.8.8.8) = %v", err)
	}
}

func TestDialGuard_RefusesInternalDial(t *testing.T) {
	srv := startTLSServer(t, func(http.ResponseWriter, *http.Request) {
		t.Error("guarded transport reached internal server")
	})
	res := newDirectoryResolver(nil)
	res.client = &http.Client{Transport: guardedTransport(false)}
	ref := &agentRef{identifier: srv.srv.URL, fetchURL: srv.srv.URL, typ: discoveryJWKS}
	if _, err := res.resolve(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "not allowed") {
		t.Fatalf("err = %v, want netguard refusal", err)
	}
}

func TestFetch_SizeCap(t *testing.T) {
	big := `{"keys":[` + strings.Repeat(`{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"},`, 12000) + `]}`
	md := newMutableDirectory(t, big)
	ref := &agentRef{identifier: "https://big.test/jwks", fetchURL: md.srv.srv.URL + "/jwks", typ: discoveryJWKS}
	if _, err := md.resolver(t).resolve(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("err = %v, want size cap failure", err)
	}
}

func TestFetch_WallClockTimeout(t *testing.T) {
	srv := startTLSServer(t, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Second)
		fmt.Fprint(w, `{"keys":[]}`)
	})
	ref := &agentRef{identifier: "https://slow.test/jwks", fetchURL: srv.srv.URL, typ: discoveryJWKS}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := resolverForServer(t, srv).resolve(ctx, ref); err == nil || time.Since(start) > time.Second {
		t.Fatalf("err=%v elapsed=%s", err, time.Since(start))
	}
}

func TestFetch_DoesNotFollowRedirects(t *testing.T) {
	var hop2Hits, redirects atomic.Int32
	srv := startTLSServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jwks":
			redirects.Add(1)
			w.Header().Set("Location", "/hop2")
			w.WriteHeader(http.StatusFound)
		case "/hop2":
			hop2Hits.Add(1)
			fmt.Fprint(w, `{"keys":[]}`)
		default:
			http.NotFound(w, r)
		}
	})
	ref := &agentRef{identifier: "https://redir.test/jwks", fetchURL: srv.srv.URL + "/jwks", typ: discoveryJWKS}
	if _, err := resolverForServer(t, srv).resolve(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "status 302") {
		t.Fatalf("err = %v, want status 302", err)
	}
	if hop2Hits.Load() != 0 || redirects.Load() != 1 {
		t.Errorf("hop2=%d redirects=%d", hop2Hits.Load(), redirects.Load())
	}
}

func TestFetch_Non200AndContentType(t *testing.T) {
	md := newMutableDirectory(t, `{"keys":[]}`)
	md.fail.Store(true)
	ref := &agentRef{identifier: "https://failing.test/x", fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
	if _, err := md.resolver(t).resolve(context.Background(), ref); err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Fatalf("err = %v, want status 500", err)
	}
	srv := startTLSServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<html>not a directory</html>`)
	})
	ref2 := &agentRef{identifier: "https://html.test/x", fetchURL: srv.srv.URL, typ: discoveryJWKS}
	if _, err := resolverForServer(t, srv).resolve(context.Background(), ref2); err == nil || !strings.Contains(err.Error(), "content type") {
		t.Fatalf("err = %v, want content-type refusal", err)
	}
}

func TestNegativeCache_PreventsRefetchStorm(t *testing.T) {
	md := newMutableDirectory(t, `{"keys":[]}`)
	md.fail.Store(true)
	res := md.resolver(t)
	ref := &agentRef{identifier: "https://down.test/x", fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
	for range 5 {
		if _, err := res.resolve(context.Background(), ref); err == nil {
			t.Fatal("failing directory resolved")
		}
	}
	if md.hits.Load() != 1 {
		t.Errorf("hits = %d, want 1", md.hits.Load())
	}
}

func TestCacheEviction_JunkURLsCannotEvictRealKeys(t *testing.T) {
	md := newMutableDirectory(t, `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`)
	res := md.resolver(t)
	res.neg.max = 8
	real := &agentRef{identifier: "https://real.test/x", fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
	if _, err := res.resolve(context.Background(), real); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		junk := &agentRef{identifier: fmt.Sprintf("https://junk%d.test/x", i), fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
		md.fail.Store(true)
		_, _ = res.resolve(context.Background(), junk)
		md.fail.Store(false)
	}
	before := md.hits.Load()
	if _, err := res.resolve(context.Background(), real); err != nil || md.hits.Load() != before {
		t.Fatalf("real entry evicted: err=%v hits %d->%d", err, before, md.hits.Load())
	}
}

func TestRotation_RemovedKeyStopsVerifyingAfterTTL(t *testing.T) {
	const xA = "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"
	const xB = "nAbx7kkSTy1igV4dw4JYVxmU0RgsYy7cYK6WVz0IP2Q"
	md := newMutableDirectory(t, `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"`+xA+`","use":"sig"}]}`)
	res := md.resolver(t)
	now := time.Now()
	res.now = func() time.Time { return now }
	ref := &agentRef{identifier: "https://rot.test/x", fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
	set1, err := res.resolve(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	thumbA, thumbB := okpThumbprint("Ed25519", "OKP", xA), okpThumbprint("Ed25519", "OKP", xB)
	if set1.selectKey(thumbA, now) == nil {
		t.Fatal("key A not selectable before rotation")
	}
	hits := md.hits.Load()
	_, _ = res.resolve(context.Background(), ref)
	if md.hits.Load() != hits {
		t.Error("fresh cache entry caused refetch")
	}
	md.body.Store(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + xB + `","use":"sig"}]}`)
	now = now.Add(25 * time.Hour)
	set2, err := res.resolve(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	if set2.selectKey(thumbA, now) != nil || set2.selectKey(thumbB, now) == nil {
		t.Error("rotation did not replace cached key set")
	}
}

func TestFetchFailure_DoesNotEvictCachedKeys(t *testing.T) {
	const xA = "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"
	md := newMutableDirectory(t, `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"`+xA+`","use":"sig"}]}`)
	res := md.resolver(t)
	now := time.Now()
	res.now = func() time.Time { return now }
	ref := &agentRef{identifier: "https://out.test/x", fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
	if _, err := res.resolve(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	md.fail.Store(true)
	now = now.Add(2 * time.Hour)
	set, err := res.resolve(context.Background(), ref)
	if err != nil || set.selectKey(okpThumbprint("Ed25519", "OKP", xA), now) == nil {
		t.Fatalf("stale entry not served during outage: err=%v", err)
	}
}

func TestSweepCanceledRefreshSetsNoBackoff(t *testing.T) {
	md := newMutableDirectory(t, `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`)
	res := md.resolver(t)
	now := time.Now()
	res.now = func() time.Time { return now }
	ref := &agentRef{identifier: "https://leaver.test/x", fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
	if _, err := res.resolve(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	md.fail.Store(true)
	now = now.Add(2 * time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = res.resolve(ctx, ref)
	before := md.hits.Load()
	if _, err := res.resolve(context.Background(), ref); err != nil || md.hits.Load() != before+1 {
		t.Fatalf("canceled caller set refetch backoff: err=%v hits %d->%d", err, before, md.hits.Load())
	}
}

func TestResolveCoalesces_ConcurrentFetches(t *testing.T) {
	release := make(chan struct{})
	var started sync.WaitGroup
	var hits atomic.Int32
	started.Add(1)
	srv := startTLSServer(t, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		started.Done()
		<-release
		fmt.Fprint(w, `{"keys":[]}`)
	})
	res := resolverForServer(t, srv)
	ref := &agentRef{identifier: "https://burst.test/x", fetchURL: srv.srv.URL, typ: discoveryJWKS}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { _, _ = res.resolve(context.Background(), ref) })
	}
	started.Wait()
	close(release)
	wg.Wait()
	if hits.Load() != 1 {
		t.Errorf("hits = %d, want 1", hits.Load())
	}
}

func TestResponseTTL_Clamping(t *testing.T) {
	now := time.Now()
	h := http.Header{}
	h.Set("Cache-Control", "max-age=1")
	if d, ok := responseTTL(h, now); !ok || d != minPositiveTTL {
		t.Errorf("max-age=1 -> %v (ok=%v), want %v", d, ok, minPositiveTTL)
	}
	h.Set("Cache-Control", "max-age=99999999")
	if d, _ := responseTTL(h, now); d != maxPositiveTTL {
		t.Errorf("huge max-age -> %v, want %v", d, maxPositiveTTL)
	}
	h.Del("Cache-Control")
	if _, ok := responseTTL(h, now); ok {
		t.Error("no caching headers should report ok=false")
	}
}

func TestResponseTTLReadsEveryCacheControlLine(t *testing.T) {
	h := http.Header{"Cache-Control": {"public", "max-age=600"}}
	if d, ok := responseTTL(h, time.Now()); !ok || d != clampTTL(600*time.Second) {
		t.Fatalf("ttl = %v (ok=%v), want clamped 600s", d, ok)
	}
}

func TestResponseTTLHugeMaxAgeClampsToCeiling(t *testing.T) {
	now := time.Now()
	for _, v := range []string{"18446744074", "9223372037", "99999999999999"} {
		h := http.Header{"Cache-Control": {"public, max-age=" + v}}
		if d, ok := responseTTL(h, now); !ok || d != maxPositiveTTL {
			t.Errorf("max-age=%s: ttl=%s ok=%v, want %s", v, d, ok, maxPositiveTTL)
		}
	}
}

func TestKeyCountCap(t *testing.T) {
	items := make([]string, 33)
	for i := range items {
		items[i] = `{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"}`
	}
	if _, err := parseJWKS([]byte(`{"keys":[` + strings.Join(items, ",") + `]}`)); err == nil || !strings.Contains(err.Error(), "cap") {
		t.Fatalf("33-key JWKS accepted: %v", err)
	}
}

func TestJWKMalformedFieldsRefused(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	key := func(extra string) []byte {
		return []byte(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":"` + x + `"` + extra + `}]}`)
	}
	for _, extra := range []string{`,"use":[]`, `,"alg":false`, `,"kid":5`, `,"use":null`} {
		if _, err := parseJWKS(key(extra)); err == nil {
			t.Errorf("parseJWKS(%s) accepted", extra)
		}
	}
	if set, err := parseJWKS(key(`,"use":"sig","alg":"EdDSA","kid":"k1"`)); err != nil || len(set.keys) != 1 {
		t.Fatalf("well-formed key: set=%v err=%v", set, err)
	}
	if set, err := parseJWKS(key(`,"use":"enc"`)); err != nil || len(set.keys) != 0 {
		t.Fatalf("use=enc: set=%v err=%v", set, err)
	}
	if _, err := parseJWKS(key(`,"alg":1`)); err == nil || !strings.Contains(err.Error(), "alg") {
		t.Fatalf("error must name field: %v", err)
	}
	if set, err := parseJWKS([]byte(`{"keys":[{"kty":"RSA","use":[]}]}`)); err != nil || len(set.keys) != 0 {
		t.Fatalf("foreign key type: set=%v err=%v", set, err)
	}
}

func TestUnknownCurveLeavesTheOtherKeysUsable(t *testing.T) {
	agent := newSignedAgent(t)
	for _, other := range []string{
		`{"kty":"OKP","crv":"X25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"enc"}`,
		`{"kty":"OKP","crv":"Ed448","x":"X9dEm1m0Yf0s54fsYWrUah2hNCSFpw4fig6nXYDpZ3jt8SR2m0bHBhvWeD3x5Q9s0foavq_oJWGA"}`,
		`{"kty":"OKP","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"}`,
	} {
		synctest.Test(t, func(t *testing.T) {
			res := newDirectoryResolver(nil)
			res.client.Transport = directoryOf(fmt.Sprintf(`{"keys":[%s,{"kty":"OKP","crv":"Ed25519","x":%q}]}`, other, agent.x))
			h := testVerifier(res, time.Unix(1735689600, 0), true).Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			}))
			rec := agent.send(t.Context(), h)
			synctest.Wait()
			if rec.Code != http.StatusNoContent {
				t.Errorf("with %s: got %d %s, want 204", other, rec.Code, rec.Body)
			}
		})
	}
}

func TestCheckHostPublic_LookupsAreBounded(t *testing.T) {
	saturateDNS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := checkHostPublic(ctx, "example.test")
	if err == nil || !strings.Contains(err.Error(), "resolver busy") || time.Since(start) > time.Second {
		t.Fatalf("err=%v elapsed=%s", err, time.Since(start))
	}
}

func TestCheckHostPublic_LiteralIPSkipsTheLookupBudget(t *testing.T) {
	saturateDNS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := checkHostPublic(ctx, "169.254.169.254"); err == nil || strings.Contains(err.Error(), "resolver busy") {
		t.Fatalf("link-local literal err=%v", err)
	}
	if err := checkHostPublic(ctx, "93.184.216.34"); err != nil {
		t.Errorf("public literal refused: %v", err)
	}
}

func TestAgentRefRefusesEmptyAndAltHosts(t *testing.T) {
	saturateDNS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	for _, tc := range []struct{ name, raw string }{
		{"port-only empty host", "https://:443"},
		{"trailing-dot internal name", "https://metadata.google.internal."},
		{"decimal loopback", "https://2130706433"},
		{"octal loopback", "https://0177.0.0.1"},
		{"ambiguous leading-zero 010", "https://010.0.0.1"},
		{"ambiguous leading-zero 0127", "https://0127.0.0.1"},
		{"IPv6 zone link-local", "https://[fe80::1%25eth0]"},
		{"unicode fullwidth localhost", "https://\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54"},
	} {
		if _, err := parseAgentRef(ctx, tc.raw, discoveryDirectory); err == nil || strings.Contains(err.Error(), "resolver busy") {
			t.Errorf("parseAgentRef(%s=%q) err=%v", tc.name, tc.raw, err)
		}
	}
}

func TestLegacyPublicHostStillResolves(t *testing.T) {
	saturateDNS(t)
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := checkHostPublic(ctx, "0xdeadbeef"); !errors.Is(err, ErrResolverBusy) {
		t.Errorf("checkHostPublic(0xdeadbeef) = %v, want ErrResolverBusy", err)
	}
	if err := checkHostPublic(ctx, "93.184.216.34"); err != nil {
		t.Errorf("checkHostPublic(canonical public IP) = %v", err)
	}
}

func TestSlowOriginLeavesSlotsForOthers(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var slowHits, refused atomic.Int32
	srv := startTLSServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "fast.test" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"keys":[]}`)
			return
		}
		slowHits.Add(1)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	res := resolverForServer(t, srv)
	for i := range maxConcurrentFetches {
		u := fmt.Sprintf("https://a%d.slow.test/jwks?v=%d", i, i)
		ref := &agentRef{identifier: u, fetchURL: u, typ: discoveryJWKS}
		go func() {
			if _, err := res.resolve(context.Background(), ref); errors.Is(err, ErrResolverBusy) {
				refused.Add(1)
			}
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for slowHits.Load()+refused.Load() < maxConcurrentFetches && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := slowHits.Load(); got > maxFetchesPerSite {
		t.Errorf("one site holds %d fetches; want <= %d", got, maxFetchesPerSite)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	fast := &agentRef{identifier: "https://fast.test/jwks", fetchURL: "https://fast.test/jwks", typ: discoveryJWKS}
	if _, err := res.resolve(ctx, fast); err != nil {
		t.Fatalf("fast.test starved: %v", err)
	}
}

func TestFetchSlotWaitIsBounded(t *testing.T) {
	res := newDirectoryResolver(nil)
	res.slotWait = 50 * time.Millisecond
	for range cap(res.sem) {
		res.sem <- struct{}{}
	}
	ref := &agentRef{identifier: "https://busy.test/jwks", fetchURL: "https://busy.test/jwks", typ: discoveryJWKS}
	done := make(chan error, 1)
	go func() { _, err := res.resolve(context.Background(), ref); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrResolverBusy) {
			t.Fatalf("err = %v, want ErrResolverBusy", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("fetch waited for slot without bound")
	}
	if _, ok := res.neg.get(ref.identifier); ok {
		t.Error("busy resolver negative-cached identifier")
	}
}

func TestBusyKeyFetchIsRetryable(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
	res.slotWait = 10 * time.Millisecond
	for range cap(res.sem) {
		res.sem <- struct{}{}
	}
	r := v.Request.toHTTPRequest(t)
	r.Header.Set("Signature-Input", v.SignatureInput)
	r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
	if got := testVerifier(res, time.Now(), false).VerifyRequest(r); got.Outcome != OutcomeUnverified || !got.Retryable {
		t.Fatalf("got %s retryable=%v (%s)", got.Outcome, got.Retryable, got.Reason)
	}
}

func TestFailedRefreshBacksOff(t *testing.T) {
	md := newMutableDirectory(t, `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`)
	res := md.resolver(t)
	now := time.Now()
	res.now = func() time.Time { return now }
	ref := &agentRef{identifier: "https://outage.test/x", fetchURL: md.srv.srv.URL, typ: discoveryJWKS}
	if _, err := res.resolve(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	md.fail.Store(true)
	now = now.Add(2 * time.Hour)
	for range 5 {
		if _, err := res.resolve(context.Background(), ref); err != nil {
			t.Fatalf("stale entry not served: %v", err)
		}
	}
	if got := md.hits.Load(); got != 2 {
		t.Fatalf("hits = %d, want 2", got)
	}
	now = now.Add(res.negativeTTL + time.Second)
	if _, err := res.resolve(context.Background(), ref); err != nil || md.hits.Load() != 3 {
		t.Fatalf("after backoff: err=%v hits=%d", err, md.hits.Load())
	}
}

func TestSlowTrailingDotCannotStarveSlots(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var slowHits atomic.Int32
	done := make(chan struct{}, maxConcurrentFetches)
	srv := startTLSServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "fast.test" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"keys":[]}`)
			return
		}
		slowHits.Add(1)
		done <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	res := resolverForServer(t, srv)
	res.slotWait = 80 * time.Millisecond
	for i := range maxConcurrentFetches {
		u := fmt.Sprintf("https://a%d.slow.test./jwks?v=%d", i, i)
		ref := &agentRef{identifier: u, fetchURL: u, typ: discoveryJWKS}
		go func() {
			if _, err := res.resolve(context.Background(), ref); errors.Is(err, ErrResolverBusy) {
				done <- struct{}{}
			}
		}()
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for range maxConcurrentFetches {
		select {
		case <-done:
		case <-timer.C:
			t.Fatal("timed out waiting for slow fetches")
		}
	}
	if got := slowHits.Load(); got > maxFetchesPerSite {
		t.Errorf("trailing-dot subdomains hold %d slots, want <= %d", got, maxFetchesPerSite)
	}
	fast := &agentRef{identifier: "https://fast.test/jwks", fetchURL: "https://fast.test/jwks", typ: discoveryJWKS}
	if _, err := res.resolve(context.Background(), fast); err != nil {
		t.Errorf("fast.test starved: %v", err)
	}
}

func runSharedFetchCase(t *testing.T, agent signedAgent, leave func(*directoryResolver, context.CancelFunc), slots int) {
	synctest.Test(t, func(t *testing.T) {
		res := newDirectoryResolver(nil)
		res.client.Transport = agent.directory(slots == 0)
		for range slots {
			res.sem <- struct{}{}
		}
		h := testVerifier(res, time.Unix(1735689600, 0), true).Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		first := agent.send(ctx, h)
		synctest.Wait()
		second := agent.send(t.Context(), h)
		synctest.Wait()
		leave(res, cancel)
		synctest.Wait()
		if first.Code != http.StatusForbidden {
			t.Errorf("first caller got %d, want 403", first.Code)
		}
		if second.Code != http.StatusNoContent {
			t.Fatalf("second caller got %d %s, want 204", second.Code, second.Body)
		}
	})
}

func TestSharedFetchOutlivesItsFirstCaller(t *testing.T) {
	agent := newSignedAgent(t)
	cases := []struct {
		name  string
		leave func(*directoryResolver, context.CancelFunc)
		slots int
	}{
		{"hangs up while waiting for a fetch slot", func(res *directoryResolver, cancel context.CancelFunc) { cancel(); synctest.Wait(); <-res.sem }, maxConcurrentFetches},
		{"runs out of time mid-fetch", func(*directoryResolver, context.CancelFunc) { time.Sleep(time.Second) }, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runSharedFetchCase(t, agent, tc.leave, tc.slots) })
	}
}

func TestLateWaiterTakesTheKeysAnotherFetched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		res := newDirectoryResolver(nil)
		res.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("second fetch") })
		ref := &agentRef{identifier: "https://1.1.1.1", fetchURL: "https://1.1.1.1/keys"}
		left := &fetchCall{done: make(chan struct{}), abandoned: true}
		res.inflight[ref.identifier] = left
		var set *jwkSet
		var err error
		go func() { set, err = res.resolve(t.Context(), ref) }()
		synctest.Wait()
		res.mu.Lock()
		delete(res.inflight, ref.identifier)
		res.mu.Unlock()
		res.pos.put(ref.identifier, &cacheEntry{keys: []jwk{{}}, expiresAt: res.now().Add(time.Hour)})
		close(left.done)
		synctest.Wait()
		if err != nil || set == nil || len(set.keys) != 1 {
			t.Fatalf("resolve = %v, %v; want cached keys", set, err)
		}
	})
}

func TestEndedCallerStartsNoFetch(t *testing.T) {
	res := newDirectoryResolver(nil)
	fetches := 0
	res.client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) { fetches++; return nil, errors.New("fetched") })
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for i := range 40 {
		id := fmt.Sprintf("https://1.1.1.1/%d", i)
		if _, err := res.resolve(ctx, &agentRef{identifier: id, fetchURL: id}); !errors.Is(err, context.Canceled) {
			t.Errorf("resolve = %v, want context.Canceled", err)
		}
	}
	if fetches != 0 {
		t.Errorf("%d of 40 canceled callers started a fetch", fetches)
	}
}
