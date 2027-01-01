package analyzers_test

import (
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

func routerFile(body string) string {
	return "package main\nimport (\"net/http\"; \"github.com/DonaldMurillo/gofastr/core/router\")\nvar _ = http.NotFound\nfunc wire(r *router.Router) {\n" + body + "\n}\n"
}

const entityImports = "package main\nimport (\"github.com/DonaldMurillo/gofastr/core/schema\"; \"github.com/DonaldMurillo/gofastr/framework\"; \"github.com/DonaldMurillo/gofastr/framework/entity\")\nvar _ = schema.String\nvar _ = entity.EntityConfig{}\n"

func hookFixture(t *testing.T, source, manifest string) []contracts.Diagnostic {
	t.Helper()
	return fixtureWith(t, contracts.DefaultConfig(), contracts.RunOptions{Analyzers: []string{"testing"}}, map[string]string{
		"main.go": source, ".gofastr/semantic-coverage.json": manifest,
	})
}

func archFixture(t *testing.T, config string, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	dir := t.TempDir()
	cp := mergeFiles(map[string]string{"go.mod": testGoMod, "gofastr.settings.yml": config}, files)
	seedFixture(t, dir, cp)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return runFixtureWith(t, dir, cfg, contracts.RunOptions{Analyzers: []string{"architecture"}})
}

func applyFixes(t *testing.T, source string) string {
	t.Helper()
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "h.go": source})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := report.Apply(); err != nil {
		t.Fatalf("apply: %v", err)
	}
	out, err := os.ReadFile(filepath.Join(dir, "h.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func authSource(mount string) string {
	return "package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/auth\"; \"github.com/DonaldMurillo/gofastr/framework\")\nfunc wire(fwApp *framework.App) {\n\tauthMgr := auth.New(auth.AuthConfig{})\n\t_ = authMgr\n\t" + mount + "\n}\n"
}

func designFixture(t *testing.T, rel, body string) []contracts.Diagnostic {
	t.Helper()
	return fixture(t, map[string]string{rel: body})
}

type stylesheetFindingExpect struct {
	line int
	sub  string
}

type stylesheetRuleCheck struct {
	ruleID   string
	rel, css string
	want     []stylesheetFindingExpect
	devRel   string
	devCSS   string
}

func assertDesignStylesheetRule(t *testing.T, tc stylesheetRuleCheck) {
	t.Helper()
	found := countRule(t, designFixture(t, tc.rel, tc.css), tc.ruleID)
	if len(found) != len(tc.want) {
		t.Fatalf("want %d %s in %s, got %d: %v", len(tc.want), tc.ruleID, tc.rel, len(found), found)
	}
	for i, w := range tc.want {
		if found[i].Line != w.line || !strings.Contains(found[i].Message, w.sub) {
			t.Errorf("finding[%d] = %+v, want line %d naming %s", i, found[i], w.line, w.sub)
		}
	}
	if tc.devRel != "" {
		if devFound := countRule(t, designFixture(t, tc.devRel, tc.devCSS), tc.ruleID); len(devFound) != 0 {
			t.Errorf("%s fired on dev stylesheet %s: %v", tc.ruleID, tc.devRel, devFound)
		}
	}
}

// --- Routing ---

func TestColonPathParameterIsReported(t *testing.T) {
	if d := assertHas(t, fixture1(t, "main.go", routerFile(`	r.Handle("GET", "/users/:id", nil)`)), contracts.RuleColonPathParam); !strings.Contains(d.Suggestion, "/users/{id}") {
		t.Errorf("suggestion = %q", d.Suggestion)
	}
}
func TestBracePathParameterIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile(`	r.Handle("GET", "/users/{id}", nil)`)), contracts.RuleColonPathParam, "brace")
}
func TestScreenColonParameterIsNotReported(t *testing.T) {
	assertNot(t, fixture1(t, "screens.go", "package main\nimport \"github.com/DonaldMurillo/gofastr/core-ui/app\"\nfunc wire(site *app.App) { site.RegisterScreen(app.NewScreen(\"/users/:id\", nil), nil) }\n"), contracts.RuleColonPathParam, "screen router")
}
func TestNonUppercaseMethodIsReportedWithAFix(t *testing.T) {
	d := assertHas(t, fixture1(t, "main.go", routerFile(`	r.Handle("post", "/orders", nil)`)), contracts.RuleNonUppercaseVerb)
	if d.Fix == nil || len(d.Fix.Edits) != 1 || d.Fix.Edits[0].New != `"POST"` {
		t.Fatalf("fix = %+v", d.Fix)
	}
}
func TestDuplicateRouteIsReportedWithinAPackage(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", routerFile("\tr.Handle(\"GET\", \"/a\", nil)\n\tr.Handle(\"GET\", \"/a\", nil)")), contracts.RuleDuplicateRoute)
}
func TestAComputedNameIsNotItsLiteralPart(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile("\tr.Group(\"/admin\"+version).Handle(\"GET\", \"/a\", nil)\n\tr.Group(\"/admin\").Handle(\"GET\", \"/a\", nil)")), contracts.RuleDuplicateRoute, "unread prefix")
}
func TestSameRouteInDifferentPackagesIsNotDuplicate(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"appa/main.go": routerFile(`	r.Handle("GET", "/healthz", nil)`), "appb/main.go": routerFile(`	r.Handle("GET", "/healthz", nil)`)}), contracts.RuleDuplicateRoute, "separate pkgs")
}
func TestRouteTableReadsEachRegistration(t *testing.T) {
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "main.go": "package main\nimport (\"net/http\"; \"github.com/DonaldMurillo/gofastr/framework\")\nfunc wire(app *framework.App, h http.Handler, name string) {\n" +
		"\tr := app.Router(); app.Entity(\"posts\", cfg); app.Entity(name, cfg); app.Entity(); framework.GroupEntity(admin, \"notes\", cfg)\n" +
		"\tuiapp.NewScreen(\"/about\", About{}); uiapp.NewScreen(\"about\", About{}); uiapp.NewScreen(name, About{}); uiapp.NewScreen()\n" +
		"\tr.Handle(\"GET\", \"/a\", h); r.HandleFunc(name, \"/b\", h); r.Handle(\"GET\", name, h); r.Handle(\"GET\")\n" +
		"\tr.Post(\"/c\", h); r.Get(\"/d\"); r.Get(); r.Post(name, h); r.Use(\"/e\", h); h.Get(\"/f\", h)\n}\n"})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	table := analyzers.Routes(pass)
	var routes, entities []string
	for _, r := range table.Routes {
		routes = append(routes, fmt.Sprintf("%s %s %q screen=%v", r.Method, r.Pattern, r.Handler, r.Screen))
	}
	for _, e := range table.Entities {
		entities = append(entities, e.Name+" in "+e.Group)
	}
	if want := []string{`GET /a "h" screen=false`, `GET /about "?" screen=true`, `POST /c "h" screen=false`, `GET /d "" screen=false`}; !slices.Equal(routes, want) {
		t.Errorf("routes = %q, want %q", routes, want)
	}
	if want := []string{"posts in ", "notes in admin"}; !slices.Equal(entities, want) {
		t.Errorf("entities = %q, want %q", entities, want)
	}
}
func TestGroupPrefixIsAppliedAndGuardsRecognised(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\nimport \"github.com/DonaldMurillo/gofastr/framework\"\nfunc wire(app *framework.App) { admin := app.Group(\"/admin\", nil); admin.Post(\"/users\", nil) }\n"), contracts.RuleUnguardedMutation, "group guard")
}
func TestUnguardedMutationIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "main.go", routerFile(`	r.Handle("DELETE", "/users/{id}", nil)`)), contracts.RuleUnguardedMutation)
}
func TestAWrappedHandlerIsGuarded(t *testing.T) {
	const head = "package main\nimport (\"net/http\"; \"github.com/DonaldMurillo/gofastr/battery/auth\"; \"github.com/DonaldMurillo/gofastr/framework\"; \"github.com/DonaldMurillo/gofastr/framework/access\"; mw \"github.com/DonaldMurillo/gofastr/core/middleware\"; \"example.com/app/local\")\nfunc wire(app *framework.App, h http.Handler, guard func(http.Handler) http.Handler) {\n\tr := app.Router()\n\t"
	for name, tc := range map[string]struct {
		route   string
		guarded bool
	}{
		"the quickstart":              {`r.Post("/posts", framework.RequirePermission("posts:write")(http.HandlerFunc(create)))`, true},
		"access package":              {`r.Post("/posts", access.RequirePermission("posts:write")(h))`, true},
		"signed in":                   {`r.Post("/posts", auth.RequireSession()(h))`, true},
		"signed in or sent to login":  {`r.Post("/posts", auth.RequireAuth("/login")(h))`, true},
		"in parentheses":              {`r.Post("/posts", ((auth.RequireSession())(h)))`, true},
		"through ServeHTTP":           {`r.Post("/posts", http.HandlerFunc(auth.RequireSession()(h).ServeHTTP))`, true},
		"role on Handle":              {`r.Handle("DELETE", "/posts/{id}", auth.RequireRole("admin")(h))`, true},
		"inside another wrapper":      {`r.Post("/posts", mw.Timeout(5)(auth.RequireSession()(h)))`, true},
		"in a chain":                  {`r.Post("/posts", mw.Chain(mw.RequestID(), auth.RequireSession())(h))`, true},
		"first in a chain":            {`r.Post("/posts", mw.Chain(auth.RequireSession(), guard)(h))`, true},
		"in a chain in a chain":       {`r.Post("/posts", mw.Chain(mw.Chain(mw.RequestID()), mw.Chain(auth.RequireSession()))(h))`, true},
		"inside a framework chain":    {`r.Post("/posts", mw.Chain(mw.RequestID(), mw.Timeout(5))(auth.RequireSession()(h)))`, true},
		"after another in a chain":    {`r.Post("/posts", mw.Chain(guard, auth.RequireSession())(h))`, false},
		"after another's chain":       {`r.Post("/posts", mw.Chain(mw.Chain(guard), auth.RequireSession())(h))`, false},
		"inside another in a chain":   {`r.Post("/posts", mw.Chain(mw.RequestID(), guard)(auth.RequireSession()(h)))`, false},
		"inside a chain from a list":  {`r.Post("/posts", mw.Chain(stack...)(auth.RequireSession()(h)))`, false},
		"parenthesized wrapper":       {`r.Post("/posts", (mw.Timeout(5))((auth.RequireSession()(h))))`, true},
		"in a net/http wrapper":       {`r.Post("/posts", http.AllowQuerySemicolons(auth.RequireSession()(h)))`, true},
		"in the app's own wrapper":    {`r.Post("/posts", publicFallback(auth.RequireSession()(h)))`, false},
		"in another package's":        {`r.Post("/posts", local.Log("x")(auth.RequireSession()(h)))`, false},
		"in a wrapper it is given":    {`r.Post("/posts", guard(auth.RequireSession()(h)))`, false},
		"in another HandlerFunc":      {`r.Post("/posts", local.HandlerFunc(auth.RequireSession()(h).ServeHTTP))`, false},
		"no guard":                    {`r.Post("/posts", mw.Timeout(5)(h))`, false},
		"a scope check passes anyone": {`r.Post("/posts", auth.RequireScope("posts:write")(h))`, false},
		"another package's name":      {`r.Post("/posts", local.RequireSession()(h))`, false},
		"a guard it cannot read":      {`r.Post("/posts", guard(h))`, false},
		"a guard inside the handler":  {`r.Post("/posts", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = auth.RequireSession() }))`, false},
		"no handler":                  {`r.Post("/posts")`, false},
		"one branch of two":           {`r.Post("/posts", byRole(auth.RequireRole("admin")(h), h))`, false},
		"one entry of a table":        {`r.Post("/posts", dispatch(map[string]http.Handler{"admin": auth.RequireRole("admin")(h), "": h}))`, false},
		"one field of a handler":      {`r.Post("/posts", &Create{Admin: auth.RequireRole("admin")(h)})`, false},
		"a guard handed over":         {`r.Post("/posts", newHandler(h, auth.RequireSession()))`, false},
		"a guard as the handler":      {`r.Post("/posts", newHandler(auth.RequireSession()))`, false},
		"a wrapper that may skip it":  {`r.Post("/posts", optional(auth.RequireSession())(h))`, false},
		"another package's chain":     {`r.Post("/posts", local.Chain(auth.RequireSession())(h))`, false},
		"a guarded handler's field":   {`r.Post("/posts", auth.RequireSession()(h).Public)`, false},
		"a constructor never applied": {`r.Post("/posts", newHandler(auth.RequireSession))`, false},
	} {
		ds := fixture1(t, "main.go", head+tc.route+"\n}\n")
		if tc.guarded {
			assertNot(t, ds, contracts.RuleUnguardedMutation, name)
			continue
		}
		t.Run(name, func(t *testing.T) { assertHas(t, ds, contracts.RuleUnguardedMutation) })
	}
}
func TestInPageStateAsRouteFiresOnlyForUIApps(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile(`	r.Handle("GET", "/orders/page/{n}", nil)`)), contracts.RuleStateAsRoute, "headless")
	ds := fixture(t, map[string]string{"main.go": routerFile(`	r.Handle("GET", "/orders/page/{n}", nil)`), "page.go": "package main\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc page() any { return html.Text(\"orders\") }\n"})
	if d := assertHas(t, ds, contracts.RuleStateAsRoute); d.Severity != contracts.SeverityInfo {
		t.Errorf("severity = %v, want info", d.Severity)
	}
}
func TestStateRouteWordListSparesResourcesAndClientState(t *testing.T) {
	pageGo := "package main\nimport \"github.com/DonaldMurillo/gofastr/core-ui/html\"\nfunc page() any { return html.Text(\"x\") }\n"
	for _, r := range []string{`r.Handle("GET", "/order/{id}", nil)`, `r.Handle("GET", "/docs/{page}", nil)`, `r.Handle("GET", "/map/{lat}/{lng}/{zoom}", nil)`, `r.Handle("GET", "/metrics/chart/{range}", nil)`} {
		assertNot(t, fixture(t, map[string]string{"main.go": routerFile("\t" + r), "page.go": pageGo}), contracts.RuleStateAsRoute, r)
	}
}

// --- Security ---

func TestSQLConcatWithRequestDataIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, req struct{ Email string }) { _, _ = db.Query(\"SELECT * FROM users WHERE email = '\" + req.Email + \"'\") }\n"), contracts.RuleSQLStringConcat)
}
func TestSQLConcatRawStringAndSplitLines(t *testing.T) {
	assertHas(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, req struct{ Email string }) { _, _ = db.Query(`SELECT * FROM users WHERE email = '` + req.Email + `'`) }\n"), contracts.RuleSQLStringConcat)
	assertOne(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, req struct{ Email string }) {\n\t_, _ = db.Query(\n\t\t\"SELECT * FROM users WHERE email = '\" +\n\t\treq.Email + \"'\")\n}\n"), contracts.RuleSQLStringConcat)
	assertNot(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, email string) { _, _ = db.Query(`SELECT * FROM users WHERE email = $1`, email) }\n"), contracts.RuleSQLStringConcat, "placeholder")
}
func TestSQLPlaceholderIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, email string) { _, _ = db.Query(\"SELECT * FROM users WHERE email = $1\", email) }\n"), contracts.RuleSQLStringConcat, "placeholder")
}
func TestSQLEscapedPercentIsNotQuotedInterp(t *testing.T) {
	assertNot(t, fixture1(t, "db.go", "package main\nimport \"fmt\"\nfunc f(table string) string { return fmt.Sprintf(\"UPDATE %s SET at = CAST(strftime('%%s','now') AS INTEGER) WHERE id = 1\", table) }\n"), contracts.RuleSQLStringConcat, "escaped %%s")
	assertHas(t, fixture1(t, "db.go", "package main\nimport \"fmt\"\nfunc f(name string) string { return fmt.Sprintf(\"UPDATE t SET at = 1 WHERE name = '%s'\", name) }\n"), contracts.RuleSQLStringConcat)
}
func TestSQLConcatRespectsLegacyAnnotation(t *testing.T) {
	assertNot(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, req struct{ Email string }) {\n\t// safe-sql: fixed allow-list\n\t_, _ = db.Query(\"SELECT * FROM users WHERE email = '\" + req.Email + \"'\")\n}\n"), contracts.RuleSQLStringConcat, "safe-sql")
}
func TestInsecureCookieIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "h.go", "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter, token string) { http.SetCookie(w, &http.Cookie{Name: \"sid\", Value: token}) }\n"), contracts.RuleInsecureCookie, "HttpOnly", "Secure", "SameSite")
}
func TestCookieFixSingleLineLiteral(t *testing.T) {
	got := applyFixes(t, "package main\n\nimport \"net/http\"\n\nfunc f(w http.ResponseWriter, token string) {\n\thttp.SetCookie(w, &http.Cookie{Name: \"sid\", Value: token})\n}\n")
	for _, want := range []string{"HttpOnly: true", "Secure:   true", "SameSite: http.SameSiteLaxMode"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q:\n%s", want, got)
		}
	}
	if formatted, err := format.Source([]byte(got)); err != nil || string(formatted) != got {
		t.Fatalf("not gofmt-clean (err=%v):\n%s", err, got)
	}
}
func TestCookieFixMultiLineLiteralWithTrailingComma(t *testing.T) {
	got := applyFixes(t, "package main\n\nimport \"net/http\"\n\nfunc f(w http.ResponseWriter, token string) {\n\thttp.SetCookie(w, &http.Cookie{\n\t\tName:  \"sid\",\n\t\tValue: token,\n\t\tPath:  \"/\",\n\t})\n}\n")
	if !strings.Contains(got, "SameSite: http.SameSiteLaxMode") {
		t.Fatalf("not fixed:\n%s", got)
	}
	if formatted, err := format.Source([]byte(got)); err != nil || string(formatted) != got {
		t.Fatalf("not gofmt-clean (err=%v):\n%s", err, got)
	}
	assertNot(t, fixture1(t, "h.go", got), contracts.RuleInsecureCookie, "fixed")
}
func TestCookieFixPreservesAPartialLiteral(t *testing.T) {
	got := applyFixes(t, "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter, token string) { http.SetCookie(w, &http.Cookie{Name: \"sid\", Value: token, SameSite: http.SameSiteStrictMode}) }\n")
	if !strings.Contains(got, "http.SameSiteStrictMode") || strings.Contains(got, "SameSiteLaxMode") || !strings.Contains(got, "HttpOnly: true") || !strings.Contains(got, "Secure:") {
		t.Errorf("unexpected fix:\n%s", got)
	}
}
func TestCookieFixSetsAnExplicitFalseInPlace(t *testing.T) {
	const added = "\n\t\tHttpOnly: true,\n\t\tSecure:   true,\n\t\tSameSite: http.SameSiteLaxMode,\n\t}"
	const source = "package main\n\nimport \"net/http\"\n\nfunc f(w http.ResponseWriter, v string) {\n\thttp.SetCookie(w, &http.Cookie%s)\n}\n"
	for name, tc := range map[string][2]string{
		"false in the middle":                       {`{HttpOnly: false, Name: "s", Value: v, Secure: true, SameSite: http.SameSiteLaxMode}`, `{HttpOnly: true, Name: "s", Value: v, Secure: true, SameSite: http.SameSiteLaxMode}`},
		"false last, one absent":                    {`{Name: "s", Value: v, Secure: true, HttpOnly: false}`, "{Name: \"s\", Value: v, Secure: true, HttpOnly: true,\n\t\tSameSite: http.SameSiteLaxMode,\n\t}"},
		"false before a comment that names a comma": {`{Name: "s", Value: v, Secure: false, HttpOnly: false /* js, reads it */}`, "{Name: \"s\", Value: v, Secure: true, HttpOnly: true, /* js, reads it */\n\t\tSameSite: http.SameSiteLaxMode,\n\t}"},
		"a comma only in the last comment":          {`{Name: "s", Value: v /* a, b */}`, `{Name: "s", Value: v, /* a, b */` + added},
	} {
		t.Run(name, func(t *testing.T) {
			if got, want := applyFixes(t, fmt.Sprintf(source, tc[0])), fmt.Sprintf(source, tc[1]); got != want {
				t.Errorf("got:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}
func TestSecureCookieIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "h.go", "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter, tok string) { http.SetCookie(w, &http.Cookie{Name: \"sid\", Value: tok, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode}) }\n"), contracts.RuleInsecureCookie, "secure")
}
func TestCookieDeletionIsNotReported(t *testing.T) {
	assertNot(t, fixture1(t, "h.go", "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter) { http.SetCookie(w, &http.Cookie{Name: \"sid\", Value: \"\", Path: \"/\", MaxAge: -1}) }\n"), contracts.RuleInsecureCookie, "deletion")
}
func TestHardcodedSecretShapeIsReported(t *testing.T) {
	if d := assertHas(t, fixture1(t, "cfg.go", "package main\nvar apiKey = \"sk-live-9f3c2a1b8e7d6c5f4a3b2c1d\"\n"), contracts.RuleHardcodedSecret); strings.Contains(d.Snippet, "9f3c2a1b") {
		t.Error("secret echoed in snippet")
	}
}
func TestSecretNamedFieldsHoldingIdentifiersAreClean(t *testing.T) {
	assertNot(t, fixture1(t, "cols.go", "package main\ntype cols struct{ PasswordHash, TokenKind, APIKeyHeader string }\nvar c = cols{PasswordHash: \"password_hash\", TokenKind: \"TokenExpired\", APIKeyHeader: \"X-Api-Key\"}\nconst secretKeyEnv = \"STRIPE_API_KEY\"\nconst i18nPasswordLabel = \"ui.auth.password\"\n"), contracts.RuleHardcodedSecret, "identifiers")
}

// --- Data, Performance, Rendering ---

func TestIgnoredExecIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, id string) { _, _ = db.Exec(\"DELETE FROM sessions WHERE id = $1\", id) }\n"), contracts.RuleIgnoredExec)
}
func TestIgnoredExecRespectsBestEffortAnnotation(t *testing.T) {
	assertNot(t, fixture1(t, "db.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, id string) {\n\t// best-effort: cleanup\n\t_, _ = db.Exec(\"DELETE FROM sessions WHERE id = $1\", id)\n}\n"), contracts.RuleIgnoredExec, "best-effort")
}
func TestBareExecStatementIsReported(t *testing.T) {
	assertCount(t, fixture1(t, "seed.go", "package main\nimport (\"context\"; \"database/sql\")\nfunc seed(ctx context.Context, db *sql.DB, tx *sql.Tx) {\n\tdb.Exec(\"INSERT INTO posts (title) VALUES ('hello')\")\n\ttx.ExecContext(ctx, \"DELETE FROM posts\")\n\tdefer db.Exec(\"DELETE FROM sessions\")\n}\n"), contracts.RuleIgnoredExec, 3)
}
func TestCheckedOrAnnotatedBareExecIsQuiet(t *testing.T) {
	assertNot(t, fixture1(t, "seed.go", "package main\nimport (\"database/sql\"; \"text/template\"; \"os\")\nfunc seed(db *sql.DB, t *template.Template) error {\n\tif _, err := db.Exec(\"INSERT INTO posts (title) VALUES ('a')\"); err != nil { return err }\n\tres, err := db.Exec(\"DELETE FROM posts\"); _ = res\n\t// best-effort: dropped on boot\n\tdb.Exec(\"DELETE FROM scratch\")\n\tt.Execute(os.Stdout, nil); return err\n}\n"), contracts.RuleIgnoredExec, "checked/annotated")
}
func TestRegexpCompiledInFunctionIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "s.go", "package main\nimport \"regexp\"\nfunc slugify(s string) string { return regexp.MustCompile(`[^a-z]+`).ReplaceAllString(s, \"-\") }\n"), contracts.RuleRegexpCompilePerCall)
}
func TestPackageLevelRegexpIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "s.go", "package main\nimport \"regexp\"\nvar reSlug = regexp.MustCompile(`[^a-z]+`)\nfunc slugify(s string) string { return reSlug.ReplaceAllString(s, \"-\") }\n"), contracts.RuleRegexpCompilePerCall, "pkg level")
}
func TestQueryInLoopParameterisedByTheItemIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "n1.go", "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, ids []string) { for _, id := range ids { _ = db.QueryRow(\"SELECT name FROM users WHERE id = $1\", id) } }\n"), contracts.RuleQueryInLoop)
}
func TestBatchStatementLoopIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "ddl.go", "package main\nimport \"database/sql\"\nfunc migrate(db *sql.DB, stmts []string) error { for _, ddl := range stmts { if _, err := db.Exec(ddl); err != nil { return err } }; return nil }\n"), contracts.RuleQueryInLoop, "batch DDL")
}
func TestBespokeCSSIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "page.go", "package main\nconst css = `.card { border-radius: 8px; padding: 16px; }`\n"), contracts.RuleBespokeCSS)
}
func TestGoCompositeLiteralIsNotCSS(t *testing.T) {
	assertNot(t, fixture1(t, "gen.go", "package main\ntype file struct{ name, content string }\nfunc f(data []byte) []file { return []file{{name: \"icon.png\", content: string(data)}} }\n"), contracts.RuleBespokeCSS, "composite lit")
}
func TestCSSInACommentIsNotReported(t *testing.T) {
	assertNot(t, fixture1(t, "doc.go", "package main\n// fontFaceCSS holds the @font-face rules.\nvar fontFaceCSS string\n"), contracts.RuleBespokeCSS, "comment")
}
func TestShortVarDeclarationIsNotCSS(t *testing.T) {
	assertNot(t, fixture1(t, "x.go", "package app\nfunc f() string { fill := \"var(--color-surface)\"; stroke := \"var(--color-border)\"; _ = stroke; return fill }\n"), contracts.RuleBespokeCSS, ":=")
}
func TestCSSVarValueInGoStringIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "page.go", "package main\nconst css = `.my-card { padding: var(--spacing-md); }`\n"), contracts.RuleBespokeCSS)
}
func TestStructLiteralWithCSSValueIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "m.go", "package main\ntype palette struct{ color string }\nvar p = palette{color: \"#fff\"}\n"), contracts.RuleBespokeCSS)
}
func TestBespokeCSSMessageNamesTheTrigger(t *testing.T) {
	assertOne(t, fixture1(t, "page.go", "package main\nconst css = `.my-card { border-radius: 8px; }`\n"), contracts.RuleBespokeCSS, "matched", "border-radius:")
}
func TestHardNavigationIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "js.go", "package main\nconst script = `document.getElementById('x').onclick = () => { location.href = '/orders' }`\n"), contracts.RuleHardNavigation)
}
func TestBespokeEventSourceIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "js.go", "package main\nconst script = `const es = new EventSource('/my-feed')`\n"), contracts.RuleBespokeEventSource)
}

// --- Entities, Hooks, Roles, Events ---

func TestUnscopedPIIEntityIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "e.go", entityImports+"func wire(app *framework.App) { app.Entity(\"profiles\", entity.EntityConfig{Fields: []schema.Field{{Name: \"email\", Type: schema.String}, {Name: \"phone\", Type: schema.String}}}) }\n"), contracts.RuleUnscopedPII, "email")
}
func TestBadOnDeleteKeepsPIIFinding(t *testing.T) {
	src := entityImports + "func wire(app *framework.App) { app.Entity(\"customers\", entity.EntityConfig{Fields: []schema.Field{{Name: \"id\", Type: schema.String}, {Name: \"email\", Type: schema.String}}, Relations: []entity.Relation{{Type: entity.RelManyToOne, Name: \"company\", Entity: \"companies\", OnDelete: entity.OnDeleteAction(\"UnsupportedAction\")}}}) }\n"
	assertOne(t, fixture1(t, "e.go", src), contracts.RuleUnscopedPII, "customers", "email")
}
func TestOwnerScopedEntityIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"func wire(app *framework.App) { app.Entity(\"profiles\", entity.EntityConfig{Fields: []schema.Field{{Name: \"email\", Type: schema.String}}, Scope: &entity.ScopeConfig{OwnerField: \"user_id\"}}) }\n"), contracts.RuleUnscopedPII, "OwnerField")
}
func TestEntityWithoutReadAccessIsStillUnscoped(t *testing.T) {
	for _, acc := range []string{`Read: ""`, `Read: "", Create: "profiles:create"`} {
		assertHas(t, fixture1(t, "e.go", entityImports+"func wire(app *framework.App) { app.Entity(\"profiles\", entity.EntityConfig{Fields: []schema.Field{{Name: \"email\", Type: schema.String}}, Exposure: &entity.ExposureConfig{Access: entity.AccessControl{"+acc+"}}}) }\n"), contracts.RuleUnscopedPII)
	}
}
func TestPublicEntityIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "e.go", entityImports+"func wire(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}, Exposure: &entity.ExposureConfig{Public: true}}) }\n"), contracts.RulePublicEntity)
}
func TestEntityWithUnreadableFieldsIsNotGuessedAt(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"func userFields() []schema.Field { return nil }\nfunc wire(app *framework.App) { app.Entity(\"profiles\", entity.EntityConfig{Fields: userFields()}) }\n"), contracts.RuleUnscopedPII, "unreadable fields")
}
func TestCrudEntityWithoutAuthIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "e.go", entityImports+"func wire(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}}) }\n"), contracts.RuleCrudWithoutAuth, "posts")
}
func TestCrudEntityWithAuthWiredIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", "package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/auth\"; \"github.com/DonaldMurillo/gofastr/core/schema\"; \"github.com/DonaldMurillo/gofastr/framework\"; \"github.com/DonaldMurillo/gofastr/framework/entity\")\nfunc wire(app *framework.App) { mgr := auth.New(auth.AuthConfig{}); app.Use(auth.SessionMiddleware(mgr)); app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}}) }\n"), contracts.RuleCrudWithoutAuth, "auth wired")
}
func TestPublicEntityIsCleanOfCrudWithoutAuth(t *testing.T) {
	assertNot(t, fixture1(t, "e.go", entityImports+"func wire(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}, Exposure: &entity.ExposureConfig{Public: true}}) }\n"), contracts.RuleCrudWithoutAuth, "Public")
}
func TestUnexercisedEventSubscriberIsReported(t *testing.T) {
	src := "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework/event\")\nfunc wire(bus *event.EventBus) { bus.On(\"order.placed\", func(context.Context, event.Event) error { return nil }); bus.Subscribe(\"order.refunded\", func(context.Context, event.Event) error { return nil }) }\n"
	assertOne(t, hookFixture(t, src, `{"version":1,"routes":{},"entities":{},"hooks":{},"events":["order.placed"]}`), contracts.RuleEventNotEmitted, "order.refunded")
}
func TestSubscribeOnANonEventTypeIsIgnored(t *testing.T) {
	assertNot(t, hookFixture(t, "package main\ntype store struct{}\nfunc (s *store) On(key string, fn func()) {}\nfunc wire(s *store) { s.On(\"some.key\", func() {}) }\n", `{"version":1,"routes":{},"entities":{},"hooks":{},"events":[]}`), contracts.RuleEventNotEmitted, "non-event")
}
func TestTypedHookRegistrationsAreDiscovered(t *testing.T) {
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "hooks.go": "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework\")\ntype Post struct{ Title string }\nfunc wire(app *framework.App) { framework.OnBeforeCreate[Post](app, \"posts\", func(context.Context, *Post) error { return nil }); framework.OnAfterDelete(app, \"comments\", func(context.Context, string) error { return nil }) }\n"})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, h := range analyzers.Hooks(pass) {
		got[h.Entity] = h.Type
	}
	if got["posts"] != "beforecreate" || got["comments"] != "afterdelete" {
		t.Errorf("hooks = %v", got)
	}
}

const hookSource = "package main\nimport (\"context\"; \"github.com/DonaldMurillo/gofastr/framework\")\ntype Post struct{ Title, Slug string }\nfunc wire(app *framework.App) { framework.OnBeforeCreate[Post](app, \"posts\", func(ctx context.Context, p *Post) error { p.Slug = p.Title; return nil }) }\n"

func TestUnfiredHookIsReported(t *testing.T) {
	assertOne(t, hookFixture(t, hookSource, `{"version":1,"routes":{},"entities":{},"hooks":{}}`), contracts.RuleHookNotFired, "beforecreate", "posts")
}
func TestFiredHookIsNotReported(t *testing.T) {
	assertNot(t, hookFixture(t, hookSource, `{"version":1,"routes":{},"entities":{},"hooks":{"posts":["beforecreate"]}}`), contracts.RuleHookNotFired, "fired")
}
func TestInlineSuppressionSilencesAFinding(t *testing.T) {
	assertNot(t, fixture1(t, "h.go", "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter, tok string) {\n\t//gofastr:allow(GOFASTR1404) double-submit CSRF\n\thttp.SetCookie(w, &http.Cookie{Name: \"csrf\", Value: tok})\n}\n"), contracts.RuleInsecureCookie, "suppressed")
}
func TestStaleSuppressionIsReported(t *testing.T) {
	assertHas(t, fixture1(t, "clean.go", "package main\n//gofastr:allow(GOFASTR1404) stale\nfunc f() {}\n"), contracts.RuleSuppressionStale)
}
func TestReportIsDeterministic(t *testing.T) {
	files := map[string]string{"main.go": routerFile("\tr.Handle(\"get\", \"/a/:id\", nil)\n\tr.Handle(\"POST\", \"/b\", nil)"), "db.go": "package main\nimport \"regexp\"\nfunc f() { _ = regexp.MustCompile(`x`) }\n"}
	render := func() string {
		var b strings.Builder
		for _, d := range fixture(t, files) {
			fmt.Fprintf(&b, "%s|%s|%d\n", d.RuleID, d.File, d.Line)
		}
		return b.String()
	}
	first := render()
	for i := 1; i < 3; i++ {
		if got := render(); got != first {
			t.Fatalf("run %d differs:\n%s\nvs\n%s", i, got, first)
		}
	}
}
func TestUnexercisedRoleIsReported(t *testing.T) {
	src := "package main\nimport \"github.com/DonaldMurillo/gofastr/framework/access\"\nfunc wire(p *access.RolePolicy) { p.Grant(\"editor\", \"posts:write\"); p.Grant(\"support\", \"orders:read\", \"orders:refund\") }\n"
	assertOne(t, hookFixture(t, src, `{"version":1,"routes":{},"entities":{},"hooks":{},"roles":["editor"]}`), contracts.RuleRoleNotExercised, "support")
}
func TestGrantOnANonPolicyTypeIsIgnored(t *testing.T) {
	assertNot(t, hookFixture(t, "package main\ntype ledger struct{}\nfunc (l *ledger) Grant(string, int) {}\nfunc wire(l *ledger) { l.Grant(\"acct-1\", 500) }\n", `{"version":1,"routes":{},"entities":{},"hooks":{},"roles":[]}`), contracts.RuleRoleNotExercised, "non-policy")
}

// --- Architecture & AI guidance ---

const layerConfig = "\ncontracts:\n  architecture:\n    layers:\n      - name: app\n        packages: [\"app/**\"]\n      - name: core\n        packages: [\"core/**\"]\n"

func TestUpwardImportIsReported(t *testing.T) {
	assertOne(t, archFixture(t, layerConfig, map[string]string{"app/app.go": "package app\nfunc Run() {}\n", "core/core.go": "package core\nimport _ \"example.com/app/app\"\n"}), contracts.RuleLayerViolation, "core", "app")
}
func TestDownwardImportIsClean(t *testing.T) {
	assertNot(t, archFixture(t, layerConfig, map[string]string{"app/app.go": "package app\nimport _ \"example.com/app/core\"\n", "core/core.go": "package core\nfunc Helper() {}\n"}), contracts.RuleLayerViolation, "downward")
}
func TestSameLayerImportIsClean(t *testing.T) {
	assertNot(t, archFixture(t, "\ncontracts:\n  architecture:\n    layers:\n      - name: core\n        packages: [\"core/**\"]\n", map[string]string{"core/a/a.go": "package a\nimport _ \"example.com/app/core/b\"\n", "core/b/b.go": "package b\nfunc F() {}\n"}), contracts.RuleLayerViolation, "same layer")
}
func TestForbiddenImportIsReportedWithItsReason(t *testing.T) {
	d := assertHas(t, archFixture(t, "\ncontracts:\n  architecture:\n    forbid:\n      - from: \"core/**\"\n        to: \"heavy/**\"\n        reason: \"core must stay linkable without the decoders\"\n", map[string]string{"core/core.go": "package core\nimport _ \"example.com/app/heavy\"\n", "heavy/heavy.go": "package heavy\nfunc F() {}\n"}), contracts.RuleForbiddenImport)
	if !strings.Contains(d.Suggestion, "linkable without the decoders") {
		t.Errorf("suggestion = %q", d.Suggestion)
	}
}
func TestArchitectureIsSilentWhenUnconfigured(t *testing.T) {
	assertNot(t, archFixture(t, "contracts:\n  exempt: []\n", map[string]string{"core/core.go": "package core\nimport _ \"example.com/app/app\"\n", "app/app.go": "package app\nfunc Run() {}\n"}), contracts.RuleLayerViolation, "unconfigured")
}
func TestHandrolledCRUDIsReported(t *testing.T) {
	if d := assertHas(t, fixture1(t, "main.go", routerFile("\tr.Handle(\"GET\", \"/posts\", nil)\n\tr.Handle(\"POST\", \"/posts\", nil)\n\tr.Handle(\"DELETE\", \"/posts/{id}\", nil)")), contracts.RuleHandrolledCRUD); !strings.Contains(d.Suggestion, "app.Entity") {
		t.Errorf("suggestion = %q", d.Suggestion)
	}
}
func TestTwoRoutesOnAResourceIsNotHandrolledCRUD(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile("\tr.Handle(\"GET\", \"/posts\", nil)\n\tr.Handle(\"POST\", \"/posts/{id}/publish\", nil)")), contracts.RuleHandrolledCRUD, "2 routes")
}
func TestDeclaredEntitySuppressesHandrolledCRUD(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": routerFile("\tr.Handle(\"GET\", \"/posts\", nil)\n\tr.Handle(\"POST\", \"/posts\", nil)\n\tr.Handle(\"DELETE\", \"/posts/{id}\", nil)"), "entities.go": entityImports + "func declare(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}}) }\n"}), contracts.RuleHandrolledCRUD, "declared entity")
}
func TestFrameworkInternalRoutesAreNotResources(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", routerFile("\tr.Handle(\"GET\", \"/healthz\", nil)\n\tr.Handle(\"POST\", \"/mcp\", nil)\n\tr.Handle(\"DELETE\", \"/mcp\", nil)\n\tr.Handle(\"PUT\", \"/mcp\", nil)")), contracts.RuleHandrolledCRUD, "/mcp")
}
func TestHandrolledBatteryIsReported(t *testing.T) {
	assertOne(t, fixture1(t, "mail.go", "package main\nimport \"net/smtp\"\nfunc send(addr string, msg []byte) error { return smtp.SendMail(addr, nil, \"a@b\", []string{\"c@d\"}, msg) }\n"), contracts.RuleHandrolledBattery, "battery/email")
}

// Apps import a module under its major version or one of its packages.
func TestBatterySignalReadsModuleVersions(t *testing.T) {
	for path, battery := range map[string]string{
		"github.com/svix/svix-webhooks/go":     "battery/webhook",
		"github.com/blevesearch/bleve/v2":      "battery/search",
		"github.com/allegro/bigcache/v3":       "battery/cache",
		"github.com/dgraph-io/ristretto/v2":    "battery/cache",
		"github.com/RichardKnop/machinery/v2":  "battery/queue",
		"github.com/mailgun/mailgun-go/v5":     "battery/email",
		"github.com/go-co-op/gocron/v2":        "framework/cron",
		"github.com/minio/minio-go/v7/pkg/set": "battery/storage",
	} {
		ds := fixture(t, map[string]string{"dep.go": "package main\n\nimport _ \"" + path + "\"\n"})
		if d := assertHas(t, ds, contracts.RuleHandrolledBattery); !strings.Contains(d.Message, battery) {
			t.Errorf("%s: message does not name %s: %q", path, battery, d.Message)
		}
	}
	for _, path := range []string{"github.com/minio/minio-gopher", "github.com/robfig/crontab", "example.com/net/smtp"} {
		ds := fixture(t, map[string]string{"dep.go": "package main\n\nimport _ \"" + path + "\"\n"})
		assertNot(t, ds, contracts.RuleHandrolledBattery, path+" is another module")
	}
}

func TestUnmountedBatteryCopyIsNotHandrolled(t *testing.T) {
	body := "package auth\nimport \"golang.org/x/crypto/bcrypt\"\nfunc hash(pw []byte) ([]byte, error) { return bcrypt.GenerateFromPassword(pw, bcrypt.DefaultCost) }\n"
	stamp := func(src string) string {
		out, err := codegen.Stamp("auth.go", body, codegen.Marker{Generator: "unmount", Kind: codegen.KindScaffold, Version: "v0.91.0", Source: src})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	assertNot(t, fixture1(t, "unmounted/battery/auth/auth.go", stamp("github.com/DonaldMurillo/gofastr/battery/auth")), contracts.RuleHandrolledBattery, "unmounted auth")
	assertHas(t, fixture1(t, "unmounted/battery/email/auth.go", stamp("github.com/DonaldMurillo/gofastr/battery/email")), contracts.RuleHandrolledBattery)
}
func TestRawSQLAgainstADeclaredEntityIsReported(t *testing.T) {
	ds := fixture(t, map[string]string{
		"entities.go": entityImports + "func declare(app *framework.App) { app.Entity(\"posts\", entity.EntityConfig{Fields: []schema.Field{{Name: \"title\", Type: schema.String}}}) }\n",
		"report.go":   "package main\nimport \"database/sql\"\nfunc count(db *sql.DB) int { var n int; _ = db.QueryRow(\"SELECT COUNT(*) FROM posts\").Scan(&n); return n }\n",
	})
	assertOne(t, ds, contracts.RuleRawSQLOverRepo, "posts")
}
func TestRawSQLAgainstAnUndeclaredTableIsClean(t *testing.T) {
	assertNot(t, fixture1(t, "report.go", "package main\nimport \"database/sql\"\nfunc count(db *sql.DB) int { var n int; _ = db.QueryRow(\"SELECT COUNT(*) FROM legacy_metrics\").Scan(&n); return n }\n"), contracts.RuleRawSQLOverRepo, "undeclared")
}
func TestLayerGlobDoesNotCollideWithTheModuleName(t *testing.T) {
	ds := archFixture(t, layerConfig, map[string]string{"go.mod": "module example.com/acme/core\n\ngo 1.26\n", "app/app.go": "package app\nfunc Run() {}\n", "core/core.go": "package core\nimport _ \"example.com/acme/core/app\"\n"})
	assertHas(t, ds, contracts.RuleLayerViolation)
}
func TestUnparsableFileDoesNotStopTheRest(t *testing.T) {
	ds := fixture(t, map[string]string{"half.go": "package main\nfunc broken( {\n", "ok.go": "package main\nimport \"database/sql\"\nfunc f(db *sql.DB, id string) { _, _ = db.Exec(\"DELETE FROM sessions WHERE id = $1\", id) }\n"})
	assertHas(t, ds, contracts.RuleIgnoredExec)
	for _, d := range ds {
		if d.File == "half.go" {
			t.Errorf("reported against unparsable file: %v", d)
		}
	}
}
func TestCRLFFileIsAnalysedAndKeepsItsLineEndings(t *testing.T) {
	dir := t.TempDir()
	src := strings.Join([]string{"package main", "", `import "net/http"`, "", "func f(w http.ResponseWriter, id string) {", `	http.SetCookie(w, &http.Cookie{Name: "sid", Value: id})`, "}"}, "\r\n") + "\r\n"
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "h.go": src})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if d := assertHas(t, report.Diagnostics, contracts.RuleInsecureCookie); d.Line != 6 || strings.Contains(d.Snippet, "\r") {
		t.Errorf("bad CRLF diagnostic: %+v", d)
	}
	if _, err := report.Apply(); err != nil {
		t.Fatal(err)
	}
	fixed, err := os.ReadFile(filepath.Join(dir, "h.go"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(fixed)
	if !strings.Contains(s, "SameSite") || strings.Count(s, "\r\n") == 0 || strings.Count(s, "\n") != strings.Count(s, "\r\n") {
		t.Fatalf("CRLF broken after fix:\n%q", s)
	}
}
func TestLFFileStaysLFThroughFix(t *testing.T) {
	got := applyFixes(t, "package main\nimport \"net/http\"\nfunc f(w http.ResponseWriter, tok string) { http.SetCookie(w, &http.Cookie{Name: \"sid\", Value: tok}) }\n")
	if strings.Contains(got, "\r") || !strings.Contains(got, "SameSite") {
		t.Errorf("unexpected LF fix: %q", got)
	}
}
func TestFixDoesNotOverrideASuppression(t *testing.T) {
	src := "package main\n\nimport \"net/http\"\n\nfunc f(w http.ResponseWriter, tok string) {\n\t//gofastr:allow(GOFASTR1404) double-submit CSRF\n\thttp.SetCookie(w, &http.Cookie{Name: \"csrf\", Value: tok})\n}\n"
	if got := applyFixes(t, src); got != src {
		t.Errorf("rewrote suppressed finding:\n%s", got)
	}
}
func TestSuppressionOnACRLFFile(t *testing.T) {
	dir := t.TempDir()
	crlf := strings.Join([]string{"package main", "", `import "database/sql"`, "", "func f(db *sql.DB, id string) {", "\t//gofastr:allow(GOFASTR1601) cleanup", `	_, _ = db.Exec("DELETE FROM sessions WHERE id = $1", id)`, "}"}, "\r\n") + "\r\n"
	seedFixture(t, dir, map[string]string{"go.mod": testGoMod, "db.go": crlf})
	pass, err := contracts.NewPass(dir, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	assertNot(t, report.Diagnostics, contracts.RuleIgnoredExec, "suppressed")
	if report.Suppressed != 1 {
		t.Errorf("Suppressed = %d, want 1", report.Suppressed)
	}
}

// --- Auth wiring ---

func TestAuthConfiguredButNeverMounted(t *testing.T) {
	assertOne(t, fixture1(t, "main.go", authSource("")), contracts.RuleAuthNotWired, "reads the credential")
}
func TestAuthMountedInEveryRecognisedForm(t *testing.T) {
	for _, mount := range []string{
		"fwApp.Use(auth.SessionMiddleware(authMgr))",
		"_ = auth.RequireAuth",
		"_ = auth.WithBFFPosture(authMgr, auth.BFFPostureConfig{AllowedOrigins: []string{\"https://app.example.com\"}})",
	} {
		t.Run(mount, func(t *testing.T) {
			assertNot(t, fixture1(t, "main.go", authSource(mount)), contracts.RuleAuthNotWired, mount)
		})
	}
}
func TestAuthRuleIgnoresAModuleWithoutAuth(t *testing.T) {
	assertNot(t, fixture1(t, "main.go", "package main\nfunc main() {}\n"), contracts.RuleAuthNotWired, "no auth")
}
func TestAuthMountInOneAppDoesNotCoverAnother(t *testing.T) {
	ds := fixture(t, map[string]string{"cmd/appa/main.go": authSource("fwApp.Use(auth.SessionMiddleware(authMgr))"), "cmd/appb/main.go": authSource("")})
	if d := assertOne(t, ds, contracts.RuleAuthNotWired); !strings.Contains(d.File, "appb") {
		t.Errorf("got %q, want appb", d.File)
	}
}
func TestAuthAttributionWithoutAGoModule(t *testing.T) {
	ds := fixture(t, map[string]string{
		"go.mod":         "",
		"main.go":        "package main\nimport (\"example.com/app/setup\"; \"example.com/app/web\")\nvar _ = setup.Manager\nvar _ = web.Reader\n",
		"setup/setup.go": "package setup\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar Manager = auth.New(auth.AuthConfig{})\n",
		"web/web.go":     "package web\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar Reader = auth.RequireAuth\n",
	})
	assertNot(t, ds, contracts.RuleAuthNotWired, "no go.mod")
}
func TestAuthMountThroughADotImportIsSeen(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{"main.go": sweepAuthNew, "routes.go": "package main\nimport . \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar guard = RequireAuth\n"}), contracts.RuleAuthNotWired, "dot import")
}
func TestAuthShadowedReaderNameIsNotAMount(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": sweepAuthNew, "svc.go": "package main\nimport . \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar _ = New\ntype Opts struct{ RequireAuth bool }\nvar o = Opts{RequireAuth: true}\n"}), contracts.RuleAuthNotWired)
	assertHas(t, fixture(t, map[string]string{"main.go": sweepAuthNew, "svc.go": "package main\nimport . \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar _ = New\nfunc local() { RequireAuth := 42; println(RequireAuth) }\n"}), contracts.RuleAuthNotWired)
}
func TestAuthDeclarationNamedLikeAReaderIsNotAMount(t *testing.T) {
	assertHas(t, fixture(t, map[string]string{"main.go": sweepAuthNew, "svc.go": "package main\nimport . \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar _ = New\ntype Svc struct{}\nfunc (s *Svc) RequireAuth() {}\n"}), contracts.RuleAuthNotWired)
}
func TestAuthCrossPackageWiringIsStillCovered(t *testing.T) {
	assertNot(t, fixture(t, map[string]string{
		"main.go":    "package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/auth\"; _ \"example.com/app/web\")\nfunc wire() { _ = auth.New(auth.AuthConfig{}) }\n",
		"web/web.go": "package web\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar Reader = auth.RequireAuth\n",
	}), contracts.RuleAuthNotWired, "imported mount")
	assertNot(t, fixture(t, map[string]string{
		"main.go":        "package main\nimport (\"github.com/DonaldMurillo/gofastr/battery/auth\"; \"example.com/app/setup\")\nfunc wire() { _ = setup.Manager; _ = auth.RequireAuth }\n",
		"setup/setup.go": "package setup\nimport \"github.com/DonaldMurillo/gofastr/battery/auth\"\nvar Manager = auth.New(auth.AuthConfig{})\n",
	}), contracts.RuleAuthNotWired, "importing mount")
}

const testGoMod = "module example.com/app\n\ngo 1.26\n"

// fixture builds a throwaway module from a file map and runs every analyzer over it.
func fixture(t *testing.T, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	return fixtureWith(t, contracts.DefaultConfig(), contracts.RunOptions{}, files)
}

func fixture1(t *testing.T, name, body string) []contracts.Diagnostic {
	t.Helper()
	return fixture(t, map[string]string{name: body})
}

func fixtureWith(t *testing.T, cfg *contracts.Config, opts contracts.RunOptions, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	if _, ok := files["go.mod"]; !ok {
		cp := make(map[string]string, len(files)+1)
		for k, v := range files {
			cp[k] = v
		}
		cp["go.mod"] = testGoMod
		files = cp
	}
	dir := t.TempDir()
	seedFixture(t, dir, files)
	return runFixtureWith(t, dir, cfg, opts)
}

func fixtureRoot(t *testing.T, rootRel string, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	dir := t.TempDir()
	seedFixture(t, dir, files)
	return runFixtureWith(t, filepath.Join(dir, rootRel), contracts.DefaultConfig(), contracts.RunOptions{})
}

func seedFixture(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func runFixture(t *testing.T, root string) []contracts.Diagnostic {
	t.Helper()
	return runFixtureWith(t, root, contracts.DefaultConfig(), contracts.RunOptions{})
}

func runFixtureWith(t *testing.T, root string, cfg *contracts.Config, opts contracts.RunOptions) []contracts.Diagnostic {
	t.Helper()
	pass, err := contracts.NewPass(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Errors) > 0 {
		t.Fatalf("analyzer errors: %v", report.Errors)
	}
	return report.Diagnostics
}

func rules(ds []contracts.Diagnostic) map[string]int {
	out := map[string]int{}
	for _, d := range ds {
		out[d.RuleID]++
	}
	return out
}

func countRule(t *testing.T, ds []contracts.Diagnostic, rule string) []contracts.Diagnostic {
	t.Helper()
	var out []contracts.Diagnostic
	for _, d := range ds {
		if d.RuleID == rule {
			out = append(out, d)
		}
	}
	return out
}

func assertHas(t *testing.T, ds []contracts.Diagnostic, ruleID string) contracts.Diagnostic {
	t.Helper()
	for _, d := range ds {
		if d.RuleID == ruleID {
			return d
		}
	}
	t.Fatalf("expected %s; got %v", ruleID, rules(ds))
	return contracts.Diagnostic{}
}

func assertNot(t *testing.T, ds []contracts.Diagnostic, ruleID, why string) {
	t.Helper()
	for _, d := range ds {
		if d.RuleID == ruleID {
			t.Fatalf("false positive %s at %s (%s): %s", ruleID, d.Location(), why, d.Message)
		}
	}
}

func assertOne(t *testing.T, ds []contracts.Diagnostic, ruleID string, wantSubs ...string) contracts.Diagnostic {
	t.Helper()
	hs := countRule(t, ds, ruleID)
	if len(hs) != 1 {
		t.Fatalf("want 1 %s, got %d: %v", ruleID, len(hs), hs)
	}
	for _, sub := range wantSubs {
		if !strings.Contains(hs[0].Message, sub) {
			t.Errorf("%s message %q missing %q", ruleID, hs[0].Message, sub)
		}
	}
	return hs[0]
}

func assertCount(t *testing.T, ds []contracts.Diagnostic, ruleID string, want int) []contracts.Diagnostic {
	t.Helper()
	hs := countRule(t, ds, ruleID)
	if len(hs) != want {
		t.Fatalf("want %d %s, got %d: %v", want, ruleID, len(hs), hs)
	}
	return hs
}

func ruleLines(t *testing.T, ruleID, src string) []int {
	t.Helper()
	return ruleLinesNamed(t, ruleID, "main.go", src, contracts.RunOptions{})
}

func ruleLinesNamed(t *testing.T, ruleID, file, src string, opts contracts.RunOptions) []int {
	t.Helper()
	ds := fixtureWith(t, contracts.DefaultConfig(), opts, map[string]string{file: src})
	var lines []int
	for _, d := range ds {
		if d.RuleID == ruleID && d.File == file {
			lines = append(lines, d.Line)
		}
	}
	slices.Sort(lines)
	return lines
}

func diagLines(ds []contracts.Diagnostic) []int {
	out := make([]int, len(ds))
	for i, d := range ds {
		out[i] = d.Line
	}
	return out
}

func lineOf(src, needle string) int {
	idx := strings.Index(src, needle)
	if idx < 0 {
		return -1
	}
	return strings.Count(src[:idx], "\n") + 1
}

func mergeFiles(maps ...map[string]string) map[string]string {
	out := map[string]string{}
	for _, m := range maps {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func qualityFixture(t *testing.T, settingsYML string, files map[string]string, analyzer string) []contracts.Diagnostic {
	t.Helper()
	dir := t.TempDir()
	all := mergeFiles(map[string]string{"go.mod": testGoMod}, files)
	if settingsYML != "" {
		all["gofastr.settings.yml"] = settingsYML
	}
	seedFixture(t, dir, all)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return runFixtureWith(t, dir, cfg, contracts.RunOptions{Analyzers: []string{analyzer}})
}

const complexFuncSrc = `package main

type worker struct{}

func (w *worker) Run(items []int, flag bool) int {
	total := 0
outer:
	for _, x := range items {
		if x > 0 && flag || x == -1 {
			for i := 0; i < x; i++ {
				if i%2 == 0 {
					if i > 10 {
						break outer
					}
				} else if i == 3 {
					total += w.Run(nil, false)
				} else {
					total += i
				}
			}
		}
	}
	return total
}
`

func TestCognitiveComplexityRules(t *testing.T) {
	ds := qualityFixture(t, "", map[string]string{"a.go": complexFuncSrc}, "complexity")
	d := assertOne(t, ds, contracts.RuleCognitiveComplexity, "(*worker).Run", "max 15")
	if d.Line != lineOf(complexFuncSrc, "func (w *worker) Run") {
		t.Errorf("line = %d, want func decl line", d.Line)
	}

	// Tunable threshold clears the finding when raised above the score.
	assertNot(t, qualityFixture(t, "contracts:\n  complexity:\n    max: 40\n", map[string]string{"a.go": complexFuncSrc}, "complexity"), contracts.RuleCognitiveComplexity, "raised max")
	// Skippable via max: 0 or off.
	assertNot(t, qualityFixture(t, "contracts:\n  complexity:\n    max: 0\n", map[string]string{"a.go": complexFuncSrc}, "complexity"), contracts.RuleCognitiveComplexity, "max 0")
	assertNot(t, qualityFixture(t, "contracts:\n  quality: off\n", map[string]string{"a.go": complexFuncSrc}, "complexity"), contracts.RuleCognitiveComplexity, "quality off")

	// *_test.go files are scanned by default and skipped when include_tests: false.
	assertOne(t, qualityFixture(t, "", map[string]string{"a_test.go": complexFuncSrc}, "complexity"), contracts.RuleCognitiveComplexity, "(*worker).Run")
	assertNot(t, qualityFixture(t, "contracts:\n  complexity:\n    include_tests: false\n", map[string]string{"a_test.go": complexFuncSrc}, "complexity"), contracts.RuleCognitiveComplexity, "include_tests false")

	// Inline waiver above func declaration suppresses cleanly.
	waived := strings.Replace(complexFuncSrc, "func (w *worker) Run", "//gofastr:allow(GOFASTR2201) state-machine dispatcher\nfunc (w *worker) Run", 1)
	assertNot(t, qualityFixture(t, "", map[string]string{"a.go": waived}, "complexity"), contracts.RuleCognitiveComplexity, "inline waiver")
}

func dupFuncSource(fnName, v1, v2 string) string {
	return fmt.Sprintf(`package main

func %s(%s []int, %s int) int {
	sum := 0
	for idx, val := range %s {
		if val > %s {
			sum += val * 2
		} else if val < 0 {
			sum -= val
		} else {
			sum += idx + 1
		}
		if sum > 1000 {
			sum = sum - 500
		}
		if idx%%3 == 0 && val != 0 {
			sum += val + idx
		}
	}
	if sum < 0 {
		sum = -sum
	}
	return sum + %s
}
`, fnName, v1, v2, v1, v2, v2)
}

func TestDuplicateCodeRules(t *testing.T) {
	srcA := dupFuncSource("scoreOrders", "orders", "floor")
	srcB := dupFuncSource("scoreInvoices", "invoices", "minVal")

	ds := qualityFixture(t, "", map[string]string{"a.go": srcA, "b.go": srcB}, "duplication")
	found := assertCount(t, ds, contracts.RuleDuplicateCode, 2)
	if found[0].File != "a.go" || !strings.Contains(found[0].Message, "b.go:") {
		t.Errorf("unexpected first clone finding: %+v", found[0])
	}
	if found[1].File != "b.go" || !strings.Contains(found[1].Message, "a.go:") {
		t.Errorf("unexpected second clone finding: %+v", found[1])
	}

	// Tunable threshold clears when raised above clone size, or disabled via tokens: 0 / off.
	assertNot(t, qualityFixture(t, "contracts:\n  duplication:\n    tokens: 500\n", map[string]string{"a.go": srcA, "b.go": srcB}, "duplication"), contracts.RuleDuplicateCode, "raised tokens")
	assertNot(t, qualityFixture(t, "contracts:\n  duplication:\n    tokens: 0\n", map[string]string{"a.go": srcA, "b.go": srcB}, "duplication"), contracts.RuleDuplicateCode, "tokens 0")
	assertNot(t, qualityFixture(t, "contracts:\n  duplication:\n    exempt: [\"b.go\"]\n", map[string]string{"a.go": srcA, "b.go": srcB}, "duplication"), contracts.RuleDuplicateCode, "exempt peer")

	// *_test.go files are scanned by default and skipped when include_tests: false.
	assertCount(t, qualityFixture(t, "", map[string]string{"a_test.go": srcA, "b_test.go": srcB}, "duplication"), contracts.RuleDuplicateCode, 2)
	assertNot(t, qualityFixture(t, "contracts:\n  duplication:\n    include_tests: false\n", map[string]string{"a_test.go": srcA, "b_test.go": srcB}, "duplication"), contracts.RuleDuplicateCode, "include_tests false")

	// Inline waiver on each site suppresses cleanly.
	waivedA := strings.Replace(srcA, "func scoreOrders", "//gofastr:allow(GOFASTR2202) independent domain formulas\nfunc scoreOrders", 1)
	waivedB := strings.Replace(srcB, "func scoreInvoices", "//gofastr:allow(GOFASTR2202) independent domain formulas\nfunc scoreInvoices", 1)
	assertNot(t, qualityFixture(t, "", map[string]string{"a.go": waivedA, "b.go": waivedB}, "duplication"), contracts.RuleDuplicateCode, "inline waiver")

	assertDefaultDuplicationBoundary80(t)
}

func dupBoundarySource(fnName string, adds, incs int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "package main\n\nfunc %s(x int) int {\n", fnName)
	for range adds {
		b.WriteString("\tx = x + 1\n")
	}
	for range incs {
		b.WriteString("\tx++\n")
	}
	b.WriteString("\treturn x\n}\n")
	return b.String()
}

func assertDefaultDuplicationBoundary80(t *testing.T) {
	t.Helper()
	// 11 base nodes (FuncType+BlockStmt+ReturnStmt) + 12*5 + 4*2 = 79; 11 + 13*5 + 2*2 = 80.
	files79 := map[string]string{"a.go": dupBoundarySource("fnA", 12, 4), "b.go": dupBoundarySource("fnB", 12, 4)}
	files80 := map[string]string{"a.go": dupBoundarySource("fnA", 13, 2), "b.go": dupBoundarySource("fnB", 13, 2)}
	// Confirm files79 is exactly 79 nodes (flagged at tokens: 79, clean at default 80).
	d79 := assertCount(t, qualityFixture(t, "contracts:\n  duplication:\n    tokens: 79\n", files79, "duplication"), contracts.RuleDuplicateCode, 2)
	if d79[0].Evidence["tokens"] != "79" {
		t.Fatalf("expected 79-node fixture, got tokens=%q", d79[0].Evidence["tokens"])
	}
	assertNot(t, qualityFixture(t, "", files79, "duplication"), contracts.RuleDuplicateCode, "79 nodes below default 80")
	// Confirm files80 is exactly 80 nodes and flagged at default threshold 80.
	d80 := assertCount(t, qualityFixture(t, "", files80, "duplication"), contracts.RuleDuplicateCode, 2)
	if d80[0].Evidence["tokens"] != "80" {
		t.Fatalf("expected 80-node fixture at default threshold, got tokens=%q", d80[0].Evidence["tokens"])
	}
}

func runExternalFixture(t *testing.T, allow bool, settingsYML string, files map[string]string, analyzer string) *contracts.Report {
	t.Helper()
	dir := t.TempDir()
	all := mergeFiles(map[string]string{"go.mod": testGoMod, "gofastr.settings.yml": settingsYML}, files)
	seedFixture(t, dir, all)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg.AllowCommands = allow
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{analyzer}})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestExternalQualityAnalyzers(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh unavailable")
	}
	t.Setenv("GOFASTR_SECRET", "super-secret-signing-key-value")

	// Discovered config without opt-in refuses to run the command.
	denied := runExternalFixture(t, false, "contracts:\n  complexity:\n    command: [\"/bin/sh\", \"-c\", \"echo ran\"]\n",
		map[string]string{"a.go": "package main\nfunc f() {}\n"}, "complexity")
	if len(denied.Errors) == 0 || !strings.Contains(denied.Errors[0], "discovered config declares an external analyzer command") {
		t.Fatalf("expected opt-in refusal, got errors=%v", denied.Errors)
	}

	// JSON stdin/stdout + secret isolation + path traversal filtering + inline waiver.
	jsonCmd := `contracts:
  complexity:
    max: 12
    command: ["/bin/sh", "-c", "cat >/dev/null; if [ -n \"$GOFASTR_SECRET\" ]; then echo secret-leaked >&2; exit 2; fi; printf '%s' '{\"diagnostics\":[{\"file\":\"a.go\",\"line\":2,\"message\":\"custom complexity 22\"},{\"file\":\"../escape.go\",\"line\":1,\"message\":\"escaped\"}]}'"]
`
	rep := runExternalFixture(t, true, jsonCmd, map[string]string{"a.go": "package main\nfunc f() {}\n"}, "complexity")
	if len(rep.Errors) != 0 {
		t.Fatalf("unexpected analyzer errors: %v", rep.Errors)
	}
	assertOne(t, rep.Diagnostics, contracts.RuleCognitiveComplexity, "custom complexity 22")
	waivedRep := runExternalFixture(t, true, jsonCmd, map[string]string{"a.go": "package main\n//gofastr:allow(GOFASTR2201) external waiver\nfunc f() {}\n"}, "complexity")
	// Diagnostic on line 2 matches the standalone allow marker on line 2.
	assertNot(t, waivedRep.Diagnostics, contracts.RuleCognitiveComplexity, "waived external")

	// gocognit line format with exit code 1 + {threshold} and {files} expansion.
	cognitCmd := `contracts:
  complexity:
    max: 10
    command: ["/bin/sh", "-c", "printf '19 main (*S).Work %s:3:1\\n' \"$2\"; exit 1", "_", "{threshold}", "{files}"]
`
	cognitRep := runExternalFixture(t, true, cognitCmd, map[string]string{"a.go": "package main\n\nfunc f() {}\n"}, "complexity")
	if len(cognitRep.Errors) != 0 {
		t.Fatalf("gocognit-style exit 1 failed: %v", cognitRep.Errors)
	}
	assertOne(t, cognitRep.Diagnostics, contracts.RuleCognitiveComplexity, "(*S).Work", "complexity 19", "max 10")

	// Real `dupl -plumbing` (`file:start-end: duplicate of file2:start2-end2`) and colon-free variant.
	plumbingCmd := `contracts:
  duplication:
    tokens: 50
    command: ["/bin/sh", "-c", "printf 'a.go:4-18: duplicate of b.go:10-24\\nb.go:10-24 duplicate of a.go:4-18\\n'"]
`
	pRep := runExternalFixture(t, true, plumbingCmd, map[string]string{"a.go": "package main\nfunc a() {}\n", "b.go": "package main\nfunc b() {}\n"}, "duplication")
	assertCount(t, pRep.Diagnostics, contracts.RuleDuplicateCode, 2)
	if len(pRep.Diagnostics) == 2 && (!strings.Contains(pRep.Diagnostics[0].Message, "lines 4-18") || pRep.Diagnostics[0].Evidence["matches"] != "b.go:10-24") {
		t.Fatalf("unexpected real dupl -plumbing diagnostic: %+v", pRep.Diagnostics[0])
	}

	blockCmd := `contracts:
  duplication:
    command: ["/bin/sh", "-c", "files=$(cat); if ! printf '%s' \"$files\" | grep -q 'a.go'; then echo missing-stdin >&2; exit 2; fi; printf 'found 2 clones:\\n  a.go:1,10\\n  b.go:5,14\\nFound total 1 clone groups.\\n'", "-files"]
`
	bRep := runExternalFixture(t, true, blockCmd, map[string]string{"a.go": "package main\nfunc a() {}\n", "b.go": "package main\nfunc b() {}\n"}, "duplication")
	assertCount(t, bRep.Diagnostics, contracts.RuleDuplicateCode, 2)

	assertExternalCommandHardening(t)
}

func assertExternalCommandHardening(t *testing.T) {
	t.Helper()
	// Verify stdin JSON payload, {threshold} expansion, Evidence scrubbing, and colon format.
	colonCmd := `contracts:
  complexity:
    max: 9
    command: ["/bin/sh", "-c", "if [ \"$1\" != \"9\" ]; then echo bad-thresh >&2; exit 2; fi; printf '%s:2:4: custom colon finding\\n' \"$2\"; exit 1", "_", "{threshold}", "{files}"]
`
	cRep := runExternalFixture(t, true, colonCmd, map[string]string{"a.go": "package main\nfunc f() {}\n"}, "complexity")
	assertOne(t, cRep.Diagnostics, contracts.RuleCognitiveComplexity, "custom colon finding")

	// Unrecognized text stdout and wrong JSON schema fail closed instead of passing silently.
	for _, tc := range []struct {
		name, script, want string
	}{
		{"unrecognized text", `printf 'not a valid diagnostic line\n'`, "unrecognized output format"},
		{"wrong json key", `printf '{"issues":[{"file":"a.go","line":1,"message":"x"}]}'`, "unknown field"},
		{"missing diagnostics", `printf '{}'`, `must contain a "diagnostics" array`},
		{"trailing json", `printf '[] {}'`, "trailing JSON"},
		{"nonzero exit 2", `echo boom >&2; exit 2`, "boom"},
	} {
		cmd := fmt.Sprintf("contracts:\n  complexity:\n    command: [\"/bin/sh\", \"-c\", %q]\n", tc.script)
		rep := runExternalFixture(t, true, cmd, map[string]string{"a.go": "package main\nfunc f() {}\n"}, "complexity")
		if len(rep.Errors) == 0 || !strings.Contains(rep.Errors[0], tc.want) {
			t.Errorf("%s: got errors=%v, want %q", tc.name, rep.Errors, tc.want)
		}
	}

	// End-to-end checks for {files} in command[0], dash-prefixed filenames, path rejection, absolute root path, and Evidence scrubbing.
	badCmd0 := "contracts:\n  complexity:\n    command: [\"{files}\"]\n"
	if rep := runExternalFixture(t, true, badCmd0, map[string]string{"a.go": "package main\nfunc f() {}\n"}, "complexity"); len(rep.Errors) == 0 || !strings.Contains(rep.Errors[0], "command[0]") {
		t.Errorf("expected command[0] error, got %v", rep.Errors)
	}
	dashCmd := "contracts:\n  complexity:\n    command: [\"/bin/sh\", \"-c\", \"for a in \\\"$@\\\"; do case \\\"$a\\\" in ./-flag.go) printf '%s:2:1: dash file ok\\n' \\\"$a\\\"; exit 1;; esac; done; echo missing-dash >&2; exit 2\", \"_\", \"{files}\"]\n"
	dashRep := runExternalFixture(t, true, dashCmd, map[string]string{"-flag.go": "package main\nfunc f() {}\n"}, "complexity")
	assertOne(t, dashRep.Diagnostics, contracts.RuleCognitiveComplexity, "dash file ok")

	evCmd := `contracts:
  complexity:
    command: ["/bin/sh", "-c", "printf '%s' '[{\"file\":\"C:\\\\Windows\\\\cmd.exe\",\"line\":1,\"message\":\"win\"},{\"file\":\"unlisted.go\",\"line\":1,\"message\":\"unlisted\"},{\"file\":\"a.go\",\"line\":2,\"message\":\"scrubbed\",\"evidence\":{\"k\":\"v\\u001b[31m\"}}]'"]
`
	evRep := runExternalFixture(t, true, evCmd, map[string]string{"a.go": "package main\nfunc f() {}\n"}, "complexity")
	assertOne(t, evRep.Diagnostics, contracts.RuleCognitiveComplexity, "scrubbed")
	if len(evRep.Diagnostics) == 1 && strings.Contains(evRep.Diagnostics[0].Evidence["k"], "\x1b") {
		t.Errorf("evidence not scrubbed: %+v", evRep.Diagnostics[0].Evidence)
	}
	absCmd := "contracts:\n  complexity:\n    command: [\"/bin/sh\", \"-c\", \"printf '%s/a.go:2:1: abs path ok\\n' \\\"$1\\\"; exit 1\", \"_\", \"{root}\"]\n"
	absRep := runExternalFixture(t, true, absCmd, map[string]string{"a.go": "package main\nfunc f() {}\n"}, "complexity")
	assertOne(t, absRep.Diagnostics, contracts.RuleCognitiveComplexity, "abs path ok")
}

func TestQualityAnalyzerEdgeCases(t *testing.T) {
	// Method calling same-named method on OTHER receivers must NOT add recursion; generic recursion DOES add +1.
	src := `package main

type closer interface{ Close() error }
type Server struct{ a, b closer }

func (s *Server) Close() error {
	_ = s.a.Close()
	_ = s.b.Close()
	return nil
}

func walk[T any](x T, ch chan int, v any) {
	switch v.(type) {
	case int:
		select {
		case <-ch:
		default:
		}
	}
	fn := func() {
	outer:
		for i := 0; i < 3; i++ {
			break outer
		}
	}
	fn()
	walk[T](x, ch, v)
}
`
	diags := qualityFixture(t, "contracts:\n  complexity:\n    max: 1\n", map[string]string{"a.go": src}, "complexity")
	assertOne(t, diags, contracts.RuleCognitiveComplexity, "function walk")
	for _, d := range diags {
		if strings.Contains(d.Message, "Close") {
			t.Errorf("Close falsely flagged with recursion penalty: %+v", d)
		}
	}

	// 3-site duplicate with nested statements + two-statement block extension exercises extendRight, subsumption, and multi-peer formatting.
	dupBody := `
	total := 0
	for i := 0; i < len(xs); i++ {
		if xs[i] > 10 {
			total += xs[i] * 3
		} else if xs[i] > 0 {
			total += xs[i] + 1
		} else {
			total -= xs[i]
		}
		if total > 1000 {
			total = 1000
		}
	}
	total = total + 7
	total = total * 2
	total = total - 3
	return total
`
	f1 := "package main\nfunc f1(xs []int) int {" + dupBody + "}\n"
	f2 := "package main\nfunc f2(xs []int) int {" + dupBody + "}\n"
	f3 := "package main\nfunc f3(xs []int) int {\n\tprefix := 1\n\t_ = prefix\n" + dupBody + "}\n"
	dupDiags := qualityFixture(t, "contracts:\n  duplication:\n    tokens: 20\n", map[string]string{"f1.go": f1, "f2.go": f2, "f3.go": f3}, "duplication")
	if len(dupDiags) < 3 {
		t.Fatalf("expected >= 3 duplicate findings, got %d: %+v", len(dupDiags), dupDiags)
	}
	foundMulti := false
	for _, d := range dupDiags {
		if strings.Contains(d.Message, "+1 other") {
			foundMulti = true
		}
	}
	if !foundMulti {
		t.Errorf("expected multi-peer summary in %+v", dupDiags)
	}
}

func writeHygieneFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func runHygieneFixture(t *testing.T, files map[string]string) []contracts.Diagnostic {
	t.Helper()
	root := writeHygieneFiles(t, files)
	pass, err := contracts.NewPass(root, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"hygiene"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Errors) != 0 {
		t.Fatalf("hygiene analyzer reported execution errors: %+v", rep.Errors)
	}
	return rep.Diagnostics
}

func TestRepoHygieneContracts(t *testing.T) {
	t.Parallel()
	diags := runHygieneFixture(t, map[string]string{
		"go.mod": "module example.com/hygiene\n\ngo 1.26\n",
		"main.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
)

// TODO: configure TrustedProxies before deploying
const note = "TrustedProxies"
const leak = "/Users/dom/code/secret/config.json"

func main() {
	app := framework.NewApp()
	mgr := auth.New(auth.AuthConfig{})
	app.Use(auth.SessionMiddleware(mgr))
}
`,
		"review_phase2_test.go":    "package main\n",
		"Makefile":                 "build:\n\tgo build .\n\ntest:\n\t@echo ok\n",
		"Dockerfile":               "FROM golang:1.26\n",
		"AUDIT_NOTES.md":           "# notes\n<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\n",
		".github/workflows/ci.yml": "name: CI\n<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\n",
		"config.json":              "{\"home\": \"/Users/dom/app\"}\n<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\n",
	})
	seen := map[string]bool{}
	seenFiles := map[string]bool{}
	for _, d := range diags {
		seen[d.RuleID] = true
		seenFiles[d.RuleID+"|"+d.File] = true
	}
	for _, want := range []string{
		contracts.RuleEmptyTestRecipe,
		contracts.RuleDeployMissingProxyTrust,
		contracts.RuleConflictMarker,
		contracts.RuleProcessArtifactMarkdown,
		contracts.RuleTestFileSprawl,
		contracts.RuleLocalPathLeak,
	} {
		if !seen[want] {
			t.Errorf("expected rule %s in diagnostics: %+v", want, diags)
		}
	}
	for _, wantFile := range []string{
		contracts.RuleConflictMarker + "|.github/workflows/ci.yml",
		contracts.RuleConflictMarker + "|config.json",
		contracts.RuleLocalPathLeak + "|config.json",
	} {
		if !seenFiles[wantFile] {
			t.Errorf("expected %s in diagnostics: %+v", wantFile, diags)
		}
	}

	cleanDiags := runHygieneFixture(t, map[string]string{
		"go.mod": "module example.com/cleanhygiene\n\ngo 1.26\n",
		"main.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
)

func main() {
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{TrustedProxies: []string{"10.0.0.0/8"}}))
	mgr := auth.New(auth.AuthConfig{})
	app.Use(auth.SessionMiddleware(mgr))
}
`,
		"main_test.go":             "package main\n",
		"Makefile":                 "test:\n\tgo test -race ./...\n",
		"Dockerfile":               "FROM golang:1.26\n",
		"README.md":                "Title\n=======\nClean docs.\n",
		".github/workflows/ci.yml": "name: CI\non: [push]\n",
		".github/actions/example/node_modules/pkg/ci.yml": "<<<<<<< HEAD\na\n=======\nb\n>>>>>>> main\n",
		"config.json":           "{\"env\": \"prod\"}\n",
		"testdata/fixture.json": "{\"home\": \"/Users/dom/ignored\"}\n",
	})
	if len(cleanDiags) != 0 {
		t.Errorf("clean project produced hygiene diagnostics: %+v", cleanDiags)
	}
}

func TestRepoHygieneProxyTrustAndScoped(t *testing.T) {
	t.Parallel()
	// Aliased auth import + WithBFFPosture without TrustedProxies fires GOFASTR1420.
	aliasedDiags := runHygieneFixture(t, map[string]string{
		"go.mod": "module example.com/aliased\n\ngo 1.26\n",
		"main.go": `package main

import (
	myauth "github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
)

func helper() {}

func main() {
	helper()
	app := framework.NewApp(framework.WithBFFPosture(true))
	app.Use(myauth.SessionMiddleware(nil))
}
`,
		"fly.toml": "app = \"demo\"\n",
	})
	if len(aliasedDiags) != 1 || aliasedDiags[0].RuleID != contracts.RuleDeployMissingProxyTrust {
		t.Errorf("expected single GOFASTR1420 for aliased auth + fly.toml, got %+v", aliasedDiags)
	}

	// Blank auth import with no auth wiring stays quiet, and bare WithTrustedProxies satisfies proxy trust.
	blankImportDiags := runHygieneFixture(t, map[string]string{
		"go.mod":   "module example.com/blankauth\n\ngo 1.26\n",
		"main.go":  "package main\nimport _ \"github.com/DonaldMurillo/gofastr/battery/auth\"\nfunc main() {}\n",
		"fly.toml": "app = \"demo\"\n",
	})
	if len(blankImportDiags) != 0 {
		t.Errorf("expected zero diagnostics for blank auth import, got %+v", blankImportDiags)
	}

	withOptDiags := runHygieneFixture(t, map[string]string{
		"go.mod": "module example.com/withopt\n\ngo 1.26\n",
		"main.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func main() {
	_ = uihost.New(uihost.WithTrustedProxies("10.0.0.0/8"))
	_ = auth.New(auth.AuthConfig{})
}
`,
		"fly.toml": "app = \"demo\"\n",
	})
	if len(withOptDiags) != 0 {
		t.Errorf("expected zero diagnostics when uihost.WithTrustedProxies is called, got %+v", withOptDiags)
	}

	// Unrelated TrustedProxies reads, assignments, structs, and local no-op WithTrustedProxies must NOT silence GOFASTR1420.
	decoyDiags := runHygieneFixture(t, map[string]string{
		"go.mod": "module example.com/decoy\n\ngo 1.26\n",
		"main.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/framework"
)

type otherCfg struct{ TrustedProxies []string }

func WithTrustedProxies(cidrs ...string) {}

func main() {
	o := otherCfg{TrustedProxies: []string{"10.0.0.0/8"}}
	o.TrustedProxies = []string{"10.0.0.0/8"}
	_ = o.TrustedProxies
	WithTrustedProxies("10.0.0.0/8")
	_ = framework.NewApp()
	_ = auth.New(auth.AuthConfig{})
}
`,
		"fly.toml": "app = \"demo\"\n",
	})
	if len(decoyDiags) != 1 || decoyDiags[0].RuleID != contracts.RuleDeployMissingProxyTrust {
		t.Errorf("expected GOFASTR1420 despite unrelated TrustedProxies read/assign/struct/local func, got %+v", decoyDiags)
	}

	assertProxyTrustAssignments(t)
	assertUnreadableHygieneFails(t)

	noDeployDiags := runHygieneFixture(t, map[string]string{
		"go.mod":  "module example.com/localonly\n\ngo 1.26\n",
		"main.go": "package main\nfunc main() {}\n",
	})
	if len(noDeployDiags) != 0 {
		t.Errorf("expected zero diagnostics for minimal repo without Dockerfile/Makefile, got %+v", noDeployDiags)
	}

	assertScopedHygieneSkipsRepoChecks(t)
}

func assertProxyTrustAssignments(t *testing.T) {
	t.Helper()
	const header = "package main\nimport (\n\"github.com/DonaldMurillo/gofastr/battery/auth\"\nfw \"github.com/DonaldMurillo/gofastr/framework\"\n)\n"
	for _, tc := range []struct {
		name string
		src  string
	}{
		{"typed var", header + "func main() {\nvar cfg fw.AppConfig\ncfg.TrustedProxies = []string{\"10.0.0.0/8\"}\n_ = fw.NewApp(fw.WithConfig(cfg))\n_ = auth.New(auth.AuthConfig{})\n}\n"},
		{"inferred var value", header + "func main() {\nvar cfg = fw.AppConfig{}\ncfg.TrustedProxies = []string{\"10.0.0.0/8\"}\n_ = fw.NewApp(fw.WithConfig(cfg))\n_ = auth.New(auth.AuthConfig{})\n}\n"},
		{"inferred var pointer", header + "func main() {\nvar ptr = &fw.AppConfig{}\nptr.TrustedProxies = []string{\"10.0.0.0/8\"}\n_ = fw.NewApp(fw.WithConfig(*ptr))\n_ = auth.New(auth.AuthConfig{})\n}\n"},
		{"inferred var new", header + "func main() {\nvar ptr = new(fw.AppConfig)\nptr.TrustedProxies = []string{\"10.0.0.0/8\"}\n_ = fw.NewApp(fw.WithConfig(*ptr))\n_ = auth.New(auth.AuthConfig{})\n}\n"},
		{"short pointer assign", header + "func main() {\nptr := &fw.AppConfig{}\nptr.TrustedProxies = []string{\"10.0.0.0/8\"}\n_ = fw.NewApp(fw.WithConfig(*ptr))\n_ = auth.New(auth.AuthConfig{})\n}\n"},
		{"param field", header + "func configureProxy(cfg *fw.AppConfig) { cfg.TrustedProxies = []string{\"10.0.0.0/8\"} }\nfunc main() { var c fw.AppConfig; configureProxy(&c); _ = fw.NewApp(fw.WithConfig(c)); _ = auth.New(auth.AuthConfig{}) }\n"},
	} {
		got := runHygieneFixture(t, map[string]string{
			"go.mod":   "module example.com/assign\n\ngo 1.26\n",
			"main.go":  tc.src,
			"fly.toml": "app = \"demo\"\n",
		})
		if len(got) != 0 {
			t.Errorf("%s: expected zero diagnostics for TrustedProxies assignment, got %+v", tc.name, got)
		}
	}
}

func assertUnreadableHygieneFails(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		return
	}
	root := writeHygieneFiles(t, map[string]string{
		"go.mod":                   "module example.com/unreadable\n\ngo 1.26\n",
		"main.go":                  "package main\nfunc main() {}\n",
		"config.yaml":              "home: /Users/dom/secret\n",
		"Makefile":                 "test:\n\t@echo ok\n",
		".github/workflows/ci.yml": "name: CI\n",
	})
	for _, rel := range []string{"config.yaml", "Makefile", ".github/workflows"} {
		restrictHygieneFixturePath(t, filepath.Join(root, filepath.FromSlash(rel)))
	}
	p, err := contracts.NewPass(root, contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	rep, err := contracts.Run(p, contracts.RunOptions{Analyzers: []string{"hygiene"}})
	if err != nil {
		t.Fatalf("unexpected Run error: %v", err)
	}
	if rep.Passed() || len(rep.Errors) == 0 {
		t.Fatalf("expected unreadable repo files to fail hygiene run, got passed=%v errors=%+v", rep.Passed(), rep.Errors)
	}
	joined := strings.Join(rep.Errors, "\n")
	for _, want := range []string{"config.yaml", "Makefile", ".github/workflows"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected error mentioning %q, got %s", want, joined)
		}
	}
}

func restrictHygieneFixturePath(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	perm := info.Mode().Perm()
	t.Cleanup(func() { _ = os.Chmod(path, perm) })
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
}

func assertScopedHygieneSkipsRepoChecks(t *testing.T) {
	t.Helper()
	scopedRoot := writeHygieneFiles(t, map[string]string{
		"go.mod":         "module example.com/scopedhygiene\n\ngo 1.26\n",
		"main.go":        "package main\nconst leak = \"/Users/dom/secret\"\n",
		"Makefile":       "test:\n\t@echo ok\n",
		"AUDIT_NOTES.md": "# notes\n",
	})
	scopedPass, err := contracts.NewPassForFiles(scopedRoot, contracts.DefaultConfig(), []string{"main.go"})
	if err != nil {
		t.Fatal(err)
	}
	scopedRep, err := contracts.Run(scopedPass, contracts.RunOptions{Analyzers: []string{"hygiene"}})
	if err != nil || len(scopedRep.Errors) != 0 {
		t.Fatalf("scoped hygiene run failed: err=%v errors=%+v", err, scopedRep.Errors)
	}
	if len(scopedRep.Diagnostics) != 1 || scopedRep.Diagnostics[0].RuleID != contracts.RuleLocalPathLeak {
		t.Errorf("scoped hygiene expected only GOFASTR2206 on main.go, got %+v", scopedRep.Diagnostics)
	}
}
