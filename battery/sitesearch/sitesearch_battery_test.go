//gofastr:test-reads framework/docs/content/

package sitesearch

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/app/decide"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	cuiruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/searchmode"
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
	for _, p := range must(bat.Index(context.Background()))(t).metas {
		expect(t, p.url != "/search", "search page indexed itself")
	}
}

func TestScreenPages(t *testing.T) {
	app, _ := searchSite(t, 25)
	first, second := get(t, app.Router(), "/search?q=walrus").Body.String(), get(t, app.Router(), "/search?q=walrus&page=2").Body.String()
	assert(t, strings.Count(first, `class="fui-search-results__item"`) == 20 && strings.Count(second, `class="fui-search-results__item"`) == 5 &&
		strings.Contains(first, "25 results for “walrus”") && strings.Contains(first, "page=2"), "page 1/2 wrong")
	for p, want := range map[string]int{"0": 20, "-3": 20, "x": 20, "99999999999999999999": 20, "3": 0, strconv.Itoa(math.MaxInt): 0} {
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
	noErr(t, json.Unmarshal(cuiruntime.StringsJSON(frCtx(reasonIndexUnavailable.Key(), "Index indisponible")), &phrases))
	assert(t, phrases[reasonIndexUnavailable.Key()] == "Index indisponible", "phrase = %q", phrases[reasonIndexUnavailable.Key()])
}

func noErr(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(testing.TB) T {
	return func(t testing.TB) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func assert(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func expect(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Errorf(format, args...)
	}
}

func extract(t *testing.T, url, doc string) Page {
	t.Helper()
	p, ok, err := Extract(url, strings.NewReader(doc))
	assert(t, err == nil && ok, "Extract(%s) = ok %v, err %v", url, ok, err)
	return p
}

const formsDoc = `<!doctype html><html><head><title>Forms · site</title></head><body>
<header><nav><a href="/">Home</a> Navigation chrome</nav></header>
<main>
  <nav aria-label="Docs">Sidebar links widget</nav>
  <article>
    <h1>Forms <a href="#forms" aria-hidden="true">#</a></h1>
    <p>Build a form from a <code>FormField</code> list.</p>
    <h2 id="validation">Validation</h2>
    <p>Errors render beside each field.</p>
    <div data-search-ignore><p>Live demo output ignoreme</p></div>
    <h3 id="server-errors">Server errors</h3>
    <p>The server returns a field map.</p>
    <dialog><h2>Confirm</h2><p>dialogtext</p></dialog>
    <div hidden>hiddentext</div>
  </article>
</main>
<footer>Footer colophon</footer>
</body></html>`

func corpus() []Page {
	return []Page{
		{URL: "/a", Title: "Tables", Sections: []Section{{Text: "Render rows. Palette mentioned once."}}},
		{URL: "/b", Title: "Command palette", Sections: []Section{{Text: "Open it with a shortcut."}}},
		{URL: "/c", Title: "Overlays", Sections: []Section{
			{Text: "Dialogs and sheets."},
			{ID: "palette", Heading: "Palette overlay", Text: "The overlay a palette opens, quokka."},
		}},
	}
}

func urls(rs []Result) string {
	u := make([]string, len(rs))
	for i, r := range rs {
		u[i] = r.URL
	}
	return strings.Join(u, " ")
}

func marked(segs []Segment) string {
	var b strings.Builder
	for _, s := range segs {
		if s.Hit {
			b.WriteString("[" + s.Text + "]")
		} else {
			b.WriteString(s.Text)
		}
	}
	return b.String()
}

func TestExtractSkipsChrome(t *testing.T) {
	p := extract(t, "/docs/forms", formsDoc)
	expect(t, p.Title == "Forms", "Title = %q", p.Title)
	want := []Section{
		{Text: "Build a form from a FormField list."},
		{ID: "validation", Heading: "Validation", Text: "Errors render beside each field."},
		{ID: "server-errors", Heading: "Server errors", Text: "The server returns a field map."},
	}
	assert(t, slices.Equal(p.Sections, want), "Sections = %+v, want %+v", p.Sections, want)
}

func TestExtractNoindex(t *testing.T) {
	_, ok, _ := Extract("/x", strings.NewReader(`<html><head><meta name="robots" content="NOINDEX, follow"></head><body><main><h1>X</h1></main></body></html>`))
	expect(t, !ok, "noindex page was indexed")
}

func TestExtractRobotsNoneDrops(t *testing.T) {
	for content, indexed := range map[string]bool{
		"none": false, "NONE": false, "nofollow, none": false, "noindex": false,
		"all": true, "nofollow": true, "max-snippet:-1": true, "index, nofollow": true,
	} {
		_, ok, _ := Extract("/x", strings.NewReader(`<html><head><meta name="robots" content="`+content+`"></head><body><main><h1>X</h1></main></body></html>`))
		expect(t, ok == indexed, "robots %q: indexed=%v want %v", content, ok, indexed)
	}
}

func TestExtractIgnoredNoindexKeepsPage(t *testing.T) {
	doc := `<html><body><main><h1>Robots</h1><pre data-search-ignore><meta name="robots" content="noindex"></pre></main></body></html>`
	for name, fn := range map[string]func(string, io.Reader) (Page, bool, error){"Extract": Extract, "hosted": extractHosted} {
		_, ok, _ := fn("/x", strings.NewReader(doc))
		expect(t, ok, "%s dropped page", name)
	}
}

func TestExtractSkipsHiddenMain(t *testing.T) {
	for _, hidden := range []string{
		`<div hidden><main>secretword</main></div>`, `<div data-search-ignore><main>secretword</main></div>`,
		`<section aria-hidden="true"><main>secretword</main></section>`, `<main hidden>secretword</main>`,
	} {
		p := extract(t, "/x", `<html><body>`+hidden+`<main>publicword</main></body></html>`)
		var text strings.Builder
		for _, s := range p.Sections {
			text.WriteString(s.Text + " ")
		}
		expect(t, !strings.Contains(text.String(), "secretword") && strings.Contains(text.String(), "publicword"), "%s: indexed %q", hidden, text.String())
	}
}

func TestExtractTitleFallback(t *testing.T) {
	expect(t, extract(t, "/x", `<html><head><title>Only title</title></head><body><main><p>body</p></main></body></html>`).Title == "Only title", "title fallback")
}

func TestExtractSeparatesBlocks(t *testing.T) {
	for _, tag := range []string{"address", "fieldset", "form", "legend", "caption", "hgroup", "main", "header", "menu"} {
		t.Run(tag, func(t *testing.T) {
			content := fmt.Sprintf("<%[1]s>support@example.com</%[1]s><%[1]s>sales@example.com</%[1]s>", tag)
			if tag == "caption" {
				content = "<table>" + content + "</table>"
			}
			page := extract(t, "/contacts", "<main>"+content+"</main>")
			assert(t, len(page.Sections) == 1 && page.Sections[0].Text == "support@example.com sales@example.com", "block = %+v", page.Sections)
			expect(t, len(Build([]Page{page}).Search("sales", 10)) == 1, "sales not found")
		})
	}
}

func TestExtractKeepsInlineWord(t *testing.T) {
	page := extract(t, "/inline", "<main>inter<span>oper</span><em>ability</em></main>")
	assert(t, len(page.Sections) == 1 && page.Sections[0].Text == "interoperability", "inline = %+v", page.Sections)
}

func TestIndexTermsSplitCamelCase(t *testing.T) {
	expect(t, strings.Join(indexTerms("CommandPalette"), ",") == "commandpalette,command,palette", "CommandPalette")
	expect(t, strings.Join(indexTerms("HTMLParser2"), ",") == "htmlparser2,html,parser", "HTMLParser2")
}

func TestSearchRanksTitleOverHeadingOverBody(t *testing.T) {
	expect(t, urls(Build(corpus()).Search("palette", 10)) == "/b /c /a", "palette ranking")
}

func TestSearchAndsTerms(t *testing.T) {
	idx := Build(corpus())
	expect(t, urls(idx.Search("palette overlay", 10)) == "/c", "palette overlay")
	expect(t, idx.Search("palette zebra", 10) == nil, "unmatched term")
}

func TestSearchPrefixesTerms(t *testing.T) {
	idx := Build(corpus())
	expect(t, urls(idx.Search("pal", 10)) == "/b /c /a", "pal")
	expect(t, idx.Search("p", 10) == nil, "one-rune query")
}

func TestSearchDeepLinksSections(t *testing.T) {
	idx := Build(corpus())
	rs := idx.Search("overlay", 10)
	assert(t, len(rs) == 1 && len(rs[0].Sections) == 1 && rs[0].Sections[0].ID == "palette", "overlay = %+v", rs)
	rs = idx.Search("quokka", 10)
	assert(t, len(rs) == 1 && len(rs[0].Sections) == 1 && rs[0].Excerpt == nil, "quokka = %+v", rs)
}

func TestExcerptMarksHits(t *testing.T) {
	got := marked(excerpt(strings.TrimSpace(strings.Repeat("lead word ", 10)+"the palette opens "+strings.Repeat("tail word ", 30)), []string{"pal"}))
	expect(t, strings.HasPrefix(got, "…") && strings.HasSuffix(got, "…") && strings.Contains(got, "the [palette] opens") &&
		!strings.Contains(got, "…ead") && !strings.Contains(got, "wor…"), "excerpt = %q", got)
}

func TestSearchMatchesSingularOfPlural(t *testing.T) {
	idx := Build([]Page{{URL: "/form", Title: "Form module", Sections: []Section{{}}}, {URL: "/class", Title: "Class names", Sections: []Section{{}}}})
	expect(t, urls(idx.Search("forms", 5)) == "/form", "forms")
	expect(t, idx.Search("classs", 5) == nil, "double-s")
}

func TestSearchLinksOnlyHeadingsWithIDs(t *testing.T) {
	rs := Build([]Page{{URL: "/p", Title: "Page", Sections: []Section{{}, {Heading: "Unlinked zebra"}, {ID: "linked", Heading: "Linked zebra"}}}}).Search("zebra", 5)
	expect(t, len(rs) == 1 && len(rs[0].Sections) == 1 && rs[0].Sections[0].ID == "linked", "zebra = %+v", rs)
}

func TestBuildDropsDuplicatePages(t *testing.T) {
	same := []Section{{Text: "identical text"}}
	expect(t, Build([]Page{{URL: "/a", Title: "Twin", Sections: same}, {URL: "/b", Title: "Twin", Sections: same}, {URL: "/a", Title: "Other", Sections: []Section{{Text: "other"}}}}).Len() == 1, "dup pages")
}

func TestSearchTitleNamesTheAnswer(t *testing.T) {
	many := strings.Repeat("Every table has rows. ", 5)
	idx := Build([]Page{
		{URL: "/migrations", Title: "Migrations", Sections: []Section{{Text: many}, {ID: "t", Heading: "Table changes", Text: many}}},
		{URL: "/toc", Title: "TableOfContents", Sections: []Section{{Text: "A table of contents. " + many}}},
		{URL: "/datatable", Title: "DataTable", Sections: []Section{{Text: "Rows and columns."}}},
	})
	expect(t, urls(idx.Search("table", 3)) == "/datatable /toc /migrations", "table")
	expect(t, urls(idx.Search("data table", 3)) == "/datatable", "data table")
}

func TestSearchTitlePrefixEarnsLess(t *testing.T) {
	idx := Build([]Page{{URL: "/builder", Title: "formbuilder", Sections: []Section{{}}}, {URL: "/form", Title: "Form module", Sections: []Section{{}}}})
	expect(t, urls(idx.Search("form", 2)) == "/form /builder", "form")
}

func TestExcerptOpensOnWholeWord(t *testing.T) {
	got := marked(excerpt("Install github.com/DonaldMurillo/gofastr-plugins/formbuilder today. "+strings.Repeat("Filler words here. ", 10)+"A form collects fields.", []string{"form"}))
	expect(t, strings.HasPrefix(got, "…") && !strings.Contains(got, "ithub") && strings.Contains(got, "A [form] collects"), "excerpt = %q", got)
	got2 := marked(excerpt(strings.Repeat("lead ", 12)+"https://example.com/really/long/path/to/formbuilder now", []string{"formbuilder"}))
	expect(t, strings.HasPrefix(got2, "…[formbuilder]"), "excerpt2 = %q", got2)
}

func TestExcerptMarksSingularOfPlural(t *testing.T) {
	expect(t, marked(excerpt("Build a form.", []string{"forms"})) == "Build a [form].", "plural excerpt")
}

func TestSearchMatchesGerund(t *testing.T) {
	idx := Build([]Page{
		{URL: "/picker", Title: "ThemePicker", Sections: []Section{{Text: "Pick a theme. theme theme."}}},
		{URL: "/theming", Title: "Theming", Sections: []Section{{Text: "Tokens drive caching and colors."}}},
	})
	expect(t, urls(idx.Search("theme", 2)) == "/theming /picker", "theme")
	expect(t, urls(idx.Search("cache", 2)) == "/theming", "cache")
	expect(t, marked(excerpt("Tokens drive caching.", []string{"cache"})) == "Tokens drive [caching].", "caching excerpt")
}

func TestSearchCamelTitleNamedWhole(t *testing.T) {
	res := Build([]Page{{URL: "/plural", Title: "Datatables", Sections: []Section{{}}}, {URL: "/datatable", Title: "DataTable", Sections: []Section{{}}}}).Search("datatable", 2)
	assert(t, urls(res) == "/datatable /plural" && res[0].Score >= titleBonus, "datatable: %s %d", urls(res), res[0].Score)
}

func TestSearchTitleWordRepeatsOnce(t *testing.T) {
	res := Build([]Page{{URL: "/form", Title: "Form, form", Sections: []Section{{}}}}).Search("form", 1)
	expect(t, len(res) == 1 && res[0].Score >= titleBonus, "form: %+v", res)
}

func TestSearchTitleTermTakesWidestSpan(t *testing.T) {
	res := Build([]Page{{URL: "/t", Title: "DataTable MyDatatable", Sections: []Section{{}}}}).Search("datatable", 1)
	expect(t, len(res) == 1 && res[0].Score >= titleBonus/2, "datatable: %+v", res)
}

func TestSearchTermsShareTitleWordOnce(t *testing.T) {
	idx := Build([]Page{{URL: "/formatter", Title: "Formatter", Sections: []Section{{}}}, {URL: "/options", Title: "Form Format Options", Sections: []Section{{}}}})
	expect(t, urls(idx.Search("form format", 2)) == "/options /formatter", "form format")
}

func TestExcerptAnchorIgnoresTermOrder(t *testing.T) {
	text := "formbuilder " + strings.Repeat("filler ", 40) + "forms."
	for _, terms := range [][]string{{"form", "forms"}, {"forms", "form"}} {
		expect(t, strings.Contains(marked(excerpt(text, terms)), "[forms]"), "terms %q", terms)
	}
}

func assertSearchPageWindow(t *testing.T, idx *Index, all []Result, offset, limit, want int) {
	t.Helper()
	got, total := idx.SearchPage("walrus", offset, limit)
	if total != len(all) || len(got) != want {
		t.Errorf("offset %d limit %d: %d of %d, want %d of %d", offset, limit, len(got), total, want, len(all))
		return
	}
	for i, r := range got {
		expect(t, r.URL == all[max(offset, 0)+i].URL, "offset %d[%d] = %s", offset, i, r.URL)
	}
}

func TestSearchPageOffsetsAndCounts(t *testing.T) {
	pages := make([]Page, 7)
	for i := range pages {
		pages[i] = Page{URL: "/p/" + string(rune('a'+i)), Title: "Walrus " + string(rune('a'+i)), Sections: []Section{{Text: strings.Repeat("walrus ", i+1)}}}
	}
	idx := Build(pages)
	all := idx.Search("walrus", 10)
	assert(t, len(all) == 7, "want 7 results")
	for _, c := range []struct{ offset, limit, want int }{{0, 3, 3}, {3, 3, 3}, {6, 3, 1}, {7, 3, 0}, {100, 3, 0}, {-2, 3, 3}, {2, math.MaxInt, 5}} {
		assertSearchPageWindow(t, idx, all, c.offset, c.limit, c.want)
	}
	_, total := idx.SearchPage("zzz", 0, 3)
	expect(t, total == 0, "no match counted %d", total)
}

func TestCappedTextEndsOnWord(t *testing.T) {
	kept := Build([]Page{{URL: "/w", Title: "W", Sections: []Section{{Text: strings.Repeat("walrus ", 400)}}}}).page(0).Sections[0].Text
	expect(t, strings.HasSuffix(kept, "walrus…") && utf8.RuneCountInString(kept) <= excerptRunes, "kept len=%d", utf8.RuneCountInString(kept))
	expect(t, capRunes("short text", 20) == "short text" && capRunes(strings.Repeat("x", 30), 20) == strings.Repeat("x", 19)+"…", "capRunes")
}

func TestBuildDropsOffSiteURLs(t *testing.T) {
	var pages []Page
	for _, u := range []string{"javascript:alert(1)", "//evil.example/x", "https://evil.example/x", `/\evil.example`, "docs/forms", "/\t/evil.example", "/\n/evil.example", "/\r/evil.example", "/x\x00", "/x\x7f", "/ok"} {
		pages = append(pages, Page{URL: u, Title: "Walrus " + u, Sections: []Section{{Text: "walrus " + u}}})
	}
	idx := Build(pages)
	rs := idx.Search("walrus", 10)
	assert(t, idx.Len() == 1 && len(rs) == 1 && rs[0].URL == "/ok", "len=%d results=%+v", idx.Len(), rs)
}

func TestBuildIndexesTitleOnlyPage(t *testing.T) {
	rs := Build([]Page{{URL: "/a", Title: "Zanzibar"}}).Search("zanzibar", 10)
	assert(t, len(rs) == 1 && rs[0].URL == "/a", "results = %+v", rs)
}

func TestEmptyStaticIndexWritesArrayOfKeys(t *testing.T) {
	files := must(Build(nil).Files())(t)
	assert(t, bytes.Contains(files["manifest.json"], []byte(`"keys":[]`)), "manifest = %s", files["manifest.json"])
}

func TestOneIdentifierContributesEachTermOnce(t *testing.T) {
	scores := map[string]int{}
	addField(scores, "TreeTree", weightBody)
	assert(t, scores["tree"] == weightBody, "score = %d", scores["tree"])
}

func TestMixedCapitalizationTitleRetainsCamelPart(t *testing.T) {
	spans, _ := titleSlots("Formfield FormField")
	assert(t, spans["field"] != ([2]int{}), "title slots = %v", spans)
}

func TestZeroLimitSearchPageReportsTotal(t *testing.T) {
	page, total := Build([]Page{{URL: "/walrus", Title: "Walrus"}}).SearchPage("walrus", 0, 0)
	assert(t, len(page) == 0 && total == 1, "%d of %d", len(page), total)
}

func TestHeadingLineBreakSeparatesWords(t *testing.T) {
	assert(t, extract(t, "/palette", "<main><h1>Command<br>Palette</h1></main>").Title == "Command Palette", "br title")
}

func TestExtractTemplateDoesNotSetPageRobotsPolicy(t *testing.T) {
	_, ok, err := Extract("/docs", strings.NewReader(`<template><meta name="robots" content="noindex"></template><main><h1>Docs</h1></main>`))
	assert(t, err == nil && ok, "Extract ok=%t err=%v", ok, err)
}

func TestBuildDeduplicatesImplicitEmptyLead(t *testing.T) {
	assert(t, Build([]Page{{URL: "/one", Title: "Title"}, {URL: "/two", Title: "Title", Sections: []Section{{}}}}).Len() == 1, "want len 1")
}

func TestRepeatedBodyTermIsCapped(t *testing.T) {
	idx := Build([]Page{
		{URL: "/a", Title: "Alpha", Sections: []Section{{Text: strings.Repeat("cache ", 10)}}},
		{URL: "/h", Title: "Hotel", Sections: []Section{{}, {ID: "c", Heading: "cache", Text: "x"}}},
	})
	assert(t, urls(idx.Search("cache", 10)) == "/h /a", "cache ranking")
}

func loadDocsVocab(tb testing.TB) ([]string, []int, int) {
	tb.Helper()
	paths := must(filepath.Glob("../../framework/docs/content/*.md"))(tb)
	assert(tb, len(paths) > 0, "no docs corpus")
	freq := map[string]int{}
	for _, p := range paths {
		for _, w := range strings.FieldsFunc(strings.ToLower(string(must(os.ReadFile(p))(tb))), func(r rune) bool { return r < 'a' || r > 'z' }) {
			if len(w) >= minTermRunes {
				freq[w]++
			}
		}
	}
	vocab := slices.Sorted(maps.Keys(freq))
	slices.SortStableFunc(vocab, func(a, b string) int { return freq[b] - freq[a] })
	cum, total := make([]int, len(vocab)), 0
	for i, w := range vocab {
		total += freq[w]
		cum[i] = total
	}
	return vocab, cum, total
}

func bigCorpus(tb testing.TB, n int) []Page {
	tb.Helper()
	vocab, cum, total := loadDocsVocab(tb)
	rng := rand.New(rand.NewPCG(1, 2))
	words := func(k int) string {
		out := make([]string, k)
		for i := range out {
			idx, _ := slices.BinarySearch(cum, 1+rng.IntN(total))
			out[i] = vocab[idx]
		}
		return strings.Join(out, " ")
	}
	pages := make([]Page, n)
	for i := range pages {
		a, b := vocab[50+rng.IntN(3000)], vocab[50+rng.IntN(3000)]
		secs := make([]Section, 6)
		for j := range secs {
			secs[j] = Section{Text: words(130)}
			if j > 0 {
				secs[j].ID, secs[j].Heading = fmt.Sprintf("s%d", j), words(3)
			}
		}
		pages[i] = Page{URL: fmt.Sprintf("/p/%d", i), Title: strings.ToUpper(a[:1]) + a[1:] + strings.ToUpper(b[:1]) + b[1:], Sections: secs}
	}
	return pages
}

func gzLen(b []byte) int {
	var buf bytes.Buffer
	w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Len()
}

func gzSizes(files map[string][]byte) map[string]int {
	names := slices.Collect(maps.Keys(files))
	sizes := make([]int, len(names))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := int(next.Add(1) - 1); i < len(names); i = int(next.Add(1) - 1) {
				sizes[i] = gzLen(files[names[i]])
			}
		})
	}
	wg.Wait()
	out := make(map[string]int, len(names))
	for i, n := range names {
		out[n] = sizes[i]
	}
	return out
}

func fetched(t *testing.T, idx *Index, files map[string][]byte, q string) []string {
	t.Helper()
	var m manifest
	noErr(t, json.Unmarshal(files["manifest.json"], &m))
	out := []string{"manifest.json"}
	for _, term := range queryTerms(q) {
		out = append(out, shardsFor(m, term)...)
	}
	pageOf := make(map[string]int, len(idx.metas))
	for i, p := range idx.metas {
		pageOf[p.url] = i
	}
	for _, r := range idx.Search(q, defaultLimit) {
		out = append(out, pageFile(m, pageOf[r.URL]))
	}
	seen, uniq := map[string]bool{}, []string{}
	for _, f := range out {
		if !seen[f] {
			seen[f] = true
			uniq = append(uniq, f)
		}
	}
	return uniq
}

func maxShardGz(gz map[string]int) (int, string) {
	biggest, name := 0, ""
	for f, n := range gz {
		if strings.HasPrefix(f, "t-") && n > biggest {
			biggest, name = n, f
		}
	}
	return biggest, name
}

func TestExportStaysSmall(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 10,000-page index")
	}
	idx := Build(bigCorpus(t, 10000))
	files := must(idx.Files())(t)
	const manifestBudget, shardBudget, queryBudget = 30 << 10, 50 << 10, 150 << 10
	gz := gzSizes(files)
	expect(t, gz["manifest.json"] <= manifestBudget, "manifest: %d B gz", gz["manifest.json"])
	biggest, name := maxShardGz(gz)
	t.Logf("%d files; largest shard %s %d B gz; manifest %d B gz", len(files), name, biggest, gz["manifest.json"])
	expect(t, biggest <= shardBudget, "largest shard %s: %d B gz", name, biggest)
	for _, q := range []string{"form", "pro", "con", "re", "co", "st", "pa", "valid", "migration", "the", "session token"} {
		total := 0
		for _, f := range fetched(t, idx, files, q) {
			total += gz[f]
		}
		t.Logf("%q downloads %d B gz", q, total)
		expect(t, total <= queryBudget, "%q downloads %d B gz", q, total)
	}
}

func BenchmarkBuild(b *testing.B) {
	pages := bigCorpus(b, 10000)
	b.ResetTimer()
	for b.Loop() {
		Build(pages)
	}
}

func BenchmarkSearch(b *testing.B) {
	idx := Build(bigCorpus(b, 10000))
	for _, q := range []string{"co", "pro", "form", "session token"} {
		b.Run(q, func(b *testing.B) {
			for b.Loop() {
				idx.Search(q, defaultLimit)
			}
		})
	}
}

func shardsFor(m manifest, term string) []string {
	from := term
	if st := stem(term); st != "" {
		from = st
	}
	var out []string
	for _, k := range m.Keys {
		if strings.HasPrefix(from, k) || prefixes(term) && strings.HasPrefix(k, from) {
			out = append(out, "t-"+hex.EncodeToString([]byte(k))+"-"+m.Hash+".json")
		}
	}
	if g := gerund(term); g != "" {
		for _, k := range m.Keys {
			if strings.HasPrefix(g, k) && !strings.HasPrefix(from, k) && !strings.HasPrefix(k, from) {
				out = append(out, "t-"+hex.EncodeToString([]byte(k))+"-"+m.Hash+".json")
			}
		}
	}
	return out
}

func pageFile(m manifest, page int) string { return "p" + strconv.Itoa(page) + "-" + m.Hash + ".json" }

type feed struct {
	word                   atomic.Value
	calls                  atomic.Int32
	hold, entered          chan struct{}
	enterOnce, releaseOnce sync.Once
	fail                   atomic.Bool
}

func (f *feed) release() {
	if f.hold != nil {
		f.releaseOnce.Do(func() { close(f.hold) })
	}
}

func newFeed(word string, blocking bool) *feed {
	f := &feed{}
	f.word.Store(word)
	if blocking {
		f.hold, f.entered = make(chan struct{}), make(chan struct{})
	}
	return f
}

func (f *feed) source(ctx context.Context) ([]Page, error) {
	if f.calls.Add(1) > 1 {
		if f.entered != nil {
			f.enterOnce.Do(func() { close(f.entered) })
		}
		if f.hold != nil {
			select {
			case <-f.hold:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if f.fail.Load() {
			return nil, errors.New("feed down")
		}
	}
	return []Page{{URL: "/feed", Title: "Feed", Sections: []Section{{Text: f.word.Load().(string)}}}}, nil
}

func staleSite(t *testing.T, f *feed, maxAge time.Duration) *Battery {
	t.Helper()
	t.Cleanup(f.release)
	bat := New(Config{MaxAge: maxAge, Sources: []Source{f.source}})
	initSite(t, bat)
	_ = must(bat.Index(context.Background()))(t)
	return bat
}

func age(b *Battery) { b.mu.Lock(); b.builtAt = b.builtAt.Add(-24 * time.Hour); b.mu.Unlock() }

func settle(t *testing.T, b *Battery) {
	t.Helper()
	b.life.Lock()
	done := b.rebuilt
	b.life.Unlock()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("background rebuild never finished")
	}
}

func finds(t *testing.T, b *Battery, word string) bool {
	t.Helper()
	return len(must(b.Index(context.Background()))(t).Search(word, 5)) > 0
}

func findsSoon(t *testing.T, b *Battery, word, timeoutMsg string) bool {
	t.Helper()
	answered := make(chan bool, 1)
	go func() { answered <- finds(t, b, word) }()
	select {
	case ok := <-answered:
		return ok
	case <-time.After(2 * time.Second):
		t.Fatal(timeoutMsg)
		return false
	}
}

func TestStaleQueryServesOldIndex(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, time.Minute)
	f.word.Store("narwhal")
	age(bat)
	expect(t, findsSoon(t, bat, "walrus", "stale query waited for rebuild"), "stale query lost old index")
	select {
	case <-f.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("stale query started no rebuild")
	}
	f.release()
	settle(t, bat)
	expect(t, finds(t, bat, "narwhal"), "rebuilt index lacks new content")
}

func TestFreshIndexDoesNotRebuild(t *testing.T) {
	for _, maxAge := range []time.Duration{0, time.Hour} {
		f := newFeed("walrus", false)
		bat := staleSite(t, f, maxAge)
		if maxAge == 0 {
			age(bat)
		}
		finds(t, bat, "walrus")
		settle(t, bat)
		expect(t, f.calls.Load() == 1, "MaxAge %v: %d builds", maxAge, f.calls.Load())
	}
}

func TestStaleQueriesStartOneBuild(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, time.Minute)
	age(bat)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { finds(t, bat, "walrus") })
	}
	wg.Wait()
	<-f.entered
	f.release()
	settle(t, bat)
	expect(t, f.calls.Load() == 2, "8 stale queries ran %d builds", f.calls.Load())
}

func TestFailedRebuildKeepsOldIndex(t *testing.T) {
	f := newFeed("walrus", false)
	bat := staleSite(t, f, time.Minute)
	f.fail.Store(true)
	age(bat)
	finds(t, bat, "walrus")
	settle(t, bat)
	expect(t, finds(t, bat, "walrus"), "failed rebuild dropped old index")
	settle(t, bat)
	expect(t, f.calls.Load() == 2, "%d builds, want 2", f.calls.Load())
}

func TestRefreshDoesNotBlockQueries(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, 0)
	f.word.Store("narwhal")
	refreshed := make(chan error, 1)
	go func() { refreshed <- bat.Refresh(context.Background()) }()
	<-f.entered
	expect(t, findsSoon(t, bat, "walrus", "query waited for Refresh"), "query during Refresh lost old index")
	f.release()
	noErr(t, <-refreshed)
	expect(t, finds(t, bat, "narwhal"), "Refresh did not swap in new index")
}

func TestStopEndsRebuild(t *testing.T) {
	f := newFeed("walrus", true)
	bat := staleSite(t, f, time.Minute)
	age(bat)
	finds(t, bat, "walrus")
	<-f.entered
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	noErr(t, bat.OnStop(ctx))
	bat.life.Lock()
	before := bat.rebuilt
	bat.life.Unlock()
	finds(t, bat, "walrus")
	bat.life.Lock()
	after := bat.rebuilt
	bat.life.Unlock()
	expect(t, after == before, "stale query after OnStop started rebuild")
}

func TestNegativeMaxAgePanics(t *testing.T) {
	defer func() { expect(t, recover() != nil, "New accepted negative MaxAge") }()
	New(Config{MaxAge: -time.Second})
}

func panickySite(t *testing.T, good int32) (*Battery, *atomic.Int32) {
	t.Helper()
	calls := &atomic.Int32{}
	bat := New(Config{MaxAge: time.Minute, Sources: []Source{func(context.Context) ([]Page, error) {
		if calls.Add(1) > good {
			panic("feed blew up")
		}
		return []Page{{URL: "/feed", Title: "Feed", Sections: []Section{{Text: "walrus"}}}}, nil
	}}})
	initSite(t, bat)
	return bat, calls
}

func caught(build func(context.Context) error) (panicked any, err error) {
	defer func() { panicked = recover() }()
	return nil, build(context.Background())
}

func TestPanickedBuildWaitsToRetry(t *testing.T) {
	bat, calls := panickySite(t, 0)
	query := func(ctx context.Context) error { _, err := bat.Index(ctx); return err }
	p, _ := caught(query)
	assert(t, p != nil, "panic did not propagate")
	for range 2 {
		p, err := caught(query)
		expect(t, p == nil && err != nil, "after panic: p=%v err=%v", p, err)
	}
	expect(t, calls.Load() == 1, "calls = %d", calls.Load())
}

func TestPanickedRebuildWaitsToRetry(t *testing.T) {
	for name, fail := range map[string]func(*testing.T, *Battery){
		"rebuild": func(t *testing.T, bat *Battery) { age(bat); finds(t, bat, "walrus"); settle(t, bat) },
		"refresh": func(t *testing.T, bat *Battery) {
			p, _ := caught(bat.Refresh)
			assert(t, p != nil, "panic did not reach Refresh caller")
			age(bat)
		},
	} {
		t.Run(name, func(t *testing.T) {
			bat, calls := panickySite(t, 1)
			finds(t, bat, "walrus")
			fail(t, bat)
			expect(t, finds(t, bat, "walrus"), "panicked build dropped old index")
			settle(t, bat)
			expect(t, calls.Load() == 2, "calls = %d", calls.Load())
		})
	}
}

func TestExtractFollowsLeftOutTags(t *testing.T) {
	for name, tc := range map[string]struct{ page, want string }{
		"hidden item":         {"<main><ul><li hidden>a<li>b</ul>c</main>", "b c"},
		"hidden paragraph":    {"<main><p hidden>a<p>b</p>c</main>", "b c"},
		"paragraph then div":  {"<main><p hidden>a<div>b</div>c</main>", "b c"},
		"hidden row":          {"<main><table><tr hidden><td>a<tr><td>b</table>c</main>", "b c"},
		"head without an end": {"<head><title>T</title><p>b</p>c", "b c"},
	} {
		t.Run(name, func(t *testing.T) {
			page := extract(t, "/left-out", tc.page)
			if len(page.Sections) != 1 || page.Sections[0].Text != tc.want {
				t.Errorf("extracted %+v, want the text %q", page.Sections, tc.want)
			}
		})
	}
}

func TestSiteNoindexKeepsAPageWithoutHeadTags(t *testing.T) {
	const page = `<!doctype html><title>T</title><meta name="robots" content="noindex"><p>b</p>`
	if _, ok, err := extractHosted("/p", strings.NewReader(page)); err != nil || !ok {
		t.Errorf("indexed = %v, %v; the site-wide robots tag dropped the page", ok, err)
	}
}

func TestSearchIndexesNonASCIIWords(t *testing.T) {
	idx := Build([]Page{
		{URL: "/menu", Title: "Menü", Sections: []Section{{Text: "Zoë serves café crème — naïve, über-fresh «señor» 東京 ÉcoleNormale."}}},
		{URL: "/plain", Title: "Plain", Sections: []Section{{Text: "Nothing accented here."}}},
	})
	for _, q := range []string{"café", "CAFÉ", "über", "zoë", "señor", "menü", "crème", "東京", "naï", "école", "normale", "fresh"} {
		expect(t, urls(idx.Search(q, 5)) == "/menu", "%q found %q", q, urls(idx.Search(q, 5)))
	}
	expect(t, idx.Search("cafe", 5) == nil && idx.Search("«»", 5) == nil, "an unaccented or punctuation-only query matched")
	expect(t, strings.Join(indexTerms("ÉcoleNormale"), ",") == "écolenormale,école,normale", "ÉcoleNormale = %v", indexTerms("ÉcoleNormale"))
}

func TestScreenPathIndexingAndClamp(t *testing.T) {
	expect(t, Screen(nil).path == "/search" && Screen(nil, ScreenPath("/find")).path == "/find", "ScreenPath does not replace the default path")
	func() {
		defer func() { expect(t, recover() != nil, "ScreenPath accepted a scheme-relative path") }()
		ScreenPath("//evil.example/search")
	}()
	expect(t, !Indexing(context.Background()) && Indexing(searchmode.WithContentOnly(context.Background())), "Indexing does not follow the crawl context")
	for in, want := range map[int]uint16{-1: 0, 0: 0, 7: 7, 65535: 65535, 65536: 65535, 1 << 30: 65535} {
		expect(t, clampUint16(in) == want, "clampUint16(%d) = %d", in, clampUint16(in))
	}
}
