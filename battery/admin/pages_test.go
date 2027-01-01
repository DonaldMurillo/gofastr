package admin

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/battery/queue"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/crud"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/chromedp/chromedp"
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
	mustContain(t, get(setup(t, nil, Config{Links: []Link{{"help", testPhrase("Docs"), "/docs", ""}}}, nil).as(theAdmin), "/admin").Body.String(), `href="/docs"`)
}

func TestPagePartIsServedAloneBehindTheSameGates(t *testing.T) {
	built := 0
	p := page("/reports", "Reports", says("whole page"))
	p.Access = func(ctx context.Context) bool { return adminActorID(ctx) == "boss-1" }
	p.Part = func(r *http.Request) (component.Component, error) {
		built++
		return text("rows for " + r.URL.Query().Get("show")), nil
	}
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

func (m *listRedis) HGetAll(_ context.Context, key string) (map[string]string, error) {
	return m.hashes[key], nil
}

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

type fakeQueue struct {
	jobs         []queue.Job
	stats        queue.JobStats
	listErr      error
	statsErr     error
	replayErr    error
	held         map[string]bool
	statuses     []string
	replayed     []string
	ignoreOffset bool
}

func (q *fakeQueue) ListJobs(_ context.Context, status string, limit, offset int) ([]queue.Job, error) {
	q.statuses = append(q.statuses, status)
	if q.listErr != nil {
		return nil, q.listErr
	}
	if q.ignoreOffset {
		offset = 0
	}
	from := min(offset, len(q.jobs))
	return q.jobs[from:min(from+limit, len(q.jobs))], nil
}

func (q *fakeQueue) Stats(context.Context) (queue.JobStats, error) { return q.stats, q.statsErr }

func (q *fakeQueue) Replay(_ context.Context, id string) error {
	if q.replayErr != nil {
		return q.replayErr
	}
	if q.held[id] {
		return fmt.Errorf("%w: replay %s", queue.ErrDuplicateJob, id)
	}
	q.replayed = append(q.replayed, id)
	return nil
}

type browseOnly struct{ q *fakeQueue }

func (b browseOnly) ListJobs(ctx context.Context, s string, n, off int) ([]queue.Job, error) {
	return b.q.ListJobs(ctx, s, n, off)
}
func (b browseOnly) Stats(ctx context.Context) (queue.JobStats, error) { return b.q.Stats(ctx) }

func failedJobs(ids ...string) []queue.Job {
	out := make([]queue.Job, len(ids))
	for i, id := range ids {
		out[i] = queue.Job{ID: id, Type: "send.email", MaxAttempts: 3, Attempts: 3, CreatedAt: time.Now(), Status: "failed"}
	}
	return out
}

func queueEnv(t *testing.T, q queue.Browsable) *env { return setup(t, nil, Config{Queue: q}, nil) }

func TestQueuePageListsJobsWithCounts(t *testing.T) {
	q := newDBQueue(t, newDB(t))
	for range 3 {
		mustNoErr(t, q.Enqueue(context.Background(), queue.Job{Type: "send.email", ScheduledAt: time.Now()}))
	}
	mustContain(t, get(queueEnv(t, q).as(theAdmin), "/admin/queue").Body.String(), "send.email", `Pending<span class="fui-seglinks__count">3</span>`)
}

func TestQueueStatusIsOneOfTheKnownSet(t *testing.T) {
	q := &fakeQueue{}
	h := queueEnv(t, q).as(theAdmin)
	get(h, "/admin/queue?status=failed")
	get(h, "/admin/queue?status="+url.QueryEscape("x' OR 1=1"))
	if !slices.Equal(q.statuses, []string{"failed", ""}) {
		t.Fatalf("ListJobs saw %q", q.statuses)
	}
}

func TestQueueLoadFailureHidesDriverText(t *testing.T) {
	h := queueEnv(t, &fakeQueue{listErr: errors.New("dial tcp db.internal:5432: secret-dsn")}).as(theAdmin)
	for _, p := range []string{"/admin/queue", "/admin"} {
		body := get(h, p).Body.String()
		mustNotContain(t, body, "secret-dsn", "db.internal")
		mustContain(t, body, "Could not load jobs")
	}
}

func TestDashboardFailedJobsLoadFailureIsTitledCard(t *testing.T) {
	dash := get(setup(t, nil, Config{Queue: &fakeQueue{listErr: errors.New("dial tcp db.internal:5432")}}, nil).as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Could not load jobs", ">Failed jobs</h2>")
}

func TestQueueStatsErrorDropsCounts(t *testing.T) {
	q := &fakeQueue{stats: queue.JobStats{"pending": 7, "failed": 4}, statsErr: errors.New("rows error mid-scan")}
	h := queueEnv(t, q).as(theAdmin)
	mustNotContain(t, get(h, "/admin/queue").Body.String(), `class="fui-seglinks__count"`)
	q.jobs = failedJobs("j1")
	mustNotContain(t, get(h, "/admin").Body.String(), ">4<")
}

func TestQueueReplayOffersOnFailedRows(t *testing.T) {
	jobs := append(failedJobs("j1", "j2"), queue.Job{ID: "p1", Type: "send.email", Status: "pending", CreatedAt: time.Now()})
	q := &fakeQueue{jobs: jobs, stats: queue.JobStats{"failed": 2, "pending": 1}}
	h := queueEnv(t, q).as(theAdmin)
	for _, page := range []string{"/admin/queue?status=failed", "/admin/queue"} {
		body := get(h, page).Body.String()
		mustContain(t, body, `action="/admin/queue/_replay/j1"`, `action="/admin/queue/_replay_all"`, "Replay 2 failed")
		mustNotContain(t, body, "/_replay/p1")
	}
	q.stats, q.jobs = queue.JobStats{"pending": 1}, jobs[2:]
	mustNotContain(t, get(h, "/admin/queue").Body.String(), "/_replay")
	y := queueEnv(t, browseOnly{&fakeQueue{jobs: failedJobs("j1"), stats: queue.JobStats{"failed": 1}}})
	mustNotContain(t, get(y.as(theAdmin), "/admin/queue?status=failed").Body.String(), "/_replay")
}

func TestQueueReplayOffersBoundedBatch(t *testing.T) {
	h := queueEnv(t, &fakeQueue{stats: queue.JobStats{"failed": maxReplayAll + 3}}).as(theAdmin)
	for _, path := range []string{"/admin/queue", "/admin/queue?status=failed"} {
		mustContain(t, get(h, path).Body.String(), ">Replay 10,000 failed</button>", "Replay 10,000 failed jobs? More failed jobs will remain.")
	}
}

func TestQueueColumnsAndFilters(t *testing.T) {
	q := &fakeQueue{
		jobs:  []queue.Job{{ID: "j1", Type: "webhook.deliver", Status: "failed", Attempts: 5, MaxAttempts: 5, UpdatedAt: time.Date(2026, 10, 9, 12, 0, 0, 0, time.UTC), LastError: "webhook: 502 from https://hooks.example.com"}},
		stats: queue.JobStats{"pending": 1, "claimed": 2, "failed": 1, "done": 9},
	}
	h := queueEnv(t, q).as(theAdmin)
	mustContain(t, get(h, "/admin/queue").Body.String(),
		`Pending<span class="fui-seglinks__count">1</span>`, `Running<span class="fui-seglinks__count">2</span>`,
		`Failed<span class="fui-seglinks__count">1</span>`, `Done<span class="fui-seglinks__count">9</span>`,
		`All<span class="fui-seglinks__count">13</span>`, `href="/admin/queue?status=claimed"`,
		">Status<", ">Updated<", ">Last error<", "webhook: 502 from https://hooks.example.com", `datetime="2026-10-09T12:00:00Z"`, ">Failed<")
	get(h, "/admin/queue?status=done")
	get(h, "/admin/queue?status=claimed")
	if got := q.statuses[len(q.statuses)-2:]; !slices.Equal(got, []string{"done", "claimed"}) {
		t.Errorf("ListJobs saw %q", got)
	}
}

func TestQueueReplayAuditsTheActor(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("job-911")}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/job-911", nil)) != "replayed" || !slices.Equal(q.replayed, []string{"job-911"}) {
		t.Fatalf("replay failed: %v", q.replayed)
	}
	var actor, record string
	mustNoErr(t, x.db.QueryRow(`SELECT actor_id, record_id FROM audit_log WHERE entity = 'queue' AND op = 'replay'`).Scan(&actor, &record))
	if actor != theAdmin.id || record != "job-911" {
		t.Fatalf("audit row = %s/%s", actor, record)
	}
}

func TestQueueReplayRPCAnswersAToast(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1")}
	h := queueEnv(t, q).as(theAdmin)
	rr := rpc(h, "/admin/queue/_replay/j1", map[string]any{})
	if rr.Code != http.StatusNoContent || !strings.Contains(rr.Header().Get("X-Gofastr-Toast"), `"success"`) {
		t.Fatalf("RPC replay = %d %q", rr.Code, rr.Header().Get("X-Gofastr-Toast"))
	}
	q.replayErr = errors.New("db down: secret")
	body := mustStatus(t, rpc(h, "/admin/queue/_replay/j1", map[string]any{}), http.StatusInternalServerError)
	mustNotContain(t, body, "secret")
	mustContain(t, body, `"error"`)
}

func TestQueueReplayAllAuditsEachJob(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1", "j2", "j3")}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || !slices.Equal(q.replayed, []string{"j1", "j2", "j3"}) || q.statuses[len(q.statuses)-1] != "failed" || len(x.auditOps("queue")) != 3 {
		t.Fatalf("replay_all mismatch: replayed=%v statuses=%v ops=%v", q.replayed, q.statuses, x.auditOps("queue"))
	}
}

func TestReplayAllSkipsHeldKey(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1", "j2", "j3"), held: map[string]bool{"j2": true}}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-some" || !slices.Equal(q.replayed, []string{"j1", "j3"}) || len(x.auditOps("queue")) != 2 {
		t.Fatalf("replay_all held mismatch: replayed=%v ops=%v", q.replayed, x.auditOps("queue"))
	}
}

func TestReplayHeldKeyIsConflict(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1"), held: map[string]bool{"j1": true}}
	x := queueEnv(t, q)
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/j1", nil)) != "replay-duplicate" {
		t.Fatal("expected replay-duplicate")
	}
	mustStatus(t, rpc(x.as(theAdmin), "/admin/queue/_replay/j1", map[string]any{}), http.StatusConflict)
	if len(x.auditOps("queue")) != 0 {
		t.Fatalf("refused replay audited %v", x.auditOps("queue"))
	}
}

func TestReplayNoLongerFailedIsTranslated(t *testing.T) {
	const spanish = "Ese trabajo ya no está en estado fallido. No se puso nada en cola."
	cat := i18n.NewMapCatalog()
	cat.Set("es", "ui.admin.replayNothing", i18n.Message{Text: spanish})
	q := struct {
		*fakeQueue
		queue.ReplayReporter
	}{&fakeQueue{}, reporterFunc(func(context.Context, string) (bool, error) { return false, nil })}
	h := inSpanish(queueEnv(t, q).as(theAdmin), cat)
	mustContain(t, mustStatus(t, rpc(h, "/admin/queue/_replay/j1", map[string]any{}), http.StatusConflict), spanish)
	rr := post(h, "/admin/queue/_replay/j1", nil)
	if resultOf(t, rr) != "replay-nothing" {
		t.Fatal("expected replay-nothing")
	}
	mustContain(t, get(h, rr.Header().Get("Location")).Body.String(), spanish)
}

func TestQueueReplayWithoutReplayable(t *testing.T) {
	x := queueEnv(t, browseOnly{&fakeQueue{}})
	if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/j1", nil)) != "replay-unsupported" || len(x.auditOps("queue")) != 0 {
		t.Fatal("unexpected replay-unsupported behavior")
	}
}

func TestQueueUnwiredHasNoPage(t *testing.T) {
	h := setup(t, nil, Config{}, nil).as(theAdmin)
	mustStatus(t, get(h, "/admin/queue"), http.StatusNotFound)
	if rr := post(h, "/admin/queue/_replay/j1", nil); rr.Code != http.StatusNotFound && rr.Code != http.StatusMethodNotAllowed {
		t.Errorf("unwired replay = %d", rr.Code)
	}
	mustNotContain(t, get(h, "/admin").Body.String(), `href="/admin/queue"`)
}

func TestDashboardFailedJobsFigure(t *testing.T) {
	x := setup(t, nil, Config{Queue: &fakeQueue{jobs: failedJobs("j1", "j2"), stats: queue.JobStats{"failed": 2}}}, nil)
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Failed jobs", `href="/admin/queue?status=failed"`, "Needs a replay", "fui-stat-card__trend--down", `data-cui-poll-src="/admin/_metric/jobs"`)
	mustContain(t, dash[strings.Index(dash, "Needs attention"):], "/admin/queue/_replay/j1")
	mustNotContain(t, dash, ">Failed jobs</h2>")
	mustContain(t, get(x.as(theAdmin), "/admin/_metric/jobs").Body.String(), ">2<")
	mustStatus(t, get(x.as(aReader), "/admin/_metric/jobs"), http.StatusForbidden)
}

func TestQueueReplayRefusesUnstorableID(t *testing.T) {
	q := &fakeQueue{}
	x := queueEnv(t, q)
	for _, id := range []string{"a%FFb", "a%00b"} {
		if resultOf(t, post(x.as(theAdmin), "/admin/queue/_replay/"+id, nil)) != "bad-input" {
			t.Errorf("replay %s not bad-input", id)
		}
	}
	if len(q.replayed) != 0 || len(x.auditOps("queue")) != 0 {
		t.Fatalf("unstorable id reached queue/audit")
	}
}

type llenRedis struct{ *listRedis }

func (m llenRedis) LLen(_ context.Context, key string) (int64, error) {
	return int64(len(m.lists[key])), nil
}

func TestRedisQueueJobsPageCountsOnlyWithLLEN(t *testing.T) {
	for _, llen := range []bool{true, false} {
		t.Run(fmt.Sprintf("llen=%v", llen), func(t *testing.T) {
			ctx := context.Background()
			bare := &listRedis{lists: map[string][]string{}, hashes: map[string]map[string]string{}}
			var client queue.RedisClient = bare
			if llen {
				client = llenRedis{bare}
			}
			q := queue.NewRedisQueue(client, "jobs")
			t.Cleanup(func() { _ = q.Close() })
			for _, id := range []string{"j1", "j2"} {
				mustNoErr(t, q.Enqueue(ctx, queue.Job{ID: id, Type: "send.email", MaxAttempts: 1}))
				job, err := q.Dequeue(ctx)
				mustNoErr(t, err)
				mustNoErr(t, q.Nack(ctx, job))
			}
			body := get(queueEnv(t, q).as(theAdmin), "/admin/queue").Body.String()
			mustContain(t, body, `<tr id="j1"`, `<tr id="j2"`)
			if strings.Contains(body, `class="fui-seglinks__count"`) != llen || strings.Contains(body, "Replay 2 failed") != llen {
				t.Errorf("llen=%v count/replay mismatch", llen)
			}
		})
	}
}

var jobRowIDRe = regexp.MustCompile(`<tr id="(q[0-9])"`)

func jobIDsShown(body string) []string {
	var out []string
	for _, m := range jobRowIDRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestQueuePagesOlderJobs(t *testing.T) {
	q := newDBQueue(t, newDB(t))
	now := time.Now().UTC()
	for i, id := range []string{"q1", "q2", "q3", "q4", "q5"} {
		mustNoErr(t, q.Enqueue(context.Background(), queue.Job{ID: id, Type: "send.email", CreatedAt: now.Add(time.Duration(i) * time.Second), ScheduledAt: now.Add(time.Hour)}))
	}
	h := setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin)
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"status=pending", []string{"q5", "q4"}}, {"status=pending&p=2", []string{"q3", "q2"}},
		{"status=pending&p=3", []string{"q1"}}, {"status=pending&p=99", []string{"q1"}}, {"status=claimed&p=2", nil},
	} {
		if got := jobIDsShown(get(h, "/admin/queue?"+c.query).Body.String()); !slices.Equal(got, c.want) {
			t.Errorf("%s shows %v, want %v", c.query, got, c.want)
		}
	}
	next := regexp.MustCompile(`<a[^>]*href="([^"]*)"[^>]*>3</a>`).FindStringSubmatch(get(h, "/admin/queue?status=pending").Body.String())
	if next == nil {
		t.Fatal("missing page 3 link")
	}
	mustContain(t, html.UnescapeString(next[1]), "status=pending", "p=3")
}

func TestQueueKeepsPageWhenCountFails(t *testing.T) {
	q := &fakeQueue{jobs: []queue.Job{{ID: "q3", Status: "pending"}, {ID: "q2", Status: "pending"}, {ID: "q1", Status: "pending"}}, stats: queue.JobStats{"pending": 10}, statsErr: errors.New("counts unavailable")}
	body := get(setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin), "/admin/queue?status=pending&p=2").Body.String()
	if got := jobIDsShown(body); !slices.Equal(got, []string{"q1"}) {
		t.Errorf("page 2 shows %v", got)
	}
	mustContain(t, body, "Job counts and page navigation are unavailable.")
	mustNotContain(t, body, `class="fui-seglinks__count"`, `class="fui-pagination`)
}

func TestQueueReplayAllPassesOnePage(t *testing.T) {
	ids := []string{"j0", "j1", "j2", "j3", "j4"}
	q := &fakeQueue{jobs: failedJobs(ids...)}
	if resultOf(t, post(setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || !slices.Equal(q.replayed, ids) {
		t.Fatalf("replayed %v, want %v", q.replayed, ids)
	}
}

func TestQueueReplayAllStopsOnARepeat(t *testing.T) {
	q := &fakeQueue{jobs: failedJobs("j1", "j2"), ignoreOffset: true}
	if resultOf(t, post(setup(t, nil, Config{Queue: q, QueueListLimit: 2}, nil).as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || !slices.Equal(q.replayed, []string{"j1", "j2"}) {
		t.Fatalf("replayed %v", q.replayed)
	}
}

func TestQueueReplayAllIsBounded(t *testing.T) {
	ids := make([]string, maxReplayAll+3)
	for i := range ids {
		ids[i] = fmt.Sprintf("j%d", i)
	}
	q := &fakeQueue{jobs: failedJobs(ids...)}
	if resultOf(t, post(setup(t, nil, Config{Queue: q, QueueListLimit: 7}, nil).as(theAdmin), "/admin/queue/_replay_all", nil)) != "replayed-all" || len(q.replayed) != maxReplayAll {
		t.Fatalf("replayed %d, want %d", len(q.replayed), maxReplayAll)
	}
}

func TestQueueHugePageWithoutCountsShowsNoJobs(t *testing.T) {
	q := &fakeQueue{jobs: []queue.Job{{ID: "q2", Status: "pending"}, {ID: "q1", Status: "pending"}}, statsErr: errors.New("counts unavailable")}
	body := mustStatus(t, get(setup(t, nil, Config{Queue: q}, nil).as(theAdmin), fmt.Sprintf("/admin/queue?p=%d&limit=2", math.MaxInt/2+2)), http.StatusOK)
	if len(jobIDsShown(body)) != 0 {
		t.Errorf("huge page showed jobs")
	}
}

func TestQueueCountsUseLocale(t *testing.T) {
	assertQueueCountsUseLocale(t, queue.JobStats{"pending": 1234}, []string{"/admin/queue"}, ".fui-seglinks__count")
}

func assertQueueCountsUseLocale(t *testing.T, stats queue.JobStats, paths []string, selector string) {
	t.Helper()
	executable, ok := browserpath.Find()
	if !ok {
		t.Skip("Chrome required")
	}
	h := queueEnv(t, &fakeQueue{stats: stats}).as(theAdmin)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(i18n.WithContext(r.Context(), i18n.Locale{Tag: "ar-EG"})))
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(executable))), 30*time.Second)
	defer cancel()
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			var count string
			var image []byte
			mustNoErr(t, chromedp.Do(ctx, chromedp.Navigate(server.URL+path), chromedptest.Into(&count, chromedp.Text(chromedp.CSS(selector))), chromedptest.Into(&image, chromedp.FullScreenshot(90))))
			if out := os.Getenv("GOFASTR_TEST_SCREENSHOT"); out != "" {
				mustNoErr(t, os.WriteFile(out, image, 0600))
			}
			if count != "١٬٢٣٤" {
				t.Errorf("ar-EG count=%q, want ١٬٢٣٤", count)
			}
		})
	}
}

type rbacEnv struct {
	*env
	policy *access.RolePolicy
	store  *access.GrantStore
	mgr    *auth.AuthManager
	editor auth.User
}

func newRBACEnv(t *testing.T, cfg Config) *rbacEnv {
	t.Helper()
	ctx := context.Background()
	r := &rbacEnv{}
	r.env = setup(t, nil, cfg, func(x *env, c *Config) {
		r.policy = access.NewRolePolicy()
		_ = r.policy.Grant("admin", access.Wildcard)
		_ = r.policy.Grant("editor", "posts:read")
		_ = r.policy.Grant("support", "queue:read")
		r.store = access.NewGrantStore(x.db, r.policy)
		mustNoErr(t, r.store.EnsureSchema(ctx))
		users := auth.NewEntityUserStore(x.db, "users")
		mustNoErr(t, users.EnsureSchema(ctx))
		_, err := users.CreateUser(ctx, "admin@example.com", "$2a$10$hash", []string{"admin"})
		mustNoErr(t, err)
		r.editor, err = users.CreateUser(ctx, "editor@example.com", "$2a$10$hash", []string{"editor"})
		mustNoErr(t, err)
		r.mgr = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
		c.Policy, c.GrantStore, c.Auth = r.policy, r.store, r.mgr
	})
	return r
}

func (r *rbacEnv) rolesOf(id string) []string {
	r.t.Helper()
	u, err := r.mgr.UserStore().FindByID(context.Background(), id)
	mustNoErr(r.t, err)
	return u.GetRoles()
}

func canAs(p *access.RolePolicy, role string, perm access.Permission) bool {
	return access.Can(access.WithRoles(access.WithPolicy(context.Background(), p), []string{role}), perm)
}

func TestRolesPageListsGrants(t *testing.T) {
	mustContain(t, get(newRBACEnv(t, Config{}).as(theAdmin), "/admin/rbac/roles").Body.String(), "editor", "posts:read", `action="/admin/rbac/_grant"`, `action="/admin/rbac/_permissions"`)
}

func TestRolesGridMarksHeldPermissions(t *testing.T) {
	body := get(newRBACEnv(t, Config{}).as(theAdmin), "/admin/rbac/roles").Body.String()
	input := func(id string) string {
		m := regexp.MustCompile(`<input[^>]*id="` + id + `"[^>]*>`).FindString(body)
		if m == "" {
			t.Fatalf("no box %s", id)
		}
		return m
	}
	in0 := input("admin-grant-0-0")
	mustContain(t, in0, "checked", "disabled")
	mustNotContain(t, in0, "value=")
	in1 := input("admin-grant-1-0")
	mustContain(t, in1, "checked", `value="0:0"`)
	mustNotContain(t, in1, "disabled")
	in2 := input("admin-grant-1-1")
	mustNotContain(t, in2, "checked")
	mustContain(t, in2, `value="0:1"`)
	if !strings.Contains(body, `aria-label="editor holds posts:read"`) && !strings.Contains(body, ">editor holds posts:read<") {
		t.Error("box missing role/permission label")
	}
	mustContain(t, body, `name="role" type="hidden" value="editor"`, `name="role" type="hidden" value="support"`, `name="permission" type="hidden" value="queue:read"`)
	mustNotContain(t, body, `name="role" type="hidden" value="admin"`)
}

func TestRolesGridReadOnlyWithoutStore(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.b.cfg.GrantStore = nil
	body := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	mustNotContain(t, body, "/rbac/_permissions", "/rbac/_grant")
	for _, in := range regexp.MustCompile(`<input[^>]*name="grant"[^>]*>`).FindAllString(body, -1) {
		mustContain(t, in, "disabled")
	}
}

func TestRolesPageOffersDeclaredCapabilities(t *testing.T) {
	r := newRBACEnv(t, Config{})
	free := get(r.as(theAdmin), "/admin/rbac/roles").Body.String()
	mustContain(t, free, `name="permission"`)
	mustNotContain(t, free, `<select`)
	r.policy.Register("posts:read", "posts:write")
	_ = r.store.Grant(context.Background(), "editor", "legacy:dead")
	mustContain(t, get(r.as(theAdmin), "/admin/rbac/roles").Body.String(), `<select`, `value="posts:write"`, "legacy:dead", "Not declared")
}

func TestGrantUpdatesPolicyAndAudits(t *testing.T) {
	r := newRBACEnv(t, Config{})
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", url.Values{"role": {"editor"}, "permission": {"posts:write"}})) != "granted" || !canAs(r.policy, "editor", "posts:write") {
		t.Fatal("grant failed")
	}
	var actor, record string
	mustNoErr(t, r.db.QueryRow(`SELECT actor_id, record_id FROM audit_log WHERE entity = 'access' AND op = 'grant'`).Scan(&actor, &record))
	if actor != theAdmin.id || record != "editor" {
		t.Fatalf("audit = %s/%s", actor, record)
	}
}

func TestPermissionsSaveAppliesChangedBoxes(t *testing.T) {
	r := newRBACEnv(t, Config{})
	_ = r.policy.Grant("admin", "posts:write")
	vals := url.Values{"role": {"editor", "admin"}, "permission": {"posts:read", "posts:write"}, "grant": {"0:1"}}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)) != "permissions-saved" {
		t.Fatal("save failed")
	}
	if canAs(r.policy, "editor", "posts:read") || !canAs(r.policy, "editor", "posts:write") || !slices.Equal(r.policy.PermissionsOf("admin"), []access.Permission{access.Wildcard, "posts:write"}) || !canAs(r.policy, "support", "queue:read") || !slices.Equal(r.auditOps("access"), []string{"revoke", "grant"}) {
		t.Fatal("grid save state mismatch")
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)) != "permissions-saved" || len(r.auditOps("access")) != 2 {
		t.Error("unchanged save mutated audit")
	}
}

func TestPermissionsSaveRefusesBadInput(t *testing.T) {
	r := newRBACEnv(t, Config{})
	for _, vals := range []url.Values{
		{"permission": {"posts:read"}}, {"role": {"editor"}}, {"role": {"editor", "editor"}, "permission": {"posts:read"}},
		{"role": {"editor", " "}, "permission": {"posts:read"}}, {"role": {"editor"}, "permission": {"posts:read"}, "grant": {"1:0"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"0:-1"}}, {"role": {"editor"}, "permission": {"posts:read"}, "grant": {"0"}},
		{"role": {"editor"}, "permission": {"posts:read"}, "grant": {"a:b"}},
	} {
		if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)); got != "bad-input" {
			t.Errorf("%v: %q", vals, got)
		}
	}
	many := url.Values{}
	for i := range 100 {
		many.Add("role", "r"+strconv.Itoa(i))
	}
	for i := range maxGridCells/100 + 1 {
		many.Add("permission", "p:"+strconv.Itoa(i))
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", many)) != "bad-input" || !canAs(r.policy, "editor", "posts:read") {
		t.Error("cell cap check failed")
	}
}

func TestGrantRefusesBadInput(t *testing.T) {
	r := newRBACEnv(t, Config{})
	for _, vals := range []url.Values{{"role": {"editor"}}, {"permission": {"x:y"}}, {"role": {" "}, "permission": {"x:y"}}} {
		if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", vals)) != "bad-input" {
			t.Errorf("%v not bad-input", vals)
		}
	}
	mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": 7, "permission": "x:y"}), http.StatusBadRequest)
	mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "posts:write", "note": map[string]any{"x": 1}}), http.StatusBadRequest)
	if canAs(r.policy, "editor", "posts:write") {
		t.Error("refused post granted permission")
	}
}

func TestGrantStrictTypoIsRefused(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.policy.StrictCapabilities()
	r.policy.Register("teams:admin")
	mustContain(t, mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "temas:admin"}), http.StatusBadRequest), "not one the app declares")
}

func TestGrantUnderWildcardRevokeIsRefused(t *testing.T) {
	r := newRBACEnv(t, Config{})
	r.policy.Register("teams:read", "teams:write")
	mustNoErr(t, r.store.Revoke(context.Background(), "editor", "teams:*"))
	mustContain(t, mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": "teams:read"}), http.StatusConflict), "wildcard revocation")
	if canAs(r.policy, "editor", "teams:read") {
		t.Fatal("refused grant reached policy")
	}
	vals := url.Values{"role": {"editor"}, "permission": {"posts:read", "teams:read"}, "grant": {"0:1"}}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_permissions", vals)) != "revoked-by-wildcard" || !canAs(r.policy, "editor", "posts:read") || len(r.auditOps("access")) != 0 {
		t.Fatal("wildcard revoke grid refusal mismatch")
	}
}

func TestGrantRevokeRequireCallerTier(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "support", "permission": "queue:read"}), http.StatusNoContent)
	for _, perm := range []string{string(access.Wildcard), "users:delete"} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "support", "permission": perm}), http.StatusForbidden)
	}
	if slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard) {
		t.Fatal("SECURITY: support holds Wildcard")
	}
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{"role": "editor", "permission": "posts:read"}), http.StatusForbidden)
	if !canAs(r.policy, "editor", "posts:read") {
		t.Error("SECURITY: revoked outside tier")
	}
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{"role": "editor", "permission": []any{"queue:read", "users:delete"}, "grant": []any{"0:0", "0:1"}}), http.StatusForbidden)
	if canAs(r.policy, "editor", "queue:read") {
		t.Error("SECURITY: partial grid save applied")
	}
	refused := 0
	for _, op := range r.auditOps("access") {
		if strings.HasSuffix(op, "-refused") {
			refused++
		}
	}
	if refused != 4 {
		t.Errorf("audited %d refusals, want 4", refused)
	}
}

func TestTierIgnoresContextRoles(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	inner := r.as(roleUser{id: "sup-1", roles: []string{"support"}})
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		inner.ServeHTTP(w, req.WithContext(access.WithRoles(req.Context(), []string{"admin"})))
	})
	mustStatus(t, rpc(h, "/admin/rbac/_grant", map[string]any{"role": "support", "permission": string(access.Wildcard)}), http.StatusForbidden)
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "ctx@example.com", "$2a$10$hash", nil)
	mustNoErr(t, err)
	mustStatus(t, rpc(h, "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "user,admin"}), http.StatusForbidden)
	if slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard) || slices.Contains(r.rolesOf(fresh.GetID()), "admin") {
		t.Fatal("SECURITY: refused change written")
	}
}

func TestUsersPageListsRoles(t *testing.T) {
	var asked []string
	r := newRBACEnv(t, Config{EffectiveRoles: func(_ context.Context, id string) []access.RoleWithOrigin {
		asked = append(asked, id)
		return []access.RoleWithOrigin{{Role: "org-admin", Origin: "resolved"}}
	}})
	body := get(r.as(theAdmin), "/admin/rbac/users").Body.String()
	mustContain(t, body, "editor@example.com", "editor (direct)", "org-admin (resolved)", `action="/admin/rbac/_assign"`)
	if len(asked) == 0 || !regexp.MustCompile(`<details[^>]*id="admin-roles-edit-[^"]+"[^>]*>\s*<summary[^>]*>[\s\S]*?Edit roles[\s\S]*?action="/admin/rbac/_assign"`).MatchString(body) {
		t.Error("users page roles/edit dropdown mismatch")
	}
	mustNotContain(t, get(newRBACEnv(t, Config{}).as(theAdmin), "/admin/rbac/users").Body.String(), "(direct)")
}

func TestAssignSetsRoles(t *testing.T) {
	r := newRBACEnv(t, Config{})
	id := r.editor.GetID()
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {id}, "selected_roles": {"editor"}, "roles": {"support,editor"}})) != "roles-saved" || !slices.Equal(r.rolesOf(id), []string{"editor", "support"}) {
		t.Fatal("assign failed")
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {id}})) != "roles-saved" || len(r.rolesOf(id)) != 0 || !slices.Equal(r.auditOps("access"), []string{"assign-roles", "assign-roles"}) {
		t.Fatal("clear failed")
	}
	if resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"roles": {"editor"}})) != "bad-input" {
		t.Fatal("no user_id not bad-input")
	}
}

func TestAssignKeepsCommaInRoleCheckbox(t *testing.T) {
	r := newRBACEnv(t, Config{})
	const role = "billing,read"
	u, err := r.mgr.UserStore().CreateUser(context.Background(), "billing@example.com", "$2a$10$hash", []string{role})
	mustNoErr(t, err)
	h := r.as(theAdmin)
	checkbox := regexp.MustCompile(`<input[^>]*value="billing,read"[^>]*>`).FindString(get(h, "/admin/rbac/users").Body.String())
	field := regexp.MustCompile(`\bname="([^"]+)"`).FindStringSubmatch(checkbox)
	if field == nil || !strings.Contains(checkbox, `type="checkbox"`) || !strings.Contains(checkbox, " checked") {
		t.Fatal("missing checked checkbox")
	}
	if resultOf(t, post(h, "/admin/rbac/_assign", url.Values{"user_id": {u.GetID()}, field[1]: {role}})) != "roles-saved" || !slices.Equal(r.rolesOf(u.GetID()), []string{role}) {
		t.Fatal("comma role save failed")
	}
}

func TestAssignAndGrantChangesHonorDeciderDeny(t *testing.T) {
	for _, c := range []struct {
		name, path string
		data       map[string]any
		before     []string
	}{
		{"assign", "_assign", map[string]any{"roles": "editor"}, nil},
		{"remove", "_assign", map[string]any{"roles": ""}, []string{"editor"}},
		{"grant", "_grant", map[string]any{"role": "support", "permission": "posts:read"}, nil},
		{"revoke", "_permissions", map[string]any{"role": "editor", "permission": "posts:read"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRBACEnv(t, Config{})
			id := r.editor.GetID()
			mustNoErr(t, r.mgr.SetUserRoles(context.Background(), id, c.before))
			h := r.asAdminDeciding(func(p access.Permission) access.Decision {
				if p == "posts:read" {
					return access.DecisionDeny
				}
				return access.DecisionAbstain
			})
			c.data["user_id"] = id
			mustStatus(t, rpc(h, "/admin/rbac/"+c.path, c.data), http.StatusForbidden)
			if !slices.Equal(r.rolesOf(id), c.before) || canAs(r.policy, "support", "posts:read") || !canAs(r.policy, "editor", "posts:read") {
				t.Error("denied change mutated RBAC state")
			}
		})
	}
}

func (r *rbacEnv) asAdminDeciding(decide func(access.Permission) access.Decision) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := access.WithDecider(req.Context(), func(_ context.Context, _ []string, p access.Permission, _ access.Ref) access.Decision {
			return decide(p)
		})
		r.as(theAdmin).ServeHTTP(w, req.WithContext(ctx))
	})
}

func voteOnWildcard(vote access.Decision) func(access.Permission) access.Decision {
	return func(p access.Permission) access.Decision {
		switch p {
		case access.Wildcard:
			return vote
		case "posts:read":
			return access.DecisionDeny
		default:
			return access.DecisionAbstain
		}
	}
}

var wildcardVotes = []struct {
	name string
	vote access.Decision
	want int
}{
	{"abstain", access.DecisionAbstain, http.StatusForbidden},
	{"deny", access.DecisionDeny, http.StatusForbidden},
	{"allow", access.DecisionAllow, http.StatusNoContent},
}

func TestWildcardRoleChangesRequireDeciderAllow(t *testing.T) {
	const wildcardRole = "platform"
	for _, change := range []struct {
		name          string
		before, after []string
	}{{"assign", nil, []string{wildcardRole}}, {"remove", []string{wildcardRole}, nil}} {
		for _, decision := range wildcardVotes {
			t.Run(change.name+"/"+decision.name, func(t *testing.T) {
				r := newRBACEnv(t, Config{})
				mustNoErr(t, r.policy.Grant(wildcardRole, access.Wildcard))
				id := r.editor.GetID()
				mustNoErr(t, r.mgr.SetUserRoles(t.Context(), id, change.before))
				mustStatus(t, rpc(r.asAdminDeciding(voteOnWildcard(decision.vote)), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": strings.Join(change.after, ",")}), decision.want)
				want := change.before
				if decision.vote == access.DecisionAllow {
					want = change.after
				}
				if !slices.Equal(r.rolesOf(id), want) {
					t.Errorf("roles = %v, want %v", r.rolesOf(id), want)
				}
			})
		}
	}
}

func TestWildcardGrantRequiresDeciderAllow(t *testing.T) {
	for _, route := range []struct {
		path   string
		fields map[string]any
	}{
		{"/admin/rbac/_grant", map[string]any{"role": "support", "permission": "*"}},
		{"/admin/rbac/_permissions", map[string]any{"role": "support", "permission": []any{"queue:read", "*"}, "grant": []any{"0:0", "0:1"}}},
	} {
		for _, decision := range wildcardVotes {
			t.Run(route.path+"/"+decision.name, func(t *testing.T) {
				r := newRBACEnv(t, Config{})
				mustStatus(t, rpc(r.asAdminDeciding(voteOnWildcard(decision.vote)), route.path, route.fields), decision.want)
				if slices.Contains(r.policy.PermissionsOf("support"), access.Wildcard) != (decision.vote == access.DecisionAllow) {
					t.Errorf("wildcard grant mismatch for %s", decision.name)
				}
			})
		}
	}
}

func TestRoleAssignmentConflictsWithInterveningRevocation(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	targetID := r.editor.GetID()
	mustNoErr(t, r.mgr.SetUserRoles(t.Context(), targetID, []string{"admin"}))
	support, operator := roleUser{id: "support-1", roles: []string{"support"}}, roleUser{id: theAdmin.id, roles: []string{"admin", "support"}}
	revoked := false
	h := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := access.WithDecider(req.Context(), func(_ context.Context, _ []string, p access.Permission, _ access.Ref) access.Decision {
			if p == "queue:read" && !revoked {
				mustStatus(t, rpc(r.as(operator), "/admin/rbac/_assign", map[string]any{"user_id": targetID, "roles": ""}), http.StatusNoContent)
				revoked = true
			}
			return access.DecisionAbstain
		})
		r.as(support).ServeHTTP(w, req.WithContext(ctx))
	})
	mustStatus(t, rpc(h, "/admin/rbac/_assign", map[string]any{"user_id": targetID, "roles": "admin,support"}), http.StatusConflict)
	if !revoked || len(r.rolesOf(targetID)) != 0 || !slices.Equal(r.auditOps("access"), []string{"assign-roles"}) {
		t.Fatal("intervening revocation conflict mismatch")
	}
}

func TestAssignKeepsPaddedUserID(t *testing.T) {
	r := newRBACEnv(t, Config{})
	id := r.editor.GetID()
	before := r.rolesOf(id)
	post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {" " + id + " "}, "roles": {"support"}})
	if !slices.Equal(r.rolesOf(id), before) || resultOf(t, post(r.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {"  "}, "roles": {"editor"}})) != "bad-input" {
		t.Fatal("padded/blank user_id check failed")
	}
}

func TestAssignRequiresCallerTier(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "fresh@example.com", "$2a$10$hash", nil)
	mustNoErr(t, err)
	id := fresh.GetID()
	mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": "user,support"}), http.StatusNoContent)
	for _, roles := range []any{"user,support,admin", []any{"user", "support", "editor"}} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": id, "roles": roles}), http.StatusForbidden)
	}
	if !slices.Equal(r.rolesOf(id), []string{"user", "support"}) || !slices.Equal(r.auditOps("access"), []string{"assign-roles", "assign-roles-refused", "assign-roles-refused"}) {
		t.Fatal("tier check mismatch")
	}
}

var wildSupport = roleUser{id: "top-1", roles: []string{"support", "admin"}}

func TestAssignRefusesStrippingHigherRoles(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	top, _, err := r.mgr.UserStore().FindByEmail(context.Background(), "admin@example.com")
	mustNoErr(t, err)
	for _, c := range []struct {
		id, roles string
		want      []string
	}{{r.editor.GetID(), "", []string{"editor"}}, {top.GetID(), "support", []string{"admin"}}} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": c.id, "roles": c.roles}), http.StatusForbidden)
		if !slices.Equal(r.rolesOf(c.id), c.want) {
			t.Errorf("SECURITY: roles of %s mutated", c.id)
		}
	}
	mustStatus(t, rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": r.editor.GetID(), "roles": ""}), http.StatusNoContent)
	mustStatus(t, rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": "nobody", "roles": "support"}), http.StatusBadRequest)
}

func TestAssignRefusesPermissionlessRole(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	support := roleUser{id: "sup-1", roles: []string{"support"}}
	_ = r.policy.Grant("auditor")
	fresh, err := r.mgr.UserStore().CreateUser(context.Background(), "fresh@example.com", "$2a$10$hash", []string{"support"})
	mustNoErr(t, err)
	for _, role := range []string{"billing-admin", "auditor"} {
		mustStatus(t, rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "support," + role}), http.StatusForbidden)
	}
	if !slices.Equal(r.rolesOf(fresh.GetID()), []string{"support"}) {
		t.Fatal("SECURITY: roles mutated")
	}
	mustStatus(t, rpc(r.as(wildSupport), "/admin/rbac/_assign", map[string]any{"user_id": fresh.GetID(), "roles": "support,billing-admin"}), http.StatusNoContent)
}

func TestRBACUnwiredHasNoPages(t *testing.T) {
	h := setup(t, nil, Config{}, nil).as(theAdmin)
	for _, p := range []string{"/admin/rbac/roles", "/admin/rbac/users"} {
		mustStatus(t, get(h, p), http.StatusNotFound)
	}
	for _, p := range []string{"/admin/rbac/_grant", "/admin/rbac/_permissions", "/admin/rbac/_assign"} {
		if rr := post(h, p, url.Values{"role": {"a"}}); rr.Code == http.StatusSeeOther || rr.Code == http.StatusNoContent {
			t.Errorf("unwired %s = %d", p, rr.Code)
		}
	}
}

func TestWildcardHolderMayRevokeAnyPermission(t *testing.T) {
	p := access.NewRolePolicy()
	_ = p.Grant("admin", access.Wildcard, "posts:write")
	if c, lost := (&Battery{cfg: Config{Policy: p}}).ownPermissionLost(handler.SetUser(context.Background(), theAdmin), []grantChange{{role: "admin", perm: "posts:write"}}); lost {
		t.Errorf("Wildcard holder refused revoking %s", c.perm)
	}
}

func TestIDlessAdminIsAuditedAsUnknown(t *testing.T) {
	if got := adminActorID(handler.SetUser(context.Background(), "a user with no id")); got != "unknown" {
		t.Errorf("adminActorID = %q", got)
	}
}

func TestSubAdminCannotEscalatePermissionlessRoleViaGrantThenAssign(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	supUser, err := r.mgr.UserStore().CreateUser(context.Background(), "sup@example.com", "$2a$10$hash", []string{"support"})
	if err != nil {
		t.Fatal(err)
	}
	support := roleUser{id: supUser.GetID(), roles: []string{"support"}}
	if rr := rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "billing-admin", "permission": "queue:read"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support granted held permission onto permissionless role billing-admin: %d %s", rr.Code, rr.Body.String())
	}
	if len(r.policy.PermissionsOf("billing-admin")) != 0 {
		t.Fatalf("SECURITY: billing-admin gained permissions: %v", r.policy.PermissionsOf("billing-admin"))
	}
	if rr := rpc(r.as(support), "/admin/rbac/_assign", map[string]any{"user_id": supUser.GetID(), "roles": "support,billing-admin"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support self-assigned billing-admin: %d %s", rr.Code, rr.Body.String())
	}
	if slices.Contains(r.rolesOf(supUser.GetID()), "billing-admin") {
		t.Fatal("SECURITY: support acquired billing-admin role")
	}
	var diff string
	if err := r.db.QueryRow(`SELECT diff FROM audit_log WHERE entity = 'access' AND op = 'grant-refused' AND record_id = 'billing-admin'`).Scan(&diff); err != nil {
		t.Fatalf("missing grant-refused audit row for billing-admin: %v", err)
	}
	if !strings.Contains(diff, "refused_role") {
		t.Errorf("grant-refused audit diff = %q, want refused_role", diff)
	}
}

func TestSubAdminCannotMutateHigherTierRoleWithSharedPermission(t *testing.T) {
	r := newRBACEnv(t, Config{AdminRole: "support"})
	if err := r.policy.Grant("support", "queue:write"); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Grant("ops-lead", "queue:read", "users:delete"); err != nil {
		t.Fatal(err)
	}
	support := roleUser{id: "sup-1", roles: []string{"support"}}

	if rr := rpc(r.as(support), "/admin/rbac/_grant", map[string]any{"role": "ops-lead", "permission": "queue:write"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support granted permission onto higher-tier role ops-lead: %d %s", rr.Code, rr.Body.String())
	}
	if rr := rpc(r.as(support), "/admin/rbac/_permissions", map[string]any{"role": "ops-lead", "permission": "queue:read"}); rr.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: support revoked shared permission from higher-tier role ops-lead: %d %s", rr.Code, rr.Body.String())
	}
	if !canAs(r.policy, "ops-lead", "queue:read") || canAs(r.policy, "ops-lead", "queue:write") {
		t.Fatalf("SECURITY: higher-tier role ops-lead was mutated: %v", r.policy.PermissionsOf("ops-lead"))
	}
	if ops := r.auditOps("access"); !slices.Equal(ops, []string{"grant-refused", "revoke-refused"}) {
		t.Errorf("audit ops = %v, want [grant-refused revoke-refused]", ops)
	}
}

func TestPermissionCheckAsksDecider(t *testing.T) {
	p := access.NewRolePolicy()
	_ = p.Grant("admin", access.Wildcard)
	b := &Battery{cfg: Config{Policy: p}}
	ctx := access.WithDecider(handler.SetUser(context.Background(), theAdmin), func(_ context.Context, _ []string, c access.Permission, _ access.Ref) access.Decision {
		if c == modulesManage {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	})
	if b.callerHoldsPermission(ctx, modulesManage) || !b.callerHoldsPermission(ctx, "posts:write") {
		t.Error("Decider deny/abstain mismatch")
	}
	allow := func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionAllow
	}
	if (&Battery{cfg: Config{Policy: access.NewRolePolicy()}}).callerHoldsPermission(access.WithDecider(handler.SetUser(context.Background(), theAdmin), allow), modulesManage) {
		t.Error("Decider allow bypassed empty policy")
	}
}

func TestAssignRefusesOwnAdminRemoval(t *testing.T) {
	r := newRBACEnv(t, Config{})
	stored, _, err := r.mgr.UserStore().FindByEmail(context.Background(), "admin@example.com")
	mustNoErr(t, err)
	self := roleUser{id: stored.GetID(), roles: []string{"admin"}}
	if resultOf(t, post(r.as(self), "/admin/rbac/_assign", url.Values{"user_id": {self.id}, "roles": {"editor"}})) != "own-admin-refused" || !slices.Equal(r.rolesOf(self.id), []string{"admin"}) || !slices.Equal(r.auditOps("access"), []string{"assign-roles-refused"}) {
		t.Fatal("self-demotion refusal failed")
	}
	if resultOf(t, post(r.as(self), "/admin/rbac/_assign", url.Values{"user_id": {self.id}, "roles": {"admin,editor"}})) != "roles-saved" {
		t.Fatal("self-assign keeping admin failed")
	}
	if resultOf(t, post(r.as(roleUser{id: "admin-2", roles: []string{"admin"}}), "/admin/rbac/_assign", url.Values{"user_id": {self.id}, "roles": {"editor"}})) != "roles-saved" {
		t.Fatal("other admin removal failed")
	}
}

func TestRevokeRefusesOwnLastPermission(t *testing.T) {
	r := newRBACEnv(t, Config{})
	ctx := context.Background()
	r.policy.Revoke("admin", access.Wildcard)
	_ = r.policy.Grant("admin", "posts:read", "queue:read")
	mustNoErr(t, r.store.LoadInto(ctx, r.policy))
	stored, _, err := r.mgr.UserStore().FindByEmail(ctx, "admin@example.com")
	mustNoErr(t, err)
	self := roleUser{id: stored.GetID(), roles: []string{"admin"}}
	grid := url.Values{"role": {"admin"}, "permission": {"posts:read", "queue:read"}, "grant": {"0:0"}}
	if resultOf(t, post(r.as(self), "/admin/rbac/_permissions", grid)) != "own-permission-refused" || !canAs(r.policy, "admin", "queue:read") {
		t.Fatal("own last permission revoke refusal failed")
	}
	mustNoErr(t, r.store.LoadInto(ctx, r.policy))
	if !canAs(r.policy, "admin", "queue:read") || !slices.Equal(r.auditOps("access"), []string{"revoke-refused"}) {
		t.Fatal("refused revoke left tombstone or bad audit")
	}
	_ = r.policy.Grant("support", "queue:read")
	if resultOf(t, post(r.as(roleUser{id: self.id, roles: []string{"admin", "support"}}), "/admin/rbac/_permissions", grid)) != "permissions-saved" {
		t.Fatal("covered revoke failed")
	}
}

func TestRBACRefusesUnstorableNames(t *testing.T) {
	for _, op := range []string{"_grant", "_permissions"} {
		for _, field := range []string{"role", "permission"} {
			for _, invalid := range []string{"prefix\x00suffix", "invalid\xff", "truncated\xc3"} {
				t.Run(op+"/"+field+"/"+url.QueryEscape(invalid), func(t *testing.T) { checkRBACUnstorable(t, op, field, invalid) })
			}
		}
	}
	w := newRBACEnv(t, Config{})
	rr := rpc(w.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "new\x00role", "permission": "posts:read"})
	mustStatus(t, rr, http.StatusBadRequest)
	var refusal struct {
		Fields map[string]string `json:"fields"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &refusal); err != nil || refusal.Fields["role"] == "" {
		t.Errorf("RPC missing keyed role refusal")
	}
	for _, invalid := range []string{"role\x00suffix", "bad\xff", "short\xc3"} {
		before := w.rolesOf(w.editor.GetID())
		if resultOf(t, post(w.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {w.editor.GetID()}, "roles": {"support", invalid}})) != "bad-input" || !reflect.DeepEqual(before, w.rolesOf(w.editor.GetID())) {
			t.Errorf("accepted unstorable role %q", invalid)
		}
	}
}

func checkRBACUnstorable(t *testing.T, op, field, invalid string) {
	w := newRBACEnv(t, Config{})
	before := w.policy.Snapshot()
	vals := url.Values{"role": {"editor"}, "permission": {"posts:read"}}
	if op == "_permissions" {
		vals["role"], vals["permission"] = []string{"editor", "support"}, []string{"posts:read", "queue:read"}
	}
	vals[field][len(vals[field])-1] = invalid
	if resultOf(t, post(w.as(theAdmin), "/admin/rbac/"+op, vals)) != "bad-input" || !reflect.DeepEqual(before, w.policy.Snapshot()) || len(w.auditOps("access")) != 0 {
		t.Errorf("accepted unstorable %s", field)
	}
}

type assignLookupStore struct {
	auth.UserStore
	lookups int
}

func (s *assignLookupStore) FindByID(ctx context.Context, id string) (auth.User, error) {
	s.lookups++
	if !textsafe.Storable(id) {
		return nil, errors.New("unstorable identifier reached storage")
	}
	return s.UserStore.FindByID(ctx, id)
}

func TestAssignRefusesUnstorableID(t *testing.T) {
	w := newRBACEnv(t, Config{})
	store := &assignLookupStore{UserStore: w.mgr.UserStore()}
	w.mgr.SetUserStore(store)
	before := w.rolesOf(w.editor.GetID())
	for _, invalid := range []string{"id\x00tail", "id\xff", "id\xe2\x82"} {
		lookups := store.lookups
		if resultOf(t, post(w.as(theAdmin), "/admin/rbac/_assign", url.Values{"user_id": {invalid}, "roles": {"support"}})) != "bad-input" {
			t.Errorf("id %q not bad-input", invalid)
		}
		if invalid == "id\x00tail" {
			rr := rpc(w.as(theAdmin), "/admin/rbac/_assign", map[string]any{"user_id": invalid, "roles": "support"})
			var refusal struct {
				Fields map[string]string `json:"fields"`
			}
			if err := json.Unmarshal(rr.Body.Bytes(), &refusal); err != nil || rr.Code != http.StatusBadRequest || refusal.Fields["user_id"] == "" {
				t.Errorf("RPC user_id 400 mismatch")
			}
		}
		if store.lookups != lookups {
			t.Error("unstorable id reached FindByID")
		}
	}
	if !reflect.DeepEqual(before, w.rolesOf(w.editor.GetID())) || len(w.auditOps("access")) != 0 {
		t.Error("invalid id mutated roles/audit")
	}
}

var userRowRe = regexp.MustCompile(`<tr id="[^"]+" role="row"><td data-label="User" role="cell">([^<]+)</td>`)

func usersShown(body string) []string {
	var out []string
	for _, m := range userRowRe.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

func TestUsersHugePageOffsetStays(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/admin/rbac/users?limit=500&p="+strconv.Itoa(math.MaxInt), nil)
	if opts, _ := listUsersOpts(r.URL.Query()); opts.Offset < 0 {
		t.Errorf("negative offset %d", opts.Offset)
	}
}

func TestUsersPageClampsLimit(t *testing.T) {
	opts, page := listUsersOpts(httptest.NewRequest(http.MethodGet, "/admin/rbac/users?limit=501&p=2", nil).URL.Query())
	if opts.Limit != 500 || opts.Offset != 500 || page != 2 {
		t.Errorf("paging = %+v page=%d", opts, page)
	}
}

func TestUsersPagePagesAccounts(t *testing.T) {
	r := newRBACEnv(t, Config{})
	lister := r.mgr.UserStore().(interface {
		CreateUser(context.Context, string, string, []string) (auth.User, error)
	})
	for _, email := range []string{"c@example.com", "d@example.com", "e@example.com"} {
		_, err := lister.CreateUser(context.Background(), email, "$2a$10$hash", nil)
		mustNoErr(t, err)
	}
	var seen []string
	for _, c := range []struct {
		query string
		n     int
	}{{"limit=2", 2}, {"limit=2&p=2", 2}, {"limit=2&p=3", 1}} {
		got := usersShown(get(r.as(theAdmin), "/admin/rbac/users?"+c.query).Body.String())
		if len(got) != c.n {
			t.Errorf("%s shows %v", c.query, got)
		}
		seen = append(seen, got...)
	}
	slices.Sort(seen)
	if !slices.Equal(seen, []string{"admin@example.com", "c@example.com", "d@example.com", "e@example.com", "editor@example.com"}) {
		t.Errorf("seen = %v", seen)
	}
	last := usersShown(get(r.as(theAdmin), "/admin/rbac/users?limit=2&p=3").Body.String())
	for _, p := range []string{"99", strconv.Itoa(math.MaxInt)} {
		if !slices.Equal(usersShown(get(r.as(theAdmin), "/admin/rbac/users?limit=2&p="+p).Body.String()), last) {
			t.Errorf("page %s mismatch", p)
		}
	}
	link := regexp.MustCompile(`<a[^>]*href="([^"]*)"[^>]*>3</a>`).FindStringSubmatch(get(r.as(theAdmin), "/admin/rbac/users?limit=2").Body.String())
	if link == nil {
		t.Fatal("missing page 3 link")
	}
	mustContain(t, html.UnescapeString(link[1]), "limit=2", "p=3")
}

func TestUsersLimitIsBounded(t *testing.T) {
	for raw, want := range map[string]int{"": usersPageSize, "0": usersPageSize, "501": 500, "500": 500, "7": 7} {
		if opts, _ := listUsersOpts(url.Values{"limit": {raw}}); opts.Limit != want {
			t.Errorf("?limit=%s = %d, want %d", raw, opts.Limit, want)
		}
	}
}

type savedViewsEnv struct {
	*env
	store entityui.SavedViewStore
}

func newSavedViewsEnv(t *testing.T) *savedViewsEnv {
	t.Helper()
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, SavedViews: true}, nil)
	if x.b.SavedViews() == nil {
		t.Fatal("SavedViews nil")
	}
	return &savedViewsEnv{env: x, store: x.b.SavedViews()}
}

func ownerCtx(id, ten string) context.Context {
	ctx := context.Background()
	if id != "" {
		ctx = handler.SetUser(ctx, roleUser{id: id})
	}
	if ten != "" {
		ctx = tenant.SetTenantID(ctx, ten)
	}
	return ctx
}

func mustCreateView(t *testing.T, ctx context.Context, s entityui.SavedViewStore, name string) entityui.SavedView {
	t.Helper()
	v, err := s.Create(ctx, entityui.SavedView{Entity: "posts", Name: name, Filter: "status = published"})
	mustNoErr(t, err)
	return v
}

func TestSavedViewsOwnerIsolation(t *testing.T) {
	x := newSavedViewsEnv(t)
	mine, other := mustCreateView(t, ownerCtx("u1", ""), x.store, "Mine"), mustCreateView(t, ownerCtx("u2", ""), x.store, "Theirs")
	u1 := ownerCtx("u1", "")
	views, err := x.store.List(u1, "posts")
	mustNoErr(t, err)
	for _, v := range views {
		if v.ID == other.ID {
			t.Fatal("SECURITY: u1 listed u2's view")
		}
	}
	if _, err := x.store.Get(u1, "posts", other.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: u1 Get u2's view = %v", err)
	}
	if err := x.store.Delete(u1, "posts", other.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: u1 Delete u2's view = %v", err)
	}
	_, err = x.store.Get(ownerCtx("u2", ""), "posts", other.ID)
	mustNoErr(t, err)
	_, err = x.store.Get(u1, "posts", mine.ID)
	mustNoErr(t, err)
}

func TestSavedViewsTenantIsolation(t *testing.T) {
	x := newSavedViewsEnv(t)
	home := mustCreateView(t, ownerCtx("u1", "t1"), x.store, "Home")
	peer := ownerCtx("u1", "t2")
	views, err := x.store.List(peer, "posts")
	mustNoErr(t, err)
	if len(views) != 0 {
		t.Fatalf("SECURITY: t2 listed t1's views")
	}
	if _, err := x.store.Get(peer, "posts", home.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: t2 read t1's view: %v", err)
	}
	if err := x.store.Delete(peer, "posts", home.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("SECURITY: t2 deleted t1's view: %v", err)
	}
	_, err = x.store.Get(ownerCtx("u1", "t1"), "posts", home.ID)
	mustNoErr(t, err)
}

func TestSavedViewsRefuseNoUser(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := context.Background()
	if _, err := x.store.List(ctx, "posts"); err == nil {
		t.Error("SECURITY: List ran without user")
	}
	if _, err := x.store.Get(ctx, "posts", "any"); err == nil {
		t.Error("SECURITY: Get ran without user")
	}
	if _, err := x.store.Create(ctx, entityui.SavedView{Entity: "posts", Name: "X"}); err == nil {
		t.Error("SECURITY: Create ran without user")
	}
	if err := x.store.Delete(ctx, "posts", "any"); err == nil {
		t.Error("SECURITY: Delete ran without user")
	}
}

func TestSavedViewsCapPerOwnerEntity(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := ownerCtx("u1", "")
	for i := range entityui.SavedViewCap {
		mustCreateView(t, ctx, x.store, "view-"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	if _, err := x.store.Create(ctx, entityui.SavedView{Entity: "posts", Name: "one too many"}); !errors.Is(err, entityui.ErrSavedViewCap) {
		t.Fatalf("over-cap = %v", err)
	}
	_, err := x.store.Create(ownerCtx("u2", ""), entityui.SavedView{Entity: "posts", Name: "fine"})
	mustNoErr(t, err)
}

func TestSavedViewsContractLimits(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := ownerCtx("u1", "")
	mustCreateView(t, ctx, x.store, "Mine")
	cols := make([]string, entityui.SavedViewColumnsMax+1)
	for i := range cols {
		cols[i] = "c"
	}
	for _, tc := range []struct {
		v    entityui.SavedView
		want error
	}{
		{entityui.SavedView{Entity: "posts", Name: "  "}, entityui.ErrSavedViewBlank},
		{entityui.SavedView{Entity: "posts", Name: "Mine"}, entityui.ErrSavedViewExists},
		{entityui.SavedView{Entity: "posts", Name: strings.Repeat("n", entityui.SavedViewNameMax+1)}, entityui.ErrSavedViewTooLong},
		{entityui.SavedView{Entity: "posts", Name: "ok", Filter: strings.Repeat("f", entityui.SavedViewFilterMax+1)}, entityui.ErrSavedViewTooLong},
		{entityui.SavedView{Entity: "posts", Name: "ok", Columns: cols}, entityui.ErrSavedViewTooLong},
	} {
		if _, err := x.store.Create(ctx, tc.v); !errors.Is(err, tc.want) {
			t.Fatalf("Create(%+v) = %v, want %v", tc.v, err, tc.want)
		}
	}
	_, err := x.store.Create(ctx, entityui.SavedView{Entity: "notes", Name: "Mine"})
	mustNoErr(t, err)
}

func TestSavedViewsRoundTrip(t *testing.T) {
	x := newSavedViewsEnv(t)
	ctx := ownerCtx("u1", "")
	odd := "mine'; DROP TABLE admin_saved_views; --"
	v, err := x.store.Create(ctx, entityui.SavedView{Entity: "posts", Name: odd, Filter: "title ~ 'x'", Columns: []string{"status", "title"}})
	mustNoErr(t, err)
	got, err := x.store.Get(ctx, "posts", v.ID)
	mustNoErr(t, err)
	if got.Name != odd || got.Filter != "title ~ 'x'" || strings.Join(got.Columns, ",") != "status,title" {
		t.Fatalf("round-trip = %+v", got)
	}
	var one int
	mustNoErr(t, x.db.QueryRow(`SELECT 1 FROM admin_saved_views WHERE name = ?`, odd).Scan(&one))
	mustCreateView(t, ctx, x.store, "aaa")
	views, err := x.store.List(ctx, "posts")
	mustNoErr(t, err)
	if len(views) != 2 || views[0].Name != "aaa" {
		t.Fatalf("List order = %v", views)
	}
	mustNoErr(t, x.store.Delete(ctx, "posts", v.ID))
	if _, err := x.store.Get(ctx, "posts", v.ID); !errors.Is(err, entityui.ErrSavedViewNotFound) {
		t.Fatalf("deleted view = %v", err)
	}
	plain := mustCreateView(t, ctx, x.store, "plain")
	if got, err := x.store.Get(ctx, "posts", plain.ID); err != nil || len(got.Columns) != 0 {
		t.Fatalf("no-columns = %+v %v", got, err)
	}
}

func TestSavedViewsRefuseAUserWithNoID(t *testing.T) {
	x := newSavedViewsEnv(t)
	if _, err := x.store.Create(handler.SetUser(context.Background(), roleUser{id: "", roles: []string{"admin"}}), entityui.SavedView{Entity: "posts", Name: "X"}); err == nil {
		t.Error("SECURITY: Create ran for idless user")
	}
}

func TestSavedViewLockKeysDoNotAlias(t *testing.T) {
	if savedViewLockKey("t", "a:b", "c", "posts") == savedViewLockKey("t", "a", "b:c", "posts") {
		t.Error("advisory lock keys alias")
	}
}

func TestEraseRemovesSavedViews(t *testing.T) {
	x := newSavedViewsEnv(t)
	mustCreateView(t, ownerCtx("u1", ""), x.store, "Mine")
	mustCreateView(t, ownerCtx("u1", "t1"), x.store, "Tenant copy")
	mustCreateView(t, ownerCtx("u2", ""), x.store, "Theirs")
	count := func(owner string) int {
		var n int
		mustNoErr(t, x.db.QueryRow(`SELECT COUNT(*) FROM admin_saved_views WHERE owner = ?`, owner).Scan(&n))
		return n
	}
	ctx, dir := context.Background(), t.TempDir()
	mustNoErr(t, x.app.ExportData(ctx, dir))
	_, err := os.Stat(filepath.Join(dir, "admin_saved_views.ndjson"))
	mustNoErr(t, err)
	_, err = x.app.EraseUserData(ctx, "u1")
	mustNoErr(t, err)
	if count("u1") != 0 || count("u2") != 1 {
		t.Errorf("counts u1=%d u2=%d", count("u1"), count("u2"))
	}
}

func TestSavedViewsCapHoldsUnderConcurrency(t *testing.T) {
	db := pgtest.DB(t)
	db.SetMaxOpenConns(32)
	store, err := newSavedViews(context.Background(), db, "admin_saved_views")
	mustNoErr(t, err)
	ctx := ownerCtx("u1", "t1")
	for i := range entityui.SavedViewCap - 1 {
		mustCreateView(t, ctx, store, fmt.Sprintf("seed-%02d", i))
	}
	db.SetMaxIdleConns(32)
	conns := make([]*sql.Conn, 24)
	for i := range conns {
		conns[i], err = db.Conn(context.Background())
		mustNoErr(t, err)
	}
	for _, c := range conns {
		_ = c.Close()
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, _ = store.Create(ctx, entityui.SavedView{Entity: "posts", Name: fmt.Sprintf("race-%02d", i)})
		}()
	}
	close(start)
	wg.Wait()
	views, err := store.List(ctx, "posts")
	mustNoErr(t, err)
	if len(views) != entityui.SavedViewCap {
		t.Fatalf("SECURITY: %d views, want %d", len(views), entityui.SavedViewCap)
	}
}
