package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func cspOf(cfg SecurityHeadersConfig) string {
	w := httptest.NewRecorder()
	SecurityHeaders(cfg)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	return w.Header().Get("Content-Security-Policy")
}

func TestDefaultCSPEnforcesTrustedTypes(t *testing.T) {
	if csp := cspOf(SecurityHeadersConfig{}); !strings.HasSuffix(csp, "; require-trusted-types-for 'script'; trusted-types "+TrustedTypesPolicy) {
		t.Fatalf("default CSP does not end in the Trusted Types directives: %q", csp)
	}
	if csp := cspOf(SecurityHeadersConfig{TrustedTypesPolicies: []string{"charts", "default", "charts", TrustedTypesPolicy}}); !strings.HasSuffix(csp, "trusted-types gofastr charts default") {
		t.Fatalf("extra policy names not listed once each after gofastr: %q", csp)
	}
	if csp := cspOf(SecurityHeadersConfig{NoTrustedTypes: true}); strings.Contains(csp, "trusted-types") {
		t.Fatalf("NoTrustedTypes kept a Trusted Types directive: %q", csp)
	}
	own := "default-src 'self'"
	if csp := cspOf(SecurityHeadersConfig{ContentSecurityPolicy: own, TrustedTypesPolicies: []string{"x"}}); csp != own {
		t.Fatalf("a host policy was rewritten: %q", csp)
	}
}

func TestTrustedTypesPolicyNameIsChecked(t *testing.T) {
	for _, bad := range []string{"", "a b", "x;script-src *", "'none'", "*", "a,b"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("policy name %q was accepted", bad)
				}
			}()
			SecurityHeaders(SecurityHeadersConfig{TrustedTypesPolicies: []string{bad}})
		}()
	}
	if got := TrustedTypesDirectives("a-b_c/d@e.f%g#h=i"); !strings.HasSuffix(got, "trusted-types gofastr a-b_c/d@e.f%g#h=i") {
		t.Fatalf("a name the grammar allows was not listed: %q", got)
	}
}

// Apple's link preview (iMessage) loads the page in WebKit and creates its
// own Trusted Types policy; a named allow-list makes it give up and show no
// card. Its fetch says facebookexternalhit, so a preview fetcher gets the
// same sink enforcement with any policy name, and only its response varies
// on User-Agent, so no cache hands that policy to a browser.
func TestPreviewFetcherGetsAnyPolicyName(t *testing.T) {
	const apple = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_11_1) AppleWebKit/601.2.4 (KHTML, like Gecko) Version/9.0.1 Safari/601.2.4 facebookexternalhit/1.1 Facebot Twitterbot/1.0"
	serve := func(cfg SecurityHeadersConfig, ua string) http.Header {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("User-Agent", ua)
		SecurityHeaders(cfg)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, r)
		return w.Header()
	}
	browser := serve(SecurityHeadersConfig{}, "Mozilla/5.0 (iPhone) AppleWebKit/605.1.15 Safari/604.1")
	bot := serve(SecurityHeadersConfig{CSPReportURI: "/csp"}, apple)
	for _, ua := range []string{"facebookexternalhit/1.1", "Twitterbot/1.0"} {
		if h := serve(SecurityHeadersConfig{}, ua); !strings.Contains(h.Get("Content-Security-Policy"), "trusted-types * 'allow-duplicates'") {
			t.Errorf("%s got %q", ua, h.Get("Content-Security-Policy"))
		}
	}
	if csp := browser.Get("Content-Security-Policy"); !strings.HasSuffix(csp, "trusted-types "+TrustedTypesPolicy) || browser.Get("Vary") != "" {
		t.Errorf("a browser got %q, Vary %q", csp, browser.Get("Vary"))
	}
	if csp := bot.Get("Content-Security-Policy"); !strings.Contains(csp, "; require-trusted-types-for 'script'; trusted-types * 'allow-duplicates'; report-to ") {
		t.Errorf("a preview fetcher got %q", csp)
	}
	if bot.Get("Vary") != "User-Agent" {
		t.Errorf("a preview fetcher's response varies on %q, want User-Agent", bot.Get("Vary"))
	}
	if csp := serve(SecurityHeadersConfig{NoTrustedTypes: true}, apple).Get("Content-Security-Policy"); strings.Contains(csp, "trusted-types") {
		t.Errorf("NoTrustedTypes gave a preview fetcher Trusted Types: %q", csp)
	}
	own := "default-src 'self'; trusted-types gofastr"
	if h := serve(SecurityHeadersConfig{ContentSecurityPolicy: own}, apple); h.Get("Content-Security-Policy") != own || h.Get("Vary") != "" {
		t.Errorf("a host policy was rewritten for a preview fetcher: %q", h.Get("Content-Security-Policy"))
	}
}

// With Trusted Types off, the policy names are never used, so a bad one
// does not stop the app from starting.
func TestNoTrustedTypesSkipsPolicyNames(t *testing.T) {
	SecurityHeaders(SecurityHeadersConfig{NoTrustedTypes: true, TrustedTypesPolicies: []string{"legacy policy"}})
}
