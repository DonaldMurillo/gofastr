package webbotauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

// checkHostPublic runs inside parseAgentRef, which happens before the
// cache lookup and before fetchBounded takes its slot — so the fetch
// semaphore bounded fetches while nothing bounded the resolver calls.
// Concurrent requests naming distinct hostnames could open unbounded
// concurrent lookups, each cheap to ask for and up to dnsLookupTimeout
// long to answer.
func TestCheckHostPublic_LookupsAreBounded(t *testing.T) {
	// Saturate the package-wide lookup budget, then release it whatever
	// the test does next.
	for i := 0; i < maxConcurrentLookups; i++ {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < maxConcurrentLookups; i++ {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := checkHostPublic(ctx, "example.test")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("checkHostPublic resolved a hostname with no lookup slot available")
	}
	if !strings.Contains(err.Error(), "resolver busy") {
		t.Errorf("error = %v, want the refusal that names the exhausted budget", err)
	}
	// It must give up on the caller's deadline, not sit on the resolver.
	if elapsed > time.Second {
		t.Errorf("waited %s for a lookup slot; the caller's deadline should have ended it", elapsed)
	}
}

// A literal IP costs no network, so it must never queue behind the
// lookup budget: that path is the cheap refusal for internal targets and
// has to stay unconditional.
func TestCheckHostPublic_LiteralIPSkipsTheLookupBudget(t *testing.T) {
	for i := 0; i < maxConcurrentLookups; i++ {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < maxConcurrentLookups; i++ {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if err := checkHostPublic(ctx, "169.254.169.254"); err == nil {
		t.Fatal("link-local literal was allowed")
	} else if strings.Contains(err.Error(), "resolver busy") {
		t.Errorf("literal IP queued behind the lookup budget: %v", err)
	}
	if err := checkHostPublic(ctx, "93.184.216.34"); err != nil {
		t.Errorf("public literal refused: %v", err)
	}
}

// Property: parseAgentRef rejects port-only empty hosts and refuses every
// alternate spelling of an internal name or IP literal without consuming
// the DNS lookup budget.
func TestAgentRefRefusesEmptyAndAltHosts(t *testing.T) {
	for range maxConcurrentLookups {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxConcurrentLookups {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"port-only empty host", "https://:443"},
		{"trailing-dot internal name", "https://metadata.google.internal."},
		{"decimal loopback", "https://2130706433"},
		{"octal loopback", "https://0177.0.0.1"},
		{"ambiguous leading-zero 010", "https://010.0.0.1"},
		{"ambiguous leading-zero 0127", "https://0127.0.0.1"},
		{"IPv6 zone link-local", "https://[fe80::1%25eth0]"},
		{"unicode fullwidth localhost", "https://\uff4c\uff4f\uff43\uff41\uff4c\uff48\uff4f\uff53\uff54"},
	} {
		_, err := parseAgentRef(ctx, tc.raw, discoveryDirectory)
		if err == nil {
			t.Errorf("parseAgentRef(%s=%q) = nil, want refusal", tc.name, tc.raw)
			continue
		}
		if strings.Contains(err.Error(), "resolver busy") {
			t.Errorf("parseAgentRef(%s=%q) fell through to DNS lookup budget: %v", tc.name, tc.raw, err)
		}
	}
}

// Property: only canonical public IP literals skip the DNS lookup in
// checkHostPublic; a non-canonical spelling like 0xdeadbeef still enters
// the guarded lookup instead of short-circuiting as a public IP.
func TestLegacyPublicHostStillResolves(t *testing.T) {
	for range maxConcurrentLookups {
		dnsSem <- struct{}{}
	}
	t.Cleanup(func() {
		for range maxConcurrentLookups {
			<-dnsSem
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	if err := checkHostPublic(ctx, "0xdeadbeef"); !errors.Is(err, ErrResolverBusy) {
		t.Errorf("checkHostPublic(0xdeadbeef) = %v, want ErrResolverBusy (must not skip DNS)", err)
	}
	if err := checkHostPublic(ctx, "93.184.216.34"); err != nil {
		t.Errorf("checkHostPublic(canonical public IP) = %v, want nil", err)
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

	// Internal target via DNS must classify as OutcomeInvalid (including cached)
	// and never leak internal IPs or hostnames in the 403 problem body.
	for i := range 2 {
		if res := ver.VerifyRequest(req(`sig1="https://corp.example"`)); res.Outcome != OutcomeInvalid {
			t.Fatalf("pass %d: internal DNS target outcome = %s (%s), want invalid", i, res.Outcome, res.Reason)
		}
	}
	assertCleanProblemJSON(t, mw, req(`sig1="https://corp.example"`), http.StatusForbidden, "127.0.0.1", "corp.example")
	assertCleanProblemJSON(t, mw, req(`sig1="https://169.254.169.254"`), http.StatusForbidden, "169.254.169.254")

	// Saturated DNS -> 503 valid JSON, no hostname leaked.
	verBusy := New(true, nil)
	mwBusy := verBusy.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	saturateDNS(t)
	assertCleanProblemJSON(t, mwBusy, req(`sig1="https://secret-bot.example"`), http.StatusServiceUnavailable, "secret-bot.example")
}

// Require mode answers an invalid signature (here an agent whose host
// resolves to an internal address) with the same 403 body as an unsigned
// request, so the body cannot be used to probe which hostnames resolve
// privately.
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
