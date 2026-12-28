package pluginhost_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/pluginhost"
)

func checkForwardedProtoCase(t *testing.T, trusted []string, remote, want string) {
	t.Helper()
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{TrustedProxies: trusted}))
	srv := pluginhost.NewAssetServer(nil, "/__p", nil)
	srv.AddBytes("/__p/frame.html", "", true, []byte("FRAME"), pluginhost.WithCache(pluginhost.CachePublicImmutable))
	srv.Register(app.Router())
	req := httptest.NewRequest(http.MethodGet, "/__p/frame.html", nil)
	req.Host, req.RemoteAddr = "app.example.com", remote
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "; default-src "+want+";") {
		t.Fatalf("status=%d CSP=%q want origin %s", rec.Code, rec.Header().Get("Content-Security-Policy"), want)
	}
	vary := map[string]bool{}
	for _, line := range rec.Header().Values("Vary") {
		for _, f := range strings.Split(line, ",") {
			vary[strings.ToLower(strings.TrimSpace(f))] = true
		}
	}
	for _, f := range []string{"host", "x-forwarded-proto"} {
		if !vary[f] {
			t.Errorf("Vary lacks %s: %q", f, rec.Header().Values("Vary"))
		}
	}
}

func TestFramedCSPForwardedProtoTrust(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted []string
		remote  string
		want    string
	}{
		{"untrusted peer", []string{"10.0.0.0/8"}, "203.0.113.9:4444", "http://app.example.com"},
		{"no proxies configured", nil, "10.1.2.3:4444", "http://app.example.com"},
		{"trusted proxy", []string{"10.0.0.0/8"}, "10.1.2.3:4444", "https://app.example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) { checkForwardedProtoCase(t, tc.trusted, tc.remote, tc.want) })
	}
}
