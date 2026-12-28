package admin

// Shared harness and core configuration, locale, time, and callback tests.

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/battery/queue"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/entityui"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type roleUser struct {
	id    string
	roles []string
}

func (u roleUser) GetID() string      { return u.id }
func (u roleUser) GetRoles() []string { return u.roles }

var (
	theAdmin = roleUser{id: "admin-1", roles: []string{"admin"}}
	aReader  = roleUser{id: "reader-1", roles: []string{"reader"}}
)

func mustNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func mustStatus(t *testing.T, rr *httptest.ResponseRecorder, want int) string {
	t.Helper()
	if rr.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rr.Code, want, rr.Body.String())
	}
	return rr.Body.String()
}

func mustContain(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("body lacks %q", w)
		}
	}
}

func mustNotContain(t *testing.T, body string, forbiddens ...string) {
	t.Helper()
	for _, f := range forbiddens {
		if strings.Contains(body, f) {
			t.Errorf("body unexpectedly contains %q", f)
		}
	}
}

func testPhrase(s string) i18n.Phrase {
	key := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	return i18n.Define("admin_test."+key, s)
}

func newDB(t *testing.T) *sql.DB { t.Helper(); return sqltest.OpenMemory(t) }

func newDBQueue(t *testing.T, db *sql.DB) *queue.DBQueue {
	t.Helper()
	q, err := queue.NewDBQueue(db)
	mustNoErr(t, err)
	return q
}

func postsConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Table: "posts", SearchFields: []string{"title"},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "published"}, Default: "draft"},
		},
	}.WithTimestamps(false)
}

func notesConfig() entity.EntityConfig {
	return entity.EntityConfig{
		Table:  "notes",
		Fields: []schema.Field{{Name: "text", Type: schema.String, Required: true}},
	}.WithTimestamps(false)
}

type env struct {
	t    *testing.T
	db   *sql.DB
	app  *framework.App
	site *appui.App
	b    *Battery
	h    http.Handler
}

func setup(t *testing.T, ents map[string]entity.EntityConfig, cfg Config, prep func(*env, *Config)) *env {
	t.Helper()
	b, x, err := trySetup(t, ents, cfg, prep)
	if err != nil {
		t.Fatalf("admin init: %v", err)
	}
	x.b = b
	return x
}

func trySetup(t *testing.T, ents map[string]entity.EntityConfig, cfg Config, prep func(*env, *Config)) (*Battery, *env, error) {
	t.Helper()
	return trySetupExt(t, ents, entityui.Extensions{}, cfg, prep)
}

func setupExt(t *testing.T, ents map[string]entity.EntityConfig, ext entityui.Extensions, cfg Config, prep func(*env, *Config)) *env {
	t.Helper()
	b, x, err := trySetupExt(t, ents, ext, cfg, prep)
	if err != nil {
		t.Fatalf("admin init: %v", err)
	}
	x.b = b
	return x
}

func trySetupExt(t *testing.T, ents map[string]entity.EntityConfig, ext entityui.Extensions, cfg Config, prep func(*env, *Config)) (*Battery, *env, error) {
	t.Helper()
	db := newDB(t)
	mustNoErr(t, framework.EnsureAuditTable(db, ""))
	site := appui.NewApp("admin-test")
	app := framework.NewUIHostApp(uihost.New(site), framework.WithDB(db), framework.WithoutDefaultMiddleware())
	for name, c := range ents {
		app.Entity(name, c)
	}
	mustNoErr(t, framework.AutoMigrate(db, app.Registry))
	app.WithAuditLog(framework.AuditConfig{})
	x := &env{t: t, db: db, app: app, site: site, h: app.Router()}
	if len(ents) > 0 {
		cfg.UI = app.EntityUI(ext)
	}
	if prep != nil {
		prep(x, &cfg)
	}
	b := New(cfg)
	return b, x, b.Init(app)
}

func newBareApp(t *testing.T) *framework.App {
	return framework.NewApp(framework.WithDB(newDB(t)), framework.WithoutDefaultMiddleware())
}

func (x *env) as(user any) http.Handler { return asTenant(x.h, user, "") }

func asTenant(h http.Handler, user any, tenantID string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if user != nil {
			ctx = handler.SetUser(ctx, user)
		}
		if tenantID != "" {
			ctx = tenant.SetTenantID(ctx, tenantID)
		}
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

func get(h http.Handler, path string) *httptest.ResponseRecorder {
	return serve(h, httptest.NewRequest(http.MethodGet, path, nil))
}

func post(h http.Handler, path string, vals url.Values) *httptest.ResponseRecorder {
	return serve(h, newPost(path, vals))
}

func newPost(path string, vals url.Values) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(vals.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func rpc(h http.Handler, path string, fields map[string]any) *httptest.ResponseRecorder {
	body, _ := json.Marshal(fields)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	return serve(h, req)
}

func resultOf(t *testing.T, rr *httptest.ResponseRecorder) string {
	t.Helper()
	if rr.Code != http.StatusSeeOther {
		t.Fatalf("plain post = %d, want 303; body=%s", rr.Code, rr.Body.String())
	}
	u, err := url.Parse(rr.Header().Get("Location"))
	mustNoErr(t, err)
	return u.Query().Get("result")
}

func (x *env) auditOps(entityName string) []string {
	x.t.Helper()
	rows, err := x.db.Query(`SELECT op FROM audit_log WHERE entity = ? ORDER BY created_at, rowid`, entityName)
	mustNoErr(x.t, err)
	defer rows.Close()
	var ops []string
	for rows.Next() {
		var op string
		mustNoErr(x.t, rows.Scan(&op))
		ops = append(ops, op)
	}
	mustNoErr(x.t, rows.Err())
	return ops
}

func (x *env) insert(table string, vals map[string]any) {
	x.t.Helper()
	cols, marks, args := make([]string, 0, len(vals)), make([]string, 0, len(vals)), make([]any, 0, len(vals))
	for _, k := range sortedKeys(vals) {
		cols, marks, args = append(cols, k), append(marks, "?"), append(args, vals[k])
	}
	q := "INSERT INTO " + table + " (" + strings.Join(cols, ", ") + ") VALUES (" + strings.Join(marks, ", ") + ")"
	if _, err := x.db.ExecContext(context.Background(), q, args...); err != nil {
		x.t.Fatalf("insert %s: %v", table, err)
	}
}

func getWith(h http.Handler, path, cookies string) string {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Cookie", cookies)
	return serve(h, r).Body.String()
}

var chosenOption = regexp.MustCompile(`<option[^>]*\bselected\b[^>]*>([^<]*)<`)

func chosen(body string) string {
	var out []string
	for _, m := range chosenOption.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return strings.Join(out, ", ")
}

func inSpanish(h http.Handler, cat i18n.Catalog) http.Handler {
	tr := i18n.NewTranslator(cat, "en")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := i18n.WithTranslator(i18n.WithContext(r.Context(), i18n.Locale{Tag: "es"}), tr)
		h.ServeHTTP(w, r.WithContext(ctx))
	})
}

func TestNewSavedViews_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(ctx context.Context, db *sql.DB) error {
		_, err := newSavedViews(ctx, db, "admin_saved_views")
		return err
	})
}

func TestBatteryAsksItsQueuesOnce(t *testing.T) {
	q := queue.NewMemoryQueue(1)
	t.Cleanup(func() { _ = q.Close() })
	jobs, err := NewBulkJobs(q, func(ctx context.Context, _, _ string) (context.Context, error) { return ctx, nil })
	mustNoErr(t, err)
	stopped := deploy.Shape{Replicas: 1, ScaleToZero: true}
	if got := New(Config{Queue: q, BulkJobs: jobs}).CheckDeployShape(stopped); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("one memory queue behind both pages: %+v", got)
	}
	other := queue.NewMemoryQueue(1)
	t.Cleanup(func() { _ = other.Close() })
	if got := New(Config{Queue: other, BulkJobs: jobs}).CheckDeployShape(stopped); len(got) != 2 {
		t.Fatalf("two memory queues: %+v", got)
	}
	if got := New(Config{}).CheckDeployShape(stopped); len(got) != 0 {
		t.Fatalf("no queue: %+v", got)
	}
}

func TestConfigWordsTranslate(t *testing.T) {
	cat := i18n.NewMapCatalog()
	for ph, es := range map[i18n.Phrase]string{
		testPhrase("Reports"): "Informes", testPhrase("Revenue"): "Ingresos",
		testPhrase("Help center"): "Centro de ayuda", testPhrase("Open orders"): "Pedidos abiertos",
		testPhrase("owed"): "adeudado",
	} {
		cat.Set("es", ph.Key(), i18n.Message{Text: es})
	}
	reports := page("/reports", "Reports", says("report body"))
	reports.Nav = &entity.EntityNav{Group: "insights", Icon: "chart"}
	x := ordersEnv(t, Config{
		Entities: []string{"orders"}, Pages: []Page{reports},
		Cards:   []Card{{Key: "revenue", Title: testPhrase("Revenue"), Build: says("$42")}},
		Links:   []Link{{Label: testPhrase("Help center"), Href: "/help", Group: "help"}},
		Metrics: []Metric{{Label: testPhrase("Open orders"), Entity: "orders", Where: `status = "open"`, Detail: &Metric{Label: testPhrase("owed"), Agg: "sum", Field: "amount", Where: `status = "open"`, Format: "money"}}},
	})
	h := inSpanish(x.as(theAdmin), cat)
	dash := get(h, "/admin").Body.String()
	mustContain(t, dash, "Informes", "Ingresos", "Centro de ayuda", "Pedidos abiertos", "adeudado")
	mustNotContain(t, dash, ">Reports<", ">Revenue<", "Help center", "Open orders", " owed")
	mustContain(t, get(h, "/admin/reports").Body.String(), "<title>Informes")
	mustContain(t, get(h, "/admin/_metric/0").Body.String(), "Pedidos abiertos")
}

func TestPanickingAuthorizeRefuses(t *testing.T) {
	want := get(setup(t, nil, Config{Authorize: func(context.Context) bool { return false }}, nil).as(theAdmin), "/admin").Code
	rr := get(setup(t, nil, Config{Authorize: func(context.Context) bool { panic("policy store down") }}, nil).as(theAdmin), "/admin")
	if rr.Code != want || want == http.StatusOK {
		t.Fatalf("SECURITY: a panicking Authorize answered %d, a refusing one %d", rr.Code, want)
	}
}

func TestPanickingPageAccessHidesOnlyThatPage(t *testing.T) {
	bad := page("/billing", "Billing", says("money"))
	bad.Nav, bad.Access = &entity.EntityNav{}, func(context.Context) bool { panic("policy store down") }
	good := page("/reports", "Reports", says("report body"))
	good.Nav = &entity.EntityNav{}
	h := setup(t, nil, Config{Pages: []Page{bad, good}}, nil).as(theAdmin)
	body := mustStatus(t, get(h, "/admin"), http.StatusOK)
	mustContain(t, body, `href="/admin/reports"`)
	mustNotContain(t, body, `href="/admin/billing"`)
	if rr := get(h, "/admin/billing"); rr.Code != http.StatusForbidden || strings.Contains(rr.Body.String(), "money") {
		t.Errorf("SECURITY: a page whose Access panicked answered %d", rr.Code)
	}
	pal := mustStatus(t, post(h, "/admin/_palette", url.Values{"q": {""}}), http.StatusOK)
	mustContain(t, pal, "/admin/reports")
	mustNotContain(t, pal, "/admin/billing")
}

func TestPanickingEffectiveRolesShowsDirectRoles(t *testing.T) {
	r := newRBACEnv(t, Config{EffectiveRoles: func(context.Context, string) []access.RoleWithOrigin { panic("resolver down") }})
	body := mustStatus(t, get(r.as(theAdmin), "/admin/rbac/users"), http.StatusOK)
	mustContain(t, body, "editor@example.com", `<span class="fui-tag__label" data-cui-internal="">editor</span>`)
}

func TestPanickingPolicyLogsTypeNotValue(t *testing.T) {
	var buf strings.Builder
	b := &Battery{cfg: Config{Logger: slog.New(slog.NewTextHandler(&buf, nil))}}
	if b.askPolicy("Authorize", func() bool { panic("token=s3cret") }) {
		t.Fatal("a panicking callback admitted the request")
	}
	if log := buf.String(); strings.Contains(log, "s3cret") || !strings.Contains(log, "Authorize") {
		t.Errorf("the panic log must name the callback and not the panic value: %s", log)
	}
}

func TestAccountPageShowsTheTimeChoices(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	mustNoErr(t, err)
	plain := setup(t, nil, Config{}, nil).as(theAdmin)
	zoned := setup(t, nil, Config{Time: browserzone.Display{Zone: tokyo, Hours: i18n.Hour24}}, nil).as(theAdmin)
	for _, c := range []struct {
		name, cookies, want string
		h                   http.Handler
	}{
		{"browser", "gofastr_tz=Europe%2FBerlin", "This browser (Europe/Berlin), Automatic", plain},
		{"chosen", "gofastr_zone=UTC; gofastr_hours=12", "UTC, 12-hour", plain},
		{"app default", "", "Asia/Tokyo, 24-hour", zoned},
		{"chosen over the app", "gofastr_zone=browser; gofastr_hours=auto", "This browser (UTC), Automatic", zoned},
	} {
		body := getWith(c.h, "/admin/account", c.cookies)
		if got := chosen(body); got != c.want {
			t.Errorf("%s: selected %q, want %q", c.name, got, c.want)
		}
		mustContain(t, body, `data-cui-time-choice="zone"`, `data-cui-time-choice="hours"`)
	}
}

func TestAuditFollowsTheReadersZone(t *testing.T) {
	x := setup(t, map[string]entity.EntityConfig{"posts": postsConfig()}, Config{Entities: []string{"posts"}}, nil)
	x.seedAudit("a1", "", "posts", "create", "r-1", "u1", time.Date(2026, 3, 4, 20, 0, 0, 0, time.UTC))
	const tokyo = "gofastr_zone=Asia%2FTokyo; gofastr_hours=24"
	for _, c := range []struct {
		cookies, day string
		rows         int
	}{{tokyo, "2026-03-04", 1}, {tokyo, "2026-03-05", 0}, {"gofastr_zone=UTC", "2026-03-04", 1}, {"gofastr_zone=UTC", "2026-03-05", 0}} {
		body := getWith(x.as(theAdmin), "/admin/audit?from="+c.day+"&to="+c.day, c.cookies)
		if got := auditRowsShown(body); got != c.rows {
			t.Errorf("%s on %s: %d rows, want %d", c.cookies, c.day, got, c.rows)
		}
		mustContain(t, body, `value="`+c.day+`"`)
	}
	mustContain(t, getWith(x.as(theAdmin), "/admin/audit", tokyo), `title="Mar 5, 2026, 05:00:00 `, `datetime="2026-03-04T20:00:00Z"`)
}

func TestAppSlotsGetTheReadersZone(t *testing.T) {
	zone := func(r *http.Request) string { z, _ := browserzone.Zone(r.Context()); return "zone=" + z.String() }
	draw := func(r *http.Request) (component.Component, error) { return says(zone(r))(r) }
	p := page("/slots", "Slots", draw)
	p.Part = draw
	p.Action = func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(zone(r))) }
	h := setup(t, nil, Config{Pages: []Page{p}, Cards: []Card{{Key: "slot", Title: i18n.Define("test.slot", "Slot"), Build: draw, Poll: time.Minute}}}, nil).as(theAdmin)
	for name, r := range map[string]*http.Request{
		"page":   httptest.NewRequest(http.MethodGet, "/admin/slots", nil),
		"part":   httptest.NewRequest(http.MethodGet, PagePartPath("/admin", "/slots"), nil),
		"card":   httptest.NewRequest(http.MethodGet, "/admin/_card/slot", nil),
		"action": newPost(PageActionPath("/admin", "/slots"), nil),
	} {
		r.Header.Set("Cookie", "gofastr_zone=Asia%2FTokyo")
		if rr := serve(h, r); !strings.Contains(rr.Body.String(), "zone=Asia/Tokyo") {
			t.Errorf("%s (%d) does not see the reader's zone", name, rr.Code)
		}
	}
}

func TestEveryTimeAsksForTheZone(t *testing.T) {
	timed := func(r *http.Request) (component.Component, error) {
		return says(browserzone.In(r.Context(), time.Now()).Format(time.TimeOnly))(r)
	}
	p := page("/slots", "Slots", says("no time"))
	p.TabTitle = func(ctx context.Context) string { return browserzone.In(ctx, time.Now()).Format(time.TimeOnly) }
	p.Part = timed
	q := page("/plain", "Plain", says("no time"))
	q.Part = says("no time")
	card := func(key string, build func(*http.Request) (component.Component, error)) Card {
		return Card{Key: key, Title: i18n.Define("test."+key, key), Build: build, Poll: time.Minute}
	}
	h := setup(t, nil, Config{Pages: []Page{p, q}, Cards: []Card{card("timed", timed), card("plain", says("no time"))}}, nil).as(theAdmin)
	for path, want := range map[string]bool{
		"/admin/slots": true, PagePartPath("/admin", "/slots"): true, "/admin/_card/timed": true,
		"/admin/plain": false, PagePartPath("/admin", "/plain"): false, "/admin/_card/plain": false,
	} {
		if got := strings.Contains(getWith(h, path, ""), "data-cui-browser-zone"); got != want {
			t.Errorf("%s asks for the zone: %v, want %v", path, got, want)
		}
	}
}

func TestGenerationCellUsesLocaleDigits(t *testing.T) {
	ar := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	mustContain(t, string(moduleGenerationCell(ar, framework.ProcessModuleInfo{DesiredGeneration: 3, ObservedGeneration: 3})), "٣ / ٣")
}

func TestGenerationCellShowsUnknownDesiredGeneration(t *testing.T) {
	ar := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	if got := string(moduleGenerationCell(ar, framework.ProcessModuleInfo{ObservedGeneration: 3})); got != "— / ٣" {
		t.Errorf("ar-EG generation = %q, want — / ٣ as plain text", got)
	}
}

func TestAttentionClearUnderArabicDigits(t *testing.T) {
	x := ordersEnv(t, Config{Entities: []string{"orders"}, Attention: []Watch{{Entity: "orders", View: "late", Columns: []string{"ref"}}}})
	_, err := x.db.Exec(`UPDATE orders SET status = 'paid'`)
	mustNoErr(t, err)
	h := x.as(theAdmin)
	ar := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(i18n.WithContext(r.Context(), i18n.Locale{Tag: "ar-EG"})))
	})
	mustNotContain(t, get(ar, "/admin").Body.String(), `href="/admin/entities/orders?view=late"`)
}

func TestAgoCellTitleUsesLocale(t *testing.T) {
	fr := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	at := time.Date(2026, 3, 5, 14, 5, 0, 0, time.UTC)
	mustContain(t, string(agoCell(fr, at.Add(2*time.Hour), at)), "5 mars 2026", `datetime="2026-03-05T14:05:00Z"`)
}

func TestFailedJobsMetricUsesLocale(t *testing.T) {
	assertQueueCountsUseLocale(t, queue.JobStats{"failed": 1234}, []string{"/admin", "/admin/_metric/jobs"}, ".fui-stat-card__value")
}
