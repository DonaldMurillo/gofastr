package render

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func refusedBeforeSQL(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: seed accepted, want rejection", name)
		return
	}
	if strings.Contains(err.Error(), "insert ") {
		t.Errorf("%s: seed reached the database before refusal: %v", name, err)
	}
}

func seedWorld(seed *world.Seed, table string) *world.World {
	return &world.World{
		Entities: map[string]*world.Entity{seed.Entity: {Name: seed.Entity, Table: table}},
		Seeds:    []*world.Seed{seed},
	}
}

func openSeedDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT, created_at TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func newWorldApp(t *testing.T) *framework.App {
	t.Helper()
	return framework.NewApp(framework.WithDB(sqltest.OpenMemory(t)))
}

func serveGet(app *framework.App, path string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	app.Router().ServeHTTP(res, httptest.NewRequest(http.MethodGet, path, nil))
	return res
}

func TestSeedIdentRejectsInjection(t *testing.T) {
	db := openSeedDB(t)
	for name, seed := range map[string]*world.Seed{
		"truncating rune in table":  {Entity: "users\u2022) VALUES('x'); DROP TABLE users; --", Rows: []map[string]any{{"name": "a"}}},
		"truncating rune in column": {Entity: "users", Rows: []map[string]any{{"name\u2022) VALUES('x'); --": "a"}}},
		"bare quote in table":       {Entity: `users" ; DROP TABLE users; --`, Rows: []map[string]any{{"name": "a"}}},
		"space and semicolon":       {Entity: "users; DROP TABLE users", Rows: []map[string]any{{"name": "a"}}},
		"empty column name":         {Entity: "users", Rows: []map[string]any{{"": "a"}}},
	} {
		refusedBeforeSQL(t, name, ApplySeeds(db, seedWorld(seed, "")))
	}
	hostile := &world.Seed{Entity: "users", Rows: []map[string]any{{"name": "a"}}}
	refusedBeforeSQL(t, "hostile entity table", ApplySeeds(db, seedWorld(hostile, "users; DROP TABLE users")))
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM users`).Scan(&n); err != nil {
		t.Fatalf("users table did not survive: %v", err)
	}
}

func TestSeedHappyPathStillInserts(t *testing.T) {
	db := openSeedDB(t)
	if err := ApplySeeds(db, seedWorld(&world.Seed{Entity: "users", Rows: []map[string]any{{"name": "ada"}}}, "")); err != nil {
		t.Fatalf("valid seed rejected: %v", err)
	}
	var got string
	if err := db.QueryRow(`SELECT name FROM users`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "ada" {
		t.Errorf("name = %q, want ada", got)
	}
}

func seedIDs(t *testing.T, rows ...map[string]any) []string {
	t.Helper()
	db := openSeedDB(t)
	if err := ApplySeeds(db, seedWorld(&world.Seed{Entity: "users", Rows: rows}, "")); err != nil {
		t.Fatalf("seed rejected: %v", err)
	}
	res, err := db.Query(`SELECT id FROM users ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	var ids []string
	for res.Next() {
		var id *string
		if err := res.Scan(&id); err != nil {
			t.Fatal(err)
		}
		if id == nil {
			t.Fatal("a seeded row has a NULL id")
		}
		ids = append(ids, *id)
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestSeedRowWithoutIDGetsOne(t *testing.T) {
	ids := seedIDs(t, map[string]any{"name": "ada"}, map[string]any{"name": "bob", "id": nil})
	if len(ids) != 2 {
		t.Fatalf("got %d rows, want 2", len(ids))
	}
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			t.Errorf("id %q is not a UUID: %v", id, err)
		}
	}
	if ids[0] == ids[1] {
		t.Errorf("two rows share id %q", ids[0])
	}
}

func TestSeedKeepsGivenID(t *testing.T) {
	if ids := seedIDs(t, map[string]any{"name": "ada", "id": "u-1"}, map[string]any{"name": "bob", "ID": "u-2"}); strings.Join(ids, ",") != "u-1,u-2" {
		t.Errorf("ids = %v, want [u-1 u-2]", ids)
	}
}

func TestSeedRefusesFoldedDuplicateKeys(t *testing.T) {
	db := openSeedDB(t)
	err := ApplySeeds(db, seedWorld(&world.Seed{Entity: "users", Rows: []map[string]any{{"name": "ada", "NAME": "eve"}}}, ""))
	if err == nil {
		t.Fatal("a row naming one column twice was accepted")
	}
	refusedBeforeSQL(t, "folded duplicate keys", err)
}

func TestSeedFoldRefusalIsDeterministic(t *testing.T) {
	db := openSeedDB(t)
	seed := &world.Seed{Entity: "users", Rows: []map[string]any{{"name": "a", "NAME": "b", "Name": "c", "nAme": "d"}}}
	first := ApplySeeds(db, seedWorld(seed, ""))
	if first == nil {
		t.Fatal("a column named twice was accepted")
	}
	for range 64 {
		if err := ApplySeeds(db, seedWorld(seed, "")); err == nil || err.Error() != first.Error() {
			t.Fatalf("refusal changed between applies: %q then %v", first, err)
		}
	}
}

func checkSeedTimestampRow(t *testing.T, name string, created, updated *string) {
	t.Helper()
	if created == nil || updated == nil {
		t.Fatalf("%s: a timestamp is NULL", name)
	}
	for _, v := range []string{*created, *updated} {
		if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
			t.Errorf("%s: timestamp %q does not parse: %v", name, v, err)
		}
	}
	if name == "bob" && *created != "2020-01-02T03:04:05.000000Z" {
		t.Errorf("bob: created_at = %q, want given value", *created)
	}
	if name == "ada" && *created != "2026-01-02T03:04:05.500000Z" {
		t.Errorf("ada: created_at = %q, want pinned clock layout", *created)
	}
}

func TestSeedFillsTimestamps(t *testing.T) {
	old := seedNow
	seedNow = func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 500_000_000, time.UTC) }
	t.Cleanup(func() { seedNow = old })
	db := openSeedDB(t)
	seed := &world.Seed{Entity: "users", Rows: []map[string]any{{"name": "ada"}, {"name": "bob", "created_at": "2020-01-02T03:04:05.000000Z"}}}
	if err := ApplySeeds(db, seedWorld(seed, "")); err != nil {
		t.Fatal(err)
	}
	res, err := db.Query(`SELECT name, created_at, updated_at FROM users ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	for res.Next() {
		var name string
		var created, updated *string
		if err := res.Scan(&name, &created, &updated); err != nil {
			t.Fatal(err)
		}
		checkSeedTimestampRow(t, name, created, updated)
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestSeedNoTimestampsWhenOff(t *testing.T) {
	db := openSeedDB(t)
	off := false
	if _, err := db.Exec(`CREATE TABLE plain (id TEXT PRIMARY KEY, name TEXT)`); err != nil {
		t.Fatal(err)
	}
	w := &world.World{
		Entities: map[string]*world.Entity{"plain": {Name: "plain", Timestamps: &off}},
		Seeds:    []*world.Seed{{Entity: "plain", Rows: []map[string]any{{"name": "ada"}}}},
	}
	if err := ApplySeeds(db, w); err != nil {
		t.Fatalf("seed rejected: %v", err)
	}
}

func TestSeedRefusedEntityIsAnError(t *testing.T) {
	db := openSeedDB(t)
	w := &world.World{
		Entities: map[string]*world.Entity{"users": {Name: "users", SearchFields: []string{"nope"}}},
		Seeds:    []*world.Seed{{Entity: "users", Rows: []map[string]any{{"name": "ada"}}}},
	}
	err := ApplySeeds(db, w)
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v, want refusal naming search field", err)
	}
	refusedBeforeSQL(t, "refused entity", err)
}

func TestSeedAutoFieldsKeepOneKey(t *testing.T) {
	idField := []schema.Field{{Name: "id", AutoGenerate: schema.AutoUUID}}
	if got := withAutoFields(map[string]any{"ID": "u-2"}, idField); len(got) != 1 || got["ID"] != "u-2" {
		t.Errorf("given ID: row = %v, want only ID=u-2", got)
	}
	if got := withAutoFields(map[string]any{"ID": nil}, idField); len(got) != 1 || got["id"] == nil {
		t.Errorf("null ID: row = %v, want only a generated id", got)
	}
}

func TestStampSeedWritesJournaledFields(t *testing.T) {
	ents := map[string]*world.Entity{"posts": {Name: "posts", Fields: []world.Field{
		{Name: "title", Type: "string"},
		{Name: "token", Type: "uuid", AutoGenerate: "uuid"},
		{Name: "published_at", Type: "timestamp", AutoGenerate: "timestamp"},
	}}}
	in := &world.Seed{Entity: "posts", Rows: []map[string]any{{"title": "a"}, {"title": "b", "ID": "p-2", "token": nil}, {}}}
	out, err := StampSeed(ents, in)
	if err != nil {
		t.Fatal(err)
	}
	a, b := out.Rows[0], out.Rows[1]
	if _, err := uuid.Parse(a["id"].(string)); err != nil {
		t.Errorf("row 1 id = %v: %v", a["id"], err)
	}
	if _, err := uuid.Parse(a["token"].(string)); err != nil {
		t.Errorf("row 1 token = %v: %v", a["token"], err)
	}
	if s, _ := a["published_at"].(string); s == "" {
		t.Errorf("row 1 published_at empty")
	}
	for _, k := range []string{"created_at", "updated_at"} {
		if _, ok := a[k]; ok {
			t.Errorf("row 1 carries implicit %s", k)
		}
	}
	if b["ID"] != "p-2" || b["id"] != nil || b["token"] == nil || len(out.Rows[2]) != 0 || in.Rows[0]["id"] != nil {
		t.Errorf("unexpected stamped rows: b=%v row3=%v in0=%v", b, out.Rows[2], in.Rows[0])
	}
}

func TestThemeRejectsCSSInjection(t *testing.T) {
	cfg := world.AppConfig{
		Theme: map[string]string{
			"primary":    "red; } body { background: url(//evil.test/x) } .z {",
			"background": "#fff",
			"text":       "expression(alert(1))",
			"font_body":  "Inter, sans-serif",
			"surface":    "url(//evil.test/leak)",
		},
		ThemeDark: map[string]string{
			"primary":                         "#000",
			"x: y; } :root { --color-primary": "#f00",
			"surface":                         "}\n@import url(//evil.test/x);\n:root{",
		},
	}
	th := worldTheme(cfg)
	css := th.CSSCustomProperties()
	for _, bad := range []string{"evil.test", "@import", "expression(", "body {"} {
		if strings.Contains(css, bad) {
			t.Errorf("theme CSS contains %q:\n%s", bad, css)
		}
	}
	if !strings.Contains(css, "#fff") || !strings.Contains(css, "Inter") || th.DarkColors["primary"] != "#000" {
		t.Errorf("valid theme values dropped: dark=%q css=%s", th.DarkColors["primary"], css)
	}
}

func TestThemeErrorNamesALowContrastPair(t *testing.T) {
	clash := map[string]string{"primary": "#ab00cd", "primary-fg": "#ab01cd"}
	for name, tc := range map[string]struct {
		cfg  world.AppConfig
		want string
	}{
		"no theme":   {world.AppConfig{}, ""},
		"clear pair": {world.AppConfig{Theme: map[string]string{"primary": "#22D3EE", "primary-fg": "#0B1220"}}, ""},
		"light pair": {world.AppConfig{Theme: clash}, "Theme.Colors: primary × primary-fg contrast is 1.00:1"},
		"dark pair":  {world.AppConfig{ThemeDark: clash}, "Theme.DarkColors: primary × primary-fg contrast is 1.00:1"},
	} {
		err := ThemeError(tc.cfg)
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: ThemeError = %v, want %q", name, err, tc.want)
		}
	}
}

func checkUnsafeHrefNode(t *testing.T, kind, href string) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s href=%q panicked: %v", kind, href, r)
		}
	}()
	out := strings.ToLower(string(RenderNode(world.Node{Kind: kind, Props: map[string]any{"label": "go", "heading": "go", "href": href}})))
	for _, bad := range []string{"javascript:", "vbscript:", "data:text/html"} {
		if strings.Contains(out, bad) {
			t.Errorf("%s emitted unsafe href %q: %s", kind, bad, out)
		}
	}
}

func TestUnsafeHrefDegradesNotPanics(t *testing.T) {
	for _, href := range []string{"javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,<script>alert(1)</script>", "vbscript:msgbox(1)", "\tjavascript:alert(1)"} {
		for _, kind := range []string{"link_button", "card"} {
			checkUnsafeHrefNode(t, kind, href)
		}
	}
}

func TestSafeHrefStillRenders(t *testing.T) {
	if out := string(RenderNode(world.Node{Kind: "link_button", Props: map[string]any{"label": "go", "href": "/dashboard"}})); !strings.Contains(out, "/dashboard") {
		t.Errorf("safe href dropped: %s", out)
	}
}

func TestKilnToolNameRejectsTraversal(t *testing.T) {
	for _, name := range []string{"../../api/posts", "chat?x=1", "chat#frag", "a/b", "..%2fadmin"} {
		out := string(RenderNode(world.Node{Kind: "button", Props: map[string]any{"label": "go", "data-kiln-tool": name, "data-kiln-args": `{"role":"user"}`}}))
		if strings.Contains(out, "data-kiln-tool") {
			t.Errorf("tool name %q survived: %s", name, out)
		}
	}
}

func TestKilnToolNameKeepsRealTools(t *testing.T) {
	for _, name := range []string{"chat", "add_page", "update_page_element"} {
		out := string(RenderNode(world.Node{Kind: "button", Props: map[string]any{"label": "go", "data-kiln-tool": name}}))
		if !strings.Contains(out, `data-kiln-tool="`+name+`"`) {
			t.Errorf("real tool %q dropped: %s", name, out)
		}
	}
}

func checkManifestOrigin(t *testing.T, name string, bad bool, fields map[string]string) {
	t.Helper()
	for field, value := range fields {
		lower := strings.ReplaceAll(strings.ToLower(value), "\\", "/")
		crossOrigin := strings.HasPrefix(lower, "//") || strings.Contains(lower, "://")
		if bad && crossOrigin {
			t.Errorf("SECURITY: %s: manifest serves cross-origin %s %q", name, field, value)
		}
		if !bad && crossOrigin {
			t.Errorf("%s: ordinary %s %q rejected", name, field, value)
		}
	}
}

func TestPWAManifestStaysSameOrigin(t *testing.T) {
	for name, tc := range map[string]struct {
		startURL, scope string
		bad             bool
	}{
		"scheme-relative start_url": {"//evil.example/pwa", "/", true},
		"absolute start_url":        {"https://evil.example/", "/", true},
		"backslash trick":           {"/\\evil.example/", "/", true},
		"scheme-relative scope":     {"/app", "//evil.example/", true},
		"ordinary paths":            {"/app", "/app", false},
	} {
		app := newWorldApp(t)
		w := world.New()
		w.Pages["/p"] = &world.Page{Path: "/p", Title: "P", Type: "page", Tree: world.Node{Kind: "div"}}
		w.App.PWA = world.PWAConfig{Enabled: true, Display: "standalone", StartURL: tc.startURL, Scope: tc.scope}
		if err := Apply(app, w); err != nil {
			t.Fatalf("%s: Apply: %v", name, err)
		}
		res := serveGet(app, "/manifest.webmanifest")
		if res.Code != http.StatusOK {
			t.Fatalf("%s: manifest status %d", name, res.Code)
		}
		var manifest struct {
			StartURL string `json:"start_url"`
			Scope    string `json:"scope"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &manifest); err != nil {
			t.Fatalf("%s: manifest JSON: %v", name, err)
		}
		checkManifestOrigin(t, name, tc.bad, map[string]string{"start_url": manifest.StartURL, "scope": manifest.Scope})
	}
}

func TestPWADenyListNamesTheMountedAPIPrefix(t *testing.T) {
	app := newWorldApp(t)
	w := world.New()
	w.App.APIPrefix = "v1//api"
	w.App.PWA = world.PWAConfig{Enabled: true, Display: "standalone", StartURL: "/", Scope: "/"}
	w.Pages["/p"] = &world.Page{Path: "/p", Title: "P", Type: "page", Tree: world.Node{Kind: "div"}}
	w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string"}}}
	if err := Apply(app, w); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if res := serveGet(app, "/v1/api/posts"); res.Code == http.StatusNotFound {
		t.Fatalf("entity API not mounted at /v1/api/posts: %d", res.Code)
	}
	res := serveGet(app, "/service-worker.js")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"/v1/api"`) || strings.Contains(res.Body.String(), "/v1//api") {
		t.Errorf("service worker deny list wrong: status=%d body=%.400s", res.Code, res.Body.String())
	}
}

func TestUnknownMiddlewareRefused(t *testing.T) {
	for _, name := range []string{"csrf", "auth", "rate_limit", "RECOVER", "recover "} {
		w := world.New()
		w.Middleware = []*world.Middleware{{Name: name, Cfg: map[string]any{}}}
		if err := Apply(newWorldApp(t), w); err == nil {
			t.Errorf("Apply accepted unknown middleware %q", name)
		}
	}
	w := world.New()
	w.Middleware = []*world.Middleware{{Name: "recover", Cfg: map[string]any{}}}
	if err := Apply(newWorldApp(t), w); err != nil {
		t.Fatalf("catalog middleware rejected: %v", err)
	}
}

func checkHostileRoute(t *testing.T, rt *world.Route) {
	t.Helper()
	app := newWorldApp(t)
	w := world.New()
	w.Routes = []*world.Route{rt}
	if err := Apply(app, w); err != nil {
		t.Fatalf("%s: Apply: %v", rt.Path, err)
	}
	var res *httptest.ResponseRecorder
	survived := true
	func() {
		defer func() {
			if r := recover(); r != nil {
				survived = false
				t.Errorf("%s: panicked: %v", rt.Path, r)
			}
		}()
		res = serveGet(app, rt.Path)
	}()
	if !survived {
		return
	}
	if res.Code != http.StatusInternalServerError {
		t.Errorf("%s: status = %d, want 500", rt.Path, res.Code)
	}
	if v := res.Header().Get("X-Evil"); v != "" {
		t.Errorf("%s: response header set from action params: %q", rt.Path, v)
	}
}

func TestRouteHostileAction500sNotPanics(t *testing.T) {
	for _, rt := range []*world.Route{
		{Method: "GET", Path: "/status-expr", Action: world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"status": "len(ctx.path) * 999"}}},
		{Method: "GET", Path: "/status-nonint", Action: world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"status": "1.5"}}},
		{Method: "GET", Path: "/body-error", Action: world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"body": "ctx.nope"}}},
		{Method: "GET", Path: "/unknown-kind", Action: world.Action{Kind: world.ActionSetField, Params: map[string]any{"field": "x"}}},
	} {
		checkHostileRoute(t, rt)
	}
	app := newWorldApp(t)
	w := world.New()
	w.Routes = []*world.Route{{Method: "GET", Path: "/ok", Action: world.Action{Kind: world.ActionRespondJSON, Params: map[string]any{"status": float64(200), "body": `"fine"`}}}}
	if err := Apply(app, w); err != nil {
		t.Fatal(err)
	}
	if res := serveGet(app, "/ok"); res.Code != http.StatusOK {
		t.Errorf("healthy route: status = %d, want 200", res.Code)
	}
}

func TestPropIntReadsBigIntegers(t *testing.T) {
	if got := propInt(map[string]any{"level": json.Number("9007199254740993")}, "level"); int64(got) != 9007199254740993 {
		t.Errorf("propInt = %d, want 9007199254740993", got)
	}
}

func TestHookEventsAllMap(t *testing.T) {
	for _, when := range world.HookEvents {
		app := framework.NewApp()
		w := world.New()
		w.Hooks = append(w.Hooks, &world.Hook{ID: "h", Entity: "posts", When: when})
		if err := applyHooks(app, w); err != nil {
			t.Fatalf("world admits hook event %q but render failed: %v", when, err)
		}
		for _, other := range world.HookEvents {
			got := len(app.HookRegistry("posts").HooksFor(world.HookTypes[other]))
			if want := map[bool]int{true: 1}[other == when]; got != want {
				t.Errorf("hook %q: %d hooks on %s, want %d", when, got, other, want)
			}
		}
	}
	w := world.New()
	w.Hooks = append(w.Hooks, &world.Hook{ID: "h", Entity: "posts", When: "whenever"})
	if err := applyHooks(framework.NewApp(), w); err == nil {
		t.Error("applyHooks accepted an unknown event")
	}
}

func TestCatalogRecoverCutsStartedResponse(t *testing.T) {
	mw, err := buildRecover(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "partial")
		panic("mid-body bug")
	}))
	rec := httptest.NewRecorder()
	var v any
	func() {
		defer func() { v = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	}()
	if v != http.ErrAbortHandler || rec.Body.String() != "partial" {
		t.Fatalf("recovered=%v body=%q", v, rec.Body.String())
	}
	before := mw(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("early bug") }))
	rec = httptest.NewRecorder()
	before.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("unstarted panic: status %d, want 500", rec.Code)
	}
}

func TestRouteWriterForwardsFlushError(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &routeResponseWriter{ResponseWriter: struct{ http.ResponseWriter }{rec}}
	if err := http.NewResponseController(w).Flush(); !errors.Is(err, http.ErrNotSupported) {
		t.Fatalf("Flush = %v, want unsupported", err)
	}
	if w.wroteHeader {
		t.Fatal("unsupported flush marked response as started")
	}
	w.ResponseWriter = rec
	w.Flush()
	if !rec.Flushed || !w.wroteHeader {
		t.Fatal("successful flush did not commit response")
	}
}

func TestRefusedBlockKeepsThePage(t *testing.T) {
	for name, tc := range map[string]struct {
		node world.Node
		want string
	}{
		"card level":           {world.Node{Kind: "card", Props: map[string]any{"heading": "Sales", "level": float64(7)}}, "Sales"},
		"card control byte":    {world.Node{Kind: "card", Props: map[string]any{"heading": "Sales", "href": "/a\u000bb"}}, "Sales"},
		"card other host":      {world.Node{Kind: "card", Props: map[string]any{"heading": "Sales", "href": "//evil.example"}}, "Sales"},
		"callout empty":        {world.Node{Kind: "callout", Props: map[string]any{"heading": "Sales"}}, `unknown kind "callout"`},
		"callout empty child":  {world.Node{Kind: "callout", Children: []world.Node{{Kind: "text"}}}, `unknown kind "callout"`},
		"button other host":    {world.Node{Kind: "link_button", Props: map[string]any{"label": "Sales", "href": "//evil.example"}}, `unknown kind "link_button"`},
		"button split slashes": {world.Node{Kind: "link_button", Props: map[string]any{"label": "Sales", "href": "/ /evil.example"}}, `unknown kind "link_button"`},
	} {
		t.Run(name, func(t *testing.T) {
			w := world.New()
			w.Pages["/p"] = &world.Page{Path: "/p", Name: "p", Tree: world.Node{Kind: "div", Children: []world.Node{
				tc.node, {Kind: "paragraph", Props: map[string]any{"text": "still here"}},
			}}}
			app := framework.NewApp()
			if err := Apply(app, w); err != nil {
				t.Fatal(err)
			}
			rec := serveGet(app, "/p")
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "still here") || !strings.Contains(body, tc.want) {
				t.Fatalf("status %d, want 200 with %q and next block", rec.Code, tc.want)
			}
			if strings.Contains(body, "evil.example") {
				t.Fatal("refused href reached the page")
			}
		})
	}
}

func checkKindKeyFuzz(t *testing.T, kind string, base map[string]any, key string, values []any, children [][]world.Node) {
	t.Helper()
	for _, value := range values {
		for _, kids := range children {
			checkRenders(t, world.Node{Kind: kind, Props: map[string]any{key: value}, Children: kids})
			props := maps.Clone(base)
			if props == nil {
				props = map[string]any{}
			}
			props[key] = value
			checkRenders(t, world.Node{Kind: kind, Props: props, Children: kids})
		}
	}
}

func TestTypedKindsNeverPanic(t *testing.T) {
	needed := map[string]map[string]any{
		"page_header": {"title": "t"}, "hero": {"title": "t"}, "section": {"heading": "t"},
		"card": {"heading": "t"}, "link_button": {"label": "t", "href": "/x"},
		"callout": {"title": "t"}, "stat_card": {"label": "t", "value": "1"},
		"stat_row": nil, "stat_grid": nil, "stack": nil, "cluster": nil, "grid": nil, "divider": nil,
	}
	keys := []string{"title", "text", "subtitle", "description", "eyebrow", "heading", "heading_level", "level",
		"id", "href", "variant", "status", "size", "external", "label", "value", "trend", "direction", "gap",
		"align", "justify", "no_wrap", "min", "orientation"}
	values := []any{"", " ", "x", "\u000b", "//e", "/ /e", `/a\b`, "javascript:x", "/%0a", float64(7), float64(-1), float64(1e30), true, nil, []any{"a"}, map[string]any{"a": nil}}
	children := [][]world.Node{nil, {{Kind: "text"}}, {{Kind: "text", Props: map[string]any{"value": "x"}}}}
	for kind, base := range needed {
		for _, key := range keys {
			checkKindKeyFuzz(t, kind, base, key, values, children)
		}
	}
}

func checkRenders(t *testing.T, n world.Node) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("%s %q panicked: %v", n.Kind, n.Props, r)
		}
	}()
	RenderNode(n)
}

func TestEveryListedPropIsDrawn(t *testing.T) {
	for kind, props := range world.BlockPropNames {
		for prop, names := range props {
			for _, name := range names {
				if !changesPreview(kind, prop, name) {
					t.Errorf("%s: %q does not change what the preview draws", kind, name)
				}
			}
		}
	}
}

func changesPreview(kind, prop, name string) bool {
	without := map[string]any{"label": "t", "href": "/x", "value": "1"}
	if kind != "section" {
		without["title"] = "t"
	}
	if kind == "card" || kind == "section" && prop != "label" {
		without["heading"] = "t"
	}
	if kind == "stat_card" && prop == "direction" {
		without["trend"] = "2%"
	}
	for _, other := range world.BlockPropNames[kind][prop] {
		delete(without, other)
	}
	value, ok := map[string]any{
		"gap": "xl", "align": "center", "justify": "between", "no_wrap": true, "min": "9rem", "heading_level": float64(4),
		"external": true, "size": "large", "orientation": "vertical", "direction": "up", "href": "/y",
		"card.variant": "flat", "callout.variant": "danger", "link_button.variant": "danger",
	}[cmp.Or(map[string]string{"variant": kind + ".variant"}[prop], prop)]
	if !ok {
		value = "marker"
	}
	with := maps.Clone(without)
	with[name] = value
	return RenderNode(world.Node{Kind: kind, Props: with}) != RenderNode(world.Node{Kind: kind, Props: without})
}
