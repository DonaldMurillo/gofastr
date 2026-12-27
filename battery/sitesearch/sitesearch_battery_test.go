package sitesearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type htmlScreen string

func (s htmlScreen) Render() render.HTML { return render.HTML(s) }

func newSite(t *testing.T, bat *Battery) *framework.App {
	t.Helper()
	site := coreapp.NewApp("sitesearch-test")
	site.Register("/", htmlScreen(`<main><h1>Home</h1><p>Welcome to the demo.</p></main>`), nil)
	site.Register("/docs/forms", htmlScreen(`<main><nav>sidebar formsnav</nav><h1>Forms</h1>
		<p>Build a form from fields.</p>
		<h2 id="validation">Validation</h2><p>Errors render beside each field.</p></main>`), nil)
	site.Register("/private", htmlScreen(`<meta name="robots" content="noindex"><main><h1>Validation secrets</h1></main>`), nil)
	app := framework.NewApp(framework.WithoutDefaultMiddleware()).Mount(uihost.New(site))
	noErr(t, app.Batteries.Register(bat))
	return app
}

func initSite(t *testing.T, bat *Battery) *framework.App {
	t.Helper()
	app := newSite(t, bat)
	noErr(t, app.InitPlugins())
	return app
}

func get(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func searchSite(t *testing.T, n int) (*framework.App, *Battery) {
	t.Helper()
	bat := New(Config{Groups: []Group{{Prefix: "/docs/", Label: "Docs"}}})
	app := newSite(t, bat)
	site := app.Mountables()[0].(*uihost.UIHost).App
	site.Register("/search", Screen(bat), nil)
	for i := range n {
		site.Register(fmt.Sprintf("/walrus/%d", i), htmlScreen(fmt.Sprintf(`<main><h1>Walrus %d</h1><p>walrus</p></main>`, i)), nil)
	}
	noErr(t, app.InitPlugins())
	return app, bat
}

func TestLiveQueryFindsSection(t *testing.T) {
	app := initSite(t, New(Config{Groups: []Group{{Prefix: "/docs/", Label: "Docs"}}}))
	rec := get(t, app.Router(), Root+"query?q=valid")
	assert(t, rec.Code == http.StatusOK, "query = %d %s", rec.Code, rec.Body)
	var body struct{ Results []Result }
	noErr(t, json.Unmarshal(rec.Body.Bytes(), &body))
	assert(t, len(body.Results) == 1, "results = %+v", body.Results)
	r := body.Results[0]
	expect(t, r.URL == "/docs/forms" && r.Group == "Docs" && len(r.Sections) == 1 && r.Sections[0].ID == "validation", "result = %+v", r)
	expect(t, strings.Contains(get(t, app.Router(), Root+"query?q=formsnav").Body.String(), `"results":[]`), "sidebar indexed")
}

func TestLiveQueryBoundsParams(t *testing.T) {
	app := initSite(t, New(Config{}))
	expect(t, get(t, app.Router(), Root+"query?q="+strings.Repeat("a", maxQueryBytes+1)).Code == http.StatusRequestURITooLong, "long query")
	expect(t, get(t, app.Router(), Root+"query?q=home&limit=0").Code == http.StatusBadRequest, "limit=0")
}

func TestLiveServesIndexFiles(t *testing.T) {
	app := initSite(t, New(Config{}))
	rec := get(t, app.Router(), Root+"manifest.json")
	assert(t, rec.Code == http.StatusOK && rec.Header().Get("Cache-Control") == "no-cache", "manifest = %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	var m manifest
	noErr(t, json.Unmarshal(rec.Body.Bytes(), &m))
	shards := shardsFor(m, "validation")
	assert(t, len(shards) == 1, "validation shards = %d", len(shards))
	sRec := get(t, app.Router(), Root+shards[0])
	expect(t, sRec.Code == http.StatusOK && strings.Contains(sRec.Body.String(), `"validation"`), "shard %s = %d", shards[0], sRec.Code)
	expect(t, get(t, app.Router(), Root+"nope.json").Code == http.StatusNotFound, "unknown file")
}

func TestExportWritesIndex(t *testing.T) {
	app, dir := newSite(t, New(Config{})), t.TempDir()
	noErr(t, app.ExportStatic(context.Background(), dir, "/base"))
	var m manifest
	noErr(t, json.Unmarshal(must(os.ReadFile(filepath.Join(dir, "__gofastr", "search", "manifest.json")))(t), &m))
	var names []string
	for n := 0; ; n++ {
		name := pageFile(m, n)
		if _, err := os.Stat(filepath.Join(dir, "__gofastr", "search", name)); err != nil {
			break
		}
		names = append(names, name)
	}
	expect(t, len(names) == 2, "exported %d pages, want 2", len(names))
	for _, name := range names {
		frag, err := os.ReadFile(filepath.Join(dir, "__gofastr", "search", name))
		expect(t, err == nil && !strings.Contains(string(frag), "/base"), "fragment %s err=%v", name, err)
	}
}

func TestSourcesAddPages(t *testing.T) {
	bat := New(Config{Sources: []Source{func(context.Context) ([]Page, error) {
		return []Page{{URL: "/records/7", Title: "Zanzibar shipment"}}, nil
	}}})
	initSite(t, bat)
	assert(t, urls(must(bat.Index(context.Background()))(t).Search("zanzibar", 5)) == "/records/7", "zanzibar missing")
}

func TestExcludeMatchesPaths(t *testing.T) {
	bat := New(Config{Exclude: []string{"/docs"}})
	initSite(t, bat)
	idx := must(bat.Index(context.Background()))(t)
	expect(t, idx.Search("validation", 5) == nil, "excluded path indexed")
	expect(t, urls(idx.Search("welcome", 5)) == "/", "welcome missing")
}

func TestGroupsMatchWholeSegments(t *testing.T) {
	b := New(Config{Groups: []Group{{Prefix: "/", Label: "Site"}, {Prefix: "/doc", Label: "Doc"}, {Prefix: "/docs/", Label: "Docs"}}})
	for path, want := range map[string]string{
		"/": "Site", "/doc": "Doc", "/doc/intro": "Doc", "/docs/": "Docs", "/docs/x": "Docs", "/docsx": "Site", "/documents": "Site",
	} {
		expect(t, b.group(path) == want, "group(%q) = %q, want %q", path, b.group(path), want)
	}
}

func TestStartWarmsIndex(t *testing.T) {
	bat := New(Config{})
	initSite(t, bat)
	noErr(t, bat.OnStart(context.Background()))
	noErr(t, bat.OnStop(context.Background()))
	bat.mu.Lock()
	built := bat.idx != nil
	bat.mu.Unlock()
	expect(t, built, "OnStart did not build index")
}

type roleKey struct{}

func TestIndexIgnoresCallerIdentity(t *testing.T) {
	bat := New(Config{})
	app := newSite(t, bat)
	app.Mountables()[0].(*uihost.UIHost).App.RegisterScreen(coreapp.NewScreen("/admin", htmlScreen(`<main><h1>Admin</h1><p>Payroll quokka.</p></main>`)).
		WithPolicy(coreapp.PolicyFunc(func(ctx context.Context) coreapp.Decision {
			if ctx.Value(roleKey{}) == "admin" {
				return decide.Allow()
			}
			return decide.Block(http.StatusForbidden)
		})), nil)
	noErr(t, app.InitPlugins())
	admin := context.WithValue(context.Background(), roleKey{}, "admin")
	noErr(t, bat.Refresh(admin))
	assert(t, must(bat.Index(admin))(t).Search("quokka", 5) == nil, "admin page entered shared index")
}

type panicScreen struct{}

func (panicScreen) Render() render.HTML { panic("broken page") }

func TestExcludeSkipsBeforeRendering(t *testing.T) {
	bat := New(Config{Exclude: []string{"/broken"}})
	app := newSite(t, bat)
	app.Mountables()[0].(*uihost.UIHost).App.Register("/broken", panicScreen{}, nil)
	noErr(t, app.InitPlugins())
	_, err := bat.Index(context.Background())
	expect(t, err == nil, "excluded panic screen broke index: %v", err)
}

func TestExcludeCoversSources(t *testing.T) {
	bat := New(Config{Exclude: []string{"/drafts"}, Sources: []Source{func(context.Context) ([]Page, error) {
		return []Page{{URL: "/drafts/next", Title: "Unannounced zanzibar"}}, nil
	}}})
	initSite(t, bat)
	assert(t, must(bat.Index(context.Background()))(t).Search("zanzibar", 5) == nil, "excluded source indexed")
}

func blockingBattery(t *testing.T) (*Battery, chan struct{}, chan struct{}) {
	t.Helper()
	release, inBuild := make(chan struct{}), make(chan struct{})
	bat := New(Config{Sources: []Source{func(context.Context) ([]Page, error) { close(inBuild); <-release; return nil, nil }}})
	initSite(t, bat)
	t.Cleanup(func() { close(release) })
	return bat, release, inBuild
}

func waitErr(t *testing.T, fn func(context.Context) error, timeoutMsg string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(ctx) }()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal(timeoutMsg)
		return nil
	}
}

func TestStopHonorsDeadlineMidBuild(t *testing.T) {
	bat, _, inBuild := blockingBattery(t)
	noErr(t, bat.OnStart(context.Background()))
	<-inBuild
	expect(t, waitErr(t, bat.OnStop, "OnStop ignored deadline") != nil, "OnStop returned nil while build ran")
}

func TestIndexWaiterHonorsContext(t *testing.T) {
	bat, _, inBuild := blockingBattery(t)
	go func() { _, _ = bat.Index(context.Background()) }()
	<-inBuild
	err := waitErr(t, func(ctx context.Context) error { _, err := bat.Index(ctx); return err }, "waiting Index ignored context")
	expect(t, errors.Is(err, context.DeadlineExceeded), "waiting Index = %v", err)
}

func TestExportStartsFresh(t *testing.T) {
	bat := New(Config{})
	noErr(t, bat.ExportStart(context.Background()))
	noErr(t, bat.ExportPage("/a", `<main><h1>Old</h1><p>stale walrus</p></main>`))
	noErr(t, bat.ExportStart(context.Background()))
	noErr(t, bat.ExportPage("/a", `<main><h1>New</h1><p>fresh walrus</p></main>`))
	for name, body := range must(bat.ExportFiles(context.Background()))(t) {
		expect(t, !strings.Contains(string(body), "stale"), "%s carries stale page", name)
	}
}

func TestBrokenPageLeavesSearchUp(t *testing.T) {
	bat := New(Config{})
	app := newSite(t, bat)
	app.Mountables()[0].(*uihost.UIHost).App.Register("/broken", panicScreen{}, nil)
	noErr(t, app.InitPlugins())
	assert(t, urls(must(bat.Index(context.Background()))(t).Search("validation", 5)) == "/docs/forms", "broken page broke search")
}

func TestFailedBuildWaitsToRetry(t *testing.T) {
	calls := 0
	bat := New(Config{Sources: []Source{func(context.Context) ([]Page, error) { calls++; return nil, errors.New("feed down") }}})
	initSite(t, bat)
	for range 3 {
		_, err := bat.Index(context.Background())
		assert(t, err != nil, "failed source built index")
	}
	expect(t, calls == 1, "calls = %d, want 1", calls)
	assert(t, bat.Refresh(context.Background()) != nil && calls == 2, "Refresh calls=%d", calls)
}

func TestCancelledBuildIsNotCached(t *testing.T) {
	calls := 0
	bat := New(Config{Sources: []Source{func(ctx context.Context) ([]Page, error) {
		calls++
		if calls == 1 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}}})
	initSite(t, bat)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := bat.Index(ctx)
	assert(t, err != nil, "cancelled build returned index")
	_, err = bat.Index(context.Background())
	expect(t, err == nil, "build after cancel returned %v", err)
}

type cancelScreen struct{ cancel context.CancelFunc }

func (s cancelScreen) Render() render.HTML {
	s.cancel()
	time.Sleep(50 * time.Millisecond)
	return render.HTML(`<main><h1>Cancel</h1></main>`)
}

type ctxScreen string

func (s ctxScreen) Render() render.HTML { return render.HTML(s) }
func (s ctxScreen) RenderCtx(ctx context.Context) render.HTML {
	if ctx.Err() != nil {
		panic(ctx.Err())
	}
	return render.HTML(s)
}

func TestCancelledWalkKeepsNoIndex(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	bat, site := New(Config{}), coreapp.NewApp("sitesearch-cancel")
	site.Register("/", cancelScreen{cancel}, nil)
	site.Register("/docs/forms", ctxScreen(`<main><h1>Forms</h1><p>Build a form.</p></main>`), nil)
	app := framework.NewApp(framework.WithoutDefaultMiddleware()).Mount(uihost.New(site))
	noErr(t, app.Batteries.Register(bat))
	noErr(t, app.InitPlugins())
	_, _ = bat.Index(ctx)
	assert(t, urls(must(bat.Index(context.Background()))(t).Search("form", 5)) == "/docs/forms", "after cancel")
}

type interruptedPaths struct {
	htmlScreen
	cancel context.CancelFunc
}

func (*interruptedPaths) SetParams(map[string]string) {}
func (s *interruptedPaths) StaticPaths(ctx context.Context) []map[string]string {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
		<-ctx.Done()
		return nil
	}
	return []map[string]string{{"slug": "walrus"}}
}

func TestCancelledPathExpansionDoesNotCachePartialIndex(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	bat := New(Config{})
	app := newSite(t, bat)
	app.Mountables()[0].(*uihost.UIHost).App.Register("/catalog/:slug", &interruptedPaths{htmlScreen("<main><h1>Walrus</h1></main>"), cancel}, nil)
	noErr(t, app.InitPlugins())
	idx, err := bat.Index(ctx)
	expect(t, errors.Is(err, context.Canceled) && idx == nil, "cancelled Index: idx=%t err=%v", idx != nil, err)
	assert(t, urls(must(bat.Index(t.Context()))(t).Search("walrus", 5)) == "/catalog/walrus", "after cancel")
}

func TestTestHandlerWithSitesearchAndWellKnownRoutes(t *testing.T) {
	site := coreapp.NewApp("sitesearch-handler-test")
	site.Register("/", htmlScreen(`<main><h1>Home</h1><p>Welcome to the demo.</p></main>`), nil)
	site.Register("/docs/forms", htmlScreen(`<main><h1>Forms</h1><p>Validation rules live here.</p></main>`), nil)
	app := framework.NewApp(
		framework.WithoutDefaultMiddleware(),
		framework.WithConfig(framework.AppConfig{BaseURL: "https://example.com"}),
		framework.WithAPICatalog(framework.APICatalogEntry{Anchor: "/api/search", ServiceDesc: "/api/openapi.json", Status: "/healthz"}),
	).Mount(uihost.New(site))
	noErr(t, app.Batteries.Register(New(Config{Groups: []Group{{Prefix: "/docs/", Label: "Docs"}}})))
	h := framework.TestHandler(t, app)
	catalog := get(t, h, "/.well-known/api-catalog")
	assert(t, catalog.Code == http.StatusOK && strings.HasPrefix(catalog.Header().Get("Content-Type"), "application/linkset+json"), "api-catalog = %d", catalog.Code)
	assert(t, get(t, h, "/healthz").Code == http.StatusOK, "healthz")
	query := get(t, h, Root+"query?q=validation")
	assert(t, query.Code == http.StatusOK && strings.Contains(query.Body.String(), "/docs/forms"), "query = %d", query.Code)
}

func newGatedSite(t *testing.T) (*framework.App, *Battery) {
	t.Helper()
	altGate := func(msg string) coreapp.Policy {
		return coreapp.PolicyFunc(func(context.Context) coreapp.Decision {
			return decide.RenderAlt(func() component.Component { return htmlScreen(`<main><h1>Sign in</h1><p>` + msg + `</p></main>`) })
		})
	}
	site := coreapp.NewApp("sitesearch-gated-test")
	site.Register("/", htmlScreen(`<main><h1>Public Home</h1><p>Welcome gatekeeperpass public guide.</p></main>`), nil)
	site.RegisterScreen(coreapp.NewScreen("/admin/payroll", htmlScreen(`<main><h1>Payroll</h1><p>Secret salary.</p></main>`)).WithTitle("Admin Payroll").WithPolicy(altGate("Authenticate with gatekeeperpass to view.")), nil)
	grp := coreapp.NewScreenGroup("/internal", nil, altGate("Group gatekeeperpass prompt."))
	grp.Screen(coreapp.NewScreen("billing", htmlScreen(`<main><h1>Billing</h1><p>Secret invoices.</p></main>`)).WithTitle("Internal Billing"), nil)
	site.Router.ScreenGroup(grp)
	site.RegisterScreen(coreapp.NewScreen("/blocked", htmlScreen(`<main><h1>Blocked</h1><p>gatekeeperpass</p></main>`)).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Block(http.StatusForbidden) })), nil)
	site.RegisterScreen(coreapp.NewScreen("/redirected", htmlScreen(`<main><h1>Redirected</h1><p>gatekeeperpass</p></main>`)).WithPolicy(coreapp.PolicyFunc(func(context.Context) coreapp.Decision { return decide.Redirect("/login") })), nil)
	bat := New(Config{})
	site.Register("/search", Screen(bat), nil)
	app := framework.NewApp(framework.WithoutDefaultMiddleware()).Mount(uihost.New(site))
	noErr(t, app.Batteries.Register(bat))
	noErr(t, app.InitPlugins())
	return app, bat
}

func assertNoGatedStrings(t *testing.T, label, body string, gated []string) {
	t.Helper()
	for _, p := range gated {
		assert(t, !strings.Contains(body, p), "%s leaked gated route %q", label, p)
	}
}

func TestRenderAltGatedPageExcluded(t *testing.T) {
	app, bat := newGatedSite(t)
	gated := []string{"/admin/payroll", "/internal/billing", "/blocked", "/redirected"}
	idx := must(bat.Index(context.Background()))(t)
	hits := idx.Search("gatekeeperpass", 10)
	assert(t, len(hits) == 1 && hits[0].URL == "/", "hits = %q", urls(hits))
	for label, path := range map[string]string{"JSON query": Root + "query?q=gatekeeperpass", "HTML /search": "/search?q=gatekeeperpass"} {
		rec := get(t, app.Router(), path)
		assert(t, rec.Code == http.StatusOK, "%s = %d", label, rec.Code)
		assertNoGatedStrings(t, label, rec.Body.String(), gated)
	}
	var m manifest
	noErr(t, json.Unmarshal(get(t, app.Router(), Root+"manifest.json").Body.Bytes(), &m))
	for n := range idx.Len() {
		assertNoGatedStrings(t, "live "+pageFile(m, n), get(t, app.Router(), Root+pageFile(m, n)).Body.String(), gated)
	}
	dir := t.TempDir()
	noErr(t, app.ExportStatic(context.Background(), dir, ""))
	var em manifest
	noErr(t, json.Unmarshal(must(os.ReadFile(filepath.Join(dir, "__gofastr", "search", "manifest.json")))(t), &em))
	for n := 0; ; n++ {
		frag, err := os.ReadFile(filepath.Join(dir, "__gofastr", "search", pageFile(em, n)))
		if err != nil {
			break
		}
		assertNoGatedStrings(t, "export "+pageFile(em, n), string(frag), gated)
	}
}

type robotsScreen struct{ htmlScreen }

func (robotsScreen) ScreenRobots() string { return "noindex" }

func TestSitewideNoindexKeepsPages(t *testing.T) {
	site := coreapp.NewApp("sitesearch-robots")
	site.Register("/", htmlScreen(`<main><h1>Home</h1><p>Shared validation guide.</p></main>`), nil)
	site.Register("/docs/forms", htmlScreen(`<main><h1>Forms</h1><p>Validation renders beside each field.</p></main>`), nil)
	site.Register("/drafts", robotsScreen{htmlScreen(`<main><h1>Draft validation notes</h1></main>`)}, nil)
	app := framework.NewApp(framework.WithoutDefaultMiddleware()).Mount(uihost.New(site, uihost.WithRobotsMeta("noindex, nofollow")))
	noErr(t, app.Batteries.Register(New(Config{})))
	noErr(t, app.InitPlugins())
	rec := get(t, app.Router(), Root+"query?q=validation")
	var body struct{ Results []Result }
	assert(t, rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &body) == nil, "query = %d", rec.Code)
	got := make([]string, len(body.Results))
	for i, r := range body.Results {
		got[i] = r.URL
	}
	slices.Sort(got)
	assert(t, slices.Equal(got, []string{"/", "/docs/forms"}), "indexed %v", got)
}

func TestScreenRendersResults(t *testing.T) {
	app, _ := searchSite(t, 0)
	rec := get(t, app.Router(), "/search?q=valid")
	assert(t, rec.Code == http.StatusOK, "GET /search = %d", rec.Code)
	for _, want := range []string{`href="/docs/forms#validation"`, `1 result for “valid”`, `value="valid"`, `noindex`} {
		expect(t, strings.Contains(rec.Body.String(), want), "missing %q", want)
	}
}

func TestScreenSaysIndexUnavailable(t *testing.T) {
	bat := New(Config{Sources: []Source{func(context.Context) ([]Page, error) { return nil, fmt.Errorf("source down") }}})
	app := newSite(t, bat)
	app.Mountables()[0].(*uihost.UIHost).App.Register("/search", Screen(bat), nil)
	noErr(t, app.InitPlugins())
	body := get(t, app.Router(), "/search?q=walrus").Body.String()
	assert(t, strings.Contains(body, "search index unavailable") && !strings.Contains(body, "source down"), "body:\n%s", body)
}

func TestScreenDoesNotBlockItsBuild(t *testing.T) {
	_, bat := searchSite(t, 0)
	done := make(chan error, 1)
	go func() { _, err := bat.Index(context.Background()); done <- err }()
	select {
	case err := <-done:
		noErr(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("index build waited on itself")
	}
	for _, p := range must(bat.Index(context.Background()))(t).pages {
		expect(t, p.URL != "/search", "search page indexed itself")
	}
}

func TestScreenPages(t *testing.T) {
	app, _ := searchSite(t, 25)
	first, second := get(t, app.Router(), "/search?q=walrus").Body.String(), get(t, app.Router(), "/search?q=walrus&page=2").Body.String()
	assert(t, strings.Count(first, `class="fui-search-results__item"`) == 20 && strings.Count(second, `class="fui-search-results__item"`) == 5 &&
		strings.Contains(first, "25 results for “walrus”") && strings.Contains(first, "page=2"), "page 1/2 wrong")
	for p, want := range map[string]int{"0": 20, "-3": 20, "x": 20, "99999999999999999999": 20, "3": 0, "9223372036854775807": 0} {
		rec := get(t, app.Router(), "/search?q=walrus&page="+p)
		expect(t, rec.Code == 200 && strings.Count(rec.Body.String(), `class="fui-search-results__item"`) == want, "page=%s", p)
	}
}

func TestScreenDropsLongQuery(t *testing.T) {
	app, _ := searchSite(t, 0)
	b1 := get(t, app.Router(), "/search?q="+strings.Repeat("valid+", 60)).Body.String()
	assert(t, !strings.Contains(b1, `class="fui-search-results__item"`) && strings.Contains(b1, "query too long"), "overlong query")
	b2 := get(t, app.Router(), "/search?q=valid"+strings.Repeat("+", maxQueryBytes-5)).Body.String()
	assert(t, !strings.Contains(b2, "query too long") && strings.Contains(b2, `href="/docs/forms#validation"`), "256-byte query")
}

func TestScreenPathRefusesRelative(t *testing.T) {
	defer func() { expect(t, recover() != nil, "ScreenPath accepted relative path") }()
	ScreenPath("search")
}

func frCtx(key, text string) context.Context {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", key, i18n.Message{Text: text})
	return i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(cat, "en"))
}

func TestSearchTitleSpeaksLocale(t *testing.T) {
	s := &searchScreen{}
	expect(t, s.ScreenTitle(frCtx(i18nui.SearchLabel.Key(), "Recherche")) == "Recherche", "French title")
	expect(t, s.ScreenTitle(context.Background()) == "Search", "bare-ctx title")
}

func TestSearchFailureRegistersLocale(t *testing.T) {
	var phrases map[string]string
	noErr(t, json.Unmarshal(runtime.StringsJSON(frCtx(reasonIndexUnavailable.Key(), "Index indisponible")), &phrases))
	assert(t, phrases[reasonIndexUnavailable.Key()] == "Index indisponible", "phrase = %q", phrases[reasonIndexUnavailable.Key()])
}
