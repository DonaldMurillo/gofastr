package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/dsl"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func activityEnv(t *testing.T, more ...func(*Config)) (*env, string) {
	t.Helper()
	var userID string
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, func(x *env, c *Config) {
		ctx := context.Background()
		users := auth.NewEntityUserStore(x.db, "users")
		mustNoErr(t, users.EnsureSchema(ctx))
		u, err := users.CreateUser(ctx, "ada@example.com", "$2a$10$hash", []string{"admin"})
		mustNoErr(t, err)
		userID = u.GetID()
		c.Auth = auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: users})
		for _, f := range more {
			f(c)
		}
	})
	x.insert("posts", map[string]any{"id": "p-1", "title": "Hello world", "status": "draft"})
	return x, userID
}

func TestRecentActivityReadsAsSentences(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	x.seedAudit("a1", "", "posts", "update", "p-1", userID, now.Add(-5*time.Minute))
	x.seedAudit("a2", "", "posts", "delete", "p-9", "", now.Add(-2*time.Hour))
	x.seedAudit("a3", "", "billing", "create", "rec-9", "ghost-1", now.Add(-3*24*time.Hour))
	body := get(x.as(theAdmin), "/admin").Body.String()
	mustNotContain(t, body, "/admin/entities/posts/p-9", userID)
	mustContain(t, body,
		`title="ada@example.com">ada</strong> updated <span class="fui-muted" data-cui-comp="ui-muted">Post</span> <a`,
		`href="/admin/entities/posts/p-1"`, `>Hello world</a>`, "5m ago",
		"<strong>System</strong> deleted Post", "2h ago",
		"<strong>ghost-1</strong> created billing rec-9", "3d ago")
}

func TestRecentActivityEscapesTitles(t *testing.T) {
	x, userID := activityEnv(t)
	x.insert("posts", map[string]any{"id": "p-2", "title": "<img src=x onerror=alert(1)>", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p-3", "title": "{actor}", "status": "draft"})
	now := time.Now().UTC()
	x.seedAudit("a1", "", "posts", "update", "p-2", userID, now)
	x.seedAudit("a2", "", "posts", "update", "p-3", userID, now)
	x.seedAudit("a3", "", "posts", "update", "p-1", "<i>ghost</i>", now)
	x.seedAudit("a4", "", "billing", "create", "<u>r</u>", "", now)
	body := get(x.as(theAdmin), "/admin").Body.String()
	mustNotContain(t, body, "<u>r", "<i>ghost", "<img src=x")
	mustContain(t, body, "created billing &lt;u&gt;r&lt;/u&gt;", "<strong>&lt;i&gt;ghost&lt;/i&gt;</strong>",
		">&lt;img src=x onerror=alert(1)&gt;</a>", `data-cui-comp="ui-link">{actor}</a>`)
}

func TestAuditPageNamesTheActor(t *testing.T) {
	x, userID := activityEnv(t)
	x.seedAudit("a1", "", "posts", "update", "p-1", userID, time.Now().UTC())
	body := get(x.as(theAdmin), "/admin/audit").Body.String()
	mustContain(t, body, "ada@example.com")
	mustNotContain(t, body, ">"+userID+"<")
}

func TestActorNamedByTheAppsUI(t *testing.T) {
	name := func(_ context.Context, id string) string {
		switch id {
		case "ghost-1":
			return " "
		case "boom-1":
			panic("account store down")
		case "crew-1":
			return "<b>Kim</b> @ Depot"
		case "desk-3":
			return "dispatch@depot-3"
		}
		return "Dispatcher " + id
	}
	without := func(m *auth.AuthManager) *env {
		x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}, Auth: m},
			func(_ *env, c *Config) { c.UI = c.UI.WithActorName(name) })
		x.insert("posts", map[string]any{"id": "p-1", "title": "Hello world", "status": "draft"})
		return x
	}
	withAuth, userID := activityEnv(t, func(c *Config) { c.UI = c.UI.WithActorName(name) })
	now := time.Now().UTC()
	for _, x := range []*env{without(nil), without(auth.New(auth.AuthConfig{JWTSecret: "test-secret"})), withAuth} {
		x.seedAudit("n1", "", "posts", "update", "p-1", "emp-7", now)
		x.seedAudit("n2", "", "posts", "update", "p-1", "ghost-1", now.Add(-time.Minute))
		x.seedAudit("n4", "", "posts", "update", "p-1", "boom-1", now.Add(-time.Minute))
		x.seedAudit("n5", "", "posts", "update", "p-1", "crew-1", now.Add(-time.Minute))
		x.seedAudit("n6", "", "posts", "update", "p-1", "desk-3", now.Add(-time.Minute))
		for _, path := range []string{"/admin", "/admin/audit", "/admin/entities/posts/p-1?tab=activity"} {
			mustContain(t, get(x.as(theAdmin), path).Body.String(), "Dispatcher emp-7", "ghost-1", "boom-1", "&lt;b&gt;Kim&lt;/b&gt; @ Depot<", "dispatch@depot-3<")
		}
	}
	withAuth.seedAudit("n3", "", "posts", "update", "p-1", userID, now)
	mustContain(t, get(withAuth.as(theAdmin), "/admin/audit").Body.String(), "ada@example.com")
	_, err := withAuth.db.Exec("UPDATE users SET email = ''")
	mustNoErr(t, err)
	mustContain(t, get(withAuth.as(theAdmin), "/admin/audit").Body.String(), "Dispatcher "+userID)
}

func TestRecentActivityNamesDeletedRecord(t *testing.T) {
	x, _ := activityEnv(t)
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "delete", "p-9", "", now, `{"old":{"id":"p-9","title":"Old news"}}`)
	x.seedAuditDiff("a2", "", "posts", "delete", "p-1", "", now.Add(-time.Minute), `{"old":{"id":"p-1","title":"Draft title"}}`)
	for _, path := range []string{"/admin", "/admin/audit"} {
		body := get(x.as(theAdmin), path).Body.String()
		mustContain(t, body, "Old news", "Draft title")
		mustNotContain(t, body, "/admin/entities/posts/p-")
	}
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), `<strong>System</strong> deleted <span class="fui-muted" data-cui-comp="ui-muted">Post</span> Old news`)
}

func TestRecentActivityListsChanges(t *testing.T) {
	x, userID := activityEnv(t)
	now := time.Now().UTC()
	x.seedAuditDiff("a1", "", "posts", "update", "p-1", userID, now, `{"old":{"title":"Hello world","status":"draft"},"new":{"title":"Hello world","status":"published"}}`)
	x.seedAuditDiff("a2", "", "posts", "create", "p-1", userID, now.Add(-time.Minute), `{"new":{"title":"Hello world","status":"draft"}}`)
	_, body, _ := strings.Cut(get(x.as(theAdmin), "/admin").Body.String(), "<body")
	if n := strings.Count(body, `data-cui-comp="ui-change-list"`); n != 1 {
		t.Fatalf("recent activity draws %d change lists, want 1", n)
	}
	mustContain(t, body[strings.Index(body, `data-cui-comp="ui-change-list"`):], "Status", ">Draft<", ">Published<")
}

func TestRecentActivityNamesBulkRuns(t *testing.T) {
	feed := func(diffs []string) string {
		x, userID := activityEnv(t)
		now := time.Now().UTC()
		for i, d := range diffs {
			id := "b" + strconv.Itoa(i)
			x.seedAuditDiff(id, "", "posts", "bulk", "run-"+id, userID, now.Add(-time.Duration(i)*time.Minute), d)
		}
		return get(x.as(theAdmin), "/admin").Body.String()
	}
	named := []string{
		`{"action":"delete","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"restore","count":3,"done":1,"skipped":2,"failed":0,"status":"done"}`,
		`{"action":"set:status:published","count":4,"done":4,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"move:publish","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
	}
	mustContain(t, feed(named), "</strong> deleted 2 posts in bulk", "</strong> restored 1 post in bulk", "</strong> updated 4 posts in bulk", "</strong> updated 2 posts in bulk")
	generic := []string{
		`{"action":"archive","count":2,"done":2,"skipped":0,"failed":0,"status":"done"}`,
		`{"action":"delete","count":2,"done":0,"skipped":2,"failed":0,"status":"done"}`,
		`not json`,
	}
	if strings.Count(feed(generic), "ran a bulk action on") != len(generic) {
		t.Errorf("generic bulk activity lines missing")
	}
}

func TestCountKeepsUpdatedAge(t *testing.T) {
	world := setup(t, map[string]entity.EntityConfig{"posts": postsConfig().WithTimestamps(true)}, Config{Entities: []string{"posts"}}, nil)
	world.insert("posts", map[string]any{"id": "recent", "title": "Recent", "status": "draft", "updated_at": time.Now().UTC().Format(time.RFC3339)})
	previous := countDeadline
	countDeadline = 0
	t.Cleanup(func() { countDeadline = previous })
	for _, path := range []string{"/admin", "/admin/_count/posts"} {
		mustContain(t, mustStatus(t, get(world.as(theAdmin), path), http.StatusOK), "Updated ")
	}
}

func TestDashboardHonorsCreateGate(t *testing.T) {
	for _, scenario := range []string{"allowed", "denied", "owner_missing"} {
		t.Run(scenario, func(t *testing.T) { runCreateGateScenario(t, scenario) })
	}
}

func runCreateGateScenario(t *testing.T, scenario string) {
	cfg := lockedPosts()
	caller := theAdmin
	if scenario == "owner_missing" {
		cfg.Scope = &entity.ScopeConfig{OwnerField: "owner_id"}
		cfg.Fields = append(cfg.Fields, schema.Field{Name: "owner_id", Type: schema.String})
		caller.id = ""
	}
	world := setup(t, map[string]entity.EntityConfig{"posts": cfg}, Config{Entities: []string{"posts"}, DashboardNew: "posts"}, nil)
	denyWrite := func(_ context.Context, _ []string, perm access.Permission, _ access.Ref) access.Decision {
		if perm == "posts:write" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	for _, path := range []string{"/admin", "/admin/_count/posts"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if scenario == "denied" {
			req = req.WithContext(access.WithDecider(req.Context(), denyWrite))
		}
		body := mustStatus(t, serve(world.as(caller), req), http.StatusOK)
		if strings.Contains(body, "/admin/entities/posts/create") != (scenario == "allowed") {
			t.Errorf("%s: offers create mismatch for %s", path, scenario)
		}
	}
}

func ordersConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Table: "orders",
		Fields: []schema.Field{
			{Name: "ref", Type: schema.String, Required: true},
			{Name: "amount", Type: schema.Decimal},
			{Name: "status", Type: schema.Enum, Values: []string{"open", "late", "paid"}, Default: "open"},
		},
		Display: &entity.DisplayConfig{Views: []entity.ListView{{Key: "late", Label: "Late", Where: `status = "late"`}}},
	}.WithTimestamps(false)
}

func ordersEnv(t *testing.T, cfg Config) *env {
	t.Helper()
	x := setup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, cfg, nil)
	for _, row := range [][3]string{{"a", "10.50", "open"}, {"b", "20.00", "late"}, {"c", "5.25", "late"}, {"d", "99", "paid"}} {
		_, err := x.db.Exec(`INSERT INTO orders (id, ref, amount, status) VALUES (?, ?, ?, ?)`, row[0], row[0], row[1], row[2])
		mustNoErr(t, err)
	}
	return x
}

func funcViewEnv(t *testing.T, where string, show bool) *env {
	t.Helper()
	cfg := ordersConfig()
	cfg.Display.Views = append(cfg.Display.Views, entity.ListView{Key: "picked", Label: "Picked"})
	ext := entityui.Extensions{Entities: map[string]entityui.Extension{"orders": {
		Views: map[string]entityui.ViewFunc{"picked": {
			Filter: func(context.Context) (*filter.Predicate, error) { return dsl.ParsePredicate(where, cfg.Fields) },
			Show:   func(context.Context) bool { return show },
		}},
	}}}
	x := setupExt(t, map[string]entity.EntityConfig{"orders": cfg}, ext,
		Config{Entities: []string{"orders"}, Attention: []Watch{{Entity: "orders", View: "picked"}}}, nil)
	for _, row := range [][3]string{{"a", "10.50", "open"}, {"b", "20.00", "late"}} {
		_, err := x.db.Exec(`INSERT INTO orders (id, ref, amount, status) VALUES (?, ?, ?, ?)`, row[0], row[0], row[1], row[2])
		mustNoErr(t, err)
	}
	return x
}

func TestAttentionCountsFilterFuncView(t *testing.T) {
	dash := get(funcViewEnv(t, `ref = "b"`, true).as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, `href="/admin/entities/orders/b"`)
	mustNotContain(t, dash, `href="/admin/entities/orders/a"`)
	mustContain(t, get(funcViewEnv(t, `ref = "none"`, true).as(theAdmin), "/admin").Body.String(), "Nothing needs attention.")
}

func TestAttentionReportsFailedViewCount(t *testing.T) {
	x := funcViewEnv(t, `ref = "b"`, true)
	_, err := x.db.Exec("DROP TABLE orders")
	mustNoErr(t, err)
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustNotContain(t, dash, "Nothing needs attention.")
	mustContain(t, dash, "Could not check every watched view.")
}

func TestAttentionSkipsHiddenView(t *testing.T) {
	dash := mustStatus(t, get(funcViewEnv(t, `ref = "b"`, false).as(theAdmin), "/admin"), http.StatusOK)
	mustNotContain(t, dash, `href="/admin/entities/orders/a"`, "?view=picked")
	mustContain(t, dash, "Nothing needs attention.")
}

func TestMetricsStripDrawsAndPolls(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Metrics: []Metric{
		{Label: testPhrase("Open orders"), Entity: "orders", Where: `status = "open"`},
		{Label: testPhrase("Late"), Entity: "orders", Where: `status = "late"`, View: "late", Icon: "clock",
			Detail: &Metric{Label: testPhrase("owed"), Agg: "sum", Field: "amount", Where: `status = "late"`, Format: "money"}},
	}})
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Open orders", "Late", "$25.25 owed", `href="/admin/entities/orders?view=late"`, `data-cui-poll-src="/admin/_metric/0"`, `data-cui-poll-src="/admin/_metric/1"`)
	if i, j := strings.Index(dash, "Open orders"), strings.Index(dash, `/admin/_count/orders`); i < 0 || j < 0 || i > j {
		t.Errorf("strip must sit above entity cards")
	}
	mustContain(t, get(x.as(theAdmin), "/admin/_metric/1").Body.String(), ">2<", "$25.25 owed")
	mustStatus(t, get(x.as(theAdmin), "/admin/_metric/2"), http.StatusNotFound)
	mustStatus(t, get(x.as(aReader), "/admin/_metric/0"), http.StatusForbidden)
}

func TestMetricsRefuseWhatCannotCompute(t *testing.T) {
	for name, m := range map[string]Metric{
		"no label":           {Entity: "orders"},
		"unexposed entity":   {Label: testPhrase("x"), Entity: "ghosts"},
		"unknown agg":        {Label: testPhrase("x"), Entity: "orders", Agg: "avg"},
		"sum of text":        {Label: testPhrase("x"), Entity: "orders", Agg: "sum", Field: "ref"},
		"bad filter":         {Label: testPhrase("x"), Entity: "orders", Where: `nope = 1`},
		"unknown view":       {Label: testPhrase("x"), Entity: "orders", View: "overdue"},
		"bad icon":           {Label: testPhrase("x"), Entity: "orders", Icon: "no-such-icon"},
		"detail no label":    {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{}},
		"detail bad field":   {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), Agg: "sum", Field: "nope"}},
		"detail has a view":  {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), View: "late"}},
		"detail has a child": {Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), Detail: &Metric{Label: testPhrase("z")}}},
	} {
		if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, Metrics: []Metric{m}}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAttentionPreviewsWatchedViews(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Attention: []Watch{{Entity: "orders", View: "late", Columns: []string{"ref", "amount"}}}})
	dash := get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Needs attention", `href="/admin/entities/orders?view=late"`, `href="/admin/entities/orders/b"`, `href="/admin/entities/orders/c"`)
	mustNotContain(t, dash, `href="/admin/entities/orders/a"`)
	_, err := x.db.Exec(`UPDATE orders SET status = 'paid'`)
	mustNoErr(t, err)
	dash = get(x.as(theAdmin), "/admin").Body.String()
	mustContain(t, dash, "Nothing needs attention.")
	mustNotContain(t, dash, `href="/admin/entities/orders?view=late"`)
	for name, w := range map[string]Watch{
		"unexposed":      {Entity: "ghosts", View: "late"},
		"no view":        {Entity: "orders"},
		"unknown view":   {Entity: "orders", View: "overdue"},
		"unknown column": {Entity: "orders", View: "late", Columns: []string{"nope"}},
		"negative rows":  {Entity: "orders", View: "late", Rows: -1},
		"too many rows":  {Entity: "orders", View: "late", Rows: 21},
	} {
		if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, Attention: []Watch{w}}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDashboardNew(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, DashboardNew: "orders"})
	pageHeader := func(body string) string {
		i := strings.Index(body, `class="fui-page-header"`)
		if i < 0 {
			t.Fatal("no page header")
		}
		return body[i : i+strings.Index(body[i:], "</header>")]
	}
	mustContain(t, pageHeader(get(x.as(theAdmin), "/admin").Body.String()), `href="/admin/entities/orders/create"`, "New Order")
	mustNotContain(t, pageHeader(get(ordersEnv(t, Config{Entities: []string{"orders"}}).as(theAdmin), "/admin").Body.String()), "/create")
	if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, DashboardNew: "nope"}, nil); err == nil {
		t.Error("DashboardNew accepted unexposed entity")
	}
}

func TestMetricsAreOneStrip(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Metrics: []Metric{
		{Label: testPhrase("Open orders"), Entity: "orders", Where: `status = "open"`},
		{Label: testPhrase("Late"), Entity: "orders", Where: `status = "late"`,
			Detail: &Metric{Label: testPhrase("owed"), Agg: "sum", Field: "amount", Where: `status = "late"`, Format: "money", Tone: ui.TrendDown}},
	}})
	mustContain(t, get(x.as(theAdmin), "/admin").Body.String(), `fui-stat-strip fui-stat-strip--2`, `fui-stat-card--plain`, `fui-stat-card__trend--down`)
	mustContain(t, get(x.as(theAdmin), "/admin/_metric/1").Body.String(), `fui-stat-card--plain`)
	seven := make([]Metric, 7)
	for i := range seven {
		seven[i] = Metric{Label: testPhrase("x"), Entity: "orders"}
	}
	for name, ms := range map[string][]Metric{
		"seven figures":  seven,
		"unknown tone":   {{Label: testPhrase("x"), Entity: "orders", Detail: &Metric{Label: testPhrase("y"), Tone: "sideways"}}},
		"top-level tone": {{Label: testPhrase("x"), Entity: "orders", Tone: ui.TrendUp}},
	} {
		if _, _, err := trySetup(t, map[string]entity.EntityConfig{"orders": ordersConfig()}, Config{Entities: []string{"orders"}, Metrics: ms}, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestQueueTakesOneMetricSlot(t *testing.T) {
	if err := (&Battery{cfg: Config{Queue: &fakeQueue{}, Metrics: make([]Metric, maxFigures)}}).checkConfig(); err == nil || !strings.Contains(err.Error(), "at most 5") {
		t.Errorf("err = %v, want at most 5", err)
	}
}

func paletteEnv(t *testing.T, cfg Config) *env {
	cfg.Entities = []string{"posts"}
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, cfg, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Quarterly report", "status": "draft"})
	x.insert("posts", map[string]any{"id": "p2", "title": "Launch notes", "status": "draft"})
	return x
}

func TestPaletteFindsPagesAndRecords(t *testing.T) {
	x := paletteEnv(t, Config{Commands: []ui.PaletteCommand{{Label: "Open docs", Href: "/docs"}}})
	body := post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {"report"}}).Body.String()
	mustContain(t, body, "Quarterly report", "/admin/entities/posts/p1")
	mustNotContain(t, body, "Launch notes")
	all := post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {""}}).Body.String()
	mustContain(t, all, "Dashboard", "/admin/entities/posts", "/admin/entities/posts/create", "/docs")
	mustNotContain(t, all, "Quarterly report")
}

func TestSearchPageListsMatches(t *testing.T) {
	x := paletteEnv(t, Config{})
	mustContain(t, get(x.as(theAdmin), "/admin/search?q=launch").Body.String(), "Launch notes", `href="/admin/entities/posts/p2"`)
	mustContain(t, get(x.as(theAdmin), "/admin/search?q=zzz").Body.String(), "fui-empty")
}

func TestPaletteRecordsNeedTheGate(t *testing.T) {
	x := paletteEnv(t, Config{})
	for _, c := range x.b.paletteCommands(handler.SetUser(context.Background(), aReader), "report") {
		if strings.Contains(c.Href, "/p1") {
			t.Fatal("SECURITY: paletteCommands listed a record for a caller the gate refuses")
		}
	}
}

func TestPaletteCapsTheQueryAndBody(t *testing.T) {
	x := paletteEnv(t, Config{})
	mustStatus(t, post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {strings.Repeat("é", 5000)}}), http.StatusBadRequest)
	x.insert("posts", map[string]any{"id": "p3", "title": strings.Repeat("é", 200), "status": "draft"})
	cmds := x.b.paletteCommands(handler.SetUser(context.Background(), theAdmin), strings.Repeat("é", 200)+"zzz")
	if len(cmds) != 1 || !strings.HasSuffix(cmds[0].Href, "/p3") {
		t.Errorf("query not cut at 200 runes: %+v", cmds)
	}
}

func TestPaletteHidesRefusedPages(t *testing.T) {
	p := page("/secret", "Secret plans", says("x"))
	p.Access = func(context.Context) bool { return false }
	x := setup(t, nil, Config{Pages: []Page{p}}, nil)
	mustNotContain(t, post(x.as(theAdmin), "/admin/_palette", url.Values{"q": {"secret"}}).Body.String(), "Secret plans")
}

func TestOpsPostBodyIsCapped(t *testing.T) {
	r := newRBACEnv(t, Config{})
	if got := resultOf(t, post(r.as(theAdmin), "/admin/rbac/_grant", url.Values{"role": {"editor"}, "permission": {strings.Repeat("x", 2<<20)}})); got != "body-too-large" {
		t.Fatalf("result=%q, want body-too-large", got)
	}
	mustStatus(t, rpc(r.as(theAdmin), "/admin/rbac/_grant", map[string]any{"role": "editor", "permission": strings.Repeat("x", 2<<20)}), http.StatusRequestEntityTooLarge)
	if len(r.auditOps("access")) != 0 {
		t.Fatal("a refused body was audited")
	}
}

func TestPaletteAnswerIsCapped(t *testing.T) {
	var cmds []ui.PaletteCommand
	for i := range paletteCap + 5 {
		cmds = append(cmds, ui.PaletteCommand{Label: "zz command " + strconv.Itoa(i), Href: "/docs"})
	}
	if got := paletteEnv(t, Config{Commands: cmds}).b.paletteCommands(handler.SetUser(context.Background(), theAdmin), "zz"); len(got) != paletteCap {
		t.Errorf("got %d rows, want %d", len(got), paletteCap)
	}
}

func TestPaletteRecordSearchIsElevated(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": lockedPosts()}, Config{Entities: []string{"posts"}}, nil)
	x.insert("posts", map[string]any{"id": "p1", "title": "Locked report", "status": "draft"})
	mustContain(t, post(withPolicy(x.as(theAdmin)), "/admin/_palette", url.Values{"q": {"locked"}}).Body.String(), "/admin/entities/posts/p1")
}
