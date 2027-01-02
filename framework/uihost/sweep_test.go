package uihost

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/axecov"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/credheader"
	"github.com/DonaldMurillo/gofastr/internal/redirecturl"
	"github.com/DonaldMurillo/gofastr/internal/renderdiag"
	"github.com/DonaldMurillo/gofastr/internal/retired"
	"github.com/DonaldMurillo/gofastr/internal/retired/names"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
)

// --- Shared sweep helpers ---

func sweepServe(h http.Handler, method, path string) *httptest.ResponseRecorder {
	return serve(h, method, path)
}

func sweepHost(comp component.Component, opts ...Option) *UIHost {
	a := app.NewApp("x")
	if comp != nil {
		a.Register("/", comp, nil)
	}
	return New(a, opts...)
}

func sweepRoutes(pages map[string]component.Component, opts ...Option) *UIHost {
	a := app.NewApp("x")
	for _, p := range slices.Sorted(maps.Keys(pages)) {
		a.Register(p, pages[p], nil)
	}
	return New(a, opts...)
}

func sweepPageExportHost() *UIHost { return sweepHost(&describedScreen{}) }

func captureSlogBuf(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func wantLastSpan(t *testing.T, spans *tracetest.SpanRecorder, want string) {
	t.Helper()
	ended := spans.Ended()
	mustCond(t, len(ended) > 0, "no span ended")
	wantEqual(t, ended[len(ended)-1].Name(), want, "span name")
}

func recordTraceSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	prev := otel.GetTracerProvider()
	spans := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return spans
}

func frCtx(ctx context.Context, key, text string) context.Context {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", key, i18n.Message{Text: text})
	return i18n.WithTranslator(i18n.WithContext(ctx, i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
}

func sweepStaticSW(t *testing.T, ds *UIHost) string {
	t.Helper()
	sw, err := ds.PWAStaticServiceWorkerJS("", PWAStaticExport{Pages: []string{"/"}, ContentHash: "h"})
	mustNilErr(t, err)
	return sw
}

func prepAxeDir(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	t.Chdir(t.TempDir())
}

// --- Agent, markdown & PWA sweep ---

type failingCardSigner struct{ ed25519.PrivateKey }

func (failingCardSigner) Sign(io.Reader, []byte, crypto.SignerOpts) ([]byte, error) {
	return nil, errors.New("hsm-secret-detail")
}

func wantSignPanic(t *testing.T, keys []AgentCardSigningKey, wantSub string) {
	t.Helper()
	pv := signingMountPanic(WithAgentReady(AgentReadyConfig{
		BaseURL: "https://ok.example", AgentCard: &AgentCardConfig{Name: "X", SigningKeys: keys},
	}))
	err, ok := pv.(error)
	mustCond(t, ok && strings.Contains(err.Error(), wantSub), fmt.Sprintf("panic = %v, want %q", pv, wantSub))
}

func TestSweepAgentSigningFailureIs500(t *testing.T) {
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{
		BaseURL:   "https://agent.example",
		AgentCard: &AgentCardConfig{Name: "Signed", SigningKeys: []AgentCardSigningKey{{KeyID: "k1", Signer: failingCardSigner{fixedEd25519(t)}}}},
	}))
	rec := get(ds, "/.well-known/agent-card.json")
	wantStatus(t, rec, http.StatusInternalServerError)
	wantAbsent(t, rec.Body.String(), "Signed", "hsm-secret-detail")
}

func TestSweepAgentSigningRejectsUnsupportedCurve(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P224(), rand.Reader)
	mustNilErr(t, err)
	wantSignPanic(t, []AgentCardSigningKey{{KeyID: "k", Signer: key}}, "unsupported EC curve")
}

func TestSweepAgentSigningNilSignerNamed(t *testing.T) {
	wantSignPanic(t, []AgentCardSigningKey{{KeyID: "k"}}, "SigningKeys[0]: Signer is nil")
}

func TestSweepAgentSignatureProtectedHeader(t *testing.T) {
	srv, _ := mustSignHost(t, "https://agent.example/", AgentCardSigningKey{KeyID: "k1", Signer: fixedEd25519(t)})
	body, _ := getBody(t, srv.URL+"/.well-known/agent-card.json")
	var card struct {
		Signatures []struct{ Protected string } `json:"signatures"`
	}
	mustDecodeJSON(t, []byte(body), &card)
	mustCond(t, len(card.Signatures) == 1, "expected 1 signature")
	raw, err := base64.RawURLEncoding.DecodeString(card.Signatures[0].Protected)
	mustNilErr(t, err)
	var hdr map[string]string
	mustDecodeJSON(t, raw, &hdr)
	want := map[string]string{"alg": "EdDSA", "typ": "JOSE", "kid": "k1", "jku": "https://agent.example/.well-known/jwks.json"}
	wantEqual(t, len(hdr), len(want), "protected header count")
	for k, v := range want {
		wantEqual(t, hdr[k], v, "protected header "+k)
	}
}

func TestSweepAgentPinnedOriginHasNoVary(t *testing.T) {
	ds := newISOHost(WithAgentReady(AgentReadyConfig{
		BaseURL: "https://pinned.example", Title: "T", AgentCard: &AgentCardConfig{Name: "N", MCPEndpoint: "/mcp"},
	}))
	for _, p := range []string{"/.well-known/agent-card.json", "/"} {
		for _, v := range get(ds, p).Header().Values("Vary") {
			wantAbsent(t, v, "Host", "X-Forwarded-Proto")
		}
	}
}

func TestSweepAgentCardSkillsNeverNull(t *testing.T) {
	ds := newAgentReadyHost(WithAgentCard(AgentCardConfig{Name: "X", A2AEndpoint: "/a2a"}))
	wantContains(t, get(ds, "/.well-known/agent-card.json").Body.String(), `"skills": []`)
}

func TestSweepAgentMarkdownAlternateStripsControls(t *testing.T) {
	wantEqual(t, markdownAlternate("/a\x00b\r\n\tc/"), "/ab\tc/llm.md", "markdownAlternate")
}

func TestSweepAgentNegotiatedMarkdownHidesGatedMetadata(t *testing.T) {
	a := app.NewApp("dyn")
	a.Register("/", &testHomeComp{}, nil)
	deny := app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(403) })
	scr := app.NewScreen("/secret/{id}", &loadedTitleComp{}).WithPolicy(deny)
	scr.Title = "Project NIGHTFALL"
	a.RegisterScreen(scr, nil)
	a.RegisterScreen(app.NewScreen("/ledger", &ledgerComp{}).WithPolicy(deny), nil)
	ds := New(a, WithPublicLLMMD(), WithMarkdownNegotiation())
	wantAbsent(t, get(ds, "/secret/42", "Accept", "text/markdown").Body.String(), "NIGHTFALL", "Thing 42")
	md := get(ds, "/ledger", "Accept", "text/markdown").Body.String()
	wantAbsent(t, md, "LEDGER")
	wantCond(t, !strings.HasPrefix(md, "---"), "gated markdown leaked front matter")
}

func TestSweepAgentNegotiatedMarkdownLoadedSEO(t *testing.T) {
	ds := sweepRoutes(map[string]component.Component{"/": &testHomeComp{}, "/things/{id}": &loadedTitleComp{}}, WithPublicLLMMD(), WithMarkdownNegotiation())
	wantContains(t, get(ds, "/things/42", "Accept", "text/markdown").Body.String(), "All about thing 42")
}

func TestSweepAgentCardEncodeFailureIs500(t *testing.T) {
	ds := newAgentReadyHost(WithAgentCard(AgentCardConfig{Name: "Bad", SecuritySchemes: map[string]AgentSecurityScheme{"x": {"f": func() {}}}}))
	wantStatus(t, get(ds, "/.well-known/agent-card.json"), http.StatusInternalServerError)
}

func TestSweepAgentLLMsTxtSectionsAloneOptIn(t *testing.T) {
	for name, cfg := range map[string]AgentReadyConfig{"when-to-use": {WhenToUse: "Use it for barcodes."}, "cli": {CLI: &CLIToolConfig{Install: "brew install svc"}}} {
		t.Run(name, func(t *testing.T) { wantStatus(t, get(newISOHost(WithAgentReady(cfg)), "/llms.txt"), http.StatusOK) })
	}
}

func TestSweepAgentAcceptQZeroRefuses(t *testing.T) {
	for accept, want := range map[string]bool{
		"text/markdown;q=0": false, "text/markdown; q=0.0": false, "text/html, text/markdown;q=0": false,
		"text/markdown;q=0.1": true, "text/markdown;q=0, text/plain": false,
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept", accept)
		wantEqual(t, acceptsMarkdown(req), want, accept)
	}
	for _, accept := range []string{"*/*", "text/html", "application/json;q=0"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept", accept)
		wantEqual(t, acceptsProblemJSON(req), false, accept)
	}
}

func TestSweepAgentOriginIgnoresForwardedHost(t *testing.T) {
	ds := newISOHost(WithAgentCard(AgentCardConfig{Name: "t", MCPEndpoint: "/mcp"}), WithAgentLinkHeaders(), WithTrustedProxies("192.0.2.1"))
	for _, p := range []string{"/.well-known/agent-card.json", "/"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Host = "real.example"
		req.Header.Set("X-Forwarded-Host", "evil.example")
		rec := serveReq(ds, req)
		wantAbsent(t, rec.Body.String()+rec.Header().Get("Link"), "evil.example")
	}
}

func TestSweepAgentLinkHeaderAppends(t *testing.T) {
	ds := newAgentReadyHost(WithAgentReady(AgentReadyConfig{BaseURL: "https://ex.com", Title: "T"}))
	rec := httptest.NewRecorder()
	rec.Header().Set("Link", `</style.css>; rel="preload"`)
	ds.writeAgentLinkHeaders(context.Background(), rec, httptest.NewRequest(http.MethodGet, "/", nil))
	link := rec.Header().Get("Link")
	wantCond(t, strings.HasPrefix(link, `</style.css>; rel="preload", `), "Link lost prefix: "+link)
	wantContains(t, link, `rel="llms-txt"`)
}

func TestSweepAgentPWADenyMatchesWholeSegments(t *testing.T) {
	deny := sweepHost(nil, WithPWA(PWAConfig{})).pwaDenyPaths(PWAConfig{})
	for p, want := range map[string]bool{"/__gofastr/actions.js": true, "/apiary.png": true, "/__gofastr/action": false, "/__gofastr/action/save": false, "/api": false} {
		wantEqual(t, pwaAllowedPrecache(p, deny), want, p)
	}
}

func TestSweepAgentPWABuiltInDenyList(t *testing.T) {
	deny := sweepHost(nil, WithPWA(PWAConfig{})).pwaDenyPaths(PWAConfig{})
	for _, p := range []string{"/__gofastr/sse", "/__gofastr/session", "/__gofastr/action", "/__gofastr/widgets", "/__gofastr/widget/card.js", "/core-ui/widget/x/state", "/api/me", "/auth/login"} {
		wantEqual(t, pwaAllowedPrecache(p, deny), false, p)
	}
}

func TestSweepAgentPWADenyPathsIgnoreRoot(t *testing.T) {
	sw, err := sweepHost(&plainComp{}, WithPWA(PWAConfig{DenyPaths: []string{"/", " ", "static"}, Precache: []string{"/static/ok.png"}})).PWAServiceWorkerJS("")
	mustNilErr(t, err)
	wantCond(t, slices.Contains(pwaSWPrecache(t, sw), "/static/ok.png"), "DenyPaths dropped /static/ok.png")
}

func TestSweepAgentLiveWorkerNeverCachesAtRuntime(t *testing.T) {
	sw := pwaLiveWorker(t, "Acme")
	wantEqual(t, strings.Count(sw, "cache.put("), 1, "cache.put count")
	_, nav, _ := strings.Cut(sw, `if (req.mode === "navigate") {`)
	nav, _, _ = strings.Cut(nav, "return;")
	wantContains(t, nav, "event.respondWith(fetch(req).catch(")
	wantAbsent(t, nav, "caches.match(req")
}

func TestSweepAgentWorkersSkipDeniedPaths(t *testing.T) {
	for name, sw := range map[string]string{"live": pwaLiveWorker(t, "Acme"), "static": sweepStaticSW(t, sweepHost(&plainComp{}, WithPWA(PWAConfig{})))} {
		_, fetch, _ := strings.Cut(sw, `self.addEventListener("fetch"`)
		guard := strings.Index(fetch, "if (denied(url.pathname)) return;")
		wantCond(t, guard >= 0 && guard <= strings.Index(fetch, "respondWith"), name+" worker does not skip denied paths first")
	}
}

func TestSweepAgentWorkerCacheLookups(t *testing.T) {
	static := sweepStaticSW(t, sweepHost(&plainComp{}, WithPWA(PWAConfig{})))
	for name, sw := range map[string]string{"live": pwaLiveWorker(t, "Acme"), "static": static} {
		keep := strings.Index(sw, "if (n === CACHE_NAME) return false;")
		wantCond(t, keep >= 0 && keep <= strings.Index(sw, "if (n.indexOf(CACHE_PREFIX) === 0) return true;"), name+" activate can delete own cache")
	}
	wantContains(t, static, "return caches.match(alt, { cacheName: CACHE_NAME });")
}

func TestSweepAgentStaticPrecachesVersionedComponentCSS(t *testing.T) {
	registry.IsolateForTest(t)
	newPWAStyles(t, 1)
	ds := sweepHost(&plainComp{}, WithPWA(PWAConfig{}))
	got := map[string]bool{}
	for _, p := range pwaSWPrecache(t, sweepStaticSW(t, ds)) {
		got[p] = true
	}
	entries := registry.All()
	mustCond(t, len(entries) > 0, "no registered styles")
	for _, e := range entries {
		u := "/__gofastr/comp/" + e.Name + ".css?v=" + e.VersionFor(ds.activeTheme())
		wantCond(t, got[u], "static precache missing "+u)
	}
}

func TestSweepAgentStaticPrecacheOmitsLiveURLs(t *testing.T) {
	for _, p := range pwaSWPrecache(t, sweepStaticSW(t, sweepHost(&plainComp{}, WithPWA(PWAConfig{})))) {
		wantCond(t, !strings.HasPrefix(p, "/__gofastr/runtime.js?v=") && !strings.HasPrefix(p, "/__gofastr/manifest.js") && !strings.HasPrefix(p, "/__gofastr/color-scheme.js?v="), "live-only "+p)
	}
}

func TestSweepAgentPWAThemeColorEscaped(t *testing.T) {
	body := pwaGet(t, sweepHost(&plainComp{}, WithPWA(PWAConfig{ThemeColor: `"><script>x()</script>`})), "/").Body.String()
	wantAbsent(t, body, "<script>x()")
	wantContains(t, body, `content="&#34;&gt;&lt;script&gt;`)
}

// --- Sessions, assets, presence & CSS sweep ---

func TestSweepAssetsHostlessOriginRefused(t *testing.T) {
	for _, origin := range []string{"null", "file:///etc/passwd", "%zz"} {
		wantStatus(t, serve(newTestUIHost(), http.MethodPost, "/__gofastr/session", "Origin", origin), http.StatusForbidden)
	}
}

func TestSweepAssetsReadsOnlyTheOriginsCookieName(t *testing.T) {
	tok := newTestUIHost().CreateSession().Token
	remote := httptest.NewRequest(http.MethodGet, "http://app.example/", nil)
	remote.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: tok})
	wantEqual(t, readSessionCookieWith(remote, clientip.Proxies{}), "", "remote dev cookie")
	loop := httptest.NewRequest(http.MethodGet, "http://localhost:8080/", nil)
	loop.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: tok})
	wantEqual(t, readSessionCookieWith(loop, clientip.Proxies{}), "", "loopback secure cookie")
}

func TestSweepAssetsGrantDropsTheAmbientCookie(t *testing.T) {
	f := newEmbedFixture(t)
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/actions.js", nil)
	req.Header.Set(embedGrantHeader, f.grantFor(t, "reports"))
	req.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: f.host.CreateSession().Token})
	req.Header.Set("Authorization", "Bearer someone-else")
	mustCond(t, f.host.requireSessionOrEmbedGrant(httptest.NewRecorder(), req), "valid grant refused")
	wantEqual(t, req.Header.Get("Cookie"), "", "Cookie stripped")
	wantEqual(t, req.Header.Get("Authorization"), "", "Authorization stripped")
}

func TestSweepAssetsMutatingBodyCapIs64KiB(t *testing.T) {
	body := `{"action":"noop","params":{"payload":"` + strings.Repeat("A", 70<<10) + `"},"componentId":"missing"}`
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = -1
	wantStatus(t, serveReq(newTestUIHost(), req), http.StatusRequestEntityTooLarge)
}

func TestSweepAssetsCreateSessionRefusesAGrant(t *testing.T) {
	rec := serve(newTestUIHost(), http.MethodPost, "/__gofastr/session", embedGrantHeader, "emg_anything")
	wantStatus(t, rec, http.StatusForbidden)
	wantHeader(t, rec, "Set-Cookie", "")
}

func TestSweepAssetsSessionBodyCarriesOnlyTheID(t *testing.T) {
	var body map[string]string
	mustDecodeJSON(t, serve(newTestUIHost(), http.MethodPost, "/__gofastr/session").Body.Bytes(), &body)
	mustCond(t, len(body) == 1 && strings.HasPrefix(body["sessionId"], "sess-") && !strings.Contains(body["sessionId"], "."), fmt.Sprintf("session body = %v", body))
}

func TestSweepAssetsSetSessionKeyEndsRotation(t *testing.T) {
	ds := newTestUIHost()
	old := []byte("old-session-key-0123456789abcdef") // not-a-secret: test key
	ds.SetSessionKey(old)
	tok := ds.CreateSession().Token
	ds.SetSessionKeys([]byte("new-session-key-0123456789abcdef"), old) // not-a-secret: test key
	_, ok := ds.verifySessionToken(tok)
	mustCond(t, ok, "previous key failed during rotation")
	ds.SetSessionKey([]byte("new-session-key-0123456789abcdef")) // not-a-secret: test key
	_, ok = ds.verifySessionToken(tok)
	mustCond(t, !ok, "SetSessionKey kept accepting previous key")
}

type sweepAssetsTopics []string

func (s sweepAssetsTopics) PresenceTopics(context.Context) []string { return s }
func (sweepAssetsTopics) Render() render.HTML                       { return "" }

func TestSweepAssetsDeclaredTopicWithCommaDropped(t *testing.T) {
	mustCond(t, slices.Equal(declaredTopics(context.Background(), sweepAssetsTopics{"doc:1,doc:2", "doc:3"}), []string{"doc:3"}), "comma topic not dropped")
}

func TestSweepAssetsPresenceParamBounded(t *testing.T) {
	wantEqual(t, boundedPresenceParam(httptest.NewRequest(http.MethodGet, "/?presence="+strings.Repeat("a", maxPresenceParamLen+1), nil)), "", "oversize presence")
	wantEqual(t, boundedPresenceParam(httptest.NewRequest(http.MethodGet, "/?presence=doc:1", nil)), "doc:1", "valid presence")
}

func TestSweepAssetsOversizeDeclaredListIgnored(t *testing.T) {
	ds := newTestUIHost()
	list := strings.TrimSuffix(strings.Repeat("doc:1,", maxPresenceParamLen/6+1), ",")
	q := url.Values{"declared": {list}, "dsig": {ds.signDeclaredTopics("u", list, time.Now().Add(time.Hour))}}
	mustCond(t, ds.verifiedDeclaredTopics(q, "u", time.Now()) == nil, "oversize signed list admitted")
}

func TestSweepAssetsUnbundledPageLinksEachSheet(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "sweep-a"), registerTestStyle(t, "sweep-b")
	tags := newTestUIHostForMany(a, b).componentCSSTags(string(a.Render(&innerSpan{body: "a"}))+string(b.Render(&innerSpan{body: "b"})), false)
	wantAbsent(t, tags, "comp-bundle.css")
	wantContains(t, tags, `data-cui-style="`+a.Name()+`"`, `data-cui-style="`+b.Name()+`"`)
}

func TestSweepAssetsSafeComponentName(t *testing.T) {
	for _, n := range []string{"ui-button", "ns:card.v2_x"} {
		wantEqual(t, safeComponentName(n), true, n)
	}
	for _, n := range []string{"", "a/b", "a?b", "a#b", "a b", "a%2Fb"} {
		wantEqual(t, safeComponentName(n), false, n)
	}
}

func TestSweepAssetsOnePageWideIndicator(t *testing.T) {
	ds := newTestUIHost()
	wantContains(t, ds.AppCSS(), "fui-nav-progress")
	wantAbsent(t, ds.AppCSS(), "[data-fui-page-loading]")
	WithPageLoading(sweepAssetsTopics{})(ds)
	wantAbsent(t, ds.AppCSS(), "fui-nav-progress")
	wantContains(t, ds.AppCSS(), "[data-fui-page-loading]")
}

func TestSweepAssetsInterceptCSSOnlyWhenIntercepting(t *testing.T) {
	overlay := strings.TrimSpace(app.InterceptOverlayCSS())
	mustCond(t, overlay != "", "empty overlay CSS")
	wantAbsent(t, sweepRoutes(map[string]component.Component{"/products": &testHomeComp{}}).AppCSS(), overlay)
	ix := app.NewApp("intercept")
	ix.Register("/products", &testHomeComp{}, nil)
	ix.Register("/products/:id", &docRoomComp{}, nil, app.InterceptFrom("/products", app.ScreenDrawer))
	wantContains(t, New(ix).AppCSS(), overlay)
}

func TestSweepAssetsLateContributeWarns(t *testing.T) {
	style.ResetRegistryForTest()
	t.Cleanup(style.ResetRegistryForTest)
	ds := newTestUIHost()
	ds.appCSSCached()
	logs := captureSlogBuf(t)
	style.Contribute(func(ss *style.StyleSheet) { ss.Rule(".sweep-late").Set("color", "red").End() })
	body, _ := ds.appCSSCached()
	ds.appCSSCached()
	wantAbsent(t, body, ".sweep-late")
	wantEqual(t, strings.Count(logs.String(), "style.Contribute called after the first page render"), 1, "late Contribute warning")
}

func TestSweepAssetsBundleFollowsTheRequestTheme(t *testing.T) {
	registry.IsolateForTest(t)
	ds := hostWithTheme(t, style.DefaultTheme())
	paint := func(th style.Theme) string { return ".x{color:" + th.Colors.Primary.Value + "}" }
	a, b := registry.RegisterStyle(uniqueName("sweep-bundle-a"), paint), registry.RegisterStyle(uniqueName("sweep-bundle-b"), paint)
	key := ds.RegisterThemeVariant(brandTheme("#0d9488"))
	wantContains(t, strings.ToLower(getOK(t, ds, "/__gofastr/comp-bundle.css?names="+a.Name()+","+b.Name()+"&t="+key)), "#0d9488")
}

func TestSweepAssetsReleaseKeepsAppThemeCacheForSameTheme(t *testing.T) {
	registry.IsolateForTest(t)
	appTheme := brandTheme("#4f46e5")
	ds := hostWithTheme(t, appTheme)
	entry := registry.RegisterStyle(uniqueName("sweep-keep"), func(style.Theme) string { return ".k{color:blue}" }).Entry()
	entry.CSSFor(appTheme)
	ds.ReleaseThemeVariant(ds.RegisterThemeVariant(appTheme))
	mustCond(t, entry.HasCachedTheme(style.ThemeHash(appTheme)), "releasing equal variant evicted app theme CSS")
}

func TestSweepAssetsAssetURLLeavesUncleanPath(t *testing.T) {
	ds, _, _ := newAssetDirHost(t)
	wantEqual(t, ds.AssetURL("/./logo.svg"), "/./logo.svg", "unclean AssetURL")
}

func TestSweepAssetsAppIconAssetsCarryFavicon(t *testing.T) {
	assets := newAppIconHost(t, WithAppIcons(testAppIcons(t))).AppIconAssets()
	mustCond(t, len(assets["/favicon.ico"]) > 0 && bytes.Equal(assets["/favicon.ico"], assets["/__gofastr/icons/icon-32.png"]), "favicon mismatch")
}

func TestSweepAssetsBundleImmutableOnlyAtItsVersion(t *testing.T) {
	registry.IsolateForTest(t)
	a, b := registerTestStyle(t, "sweep-v-a"), registerTestStyle(t, "sweep-v-b")
	ds := newTestUIHostForMany(a, b)
	th, names := ds.activeTheme(), []string{a.Name(), b.Name()}
	sort.Strings(names)
	wantHeader(t, get(ds, liveSheetURL(names, th, style.ThemeHash(th))), "Cache-Control", immutableCacheControl)
	wantHeader(t, get(ds, "/__gofastr/comp-bundle.css?names="+strings.Join(names, ",")+"&v=0123456789ab"), "Cache-Control", "no-cache")
}

func TestSweepAssetsResolvePredicateCoversEveryBranch(t *testing.T) {
	staticDir := t.TempDir()
	mustNilErr(t, os.WriteFile(filepath.Join(staticDir, ".env"), []byte("SECRET=1"), 0o600))
	a := app.NewApp("resolve-branches")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, &testFooterComp{}))
	a.RegisterScreen(app.NewScreen("/docs/", &testHomeComp{}).WithTitle("Docs"), nil)
	a.RegisterScreen(app.NewScreen("/items/{id}", &loadedTitleComp{}).WithTitle("Item"), nil)
	ds := New(a, WithStaticDir(staticDir), WithPublicLLMMD())
	ds.SetStaticFS(fstest.MapFS{"js/app.js": {Data: []byte("1")}, "sub/x.txt": {Data: []byte("x")}})
	ds.Mount(router.New())
	for p, resolves := range map[string]bool{"/docs": true, "/js/app.js": true, "/items/7/llm.md": true, "/sub": false, "/.env": false, "/nope": false, "/nope/llm.md": false} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		want := ds.resolvesStaticOrScreen(req)
		wantEqual(t, want, resolves, p+" predicate")
		rec := httptest.NewRecorder()
		ds.serveOrRender(rec, req)
		wantEqual(t, rec.Code != http.StatusNotFound, want, p+" serveOrRender")
	}
}

func TestSweepAssetsSessionCookieIsHttpOnly(t *testing.T) {
	for _, target := range []string{"https://app.example/", "http://localhost/"} {
		wantHeaderContains(t, serve(newTestUIHost(), http.MethodPost, target+"__gofastr/session"), "Set-Cookie", "HttpOnly")
	}
}

// --- Embed & strict mode sweep ---

func TestSweepEmbedAPIPathsOutsideSurfaceSpace(t *testing.T) {
	for _, p := range []string{embedExchangePath, embedRefreshPath, embedLoaderPath, embedRuntimePath} {
		wantCond(t, !strings.HasPrefix(p, fembed.SurfacePrefix), p+" sits under surface prefix")
	}
}

func TestSweepEmbedResolveThemeRefusesOversizeBeforeDecoding(t *testing.T) {
	f := newEmbedFixture(t)
	s, ok := f.embed.Lookup("reports")
	mustCond(t, ok, "fixture surface missing")
	big := strings.Repeat("A", maxEmbedThemeParam+1)
	wantEqual(t, testing.AllocsPerRun(5, func() {
		_, resolved := f.host.resolveEmbedTheme(s, big)
		mustCond(t, !resolved, "oversize theme resolved")
	}), 0.0, "oversize theme allocs")
}

func TestSweepEmbedThemeCapEvictsLeastRecentlyUsed(t *testing.T) {
	var state embedThemeState
	for _, p := range []string{"brand-a", "brand-b"} {
		ok, _, _ := state.reserve("reports", p, 2)
		mustCond(t, ok, "reserve "+p)
		state.record("reports", p, "key-"+p)
	}
	_, ok := state.lookup("reports", "brand-a")
	mustCond(t, ok, "brand-a missing")
	ok, evicted, _ := state.reserve("reports", "brand-c", 2)
	mustCond(t, ok && slices.Equal(evicted, []string{"key-brand-b"}), fmt.Sprintf("evicted=%v", evicted))
	_, ok = state.lookup("reports", "brand-a")
	mustCond(t, ok, "recently used brand-a evicted")
}

func TestSweepEmbedFrameAncestorsMatchedAcrossWhitespace(t *testing.T) {
	got := withFrameAncestors("default-src 'self'; frame-ancestors\t'none'", []string{embedTestOrigin})
	wantAbsent(t, got, "'none'")
	wantEqual(t, strings.Count(got, "frame-ancestors"), 1, "frame-ancestors count")
}

func TestSweepEmbedSurfacePathOfAVanishedSurfaceIsEmpty(t *testing.T) {
	f := newEmbedFixture(t)
	wantEqual(t, f.host.embedSurfacePath(fembed.Grant{Surface: "gone"}), "", "vanished surface")
	wantEqual(t, f.host.embedSurfacePath(fembed.Grant{Surface: "reports"}), "/reports", "reports surface")
}

func TestSweepEmbedShellLanguageFollowsTheAppRoute(t *testing.T) {
	f := newEmbedFixture(t)
	f.host.langFunc = func(p string) string {
		if p == "/reports" {
			return "fr"
		}
		return ""
	}
	wantContains(t, f.do(t, http.MethodGet, "/__gofastr/embed/reports", "").Body.String(), `lang="fr"`)
}

func TestSweepEmbedShellAnchorsComponentSheets(t *testing.T) {
	wantContains(t, newEmbedFixture(t).do(t, http.MethodGet, "/__gofastr/embed/reports", "").Body.String(), `id="cui-app-css"`)
}

func embedGrantGet(t *testing.T, f embedFixture, surface string) *httptest.ResponseRecorder {
	t.Helper()
	grant := f.grantFor(t, surface)
	return f.do(t, http.MethodGet, "/__gofastr/embed/"+surface+"/content", "", func(r *http.Request) { r.Header.Set(embedGrantHeader, grant) })
}

func sweepEmbedContentStatus(t *testing.T, comp component.Component) int {
	t.Helper()
	a := app.NewApp("embed render failure")
	a.SetDefaultLayout(bareLayout("main"))
	scr := app.NewScreen("/boom", comp).WithTitle("Boom")
	a.RegisterScreen(scr, nil)
	eh, err := fembed.New(fembed.Config{Surfaces: []fembed.Surface{{Name: "boom", Screen: scr, Origins: []string{embedTestOrigin}}}, BurnStore: fembed.NewMemoryBurnStore()})
	mustNilErr(t, err)
	eh.SetKeys([]byte("nonce-key-nonce-key-nonce-key-32"), []byte("grant-key-grant-key-grant-key-32"))
	return embedGrantGet(t, embedFixture{host: New(a, WithEmbed(eh)), embed: eh, surface: "boom"}, "boom").Code
}

func TestSweepEmbedContentPanicIs500(t *testing.T) {
	wantEqual(t, sweepEmbedContentStatus(t, &loadBoom{}), http.StatusInternalServerError, "panic status")
}

func TestSweepEmbedContentRenderErrorIs404(t *testing.T) {
	wantEqual(t, sweepEmbedContentStatus(t, &loadErr{}), http.StatusNotFound, "load error status")
}

func TestSweepEmbedContentCarriesNoSiteChrome(t *testing.T) {
	rec := embedGrantGet(t, newEmbedFixture(t), "reports")
	wantStatus(t, rec, http.StatusOK)
	wantAbsent(t, rec.Body.String(), "Test Site", "<header")
}

func TestSweepEmbedContentBlockKeepsItsStatus(t *testing.T) {
	policy := app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(http.StatusUnavailableForLegalReasons) })
	wantStatus(t, embedGrantGet(t, policyEmbedFixture(t, policy), "reports"), http.StatusUnavailableForLegalReasons)
}

func sweepEmbedGateHost(t *testing.T, root component.Component) *UIHost {
	t.Helper()
	a, eh := buildEmbedHostWithScreen(t, root, "/reports")
	a.RegisterScreen(app.NewScreen("/child-action", &childActionComp{}), nil)
	return New(a, WithEmbed(eh))
}

type sweepValueChildComp struct{ kid childActionComp }
type sweepMapValueComp struct {
	kids map[string]component.Component
}
type sweepSliceComp struct{ kids []component.Component }
type sweepAppRefComp struct{ app *app.App }
type sweepHostRefComp struct{ host *UIHost }
type sweepFanComp struct {
	l, r *sweepFanComp
	kid  *childActionComp
}
type sweepBadge string
type sweepBadgeHolder struct{ badge sweepBadge }

func (c *sweepValueChildComp) Render() render.HTML { return c.kid.Render() }
func (*sweepMapValueComp) Render() render.HTML     { return "<p>map</p>" }
func (*sweepSliceComp) Render() render.HTML        { return "<p>slice</p>" }
func (*sweepAppRefComp) Render() render.HTML       { return "<p>app</p>" }
func (*sweepHostRefComp) Render() render.HTML      { return "<p>host</p>" }
func (*sweepFanComp) Render() render.HTML          { return "<p>fan</p>" }
func (b sweepBadge) Render() render.HTML           { return render.HTML(b) }
func (*sweepBadgeHolder) Render() render.HTML      { return "<p>badge</p>" }

func TestSweepEmbedGateFollowsValueAndMapChildren(t *testing.T) {
	for name, root := range map[string]component.Component{
		"value field":   &sweepValueChildComp{},
		"map value":     &sweepMapValueComp{kids: map[string]component.Component{"k": &childActionComp{}}},
		"slice element": &sweepSliceComp{kids: []component.Component{&childActionComp{}}},
	} {
		t.Run(name, func(t *testing.T) {
			mustCond(t, panicFromMount(t, sweepEmbedGateHost(t, root)) != "", "accepted child server action via "+name)
		})
	}
}

func TestSweepEmbedGateStopsAtHostBackReferences(t *testing.T) {
	t.Run("app", func(t *testing.T) {
		root := &sweepAppRefComp{}
		ds := sweepEmbedGateHost(t, root)
		root.app = ds.App
		wantEqual(t, panicFromMount(t, ds), "", "app back-reference")
	})
	t.Run("uihost", func(t *testing.T) {
		root := &sweepHostRefComp{}
		ds := sweepEmbedGateHost(t, root)
		root.host = ds
		wantEqual(t, panicFromMount(t, ds), "", "uihost back-reference")
	})
}

func TestSweepEmbedWalkVisitsEachPointerOnce(t *testing.T) {
	trap := &sweepFanComp{}
	trap.l, trap.r = trap, trap
	mustCond(t, reachableComponentTypes(&sweepFanComp{l: trap, r: trap, kid: &childActionComp{}})[reflect.TypeFor[childActionComp]()], "cycle spent walk budget")
}

func TestSweepEmbedWalkRecordsNonStructComponents(t *testing.T) {
	mustCond(t, reachableComponentTypes(&sweepBadgeHolder{badge: "new"})[reflect.TypeFor[sweepBadge]()], "string component not recorded")
}

func TestSweepEmbedOffendersAreSorted(t *testing.T) {
	ds := sweepRoutes(map[string]component.Component{"/b-save": &serverActionScreenComp{}, "/a-save": &childActionComp{}})
	ds.Mount(router.New())
	got := ds.serverActionOffenders()
	mustCond(t, len(got) >= 2 && sort.SliceIsSorted(got, func(i, j int) bool { return got[i].componentID < got[j].componentID }), "offenders not sorted")
}

func strictDemoHost(cfg StrictConfig, extra ...string) *UIHost {
	a := app.NewApp("demo")
	a.Register("/", &describedScreen{}, nil)
	for _, p := range extra {
		a.Register(p, &describedScreen{}, nil)
	}
	ds := New(a, strictSiteOptions()...)
	applyOption(ds, WithStrict(cfg))
	return ds
}

func mintExchangeBody(t *testing.T, f embedFixture) string {
	t.Helper()
	nonce, err := f.embed.MintNonce(context.Background(), "reports", "user-7", embedTestOrigin, nil)
	mustNilErr(t, err)
	body, _ := json.Marshal(map[string]string{"token": nonce, "origin": embedTestOrigin})
	return string(body)
}

func TestSweepEmbedStrictManifestMissingOffIsSilent(t *testing.T) {
	prepAxeDir(t)
	t.Setenv("GOFASTR_DEV", "1")
	buf := captureSlogBuf(t)
	wantEqual(t, mountPanic(t, strictDemoHost(StrictConfig{AxeManifestMissing: StrictAbsenceOff})), "", "boot panic")
	wantAbsent(t, buf.String(), "axe coverage unverified")
}

func TestSweepEmbedStrictExemptMatching(t *testing.T) {
	c := StrictConfig{ExemptScreens: []string{"/machine/feed", "/internal/*"}}
	for route, want := range map[string]bool{
		"/machine/feed": true, "/machine/feedx": false, "/machine/feed/2": false, "/internal": true,
		"/internal/tools": true, "/internalx": false, "/internalx/tools": false, "/other/internal/page": false,
	} {
		wantEqual(t, c.exempt(route), want, route)
	}
}

func TestSweepEmbedStrictAppIconSatisfiesTheIconCheck(t *testing.T) {
	ds := sweepHost(&describedScreen{}, WithStrict(), WithDescription("A demo app."), WithSitemap(SitemapConfig{BaseURL: "https://example.com"}), WithRobots(RobotsConfig{}))
	ds.appIcons = map[string][]byte{"/icon-192.png": {0x89}}
	wantEqual(t, mountPanic(t, ds), "", "boot panic")
}

func TestSweepEmbedStrictAxeCoverageLevelIsHonoured(t *testing.T) {
	prepAxeDir(t)
	t.Setenv("GOFASTR_DEV", "1")
	mustNilErr(t, axecov.Record(".", "/", "dark"))
	for _, level := range []StrictLevel{StrictWarn, StrictOff} {
		wantEqual(t, mountPanic(t, strictDemoHost(StrictConfig{AxeCoverage: level}, "/pricing")), "", fmt.Sprintf("level %d", level))
	}
}

func TestSweepEmbedStrictAxeCoverageOffSkipsTheManifest(t *testing.T) {
	prepAxeDir(t)
	t.Setenv("GOFASTR_DEV", "1")
	wantEqual(t, mountPanic(t, strictDemoHost(StrictConfig{AxeCoverage: StrictOff, AxeManifestMissing: StrictAbsenceEnforce})), "", "boot panic")
}

func TestSweepEmbedStrictScreenlessAppNeedsNoManifest(t *testing.T) {
	prepAxeDir(t)
	t.Setenv("GOFASTR_DEV", "1")
	a := app.NewApp("demo")
	a.RegisterScreen(app.NewDialog("/confirm", &bareScreen{}), nil)
	ds := New(a, strictSiteOptions()...)
	applyOption(ds, WithStrict(StrictConfig{AxeManifestMissing: StrictAbsenceEnforce}))
	wantEqual(t, mountPanic(t, ds), "", "boot panic")
}

func TestSweepEmbedGrantExpiryIsRelative(t *testing.T) {
	f := newEmbedFixture(t)
	var out struct {
		ExpiresInMS int64 `json:"expires_in_ms"`
	}
	mustDecodeJSON(t, f.do(t, http.MethodPost, "/__gofastr/embed-exchange", mintExchangeBody(t, f)).Body.Bytes(), &out)
	mustCond(t, out.ExpiresInMS > 0 && out.ExpiresInMS <= (7*24*time.Hour).Milliseconds(), fmt.Sprintf("expires_in_ms=%d", out.ExpiresInMS))
}

func TestSweepEmbedStrictAxeCoverageSkippedOutsideDev(t *testing.T) {
	prepAxeDir(t)
	t.Setenv("GOFASTR_DEV", "")
	wantEqual(t, mountPanic(t, strictDemoHost(StrictConfig{AxeManifestMissing: StrictAbsenceEnforce})), "", "prod boot panic")
}

func TestSweepEmbedExchangeBodyIsCapped(t *testing.T) {
	f := newEmbedFixture(t)
	body, _ := json.Marshal(map[string]string{"token": strings.Repeat("x", 16<<10), "origin": embedTestOrigin})
	wantStatus(t, f.do(t, http.MethodPost, "/__gofastr/embed-exchange", string(body)), http.StatusRequestEntityTooLarge)
}

func TestSweepEmbedExchangeMalformedBodyIsInvalidJSON(t *testing.T) {
	rec := newEmbedFixture(t).do(t, http.MethodPost, "/__gofastr/embed-exchange", `{"token":`)
	wantStatus(t, rec, http.StatusBadRequest)
	wantEqual(t, strings.TrimSpace(rec.Body.String()), "invalid JSON body", "body")
}

func TestSweepEmbedExchangeReadFailureIsUnreadable(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/embed-exchange", iotest.ErrReader(errors.New("connection reset")))
	req.Header.Set("Content-Type", "application/json")
	rec := serveReq(newEmbedFixture(t).host, req)
	wantStatus(t, rec, http.StatusBadRequest)
	wantEqual(t, strings.TrimSpace(rec.Body.String()), "failed to read request body", "body")
}

func TestSweepEmbedReplayedExchangeWarns(t *testing.T) {
	buf, f := captureSlogBuf(t), newEmbedFixture(t)
	body := mintExchangeBody(t, f)
	wantStatus(t, f.do(t, http.MethodPost, "/__gofastr/embed-exchange", body), http.StatusOK)
	wantAbsent(t, buf.String(), "exchanged more than once")
	wantStatus(t, f.do(t, http.MethodPost, "/__gofastr/embed-exchange", body), http.StatusOK)
	wantContains(t, buf.String(), "exchanged more than once")
}

func TestSweepEmbedStripMatchesMiddleware(t *testing.T) {
	f := newEmbedFixture(t)
	grant, hdrs := f.grantFor(t, "reports"), []string{"Cookie", "Authorization", "X-API-Key", "X-Other"}
	set := func(r *http.Request) {
		r.Header.Set(embedGrantHeader, grant)
		for _, n := range hdrs {
			r.Header.Set(n, "v")
		}
	}
	var seen http.Header
	mw := f.embed.Middleware()(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r.Header.Clone() }))
	viaMW := httptest.NewRequest(http.MethodGet, "/reports", nil)
	set(viaMW)
	serveReq(mw, viaMW)
	mustCond(t, seen != nil, "middleware refused grant")
	viaRoute := httptest.NewRequest(http.MethodGet, "/__gofastr/embed/reports/content", nil)
	set(viaRoute)
	credheader.StripAmbient(viaRoute.Header)
	for _, n := range hdrs {
		wantEqual(t, seen.Get(n) != "", viaRoute.Header.Get(n) != "", n+" kept")
	}
}

// --- Navigation, parts, errors & actions sweep ---

var sweepNavFillValue = store.New("sweepnav").String("fillval", "none")

func TestSweepNavPartSeedOmitsRouteFamily(t *testing.T) {
	a := app.NewApp("Parts App")
	aside := app.NewOutlet("aside", app.OutletOptions{Deferred: true, Loading: &app.Loading{Show: app.LoadingComponent(render.Text("LOADING"))}})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	a.RegisterScreen(app.NewScreen("/", &partsPage{html: "HOME"}).Fill(aside, fnComp(func(ctx context.Context) render.HTML { return render.Text("[P:" + store.Route.Path.Value(ctx) + "]") })), nil)
	srv := httptest.NewServer(New(a))
	t.Cleanup(srv.Close)
	client := partsClient(t)
	page, err := client.Get(srv.URL + "/")
	mustNilErr(t, err)
	page.Body.Close()
	req, _ := http.NewRequest("GET", srv.URL+"/", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	req.Header.Set("X-Gofastr-Part", "l:shell#aside")
	res, err := client.Do(req)
	mustNilErr(t, err)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	wantContains(t, string(body), "[P:/]")
	wantAbsent(t, string(body), "route.path")
}

func TestSweepNavDeferredPageCarriesLoading(t *testing.T) {
	body := get(newPartsHost(), "/other", "X-Gofastr-Navigate", "1", "X-Gofastr-Fills", "2", "X-Gofastr-From", "/", "X-Gofastr-Defer", "1").Body.String()
	wantContains(t, body, "LOADING")
	wantAbsent(t, body, "[ASIDE-OTHER]")
}

func TestSweepNavEnvelopeSeedScansFills(t *testing.T) {
	a := app.NewApp("Seed App")
	aside := app.NewOutlet("aside", app.OutletOptions{})
	a.SetDefaultLayout(app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}},
		func(_ context.Context, l *app.LayoutTree) render.HTML {
			return render.Join(l.Primary(), l.Place(aside))
		}))
	seedFill := fnComp(func(ctx context.Context) render.HTML {
		sweepNavFillValue.Seed(ctx, "FillSeeded")
		return sweepNavFillValue.Bind(ctx, "span", map[string]string{"id": "fv"})
	})
	a.RegisterScreen(app.NewScreen("/", &partsPage{html: "HOME"}).Fill(aside, &partsFill{label: "A"}), nil)
	a.RegisterScreen(app.NewScreen("/other", &partsPage{html: "OTHER"}).Fill(aside, seedFill), nil)
	rec := get(New(a), "/other", "X-Gofastr-Navigate", "1", "X-Gofastr-Fills", "2", "X-Gofastr-From", "/")
	wantHeader(t, rec, "X-Gofastr-Envelope", "2")
	body := rec.Body.String()
	i := strings.Index(body, `id="gofastr-signals-partial"`)
	wantCond(t, i >= 0 && strings.Contains(body[i:], "FillSeeded") && strings.Index(body[i:], "FillSeeded") < strings.Index(body[i:], "</script>"), "envelope seed missed fill value")
}

func TestSweepNavPartialScreenReadsQuery(t *testing.T) {
	ds := sweepRoutes(map[string]component.Component{"/list": fnComp(func(ctx context.Context) render.HTML { return render.Text("q=" + app.QueryFromContext(ctx).Get("q")) })})
	wantContains(t, get(ds, "/list?q=needle", "X-Gofastr-Navigate", "1").Body.String(), "q=needle")
}

func TestSweepNavPartialCarriesRuntimeStrings(t *testing.T) {
	req := httptest.NewRequest("GET", "/plain", nil).WithContext(frCtx(context.Background(), "runtime.load_failed", "Échec du chargement de {{path}}"))
	req.Header.Set("X-Gofastr-Navigate", "1")
	wantContains(t, serveReq(sweepRoutes(map[string]component.Component{"/plain": &testHomeComp{}}), req).Body.String(), "data-cui-strings", "chargement")
}

func TestSweepNavOverlayCSSOnlyWithIntercept(t *testing.T) {
	ds, overlay := newTestUIHostWithMultipleRoutes(), app.InterceptOverlayCSS()
	wantAbsent(t, ds.AppCSSFor(theme.Default()), overlay)
	ds.App.RegisterScreen(app.NewScreen("/about/new", &testHomeComp{}), nil)
	scr, _ := ds.App.Router.ScreenByPattern("/about/new")
	scr.Intercept = &app.Intercept{From: "/about", As: app.ScreenDrawer}
	wantContains(t, ds.AppCSSFor(theme.Default()), overlay)
}

func TestSweepNavMarkdownNotFoundNeedsNegotiation(t *testing.T) {
	ct := doGet(newISOHost(WithLLMsTxt("t", "s", nil)), "/definitely-not-here", "text/markdown").Header().Get("Content-Type")
	wantCond(t, !strings.HasPrefix(ct, "text/markdown"), "markdown 404 without negotiation: "+ct)
}

func TestSweepNavBareNotFoundEscapesPath(t *testing.T) {
	rec := httptest.NewRecorder()
	sweepHost(nil).serveNotFound(rec, httptest.NewRequest(http.MethodGet, "/nope", nil), "/<b>x</b>\u200b")
	wantAbsent(t, rec.Body.String(), "<b>x", "\u200b")
}

func TestSweepNavErrorPageVariesOnAccept(t *testing.T) {
	rec := httptest.NewRecorder()
	sweepHost(nil).serveError(rec, httptest.NewRequest(http.MethodGet, "/boom", nil), "/boom")
	wantStatus(t, rec, http.StatusInternalServerError)
	wantCond(t, varyHasAccept(rec), "500 lacks Vary: Accept")
}

func TestSweepNavMethodNotAllowedProblemShape(t *testing.T) {
	w := newMethodFixture(t).do(t, http.MethodPost, "/counted", map[string]string{"Accept": "application/problem+json"})
	wantHeader(t, w, "Cache-Control", "no-store")
	wantAbsent(t, w.Body.String(), "/counted", "POST")
}

func TestSweepNavMethodNotAllowedPageInLayout(t *testing.T) {
	wantContains(t, newMethodFixture(t).do(t, http.MethodPost, "/counted", nil).Body.String(), "<header", "<code>GET, HEAD</code>")
}

func TestSweepNavMinimalPageEscapesLangAndTitle(t *testing.T) {
	var b strings.Builder
	writeMinimalPage(&b, `en"x`, "<t>", render.Text("body"))
	wantAbsent(t, b.String(), `en"x`, "<t>")
}

func TestSweepNavResolverFailureLoggedNotRendered(t *testing.T) {
	a := app.NewApp("resolver")
	a.RegisterScreen(app.NewScreen("/rows/{id}", &swallowsMissing{}).Resolve(parityRow.From(func(context.Context) (string, error) { return "", errors.New("db down SECRET") })), nil)
	logs := captureLogs(t)
	rec := get(renderdiag.ProductionStatus(t, http.HandlerFunc(New(a).dispatchPage)), "/rows/%0aFORGED")
	wantStatus(t, rec, http.StatusInternalServerError)
	wantAbsent(t, rec.Body.String(), "SECRET")
	wantContains(t, logs.String(), "route resolver failed", "SECRET")
	wantAbsent(t, logs.String(), "\nFORGED")
}

type sweepNavPanicParams struct{}
type sweepNavParams struct{}

func (sweepNavPanicParams) SetParams(map[string]string) {}
func (sweepNavPanicParams) Render() render.HTML         { panic("boom") }
func (sweepNavParams) SetParams(map[string]string)      {}
func (sweepNavParams) Render() render.HTML              { return render.Text("user") }

func TestSweepNavPanicLogScrubsPath(t *testing.T) {
	logs := captureLogs(t)
	rec := get(renderdiag.ProductionStatus(t, http.HandlerFunc(newTestHost(map[string]component.Component{"/boom/{x}": sweepNavPanicParams{}}).dispatchPage)), "/boom/%0aFORGED")
	wantStatus(t, rec, http.StatusInternalServerError)
	wantAbsent(t, logs.String(), "\nFORGED")
}

type sweepNavSubmitActs struct{}

func (*sweepNavSubmitActs) Render() render.HTML { return render.Text("form") }
func (*sweepNavSubmitActs) Actions()            { component.On("submit", func(*component.ComponentContext) {}) }

func TestSweepNavCompileActionsFirstWins(t *testing.T) {
	ds := sweepHost(nil)
	first := ds.CompileActions("shared", &actScreen{})
	wantEqual(t, ds.CompileActions("shared", &sweepNavSubmitActs{}), first, "second CompileActions")
	wantAbsent(t, ds.GetActionJS(), `"submit"`)
}

func TestSweepNavServerActionIsPostOnly(t *testing.T) {
	rec := httptest.NewRecorder()
	actionsHost().handleServerAction(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/action", nil))
	wantStatus(t, rec, http.StatusMethodNotAllowed)
	rec = httptest.NewRecorder()
	methodNotAllowed(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/action", nil))
	wantStatus(t, rec, http.StatusMethodNotAllowed)
	wantHeader(t, rec, "Allow", "POST")
}

func TestSweepNavServerActionRefusesDeclaredOversize(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(`{"action":"click","componentId":"act"}`))
	req.Header.Set("Content-Type", "application/json")
	req.ContentLength = maxMutatingBodyBytes + 1
	rec := httptest.NewRecorder()
	actionsHost().handleServerAction(rec, req)
	wantStatus(t, rec, http.StatusRequestEntityTooLarge)
}

func TestSweepNavServerActionHandsParamsNoStore(t *testing.T) {
	var got map[string]string
	ds := sweepHost(&testHomeComp{})
	ds.CompileActions("test-comp", &actionTestComp{html: "<p>p</p>", actions: func() { component.On("mutate", func(cc *component.ComponentContext) { got = cc.Params }) }})
	mint := serve(ds, http.MethodPost, "/__gofastr/session")
	req := httptest.NewRequest(http.MethodPost, "/__gofastr/action", strings.NewReader(`{"action":"mutate","params":{"id":"42"},"componentId":"test-comp"}`))
	req.Header.Set("Content-Type", "application/json")
	for _, c := range mint.Result().Cookies() {
		req.AddCookie(c)
	}
	rec := serveReq(ds, req.WithContext(frCtx(req.Context(), reasonActionProcessed.Key(), "Action traitée")))
	wantStatus(t, rec, http.StatusOK)
	wantEqual(t, got["id"], "42", "handler param id")
	wantContains(t, rec.Body.String(), "Action traitée")
	wantHeader(t, rec, "Cache-Control", "no-store")
}

func TestSweepNavActionJSQuotesComponentID(t *testing.T) {
	wantContains(t, actionsToJS(`a"b`, component.ExtractActions(&actScreen{})), `const id = "a\"b";`)
}

func TestSweepNavActionOutputSortedByID(t *testing.T) {
	ds, page := sweepHost(nil), ""
	for _, id := range []string{"h", "c", "f", "a", "g", "b", "e", "d"} {
		ds.CompileActions(id, &actScreen{})
		page += `<div data-component="` + id + `"></div>`
	}
	tags, js, last := ds.actionScriptTags(page), ds.GetActionJS(), -1
	for i, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		wantContains(t, tags[i], "/__gofastr/widget/"+id+".js")
		at := strings.Index(js, "// Component: "+id+"\n")
		wantCond(t, at >= last, "GetActionJS out of order: "+id)
		last = at
	}
}

func TestSweepNavPartialNotesRouteForTracing(t *testing.T) {
	spans := recordTraceSpans(t)
	get(middleware.Tracing()(sweepRoutes(map[string]component.Component{"/users/{id}": sweepNavParams{}})), "/users/42", "X-Gofastr-Navigate", "1")
	wantLastSpan(t, spans, "HTTP GET /users/:id")
}

// --- Page chrome, head, widgets & pruning sweep ---

func TestSweepPageStandaloneScansRetiredMarkup(t *testing.T) {
	retired.UseForTest(t, retired.New([]names.Entry{{Kind: "class", Name: "ui-sweep-page-gone", Note: &names.Note{Version: "v9.0.0", Change: "gone"}}}))
	var got []string
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	serveReq(sweepHost(htmlComp(`<div class="ui-sweep-page-gone">old</div>`)), req.WithContext(renderdiag.WithRetiredReporter(req.Context(), func(m string) { got = append(got, m) })))
	mustCond(t, len(got) > 0 && strings.Contains(got[0], "ui-sweep-page-gone"), "retired scan missed markup")
}

func TestSweepPageNamesTheTraceSpan(t *testing.T) {
	spans := recordTraceSpans(t)
	get(middleware.Tracing()(sweepRoutes(map[string]component.Component{"/thing/{id}": &describedScreen{}})), "/thing/7")
	wantLastSpan(t, spans, "HTTP GET /thing/:id")
}

func TestSweepPageLoadingRidesTheBody(t *testing.T) {
	wantContains(t, get(sweepHost(&describedScreen{}, WithPageLoading(htmlComp(`<i>loading</i>`))), "/").Body.String(), `<body><div data-fui-page-loading><i>loading</i></div>`)
}

type sweepPageCtxKey struct{}

func TestSweepPageWidgetChromeSeesTheRequest(t *testing.T) {
	widget.IsolateForTest(t)
	widget.MountBuilder(router.New(), widget.New("sweep-page-ctx").Slot("body", fnComp(func(ctx context.Context) render.HTML {
		v, _ := ctx.Value(sweepPageCtxKey{}).(string)
		return render.HTML(`<span id="sweepctx">` + v + `</span>`)
	})))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	widgets, _ := widgetSSRHTML(req.WithContext(context.WithValue(req.Context(), sweepPageCtxKey{}, "alice")))
	wantContains(t, injectWidgetSSR(`<html><body></body></html>`, widgets), `<span id="sweepctx">alice</span>`)
}

func TestSweepPageHeadCarriesToastStackSheets(t *testing.T) {
	widget.IsolateForTest(t)
	ds, routes := sweepHost(&describedScreen{}, WithNoInlineFirstPaint()), router.New()
	ds.Mount(routes)
	ds.ValidateBoot()
	d, ok := widget.Lookup(DefaultToastStack)
	mustCond(t, ok, "no default toast stack")
	live, held := registry.ScanSplit(widget.RenderChromeCtx(context.Background(), d))
	sheetNames := append(live, held...)
	mustCond(t, len(sheetNames) > 0, "toast stack names no sheet")
	body := get(routes, "/").Body.String()
	wantContains(t, body[:strings.Index(body, "</head>")], sheetNames...)
}

type sweepPageDescribedHead struct{}

func (sweepPageDescribedHead) Render() render.HTML                      { return "<p>x</p>" }
func (sweepPageDescribedHead) ScreenDescription(context.Context) string { return "typed" }
func (sweepPageDescribedHead) HeadHTML() string {
	return `<meta name="description" content="from-head">`
}

func TestSweepPageTypedDescriptionBeatsHeadHTML(t *testing.T) {
	body := get(sweepHost(sweepPageDescribedHead{}), "/").Body.String()
	wantEqual(t, strings.Count(body, `name="description"`), 1, "description count")
	wantContains(t, body, `content="typed"`)
}

func TestSweepPageHreflangRejectsUnsafeURL(t *testing.T) {
	wantAbsent(t, renderBundleSEOPage(t, SEO{Hreflangs: []HreflangLink{{Lang: "fr", URL: "javascript:alert(1)"}}}), "javascript:")
}

func TestSweepPageHeadCarriesRuntimeStrings(t *testing.T) {
	got := injectHeadData(store.WithValues(frCtx(context.Background(), "runtime.notifications", "Avis")), "<html><head></head><body></body></html>")
	wantContains(t, got, `<script type="application/json" id="gofastr-strings">`, `"runtime.notifications":"Avis"`)
}

func TestSweepPageStreamedSeedDropsRepeats(t *testing.T) {
	ctx := store.WithValues(context.Background())
	markup, sent := string(testCompany.Bind(ctx, "span", nil)), map[string]string{}
	wantContains(t, partialSeedIslandDelta(ctx, markup, sent), "uihosttest.company")
	wantEqual(t, partialSeedIslandDelta(ctx, markup, sent), "", "repeated seed")
	wantCond(t, partialSeedIslandDelta(ctx, markup, nil) != "", "unfiltered island dropped seed")
}

func TestSweepPageExportHeadIsSelfContained(t *testing.T) {
	ds, ctx := sweepPageExportHost(), context.Background()
	page := ds.injectChromeMode(ctx, ds.documentShell(ctx, "/", "t", "<p>x</p>"), "/", "", "", false)
	wantContains(t, page, `<head>`+colorSchemeMeta+`<script src="/__gofastr/color-scheme.js"></script>`,
		`<link rel="stylesheet" href="/__gofastr/app.css" id="cui-app-css">`, `id="gofastr-catalog"`, `id="gofastr-runtime-modules"`)
	wantCond(t, ds.RegisterExternalScript("/late.js") != nil, "export render did not close script rail")
}

func TestSweepPageColorSchemeOpensTheHead(t *testing.T) {
	for _, opts := range [][]Option{nil, {WithNoInlineFirstPaint()}} {
		wantContains(t, get(sweepHost(&describedScreen{}, opts...), "/").Body.String(), "<head>"+colorSchemeMeta+"<script")
	}
}

func TestSweepPageShellEscapesTitle(t *testing.T) {
	wantContains(t, sweepPageExportHost().documentShell(context.Background(), "", `a<b"`, ""), `<title>a&lt;b&#34;</title>`)
}

func TestSweepPageMarksScreenHeadAsPageMeta(t *testing.T) {
	wantContains(t, get(sweepPageExportHost(), "/").Body.String(), `<meta data-cui-page-meta="" name="description"`)
}

func TestSweepPageLoadsOnlyRenderedActionScripts(t *testing.T) {
	ds := newTestUIHost()
	ds.CompileActions("btn-1", &testClickButton{Label: "Click me"})
	shell := func(b string) string { return "<html><head></head><body>" + b + "</body></html>" }
	wantContains(t, ds.injectChrome(context.Background(), shell(`<div data-component="btn-1"></div>`), "/", "", ""), `src="/__gofastr/widget/btn-1.js?v=`)
	wantAbsent(t, ds.injectChrome(context.Background(), shell(`<p>none</p>`), "/", "", ""), "/__gofastr/widget/btn-1.js")
}

func TestSweepPageHeadLinkNeedsSafeHref(t *testing.T) {
	wantAbsent(t, renderHeadPage(t, WithHeadHTML(`<link rel="icon" href="javascript:alert(1)">`)), "javascript:")
}

func TestSweepPagePruneKeepsNonASCIISelectors(t *testing.T) {
	css := ".fui-a\u00e9{color:red}"
	got, ok := pruneCSS(css, func(string) bool { return false })
	wantEqual(t, ok, true, "ok")
	wantEqual(t, got, css, "non-ASCII selector")
}

func TestSweepPageBundleCacheIsBounded(t *testing.T) {
	registry.IsolateForTest(t)
	ds := sweepPageExportHost()
	var ns []string
	for i := range 9 {
		ns = append(ns, registerTestStyle(t, fmt.Sprintf("sweep-page-bound-%d", i)).Name())
	}
	for mask := 1; mask < 1<<len(ns); mask++ {
		var set []string
		for i, n := range ns {
			if mask&(1<<i) != 0 {
				set = append(set, n)
			}
		}
		ds.bundleBlockFor(set)
		ds.bundleBlockFor(set)
	}
	wantEqual(t, len(ds.firstPaint.blocks().full.entries), maxCachedBundles, "cached bundles")
}

func TestSweepPageExtraScriptSrcsFollowsScope(t *testing.T) {
	ds := sweepPageExportHost()
	mustNilErr(t, ds.RegisterExternalScript("/b.js"))
	mustNilErr(t, ds.RegisterDocumentScript("/a.js", func(p string) bool { return p == "/x" }))
	mustNilErr(t, ds.RegisterExternalScript("/b.js"))
	wantCond(t, slices.Equal(ds.ExtraScriptSrcs([]string{"/y"}), []string{"/b.js"}), "out of scope")
	wantCond(t, slices.Equal(ds.ExtraScriptSrcs([]string{"/y", "/x"}), []string{"/a.js", "/b.js"}), "in scope")
}

func TestSweepPagePruneSkipsURLInPrelude(t *testing.T) {
	got, ok := pruneCSS(`@import url(a{b.css);.fui-x{color:red}`, func(string) bool { return false })
	wantEqual(t, ok, true, "ok")
	wantEqual(t, got, `@import url(a{b.css);`, "pruned")
}

func TestSweepPageSubsetLoadsFullBundle(t *testing.T) {
	wantContains(t, runtimeModulePreloadLinks(`<style data-cui-bundle-href="/x"></style>`), "fullbundle")
}

func TestSweepPageCarryQueryMatchesDecodedKeys(t *testing.T) {
	wantEqual(t, redirecturl.CarryQuery("/p?a%20b=1", "a+b=2&c=3"), "/p?a%20b=1&c=3", "CarryQuery")
}

func TestSweepPageRenderScreenWrapsTheDefaultLayout(t *testing.T) {
	a := app.NewApp("x")
	a.SetDefaultLayout(chromeTestLayout("main", &testHeaderComp{}, nil, nil))
	rec := httptest.NewRecorder()
	New(a).RenderScreen(rec, httptest.NewRequest(http.MethodGet, "/gone", nil), &describedScreen{}, ScreenResponse{Status: http.StatusGone})
	wantContains(t, rec.Body.String(), "Test Site", `class="layout-body"`)
}

func TestSweepPageStaleReloadEscapesItsTargets(t *testing.T) {
	rec := httptest.NewRecorder()
	writeStaleMarkupReload(rec, httptest.NewRequest(http.MethodGet, "/k/a%20b", nil), "/k/a b", "k\x01\u00e9")
	wantHeader(t, rec, "X-Gofastr-Swap", "k%01%C3%A9")
	wantContains(t, rec.Body.String(), `url='/k/a%20b'`)
}

func TestSweepPageRenderScreenPartialTitleHasNoInvisibles(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/gone", nil)
	req.Header.Set("X-Gofastr-Navigate", "1")
	rec := httptest.NewRecorder()
	sweepPageExportHost().RenderScreen(rec, req, tkTitled{htmlComp: "<p>x</p>", title: "a\u202eb"}, ScreenResponse{Status: http.StatusGone})
	got := rec.Header().Get("X-Gofastr-Title")
	mustCond(t, got != "", "empty X-Gofastr-Title")
	wantAbsent(t, got, "%E2%80%AE")
}

func TestSweepPageCatalogFreezesTheRegistry(t *testing.T) {
	registry.IsolateForTest(t)
	ds := sweepPageExportHost()
	registerTestStyle(t, "sweep-page-early")
	catalogJSON(ds, ds.activeTheme(), "")
	mustPanic(t, func() { registerTestStyle(t, "sweep-page-late") })
}

// --- SEO, sitemaps, robots & locales sweep ---

func TestSweepSeoSitemapPartMissFallsThroughToPage(t *testing.T) {
	ds := sweepRoutes(map[string]component.Component{"/": &plainComp{}, "/sitemap/about": &plainComp{}}, WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	body := getOK(t, ds, "/sitemap/about")
	wantAbsent(t, body, "<urlset")
	wantContains(t, body, "hi")
}

func TestSweepSeoSitemapSkipsRedirects(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &plainComp{}, nil)
	a.Redirect("/old", "/")
	doc, _ := New(a, WithSitemap(SitemapConfig{BaseURL: "https://x.test"})).SitemapXML("")
	wantAbsent(t, doc, "/old")
}

type sweepSeoQueryKeyComp struct{ plainComp }

func (sweepSeoQueryKeyComp) StaticPaths(context.Context) []map[string]string {
	return []map[string]string{{"id": "a?b"}}
}

func TestSweepSeoSitemapPolicySeesEscapedPath(t *testing.T) {
	noQuery := app.PolicyFunc(func(ctx context.Context) app.Decision {
		if r := app.RequestFromContext(ctx); r != nil && r.URL.RawQuery == "" {
			return decide.Allow()
		}
		return decide.Block(403)
	})
	a := app.NewApp("x")
	a.RegisterScreen(app.NewScreen("/orders/:id", &sweepSeoQueryKeyComp{}).WithPolicy(noQuery), nil)
	doc, _ := New(a, WithSitemap(SitemapConfig{BaseURL: "https://x.test"})).SitemapXML("")
	wantContains(t, doc, "<loc>https://x.test/orders/a%3Fb</loc>")
}

func TestSweepSeoJoinBaseURLAddsMountOnce(t *testing.T) {
	for _, c := range [][3]string{{"https://x.test/", "", "https://x.test"}, {"https://x.test", "/docs/", "https://x.test/docs"}, {"https://x.github.io/gofastr/", "/gofastr", "https://x.github.io/gofastr"}} {
		wantEqual(t, redirecturl.JoinBase(c[0], c[1]), c[2], c[0]+"+"+c[1])
	}
}

func TestSweepSeoRobotsBasePathOnlyMovesSitemap(t *testing.T) {
	ds := sweepHost(nil,
		WithSitemap(SitemapConfig{BaseURL: "https://x.test"}),
		WithRobots(RobotsConfig{Allow: []string{"/pub"}, Disallow: []string{"/app"}}),
	)
	ds.SetARDManifestPaths("/.well-known/ai-catalog.json", "/.well-known/ard.json")
	ds.SetRSLPath("/license.xml")
	doc, _ := ds.RobotsTXT("/docs")
	wantContains(t, doc,
		"Allow: /pub\n",
		"Disallow: /app\n",
		"Sitemap: https://x.test/docs/sitemap.xml\n",
		"Agentmap: https://x.test/docs/.well-known/ai-catalog.json\n",
		"License: https://x.test/docs/license.xml\n",
	)
	wantAbsent(t, doc, "/docs/pub", "/docs/app")

	explicit := sweepHost(nil,
		WithSitemap(SitemapConfig{BaseURL: "https://x.test"}),
		WithRobots(RobotsConfig{
			SitemapURL:  "https://cdn.x.test/sitemap.xml",
			AgentmapURL: "https://cdn.x.test/ai-catalog.json",
			LicenseURL:  "https://cdn.x.test/license.xml",
		}),
	)
	explicit.SetARDManifestPaths("/.well-known/ai-catalog.json", "/.well-known/ard.json")
	explicit.SetRSLPath("/license.xml")
	explicitDoc, _ := explicit.RobotsTXT("/docs")
	wantContains(t, explicitDoc,
		"Sitemap: https://cdn.x.test/sitemap.xml\n",
		"Agentmap: https://cdn.x.test/ai-catalog.json\n",
		"License: https://cdn.x.test/license.xml\n",
	)
	wantAbsent(t, explicitDoc, "/docs/")
}

func TestSweepSeoRobotsRootRuleNotPrefixed(t *testing.T) {
	ds := sweepHost(nil, WithRobots(RobotsConfig{Disallow: []string{"/"}}))
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	doc, _ := ds.RobotsTXT("")
	wantEqual(t, strings.Count(doc, "Disallow:"), 1, "Disallow count")
}

func TestSweepSeoFrontMatterDropsUnsafeURLs(t *testing.T) {
	const bad = "javascript:alert(1)"
	fm := screenSEOFrontMatter("T", SEO{Canonical: bad, OG: &OG{Title: "o", Image: bad}, Hreflangs: []HreflangLink{{Lang: "en", URL: bad}, {Lang: "fr", URL: "https://x.test/fr"}, {Lang: "de"}}})
	wantAbsent(t, fm, "javascript", `"en"`, `"de"`)
	wantContains(t, fm, `- "fr"`)
	mustCond(t, strings.HasPrefix(fm, "---\ntitle: \"T\"\n"), "front matter must open with title")
}

func TestSweepSeoYAMLQuoteEscapesControls(t *testing.T) {
	wantEqual(t, yamlDoubleQuote("a\"b\\c\nd\re\tf\x01g\x7fh: #i"), `"a\"b\\c\nd\re\tf\x01g\x7fh: #i"`, "yamlDoubleQuote")
}

func TestSweepSeoDescriptionNameIsCaseAndSpaceFree(t *testing.T) {
	_, first := scanDescriptions(`<meta name=" DESCRIPTION " content="a"><meta name="description" content="b">`, 1)
	wantContains(t, first, `content="a"`)
}

func TestSweepSeoOrganizationOmitsEmptyParts(t *testing.T) {
	ld := sweepHost(nil, WithOrganization(OrganizationConfig{Name: "Acme", URL: "https://acme.test"})).organizationJSONLD()
	wantContains(t, ld, `"Acme"`)
	wantAbsent(t, ld, "contactPoint", "address")
}

func TestSweepSeoRenderLocalesIncludeFallback(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "k", i18n.Message{Text: "v"})
	var keys []string
	for _, l := range sweepHost(nil).renderLocales(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en"))) {
		keys = append(keys, l.key)
	}
	wantEqual(t, strings.Join(keys, ","), "en,fr", "renderLocales")
}

func TestSweepSeoPerLocaleWaiterRetriesAfterPanic(t *testing.T) {
	var p perLocale[int]
	started, release, got := make(chan struct{}), make(chan struct{}), make(chan int)
	go func() {
		defer func() { _ = recover() }()
		p.get("k", func() int { close(started); <-release; panic("refused") })
	}()
	<-started
	go func() { got <- p.get("k", func() int { return 7 }) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	wantEqual(t, <-got, 7, "retried build")
}

func TestSweepSeoAlternatesNeedBaseURL(t *testing.T) {
	ds := sweepHost(nil)
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	mustCond(t, ds.localeAlternates(context.Background(), "/a") == nil, "alternates without BaseURL")
}

func TestSweepSeoOGURLCarriesPrefix(t *testing.T) {
	set := i18n.PathLocales{Default: "en", Prefixed: []string{"es"}}
	ds := sweepHost(nil, WithSitemap(SitemapConfig{BaseURL: "https://x.test"}))
	ds.SetPathLocales(set)
	declared := &OG{URL: "https://x.test/pricing"}
	s := ds.localizeSEO(i18n.WithPathLocale(context.Background(), set, "es"), "/pricing", SEO{OG: declared})
	wantEqual(t, s.OG.URL, "https://x.test/es/pricing", "localized og:url")
	wantEqual(t, declared.URL, "https://x.test/pricing", "declared og:url unchanged")
}

func TestSweepSeoLocaleRenderCarriesPathLocale(t *testing.T) {
	ds := sweepHost(nil)
	ds.SetPathLocales(i18n.PathLocales{Default: "en", Prefixed: []string{"es"}})
	tr := i18n.NewTranslator(i18n.NewMapCatalog(), "en")
	wantEqual(t, i18n.PathPrefix(ds.localeRenderFor(tr, "es").ctx), "/es", "es prefix")
	wantEqual(t, i18n.PathPrefix(ds.localeRenderFor(tr, "de").ctx), "", "unlisted locale prefix")
}

// --- Top-level UIHost core sweep ---

func TestSweepCorePhraseAroundValueCannotPoseAsPlaceholder(t *testing.T) {
	got := string(phraseAround(context.Background(), pageMethodBody, "path", render.HTML("<code>/x</code>"), map[string]any{"method": "{{path}}"}))
	wantContains(t, got, "<code>/x</code>.")
	mustCond(t, strings.Index(got, "<code>") >= strings.Index(got, "allowed"), "placeholder value moved node")
}

func TestSweepCorePutBuilderDropsLargeBuilders(t *testing.T) {
	big := new(strings.Builder)
	big.Grow(128 * 1024)
	PutBuilder(big)
	for range 4 {
		mustCond(t, GetBuilder() != big, "oversize builder returned to pool")
	}
}

func TestSweepCoreGetBuilderIsEmpty(t *testing.T) {
	for range 4 {
		b := GetBuilder()
		b.WriteString("stale")
		PutBuilder(b)
		wantEqual(t, GetBuilder().Len(), 0, "pooled builder len")
	}
}

func TestSweepCoreRoutePatternsSkipRedirects(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &testHomeComp{}, nil)
	a.Register("/items/{id}", &slugScreen{}, nil)
	a.Redirect("/old", "/")
	got := New(a).RoutePatterns()
	wantCond(t, !slices.Contains(got, "/old") && slices.Contains(got, "/") && len(got) == 2, fmt.Sprintf("RoutePatterns=%v", got))
}

func TestSweepCoreAuthenticatedCheckRefusesGrant(t *testing.T) {
	widget.SetAuthenticatedCheck(nil)
	t.Cleanup(func() { widget.SetAuthenticatedCheck(nil) })
	sweepHost(&testHomeComp{}).Mount(router.New())
	check := widget.AuthenticatedCheck()
	req := httptest.NewRequest(http.MethodGet, "/core-ui/widget/w/state", nil)
	req = req.WithContext(handler.SetUser(req.Context(), r4GateUser{}))
	wantEqual(t, check(req), true, "signed-in caller")
	wantEqual(t, check(httptest.NewRequest(http.MethodGet, "/core-ui/widget/w/state", nil)), false, "anon caller")
	req.Header.Set(embedGrantHeader, "emg_any")
	wantEqual(t, check(req), false, "embed grant caller")
}

func TestSweepCoreInfrastructurePostRoutesRefuseGET(t *testing.T) {
	r := router.New()
	newTestHost(map[string]component.Component{"/": &testHomeComp{}}).Mount(r)
	for _, p := range []string{"/__gofastr/session", "/__gofastr/action"} {
		rec := get(r, p)
		wantStatus(t, rec, http.StatusMethodNotAllowed)
		wantHeader(t, rec, "Allow", "POST")
	}
}

func TestSweepCoreStaticRenderRefusesNonPages(t *testing.T) {
	a := outlet404App()
	a.RegisterScreen(app.NewScreen("/to-login", &testHomeComp{}).WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Redirect("/login") })), nil)
	a.RegisterScreen(app.NewScreen("/forbidden", &testHomeComp{}).WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(http.StatusForbidden) })), nil)
	ds := New(a)
	var blocked *PolicyBlockedError
	for _, p := range []string{"/to-login", "/forbidden"} {
		_, err := ds.RenderStaticPage(context.Background(), p)
		wantCond(t, errors.As(err, &blocked), p+" want *PolicyBlockedError")
	}
	var outlet *NotFoundOutletError
	_, err := ds.RenderStaticPage(context.Background(), "/missing")
	wantCond(t, errors.As(err, &outlet), "want *NotFoundOutletError")
	var status *StatusPageError
	_, err = sweepRoutes(map[string]component.Component{"/record": drawsMissing{}}).RenderStaticPage(context.Background(), "/record")
	wantCond(t, errors.As(err, &status) && status.Status == http.StatusNotFound, "want *StatusPageError 404")
	_, err = ds.RenderStaticPage(context.Background(), "/present")
	mustNilErr(t, err)
}

func TestSweepCoreStaticNotFoundPageNeedsRootLayout(t *testing.T) {
	_, ok := sweepHost(&testHomeComp{}).RenderStaticNotFoundPage(context.Background(), "/404.html")
	wantEqual(t, ok, false, "without root layout")
	page, ok := newTestHost(map[string]component.Component{"/": &testHomeComp{}}).RenderStaticNotFoundPage(context.Background(), "/404.html")
	wantEqual(t, ok, true, "static 404 ok")
	wantContains(t, page, "This page does not exist.")
	wantAbsent(t, page, "gofastr-sse")
}

func TestSweepCoreHasScreen(t *testing.T) {
	_, known := (&UIHost{}).HasScreen("/x")
	wantEqual(t, known, false, "host without app")
	ds := sweepRoutes(map[string]component.Component{"/orders/{id}": &slugScreen{}})
	has, known := ds.HasScreen("/orders/42")
	wantEqual(t, has && known, true, "HasScreen(/orders/42)")
	has, known = ds.HasScreen("/issues/42")
	wantEqual(t, !has && known, true, "HasScreen(/issues/42)")
}

func TestSweepCoreFromPathKeepsQueryAsSent(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Gofastr-From", "/docs/a%20b?q=%41")
	wantEqual(t, fromPath(req), "/docs/a b?q=%41", "fromPath")
}

func TestSweepCoreSocialHeadURLsAllowListed(t *testing.T) {
	ds := sweepHost(&testHomeComp{},
		WithOpenGraph(OG{Title: "t", Image: "javascript:sweep-og-image", URL: "data:text/html,sweep-og-url"}),
		WithTwitterCard(TwitterCard{Card: "summary", Image: "javascript:sweep-tw-image"}),
		WithCanonicalURL("javascript:sweep-canonical"))
	body := get(ds, "/").Body.String()
	wantAbsent(t, body, "sweep-og-image", "sweep-og-url", "sweep-tw-image", "sweep-canonical")
	wantContains(t, body, `property="og:title"`)
}

func TestSweepCoreRuntimeJSImmutableAtItsHash(t *testing.T) {
	ds := sweepHost(&testHomeComp{})
	wantHeaderContains(t, get(ds, "/__gofastr/runtime.js?v="+widget.RuntimeHash()), "Cache-Control", "immutable")
	wantAbsent(t, get(ds, "/__gofastr/runtime.js?v=stale").Header().Get("Cache-Control"), "immutable")
}

func TestSweepCoreMountRefusesFillOutsideTheChain(t *testing.T) {
	stray := app.NewOutlet("sweep-stray", app.OutletOptions{})
	_ = app.NewLayout("sweep-other", app.LayoutSpec{Outlets: []*app.Outlet{stray}}, func(_ context.Context, l *app.LayoutTree) render.HTML { return l.Primary() })
	a := app.NewApp("x")
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(app.NewScreen("/", &testHomeComp{}).Fill(stray, statusFillComp("x")), nil)
	wantContains(t, mustPanic(t, func() { New(a).Mount(router.New()) }), "sweep-stray")
}

func TestSweepCoreWidgetCatalogWithheldWithoutSession(t *testing.T) {
	widget.Mount(router.New(), &widget.Definition{Name: "sweepcore-catalog"})
	rec := get(sweepHost(&testHomeComp{}), "/__gofastr/widgets?page=/")
	wantStatus(t, rec, http.StatusUnauthorized)
	wantAbsent(t, rec.Body.String(), "sweepcore-catalog")
}

func TestSweepCoreNoLiveChannelOmitsTheSSEMeta(t *testing.T) {
	wantContains(t, get(sweepHost(&testHomeComp{}), "/").Body.String(), `name="gofastr-sse"`)
	wantAbsent(t, get(sweepHost(&testHomeComp{}, WithNoLiveChannel()), "/").Body.String(), `name="gofastr-sse"`)
}

func TestSweepCorePageLoadingRendersIntoThePage(t *testing.T) {
	wantContains(t, get(sweepHost(&testHomeComp{}, WithPageLoading(statusFillComp("sweep-page-loading"))), "/").Body.String(), "data-fui-page-loading", "sweep-page-loading")
}

func TestSweepCoreLLMMDOptOuts(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &testHomeComp{}, nil)
	for _, scr := range []*app.Screen{app.NewScreen("/hidden", &testHomeComp{}).WithTitle("Hidden"), app.NewScreen("/things/{slug}", &slugScreen{}).WithTitle("Thing")} {
		scr.NoLLMMD = true
		a.RegisterScreen(scr, nil)
	}
	ds := New(a, WithPublicLLMMD())
	for _, p := range []string{"/hidden/llm.md", "/things/42/llm.md"} {
		wantCond(t, get(ds, p).Code != http.StatusOK, p+" should not be 200")
	}
	wantStatus(t, get(ds, "/llm.md"), http.StatusOK)
	off := app.NewApp("x")
	off.Register("/", &testHomeComp{}, nil)
	off.NoLLMMD = true
	ds = New(off, WithPublicLLMMD())
	for _, p := range []string{"/llm-pages.md", "/llm.md"} {
		wantCond(t, get(ds, p).Code != http.StatusOK, p+" with app NoLLMMD should not be 200")
	}
}

func TestSweepCorePatternLLMMDWithheldByPolicy(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/", &testHomeComp{}, nil)
	a.RegisterScreen(app.NewScreen("/vault/{slug}", &slugScreen{}).WithTitle("sweep-vault-title").
		WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return decide.Block(http.StatusForbidden) })), nil)
	body := get(New(a, WithPublicLLMMD()), "/vault/:slug/llm.md").Body.String()
	wantAbsent(t, body, "sweep-vault-title")
	wantContains(t, body, "Content withheld")
}

func TestSweepCoreStaticDirDirectoryFallsThroughToScreen(t *testing.T) {
	dir := t.TempDir()
	mustNilErr(t, os.MkdirAll(filepath.Join(dir, "docs"), 0o755))
	wantContains(t, getOK(t, sweepRoutes(map[string]component.Component{"/docs": &testHomeComp{}}, WithStaticDir(dir)), "/docs"), "Home Page")
}

func TestSweepCoreTrailingSlashLocationIsEscaped(t *testing.T) {
	rec := get(sweepRoutes(map[string]component.Component{"/": &testHomeComp{}, "/a b/": &testHomeComp{}}), "/a%20b")
	wantStatus(t, rec, http.StatusMovedPermanently)
	wantHeader(t, rec, "Location", "/a%20b/")
}

func TestSweepCoreStaticPageLinksEachComponentSheet(t *testing.T) {
	registry.IsolateForTest(t)
	page, err := newTestUIHostForMany(registerTestStyle(t, "sweep-a"), registerTestStyle(t, "sweep-b")).RenderStaticPage(context.Background(), "/")
	mustNilErr(t, err)
	wantCond(t, !strings.Contains(page, "comp-bundle.css"), "static page links bundle: "+excerpt(page, "comp-bundle"))
}

func TestSweepHostAccessorsReportTheConfiguredValues(t *testing.T) {
	bare := sweepHost(nil)
	dir := t.TempDir()
	cssPath := filepath.Join(dir, "extra.css")
	mustNilErr(t, os.WriteFile(cssPath, []byte(".x{color:red}"), 0o600))
	fsys := fstest.MapFS{"a.txt": {Data: []byte("a")}}
	ds := sweepHost(nil, WithCustomCSS(".y{}"), WithStaticDir(dir), WithPWA(PWAConfig{Name: "P"}))
	ds.SetStaticFS(fsys)
	_, bareLocales := bare.PathLocales()
	_, bareSitemap := bare.SitemapXML("")
	_, bareRobots := bare.RobotsTXT("")
	for _, c := range []struct {
		label string
		ok    bool
	}{
		{"CustomCSS", ds.CustomCSS() == ".y{}" && bare.CustomCSS() == ""},
		{"StaticDir", ds.StaticDir() == dir && bare.StaticDir() == ""},
		{"HasStaticFS", ds.HasStaticFS() && !bare.HasStaticFS()},
		{"StaticFS", reflect.DeepEqual(ds.StaticFS(), fs.FS(fsys)) && bare.StaticFS() == nil},
		{"PWAEnabled", ds.PWAEnabled() && !bare.PWAEnabled()},
		{"EmbedHost", bare.EmbedHost() == nil},
		{"UIApp", ds.UIApp() == ds.App && ds.UIApp().Name == "x"},
		{"PathLocales unset", !bareLocales},
		{"SitemapXML unset", !bareSitemap},
		{"RobotsTXT unset", !bareRobots},
		{"ReadCustomCSSFile", ReadCustomCSSFile(cssPath) == ".x{color:red}"},
		{"ReadCustomCSSFile of a missing file", ReadCustomCSSFile(filepath.Join(dir, "missing.css")) == ""},
	} {
		wantCond(t, c.ok, c.label+" does not report what the host was configured with")
	}
}

func TestSweepStaticRenderErrorsNameThePathAndTheCause(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want []string
	}{
		{&NotFoundOutletError{Path: "/a"}, []string{`static render "/a"`, "FallbackNotFound outlet had no fill", "404"}},
		{&StatusPageError{Path: "/b", Status: 410}, []string{`static render "/b"`, "answers 410, not 200"}},
		{&PolicyBlockedError{Path: "/c", Decision: "block status 403"}, []string{`static render "/c"`, "policy returned block status 403"}},
	} {
		wantContains(t, tc.err.Error(), tc.want...)
	}
}

func TestSweepUnconfiguredDocumentHandlersAnswer404(t *testing.T) {
	bare := sweepHost(nil)
	agent := newAgentReadyHost(WithAgentReady(AgentReadyConfig{BaseURL: "https://ok.example"}))
	for _, c := range []struct {
		name string
		h    http.HandlerFunc
	}{
		{"pwa manifest", bare.handlePWAManifest},
		{"pwa service worker", bare.handlePWAServiceWorker},
		{"jwks", bare.handleJWKS},
		{"jwks unsigned", agent.handleJWKS},
		{"llms.txt", agent.handleLLMsTxt},
		{"llms-full.txt", agent.handleLLMsFullTxt},
	} {
		rec := httptest.NewRecorder()
		c.h(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
		wantEqual(t, rec.Code, http.StatusNotFound, c.name+" status")
	}
}

func TestSweepAgentSigningJOSESignatureVerifiesOnEveryCurve(t *testing.T) {
	input := []byte("protected.payload")
	for _, curve := range []elliptic.Curve{elliptic.P256(), elliptic.P384(), elliptic.P521()} {
		key := newECKey(t, curve)
		rk, err := resolveSigningKey(AgentCardSigningKey{KeyID: "k", Signer: key})
		mustNilErr(t, err)
		sig, err := signJWSInput(rk, input)
		mustNilErr(t, err)
		wantCond(t, verifyRawJWS(t, key.Public(), rk.alg, input, sig), rk.alg+" signature does not verify")
		rk.alg = "ES999"
		_, err = signJWSInput(rk, input)
		wantCond(t, err != nil && strings.Contains(err.Error(), `alg "ES999" on EC key`), fmt.Sprintf("unknown alg err = %v", err))
	}
}

func chromePartsFor(page string) chromeParts {
	p := chromeParts{page: page, headOpenInsert: "<!--open-->", headMeta: borrowBuilder(), headAfterComp: borrowBuilder(), headTail: borrowBuilder(), scripts: borrowBuilder()}
	p.headMeta.WriteString("<!--meta-->")
	p.headAfterComp.WriteString("<!--after-->")
	p.headTail.WriteString("<!--tail-->")
	p.scripts.WriteString("<!--scripts-->")
	p.inlined = &firstPaintPlan{comp: &bundleBlock{names: []string{"a", "b"}, href: "/c.css?x=1&y=2"}}
	p.inlined.comp.body = ".a{}"
	p.inlined.app.body = ".app{}"
	return p
}

func TestSweepDocumentStreamInjectsByMarkerWhenTheHeadIsUnusual(t *testing.T) {
	logs := captureSlogBuf(t)
	const viewport = `<meta content="width=device-width, initial-scale=1.0" name="viewport">`
	for _, tc := range []struct{ name, page, want string }{
		{"no head at all", "<html><body>x</body></html>", "<html><body>x<!--confirm--><!--widgets--></body></html>"},
		{"head with attributes", `<head lang="en">` + viewport + "</head><body>x</body>",
			`<head lang="en"><meta content="width=device-width, initial-scale=1.0, viewport-fit=cover" name="viewport">` +
				`<!--meta--><style data-cui-bundle="a,b" data-cui-bundle-href="/c.css?x=1&amp;y=2">.a{}</style>` + "\n" +
				`<!--after--><style id="cui-app-css">.app{}</style>` + "\n" +
				"<!--tail--><!--scripts--><!--data-->\n</head><body>x<!--confirm--><!--widgets--></body>"},
		{"plain head, no body close", "<head></head><body>x",
			`<head><!--open--><!--meta--><style data-cui-bundle="a,b" data-cui-bundle-href="/c.css?x=1&amp;y=2">.a{}</style>` + "\n" +
				`<!--after--><style id="cui-app-css">.app{}</style>` + "\n" + "<!--tail--><!--scripts--><!--data-->\n</head><body>x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			parts := chromePartsFor(tc.page)
			defer parts.release()
			var out strings.Builder
			writeDocumentStream(&out, parts, "<!--data-->", "<!--confirm-->", "<!--widgets-->")
			wantEqual(t, out.String(), tc.want, "document")
			if !strings.Contains(tc.want, "<!--confirm-->") {
				wantContains(t, logs.String(), `injecting="confirm dialog"`, `injecting="widget chrome"`)
			}
		})
	}
}

type robotsHeadComp struct{ seoTestComp }

func (robotsHeadComp) ScreenSEO(context.Context) SEO { return SEO{Robots: `noindex, "nofollow"`} }

func TestSweepContentOnlyStaticRenderKeepsOnlySearchHeadTags(t *testing.T) {
	head := `<title>Own title</title><meta name="keywords" content="k"><script>alert(1)</script>`
	a := app.NewApp("x")
	a.Register("/", &robotsHeadComp{seoTestComp{headHTML: head}}, nil)
	a.Register("/plain", &seoTestComp{headHTML: `<meta name="keywords" content="k">`}, nil)
	ds := New(a)
	ctx := searchmode.WithContentOnly(context.Background())
	page, err := ds.RenderStaticPage(ctx, "/")
	mustNilErr(t, err)
	wantContains(t, page, `<meta name="robots" content="noindex, &#34;nofollow&#34;" data-cui-page-meta="">`, "<title>Own title</title>")
	wantAbsent(t, page, "alert(1)", "/__gofastr/runtime", `id="cui-app-css"`)
	full, err := ds.RenderStaticPage(context.Background(), "/")
	mustNilErr(t, err)
	wantContains(t, full, "/__gofastr/")
	plain, err := ds.RenderStaticPage(ctx, "/plain")
	mustNilErr(t, err)
	wantAbsent(t, plain, "data-cui-page-meta", "keywords", "/__gofastr/")
	wantEqual(t, ds.injectSearchHeadMeta(withoutRouteMeta(ctx), "<head></head>", "/", nil), "<head></head>", "route meta off")
	wantEqual(t, ds.injectSearchHeadMeta(ctx, "<head></head>", "/nope", nil), "<head></head>", "unknown route")
}

func TestSweepHeadScrubRebuildsTheTitleFromDecodedText(t *testing.T) {
	got := stripInlineScripts(`<title lang="en" onclick="x()">Tom &amp; <b>Jerry</b></title><meta name="a" content="b">`)
	wantEqual(t, got, `<title lang="en">Tom &amp; &lt;b&gt;Jerry&lt;/b&gt;</title><meta name="a" content="b">`, "scrubbed head")
}

func TestSweepModulePreloadsMergeThePageAndItsChromeMarkup(t *testing.T) {
	const page, chrome = `<div data-cui-reveal></div>`, `<div data-cui-poll="5s"></div><div data-cui-reveal></div>`
	pageOnly := mergeNeededModules(page, "")
	wantCond(t, len(pageOnly) > 0 && slices.Equal(pageOnly, mergeNeededModules(page, "<p>plain</p>")), "chrome with no marker changed the module list")
	both := mergeNeededModules(page, chrome)
	wantCond(t, slices.Equal(both, mergeNeededModules(page+chrome, "")) && slices.IsSorted(both) && len(both) > len(pageOnly),
		fmt.Sprintf("merged = %v, want the sorted union of %v and the chrome's modules", both, pageOnly))
	links := runtimeModulePreloadLinksExtra(page, chrome, pageOnly[0])
	wantAbsent(t, links, "/runtime/"+pageOnly[0]+".js")
	wantEqual(t, strings.Count(links, `<link rel="preload"`), len(both)-1, "preload links after skipping one module")
	wantEqual(t, runtimeModulePreloadLinksExtra("<p>plain</p>", ""), "", "links for a page with no marker")
}
