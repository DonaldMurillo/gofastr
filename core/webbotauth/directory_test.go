package webbotauth

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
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
	res.checkHost = nil
	res.client = &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return res
}

func dummyEd25519SigHeader(label string) string {
	return label + "=:" + base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize)) + ":"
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

func TestCachedBotBypassesDNSUnderSaturation(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
	ver := testVerifier(res, time.Now(), false)

	makeReq := func() *http.Request {
		r := v.Request.toHTTPRequest(t)
		r.Header.Set("Signature-Input", v.SignatureInput)
		r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
		return r
	}
	if first := ver.VerifyRequest(makeReq()); first.Outcome != OutcomeVerified {
		t.Fatalf("warm cache: outcome = %s (%s), want verified", first.Outcome, first.Reason)
	}

	saturateDNS(t)
	start := time.Now()
	second := ver.VerifyRequest(makeReq())
	if second.Outcome != OutcomeVerified {
		t.Fatalf("cached bot under DNS saturation: outcome = %s (%s), want verified", second.Outcome, second.Reason)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("cached bot waited %v on saturated DNS", elapsed)
	}
}

func TestShortSignatureRejectedBeforeDNS(t *testing.T) {
	saturateDNS(t)
	ver := New(false, nil)
	r := httptest.NewRequest(http.MethodGet, "/orders", nil)
	r.Header.Set("Signature-Input",
		`sig1=("@authority" "signature-agent";key="sig1");`+freshWindow()+`;keyid="k";tag="web-bot-auth"`)
	r.Header.Set("Signature", `sig1=:AAAA:`)
	r.Header.Set("Signature-Agent", `sig1="https://agent.example"`)

	start := time.Now()
	res := ver.VerifyRequest(r)
	if res.Outcome != OutcomeInvalid || res.Retryable {
		t.Fatalf("short signature outcome=%s retryable=%v (%s), want invalid non-retryable", res.Outcome, res.Retryable, res.Reason)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("short signature waited %v on DNS", elapsed)
	}
}

func TestMiddlewareErrorBodiesHideInternalDetailsAndEmitValidJSON(t *testing.T) {
	ver := New(true, nil)
	ver.resolver.checkHost = func(_ context.Context, host string) error {
		return fmt.Errorf("webbotauth: loopback 127.0.0.1 not allowed (via %q): %w", host, netguard.ErrInternalTarget)
	}
	mw := ver.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("handler ran for rejected request")
	}))

	req := func(agent string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/orders", nil)
		r.Header.Set("Signature-Input",
			`sig1=("@authority" "signature-agent";key="sig1");`+freshWindow()+`;keyid="k";tag="web-bot-auth"`)
		r.Header.Set("Signature", dummyEd25519SigHeader("sig1"))
		r.Header.Set("Signature-Agent", agent)
		return r
	}

	for i := range 2 {
		if res := ver.VerifyRequest(req(`sig1="https://corp.example"`)); res.Outcome != OutcomeInvalid {
			t.Fatalf("pass %d: internal DNS target outcome = %s (%s), want invalid", i, res.Outcome, res.Reason)
		}
	}
	assertCleanProblemJSON(t, mw, req(`sig1="https://corp.example"`), http.StatusForbidden, "127.0.0.1", "corp.example")
	assertCleanProblemJSON(t, mw, req(`sig1="https://169.254.169.254"`), http.StatusForbidden, "169.254.169.254")

	verBusy := New(true, nil)
	mwBusy := verBusy.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	saturateDNS(t)
	assertCleanProblemJSON(t, mwBusy, req(`sig1="https://secret-bot.example"`), http.StatusServiceUnavailable, "secret-bot.example")
}

func TestRequireRefusalBodyDoesNotRevealOutcome(t *testing.T) {
	ver := New(true, nil)
	ver.resolver.checkHost = func(_ context.Context, host string) error {
		return fmt.Errorf("webbotauth: internal target (via %q): %w", host, netguard.ErrInternalTarget)
	}
	mw := ver.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler ran for rejected request")
	}))
	body := func(r *http.Request) string {
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, r)
		return rec.Body.String()
	}
	signed := httptest.NewRequest(http.MethodGet, "/orders", nil)
	signed.Header.Set("Signature-Input",
		`sig1=("@authority" "signature-agent";key="sig1");`+freshWindow()+`;keyid="k";tag="web-bot-auth"`)
	signed.Header.Set("Signature", dummyEd25519SigHeader("sig1"))
	signed.Header.Set("Signature-Agent", `sig1="https://corp.example"`)
	if res := ver.VerifyRequest(signed); res.Outcome != OutcomeInvalid {
		t.Fatalf("internal DNS target outcome = %s (%s), want invalid", res.Outcome, res.Reason)
	}
	invalid := body(signed)
	unsigned := body(httptest.NewRequest(http.MethodGet, "/orders", nil))
	if invalid != unsigned {
		t.Fatalf("403 body differs by outcome:\ninvalid:  %s\nunsigned: %s", invalid, unsigned)
	}
}

func assertCleanProblemJSON(t *testing.T, h http.Handler, r *http.Request, wantCode int, forbidden ...string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != wantCode {
		t.Fatalf("status = %d, want %d (body=%q)", rec.Code, wantCode, rec.Body.String())
	}
	var parsed problemDetail
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		t.Fatalf("invalid RFC 9457 JSON body %q: %v", rec.Body.String(), err)
	}
	if parsed.Status != wantCode || parsed.Title == "" || parsed.Detail == "" {
		t.Fatalf("unexpected problem body: %+v", parsed)
	}
	for _, needle := range forbidden {
		if strings.Contains(rec.Body.String(), needle) {
			t.Errorf("response body leaked %q: %q", needle, rec.Body.String())
		}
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

var _ middleware.Middleware = (&Verifier{}).Middleware

func TestMiddleware_ObserveAnnotatesContextForVerifiedAgent(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
	ver := testVerifier(res, time.Now(), false)
	var seen *Agent
	var ctxOK bool
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, ctxOK = AgentFromContext(r.Context()), true
		w.WriteHeader(http.StatusOK)
	})
	r := v.Request.toHTTPRequest(t)
	r.Header.Set("Signature-Input", v.SignatureInput)
	r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
	rec := httptest.NewRecorder()
	ver.Middleware(next).ServeHTTP(rec, r)
	if rec.Code != http.StatusOK || !ctxOK || seen == nil || seen.URL != v.ExpectedAgentURL {
		t.Fatalf("code=%d ctxOK=%v seen=%+v", rec.Code, ctxOK, seen)
	}
}

func TestMiddleware_ObservePassesUnsignedThrough(t *testing.T) {
	ver := New(false, nil)
	rec := httptest.NewRecorder()
	ver.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if AgentFromContext(r.Context()) != nil {
			t.Error("unsigned request must not carry agent identity")
		}
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("observe blocked unsigned: %d", rec.Code)
	}
}

func TestMiddleware_RequireBlocksUnverified(t *testing.T) {
	ver := New(true, nil)
	rec := httptest.NewRecorder()
	ver.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("require mode served unverified request")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusForbidden ||
		!strings.Contains(rec.Header().Get("Accept-Signature"), "web-bot-auth") ||
		!strings.Contains(rec.Header().Get("Content-Type"), "application/problem+json") ||
		!strings.Contains(rec.Body.String(), "Web Bot Auth signature required") {
		t.Fatalf("code=%d headers=%v body=%q", rec.Code, rec.Header(), rec.Body.String())
	}
}

func TestMiddleware_RequireBlocksInvalidSignature(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
	ver := testVerifier(res, time.Unix(4889289601, 0), true)
	r := v.Request.toHTTPRequest(t)
	r.Header.Set("Signature-Input", v.SignatureInput)
	r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
	rec := httptest.NewRecorder()
	ver.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("require mode served invalid signature")
	})).ServeHTTP(rec, r)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", rec.Code)
	}
}

func TestAgentContext_RoundTrip(t *testing.T) {
	if a := AgentFromContext(context.Background()); a != nil {
		t.Fatalf("background context yielded %v", a)
	}
	a := &Agent{URL: "https://x.test/.well-known/http-message-signatures-directory", KeyID: "k"}
	if got := AgentFromContext(WithAgent(context.Background(), a)); got == nil || *got != *a {
		t.Fatalf("round-trip lost %+v -> %+v", a, got)
	}
}

func TestRateLimitKeyVerifiedAgentIsKeyedByURL(t *testing.T) {
	key := RateLimitKey(func(*http.Request) string { return "ip:1.2.3.4" })
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r1 := r.WithContext(WithAgent(r.Context(), &Agent{URL: "https://bot.example/.well-known/http-message-signatures-directory", KeyID: "k1"}))
	r2 := r.WithContext(WithAgent(r.Context(), &Agent{URL: "https://bot.example/.well-known/http-message-signatures-directory", KeyID: "k2"}))
	if got, want := key(r1), "agent:https://bot.example/.well-known/http-message-signatures-directory"; got != want || key(r2) != got {
		t.Fatalf("keys = %q / %q, want %q", got, key(r2), want)
	}
}

func TestRateLimitKeyUnverifiedUsesFallback(t *testing.T) {
	key := RateLimitKey(func(*http.Request) string { return "ip:1.2.3.4" })
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := key(r); got != "ip:1.2.3.4" {
		t.Fatalf("unverified key = %q", got)
	}
	r = r.WithContext(WithAgent(r.Context(), &Agent{}))
	if got := key(r); got != "ip:1.2.3.4" {
		t.Fatalf("empty-URL agent key = %q", got)
	}
}

func TestRateLimitKeyNilFallbackCollapsesIPv6(t *testing.T) {
	key := RateLimitKey(nil)
	seen := map[string]bool{}
	for _, addr := range []string{"[2001:db8:1:2::1]:4567", "[2001:db8:1:2:ffff::9]:80"} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = addr
		seen[key(r)] = true
	}
	if len(seen) != 1 || !seen["2001:db8:1:2::/64"] {
		t.Fatalf("SECURITY: nil-fallback keys = %v", seen)
	}
}

func TestRateLimitKeyNilFallbackIsRemoteHost(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "203.0.113.9:4567"
	if got := RateLimitKey(nil)(r); got != "203.0.113.9" {
		t.Fatalf("nil-fallback key = %q", got)
	}
}

func TestRequireMode_LeavesTheKeyDirectoryReachable(t *testing.T) {
	reached := false
	h := New(true, nil).Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	}))
	t.Run("directory is served unsigned", func(t *testing.T) {
		reached = false
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, directoryWellKnown, nil))
		if rec.Code != http.StatusOK || !reached {
			t.Errorf("unsigned %s = %d reached=%v", directoryWellKnown, rec.Code, reached)
		}
	})
	t.Run("every other path still requires a signature", func(t *testing.T) {
		reached = false
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/orders", nil))
		if rec.Code != http.StatusForbidden || reached {
			t.Errorf("unsigned /orders = %d reached=%v", rec.Code, reached)
		}
	})
}

func TestVerifyRequest_CapsSignatureCount(t *testing.T) {
	var members []string
	for i := range maxSignaturesPerRequest + 1 {
		members = append(members, "sig"+string(rune('a'+i))+`=("@authority");created=1;keyid="k";tag="web-bot-auth"`)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Signature-Input", strings.Join(members, ", "))
	r.Header.Set("Signature", `siga=:AAAA:`)
	if res := New(false, nil).VerifyRequest(r); res.Outcome != OutcomeInvalid || !strings.Contains(res.Reason, "limit") {
		t.Fatalf("got %s (%q)", res.Outcome, res.Reason)
	}
	r2 := httptest.NewRequest(http.MethodGet, "/", nil)
	r2.Header.Set("Signature-Input", strings.Join(members[:2], ", "))
	r2.Header.Set("Signature", `siga=:AAAA:`)
	if res2 := New(false, nil).VerifyRequest(r2); strings.Contains(res2.Reason, "limit") {
		t.Errorf("two signatures refused by cap: %q", res2.Reason)
	}
}

func TestResolverBusy_IsUnverifiedAndRetryable(t *testing.T) {
	saturateDNS(t)
	res := gateE21Verify(t, nil, time.Now())
	if res.Outcome != OutcomeUnverified || !res.Retryable || !strings.Contains(res.Reason, "resolver busy") {
		t.Fatalf("got %s retryable=%v reason=%q", res.Outcome, res.Retryable, res.Reason)
	}
}

func TestRequireMode_AnswersUnavailableWhenResolverIsBusy(t *testing.T) {
	saturateDNS(t)
	h := New(true, nil).Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler ran in require mode")
	}))
	r := httptest.NewRequest(http.MethodGet, "/orders", nil)
	r.Header.Set("Signature-Input", `sig1=("@authority" "signature-agent";key="sig1");`+freshWindow()+`;keyid="k";tag="web-bot-auth"`)
	r.Header.Set("Signature", dummyEd25519SigHeader("sig1"))
	r.Header.Set("Signature-Agent", `sig1="https://agent.example"`)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("code=%d Retry-After=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestResolverBusy_SurvivesTheLegacyAgentHeader(t *testing.T) {
	for _, tc := range []struct{ name, agent string }{
		{"dictionary form", `sig1="https://agent.example"`},
		{"legacy bare string", `"https://agent.example"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saturateDNS(t)
			h := New(true, nil).Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("handler ran in require mode")
			}))
			r := httptest.NewRequest(http.MethodGet, "/orders", nil)
			r.Header.Set("Signature-Input", `sig1=("@authority" "signature-agent");`+freshWindow()+`;keyid="k";tag="web-bot-auth"`)
			r.Header.Set("Signature", dummyEd25519SigHeader("sig1"))
			r.Header.Set("Signature-Agent", tc.agent)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "resolver busy") {
				t.Fatalf("code=%d retry=%q body=%q", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
			}
		})
	}
}

type vectorRequest struct {
	Method  string            `json:"method"`
	Target  string            `json:"target"`
	Host    string            `json:"host"`
	Headers map[string]string `json:"headers"`
}

type rfcVector struct {
	Source         string        `json:"source"`
	Request        vectorRequest `json:"request"`
	SignatureInput string        `json:"signature_input"`
	SignatureLabel string        `json:"signature_label"`
	Signature      string        `json:"signature"`
	KeyJWK         struct {
		X string `json:"x"`
	} `json:"key_jwk"`
	ExpectedBase string `json:"expected_base"`
}

type wbaVector struct {
	Source           string        `json:"source"`
	VerificationTime string        `json:"verification_time"`
	Request          vectorRequest `json:"request"`
	SignatureInput   string        `json:"signature_input"`
	SignatureLabel   string        `json:"signature_label"`
	Signature        string        `json:"signature"`
	DirectoryBody    string        `json:"directory_body"`
	DirectoryHost    string        `json:"directory_host"`
	ExpectedAgentURL string        `json:"expected_agent_url"`
	ExpectedBase     string        `json:"expected_base"`
}

const (
	vectorMaxValidity   = 200 * 365 * 24 * time.Hour
	gateBSignatureInput = `sig1=("@method" "@authority" "@path" "@query" "@query-param";name="q" "date" "x-ows-header" "signature-agent";key="sig1");created=1735689600;keyid="gate-b-key";tag="web-bot-auth"`
)

func loadVector[T any](t *testing.T, path string) *T {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var v T
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return &v
}

func (vr *vectorRequest) toHTTPRequest(t *testing.T) *http.Request {
	t.Helper()
	r := httptest.NewRequest(vr.Method, vr.Target, nil)
	r.Host = vr.Host
	for k, v := range vr.Headers {
		r.Header.Set(k, v)
	}
	return r
}

func directoryServer(t *testing.T, host, body string) (*directoryResolver, *int32) {
	t.Helper()
	cert, pool := testCertificate(t, host)
	var hits int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != directoryWellKnown {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/http-message-signatures-directory+json")
		w.Header().Set("Cache-Control", "max-age=86400")
		fmt.Fprint(w, body)
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)

	tr := guardedTransport(true)
	tr.Proxy = nil
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	srvAddr := srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, srvAddr)
	}
	res := newDirectoryResolver(nil)
	res.client = &http.Client{
		Transport:     tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return res, &hits
}

func testCertificate(t *testing.T, host string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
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
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv}, pool
}

func mustDecodeB64URL(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64url decode %q: %v", s, err)
	}
	return b
}

func testVerifier(res *directoryResolver, now time.Time, require bool) *Verifier {
	return &Verifier{resolver: res, log: slog.New(slog.DiscardHandler), now: func() time.Time { return now }, require: require, maxValidity: vectorMaxValidity}
}

func runWBAVector(t *testing.T, path string) (*Verifier, *wbaVector, Result, string) {
	t.Helper()
	v := loadVector[wbaVector](t, path)
	res, hits := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
	now := time.Now()
	if v.VerificationTime != "" {
		var err error
		if now, err = time.Parse(time.RFC3339, v.VerificationTime); err != nil {
			t.Fatalf("parse verification_time: %v", err)
		}
	}
	ver := testVerifier(res, now, false)
	r := v.Request.toHTTPRequest(t)
	r.Header.Set("Signature-Input", v.SignatureInput)
	r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
	dict, err := parseSFDictionary(v.SignatureInput)
	if err != nil {
		t.Fatal(err)
	}
	m := dict.get(v.SignatureLabel)
	base, err := buildSignatureBase(newRequestCtx(r), m.list.items, m.list.params)
	if err != nil {
		t.Fatal(err)
	}
	result := ver.VerifyRequest(r)
	if *hits == 0 {
		t.Error("directory was never fetched")
	}
	return ver, v, result, base
}

func TestRFC9421_Ed25519Vector(t *testing.T) {
	v := loadVector[rfcVector](t, "testdata/rfc9421-b.2.6-ed25519.json")
	r := v.Request.toHTTPRequest(t)
	r.Header.Set("Signature-Input", v.SignatureInput)
	r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
	dict, err := parseSFDictionary(v.SignatureInput)
	if err != nil {
		t.Fatal(err)
	}
	m := dict.get(v.SignatureLabel)
	base, err := buildSignatureBase(newRequestCtx(r), m.list.items, m.list.params)
	if err != nil || base != v.ExpectedBase {
		t.Fatalf("base err=%v got=%q want=%q", err, base, v.ExpectedBase)
	}
	pub := mustDecodeB64URL(t, v.KeyJWK.X)
	sig, err := base64.StdEncoding.DecodeString(v.Signature)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), []byte(base), sig) {
		t.Fatalf("RFC 9421 B.2.6 signature verify failed: %v", err)
	}
}

func TestWBA_DraftVector_E21(t *testing.T) {
	_, v, result, base := runWBAVector(t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	if base != v.ExpectedBase {
		t.Errorf("base mismatch:\n got: %q\nwant: %q", base, v.ExpectedBase)
	}
	if result.Outcome != OutcomeVerified || result.Agent == nil || result.Agent.URL != v.ExpectedAgentURL ||
		result.Agent.KeyID != "poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U" {
		t.Fatalf("unexpected E21 result: %+v", result)
	}
}

func TestWBA_DraftVector_E22(t *testing.T) {
	_, v, result, base := runWBAVector(t, "testdata/wba-e.2.2-ed25519-legacy.json")
	if base != v.ExpectedBase {
		t.Errorf("base mismatch:\n got: %q\nwant: %q", base, v.ExpectedBase)
	}
	if result.Outcome != OutcomeVerified || result.Agent.URL != v.ExpectedAgentURL {
		t.Fatalf("unexpected E22 result: %+v", result)
	}
}

func TestWBA_DraftVector_E23(t *testing.T) {
	body, err := os.ReadFile("testdata/wba-e.2.3-directory-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		FetchRequest    vectorRequest     `json:"fetch_request"`
		ResponseHeaders map[string]string `json:"response_headers"`
		SignatureInput  string            `json:"signature_input"`
		Signature       string            `json:"signature"`
		ExpectedBase    string            `json:"expected_base"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	respHdr := http.Header{}
	for k, val := range v.ResponseHeaders {
		respHdr.Set(k, val)
	}
	resp := &responseCtx{status: 200, header: respHdr, req: newRequestCtx(v.FetchRequest.toHTTPRequest(t))}
	dict, err := parseSFDictionary(v.SignatureInput)
	if err != nil {
		t.Fatal(err)
	}
	m := dict.get("binding")
	base, err := buildResponseSignatureBase(resp, m.list.items, m.list.params)
	if err != nil || base != v.ExpectedBase {
		t.Fatalf("response base err=%v got=%q want=%q", err, base, v.ExpectedBase)
	}
	sig, err := base64.StdEncoding.DecodeString(v.Signature)
	pub := mustDecodeB64URL(t, "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs")
	if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), []byte(base), sig) {
		t.Fatalf("E.2.3 verify failed: %v", err)
	}
	rawSum := sha256.Sum256([]byte(`{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`))
	sum := fmt.Sprintf("sha-256=:%s:", base64.StdEncoding.EncodeToString(rawSum[:]))
	if sum != v.ResponseHeaders["Content-Digest"] {
		t.Errorf("content digest mismatch: %s != %s", sum, v.ResponseHeaders["Content-Digest"])
	}
}

func gateBRequest() *http.Request {
	r := httptest.NewRequest("POST", "/search?q=web+bot&lang=en", nil)
	r.Host = "api.example.com"
	r.Header.Set("Date", "Tue, 20 Apr 2021 02:07:55 GMT")
	r.Header.Set("X-Ows-Header", "   value with outer spaces   ")
	r.Header.Set("Signature-Agent", `sig1="https://agent.example"`)
	r.Header.Set("Signature-Input", gateBSignatureInput)
	return r
}

func gateBBase(t *testing.T) string {
	t.Helper()
	dict, err := parseSFDictionary(gateBSignatureInput)
	if err != nil {
		t.Fatal(err)
	}
	m := dict.get("sig1")
	base, err := buildSignatureBase(newRequestCtx(gateBRequest()), m.list.items, m.list.params)
	if err != nil {
		t.Fatal(err)
	}
	return base
}

func TestGateB_BaseShape(t *testing.T) {
	want := "\"@method\": POST\n\"@authority\": api.example.com\n\"@path\": /search\n\"@query\": ?q=web+bot&lang=en\n" +
		"\"@query-param\";name=\"q\": web%20bot\n\"date\": Tue, 20 Apr 2021 02:07:55 GMT\n" +
		"\"x-ows-header\": value with outer spaces\n\"signature-agent\";key=\"sig1\": \"https://agent.example\"\n" +
		"\"@signature-params\": (\"@method\" \"@authority\" \"@path\" \"@query\" \"@query-param\";name=\"q\" \"date\" \"x-ows-header\" \"signature-agent\";key=\"sig1\");created=1735689600;keyid=\"gate-b-key\";tag=\"web-bot-auth\""
	if got := gateBBase(t); got != want {
		t.Errorf("base mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestGateB_DumpExchange(t *testing.T) {
	if os.Getenv("WBA_GATEB_DUMP") == "" {
		t.Skip("generator; set WBA_GATEB_DUMP=1")
	}
	base := gateBBase(t)
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.MarshalIndent(map[string]string{
		"base": base, "pub_x_b64url": base64.RawURLEncoding.EncodeToString(pub),
		"sig_b64": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(base))), "signature_input": gateBSignatureInput,
	}, "", "  ")
	if err := os.WriteFile("testdata/gateb-exchange.json", append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGateB_NodeSignedBase(t *testing.T) {
	b, err := os.ReadFile("testdata/node-crosscheck.json")
	if err != nil {
		t.Fatalf("node cross-check artifact missing: %v", err)
	}
	var art struct {
		Base   string `json:"base"`
		PubX   string `json:"pub_x_b64url"`
		SigB64 string `json:"sig_b64"`
	}
	if err := json.Unmarshal(b, &art); err != nil {
		t.Fatal(err)
	}
	if art.Base != gateBBase(t) {
		t.Fatalf("base mismatch:\n go: %q\nnode: %q", gateBBase(t), art.Base)
	}
	pub := mustDecodeB64URL(t, art.PubX)
	sig, err := base64.StdEncoding.DecodeString(art.SigB64)
	if err != nil || !ed25519.Verify(ed25519.PublicKey(pub), []byte(art.Base), sig) {
		t.Fatalf("Node signature failed Go verification: %v", err)
	}
}

func gateE21Verify(t *testing.T, mutate func(*http.Request), now time.Time) Result {
	t.Helper()
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
	r := v.Request.toHTTPRequest(t)
	r.Header.Set("Signature-Input", v.SignatureInput)
	r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
	if mutate != nil {
		mutate(r)
	}
	return testVerifier(res, now, false).VerifyRequest(r)
}

func TestGateC_FlippedSignedByte(t *testing.T) {
	res := gateE21Verify(t, func(r *http.Request) { r.Host = "attacker.example.com" }, time.Now())
	if res.Outcome != OutcomeInvalid || res.Reason != "signature verification failed" {
		t.Fatalf("mutated authority: %s (%q)", res.Outcome, res.Reason)
	}
}

func TestGateC_ExpiredSignature(t *testing.T) {
	res := gateE21Verify(t, nil, time.Unix(4889289601, 0))
	if res.Outcome != OutcomeInvalid || len(res.Reason) < 3 || res.Reason[:3] != "sig" {
		t.Fatalf("expired signature: %s (%q)", res.Outcome, res.Reason)
	}
}

func TestGateC_WrongKey(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	res, _ := directoryServer(t, v.DirectoryHost, `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"nAbx7kkSTy1igV4dw4JYVxmU0RgsYy7cYK6WVz0IP2Q","use":"sig"}]}`)
	r := v.Request.toHTTPRequest(t)
	r.Header.Set("Signature-Input", v.SignatureInput)
	r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
	if got := testVerifier(res, time.Now(), false).VerifyRequest(r); got.Outcome != OutcomeUnverified || got.Agent != nil {
		t.Fatalf("wrong key: %+v", got)
	}
}

func TestGateC_MissingCoveredComponent(t *testing.T) {
	res := gateE21Verify(t, func(r *http.Request) {
		r.Header.Set("Signature-Input", `sig2=("@authority");created=1735689600;keyid="poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U";alg="ed25519";expires=4889289600;tag="web-bot-auth"`)
	}, time.Now())
	if res.Outcome != OutcomeInvalid {
		t.Fatalf("uncovered signature-agent: %s (%s)", res.Outcome, res.Reason)
	}
}

func TestGateC_CreatedInFuture(t *testing.T) {
	if res := gateE21Verify(t, nil, time.Unix(1735689600-30*86400, 0)); res.Outcome != OutcomeInvalid {
		t.Fatalf("future-created: %s (%s)", res.Outcome, res.Reason)
	}
}

func TestGateC_NoAuthorityCoverage(t *testing.T) {
	res := gateE21Verify(t, func(r *http.Request) {
		r.Header.Set("Signature-Input", `sig2=("@method" "signature-agent";key="agent2");created=1735689600;keyid="poqkLGiymh_W0uP6PZFw-dvez3QJT5SolqXBCW38r0U";alg="ed25519";expires=4889289600;tag="web-bot-auth"`)
	}, time.Unix(1735690000, 0))
	if res.Outcome != OutcomeInvalid {
		t.Fatalf("no authority coverage: %s (%s)", res.Outcome, res.Reason)
	}
}

func TestAuthorityKeepsIPv6Brackets(t *testing.T) {
	for _, c := range []struct{ host, scheme, want string }{
		{"[2001:db8::1]:443", "https", "[2001:db8::1]"},
		{"[2001:DB8::1]:80", "http", "[2001:db8::1]"},
		{"[2001:db8::1]:8443", "https", "[2001:db8::1]:8443"},
		{"[2001:db8::1]", "https", "[2001:db8::1]"},
		{"Example.COM:443", "https", "example.com"},
		{"example.com:8080", "http", "example.com:8080"},
	} {
		if got := normalizeAuthority(c.host, c.scheme); got != c.want {
			t.Errorf("normalizeAuthority(%q, %q) = %q, want %q", c.host, c.scheme, got, c.want)
		}
	}
}

func TestFieldValue_MultiValueSerializesAsList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		values []string
		params sfParams
		want   string
	}{
		{"bs wraps each line as its own byte sequence", []string{"one", "two"}, sfParams{list: []sfParam{{key: "bs"}}}, ":b25l:, :dHdv:"},
		{"sf re-serializes a list field comma-separated", []string{"1, 2"}, sfParams{list: []sfParam{{key: "sf"}}}, "1, 2"},
		{"sf across two field lines stays one list", []string{"1", "2"}, sfParams{list: []sfParam{{key: "sf"}}}, "1, 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for _, v := range tc.values {
				h.Add("X-Example", v)
			}
			got, err := fieldValue(h, "x-example", tc.params)
			if err != nil || got != tc.want {
				t.Fatalf("fieldValue = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestBaseSignsEncodedPath(t *testing.T) {
	dict, err := parseSFDictionary(`sig1=("@path" "@request-target" "@target-uri");created=1735689600;keyid="k"`)
	if err != nil {
		t.Fatal(err)
	}
	m := dict.get("sig1")
	base := func(target string) string {
		r := httptest.NewRequest("GET", target, nil)
		r.Host = "example.com"
		b, err := buildSignatureBase(newRequestCtx(r), m.list.items, m.list.params)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	params := `"@signature-params": ("@path" "@request-target" "@target-uri");created=1735689600;keyid="k"`
	for _, c := range []struct{ target, path, rest string }{
		{"/docs/a%20b?x=1", "/docs/a%20b", "?x=1"},
		{"/a%2Fb", "/a%2Fb", ""},
		{"/a%2fb", "/a%2fb", ""},
		{"/a%41", "/a%41", ""},
		{"/plain?q", "/plain", "?q"},
	} {
		want := `"@path": ` + c.path + "\n" + `"@request-target": ` + c.path + c.rest + "\n" + `"@target-uri": http://example.com` + c.path + c.rest + "\n" + params
		if got := base(c.target); got != want {
			t.Errorf("%s: got %q want %q", c.target, got, want)
		}
	}
	if base("/a/b") == base("/a%2Fb") {
		t.Error("/a/b and /a%2Fb sign the same base")
	}
}

func TestQueryParamNameIsEncoded(t *testing.T) {
	signed := signedOver(t)
	verify := func(name, value, query string) Result {
		return signed(httptest.NewRequest(http.MethodGet, "/orders?"+query, nil), fmt.Sprintf(`"@query-param";name=%q`, name), value)
	}
	for _, c := range []struct{ name, value, query string }{
		{"q", "x", "q=x"},
		{"a%20b", "x", "a%20b=x"},
		{"a%20b", "x", "a+b=x"},
		{"fa%C3%A7ade%22%3A%20", "something", "fa%C3%A7ade%22%3A%20=something"},
		{"filter%5Bid%5D", "7", "filter[id]=7&page=2"},
	} {
		if got := verify(c.name, c.value, c.query); got.Outcome != OutcomeVerified {
			t.Errorf("?%s name=%q: %s (%s)", c.query, c.name, got.Outcome, got.Reason)
		}
	}
	if got := verify("a%20b", "x", "a%2520b=x&a%20b=evil"); got.Outcome != OutcomeInvalid {
		t.Errorf("tampered param: %s (%s)", got.Outcome, got.Reason)
	}
	if got := verify("a b", "x", "a%20b=x"); got.Outcome != OutcomeInvalid {
		t.Errorf("unencoded name: %s (%s)", got.Outcome, got.Reason)
	}
}

func TestTargetURIIsTheAddressTheAgentAskedFor(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	res, _ := directoryServer(t, "bot.example", fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q,"use":"sig"}]}`, x))
	now := time.Unix(1735689600, 0)
	ver := testVerifier(res, now, false)
	params := fmt.Sprintf(`("@target-uri" "signature-agent";key="sig1");created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`,
		now.Unix(), now.Unix()+60, okpThumbprint("Ed25519", "OKP", x))
	for _, tc := range []struct {
		name, peer, proto, host, path, signed string
		want                                  Outcome
	}{
		{"direct", "203.0.113.9:4000", "", "app.example", "/orders", "http://app.example/orders", OutcomeVerified},
		{"trusted proxy ends TLS", "10.0.0.1:4000", "https", "app.example", "/orders", "https://app.example/orders", OutcomeVerified},
		{"trusted proxy keeps the port", "10.0.0.1:4000", "https", "app.example:443", "/orders", "https://app.example/orders", OutcomeVerified},
		{"trusted proxy passes on plain http", "10.0.0.1:4000", "http", "app.example", "/orders", "https://app.example/orders", OutcomeInvalid},
		{"untrusted peer claims TLS", "203.0.113.9:4000", "https", "app.example", "/orders", "https://app.example/orders", OutcomeInvalid},
		{"bare question mark", "203.0.113.9:4000", "", "app.example", "/orders?", "http://app.example/orders?", OutcomeVerified},
		{"bare question mark not signed", "203.0.113.9:4000", "", "app.example", "/orders?", "http://app.example/orders", OutcomeInvalid},
	} {
		base := "\"@target-uri\": " + tc.signed + "\n\"signature-agent\";key=\"sig1\": \"https://bot.example\"\n\"@signature-params\": " + params
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		r.Host, r.RemoteAddr = tc.host, tc.peer
		r.Header.Set("X-Forwarded-Proto", tc.proto)
		r.Header.Set("Signature-Agent", `sig1="https://bot.example"`)
		r.Header.Set("Signature-Input", "sig1="+params)
		r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(base)))+":")
		r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.MustParseProxies("test", []string{"10.0.0.0/8"})))
		if got := ver.VerifyRequest(r); got.Outcome != tc.want {
			t.Errorf("%s: got %s (%s), want %s", tc.name, got.Outcome, got.Reason, tc.want)
		}
	}
}

func TestSFDecimalSerializesCanonically(t *testing.T) {
	for in, want := range map[string]string{
		"1.5": "1.5", "1.50": "1.5", "2.0": "2.0", "1.005": "1.005",
		"-0.5": "-0.5", "-1.005": "-1.005", "0.29": "0.29", "4.350": "4.35",
		"0.001": "0.001", "a;q=0.9": "a;q=0.9", "u=1.25": "u=1.25", "1.0, 2.5": "1.0, 2.5",
	} {
		if got, err := strictSerializeField(in); err != nil || got != want {
			t.Errorf("strictSerializeField(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	d, err := parseSFDictionary("w=0.125, x=1.500")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := serializeMemberValue(d.get("x")); got != "1.5" {
		t.Errorf("member x = %q, want 1.5", got)
	}
}

func TestSignedStructuredFieldsVerify(t *testing.T) {
	signed := signedOver(t)
	for _, c := range []struct{ component, header, value string }{
		{`"x-field";sf`, "application/json;  charset=utf-8", "application/json;charset=utf-8"},
		{`"x-field";sf`, "*/*;q=0.10", "*/*;q=0.1"},
		{`"x-field";sf`, "urn:a:b,x", "urn:a:b, x"},
		{`"x-field";sf`, "a=urn:x;p=y/z,  b;q=1.50, c", "a=urn:x;p=y/z, b;q=1.5, c"},
		{`"x-field";sf`, "a=?1;x, b=?0", "a;x, b=?0"},
		{`"x-field";sf`, `("a"  "b");x, (c d)`, `("a" "b");x, (c d)`},
		{`"x-field";key="b"`, "a=1, b;q=1.50", "?1;q=1.5"},
		{`"x-field";key="a"`, "a=x/y, b;q", "x/y"},
		{`"x-field";sf`, "gzip;q=1.0, gzip;q=0.50", "gzip;q=1.0, gzip;q=0.5"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-Field", c.header)
		if got := signed(r, c.component, c.value); got.Outcome != OutcomeVerified {
			t.Errorf("X-Field %s as %s: %s (%s)", c.header, c.component, got.Outcome, got.Reason)
		}
	}
}

func TestSignedDictionaryFieldCountsARepeatedMemberOnce(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header["Priority"] = []string{"i", "i"}
	if got := signedOver(t)(r, `"priority";sf`, "i"); got.Outcome != OutcomeVerified {
		t.Errorf("Priority: %s (%s)", got.Outcome, got.Reason)
	}
}

func TestMalformedStructuredFieldsRefused(t *testing.T) {
	for _, in := range []string{"a/b=1", "/a", ":a", "a ;x", "a;x=1=2", "a=1;", "a,", "a,,b", "(a b", "(a", "a=(b", "a=", "a b", "?2", "a=?"} {
		if got, err := strictSerializeField(in); err == nil {
			t.Errorf("strictSerializeField(%q) = %q, want error", in, got)
		}
	}
}

func TestParseSFDictionary_TruncatedMemberIsRejected(t *testing.T) {
	for _, in := range []string{"x=", "x= ", "sig1=", "a=1, b=", "x=;p=1", "="} {
		t.Run(in, func(t *testing.T) {
			if _, err := parseSFDictionary(in); err == nil {
				t.Fatalf("parseSFDictionary(%q) accepted", in)
			}
		})
	}
}

func TestVerifyRequest_TruncatedHeadersDoNotPanic(t *testing.T) {
	for _, tc := range []struct{ name, sigInput, sig, agent string }{
		{"signature-input truncated", "x=", "", ""},
		{"signature truncated", `sig1=("@method")`, "sig1=", ""},
		{"agent truncated", `sig1=("@method")`, "sig1=:AAAA:", "sig1="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.sigInput != "" {
				r.Header.Set("Signature-Input", tc.sigInput)
			}
			if tc.sig != "" {
				r.Header.Set("Signature", tc.sig)
			}
			if tc.agent != "" {
				r.Header.Set("Signature-Agent", tc.agent)
			}
			_ = New(false, nil).VerifyRequest(r)
		})
	}
}

func TestDuplicateSFKeysLastWins(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	now := time.Unix(1735689600+30, 0)
	run := func(mutate func(*http.Request)) Result {
		res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
		ver := New(false, nil, WithMaxValidity(150*365*24*time.Hour))
		ver.resolver, ver.now = res, func() time.Time { return now }
		r := v.Request.toHTTPRequest(t)
		r.Header.Set("Signature-Input", v.SignatureInput)
		r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
		if mutate != nil {
			mutate(r)
		}
		return ver.VerifyRequest(r)
	}
	if got := run(nil); got.Outcome != OutcomeVerified {
		t.Fatalf("control failed: %s (%s)", got.Outcome, got.Reason)
	}
	if got := run(func(r *http.Request) {
		r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":, "+v.SignatureLabel+"=:AAAA:")
	}); got.Outcome == OutcomeVerified {
		t.Error("duplicate Signature key verified first entry")
	}
	if got := run(func(r *http.Request) {
		r.Header.Set("Signature-Input", v.SignatureInput+`, `+v.SignatureLabel+`=("@authority");created=1;expires=2;keyid="bad";tag="web-bot-auth"`)
	}); got.Outcome == OutcomeVerified {
		t.Error("duplicate Signature-Input key verified first entry")
	}
	if got := run(func(r *http.Request) {
		r.Header.Set("Signature-Agent", r.Header.Get("Signature-Agent")+`, agent2="https://other.example"`)
	}); got.Outcome == OutcomeVerified {
		t.Error("duplicate Signature-Agent key verified first entry")
	}
	d, err := parseSFDictionary(`sig1=("@authority");created=100;expires=160;expires=9999999;tag="web-bot-auth";tag="other"`)
	if err != nil {
		t.Fatal(err)
	}
	params := d.get("sig1").list.params
	if exp, _ := intParam(params, "expires"); exp != 9999999 {
		t.Errorf("expires = %d, want 9999999", exp)
	}
	if tag, _ := params.get("tag"); tag.str != "other" {
		t.Errorf("tag = %q, want other", tag.str)
	}
}

func TestSignatureValidityWindowCapped(t *testing.T) {
	v := loadVector[wbaVector](t, "testdata/wba-e.2.1-ed25519-dictionary.json")
	now := time.Unix(1735689600+30, 0)
	run := func(opts ...Option) Result {
		res, _ := directoryServer(t, v.DirectoryHost, v.DirectoryBody)
		ver := New(false, nil, opts...)
		ver.resolver, ver.now = res, func() time.Time { return now }
		r := v.Request.toHTTPRequest(t)
		r.Header.Set("Signature-Input", v.SignatureInput)
		r.Header.Set("Signature", v.SignatureLabel+"=:"+v.Signature+":")
		return ver.VerifyRequest(r)
	}
	if got := run(); got.Outcome != OutcomeInvalid {
		t.Fatalf("default cap: %s (%s)", got.Outcome, got.Reason)
	}
	if got := run(WithMaxValidity(150 * 365 * 24 * time.Hour)); got.Outcome != OutcomeVerified {
		t.Fatalf("configured cap: %s (%s)", got.Outcome, got.Reason)
	}
}

func TestWithMaxValidityRefusesNegative(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("negative MaxValidity accepted")
		}
	}()
	New(false, nil, WithMaxValidity(-time.Second))
}

func signAndVerifyCustom(t *testing.T, priv ed25519.PrivateKey, dirBody string, now time.Time, host, covered, sigParams string) Result {
	t.Helper()
	res, _ := directoryServer(t, "bot.example", dirBody)
	ver := New(false, nil)
	ver.resolver, ver.now = res, func() time.Time { return now }
	r := httptest.NewRequest(http.MethodGet, "/orders", nil)
	r.Host = host
	r.Header.Set("Signature-Agent", `sig1="https://bot.example"`)
	r.Header.Set("Signature-Input", fmt.Sprintf("sig1=(%s);%s", covered, sigParams))
	var line string
	if covered == `"@authority" "signature-agent";key="sig1"` {
		line = fmt.Sprintf("\"@authority\": %s", host)
	} else {
		line = fmt.Sprintf("\"@target-uri\": http://%s/orders", host)
	}
	base := fmt.Sprintf("%s\n\"signature-agent\";key=\"sig1\": \"https://bot.example\"\n\"@signature-params\": (%s);%s", line, covered, sigParams)
	r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(base)))+":")
	return ver.VerifyRequest(r)
}

func TestHostlessAndInvertedWindowRefused(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	thumb := okpThumbprint("Ed25519", "OKP", x)
	dirBody := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q,"use":"sig"}]}`, x)
	now := time.Unix(1735689600, 0)
	validParams := fmt.Sprintf(`created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`, now.Unix(), now.Unix()+60, thumb)
	if got := signAndVerifyCustom(t, priv, dirBody, now, "app.example", `"@authority" "signature-agent";key="sig1"`, validParams); got.Outcome != OutcomeVerified {
		t.Fatalf("control failed: %s (%s)", got.Outcome, got.Reason)
	}
	for _, covered := range []string{`"@authority" "signature-agent";key="sig1"`, `"@target-uri" "signature-agent";key="sig1"`} {
		if got := signAndVerifyCustom(t, priv, dirBody, now, "", covered, validParams); got.Outcome == OutcomeVerified {
			t.Errorf("hostless %s verified", covered)
		}
	}
	for _, tc := range []struct {
		name             string
		created, expires int64
	}{
		{"expires before created", now.Unix() + 45, now.Unix() + 15},
		{"expires equals created", now.Unix() + 15, now.Unix() + 15},
	} {
		p := fmt.Sprintf(`created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`, tc.created, tc.expires, thumb)
		if got := signAndVerifyCustom(t, priv, dirBody, now, "app.example", `"@authority" "signature-agent";key="sig1"`, p); got.Outcome == OutcomeVerified {
			t.Errorf("%s verified", tc.name)
		}
	}
}

// A refresh that found every fetch slot taken was never tried, so it says
// nothing about the directory and must not put off the next one. With the
// five-minute delay a rotated key was refused, and a removed one kept
// verifying, for that long.
func TestBusyRefreshDoesNotDeferNext(t *testing.T) {
	const oldKey = `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`
	const newX = "11qYAYKxCrfVS_7TyWQHOg7hcvPapiMlrwIaaPcHURo"
	res, _ := directoryServer(t, "bot.example", oldKey)
	now := time.Now()
	res.now = func() time.Time { return now }
	res.slotWait = 10 * time.Millisecond
	ref, err := parseAgentRef(context.Background(), "https://bot.example", discoveryDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.resolve(context.Background(), ref); err != nil {
		t.Fatal(err)
	}
	rotated, _ := directoryServer(t, "bot.example", `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"`+newX+`","use":"sig"}]}`)
	res.client = rotated.client
	now = now.Add(25 * time.Hour) // the cached directory has lapsed
	kid := okpThumbprint("Ed25519", "OKP", newX)
	hasNew := func() bool {
		set, err := res.resolve(context.Background(), ref)
		return err == nil && set != nil && set.selectKey(kid, now) != nil
	}
	for range cap(res.sem) {
		res.sem <- struct{}{}
	}
	if hasNew() {
		t.Fatal("the refresh ran with every slot taken")
	}
	if set, err := res.resolve(context.Background(), ref); !errors.Is(err, ErrResolverBusy) {
		t.Fatalf("with every slot taken the lapsed keys answered: set %v, err %v; want ErrResolverBusy", set != nil, err)
	}
	res.slotWait = time.Minute
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if set, err := res.resolve(gone, ref); !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller that left while waiting for a slot got the lapsed keys: set %v, err %v", set != nil, err)
	}
	res.slotWait = 200 * time.Millisecond
	answered := make(chan error, 1)
	go func() {
		_, err := res.resolve(context.Background(), ref)
		answered <- err
	}()
	time.Sleep(20 * time.Millisecond)
	lapsed, _ := res.pos.get(ref.identifier)
	res.pos.put(ref.identifier, &cacheEntry{keys: lapsed.(*cacheEntry).keys, expiresAt: now.Add(time.Hour)})
	if err := <-answered; err != nil {
		t.Fatalf("keys another request refreshed during the wait were refused: %v", err)
	}
	res.pos.put(ref.identifier, lapsed)
	res.slotWait = 10 * time.Millisecond
	for range cap(res.sem) {
		<-res.sem
	}
	if !hasNew() {
		t.Error("with the slots free again, the next request did not fetch the rotated key")
	}
}

func TestSFParserEdgeCases(t *testing.T) {
	for _, in := range []string{"", "a b", `"abc`, `"a\x"`, "\"a\x01\"", "-", "-a", "1.", "1.2345", "12345678901234.5", "12345678901234567", ":!!!:", ":aGk=", "?", "a;x=", "a;1", "%"} {
		if it, err := parseSFItem(in); !errors.Is(err, errSF) {
			t.Errorf("parseSFItem(%q) = %+v, %v; want errSF", in, it, err)
		}
	}
	for _, in := range []string{"(a ", "(a", "(a,b)", "(a);1", `("a`} {
		if list, err := parseSFList(in); !errors.Is(err, errSF) {
			t.Errorf("parseSFList(%q) = %+v, %v; want errSF", in, list, err)
		}
	}
	if d, err := parseSFDictionary("a;1"); !errors.Is(err, errSF) {
		t.Errorf("parseSFDictionary(a;1) = %+v, %v; want errSF", d, err)
	}
	for in, want := range map[string]string{
		`"a\"b\\c";p="q"`: `"a\"b\\c";p="q"`, ":aGk=:": ":aGk=:", "-12": "-12", "?0": "?0",
		" tok/en:x;flag ": "tok/en:x;flag", "1234567890123.125": "1234567890123.125", "1234567890123456": "1234567890123456",
	} {
		if it, err := parseSFItem(in); err != nil || serializeItem(*it) != want {
			t.Errorf("parseSFItem(%q) = %+v, %v; want it to serialize as %q", in, it, err, want)
		}
	}
	d, err := parseSFDictionary("b=1, a, b=2")
	if err != nil || strings.Join(d.keys(), ",") != "b,a" {
		t.Fatalf("dictionary keys = %v, %v; want b then a", d.keys(), err)
	}
	if got, err := serializeSFList([]sfMember{{key: "x"}}); !errors.Is(err, errSF) {
		t.Errorf("serializeSFList of a member with no value = %q, %v", got, err)
	}
}

func TestSignatureComponentValues(t *testing.T) {
	req := &requestCtx{
		method: "GET", scheme: "https", authority: "app.example", requestTarget: "/p?a=1", query: "a=1&b=2&b=3&c=x+y",
		header: http.Header{"X-Dict": {"a=1, b=(x y);q"}, "X-Plain": {" v1 ", "v2"}, "X-Bad": {"=;"}},
	}
	resp := &responseCtx{req: req, status: 201, header: http.Header{"Content-Type": {"text/plain"}}}
	orphan := &responseCtx{status: 204, header: http.Header{}}
	for _, tc := range []struct {
		comp    string
		resp    *responseCtx
		want    string
		wantErr string
	}{
		{`"@method"`, nil, "GET", ""},
		{`"@scheme"`, nil, "https", ""},
		{`"@request-target"`, nil, "/p?a=1", ""},
		{`"@path"`, nil, "/", ""},
		{`"@query"`, nil, "?a=1&b=2&b=3&c=x+y", ""},
		{`"@query-param";name="a"`, nil, "1", ""},
		{`"@query-param";name="c"`, nil, "x%20y", ""},
		{`"@query-param";name="b"`, nil, "", `query parameter "b" occurs 2 times`},
		{`"@query-param";name="zz"`, nil, "", `query parameter "zz" not present`},
		{`"@query-param"`, nil, "", "@query-param requires a name string parameter"},
		{`"@query-param";name="a b"`, nil, "", "is not a percent-encoded parameter name"},
		{`"@status"`, nil, "", "@status is response-only"},
		{`"@nope"`, nil, "", `unknown derived component "@nope"`},
		{`"@method";req`, nil, "", `req parameter on a request message component "@method"`},
		{`"@method";sf`, nil, "", `unknown parameter "sf" on derived component "@method"`},
		{`"x-plain"`, nil, "v1, v2", ""},
		{`"x-plain";bs`, nil, ":djE=:, :djI=:", ""},
		{`"x-plain";req`, nil, "", "req parameter on a request message component"},
		{`"x-plain";tr`, nil, "", "trailer fields are not available to this verifier"},
		{`"x-plain";zz`, nil, "", `unknown parameter "zz" on field component`},
		{`"x-missing"`, nil, "", `field "x-missing" not present in message`},
		{`"x-dict";key="b"`, nil, "(x y);q", ""},
		{`"x-dict";key="zz"`, nil, "", `dictionary member "zz" not present in "x-dict"`},
		{`"x-dict";key=1`, nil, "", `key parameter on "x-dict" is not a string`},
		{`"x-bad";key="a"`, nil, "", `field "x-bad" is not a parseable dictionary`},
		{`"@status"`, resp, "201", ""},
		{`"@method";req`, resp, "GET", ""},
		{`"@query-param";name="a";req`, resp, "1", ""},
		{`"@method"`, resp, "", `derived component "@method" requires the req flag on a response`},
		{`"@method";zz`, resp, "", `unknown parameter "zz" on derived component "@method"`},
		{`"content-type"`, resp, "text/plain", ""},
		{`"x-dict";req;key="a"`, resp, "1", ""},
		{`"content-type";tr`, resp, "", "trailer fields are not available to this verifier"},
		{`"@method";req`, orphan, "", `req parameter with no request context for "@method"`},
		{`"x-plain";req`, orphan, "", `req parameter with no request context for field "x-plain"`},
	} {
		comp, err := parseSFItem(tc.comp)
		if err != nil {
			t.Fatalf("parse %s: %v", tc.comp, err)
		}
		var got string
		if tc.resp != nil {
			got, err = responseComponentValue(tc.resp, *comp)
		} else {
			got, err = componentValue(req, *comp)
		}
		if got != tc.want || (err == nil) != (tc.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s (response=%v) = %q, %v; want %q, error containing %q", tc.comp, tc.resp != nil, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestSignatureBaseRefusesBadCoverage(t *testing.T) {
	req := &requestCtx{method: "GET", authority: "app.example", header: http.Header{"X-Name": {"caf\u00e9"}}}
	resp := &responseCtx{status: 200, req: req}
	item := func(s string) sfItem { return sfItem{typ: sfString, str: s} }
	for _, tc := range []struct {
		wantErr    string
		onResponse bool
		req        *requestCtx
		resp       *responseCtx
		covered    []sfItem
	}{
		{"covered component is not a string identifier", false, req, nil, []sfItem{{typ: sfToken, str: "@method"}}},
		{`duplicate covered component "@method"`, false, req, nil, []sfItem{item("@method"), item("@method")}},
		{"@signature-params must not be a covered component", false, req, nil, []sfItem{item("@signature-params")}},
		{`unknown derived component "@nope"`, false, req, nil, []sfItem{item("@nope")}},
		{"signature base contains non-ASCII bytes", false, req, nil, []sfItem{item("x-name")}},
		{"@target-uri requires a non-empty authority", false, &requestCtx{}, nil, []sfItem{item("@target-uri")}},
		{"@authority is absent", false, &requestCtx{}, nil, []sfItem{item("@authority")}},
		{"no request context for signature base", false, nil, nil, nil},
		{"no response context for signature base", true, nil, nil, nil},
		{`derived component "@authority" requires the req flag`, true, nil, resp, []sfItem{item("@authority")}},
	} {
		var err error
		if tc.onResponse {
			_, err = buildResponseSignatureBase(tc.resp, tc.covered, sfParams{})
		} else {
			_, err = buildSignatureBase(tc.req, tc.covered, sfParams{})
		}
		if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
			t.Errorf("signature base error = %v, want %q", err, tc.wantErr)
		}
	}
	base, err := buildResponseSignatureBase(resp, []sfItem{item("@status")}, sfParams{list: []sfParam{{key: "created", val: sfItem{typ: sfInt, i: 7}}}})
	if want := "\"@status\": 200\n\"@signature-params\": (\"@status\");created=7"; err != nil || base != want {
		t.Errorf("response signature base = %q, %v; want %q", base, err, want)
	}
	for o, want := range map[Outcome]string{OutcomeVerified: "verified", OutcomeInvalid: "invalid", OutcomeUnverified: "unverified", Outcome(99): "unverified"} {
		if o.String() != want {
			t.Errorf("Outcome(%d).String() = %q, want %q", o, o.String(), want)
		}
	}
}

func TestJWKSRefusalsAndKeyValidityWindow(t *testing.T) {
	const okp = `{"kty":"OKP","crv":"Ed25519"`
	const x = "JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs"
	for body, wantErr := range map[string]string{
		`not json`:                           "jwks: invalid character",
		`{}`:                                 "jwks: no keys array",
		`{"keys":[` + okp + `}]}`:            "jwks key 0: missing x",
		`{"keys":[` + okp + `,"x":"AAAA"}]}`: "jwks key 0: x is not a 32-byte base64url value",
		`{"keys":[` + okp + `,"x":"` + x + `","nbf":"soon"}]}`: "jwks key 0: nbf: ",
		`{"keys":[` + okp + `,"x":"` + x + `","exp":[]}]}`:     "jwks key 0: exp: ",
	} {
		if set, err := parseJWKS([]byte(body)); set != nil || err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("parseJWKS(%s) = %+v, %v; want %q", body, set, err, wantErr)
		}
	}
	set, err := parseJWKS([]byte(`{"keys":[` + okp + `,"x":"` + x + `","alg":"ES256"},` + okp + `,"x":"` + x + `","nbf":100,"exp":200}]}`))
	if err != nil || len(set.keys) != 1 {
		t.Fatalf("set = %+v, %v; want only the EdDSA key", set, err)
	}
	thumb := okpThumbprint("Ed25519", "OKP", x)
	for unix, usable := range map[int64]bool{99: false, 100: true, 199: true, 200: false} {
		if got := set.selectKey(thumb, time.Unix(unix, 0)) != nil; got != usable {
			t.Errorf("key usable at %d = %v, want %v", unix, got, usable)
		}
	}
}

func TestAgentRefForReadsTheLabelledMember(t *testing.T) {
	for header, wantErr := range map[string]string{
		"  ":                           "signed request carries no Signature-Agent header",
		`"unterminated`:                "malformed legacy Signature-Agent header",
		`"http://bot.example"`:         "legacy Signature-Agent: signature-agent URL scheme must be https",
		`sig1=`:                        "malformed Signature-Agent header",
		`other="https://bot.example"`:  `Signature-Agent has no member for label "sig1"`,
		`sig1=("https://bot.example")`: `Signature-Agent has no member for label "sig1"`,
		`sig1=token`:                   `Signature-Agent member "sig1" is not a string item`,
		`sig1="https://bot.example";type="directory"`: `Signature-Agent member "sig1" has a non-token type parameter`,
		`sig1="https://bot.example";type=dns`:         `Signature-Agent member "sig1" uses unsupported discovery type "dns"`,
		`sig1="https://bot.example/k";type=directory`: "directory-type signature-agent must be an origin",
	} {
		if ref, _, err := agentRefFor(t.Context(), header, "sig1"); ref != nil || err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("agentRefFor(%s) = %+v, %v; want %q", header, ref, err, wantErr)
		}
	}
	for header, want := range map[string]agentRef{
		`"https://Bot.example"`: {"https://bot.example" + directoryWellKnown, "https://bot.example" + directoryWellKnown, discoveryDirectory},
		`a="https://x.example", sig1="https://bot.example/keys.json";type=jwks_uri`: {"https://bot.example/keys.json", "https://bot.example/keys.json", discoveryJWKS},
	} {
		ref, legacy, err := agentRefFor(t.Context(), header, "sig1")
		if err != nil || *ref != want || legacy != strings.HasPrefix(header, `"`) {
			t.Errorf("agentRefFor(%s) = %+v, legacy=%v, %v; want %+v", header, ref, legacy, err, want)
		}
	}
}

func TestReboundRefreshFailsClosed(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	x := base64.RawURLEncoding.EncodeToString(pub)
	thumb := okpThumbprint("Ed25519", "OKP", x)
	dirBody := fmt.Sprintf(`{"keys":[{"kty":"OKP","crv":"Ed25519","x":%q,"use":"sig"}]}`, x)

	now := time.Unix(1735689600, 0)
	res, _ := directoryServer(t, "bot.example", dirBody)
	res.now = func() time.Time { return now }
	ver := New(false, nil)
	ver.resolver, ver.now = res, func() time.Time { return now }

	makeReq := func(ts time.Time) *http.Request {
		params := fmt.Sprintf(`created=%d;expires=%d;keyid=%q;alg="ed25519";tag="web-bot-auth"`, ts.Unix(), ts.Unix()+60, thumb)
		covered := `"@authority" "signature-agent";key="sig1"`
		base := fmt.Sprintf("\"@authority\": app.example\n\"signature-agent\";key=\"sig1\": \"https://bot.example\"\n\"@signature-params\": (%s);%s", covered, params)
		r := httptest.NewRequest(http.MethodGet, "/orders", nil)
		r.Host = "app.example"
		r.Header.Set("Signature-Agent", `sig1="https://bot.example"`)
		r.Header.Set("Signature-Input", fmt.Sprintf("sig1=(%s);%s", covered, params))
		r.Header.Set("Signature", "sig1=:"+base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(base)))+":")
		return r
	}

	if got := ver.VerifyRequest(makeReq(now)); got.Outcome != OutcomeVerified {
		t.Fatalf("initial verify: %s (%s)", got.Outcome, got.Reason)
	}

	ref, err := parseAgentRef(context.Background(), "https://bot.example", discoveryDirectory)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(25 * time.Hour)
	var checkCalls atomic.Int32
	res.checkHost = func(_ context.Context, host string) error {
		checkCalls.Add(1)
		return fmt.Errorf("webbotauth: loopback 127.0.0.1 not allowed (via %q): %w", host, netguard.ErrInternalTarget)
	}

	if got := ver.VerifyRequest(makeReq(now)); got.Outcome != OutcomeInvalid {
		t.Fatalf("rebound refresh outcome = %s (%s), want invalid", got.Outcome, got.Reason)
	}
	if _, ok := res.pos.get(ref.identifier); ok {
		t.Fatal("stale positive entry was kept after DNS rebinding to an internal target")
	}
	if _, err := res.resolve(context.Background(), ref); !errors.Is(err, netguard.ErrInternalTarget) {
		t.Fatalf("cached rebound resolve err = %v, want netguard.ErrInternalTarget", err)
	}
	if got := ver.VerifyRequest(makeReq(now)); got.Outcome != OutcomeInvalid {
		t.Fatalf("cached rebound verify outcome = %s (%s), want invalid", got.Outcome, got.Reason)
	}
	if calls := checkCalls.Load(); calls != 1 {
		t.Fatalf("checkHost called %d times within negativeTTL, want 1", calls)
	}
}

func TestCoalescedRefreshLeaderCancelSetsBackoff(t *testing.T) {
	const dirBody = `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`
	now := time.Unix(1735689600, 0)
	res, _ := directoryServer(t, "bot.example", dirBody)
	res.now = func() time.Time { return now }

	ref, err := parseAgentRef(context.Background(), "https://bot.example", discoveryDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.resolve(context.Background(), ref); err != nil {
		t.Fatal(err)
	}

	now = now.Add(25 * time.Hour)
	entered := make(chan struct{})
	release := make(chan struct{})
	var hits atomic.Int32
	res.client = &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		if hits.Add(1) == 1 {
			close(entered)
			<-release
		}
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader("upstream down")),
		}, nil
	})}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() {
		_, err := res.resolve(leaderCtx, ref)
		leaderDone <- err
	}()
	<-entered

	joinerDone := make(chan error, 1)
	go func() {
		_, err := res.resolve(context.Background(), ref)
		joinerDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancelLeader()
	close(release)

	<-leaderDone
	if err := <-joinerDone; err != nil {
		t.Fatalf("coalesced joiner failed: %v", err)
	}

	// Subsequent requests within negativeTTL must honor retryAt backoff and not hammer the failing origin.
	if set, err := res.resolve(context.Background(), ref); err != nil || set == nil {
		t.Fatalf("post-failure resolve = (%v, %v), want held keys", set != nil, err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("origin hit %d times within negativeTTL after leader cancel, want 1", got)
	}

	// Once negativeTTL passes, the resolver retries.
	now = now.Add(defaultNegativeTTL + time.Second)
	if set, err := res.resolve(context.Background(), ref); err != nil || set == nil {
		t.Fatalf("post-backoff resolve = (%v, %v), want held keys", set != nil, err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("origin hit %d times after negativeTTL elapsed, want 2", got)
	}
}

func TestRefreshFetchTimeoutSetsBackoff(t *testing.T) {
	const dirBody = `{"keys":[{"kty":"OKP","crv":"Ed25519","x":"JrQLj5P_89iXES9-vFgrIy29clF9CC_oPPsw3c5D0bs","use":"sig"}]}`
	now := time.Unix(1735689600, 0)
	res, _ := directoryServer(t, "bot.example", dirBody)
	res.now = func() time.Time { return now }

	ref, err := parseAgentRef(context.Background(), "https://bot.example", discoveryDirectory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.resolve(context.Background(), ref); err != nil {
		t.Fatal(err)
	}

	now = now.Add(25 * time.Hour)
	var hits atomic.Int32
	res.client = &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		hits.Add(1)
		return nil, context.DeadlineExceeded
	})}

	// Active caller whose upstream fetch times out must receive held keys and install retryAt backoff.
	if set, err := res.resolve(context.Background(), ref); err != nil || set == nil {
		t.Fatalf("timed-out refresh = (%v, %v), want held keys", set != nil, err)
	}
	if set, err := res.resolve(context.Background(), ref); err != nil || set == nil {
		t.Fatalf("post-timeout resolve = (%v, %v), want held keys", set != nil, err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("origin hit %d times within negativeTTL after fetch timeout, want 1", got)
	}

	// After negativeTTL passes, an abandoned caller (caller's own deadline already expired) must not install retryAt.
	now = now.Add(defaultNegativeTTL + time.Second)
	expiredCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err := res.resolve(expiredCtx, ref); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired caller resolve err = %v, want context.DeadlineExceeded", err)
	}
	if set, err := res.resolve(context.Background(), ref); err != nil || set == nil {
		t.Fatalf("retry after abandoned refresh = (%v, %v), want held keys", set != nil, err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("origin hit %d times after negativeTTL + abandoned caller, want 2", got)
	}
}
