package uihost

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

type panicScreen struct{}

func (panicScreen) Render() render.HTML { panic("test: screen render boom") }

func serveExpectNoPanic(t *testing.T, ds *UIHost, path string) {
	t.Helper()
	noPanic(t, func() { _ = get(ds, path) })
}

type r4GateUser struct{}

func (r4GateUser) GetID() string      { return "u-r4" }
func (r4GateUser) GetEmail() string   { return "r4@example.com" }
func (r4GateUser) GetRoles() []string { return nil }

type idleConn struct{}

func (idleConn) Recheck(context.Context, []string, bool) bool { return true }
func (idleConn) AdmittedAs(context.Context) bool              { return true }
func (idleConn) Close()                                       {}

func signedIn(user, tenantID, session string) context.Context {
	ctx := tenant.SetTenantID(context.Background(), tenantID)
	return handler.SetCredential(handler.SetUser(ctx, &testPresenceUser{id: user}), session)
}

func postJSON(h http.Handler, path, body string, hdrs ...string) *httptest.ResponseRecorder {
	return serveBody(h, http.MethodPost, path, body, append([]string{"Content-Type", "application/json"}, hdrs...)...)
}

func newActionCompHost(actionName string, fn func(*component.ComponentContext)) *UIHost {
	ds := newTestUIHost()
	ds.CompileActions("test-comp", &actionTestComp{actions: func() { component.On(actionName, fn) }})
	return ds
}

func newProxiedRequest(method, target, host, remote string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Host = host
	r.RemoteAddr = remote
	r.Header.Set("X-Forwarded-Proto", "https")
	return r
}

func newTrustedOptHost(trusted []string, extra ...Option) *UIHost {
	if trusted != nil {
		extra = append(extra, WithTrustedProxies(trusted...))
	}
	return newBareHomeHost(extra...)
}

type actionRanFlags struct{ safe, danger bool }

func strictActionHarness(t *testing.T) (post func(string) *httptest.ResponseRecorder, id string, ran *actionRanFlags) {
	t.Helper()
	ran = &actionRanFlags{}
	comp := &actionTestComp{html: "<p>dup</p>", actions: func() {
		component.On("safe", func(*component.ComponentContext) { ran.safe = true })
		component.On("danger", func(*component.ComponentContext) { ran.danger = true })
	}}
	a := app.NewApp("dup-action-keys")
	a.RegisterScreen(app.NewScreen("/dup", comp).WithTitle("Dup"), nil)
	ds := New(a)
	ds.AutoCompileActions()

	ds.mu.RLock()
	for k := range ds.actionHandlers {
		if id == "" || k == "dup" {
			id = k
		}
	}
	ds.mu.RUnlock()
	if id == "" {
		t.Fatal("setup: no server actions compiled")
	}
	tok := ds.CreateSession().Token
	post = func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: tok})
		return serveReq(ds, req)
	}
	wantStatus(t, post(`{"action":"safe","params":{},"componentId":"`+id+`"}`), http.StatusOK)
	if !ran.safe {
		t.Fatal("setup: single-key POST did not invoke safe action")
	}
	return post, id, ran
}

// Body refusal & strict JSON decoding

func TestServerActionRefusesNonPostWithAllow(t *testing.T) {
	rec := httptest.NewRecorder()
	New(app.NewApp("refusal-test")).handleServerAction(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/action", nil))
	wantStatus(t, rec, http.StatusMethodNotAllowed)
	wantHeader(t, rec, "Allow", http.MethodPost)
}

func TestDecodeBoundedReadFailureNamesTheUnreadableBody(t *testing.T) {
	var dst struct{}
	rec := httptest.NewRecorder()
	if decodeBounded(rec, httptest.NewRequest(http.MethodPost, "/__gofastr/action", iotest.ErrReader(errors.New("connection reset"))), &dst) {
		t.Fatal("failed read reported success")
	}
	wantStatus(t, rec, http.StatusBadRequest)
	wantEqual(t, strings.TrimSpace(rec.Body.String()), "failed to read request body", "body")
}

func TestDecodeBoundedMalformedJSONStaysInvalidJSONBody(t *testing.T) {
	var dst struct {
		Action string `json:"action"`
	}
	rec := httptest.NewRecorder()
	if decodeBounded(rec, httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(`{"action":`)), &dst) {
		t.Fatal("malformed body reported success")
	}
	wantStatus(t, rec, http.StatusBadRequest)
	wantEqual(t, strings.TrimSpace(rec.Body.String()), "invalid JSON body", "body")
}

// Session cookies, CSRF, server actions, SSE & headers

func TestUIHost_SessionCookieUsesHostPrefix(t *testing.T) {
	wantHeaderContains(t, get(newTestUIHost(), "/"), "Set-Cookie", "__Host-gofastr-session=")
}

func TestUIHost_SessionCookieUsesStrictSameSite(t *testing.T) {
	wantHeaderContains(t, get(newTestUIHost(), "/"), "Set-Cookie", "SameSite=Strict")
}

func TestUIHost_PageSessionCookieUsesSecureFlag(t *testing.T) {
	wantHeaderContains(t, get(newTestUIHost(), "/"), "Set-Cookie", "Secure")
}

func TestUIHost_ServerActionRejectsCrossOriginPost(t *testing.T) {
	called := false
	ds := newActionCompHost("test-action", func(*component.ComponentContext) { called = true })
	rec := postJSON(ds, "/__gofastr/action",
		`{"action":"test-action","params":{},"session":"forged-session","componentId":"test-comp"}`,
		"Origin", "https://evil.example")
	wantStatus(t, rec, http.StatusForbidden)
	if called {
		t.Fatal("SECURITY: cross-origin server action invoked handler")
	}
}

func TestUIHost_ServerActionRejectsOversizeBody(t *testing.T) {
	huge := `{"action":"noop","params":{"payload":"` + strings.Repeat("A", 1<<20) + `"},"session":"forged-session","componentId":"missing"}`
	wantStatus(t, postJSON(newTestUIHost(), "/__gofastr/action", huge), http.StatusRequestEntityTooLarge)
}

func TestUIHost_RemovedSignalEndpointReturns404(t *testing.T) {
	wantStatus(t, postJSON(newTestUIHost(), "/__gofastr/signal/anything", `{"value":"x"}`), http.StatusNotFound)
}

func TestUIHost_ActionsJSRequiresAuth(t *testing.T) {
	ds := newActionCompHost("test-action", func(*component.ComponentContext) {})
	wantStatus(t, get(ds, "/__gofastr/actions.js"), http.StatusUnauthorized)
}

func TestUIHost_ServerActionUnknownComponentReturnsNotFound(t *testing.T) {
	wantStatus(t, postJSON(newTestUIHost(), "/__gofastr/action",
		`{"action":"missing","params":{},"session":"forged-session","componentId":"missing-comp"}`), http.StatusNotFound)
}

func TestUIHost_ServerActionUnknownActionReturnsNotFound(t *testing.T) {
	ds := newActionCompHost("known-action", func(*component.ComponentContext) {})
	wantStatus(t, postJSON(ds, "/__gofastr/action",
		`{"action":"missing","params":{},"session":"forged-session","componentId":"test-comp"}`), http.StatusNotFound)
}

func TestUIHost_CreateSessionRejectsCrossOriginRequest(t *testing.T) {
	wantStatus(t, serve(newTestUIHost(), http.MethodPost, "/__gofastr/session", "Origin", "https://evil.example"), http.StatusForbidden)
}

func TestServerActionRejectsDuplicateKeys(t *testing.T) {
	post, id, ran := strictActionHarness(t)
	wantStatus(t, post(`{"action":"safe","action":"danger","params":{},"componentId":"`+id+`"}`), http.StatusBadRequest)
	if ran.danger {
		t.Error("SECURITY: duplicate key executed second action value")
	}
}

func TestServerActionRejectsCaseFoldedKeys(t *testing.T) {
	post, id, ran := strictActionHarness(t)
	wantStatus(t, post(`{"action":"safe","Action":"danger","params":{},"componentId":"`+id+`"}`), http.StatusBadRequest)
	if ran.danger {
		t.Error("SECURITY: case-folded key executed second action value")
	}
}

var csrfMeta = regexp.MustCompile(`<meta name="csrf-token" content="([^"]+)">`)

func TestPageCarriesTheMaskedCSRFToken(t *testing.T) {
	ds := newTestUIHost()
	wantAbsent(t, get(ds, "/").Body.String(), `name="csrf-token"`)

	cfg := middleware.CSRFConfig{SecretKey: []byte("csrf-meta-test-key-0123456789abc")}
	rec := get(middleware.CSRF(cfg)(ds), "/")
	m := csrfMeta.FindStringSubmatch(rec.Body.String())
	if m == nil {
		t.Fatal("missing csrf-token meta behind CSRF middleware")
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || m[1] == cookies[0].Value {
		t.Fatalf("expected masked token distinct from cookie; cookies=%v", cookies)
	}
	ok := middleware.CSRF(cfg)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", m[1])
	req.AddCookie(cookies[0])
	wantStatus(t, serveReq(ok, req), http.StatusNoContent)
}

func TestPartialTitleHeaderIsEncoded(t *testing.T) {
	h := get(newTestUIHost(), "/", "X-Gofastr-Navigate", "1").Header().Get("X-Gofastr-Title")
	if h == "" {
		t.Fatal("partial response missing X-Gofastr-Title")
	}
	for i := range len(h) {
		if h[i] > 127 {
			t.Fatalf("X-Gofastr-Title has raw non-ASCII: %q", h)
		}
	}
	dec, err := url.PathUnescape(h)
	if err != nil {
		t.Fatalf("X-Gofastr-Title invalid percent-encoding: %v", err)
	}
	wantContains(t, dec, "—")
}

func TestLoopbackDevCookieRoundTrips(t *testing.T) {
	ds := newTestUIHost()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "localhost:8090"
	rec := serveReq(ds, req)

	set := rec.Header().Get("Set-Cookie")
	wantContains(t, set, sessionCookieDevName+"=")
	wantAbsent(t, set, "__Host-", "Secure")

	val := sessionCookieValue(rec)
	if val == "" {
		t.Fatal("no dev session cookie minted")
	}
	req2 := httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page=/", nil)
	req2.Host = "localhost:8090"
	req2.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: val})
	wantStatus(t, serveReq(ds, req2), http.StatusOK)
}

func TestStaleSessionCookieReminted(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "localhost:8090"
	req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: "sess-deadbeef"})
	set := serveReq(newTestUIHost(), req).Header().Get("Set-Cookie")
	wantContains(t, set, sessionCookieDevName+"=sess-")
	wantAbsent(t, set, "sess-deadbeef")
}

func TestUIHost_PageResponsesCarrySecurityHeaders(t *testing.T) {
	rec := get(newTestUIHost(), "/")
	wantHeader(t, rec, "X-Frame-Options", "DENY")
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("SECURITY: missing Content-Security-Policy header")
	}
}

func TestWithHeadHTML_StripsInlineScriptTags(t *testing.T) {
	host := newBareHomeHost(WithHeadHTML(`<script>alert("xss")</script><meta name="safe" content="ok">`))
	wantAbsent(t, get(host, "/").Body.String(), `<script>alert("xss")</script>`)
}

func TestSEOScreen_HeadHTMLStripsInlineScriptTags(t *testing.T) {
	host := newTestHost(map[string]component.Component{
		"/about": tkHead{htmlComp: "SEO page", head: `<script>alert("xss")</script><meta name="safe" content="ok">`},
	})
	wantAbsent(t, get(host, "/about").Body.String(), `<script>alert("xss")</script>`)
}

func TestUIHost_ServerActionRequiresSession(t *testing.T) {
	called := false
	ds := newActionCompHost("test-action", func(*component.ComponentContext) { called = true })
	wantStatus(t, postJSON(ds, "/__gofastr/action", `{"action":"test-action","params":{},"componentId":"test-comp"}`), http.StatusUnauthorized)
	if called {
		t.Fatal("SECURITY: unauthenticated server action invoked handler")
	}
}

func TestUIHost_SSERejectsUnknownSessionID(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=forged-session", nil).WithContext(ctx)
	wantStatus(t, serveReq(newTestUIHost(), req), http.StatusUnauthorized)
}

func TestSSEStreamIDMustMatchCookie(t *testing.T) {
	ds := newTestUIHost()
	victim, attacker := ds.CreateSession(), ds.CreateSession()
	if victim.ID == attacker.ID || victim.Token == "" || attacker.Token == "" {
		t.Fatalf("setup: need distinct valid sessions, got %q / %q", victim.ID, attacker.ID)
	}
	trySSE := func(streamID string) int {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session="+url.QueryEscape(streamID), nil).WithContext(ctx)
		req.Host = "localhost:8090"
		req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: attacker.Token})
		return serveReq(ds, req).Code
	}
	wantEqual(t, trySSE(victim.ID), http.StatusUnauthorized, "cross-stream SSE status")
	if code := trySSE(attacker.ID); code == http.StatusUnauthorized {
		t.Fatalf("own stream id rejected with %d", code)
	}
}

func TestNotFoundScreenPanicContained(t *testing.T) {
	serveExpectNoPanic(t, newBareHomeHost(WithNotFoundScreen(panicScreen{})), "/definitely-not-a-route")
}

func TestPWAOfflineScreenPanicContained(t *testing.T) {
	serveExpectNoPanic(t, newBareHomeHost(WithPWA(PWAConfig{Name: "P", OfflineScreen: panicScreen{}})), "/__gofastr/pwa/offline")
}

// Forwarded proto, trusted proxies, session log scrubbing

func TestForwardedProtoNeedsTrustedPeer(t *testing.T) {
	baseOpts := []Option{WithAgentCard(AgentCardConfig{Name: "t", MCPEndpoint: "/mcp"}), WithAgentLinkHeaders(), WithSitemap(SitemapConfig{})}
	for _, tc := range []struct {
		name, remote, want string
		trusted            []string
	}{
		{"untrusted peer", "203.0.113.9:4444", "http://app.example.com", []string{"10.0.0.0/8"}},
		{"no proxies configured", "10.1.2.3:4444", "http://app.example.com", nil},
		{"trusted proxy", "10.1.2.3:4444", "https://app.example.com", []string{"10.0.0.0/8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newTrustedOptHost(tc.trusted, baseOpts...)
			cardRec := serveReq(ds, newProxiedRequest(http.MethodGet, "/.well-known/agent-card.json", "app.example.com", tc.remote))
			wantStatus(t, cardRec, http.StatusOK)
			wantContains(t, cardRec.Body.String(), `"`+tc.want+`/mcp"`)

			pageRec := serveReq(ds, newProxiedRequest(http.MethodGet, "/", "app.example.com", tc.remote))
			wantStatus(t, pageRec, http.StatusOK)
			wantContains(t, pageRec.Header().Get("Link"),
				"<"+tc.want+"/sitemap.xml>", "<"+tc.want+"/.well-known/agent-card.json>", "<"+tc.want+"/mcp>")
		})
	}
}

func TestForwardedProtoReadsAppProxies(t *testing.T) {
	appList := clientip.ParseProxies([]string{"10.0.0.0/8"})
	for _, tc := range []struct {
		name, remote, want string
		host               []string
	}{
		{"App proxy", "10.1.2.3:4444", "https://app.example.com", nil},
		{"peer outside the App list", "203.0.113.9:4444", "http://app.example.com", nil},
		{"host list replaces the App's", "10.1.2.3:4444", "http://app.example.com", []string{"192.168.0.0/16"}},
		{"host proxy", "192.168.1.1:4444", "https://app.example.com", []string{"192.168.0.0/16"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := newTrustedOptHost(tc.host, WithAgentCard(AgentCardConfig{Name: "t", MCPEndpoint: "/mcp"}), WithAgentLinkHeaders())
			doGet := func(path string) *httptest.ResponseRecorder {
				req := newProxiedRequest(http.MethodGet, path, "app.example.com", tc.remote)
				return serveReq(ds, req.WithContext(clientip.WithTrusted(req.Context(), appList)))
			}
			wantContains(t, doGet("/.well-known/agent-card.json").Body.String(), `"`+tc.want+`/mcp"`)
			wantContains(t, doGet("/").Header().Get("Link"), "<"+tc.want+"/.well-known/agent-card.json>")
		})
	}
}

func TestSessionCookieIgnoresUntrustedForwardedProto(t *testing.T) {
	for _, tc := range []struct {
		name, remote, wantName string
		trusted                []string
		wantSecure             bool
	}{
		{"untrusted peer on loopback", "198.51.100.7:4444", sessionCookieDevName, nil, false},
		{"trusted proxy on loopback", "10.1.2.3:4444", sessionCookieSecureName, []string{"10.0.0.0/8"}, true},
		{"unlisted peer with proxy config", "198.51.100.7:4444", sessionCookieDevName, []string{"10.0.0.0/8"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := newProxiedRequest(http.MethodPost, "http://localhost:8080/__gofastr/session", "localhost:8080", tc.remote)
			cookies := serveReq(newTrustedOptHost(tc.trusted), req).Result().Cookies()
			if len(cookies) != 1 {
				t.Fatalf("cookies = %v, want 1", cookies)
			}
			wantEqual(t, cookies[0].Secure, tc.wantSecure, "Secure")
			wantEqual(t, cookies[0].Name, tc.wantName, "Name")
		})
	}
}

func TestSessionWarnHostScrubbedBeyondC0(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	plaintextRemoteWarnOnce = sync.Once{}
	defer func() { plaintextRemoteWarnOnce = sync.Once{} }()

	r := httptest.NewRequest(http.MethodPost, "/login", nil)
	r.Host = "203.0.113.7\u202eevil.example\u009b"
	setSessionCookieWith(httptest.NewRecorder(), r, "sid", clientip.Proxies{})
	wantContains(t, buf.String(), "session cookie sent Secure")
	wantAbsent(t, buf.String(), "\u202e", "\u009b")
}

func TestTrustedProxiesReachTheStreamCap(t *testing.T) {
	req := func(xff string) *http.Request {
		r := newProxiedRequest(http.MethodGet, "/__gofastr/sse?session=s", "example.com", "10.0.0.1:4711")
		r.Header.Set("X-Forwarded-For", xff)
		return r
	}
	appReq := func(xff string) *http.Request {
		r := req(xff)
		return r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	}
	anon := island.PresenceIdentity{}
	proxied := New(app.NewApp("p"), WithTrustedProxies("10.0.0.0/8")).Islands
	if proxied.ClientKey(req("198.51.100.1"), anon) == proxied.ClientKey(req("198.51.100.2"), anon) {
		t.Fatal("visitors behind listed proxy share one stream budget")
	}
	plain := New(app.NewApp("p")).Islands
	if plain.ClientKey(req("198.51.100.1"), anon) != plain.ClientKey(req("198.51.100.2"), anon) {
		t.Fatal("X-Forwarded-For read with no trusted proxy")
	}
	if plain.ClientKey(appReq("198.51.100.1"), anon) == plain.ClientKey(appReq("198.51.100.2"), anon) {
		t.Fatal("host without WithTrustedProxies failed to inherit App proxies")
	}
	blank := New(app.NewApp("p"), WithTrustedProxies("", " ")).Islands
	if blank.ClientKey(appReq("198.51.100.1"), anon) == blank.ClientKey(appReq("198.51.100.2"), anon) {
		t.Fatal("blank WithTrustedProxies hid App proxies from islands")
	}
}

func TestWithTrustedProxiesPanicsOnMalformedEntry(t *testing.T) {
	t.Run("uihost", func(t *testing.T) {
		wantContains(t, mustPanic(t, func() { New(app.NewApp("p"), WithTrustedProxies("not-an-ip")) }), "uihost: WithTrustedProxies")
	})
	t.Run("island", func(t *testing.T) {
		wantContains(t, mustPanic(t, func() { island.NewManager(island.WithTrustedProxies("not-an-ip")) }), "island: WithTrustedProxies")
	})
}

func TestBlankTrustedProxiesFallBackForDiscoveryAndCookies(t *testing.T) {
	ds := newTestHost(map[string]component.Component{"/home": tkTitled{htmlComp: "<h1>Home</h1>", title: "Home"}}, WithTrustedProxies("", " "))
	req := newProxiedRequest(http.MethodGet, "/home", "localhost", "10.0.0.1:4000")
	req = req.WithContext(clientip.WithTrusted(req.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	wantEqual(t, ds.resolveBaseURL(req), "https://localhost", "resolveBaseURL")

	for _, c := range serveReq(ds, req).Result().Cookies() {
		if strings.HasPrefix(c.Name, "__Host-") && c.Secure {
			return
		}
	}
	t.Fatal("expected Secure __Host- cookie when blank WithTrustedProxies falls back to App proxies")
}

func TestTrustedProxiesReachRenderedRequestOrigin(t *testing.T) {
	appList := clientip.ParseProxies([]string{"10.0.0.0/8"})
	const openActive = `<a aria-current="page" class="cui-section-menu__link is-active" data-cui-activelink="" href="https://app.example.com/orders?status=open">Open</a>`
	for _, tc := range []struct {
		name, target, remote, wantOrigin string
		host                             []string
		withApp, wantOpen                bool
	}{
		{"host trusted proxy", "/orders?status=open", "10.0.0.1:4000", "https://app.example.com", []string{"10.0.0.1"}, false, true},
		{"untrusted peer", "/orders?status=open", "203.0.113.9:4000", "http://app.example.com", []string{"10.0.0.1"}, false, false},
		{"host list replaces App list", "/orders?status=open", "10.0.0.1:4000", "http://app.example.com", []string{"192.168.0.0/16"}, true, false},
		{"empty host list falls back to App list", "/orders?status=open", "10.0.0.1:4000", "https://app.example.com", []string{}, true, true},
		{"blank host list falls back to App list", "/orders?status=open", "10.0.0.1:4000", "https://app.example.com", []string{"", " "}, true, true},
		{"explicit request scheme wins", "http://app.example.com/orders?status=open", "10.0.0.1:4000", "http://app.example.com", []string{"10.0.0.1"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotOrigin string
			var gotEmpty bool
			screen := fnComp(func(ctx context.Context) render.HTML {
				gotOrigin, gotEmpty = render.RequestOrigin(ctx), clientip.TrustedFrom(ctx).Empty()
				return interactive.SectionMenu(interactive.SectionMenuConfig{
					AriaLabel: "Orders", Ctx: ctx,
					Groups: []interactive.SectionGroup{{Label: "Orders", Items: []interactive.SectionItem{
						{Label: "All", Href: "/orders"},
						{Label: "Open", Href: "https://app.example.com/orders?status=open"},
					}}},
				})
			})
			ds := newTestHost(map[string]component.Component{"/orders": screen}, WithTrustedProxies(tc.host...))
			req := newProxiedRequest(http.MethodGet, tc.target, "app.example.com", tc.remote)
			if tc.withApp {
				req = req.WithContext(clientip.WithTrusted(req.Context(), appList))
			}
			rec := serveReq(ds, req)
			wantStatus(t, rec, http.StatusOK)
			wantEqual(t, gotOrigin, tc.wantOrigin, "origin")
			wantEqual(t, gotEmpty, false, "trusted empty")
			wantEqual(t, strings.Contains(rec.Body.String(), openActive), tc.wantOpen, "Open tab current")
		})
	}
}

func TestTrustedProxiesReachErrorPagesAndInlineWidgets(t *testing.T) {
	t.Run("bare custom 404", func(t *testing.T) {
		var got string
		capture := fnComp(func(ctx context.Context) render.HTML { got = render.RequestOrigin(ctx); return "<div>ok</div>" })
		rec := httptest.NewRecorder()
		New(app.NewApp("p"), WithTrustedProxies("10.0.0.1"), WithNotFoundScreen(capture)).ServeNotFound(rec, newProxiedRequest(http.MethodGet, "/missing", "app.example.com", "10.0.0.1:4000"))
		wantStatus(t, rec, http.StatusNotFound)
		wantEqual(t, got, "https://app.example.com", "origin")
	})

	t.Run("405 layout", func(t *testing.T) {
		var got string
		capture := fnComp(func(ctx context.Context) render.HTML { got = render.RequestOrigin(ctx); return "<div>ok</div>" })
		a := app.NewApp("p")
		a.SetDefaultLayout(chromeTestLayout("l", capture, nil, &testFooterComp{}))
		a.RegisterScreen(app.NewScreen("/onlyget", htmlComp("<h1>OnlyGet</h1>")).WithTitle("OnlyGet"), nil)
		rec := httptest.NewRecorder()
		New(a, WithTrustedProxies("10.0.0.1")).renderMethodNotAllowed(rec, newProxiedRequest(http.MethodPost, "/onlyget", "app.example.com", "10.0.0.1:4000"))
		wantStatus(t, rec, http.StatusMethodNotAllowed)
		wantEqual(t, got, "https://app.example.com", "origin")
	})

	t.Run("inline widget slot", func(t *testing.T) {
		var got string
		var scoped bool
		capture := fnComp(func(ctx context.Context) render.HTML {
			got, scoped = render.RequestOrigin(ctx), render.HasIDScope(ctx)
			return "<div>ok</div>"
		})
		widget.MountBuilder(router.New(), widget.New("r13-origin-inline").Hidden().DeepLink("r13w", "open").Slot("body", capture))
		ds := newTestHost(map[string]component.Component{"/r13-widget-origin": htmlComp("<h1>Home</h1>")}, WithTrustedProxies("10.0.0.1"))
		rec := serveReq(ds, newProxiedRequest(http.MethodGet, "/r13-widget-origin?r13w=open", "app.example.com", "10.0.0.1:4000"))
		wantStatus(t, rec, http.StatusOK)
		wantEqual(t, got, "https://app.example.com", "origin")
		wantEqual(t, scoped, false, "hasScope")
	})
}

func TestBlankTrustedProxiesFallBackToTheAppList(t *testing.T) {
	ds := New(app.NewApp("p"), WithTrustedProxies("", " "))
	r := newProxiedRequest(http.MethodGet, "/__gofastr/sse?session=s", "example.com", "10.0.0.1:4711")
	r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies([]string{"10.0.0.0/8"})))
	if !ds.trustedFor(r).ContainsAddr(r.RemoteAddr) {
		t.Fatal("blank WithTrustedProxies hid App TrustedProxies from host")
	}
	a, b := r.Clone(r.Context()), r.Clone(r.Context())
	a.Header.Set("X-Forwarded-For", "198.51.100.1")
	b.Header.Set("X-Forwarded-For", "198.51.100.2")
	if ds.Islands.ClientKey(a, island.PresenceIdentity{}) == ds.Islands.ClientKey(b, island.PresenceIdentity{}) {
		t.Fatal("blank WithTrustedProxies hid App TrustedProxies from islands")
	}
}

// Shared-tab viewer isolation

func TestTabTagNamesOneViewer(t *testing.T) {
	ds := newDocRoomHost(t)
	alice := ds.tabTag(signedIn("alice", "t1", "s1"))
	if alice == "" || alice != ds.tabTag(signedIn("alice", "t1", "s1")) {
		t.Fatalf("alice tag = %q, want stable non-empty tag", alice)
	}
	for name, ctx := range map[string]context.Context{
		"another user": signedIn("bob", "t1", "s1"), "another tenant": signedIn("alice", "t2", "s1"),
		"another sign-in": signedIn("alice", "t1", "s2"), "nobody": context.Background(),
		"a user run into another": signedIn("alicet1", "", "s1"),
	} {
		if got := ds.tabTag(ctx); got == "" || got == alice {
			t.Errorf("SECURITY: %s tag = %q, alice = %q", name, got, alice)
		}
	}
	wantEqual(t, ds.tabTag(signedIn("alice", "t1", "")), "", "unnamed sign-in tag")
	if newDocRoomHost(t).tabTag(signedIn("alice", "t1", "s1")) == alice {
		t.Error("two hosts with distinct keys gave one tag")
	}
	addr, _ := loadRoomPage(t, ds, "/", "")
	wantContains(t, addr, "&tab="+ds.tabTag(context.Background()))
	roomAddr, _ := loadRoomPage(t, ds, "/docs/42", "")
	wantAbsent(t, roomAddr, "tab=")
}

func TestPartialNamesItsViewer(t *testing.T) {
	ds := newDocRoomHost(t)
	_, cookie := loadRoomPage(t, ds, "/", "")
	for name, ctx := range map[string]context.Context{
		"nobody": context.Background(), "alice": signedIn("alice", "t1", "s1"), "a sign-in without a name": signedIn("alice", "t1", ""),
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
		req.Header.Set("X-Gofastr-Navigate", "1")
		req.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: cookie.Value})
		rec := serveReq(ds, req)
		got := rec.Header().Values("X-Gofastr-Tab")
		if rec.Header().Get("X-Gofastr-Partial") != "true" || len(got) != 1 || got[0] != ds.tabTag(ctx) {
			t.Errorf("SECURITY: %s: status %d X-Gofastr-Tab=%q, want %q", name, rec.Code, got, ds.tabTag(ctx))
		}
	}
}

func TestStreamOfAnotherViewerSaysMoved(t *testing.T) {
	ds := newDocRoomHost(t)
	addr, cookie := loadRoomPage(t, ds, "/", "")
	islands, ok := liveseam.IslandsOf(ds.Islands)
	if !ok {
		t.Fatal("island manager takes no live hooks")
	}
	for name, tc := range map[string]struct {
		ctx  context.Context
		url  string
		want bool
	}{
		"the same viewer":   {context.Background(), addr, false},
		"a sign-in since":   {signedIn("alice", "", "s1"), addr, true},
		"a tag made up":     {context.Background(), addr + "x", true},
		"a page of its own": {signedIn("alice", "", "s1"), addr[:strings.Index(addr, "&tab=")], false},
	} {
		got := make(chan bool, 1)
		islands.SetLiveHooks(&liveseam.Hooks{Admit: func(ctx context.Context, _ url.Values, _ liveseam.Mailbox) (liveseam.Conn, string) {
			got <- liveseam.AsksForAnotherViewersTabs(ctx)
			return idleConn{}, `{"ready":1}`
		}})
		ctx, cancel := context.WithCancel(tc.ctx)
		req := httptest.NewRequest(http.MethodGet, tc.url, nil).WithContext(ctx)
		req.AddCookie(&http.Cookie{Name: "__Host-gofastr-session", Value: cookie.Value})
		done := make(chan struct{})
		go func() { ds.handleSSE(httptest.NewRecorder(), req); close(done) }()
		wantEqual(t, <-got, tc.want, name+" moved")
		cancel()
		<-done
	}
}

// Widget session & authenticated gates

func TestUIHostInstallsWidgetSessionCheck(t *testing.T) {
	widget.SetSessionCheck(nil)
	t.Cleanup(func() { widget.SetSessionCheck(nil) })
	newBareHomeHost().Mount(router.New())
	check := widget.SessionCheck()
	if check == nil || check(&http.Request{Header: http.Header{}}) {
		t.Fatalf("invalid installed widget session check (nil=%v)", check == nil)
	}
}

func TestRequireAuthenticatedWidgetRefusesAnonSession(t *testing.T) {
	widget.SetSessionCheck(nil)
	widget.SetAuthenticatedCheck(nil)
	t.Cleanup(func() { widget.SetSessionCheck(nil); widget.SetAuthenticatedCheck(nil) })

	rtr := router.New()
	def := widget.New("r4-anon-gate").
		Signal("secret", widget.SignalFunc(func() (any, error) { return "r4-secret-value", nil })).
		Slot("body", htmlComp("<p>r4-anon-gate chrome</p>")).
		Build()
	def.RequireAuthenticated = true
	widget.Mount(rtr, &def)
	newTestUIHost().Mount(rtr)

	pageW := get(rtr, "http://localhost/")
	wantStatus(t, pageW, http.StatusOK)
	token := sessionCookieValue(pageW)
	if token == "" {
		t.Fatal("page render set no session cookie")
	}
	wantAbsent(t, pageW.Body.String(), "r4-anon-gate chrome")

	for _, path := range []string{"/core-ui/widget/r4-anon-gate/state", "/core-ui/widget/r4-anon-gate/chrome"} {
		req := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: token})
		if w := serveReq(rtr, req); w.Code == http.StatusOK {
			t.Errorf("SECURITY: RequireAuthenticated widget %s served 200 to anon session", path)
		}
	}
	authed := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
		req = req.WithContext(handler.SetUser(req.Context(), r4GateUser{}))
		req.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: token})
		return serveReq(rtr, req)
	}
	st := authed("/core-ui/widget/r4-anon-gate/state")
	wantStatus(t, st, http.StatusOK)
	wantContains(t, st.Body.String(), "r4-secret-value")
	wantStatus(t, authed("/core-ui/widget/r4-anon-gate/chrome"), http.StatusOK)
	ap := authed("/")
	wantStatus(t, ap, http.StatusOK)
	wantContains(t, ap.Body.String(), "r4-anon-gate chrome")
}

func TestAuthenticatedCheckRefusesToken(t *testing.T) {
	widget.SetAuthenticatedCheck(nil)
	t.Cleanup(func() { widget.SetAuthenticatedCheck(nil) })
	newBareHomeHost().Mount(router.New())
	check := widget.AuthenticatedCheck()

	req := httptest.NewRequest(http.MethodGet, "/core-ui/widget/w/state", nil)
	req = req.WithContext(handler.SetUser(req.Context(), r4GateUser{}))
	if !check(req) {
		t.Fatal("signed-in caller refused")
	}
	if check(req.WithContext(access.WithHeldScopes(req.Context(), []string{"customers:read"}))) {
		t.Error("scoped token owner passed authenticated gate")
	}
}
