package webbotauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/middleware"
)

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
	r.Header.Set("Signature", `sig1=:AAAA:`)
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
			r.Header.Set("Signature", `sig1=:AAAA:`)
			r.Header.Set("Signature-Agent", tc.agent)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || !strings.Contains(rec.Body.String(), "resolver busy") {
				t.Fatalf("code=%d retry=%q body=%q", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
			}
		})
	}
}
