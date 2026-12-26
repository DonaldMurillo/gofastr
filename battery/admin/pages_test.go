package admin

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type text string

func (s text) Render() render.HTML { return render.Text(string(s)) }

func page(path, title string, build func(*http.Request) (component.Component, error)) Page {
	return Page{Path: path, Title: testPhrase(title), Build: build}
}

func says(s string) func(*http.Request) (component.Component, error) {
	return func(*http.Request) (component.Component, error) { return text(s), nil }
}

func TestPageDrawsInTheShell(t *testing.T) {
	p := page("/reports", "Reports", says("report body"))
	p.Nav = &entity.EntityNav{Group: "insights", Icon: "chart"}
	x := setup(t, nil, Config{Pages: []Page{p}}, nil)
	mustContain(t, mustStatus(t, get(x.as(theAdmin), "/admin/reports"), http.StatusOK), "report body", "<title>Reports", `href="/admin/reports"`)
	mustStatus(t, get(x.as(aReader), "/admin/reports"), http.StatusForbidden)
}

func TestPageAccessRefuses(t *testing.T) {
	built := 0
	p := page("/billing", "Billing", func(*http.Request) (component.Component, error) { built++; return text("money"), nil })
	p.Nav, p.Access = &entity.EntityNav{}, func(ctx context.Context) bool { return adminActorID(ctx) == "boss-1" }
	x := setup(t, nil, Config{Pages: []Page{p}}, nil)
	mustNotContain(t, mustStatus(t, get(x.as(theAdmin), "/admin/billing"), http.StatusForbidden), "money")
	if built != 0 {
		t.Fatal("SECURITY: Build ran for refused caller")
	}
	mustNotContain(t, get(x.as(theAdmin), "/admin").Body.String(), `href="/admin/billing"`)
	mustContain(t, get(x.as(roleUser{id: "boss-1", roles: []string{"admin"}}), "/admin/billing").Body.String(), "money")
}

func TestPageRefusesTheAdminsOwnPaths(t *testing.T) {
	for _, path := range []string{"/", "/queue", "/audit/x", "/rbac", "/entities/posts", "/api", "/_count", "/_new", "/search", "/account", "/account/x", "/shortcuts", "reports", "//evil", "/a?b"} {
		if _, _, err := trySetup(t, nil, Config{Pages: []Page{page(path, "X", says("x"))}}, nil); err == nil {
			t.Errorf("accepted path %q", path)
		}
	}
	for _, bad := range []Page{{Path: "/x", Title: testPhrase("X")}, {Path: "/x", Build: says("x")}} {
		if _, _, err := trySetup(t, nil, Config{Pages: []Page{bad}}, nil); err == nil {
			t.Errorf("accepted page %+v", bad)
		}
	}
	if _, _, err := trySetup(t, nil, Config{Pages: []Page{page("/x", "X", says("x")), page("/x", "Y", says("y"))}}, nil); err == nil {
		t.Error("accepted duplicate path")
	}
	icon := page("/x", "X", says("x"))
	icon.Nav = &entity.EntityNav{Icon: "no-such-icon"}
	if _, _, err := trySetup(t, nil, Config{Pages: []Page{icon}}, nil); err == nil || !strings.Contains(err.Error(), "no-such-icon") {
		t.Errorf("bad icon = %v", err)
	}
}

func TestPageBuildFailureIsContained(t *testing.T) {
	var buf bytes.Buffer
	pages := []Page{
		page("/err", "Err", func(*http.Request) (component.Component, error) { return nil, errors.New("dsn=secret") }),
		page("/panic", "Panic", func(*http.Request) (component.Component, error) { panic("secret panic") }),
		page("/nil", "Nil", func(*http.Request) (component.Component, error) { return nil, nil }),
		page("/half", "Half", func(*http.Request) (component.Component, error) { return text("half-built secret"), errors.New("late") }),
	}
	h := setup(t, nil, Config{Pages: pages, Logger: capturingLogger(&buf)}, nil).as(theAdmin)
	for _, p := range []string{"/admin/err", "/admin/panic", "/admin/nil", "/admin/half"} {
		body := mustStatus(t, get(h, p), http.StatusOK)
		mustNotContain(t, body, "secret")
		mustContain(t, body, "fui-callout", `href="/admin"`)
	}
	if logs := buf.String(); strings.Contains(logs, "secret") || strings.Count(logs, "app slot failed") != 4 {
		t.Fatalf("logs = %q", logs)
	}
}

func TestPageBuildIsNotElevated(t *testing.T) {
	var eui *entityui.UI
	read := func(r *http.Request) (component.Component, error) {
		return text("count=" + eui.StatValue(r.Context(), "posts", "count", "", "", "")), nil
	}
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()},
		Config{Entities: []string{"posts"}, Pages: []Page{page("/peek", "Peek", read)}, Cards: []Card{{Key: "peek", Title: testPhrase("Peek"), Build: read}}},
		func(_ *env, c *Config) { eui = c.UI })
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	mustContain(t, get(h, "/admin/_count/posts").Body.String(), ">1<")
	for _, path := range []string{"/admin/peek", "/admin"} {
		body := get(h, path).Body.String()
		mustContain(t, body, "count=")
		mustNotContain(t, body, "count=1")
	}
}

func TestPageAccessIsNotElevated(t *testing.T) {
	var eui *entityui.UI
	p := page("/secret", "Secret", says("x"))
	p.Nav, p.Access = &entity.EntityNav{}, func(ctx context.Context) bool { return eui.StatValue(ctx, "posts", "count", "", "", "") == "1" }
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}, Pages: []Page{p}}, func(_ *env, c *Config) { eui = c.UI })
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	h := withPolicy(x.as(theAdmin))
	for _, path := range []string{"/admin", "/admin/search?q=Secret"} {
		mustNotContain(t, get(h, path).Body.String(), `href="/admin/secret"`)
	}
}

func TestCardsDrawAndPoll(t *testing.T) {
	x := setup(t, nil, Config{Cards: []Card{
		{Key: "revenue", Title: testPhrase("Revenue"), Build: says("$42"), Poll: 30 * time.Second},
		{Key: "static", Title: testPhrase("Static"), Build: says("fixed")},
	}}, nil)
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), "$42", "fixed", `data-cui-poll-src="/admin/_card/revenue"`)
	if body := get(x.as(theAdmin), "/admin/_card/revenue").Body.String(); body != "$42" {
		t.Errorf("polled card = %q", body)
	}
	mustStatus(t, get(x.as(theAdmin), "/admin/_card/static"), http.StatusNotFound)
	mustStatus(t, get(x.as(aReader), "/admin/_card/revenue"), http.StatusForbidden)
	for _, bad := range [][]Card{
		{{Key: "Bad Key", Title: testPhrase("x"), Build: says("x")}},
		{{Key: "a", Title: testPhrase("x"), Build: says("x")}, {Key: "a", Title: testPhrase("y"), Build: says("y")}},
		{{Key: "a", Build: says("x")}},
		{{Key: "a", Title: testPhrase("x"), Build: says("x"), Poll: -time.Second}},
	} {
		if _, _, err := trySetup(t, nil, Config{Cards: bad}, nil); err == nil {
			t.Errorf("accepted cards %+v", bad)
		}
	}
}

func TestCardAccessRefusesInitialRenderAndPoll(t *testing.T) {
	built := 0
	card := Card{
		Key: "platform_only", Title: testPhrase("Platform Health"), Poll: 15 * time.Second,
		Access: func(ctx context.Context) bool { return adminActorID(ctx) == "boss-1" },
		Build:  func(*http.Request) (component.Component, error) { built++; return text("secret-health"), nil },
	}
	x := setup(t, nil, Config{Cards: []Card{card}}, nil)
	mustNotContain(t, get(x.as(theAdmin), "/admin").Body.String(), "secret-health", "Platform Health")
	mustNotContain(t, mustStatus(t, get(x.as(theAdmin), "/admin/_card/platform_only"), http.StatusForbidden), "secret-health")
	if built != 0 {
		t.Fatalf("SECURITY: card Build ran %d times", built)
	}
	boss := roleUser{id: "boss-1", roles: []string{"admin"}}
	mustContain(t, get(x.as(boss), "/admin").Body.String(), "secret-health")
	if body := mustStatus(t, get(x.as(boss), "/admin/_card/platform_only"), http.StatusOK); body != "secret-health" {
		t.Errorf("boss poll = %q", body)
	}
}

func TestPageActionRefusesUnauthorizedCaller(t *testing.T) {
	ran := 0
	p := page("/triage", "Triage", says("ok"))
	p.Access = func(ctx context.Context) bool { return adminActorID(ctx) == "boss-1" }
	p.Action = func(w http.ResponseWriter, _ *http.Request) { ran++; w.WriteHeader(http.StatusNoContent) }
	x := setup(t, nil, Config{Pages: []Page{p}}, nil)
	actionPath := PageActionPath("/admin", "/triage")
	for _, tc := range []struct {
		h    http.Handler
		want int
	}{{x.h, http.StatusUnauthorized}, {x.as(aReader), http.StatusForbidden}, {x.as(theAdmin), http.StatusForbidden}} {
		mustStatus(t, serve(tc.h, newPost(actionPath, nil)), tc.want)
	}
	if ran != 0 {
		t.Fatal("SECURITY: Page.Action ran for refused caller")
	}
	mustStatus(t, serve(x.as(roleUser{id: "boss-1", roles: []string{"admin"}}), newPost(actionPath, nil)), http.StatusNoContent)
	if ran != 1 {
		t.Fatalf("ran = %d", ran)
	}
}

func TestPageActionDropsAdminElevation(t *testing.T) {
	var eui *entityui.UI
	var sawCount string
	p := page("/triage-el", "Triage", says("ok"))
	p.Action = func(w http.ResponseWriter, r *http.Request) {
		sawCount = eui.StatValue(r.Context(), "posts", "count", "", "", "")
		w.WriteHeader(http.StatusNoContent)
	}
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}, Pages: []Page{p}}, func(_ *env, c *Config) { eui = c.UI })
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked one", "status": "draft"})
	req := newPost(PageActionPath("/admin", "/triage-el"), nil)
	req = req.WithContext(crud.WithElevation(req.Context(), "posts"))
	mustStatus(t, serve(withPolicy(x.as(theAdmin)), req), http.StatusNoContent)
	if sawCount == "1" {
		t.Fatalf("SECURITY: Page.Action read locked entity through elevation")
	}
}

func TestAdminDashboardAndPagesNoScreenCache(t *testing.T) {
	live := page("/live", "Live", says("live"))
	live.NoCache = true
	x := setup(t, nil, Config{Pages: []Page{live, page("/cached", "Cached", says("cached"))}}, nil)
	byPath := map[string]bool{}
	for _, r := range x.site.Routes() {
		byPath[strings.TrimRight(r.Path, "/")] = r.NoScreenCache
	}
	if !byPath["/admin"] || !byPath["/admin/live"] || byPath["/admin/cached"] {
		t.Fatalf("NoScreenCache mismatch: %v", byPath)
	}
}

func TestLinksMustBeSameOrigin(t *testing.T) {
	for _, href := range []string{"https://evil.example", "//evil.example", "javascript:alert(1)", ""} {
		if _, _, err := trySetup(t, nil, Config{Links: []Link{{Label: testPhrase("x"), Href: href}}}, nil); err == nil {
			t.Errorf("accepted link %q", href)
		}
	}
	mustContain(t, get(setup(t, nil, Config{Links: []Link{{Label: testPhrase("Docs"), Href: "/docs", Group: "help"}}}, nil).as(theAdmin), "/admin").Body.String(), `href="/docs"`)
}

func TestPagePartIsServedAloneBehindTheSameGates(t *testing.T) {
	built := 0
	p := page("/reports", "Reports", says("whole page"))
	p.Access = func(ctx context.Context) bool { return adminActorID(ctx) == "boss-1" }
	p.Part = func(r *http.Request) (component.Component, error) { built++; return text("rows for " + r.URL.Query().Get("show")), nil }
	x := setup(t, nil, Config{Pages: []Page{p, page("/plain", "Plain", says("no part"))}}, nil)
	path := PagePartPath("/admin/", "/reports")
	if path != "/admin/_part/reports" {
		t.Fatalf("PagePartPath = %q", path)
	}
	boss := roleUser{id: "boss-1", roles: []string{"admin"}}
	rr := get(x.as(boss), path+"?show=failed")
	body := mustStatus(t, rr, http.StatusOK)
	mustContain(t, body, "rows for failed")
	mustNotContain(t, body, "<html", "whole page")
	if !strings.Contains(rr.Header().Get("Cache-Control"), "no-store") {
		t.Errorf("Cache-Control = %q", rr.Header().Get("Cache-Control"))
	}
	built = 0
	for _, rr := range []*httptest.ResponseRecorder{get(x.as(theAdmin), path), get(x.h, path)} {
		if rr.Code == http.StatusOK || strings.Contains(rr.Body.String(), "rows for") {
			t.Errorf("SECURITY: refused caller got part %d", rr.Code)
		}
	}
	if built != 0 {
		t.Error("SECURITY: Part ran for refused caller")
	}
	open := page("/open", "Open", says("open page"))
	open.Part = says("open rows")
	y := setup(t, nil, Config{Pages: []Page{open}}, nil)
	if rr := get(y.h, PagePartPath("/admin", "/open")); rr.Code == http.StatusOK || strings.Contains(rr.Body.String(), "open rows") {
		t.Errorf("SECURITY: signed-out got part %d", rr.Code)
	}
	mustContain(t, get(y.as(theAdmin), PagePartPath("/admin", "/open")).Body.String(), "open rows")
	mustStatus(t, get(x.as(boss), PagePartPath("/admin", "/plain")), http.StatusNotFound)
}

var docTitle = regexp.MustCompile(`<title>([^<]*)</title>`)

func titleOf(body string) string {
	if m := docTitle.FindStringSubmatch(body); m != nil {
		return m[1]
	}
	return ""
}

func TestPageTabTitleNamesTheView(t *testing.T) {
	asked := 0
	p := page("/reports", "Reports", says("report body"))
	p.Nav = &entity.EntityNav{}
	p.TabTitle = func(ctx context.Context) string {
		asked++
		switch appui.RequestFromContext(ctx).URL.Query().Get("show") {
		case "late":
			return "Late <reports>"
		case "boom":
			panic("title store down")
		}
		return ""
	}
	h := setup(t, nil, Config{Pages: []Page{p}}, nil).as(theAdmin)
	for query, want := range map[string]string{"?show=late": "Late &lt;reports&gt;", "": "Reports", "?show=boom": "Reports"} {
		body := mustStatus(t, get(h, "/admin/reports"+query), http.StatusOK)
		if title := titleOf(body); !strings.HasPrefix(title, want+" ") && title != want {
			t.Errorf("%q: title=%q want %q", query, title, want)
		}
		mustContain(t, body, "report body", ">Reports<")
	}
	if asked == 0 {
		t.Error("TabTitle never called")
	}
	asked = 0
	p.Access = func(context.Context) bool { return false }
	mustNotContain(t, mustStatus(t, get(setup(t, nil, Config{Pages: []Page{p}}, nil).as(theAdmin), "/admin/reports?show=late"), http.StatusForbidden), "Late")
	if asked != 0 {
		t.Errorf("SECURITY: TabTitle ran %d times for refused caller", asked)
	}
}

func TestPageTabTitleFallsBackInTheCallersLanguage(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", testPhrase("Reports").Key(), i18n.Message{Text: "Informes"})
	p := Page{Path: "/reports", Title: testPhrase("Reports"), Build: says("report body"), TabTitle: func(ctx context.Context) string {
		if appui.RequestFromContext(ctx).URL.Query().Get("show") == "boom" {
			panic("title store down")
		}
		return ""
	}}
	h := inSpanish(setup(t, nil, Config{Pages: []Page{p}}, nil).as(theAdmin), cat)
	for _, query := range []string{"", "?show=boom"} {
		if got := titleOf(get(h, "/admin/reports"+query).Body.String()); !strings.HasPrefix(got, "Informes") {
			t.Errorf("%q: tab title %q", query, got)
		}
	}
}

func TestReadOnlyViewGetsNoAdminWrites(t *testing.T) {
	db := newDB(t)
	mustNoErr(t, framework.EnsureAuditTable(db, ""))
	site := appui.NewApp("admin-test")
	app := framework.NewUIHostApp(uihost.New(site), framework.WithDB(db), framework.WithoutDefaultMiddleware())
	app.Entity("posts", postsConfig())
	mustNoErr(t, framework.AutoMigrate(db, app.Registry))
	for _, q := range []string{`CREATE VIEW open_posts AS SELECT id, title FROM posts`, `INSERT INTO posts (id, title, status) VALUES ('p1', 'hello', 'draft')`} {
		_, err := db.Exec(q)
		mustNoErr(t, err)
	}
	app.View(migrate.View{Name: "open_posts", Select: "SELECT id, title FROM posts", DependsOn: []string{"posts"}, Columns: []migrate.Column{{Name: "id", Type: schema.String, PrimaryKey: true}, {Name: "title", Type: schema.String}}})
	app.WithAuditLog(framework.AuditConfig{})
	b := New(Config{AllEntities: true, UI: app.EntityUI(entityui.Extensions{})})
	mustNoErr(t, b.Init(app))
	x := &env{t: t, db: db, app: app, site: site, h: app.Router(), b: b}
	for _, c := range []struct{ method, path string }{
		{http.MethodPost, "/admin/api/open_posts"}, {http.MethodPut, "/admin/api/open_posts/p1"},
		{http.MethodPatch, "/admin/api/open_posts/p1"}, {http.MethodDelete, "/admin/api/open_posts/p1"},
		{http.MethodPost, "/admin/api/open_posts/_bulk"}, {http.MethodPost, "/admin/api/open_posts/_pick"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"title":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		if rr := serve(x.as(theAdmin), req); rr.Code != http.StatusNotFound && rr.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d", c.method, c.path, rr.Code)
		}
	}
	for _, p := range []string{"/admin", "/admin/entities/open_posts", "/admin/entities/open_posts/p1"} {
		mustNotContain(t, mustStatus(t, get(x.as(theAdmin), p), http.StatusOK), "/admin/entities/open_posts/create", "/admin/api/open_posts")
	}
	mustContain(t, get(x.as(theAdmin), "/admin/entities/open_posts").Body.String(), "hello")
	mustContain(t, get(x.as(theAdmin), "/admin/entities/posts").Body.String(), "/admin/entities/posts/create")
}

func TestNewLinkNeedsReadAndCreateEverywhere(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}, DashboardNew: "posts"}, nil)
	for _, denied := range []string{"", "posts:read", "posts:write"} {
		for _, req := range []*http.Request{httptest.NewRequest(http.MethodGet, "/admin", nil), httptest.NewRequest(http.MethodGet, "/admin/_count/posts", nil), newPost("/admin/_palette", url.Values{"q": {""}})} {
			if denied != "" {
				req = req.WithContext(access.WithDecider(req.Context(), func(_ context.Context, _ []string, p access.Permission, _ access.Ref) access.Decision {
					if p == access.Permission(denied) {
						return access.DecisionDeny
					}
					return access.DecisionAbstain
				}))
			}
			body := mustStatus(t, serve(x.as(theAdmin), req), http.StatusOK)
			if strings.Contains(body, "/admin/entities/posts/create") != (denied == "") {
				t.Errorf("deny %q on %s: create link mismatch", denied, req.URL.Path)
			}
		}
	}
}

type listRedis struct {
	lists  map[string][]string
	hashes map[string]map[string]string
}

func redisStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return string(v.([]byte))
}

func (m *listRedis) LPush(_ context.Context, key string, values ...any) error {
	for _, v := range values {
		m.lists[key] = append([]string{redisStr(v)}, m.lists[key]...)
	}
	return nil
}

func (m *listRedis) RPop(_ context.Context, key string) (string, error) {
	l := m.lists[key]
	if len(l) == 0 {
		return "", queue.ErrRedisEmpty
	}
	m.lists[key] = l[:len(l)-1]
	return l[len(l)-1], nil
}

func (m *listRedis) HGet(_ context.Context, key, field string) (string, error) {
	v, ok := m.hashes[key][field]
	if !ok {
		return "", queue.ErrRedisEmpty
	}
	return v, nil
}

func (m *listRedis) HSet(_ context.Context, key string, values ...any) error {
	if m.hashes[key] == nil {
		m.hashes[key] = map[string]string{}
	}
	for i := 0; i+1 < len(values); i += 2 {
		m.hashes[key][values[i].(string)] = redisStr(values[i+1])
	}
	return nil
}

func (m *listRedis) HGetAll(_ context.Context, key string) (map[string]string, error) { return m.hashes[key], nil }

func (m *listRedis) HDel(_ context.Context, key string, fields ...string) error {
	for _, f := range fields {
		delete(m.hashes[key], f)
	}
	return nil
}

func (m *listRedis) Del(_ context.Context, keys ...string) error {
	for _, k := range keys {
		delete(m.lists, k)
		delete(m.hashes, k)
	}
	return nil
}

func (m *listRedis) LRange(_ context.Context, key string, start, stop int64) ([]string, error) {
	l := m.lists[key]
	n := int64(len(l))
	if start < 0 {
		start = max(start+n, 0)
	}
	if stop < 0 {
		stop += n
	}
	stop = min(stop, n-1)
	if start > stop {
		return nil, nil
	}
	return slices.Clone(l[start : stop+1]), nil
}

func (m *listRedis) LRem(_ context.Context, key string, _ int64, value any) (int64, error) {
	if i := slices.Index(m.lists[key], redisStr(value)); i >= 0 {
		m.lists[key] = slices.Delete(m.lists[key], i, i+1)
		return 1, nil
	}
	return 0, nil
}

type replayBackend interface {
	queue.Queue
	queue.Browsable
	queue.Replayable
}

func replayBackends(t *testing.T) map[string]replayBackend {
	mem := queue.NewMemoryQueue(0)
	red := queue.NewRedisQueue(&listRedis{lists: map[string][]string{}, hashes: map[string]map[string]string{}}, "jobs")
	t.Cleanup(func() { _, _ = mem.Close(), red.Close() })
	return map[string]replayBackend{"db": newDBQueue(t, newDB(t)), "memory": mem, "redis": red}
}

func TestReplayOfAJobThatIsNotFailedDoesNothing(t *testing.T) {
	for name, q := range replayBackends(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			mustNoErr(t, q.Enqueue(ctx, queue.Job{Type: "send.email", MaxAttempts: 1}))
			job, err := q.Dequeue(ctx)
			mustNoErr(t, err)
			x := queueEnv(t, q)
			nothing := func(id string) {
				t.Helper()
				rr := rpc(x.as(theAdmin), "/admin/queue/_replay/"+id, map[string]any{})
				if rr.Code != http.StatusConflict || strings.Contains(rr.Header().Get("X-Gofastr-Toast"), "success") || resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/"+id, nil)) != "replay-nothing" {
					t.Errorf("replay %s should do nothing", id)
				}
			}
			nothing("no-such-job")
			nothing(job.ID)
			if len(x.auditOps("queue")) != 0 {
				t.Fatalf("unexpected audit ops: %v", x.auditOps("queue"))
			}
			mustNoErr(t, q.Nack(ctx, job))
			if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/"+job.ID, nil)) != "replayed" {
				t.Fatal("failed job did not replay")
			}
			nothing(job.ID)
			if !slices.Equal(x.auditOps("queue"), []string{"replay"}) {
				t.Errorf("audit ops = %v", x.auditOps("queue"))
			}
			mustContain(t, get(x.as(theAdmin), "/admin/queue?result=replay-nothing").Body.String(), "no longer failed")
		})
	}
}

type noListQueue struct {
	*fakeQueue
	t *testing.T
}

func (q noListQueue) ListJobs(context.Context, string, int, int) ([]queue.Job, error) {
	q.t.Error("a single replay read the job list")
	return nil, nil
}

type reportingQueue struct {
	noListQueue
	failed map[string]bool
}

func (q reportingQueue) ReplayJob(ctx context.Context, id string) (bool, error) {
	if !q.failed[id] {
		return false, nil
	}
	delete(q.failed, id)
	return true, q.Replay(ctx, id)
}

func TestSingleReplayNeverScansTheFailedList(t *testing.T) {
	for name, withReporter := range map[string]bool{"reporter": true, "replay only": false} {
		t.Run(name, func(t *testing.T) {
			fake := &fakeQueue{}
			var q queue.Browsable = noListQueue{fake, t}
			if withReporter {
				q = reportingQueue{noListQueue{fake, t}, map[string]bool{"job-older-than-the-cap": true}}
			}
			x := queueEnv(t, q)
			mustStatus(t, rpc(x.as(theAdmin), "/admin/queue/_replay/job-older-than-the-cap", map[string]any{}), http.StatusNoContent)
			if !slices.Equal(fake.replayed, []string{"job-older-than-the-cap"}) || !slices.Equal(x.auditOps("queue"), []string{"replay"}) {
				t.Fatalf("replayed=%v audit=%v", fake.replayed, x.auditOps("queue"))
			}
		})
	}
}

func TestReplayAllAuditsOnlyWhatItQueued(t *testing.T) {
	fake := &fakeQueue{jobs: failedJobs("j1", "j2", "j3")}
	q := struct {
		*fakeQueue
		queue.ReplayReporter
	}{fake, reporterFunc(func(ctx context.Context, id string) (bool, error) {
		if id == "j2" {
			return false, nil
		}
		return true, fake.Replay(ctx, id)
	})}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || !slices.Equal(fake.replayed, []string{"j1", "j3"}) || len(x.auditOps("queue")) != 2 {
		t.Fatalf("replayed=%v audit=%v", fake.replayed, x.auditOps("queue"))
	}
}

func TestReplayAllRefusesWhenNothingWasQueued(t *testing.T) {
	for _, c := range []struct {
		name string
		jobs []queue.Job
		err  error
	}{{name: "empty"}, {name: "stale", jobs: failedJobs("j1")}, {name: "held key", jobs: failedJobs("j1"), err: queue.ErrDuplicateJob}} {
		t.Run(c.name, func(t *testing.T) {
			q := struct {
				*fakeQueue
				queue.ReplayReporter
			}{&fakeQueue{jobs: c.jobs}, reporterFunc(func(context.Context, string) (bool, error) { return false, c.err })}
			x := queueEnv(t, q)
			mustStatus(t, rpc(x.as(theAdmin), "/admin/queue/_replay_all", map[string]any{}), http.StatusConflict)
			if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay_all", nil)) != "replay-all-nothing" || len(x.auditOps("queue")) != 0 {
				t.Error("expected replay-all-nothing with no audit")
			}
		})
	}
}

type reporterFunc func(context.Context, string) (bool, error)

func (f reporterFunc) ReplayJob(ctx context.Context, id string) (bool, error) { return f(ctx, id) }

func TestUnknownFilterValueWarns(t *testing.T) {
	h := queueEnv(t, &fakeQueue{}).as(theAdmin)
	for path, want := range map[string]bool{"/admin/queue?status=Failed": true, "/admin/queue?status=failed": false, "/admin/queue?status=": false, "/admin/queue": false} {
		if strings.Contains(get(h, path).Body.String(), "Filter not applied") != want {
			t.Errorf("%s warning mismatch", path)
		}
	}
}

func TestAuditOpsCoverWhatTheAdminWrites(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	for _, op := range []string{"set-name", "replay", "grant", "revoke", "assign-roles", opModuleEnable, opModuleDisable, opModuleBump, opModuleRevoke} {
		if _, warned := x.b.parseAuditFilter(url.Values{"op": {op}}); len(warned) != 0 {
			t.Errorf("?op=%s refused", op)
		}
	}
	for op, want := range map[string]ui.StatusVariant{opModuleEnable: ui.StatusSuccess, opModuleDisable: ui.StatusDanger, opModuleRevoke: ui.StatusDanger, opModuleBump: ui.StatusInfo} {
		if opVariant(op) != want {
			t.Errorf("opVariant(%s) mismatch", op)
		}
	}
	if opIcon(opModuleRevoke) != "shield" || opIcon(opModuleBump) != "repeat" {
		t.Error("module icon mismatch")
	}
}

func TestRefusedModuleLeverIsNotAuditedAsDone(t *testing.T) {
	for _, lever := range []string{"enable", "disable", "bump", "revoke"} {
		t.Run(lever, func(t *testing.T) {
			f := &fakeModules{err: errors.New(`revoke "users:read" covers no held grant`)}
			x := modulesEnv(t, f)
			rr := rpc(x.as(theAdmin), "/admin/modules/_"+lever, map[string]any{"module": "billing", "grant": "users:read"})
			body := mustStatus(t, rr, http.StatusConflict)
			mustNotContain(t, body, "users:read")
			mustNotContain(t, rr.Header().Get("X-Gofastr-Toast"), "success")
			mustContain(t, body, "did not accept that change")
			if len(f.calls) != 1 || len(x.auditOps("module")) != 0 {
				t.Errorf("calls=%v audit=%v", f.calls, x.auditOps("module"))
			}
		})
	}
}
