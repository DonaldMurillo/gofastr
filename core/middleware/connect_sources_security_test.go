package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDefaultCSPAllowsConnectSources(t *testing.T) {
	if csp := cspOf(SecurityHeadersConfig{}); strings.Contains(csp, "connect-src") {
		t.Fatalf("default CSP unexpectedly emitted connect-src: %q", csp)
	}
	const api = "https://api.github.com"
	const ws = "wss://stream.example.com"
	csp := cspOf(SecurityHeadersConfig{
		MediaSources:   []string{"https://cdn.example.com"},
		ConnectSources: []string{api, ws, api},
	})
	wantDir := "; media-src 'self' https://cdn.example.com; connect-src 'self' " + api + " " + ws + ";"
	if !strings.Contains(csp, wantDir) {
		t.Fatalf("default CSP missing combined media-src and deduplicated connect-src: %q", csp)
	}
	if !strings.HasSuffix(csp, "trusted-types "+TrustedTypesPolicy) {
		t.Fatalf("ConnectSources altered Trusted Types suffix: %q", csp)
	}

	reported := cspOf(SecurityHeadersConfig{
		ConnectSources: []string{api},
		CSPReportURI:   "/csp",
		NoTrustedTypes: true,
	})
	if !strings.Contains(reported, "; connect-src 'self' "+api+"; report-to ") {
		t.Fatalf("connect-src lost with reporting enabled: %q", reported)
	}

	rec, req := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("User-Agent", "Twitterbot/1.0")
	SecurityHeaders(SecurityHeadersConfig{ConnectSources: []string{api}})(http.NotFoundHandler()).ServeHTTP(rec, req)
	preview := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(preview, "; connect-src 'self' "+api+";") || !strings.Contains(preview, "'allow-duplicates'") {
		t.Fatalf("preview fetcher policy missing connect-src: %q", preview)
	}
}

func TestConnectSourcesRejectsMalformedAndHostPolicyConflict(t *testing.T) {
	cases := []struct {
		name string
		cfg  SecurityHeadersConfig
		want string
	}{
		{"blank", SecurityHeadersConfig{ConnectSources: []string{""}}, "connect source"},
		{"whitespace", SecurityHeadersConfig{ConnectSources: []string{"https://a.example b"}}, "connect source"},
		{"semicolon", SecurityHeadersConfig{ConnectSources: []string{"https://a;script-src *"}}, "connect source"},
		{"comma", SecurityHeadersConfig{ConnectSources: []string{"https://a, default-src *"}}, "connect source"},
		{"newline", SecurityHeadersConfig{ConnectSources: []string{"https://a\r\nX-Inject: 1"}}, "connect source"},
		{"double-quote", SecurityHeadersConfig{ConnectSources: []string{`https://a"`}}, "connect source"},
		{"single-quote", SecurityHeadersConfig{ConnectSources: []string{"'unsafe-inline'"}}, "connect source"},
		{"backslash", SecurityHeadersConfig{ConnectSources: []string{`https://a\b`}}, "connect source"},
		{
			"beside explicit CSP",
			SecurityHeadersConfig{
				ContentSecurityPolicy: "default-src 'self'",
				ConnectSources:        []string{"https://api.github.com"},
			},
			"ConnectSources",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				msg, _ := recover().(string)
				if !strings.Contains(msg, tc.want) {
					t.Errorf("expected panic containing %q, got %v", tc.want, msg)
				}
			}()
			SecurityHeaders(tc.cfg)
		})
	}
}
