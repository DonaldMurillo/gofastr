package service

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
)

func assertGateCode(t *testing.T, g *gate, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := serveGate(g, r)
	if rec.Code != want {
		t.Fatalf("%s %s (Host=%s) = %d, want %d", r.Method, r.URL, r.Host, rec.Code, want)
	}
	return rec
}

func reqWithCookie(method, host, path, body string, c *http.Cookie) *http.Request {
	r := request(method, host, path, body)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}

func TestGateRefusesEverythingBeforePin(t *testing.T) {
	g := must(newGate("hello service open", "0123456789abcdef0123456789abcdef-secret", time.Hour, false))(t)
	for _, host := range []string{gateHost, "localhost:47811", ""} {
		assertGateCode(t, g, request(http.MethodGet, host, "/", ""), http.StatusForbidden)
	}
}

func TestGateRefusesRebindingHost(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	for _, host := range []string{"attacker.example:47811", "127.0.0.1:47812", "127.0.0.1", "0.0.0.0:47811", "[::1]:47811"} {
		assertGateCode(t, g, reqWithCookie(http.MethodGet, host, "/", "", c), http.StatusForbidden)
	}
}

func TestGateAcceptsLoopbackAndAllowHosts(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	for _, host := range []string{gateHost, "proxy.internal:8443"} {
		assertGateCode(t, g, reqWithCookie(http.MethodGet, host, "/", "", c), http.StatusOK)
	}
	r := reqWithCookie(http.MethodPost, "localhost:47811", "/", "x=1", c)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	assertGateCode(t, g, r, http.StatusOK)
}

func TestGateRedirectsLocalhostToLoopbackIP(t *testing.T) {
	g := newTestGate(t, false)
	for _, host := range []string{"localhost:47811", "LOCALHOST:47811"} {
		rec := assertGateCode(t, g, request(http.MethodGet, host, "/x?y=1", ""), http.StatusTemporaryRedirect)
		if rec.Header().Get("Location") != "http://127.0.0.1:47811/x?y=1" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: loc=%q cc=%q", host, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"))
		}
	}
	assertGateCode(t, g, request(http.MethodGet, "localhost:47812", "/", ""), http.StatusForbidden)
}

func TestGateNoSessionIs401NoStore(t *testing.T) {
	rec := assertGateCode(t, newTestGate(t, false), request(http.MethodGet, gateHost, "/__gofastr/sse", ""), http.StatusUnauthorized)
	if rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), "hello service open") {
		t.Fatalf("cc=%q body=%q", rec.Header().Get("Cache-Control"), rec.Body.String())
	}
}

func TestGateRefusesCrossSiteUnsafeMethod(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	for _, tc := range []struct {
		site string
		want int
	}{{"cross-site", http.StatusForbidden}, {"same-origin", http.StatusOK}} {
		r := reqWithCookie(http.MethodPost, gateHost, "/api/things", "x=1", c)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		assertGateCode(t, g, r, tc.want)
	}
}

func TestGateSessionCookieAttributes(t *testing.T) {
	c := signIn(t, newTestGate(t, false))
	if c.Name != "gofastr_service_47811" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Expires.IsZero() {
		t.Fatalf("bad cookie: %+v", c)
	}
}

func TestGateTokenIsSingleUse(t *testing.T) {
	g := newTestGate(t, false)
	body := "t=" + url.QueryEscape(must(g.mintToken())(t))
	assertGateCode(t, g, request(http.MethodPost, gateHost, loginPath, body), http.StatusOK)
	assertGateCode(t, g, request(http.MethodPost, gateHost, loginPath, body), http.StatusForbidden)
}

func TestGateWrongTokenBurnsNothing(t *testing.T) {
	g := newTestGate(t, false)
	tok := must(g.mintToken())(t)
	for _, bad := range []string{"", "nope", tok + "x", strings.ToUpper(tok)} {
		assertGateCode(t, g, request(http.MethodPost, gateHost, loginPath, "t="+url.QueryEscape(bad)+"&z=1"), http.StatusForbidden)
	}
	if !g.redeem(tok) {
		t.Fatal("wrong guess burned live token")
	}
}

func TestGateTokenExpires(t *testing.T) {
	g, now := newTestGate(t, false), time.Now()
	g.now = func() time.Time { return now }
	tok := must(g.mintToken())(t)
	now = now.Add(loginTokenTTL)
	if g.redeem(tok) {
		t.Fatal("token redeemed at expiry")
	}
}

func TestGateCapsPendingTokens(t *testing.T) {
	g, now := newTestGate(t, false), time.Now()
	g.now = func() time.Time { return now }
	for range maxPendingTokens {
		must(g.mintToken())(t)
	}
	if _, err := g.mintToken(); err == nil {
		t.Fatal("minted past cap")
	}
	now = now.Add(loginTokenTTL)
	must(g.mintToken())(t)
}

func TestGateLoginGETNeedsHatch(t *testing.T) {
	g := newTestGate(t, false)
	tok := must(g.mintToken())(t)
	assertGateCode(t, g, request(http.MethodGet, gateHost, loginPath+"?t="+url.QueryEscape(tok), ""), http.StatusMethodNotAllowed)
	if !g.redeem(tok) {
		t.Fatal("refused GET burned token")
	}
	g = newTestGate(t, true)
	assertGateCode(t, g, request(http.MethodGet, gateHost, loginPath+"?t="+url.QueryEscape(must(g.mintToken())(t)), ""), http.StatusOK)
}

func TestGateLoginBodyIsBounded(t *testing.T) {
	assertGateCode(t, newTestGate(t, false), request(http.MethodPost, gateHost, loginPath, "t="+strings.Repeat("a", maxLoginBody+1)), http.StatusBadRequest)
}

func TestGateLoginStillChecksHost(t *testing.T) {
	g := newTestGate(t, false)
	assertGateCode(t, g, request(http.MethodPost, "attacker.example:47811", loginPath, "t="+url.QueryEscape(must(g.mintToken())(t))), http.StatusForbidden)
}

func TestGateRefusesForgedSessions(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	other := must(newGate("hello service open", "another-secret-another-secret-another", time.Hour, false))(t)
	other.pin(gatePort, nil)
	foreign, _, err := other.mintSession()
	noErr(t, err)
	parts := strings.Split(c.Value, ".")
	for _, v := range []string{
		foreign, parts[0] + ".9999999999." + parts[2] + "." + parts[3],
		strings.Join(parts[:3], "."), "v2" + c.Value[2:],
		c.Value[:len(c.Value)-1] + string(rune(c.Value[len(c.Value)-1]^1)), "",
	} {
		assertGateCode(t, g, reqWithCookie(http.MethodGet, gateHost, "/", "", &http.Cookie{Name: c.Name, Value: v}), http.StatusUnauthorized)
	}
}

func TestGateSessionExpires(t *testing.T) {
	g, now := newTestGate(t, false), time.Now()
	g.now = func() time.Time { return now }
	c := signIn(t, g)
	now = now.Add(time.Hour + time.Second)
	assertGateCode(t, g, reqWithCookie(http.MethodGet, gateHost, "/", "", c), http.StatusUnauthorized)
}

func TestGateCookieIsPortScoped(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	assertGateCode(t, g, reqWithCookie(http.MethodGet, gateHost, "/", "", &http.Cookie{Name: "gofastr_service_47812", Value: c.Value}), http.StatusUnauthorized)
}

func TestGateStaleDuplicateCookieDoesNotLogOut(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	r := reqWithCookie(http.MethodGet, gateHost, "/", "", &http.Cookie{Name: c.Name, Value: "v1.1.stale.sig"})
	r.AddCookie(c)
	assertGateCode(t, g, r, http.StatusOK)
}

func TestGateRefusalsEchoNoSecret(t *testing.T) {
	const secret = "SECRETVALUE0123456789"
	g := newTestGate(t, false)
	cookie := &http.Cookie{Name: g.cookieName(), Value: "v1.9999999999." + secret + ".sig"}
	r4 := reqWithCookie(http.MethodPost, gateHost, "/", "x=1", cookie)
	r4.Header.Set("Origin", "https://attacker.example")
	for _, r := range []*http.Request{
		request(http.MethodPost, gateHost, loginPath, "t="+secret),
		request(http.MethodGet, gateHost, loginPath+"?t="+secret, ""),
		request(http.MethodPost, gateHost, loginPath, "t="+secret+strings.Repeat("a", maxLoginBody)),
		reqWithCookie(http.MethodGet, gateHost, "/", "", cookie),
		r4,
	} {
		if rec := serveGate(g, r); rec.Code < 400 || strings.Contains(rec.Body.String(), secret) || strings.Contains(fmt.Sprint(rec.Header()), secret) {
			t.Errorf("%s %s: code=%d leaked secret", r.Method, r.URL, rec.Code)
		}
	}
}

func TestGateLoginAcceptsFilePageAndAnswersWithAPage(t *testing.T) {
	g := newTestGate(t, false)
	r := request(http.MethodPost, gateHost, loginPath, "t="+url.QueryEscape(must(g.mintToken())(t)))
	r.Header.Set("Origin", "null")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := assertGateCode(t, g, r, http.StatusOK)
	if rec.Header().Get("Location") != "" || len(rec.Result().Cookies()) != 1 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("loc=%q cookies=%d ct=%q", rec.Header().Get("Location"), len(rec.Result().Cookies()), rec.Header().Get("Content-Type"))
	}
}

func localeGateApp(t *testing.T, open []string) string {
	t.Helper()
	cat := i18n.NewMapCatalog()
	cat.Set("pl", pageSignIn.Key(), i18n.Message{Text: "Zaloguj się"})
	app := framework.NewApp(framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	g := newTestGate(t, false)
	g.open = open
	app.WrapServer(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if to, ok := map[string]string{"/alias-pl": "/pl/gated", "/alias-api": "/pl/api/things", "/alias-en": "/en/api/things"}[r.URL.Path]; ok {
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

func TestGateJudgesThePathTheRouterRoutes(t *testing.T) {
	addr := localeGateApp(t, []string{"/api", "/pl"})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/things", http.StatusOK}, {"/pl/api/things", http.StatusOK}, {"/pl/gated", http.StatusUnauthorized},
		{"/pl", http.StatusUnauthorized}, {"/pl/__gofastr/private", http.StatusUnauthorized}, {"/en/api/things", http.StatusUnauthorized},
		{"/alias-pl", http.StatusUnauthorized}, {"/alias-api", http.StatusOK}, {"/alias-en", http.StatusUnauthorized},
	} {
		resp := must(client.Get("http://" + addr + c.path))(t)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("GET %s = %d %q, want %d", c.path, resp.StatusCode, body, c.want)
		}
	}
}

func newOpenGate(t *testing.T) *gate {
	t.Helper()
	g := newTestGate(t, false)
	g.open, g.user = []string{"/api"}, localapp.ForID("local-user")
	return g
}

var whoApp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if u, ok := handler.GetUser(r.Context()); ok {
		if lu, ok := u.(*localapp.User); ok {
			_, _ = w.Write([]byte(lu.GetID()))
			return
		}
	}
	_, _ = w.Write([]byte("anonymous"))
})

func serveWho(g *gate, r *http.Request) (int, string) {
	rec := httptest.NewRecorder()
	g.wrap(whoApp).ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func TestOpenPrefixPassesWithoutSessionAsAnonymous(t *testing.T) {
	g := newOpenGate(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if code, body := serveWho(g, request(method, gateHost, "/api/things", "")); code != http.StatusOK || body != "anonymous" {
			t.Errorf("%s /api/things = %d %q", method, code, body)
		}
	}
}

func TestOpenPrefixLeavesEverythingElseGated(t *testing.T) {
	g := newOpenGate(t)
	for _, p := range []string{"/", "/admin", "/apix", "/api/../admin", "/api//x", "/api%2F..%2Fadmin", "/__gofastr/sse"} {
		if code, _ := serveWho(g, request(http.MethodGet, gateHost, p, "")); code != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", p, code)
		}
	}
}

func TestOpenPrefixKeepsHostPin(t *testing.T) {
	g := newOpenGate(t)
	if code, _ := serveWho(g, request(http.MethodGet, "attacker.example:47811", "/api/things", "")); code != http.StatusForbidden {
		t.Fatalf("rebinding Host = %d", code)
	}
	if code, _ := serveWho(g, request(http.MethodGet, "proxy.internal:8443", "/api/things", "")); code != http.StatusOK {
		t.Fatalf("AllowHosts Host = %d", code)
	}
}

func TestOpenPrefixKeepsCrossSiteRefusal(t *testing.T) {
	r := request(http.MethodPost, gateHost, "/api/things", "x=1")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := serveWho(newOpenGate(t), r); code != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d", code)
	}
}

func TestOpenPrefixLetsPreflightedCrossOriginWritesThrough(t *testing.T) {
	g := newOpenGate(t)
	r := request(http.MethodPost, gateHost, "/api/things", "")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := serveWho(g, r); code != http.StatusOK {
		t.Fatalf("cross-site JSON POST open = %d", code)
	}
	pre := request(http.MethodOptions, gateHost, "/api/things", "")
	pre.Header.Set("Sec-Fetch-Site", "cross-site")
	pre.Header.Set("Origin", "https://spa.example")
	pre.Header.Set("Access-Control-Request-Method", "POST")
	if code, _ := serveWho(g, pre); code != http.StatusOK {
		t.Fatalf("CORS preflight open = %d", code)
	}
	r = reqWithCookie(http.MethodPost, gateHost, "/admin", "", signIn(t, g))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := serveWho(g, r); code != http.StatusForbidden {
		t.Fatalf("cross-site JSON POST gated = %d", code)
	}
}

func TestOpenPrefixAnswerIsNoStore(t *testing.T) {
	rec := httptest.NewRecorder()
	newOpenGate(t).wrap(whoApp).ServeHTTP(rec, request(http.MethodGet, gateHost, "/api/things", ""))
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

func TestOpenPrefixSignedInStaysSignedIn(t *testing.T) {
	g := newOpenGate(t)
	if code, body := serveWho(g, reqWithCookie(http.MethodGet, gateHost, "/api/things", "", signIn(t, g))); code != http.StatusOK || body != "local-user" {
		t.Fatalf("signed-in open = %d %q", code, body)
	}
}

func TestOpenPrefixSkipsLoopbackRedirect(t *testing.T) {
	g := newOpenGate(t)
	if code, _ := serveWho(g, request(http.MethodGet, "localhost:47811", "/api/things", "")); code != http.StatusOK {
		t.Fatalf("localhost open = %d", code)
	}
	if code, _ := serveWho(g, request(http.MethodGet, "localhost:47811", "/admin", "")); code != http.StatusTemporaryRedirect {
		t.Fatalf("localhost gated = %d", code)
	}
}

func TestBindAddressHosts(t *testing.T) {
	b := &Battery{cfg: Config{BindAddress: "192.168.1.20", AllowHosts: []string{"host.docker.internal:47811"}}}
	got := b.extraHosts(47811)
	slices.Sort(got)
	if !slices.Equal(got, []string{"192.168.1.20:47811", "host.docker.internal:47811"}) ||
		!slices.Equal((&Battery{cfg: Config{BindAddress: "::1"}}).extraHosts(47811), []string{"[::1]:47811"}) ||
		!slices.Equal((&Battery{cfg: Config{BindAddress: "::"}}).extraHosts(47811), []string{"[::1]:47811"}) {
		t.Fatal("extraHosts mismatch")
	}
	wild := &Battery{cfg: Config{BindAddress: "0.0.0.0"}}
	if len(wild.extraHosts(1)) != 0 || !wild.boundHostOK("0.0.0.0") || !wild.boundHostOK("::") || !b.boundHostOK("192.168.1.20") || b.boundHostOK("127.0.0.1") || (&Battery{}).boundHostOK("0.0.0.0") {
		t.Fatal("boundHostOK / wildcard mismatch")
	}
	for in, want := range map[string]string{
		"0.0.0.0:47811": "127.0.0.1:47811", "[::]:47811": "[::1]:47811", "192.168.1.20:47811": "192.168.1.20:47811",
	} {
		if got := browserAddr(in); got != want {
			t.Errorf("browserAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewCopiesOpenPrefixes(t *testing.T) {
	prefixes, hosts := []string{"/api"}, []string{"proxy.internal:8443"}
	b := New(Config{ID: "dev.gofastr.hello", Port: 47811, OpenPrefixes: prefixes, AllowHosts: hosts})
	noErr(t, b.err)
	prefixes[0], hosts[0] = "/", "attacker.example:80"
	if b.cfg.OpenPrefixes[0] != "/api" || b.cfg.AllowHosts[0] != "proxy.internal:8443" {
		t.Fatalf("aliased slices: %v %v", b.cfg.OpenPrefixes, b.cfg.AllowHosts)
	}
}

func pagesCtx(tag string) context.Context {
	cat := i18n.NewMapCatalog()
	for k, v := range map[string]string{
		"service.signing_in": "جارٍ تسجيل الدخول", "service.sign_in": "تسجيل الدخول",
		"service.signed_in": "تم تسجيل الدخول.", "service.continue": "متابعة",
	} {
		cat.Set("ar", k, i18n.Message{Text: v})
	}
	return i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: tag})
}

func TestSignInPageSpeaksLocale(t *testing.T) {
	page := signInPage(pagesCtx("ar"), "http://127.0.0.1:1/__login", "tok")
	for _, want := range []string{`<html lang="ar" dir="rtl">`, "<title>جارٍ تسجيل الدخول</title>", `<button type="submit">تسجيل الدخول</button>`} {
		if !strings.Contains(page, want) {
			t.Errorf("sign-in page lacks %q", want)
		}
	}
}

func TestSignedInPageSpeaksLocale(t *testing.T) {
	page := signedInPage(pagesCtx("ar"))
	for _, want := range []string{`<html lang="ar" dir="rtl">`, `<p>تم تسجيل الدخول. <a href="/">متابعة</a></p>`} {
		if !strings.Contains(page, want) {
			t.Errorf("signed-in page lacks %q", want)
		}
	}
	if en := signedInPage(context.Background()); !strings.Contains(en, `<html lang="en" dir="ltr">`) || !strings.Contains(en, "Signed in.") {
		t.Errorf("English page:\n%s", en)
	}
}

func TestOpenPageUsesEnvLocale(t *testing.T) {
	t.Setenv("LANGUAGE", "")
	t.Setenv("LC_ALL", "ar_EG.UTF-8")
	cat := i18n.NewMapCatalog()
	cat.Set("ar", "service.sign_in", i18n.Message{Text: "تسجيل الدخول"})
	prev := i18n.Default()
	i18n.SetDefault(i18n.NewTranslator(cat, "en"))
	defer i18n.SetDefault(prev)
	if page := signInPage(openCtx(), "http://127.0.0.1:1/__login", "tok"); !strings.Contains(page, `<html lang="ar" dir="rtl">`) || !strings.Contains(page, "تسجيل الدخول</button>") {
		t.Fatalf("open page ignored LC_ALL:\n%s", page)
	}
}

func bridge(t *testing.T, d *devRun) (io.WriteCloser, *bufio.Scanner, <-chan error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- d.b.mcpBridge(true, "", inR, outW); outW.Close() }()
	t.Cleanup(func() { inW.Close() })
	return inW, bufio.NewScanner(outR), done
}

func readLine(t *testing.T, sc *bufio.Scanner) string {
	t.Helper()
	got := make(chan bool, 1)
	go func() { got <- sc.Scan() }()
	if !waitChan(t, got, 10*time.Second, "bridge line") {
		t.Fatalf("bridge closed stdout: %v", sc.Err())
	}
	return sc.Text()
}

func TestMCPBridgeRunsAsLocalUser(t *testing.T) {
	keepOwnerExtractor(t)
	d := startDevRun(t)
	stored := must(localapp.LoadOrMint(d.l.dir))(t)
	in, out, done := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n")
	if line := readLine(t, out); !strings.Contains(line, `"id":1`) || !strings.Contains(line, `"serverInfo"`) {
		t.Fatalf("initialize = %s", line)
	}
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"+`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami"}}`+"\n")
	if line := readLine(t, out); !strings.Contains(line, `"id":2`) || !strings.Contains(line, stored.GetID()) {
		t.Fatalf("whoami = %s, want %q", line, stored.GetID())
	}
	in.Close()
	noErr(t, waitChan(t, done, 10*time.Second, "bridge exit"))
}

func TestMCPSessionEndsOnStop(t *testing.T) {
	d := startDevRun(t)
	in, out, done := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	readLine(t, out)
	must(callControl(d.l.socketPath(), "stop"))(t)
	waitChan(t, d.done, 15*time.Second, "daemon stop")
	waitChan(t, done, 5*time.Second, "bridge exit")
	d.done <- nil
}

func TestMCPBridgeNotRunning(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	if err := b.mcpBridge(true, "", strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "service run") {
		t.Fatalf("err = %v", err)
	}
	if err := b.mcpBridge(false, "relative/dir", strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative --state-dir = %v", err)
	}
}

func TestMCPSessionEndsBeforeDrain(t *testing.T) {
	d := startDevRun(t)
	in, _, done := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hold"}}`+"\n")
	waitChan(t, d.holding, 10*time.Second, "hold start")
	must(callControl(d.l.socketPath(), "stop"))(t)
	if waitChan(t, d.held, 15*time.Second, "hold cancel") {
		t.Fatal("App drained before tool call cancelled")
	}
	waitChan(t, d.done, 15*time.Second, "daemon stop")
	waitChan(t, done, 5*time.Second, "bridge exit")
	d.done <- nil
}

func TestStopBudgetWithStuckTool(t *testing.T) {
	prevStop, prevMCP := stopTimeout, mcpStopWait
	stopTimeout, mcpStopWait = 800*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { stopTimeout, mcpStopWait = prevStop, prevMCP })
	d := startDevRun(t)
	in, _, _ := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"stuck"}}`+"\n")
	waitChan(t, d.stuck, 10*time.Second, "stuck start")
	start := time.Now()
	must(callControl(d.l.socketPath(), "stop"))(t)
	waitChan(t, d.done, 15*time.Second, "daemon stop")
	if took := time.Since(start); took > stopTimeout+400*time.Millisecond {
		t.Fatalf("stop took %s with %s budget", took, stopTimeout)
	}
	d.done <- nil
}

func TestCloseBoundsAStuckSession(t *testing.T) {
	const bound = 300 * time.Millisecond
	prev := closeWait
	closeWait = bound
	t.Cleanup(func() { closeWait = prev })
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	stuckServer := func() *controlServer {
		ln := must(listenControl(filepath.Join(shortTempDir(t), "c.sock")))(t)
		cs := &controlServer{ln: ln, handle: echoOp, log: slog.New(slog.DiscardHandler), mcp: func(context.Context, io.Reader, io.Writer) { <-stuck }}
		go cs.serve()
		c, _, _, err := openControl(ln.Addr().String(), "mcp")
		noErr(t, err)
		t.Cleanup(func() { c.Close() })
		return cs
	}
	within := func(name string, f func()) {
		start := time.Now()
		f()
		if d := time.Since(start); d > bound+bound/2 {
			t.Fatalf("%s took %s with %s bound", name, d, bound)
		}
	}
	within("Close", stuckServer().Close)
	cs := stuckServer()
	within("endMCP then closeUntil", func() {
		deadline := time.Now().Add(bound)
		cs.endMCP(deadline)
		cs.closeUntil(deadline)
	})
}

func TestControlMCPRefusals(t *testing.T) {
	if _, _, _, err := openControl(startControl(t, echoOp), "mcp"); err == nil || !strings.Contains(err.Error(), "serves no MCP") {
		t.Fatalf("err = %v", err)
	}
	release := make(chan struct{})
	defer close(release)
	path := startControlServer(t, &controlServer{handle: echoOp, mcp: func(context.Context, io.Reader, io.Writer) { <-release }})
	var open []net.Conn
	defer func() {
		for _, c := range open {
			c.Close()
		}
	}()
	for range maxMCPSessions {
		c, _, _, err := openControl(path, "mcp")
		noErr(t, err)
		open = append(open, c)
	}
	if _, _, _, err := openControl(path, "mcp"); err == nil || !strings.Contains(err.Error(), "too many MCP sessions") {
		t.Fatalf("session %d: err = %v", maxMCPSessions+1, err)
	}
}

func TestDaemonRecordsMCPCommand(t *testing.T) {
	t.Setenv(localrun.EnvDir, t.TempDir())
	d := startDevRun(t)
	recs := must(localrun.List())(t)
	if len(recs) != 1 {
		t.Fatalf("records = %+v", recs)
	}
	if r := recs[0]; r.Service != d.b.cfg.ID || !r.Dev || len(r.MCPCommand) != 6 ||
		!slices.Equal(r.MCPCommand[1:], []string{"service", "mcp", "--dev", "--state-dir", d.l.dir}) || r.URL != "http://"+d.addr {
		t.Fatalf("record = %+v", r)
	}
}

func TestRecordedMCPCommandFindsItsDaemon(t *testing.T) {
	d := startDevRun(t)
	argv := Runtime{DataDir: d.l.dir, Dev: true}.MCPCommand()
	t.Setenv(dataDirEnv, "relative")
	if _, err := d.b.layoutFor(true); err == nil {
		t.Fatal("layout still resolves")
	}
	var out strings.Builder
	d.b.cfg.Stdin, d.b.cfg.Stdout = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &out
	noErr(t, d.b.dispatch(context.Background(), argv[2:], nil))
	if !strings.Contains(out.String(), `"id":1`) {
		t.Fatalf("reply = %q", out.String())
	}
}
