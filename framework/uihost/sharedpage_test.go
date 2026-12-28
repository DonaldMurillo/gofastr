package uihost

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	fdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type sharedProbe struct {
	load   func(ctx context.Context) error
	render func() render.HTML
	seen   string
	host   string
	ctx    context.Context
	child  component.Component // rendered in a boundary that contains its panic
}

type panics struct{}

func (panics) Render() render.HTML { panic("boom") }

func (p *sharedProbe) Load(ctx context.Context) error {
	r := app.RequestFromContext(ctx)
	user, ok := handler.GetUser(ctx)
	if !ok {
		user = "nobody"
	}
	p.seen = fmt.Sprintf("user=%v cookies=%d q=%s locale=%s", user, len(r.Cookies()), r.URL.RawQuery, i18n.FromContext(ctx).Tag)
	p.host, p.ctx = r.Host, ctx
	if p.load != nil {
		return p.load(ctx)
	}
	return nil
}

func (p *sharedProbe) Render() render.HTML {
	if p.child != nil {
		html, _ := component.SafeRenderCtx(p.ctx, p.child)
		return html
	}
	if p.render != nil {
		return p.render()
	}
	return render.HTML("<main>" + p.seen + " host=" + p.host + "</main>")
}

func sharedHost(t *testing.T, probe *sharedProbe, page app.SharedPage, opts ...Option) (*UIHost, http.Handler) {
	t.Helper()
	a := app.NewApp("shared")
	a.Register("/p", probe, nil, app.Shared(page))
	ds := New(a, opts...)
	r := router.New()
	ds.Mount(r)
	return ds, r
}

func visit(h http.Handler, target string, edit ...func(*http.Request) *http.Request) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, target, nil)
	for _, e := range edit {
		r = e(r)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func asUser(name string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		r.AddCookie(&http.Cookie{Name: "auth", Value: name})
		return r.WithContext(handler.SetUser(r.Context(), name))
	}
}

func inLocale(tag string) func(*http.Request) *http.Request {
	return func(r *http.Request) *http.Request {
		return r.WithContext(i18n.WithContext(r.Context(), i18n.Locale{Tag: tag}))
	}
}

func isShared(rec *httptest.ResponseRecorder) bool {
	return rec.Code == 200 && rec.Header().Get("ETag") != "" && strings.Contains(rec.Body.String(), "data-cui-visitor=")
}

func TestSharedRenderSeesNoVisitor(t *testing.T) {
	_, h := sharedHost(t, &sharedProbe{}, app.SharedPage{Query: []string{"page"}}, WithPublicLLMMD(), WithMarkdownNegotiation())
	const want = "user=nobody cookies=0 q=page=2 locale=en"
	for name, to := range map[string][3]string{
		"document":   {"/p?utm=x&page=2", "X-None", "1"},
		"navigation": {"/p?utm=x&page=2", "X-Gofastr-Navigate", "1"},
		"markdown":   {"/p?utm=x&page=2", "Accept", "text/markdown"},
		"llm.md":     {"/p/llm.md?utm=x&page=2", "X-None", "1"},
	} {
		rec := visit(h, to[0], asUser("ana"), inLocale("en"), func(r *http.Request) *http.Request {
			r.Header.Set(to[1], to[2])
			return r
		})
		body := rec.Body.String()
		if rec.Code != 200 || !strings.Contains(body, want) {
			t.Errorf("%s: %d, want %q in\n%s", name, rec.Code, want, body)
		}
		if to[2] == "text/markdown" && !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/markdown") {
			t.Errorf("markdown came as %s", rec.Header().Get("Content-Type"))
		}
		if name != "document" && !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Errorf("%s has Cache-Control %q", name, rec.Header().Get("Cache-Control"))
		}
	}
}

func TestSharedCopiesAreKeptApart(t *testing.T) {
	_, h := sharedHost(t, &sharedProbe{}, app.SharedPage{Query: []string{"page"}})
	visit(h, "/p?page=1", inLocale("en"))
	for want, rec := range map[string]*httptest.ResponseRecorder{
		"q=page=2 locale=en": visit(h, "/p?page=2", inLocale("en")),
		"q=page=1 locale=de": visit(h, "/p?page=1", inLocale("de")),
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("no %q in the page", want)
		}
	}
	evil := func(r *http.Request) *http.Request { r.Host = "evil.example"; return r }
	if other := visit(h, "/p?page=3", evil, inLocale("en")); !isShared(other) || !strings.Contains(other.Body.String(), "host=evil.example") {
		t.Error("the page for another Host was not shared")
	}
	if own := visit(h, "/p?page=3", inLocale("en")); !strings.Contains(own.Body.String(), "host=example.com") {
		t.Error("the copy made for another Host was answered")
	}
}

// notShared visits probe's shared screen twice and wants a page per visitor, with one warning that
// holds warns.
func notShared(t *testing.T, probe *sharedProbe, edit func(*http.Request) *http.Request, warns string) {
	t.Helper()
	log := captureLog(t)
	_, h := sharedHost(t, probe, app.SharedPage{Entities: []string{"posts"}})
	if edit == nil {
		edit = func(r *http.Request) *http.Request { return r }
	}
	for range 2 {
		if rec := visit(h, "/p", edit); isShared(rec) || rec.Header().Get("ETag") != "" {
			t.Error("the page was shared")
		}
	}
	if warns != "" && strings.Count(log.String(), warns) != 1 {
		t.Errorf("want one warning with %q in:\n%s", warns, log)
	}
}

// Whoever comes first writes the request line, so nothing on it may reach the copy that the key
// does not hold.
func TestSharedCopyIsNotPoisonedByTheFirstRequest(t *testing.T) {
	url := func(ctx context.Context) string { return app.RequestFromContext(ctx).URL.String() }
	for _, first := range []string{"ftp://example.com/p", "http://ana:pw@example.com/p", "/p?", "/p?x=1", "//example.com/p"} {
		var seen []string
		probe := &sharedProbe{load: func(ctx context.Context) error { seen = append(seen, url(ctx)); return nil }}
		_, h := sharedHost(t, probe, app.SharedPage{})
		rec := visit(h, first)
		if rec.Code == 200 && (len(seen) != 1 || seen[0] != "/p") {
			t.Errorf("%s: the shared render sees the address %q", first, seen)
		}
	}
}

func TestMountRefusesASharedScreenWithAPolicy(t *testing.T) {
	a := app.NewApp("x")
	a.Register("/p", &sharedProbe{}, nil, app.Shared(app.SharedPage{}))
	scr, _ := a.Router.ScreenByPattern("/p")
	scr.WithPolicy(app.PolicyFunc(func(context.Context) app.Decision { return app.Decision{Kind: app.DecisionAllow} }))
	defer func() {
		if recover() == nil {
			t.Error("Mount took a shared screen that has a policy")
		}
	}()
	New(a).Mount(router.New())
}

func TestSharedScreenFallsBackToAPagePerVisitor(t *testing.T) {
	html := func(s string) *sharedProbe {
		return &sharedProbe{render: func() render.HTML { return render.HTML(s) }}
	}
	cases := []struct {
		name  string
		probe *sharedProbe
		edit  func(*http.Request) *http.Request
		warns string
	}{
		{"live data", html(`<p data-cui-live="x">1</p>`), nil, "live data"},
		{"a fresh form value", html(`<input data-hui-carry="new">`), nil, "form value"},
		{"an unlisted tag", &sharedProbe{load: func(ctx context.Context) error { app.TagPage(ctx, "authors:1"); return nil }}, nil, "authors:1"},
		{"a panic", &sharedProbe{render: func() render.HTML { panic("boom") }}, nil, ""},
		{"a contained panic", &sharedProbe{child: panics{}}, nil, ""},
		{"a status", &sharedProbe{load: func(ctx context.Context) error { app.SetStatus(ctx, 404); return nil }}, nil, ""},
		{"a tenant", &sharedProbe{}, func(r *http.Request) *http.Request {
			return r.WithContext(tenant.SetTenantID(r.Context(), "acme"))
		}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { notShared(t, tc.probe, tc.edit, tc.warns) })
	}
}

func TestSharedStoreRefusesAnOvertakenRender(t *testing.T) {
	var s sharedStore
	entry := func(body string) *sharedEntry {
		return &sharedEntry{key: "k", body: body, tags: []string{"posts"}, expires: time.Now().Add(time.Hour)}
	}
	started, release := make(chan struct{}), make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, overtaken := s.build("k", func() *sharedEntry { close(started); <-release; return entry("old") }); !overtaken {
			t.Error("the render a bust overtook was kept")
		}
	})
	<-started
	s.bust([]string{"posts"}, false)
	// Someone who arrives after the bust waits on no older render.
	late := make(chan *sharedEntry, 1)
	wg.Go(func() {
		e, _ := s.build("k", func() *sharedEntry { return entry("new") })
		late <- e
	})
	select {
	case e := <-late:
		if e.body != "new" {
			t.Errorf("after the bust got %q", e.body)
		}
	case <-time.After(5 * time.Second):
		t.Error("a visitor who came after the bust waits on the render it overtook")
	}
	close(release)
	wg.Wait()
	if got := s.get("k", time.Now()); got == nil || got.body != "new" {
		t.Errorf("the store holds %+v", got)
	}
	if len(s.renders) != 0 {
		t.Errorf("%d renders are still marked as running", len(s.renders))
	}
}

func TestSharedStoreSurvivesAPanickingRender(t *testing.T) {
	var s sharedStore
	func() {
		defer func() { _ = recover() }()
		s.build("k", func() *sharedEntry { panic("boom") })
	}()
	if len(s.renders) != 0 {
		t.Error("a render that panicked is still marked as running")
	}
}

func TestSharedStoreIsBounded(t *testing.T) {
	var s sharedStore
	body := strings.Repeat("x", 8<<20)
	for i := range 12 {
		key := fmt.Sprint(i)
		s.build(key, func() *sharedEntry {
			return &sharedEntry{key: key, body: body, tags: []string{"t" + key}, expires: time.Now().Add(time.Hour)}
		})
	}
	if s.bytes > 64<<20 || s.bytes < 48<<20 || len(s.entries) != s.lru.Len() || len(s.byTag) != s.lru.Len() || s.get("11", time.Now()) == nil || s.get("0", time.Now()) != nil {
		t.Errorf("%d bytes, %d entries, %d in order, %d tags", s.bytes, len(s.entries), s.lru.Len(), len(s.byTag))
	}
	if s.get("11", time.Now().Add(2*time.Hour)) != nil {
		t.Error("an entry past its MaxAge was answered")
	}
}

func TestBustReachesEveryPageItShould(t *testing.T) {
	page := &app.SharedPage{Entities: []string{"posts"}, Tags: []string{"nav"}}
	record, _ := sharedTags(page, []string{"posts:1", "posts:2"})
	all, _ := sharedTags(page, []string{"posts:1", "posts"})
	missing, _ := sharedTags(page, []string{"posts:"})
	for _, tc := range []struct {
		bust  string
		page  []string
		drops bool
	}{
		{"posts:1", record, true}, {"posts:3", record, false}, {"posts", record, true}, {"nav", record, true},
		{"posts:3", all, true}, {"posts:3", missing, true}, {"posts", all, true},
	} {
		hit := slices.ContainsFunc(dropTags(tc.bust), func(t string) bool { return slices.Contains(tc.page, t) })
		if hit != tc.drops {
			t.Errorf("busting %q drops the page tagged %q: %v, want %v", tc.bust, tc.page, hit, tc.drops)
		}
	}
}

func TestBustBatchWidensPastItsBound(t *testing.T) {
	var b bustBatch
	for i := range maxBustTags + 50 {
		b.add([]string{"posts", fmt.Sprint("posts:", i)}, false)
	}
	b.add([]string{"nav", "nav:1"}, false)
	tags, all := b.take()
	if all || !slices.Equal(tags, []string{"nav", "nav:", "posts", "posts:"}) {
		t.Errorf("take = %d tags, all %v", len(tags), all)
	}
}

func TestBustNeedsACommitQueueInATransaction(t *testing.T) {
	ds, _ := sharedHost(t, &sharedProbe{}, app.SharedPage{Tags: []string{"nav"}})
	ctx := fdb.WithTx(context.Background(), &sql.Tx{})
	if err := ds.BustPages(ctx, "nav"); !errors.Is(err, ErrBustNeedsCommitQueue) {
		t.Errorf("err = %v", err)
	}
}

func TestSharedPagesSayTheyNeedAFanout(t *testing.T) {
	ds, _ := sharedHost(t, &sharedProbe{}, app.SharedPage{})
	if got := ds.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 1 || got[0].Refuse {
		t.Errorf("two replicas: %+v", got)
	}
	if got := ds.CheckDeployShape(deploy.Shape{Replicas: 1}); len(got) != 0 {
		t.Errorf("one replica: %+v", got)
	}
	plain := New(app.NewApp("x"))
	plain.Mount(router.New())
	if got := plain.CheckDeployShape(deploy.Shape{Replicas: 2}); len(got) != 0 {
		t.Errorf("no shared screen: %+v", got)
	}
}

func TestVisitorEndpointAnswersItsOwnOriginOnly(t *testing.T) {
	_, h := sharedHost(t, &sharedProbe{}, app.SharedPage{})
	own := visit(h, visitorPath)
	if own.Code != 200 || own.Header().Get("Cache-Control") != "no-store" || len(own.Header().Values("Set-Cookie")) != 1 || !strings.Contains(own.Body.String(), "/__gofastr/sse?session=") {
		t.Errorf("own origin: %d %v %s", own.Code, own.Header(), own.Body)
	}
	foreign := visit(h, visitorPath, func(r *http.Request) *http.Request {
		r.Header.Set("Origin", "https://evil.example")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		return r
	})
	embed := visit(h, visitorPath, func(r *http.Request) *http.Request {
		r.Header.Set("X-Gofastr-Embed", "grant")
		return r
	})
	for name, rec := range map[string]*httptest.ResponseRecorder{"another origin": foreign, "an embed": embed} {
		if rec.Code != 403 || len(rec.Header().Values("Set-Cookie")) != 0 {
			t.Errorf("%s: %d %v", name, rec.Code, rec.Header())
		}
	}
}
