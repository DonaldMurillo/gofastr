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
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/clientip"
)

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
