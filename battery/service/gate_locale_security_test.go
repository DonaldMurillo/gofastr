package service

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
)

// localeGateApp is an app with path locales en (plain) and pl (under /pl/),
// the gate wrapped around its whole server the way Init installs it, a
// gated route, a stand-in for a framework route and an open one. It
// returns the address the app listens on.
func localeGateApp(t *testing.T, open []string) string {
	t.Helper()
	cat := i18n.NewMapCatalog()
	cat.Set("pl", pageSignIn.Key(), i18n.Message{Text: "Zaloguj się"})
	app := framework.NewApp(framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	g := newTestGate(t, false)
	g.open = open
	// An outer wrapper that rewrites the path, as an alias or mount does: the
	// gate judges the path it wrote, not the locale the request named.
	app.WrapServer(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			alias := map[string]string{"/alias-pl": "/pl/gated", "/alias-api": "/pl/api/things", "/alias-en": "/en/api/things"}
			if to, ok := alias[r.URL.Path]; ok {
				r.URL.Path = to
			}
			next.ServeHTTP(w, r)
		})
	})
	app.WrapServer(g.wrap)
	text := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }
	}
	app.Router().Get("/gated", text("gated"))
	app.Router().Get("/__gofastr/private", text("private"))
	app.Router().Get("/api/things", text("open"))
	ready := make(chan string, 1)
	app.OnReady(func(addr string) {
		if _, p, err := net.SplitHostPort(addr); err == nil {
			if port, err := strconv.Atoi(p); err == nil {
				g.pin(port, nil)
			}
		}
		select {
		case ready <- addr:
		default:
		}
	})
	go func() { _ = app.Start("127.0.0.1:0") }()
	addr := <-ready
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
	})
	return addr
}

// With path locales the router strips /<locale>/ before it routes, and the
// gate wraps the whole server outside it. A path is open by what the
// router dispatches it to, never by the request line's first segment:
// else an open prefix that spells a locale (/pl) opened every gated route
// as /pl/<path>, and an open /api stayed gated behind /pl/.
func TestGateJudgesThePathTheRouterRoutes(t *testing.T) {
	addr := localeGateApp(t, []string{"/api", "/pl"})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/things", http.StatusOK},
		{"/pl/api/things", http.StatusOK},
		{"/pl/gated", http.StatusUnauthorized},
		{"/pl", http.StatusUnauthorized},
		{"/pl/__gofastr/private", http.StatusUnauthorized},
		{"/en/api/things", http.StatusUnauthorized},
		{"/alias-pl", http.StatusUnauthorized},
		{"/alias-api", http.StatusOK},
		{"/alias-en", http.StatusUnauthorized},
	} {
		resp, err := client.Get("http://" + addr + c.path)
		if err != nil {
			t.Fatalf("GET %s: %v", c.path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("GET %s with no session = %d %q; want %d", c.path, resp.StatusCode, body, c.want)
		}
	}
}
