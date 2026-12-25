package uihost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fembed "github.com/DonaldMurillo/gofastr/framework/embed"
)

const (
	embedTestOrigin  = "https://acme.com"
	embedTestOrigin2 = "https://shop.acme.com"
	embedNonceKey    = "nonce-key-nonce-key-nonce-key-32"
	embedGrantKey    = "grant-key-grant-key-grant-key-32"
)

func newKeyedEmbedHost(t *testing.T, cfg fembed.Config) *fembed.Host {
	t.Helper()
	if cfg.BurnStore == nil {
		cfg.BurnStore = fembed.NewMemoryBurnStore()
	}
	eh, err := fembed.New(cfg)
	if err != nil {
		t.Fatalf("embed.New: %v", err)
	}
	eh.SetKeys([]byte(embedNonceKey), []byte(embedGrantKey))
	return eh
}

func presentHeader(r *http.Request, key string) string {
	if r != nil && r.Header.Get(key) != "" {
		return "present"
	}
	return "none"
}

// embedSubjectComp echoes authenticated user, ambient credentials, and grant into test HTML.
type embedSubjectComp struct{}

func (c *embedSubjectComp) Render() render.HTML { return c.RenderCtx(context.Background()) }

func (c *embedSubjectComp) RenderCtx(ctx context.Context) render.HTML {
	viewer := "anonymous"
	if u, ok := handler.GetUser(ctx); ok {
		if s, ok := u.(string); ok {
			viewer = s
		}
	}
	r := app.RequestFromContext(ctx)
	grant := "absent"
	if g, ok := fembed.GrantFromContext(ctx); ok {
		grant = "present/" + g.Surface + "/" + strings.Join(g.Scopes, ",")
	}
	return render.HTML("<p>viewer:" + viewer + "</p><p>cookie:" + presentHeader(r, "Cookie") +
		"</p><p>authorization:" + presentHeader(r, "Authorization") +
		"</p><p>x-api-key:" + presentHeader(r, "X-API-Key") +
		"</p><p>grant:" + grant + "</p>") // not-a-secret: echoes request headers into test HTML so assertions see what survived the strip
}

func (c *embedSubjectComp) Actions() {
	component.On("embed-probe", func(_ *component.ComponentContext) {})
}

// embedTestScreen is a minimal fembed.Screen for direct fembed.Host tests.
type embedTestScreen struct{ path string }

func (s embedTestScreen) RoutePath() string { return s.path }

type routeOnlyEmbedScreen string

func (s routeOnlyEmbedScreen) RoutePath() string { return string(s) }

type embedFixture struct {
	host    *UIHost
	embed   *fembed.Host
	surface string
}

func newEmbedFixture(t *testing.T, mutate ...func(*fembed.Config)) embedFixture {
	t.Helper()
	application := app.NewApp("Embed Test")
	application.SetDefaultLayout(headerLayout("main", htmlComp("Test Site")))
	reportsScreen := app.NewScreen("/reports", &embedSubjectComp{}).WithTitle("Reports")
	otherScreen := app.NewScreen("/other", &embedSubjectComp{}).WithTitle("Other")
	application.RegisterScreen(reportsScreen, nil)
	application.RegisterScreen(otherScreen, nil)

	cfg := fembed.Config{
		Surfaces: []fembed.Surface{
			{
				Name:    "reports",
				Screen:  reportsScreen,
				Origins: []string{embedTestOrigin, embedTestOrigin2},
				Scopes:  []string{"read"},
				Theme:   fembed.ThemeConfig{AllowTokens: []string{"color-primary"}, MaxVariants: 2},
			},
			{Name: "other", Screen: otherScreen, Origins: []string{embedTestOrigin}},
		},
		Resolve: func(_ context.Context, subject string) (any, error) { return subject, nil },
	}
	for _, m := range mutate {
		m(&cfg)
	}
	eh := newKeyedEmbedHost(t, cfg)
	return embedFixture{host: New(application, WithEmbed(eh)), embed: eh, surface: "reports"}
}

func singleSurfaceEmbedFixture(t *testing.T, name string, scr *app.Screen, mutate ...func(*fembed.Config)) embedFixture {
	t.Helper()
	a := app.NewApp(name)
	a.SetDefaultLayout(bareLayout("main"))
	a.RegisterScreen(scr, nil)
	cfg := fembed.Config{
		Surfaces: []fembed.Surface{{Name: "reports", Screen: scr, Origins: []string{embedTestOrigin}, Scopes: []string{"read"}}},
		Resolve:  func(_ context.Context, subject string) (any, error) { return subject, nil },
	}
	for _, m := range mutate {
		m(&cfg)
	}
	eh := newKeyedEmbedHost(t, cfg)
	return embedFixture{host: New(a, WithEmbed(eh)), embed: eh, surface: "reports"}
}

func policyEmbedFixture(t *testing.T, policy app.Policy) embedFixture {
	t.Helper()
	scr := app.NewScreen("/reports", &embedSubjectComp{}).WithTitle("Reports")
	if policy != nil {
		scr = scr.WithPolicy(policy)
	}
	return singleSurfaceEmbedFixture(t, "Embed Policy Test", scr)
}

func (f embedFixture) do(t *testing.T, method, path string, body string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	for _, m := range mutate {
		m(req)
	}
	return serveReq(f.host, req)
}

func (f embedFixture) get(t *testing.T, path string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodGet, path, "", mutate...)
}

func (f embedFixture) getWithGrant(t *testing.T, path, grant string, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodGet, path, "", append([]func(*http.Request){withEmbedGrant(grant)}, mutate...)...)
}

func (f embedFixture) getReportsContent(t *testing.T, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	return f.getWithGrant(t, "/__gofastr/embed/reports/content", f.grantFor(t, "reports"), mutate...)
}

func (f embedFixture) mintNonce(t *testing.T, surface, subject, origin string) string {
	t.Helper()
	nonce, err := f.embed.MintNonce(context.Background(), surface, subject, origin, nil)
	if err != nil {
		t.Fatalf("MintNonce: %v", err)
	}
	return nonce
}

func (f embedFixture) exchange(t *testing.T, token, origin string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"token": token, "origin": origin})
	return f.do(t, http.MethodPost, "/__gofastr/embed-exchange", string(body))
}

func (f embedFixture) grantFor(t *testing.T, surface string) string {
	t.Helper()
	rec := f.exchange(t, f.mintNonce(t, surface, "user-7", embedTestOrigin), embedTestOrigin)
	wantStatus(t, rec, http.StatusOK)
	grant, exp := decodeEmbedGrant(t, rec)
	if grant == "" || exp <= 0 {
		t.Fatalf("exchange returned unusable grant: grant=%q expires_in_ms=%d", grant, exp)
	}
	return grant
}

func decodeEmbedGrant(t *testing.T, rec *httptest.ResponseRecorder) (string, int64) {
	t.Helper()
	var out struct {
		Grant       string `json:"grant"`
		ExpiresInMS int64  `json:"expires_in_ms"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode grant: %v", err)
	}
	return out.Grant, out.ExpiresInMS
}

func withEmbedGrant(grant string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(embedGrantHeader, grant) }
}

func withEmbedSessionCookies(tok string) func(*http.Request) {
	return func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: sessionCookieSecureName, Value: tok})
		r.AddCookie(&http.Cookie{Name: sessionCookieDevName, Value: tok})
	}
}

func embedThemeParam(t *testing.T, tokens map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(tokens)
	if err != nil {
		t.Fatalf("marshal theme: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func embedThemeSurface(t *testing.T, maxVariants int, allowTokens ...string) (*UIHost, *fembed.ResolvedSurface) {
	t.Helper()
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{{
			Name:    "reports",
			Screen:  embedTestScreen{"/reports"},
			Origins: []string{embedTestOrigin},
			Theme:   fembed.ThemeConfig{AllowTokens: allowTokens, MaxVariants: maxVariants},
		}},
	})
	ds := New(app.NewApp("variant-test").WithTheme(style.DefaultTheme()), WithEmbed(eh))
	surface, ok := eh.Lookup("reports")
	if !ok {
		t.Fatal("Lookup reports: not found")
	}
	return ds, surface
}

func embedThemeCounts(h *UIHost, surface string) (resolved, used int) {
	h.embedThemes.mu.Lock()
	defer h.embedThemes.mu.Unlock()
	return len(h.embedThemes.resolved[surface]), len(h.embedThemes.used[surface])
}

func frameAncestorsOf(t *testing.T, policy string) string {
	t.Helper()
	for d := range strings.SplitSeq(policy, ";") {
		if d = strings.TrimSpace(d); strings.HasPrefix(d, "frame-ancestors") {
			return d
		}
	}
	t.Fatalf("no frame-ancestors directive in %q", policy)
	return ""
}

func widgetOnlyRoute(path string) []widget.RouteMatcher {
	return []widget.RouteMatcher{func(p string) bool { return p == path }}
}

// serverActionScreenComp registers an action whose ClientJS calls G.serverAction.
type serverActionScreenComp struct{}

func (serverActionScreenComp) Render() render.HTML { return render.HTML("<p>save</p>") }
func (*serverActionScreenComp) Actions() {
	component.On("save", func(*component.ComponentContext) {}, component.WithClientJS(`G.serverAction("save")`))
}

// plainActionScreenComp registers a client-only action (no G.serverAction).
type plainActionScreenComp struct{}

func (plainActionScreenComp) Render() render.HTML { return render.HTML("<p>ok</p>") }
func (*plainActionScreenComp) Actions() {
	component.On("click", func(*component.ComponentContext) {}, component.WithClientJS(`G.setState("n", 1)`))
}

// childActionComp is a screen/child component carrying a server action.
type childActionComp struct{}

func (*childActionComp) Render() render.HTML {
	return render.HTML(`<button data-component="child-action" data-action="save">Save</button>`)
}
func (*childActionComp) Actions() {
	component.On("save", func(*component.ComponentContext) {}, component.WithClientJS(`G.serverAction("save")`))
}

func buildEmbedHostWithScreen(t *testing.T, comp component.Component, route string) (*app.App, *fembed.Host) {
	t.Helper()
	application := app.NewApp("server-action embed")
	scr := app.NewScreen(route, comp)
	application.RegisterScreen(scr, nil)
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{{Name: "reports", Screen: scr, Origins: []string{embedTestOrigin}}},
	})
	return application, eh
}

func buildEmbedGateHost(t *testing.T, name string, screen *app.Screen, extra ...*app.Screen) *UIHost {
	t.Helper()
	application := app.NewApp(name)
	for _, s := range append([]*app.Screen{screen}, extra...) {
		application.RegisterScreen(s, nil)
	}
	eh := newKeyedEmbedHost(t, fembed.Config{
		Surfaces: []fembed.Surface{{Name: "reports", Screen: screen, Origins: []string{embedTestOrigin}}},
	})
	return New(application, WithEmbed(eh))
}

func panicFromMount(t *testing.T, ds *UIHost) string {
	t.Helper()
	var got any
	func() {
		defer func() { got = recover() }()
		ds.Mount(router.New())
	}()
	switch v := got.(type) {
	case string:
		return strings.TrimSpace(v)
	case error:
		return strings.TrimSpace(v.Error())
	default:
		return ""
	}
}
