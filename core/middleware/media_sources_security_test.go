package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDefaultCSPAllowsMediaSources(t *testing.T) {
	if csp := cspOf(SecurityHeadersConfig{}); strings.Contains(csp, "media-src") {
		t.Fatalf("default CSP names media-src with no MediaSources: %q", csp)
	}
	const cdn = "https://media.example.com/tracks/"
	csp := cspOf(SecurityHeadersConfig{MediaSources: []string{cdn, "https://b.example", cdn}})
	if !strings.Contains(csp, "; media-src 'self' "+cdn+" https://b.example;") {
		t.Fatalf("media-src does not list 'self' then each source once: %q", csp)
	}
	if !strings.HasPrefix(csp, "default-src 'self'; ") || !strings.HasSuffix(csp, "trusted-types "+TrustedTypesPolicy) {
		t.Fatalf("MediaSources changed the rest of the default policy: %q", csp)
	}
	reported := cspOf(SecurityHeadersConfig{MediaSources: []string{cdn}, CSPReportURI: "/csp", NoTrustedTypes: true})
	if !strings.Contains(reported, "; media-src 'self' "+cdn+"; report-to ") {
		t.Fatalf("media-src lost beside reporting: %q", reported)
	}
	w, r := httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil)
	r.Header.Set("User-Agent", "facebookexternalhit/1.1")
	SecurityHeaders(SecurityHeadersConfig{MediaSources: []string{cdn}})(http.NotFoundHandler()).ServeHTTP(w, r)
	if preview := w.Header().Get("Content-Security-Policy"); !strings.Contains(preview, "; media-src 'self' "+cdn+";") || !strings.Contains(preview, "'allow-duplicates'") {
		t.Fatalf("a link-preview fetcher's policy lost media-src: %q", preview)
	}
}

func TestMediaSourcesRefusesHeaderBreakers(t *testing.T) {
	for _, bad := range []string{"", "https://a.example b", "https://a;script-src *", "https://a, default-src *",
		"https://a\nX: y", `https://a"`, "'unsafe-inline'", `https://a\b`} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("media source %q was accepted", bad)
				}
			}()
			SecurityHeaders(SecurityHeadersConfig{MediaSources: []string{bad}})
		}()
	}
}

func TestMediaSourcesRefusedBesideHostPolicy(t *testing.T) {
	defer func() {
		msg, _ := recover().(string)
		if !strings.Contains(msg, "MediaSources") || !strings.Contains(msg, "ContentSecurityPolicy") {
			t.Fatalf("MediaSources beside ContentSecurityPolicy did not panic naming both fields: %v", msg)
		}
	}()
	SecurityHeaders(SecurityHeadersConfig{ContentSecurityPolicy: "default-src 'self'", MediaSources: []string{"https://a.example"}})
}
