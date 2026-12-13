package relay

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/embed"
)

// The embed grant is a bearer credential the host checks by possession,
// and boot-embed.js sends it on every same-origin fetch from an embed
// frame. It, and every other X-Gofastr-* header, is the app's own and
// never reaches the vendor.
func TestEmbedGrantNotForwarded(t *testing.T) {
	if !strings.HasPrefix(embed.GrantHeader, appHeaderPrefix) {
		t.Fatalf("embed.GrantHeader %q is outside the swept %q prefix", embed.GrantHeader, appHeaderPrefix)
	}
	base, cap := startRelayCap(t, defaultCfg)
	req, _ := http.NewRequest(http.MethodGet, base+"/__gofastr/t/e/x", nil)
	req.Header.Set(embed.GrantHeader, "grant-token")
	req.Header.Set("X-Gofastr-Nav", "1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	_, _, _, _, h := cap.snapshot()
	for _, name := range []string{embed.GrantHeader, "X-Gofastr-Nav"} {
		if got := h.Get(name); got != "" {
			t.Errorf("%s reached upstream: %q", name, got)
		}
	}
}

// A vendor's Service-Worker-Allowed would let its script register a
// worker scoped past the mount, over every app page.
func TestServiceWorkerAllowedStripped(t *testing.T) {
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Service-Worker-Allowed", "/")
		w.WriteHeader(http.StatusOK)
	})
	res, err := http.Get(base + "/__gofastr/t/e/sw.js")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := res.Header.Values("Service-Worker-Allowed"); len(got) != 0 {
		t.Fatalf("Service-Worker-Allowed reached the browser: %q", got)
	}
}

// An upstream 103 Early Hints never reaches the browser (its headers
// skip modifyResponse, so an absolute Link preload would hand out the
// vendor origin), and the headers the host set before dispatch survive
// it: ReverseProxy clears the header map after writing a 1xx.
func TestEarlyHintsKeepHostHeaders(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Link", `<https://vendor.example/sdk.js>; rel=preload; as=script`)
		w.WriteHeader(http.StatusEarlyHints)
		w.Header().Del("Link")
		w.Header().Set("Content-Security-Policy", "script-src *")
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)
	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(New(defaultCfg(up.URL + "/cdn")))
	if err := app.InitPlugins(); err != nil {
		t.Fatalf("InitPlugins: %v", err)
	}
	router := app.Router()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Set("X-Frame-Options", "DENY")
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	var hints int
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{
		Got1xxResponse: func(int, textproto.MIMEHeader) error { hints++; return nil },
	})
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/__gofastr/t/e/x", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if hints != 0 {
		t.Errorf("the browser got %d informational responses, want none", hints)
	}
	if got := res.Header.Values("Content-Security-Policy"); len(got) != 2 || got[0] != "default-src 'self'" || got[1] != "script-src *" {
		t.Errorf("Content-Security-Policy = %q, want the host's then the vendor's", got)
	}
	if got := res.Header.Values("X-Frame-Options"); len(got) != 1 || got[0] != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if got := res.Header.Values("Link"); len(got) != 0 {
		t.Errorf("Link = %q, want none", got)
	}
}

// Trailers must not smuggle stripped headers in either direction: inbound
// request trailers never carry credentials/forwarding claims upstream, and
// outbound response trailers never carry vendor policy or cookies to clients.
func TestTrailersStrippedBothWays(t *testing.T) {
	for _, mode := range []string{"announced", "unannounced"} {
		t.Run("outbound_"+mode, func(t *testing.T) {
			assertOutboundTrailersStripped(t, mode)
		})
	}
	t.Run("inbound_credentials", assertInboundTrailersStripped)
}

func assertOutboundTrailersStripped(t *testing.T, mode string) {
	t.Helper()
	base := startRelay(t, defaultCfg, func(w http.ResponseWriter, _ *http.Request) {
		if mode == "announced" {
			w.Header().Set("Trailer", "Set-Cookie, Clear-Site-Data, Link, Strict-Transport-Security")
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "ok")
		w.(http.Flusher).Flush()
		prefix := ""
		if mode == "unannounced" {
			prefix = http.TrailerPrefix
		}
		w.Header().Set(prefix+"Set-Cookie", "vendor=1; Path=/")
		w.Header().Set(prefix+"Clear-Site-Data", `"*"`)
		w.Header().Set(prefix+"Link", `<https://vendor.example/sdk.js>; rel=preload`)
		w.Header().Set(prefix+"Strict-Transport-Security", "max-age=63072000")
	})
	res, err := http.Get(base + "/__gofastr/t/e/x")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	res.Body.Close()
	if len(res.Trailer) != 0 {
		t.Errorf("%s: upstream response trailers leaked to client: %v", mode, res.Trailer)
	}
	if got := res.Header.Values("Trailer"); len(got) != 0 {
		t.Errorf("%s: upstream Trailer announcement reached client: %q", mode, got)
	}
}

func assertInboundTrailersStripped(t *testing.T) {
	var gotTrailer http.Header
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		gotTrailer = r.Trailer.Clone()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)

	app := framework.NewApp(framework.WithoutDefaultMiddleware())
	app.RegisterPlugin(New(defaultCfg(up.URL + "/cdn")))
	if err := app.InitPlugins(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)

	conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	raw := "POST /__gofastr/t/e/ev HTTP/1.1\r\n" +
		"Host: app\r\n" +
		"Transfer-Encoding: chunked\r\n" +
		"Trailer: Cookie, Authorization, " + embed.GrantHeader + ", X-Forwarded-For\r\n\r\n" +
		"2\r\n{}\r\n0\r\n" +
		"Cookie: session=secret\r\n" +
		"Authorization: Bearer app-secret\r\n" +
		embed.GrantHeader + ": grant-secret\r\n" +
		"X-Forwarded-For: 203.0.113.7\r\n\r\n"
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if len(gotTrailer) != 0 {
		t.Errorf("inbound request trailers leaked credentials upstream: %v", gotTrailer)
	}
}
