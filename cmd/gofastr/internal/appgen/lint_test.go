package appgen

import (
	"encoding/json"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func assertCommonLintWarnings(t *testing.T, bp appspec.AppSpec, wants ...[]string) {
	t.Helper()
	got := CommonLintFindings(bp, t.TempDir())
	if len(got) != len(wants) {
		t.Fatalf("warnings = %q, want %d", got, len(wants))
	}
	for i, parts := range wants {
		assertContains(t, got[i], parts...)
	}
}

func TestEndpointFileLeftOutOfTheBuildWarns(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{Endpoints: []settings.Endpoint{
		{Name: "refund", Handler: "entities/orders_endpoints.go#Refund"},
		{Name: "clean", Handler: "entities/clean_windows.go#CleanWindows"},
		{Name: "sign", Handler: "entities/sign_linux_arm64.go#Sign"},
	}}
	assertCommonLintWarnings(t, bp,
		[]string{`"clean"`, "entities/clean_windows.go", "undefined: CleanWindows", "entities/clean_windows_endpoint.go"},
		[]string{`"sign"`, "entities/sign_linux_arm64.go", "undefined: Sign"},
	)
}

func TestScreenFileLeftOutOfTheBuildWarns(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{Screens: []appspec.AppSpecScreen{
		{Name: "home", Route: "/"},
		{Name: "smoke_test", Route: "/smoke"},
		{Name: "MaintenanceWindows", Route: "/maintenance"},
		{Name: "hosts_linux", Route: "/hosts", Body: []appspec.AppSpecBlock{{Type: "entity_list", Entity: "hosts"}}},
	}}
	assertCommonLintWarnings(t, bp,
		[]string{`"smoke_test"`, "screen_smoke_test.go", "/smoke answers 404"},
		[]string{`"MaintenanceWindows"`, "screen_maintenance_windows.go", "/maintenance answers 404"},
	)
}

func TestPostFormToScreenRouteWarns(t *testing.T) {
	t.Parallel()
	form := func(action, method string) appspec.AppSpecBlock {
		props := map[string]any{"action": action}
		if method != "" {
			props["method"] = method
		}
		return appspec.AppSpecBlock{Kind: "custom_form", Props: props}
	}
	spec := func(b appspec.AppSpecBlock) appspec.AppSpec {
		return appspec.AppSpec{Screens: []appspec.AppSpecScreen{
			{Name: "contact", Route: "/contact", Body: []appspec.AppSpecBlock{{Type: "section", Children: []appspec.AppSpecBlock{b}}}},
			{Name: "post", Route: "/posts/{id}"},
		}}
	}
	for _, c := range []struct{ action, method string }{
		{"/contact", ""}, {"/contact", "post"}, {"/contact", "POST"},
		{"/contact?sent=1", ""}, {"/posts/7", ""}, {"contact", ""},
	} {
		got := LintPostFormsOnScreens(spec(form(c.action, c.method)))
		if len(got) != 1 || !strings.Contains(got[0].Message(), `"contact"`) || !strings.Contains(got[0].Message(), "405") {
			t.Errorf("POST custom_form action %q method %q: findings %v", c.action, c.method, got)
		}
	}
	for _, c := range []struct{ action, method string }{
		{"https://example.com/contact", "post"}, {"/contact", "get"}, {"/contact", "GET"},
		{"/api/messages", ""}, {"/posts", ""}, {"/posts/7/publish", ""},
	} {
		if got := LintPostFormsOnScreens(spec(form(c.action, c.method))); len(got) != 0 {
			t.Errorf("custom_form action %q method %q warned: %v", c.action, c.method, got)
		}
	}
}

func setupOwnerCollisionDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.WriteFileAll(t, filepath.Join(dir, "go.mod"), "module "+frameworkModulePath+"/example\n")
	clitest.WriteFileAll(t, filepath.Join(dir, "bp.yml"), clitest.OwnerUniqueYML)
	return dir
}

func TestAppSpecLintsNeverBlockGenerate(t *testing.T) {
	dir := setupOwnerCollisionDir(t)
	var code int
	out := clitest.CovT_capStdout(t, func() {
		code = clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", dryRun: true})
		})
	})
	assertContains(t, out, "uniqueness spans every account", "ambiguous import")
	if code != -1 || !strings.Contains(out, "Would generate") {
		t.Fatalf("a lint warning must not stop generate, got exit %d:\n%s", code, out)
	}
}

func TestAppSpecLintsStayOffJSONOutput(t *testing.T) {
	dir := setupOwnerCollisionDir(t)
	out := clitest.CovT_capStdout(t, func() {
		clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", dryRun: true, json: true})
		})
	})
	assertNotContains(t, out, "uniqueness spans every account")
	var v any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &v); err != nil {
		t.Fatalf("--json output is not one JSON value: %v\n%s", err, out)
	}
}

func localeRouteSpec(prefixes bool, routes ...string) appspec.AppSpec {
	bp := appspec.AppSpec{}
	bp.App.LocalePrefixes = prefixes
	for i, r := range routes {
		bp.Screens = append(bp.Screens, appspec.AppSpecScreen{Name: "s" + string(rune('a'+i)), Route: r})
	}
	return bp
}

func assertLocaleFindings(t *testing.T, label string, bp appspec.AppSpec, wantParts ...string) {
	t.Helper()
	got := LintLocaleRoutes(bp)
	if len(got) != len(wantParts) {
		t.Errorf("%s: got %d findings %v, want %d", label, len(got), got, len(wantParts))
		return
	}
	for i, part := range wantParts {
		assertContains(t, got[i].Message(), part)
	}
}

func TestLocaleShapedRouteWarns(t *testing.T) {
	for _, r := range []string{"/es", "/es/pricing", "/en", "/pt-br/home", "/zh-hant", "/es-419", "/zh-hant-tw"} {
		got := LintLocaleRoutes(localeRouteSpec(true, r))
		if len(got) != 1 || !strings.Contains(got[0].Message(), r) || !strings.Contains(got[0].Message(), "locale_prefixes") {
			t.Errorf("route %q: findings %v", r, got)
		}
	}
	for _, r := range []string{"/", "/pricing", "/app", "/ES", "/e", "/{id}", "/docs/es", "/my-orders", "/go-live", "/sign-up", "/my-app", "/my-account", "/tv-shows"} {
		assertLocaleFindings(t, r, localeRouteSpec(true, r))
	}
	bp := localeRouteSpec(true)
	bp.App.Auth.Enabled, bp.App.Auth.BasePath = true, "/de"
	bp.App.Admin.Enabled, bp.App.Admin.Path = true, "/fr/admin"
	assertLocaleFindings(t, "auth+admin", bp, "app.auth.base_path", "app.admin.path")
	api := localeRouteSpec(true)
	api.App.APIPrefix = "es"
	assertLocaleFindings(t, "api_prefix es", api, "app.api_prefix")
	api.App.APIPrefix = "api"
	assertLocaleFindings(t, "api_prefix api", api)
	bare := localeRouteSpec(true)
	bare.Entities = []framework.EntityDeclaration{{Name: "de"}, {Name: "pricing"}}
	assertLocaleFindings(t, "bare entity de", bare, `entity "de"`)
	assertLocaleFindings(t, "prefixes off", localeRouteSpec(false, "/es"))
}

func TestModuleCollisionFlagsFrameworkSubpaths(t *testing.T) {
	t.Parallel()
	for _, module := range []string{
		"github.com/DonaldMurillo/gofastr",
		"github.com/DonaldMurillo/gofastr/examples/blog",
		"github.com/DonaldMurillo/gofastr/anything/deeper",
	} {
		bp := appspec.AppSpec{}
		bp.App.Module = module
		findings := LintModuleCollision(bp)
		if len(findings) != 1 {
			t.Fatalf("module %q: got %d findings, want 1", module, len(findings))
		}
		assertContains(t, findings[0].Message(), "ambiguous import", module)
	}
}

func TestModuleCollisionIgnoresNonSubpaths(t *testing.T) {
	t.Parallel()
	for _, module := range []string{
		"local/blog", "github.com/someone/gofastr", "github.com/DonaldMurillo/gofastr-app",
		"github.com/DonaldMurillo/other/gofastr", "example.com/team/service",
	} {
		bp := appspec.AppSpec{}
		bp.App.Module = module
		if findings := LintModuleCollision(bp); len(findings) != 0 {
			t.Errorf("module %q must not be flagged, got: %s", module, findings[0].Message())
		}
	}
}

//gofastr:test-reads examples/*/gofastr.yml internal/testapps/*/gofastr.yml
func TestShippedExampleAppSpecsAreTheCollidingCase(t *testing.T) {
	t.Parallel()
	paths := clitest.ExampleAppSpecPaths(t)
	if len(paths) == 0 {
		t.Fatal("no shipped app specs found: this rule has no fixtures and proves nothing")
	}
	for _, path := range paths {
		bp, lerr := appspec.LoadAppSpec(path)
		if lerr != nil {
			t.Fatalf("load %s: %v", path, lerr)
		}
		findings := LintModuleCollision(bp)
		if len(findings) != 1 {
			t.Errorf("%s declares module %q and got %d findings, want 1", path, bp.App.Module, len(findings))
			continue
		}
		assertContains(t, findings[0].Message(), bp.App.Module)
	}
}

func navHrefBaseSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Demo", APIPrefix: "api"},
		Screens: []appspec.AppSpecScreen{
			{Name: "home", Route: "/"}, {Name: "record", Route: "/posts/{id}"},
			{Name: "cafe", Route: "/café"}, {Name: "docs", Route: "/docs/{path...}"},
			{Name: "typed", Route: "/typed/{id:int}"}, {Name: "colon", Route: "/colon/:slug"},
		},
		Entities: []framework.EntityDeclaration{{Name: "tickets", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
	}
}

func assertNavHrefCounts(t *testing.T, makeSpec func() appspec.AppSpec, dir string, want int, hrefs ...string) {
	t.Helper()
	for _, href := range hrefs {
		bp := makeSpec()
		bp.Nav = []appspec.AppSpecNavItem{{Href: href}}
		if findings := LintNavHrefs(bp, dir); len(findings) != want {
			t.Errorf("href %q: got %d findings (%v), want %d", href, len(findings), findings, want)
		}
	}
}

func TestNavHrefServed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		items []appspec.AppSpecNavItem
		want  string
	}{
		{"top", []appspec.AppSpecNavItem{{Href: "/nowhere"}}, "nav[0].href"},
		{"nested", []appspec.AppSpecNavItem{{Items: []appspec.AppSpecNavItem{{Href: "/nowhere"}}}}, "nav[0].items[0].href"},
		{"role_without_auth", []appspec.AppSpecNavItem{{Href: "/nowhere", Role: "admin"}}, "nav[0].href"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bp := navHrefBaseSpec()
			bp.Nav = tc.items
			findings := LintNavHrefs(bp, "")
			if len(findings) != 1 {
				t.Fatalf("lint = %v; want unserved link at %s", findings, tc.want)
			}
			assertContains(t, findings[0].Message(), tc.want, "strict boot refuses")
		})
	}
	assertNavHrefCounts(t, navHrefBaseSpec, "", 0,
		"/", "/posts/42?tab=all#top", "/docs/a/b", "/typed/42", "/colon/hello", "/caf%C3%A9",
		"/robots.txt", "/mcp", "/api/docs", "/healthz", "/readyz", "/api/llm.md",
		"/api/tickets/_export.csv", "/__gofastr/runtime.js", "/api/tickets", "/api/tickets/42",
		"https://example.com", "//example.com", "#top", "mailto:a@example.com", "/posts/{id}",
	)
	bp := navHrefBaseSpec()
	bp.App.Auth.Enabled, bp.App.Auth.DevMode, bp.App.Auth.BasePath = true, true, "/account"
	bp.App.Admin.Enabled, bp.App.Admin.Path = true, "/staff"
	bp.Nav = []appspec.AppSpecNavItem{{Href: "/login"}, {Href: "/account/me"}, {Href: "/staff/entities/tickets"}, {Href: "/staff/audit"}, {Href: "/nowhere", Role: "admin", Items: []appspec.AppSpecNavItem{{Href: "/also-nowhere"}}}}
	if findings := LintNavHrefs(bp, ""); len(findings) != 0 {
		t.Fatalf("battery routes and anonymous role filtering: %v", findings)
	}
	bp = navHrefBaseSpec()
	bp.Screens = append(bp.Screens, appspec.AppSpecScreen{Name: "tickets", Route: "/work", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "tickets", Fields: []string{"title"}, Create: true}}})
	bp.Nav = []appspec.AppSpecNavItem{{Href: "/work/create"}, {Href: "/api/tickets/42/history"}}
	bp.Endpoints = []settings.Endpoint{{Name: "history", Entity: "tickets", Method: "GET", Path: "{id}/history", Handler: "entities/tickets_endpoints.go#History"}}
	if findings := LintNavHrefs(bp, ""); len(findings) != 0 {
		t.Fatalf("generated create route and endpoint: %v", findings)
	}
	assertNavHrefCounts(t, navHrefBaseSpec, "", 1,
		"/typed/no", "/api/tickets/42/missing", "/account/me", "/mcp/missing",
		"/.well-known/nope", "/__gofastr/nope", "/robots.txt/",
	)
}

func TestNavHrefInputs(t *testing.T) {
	t.Parallel()
	base := func() appspec.AppSpec {
		return appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", LocalePrefixes: true, StaticDir: "public"}, Screens: []appspec.AppSpecScreen{{Name: "about", Route: "/about/"}}}
	}
	dir := t.TempDir()
	clitest.WriteFileAll(t, filepath.Join(dir, "public", "terms.pdf"), "terms")
	assertNavHrefCounts(t, base, dir, 0, "/about", "/about/", "/en/about", "/pt-br/about/", "/terms.pdf", "/en/terms.pdf")
	clitest.WriteFileAll(t, filepath.Join(dir, "public", ".env"), "secret")
	assertNavHrefCounts(t, base, dir, 1, "/.env")
	assertNavHrefCounts(t, base, "", 1, "/terms.pdf")
	pwa := func() appspec.AppSpec { bp := base(); bp.App.PWA.Enabled = true; return bp }
	assertNavHrefCounts(t, pwa, "", 0, "/icons/icon-192.png", "/icons/icon-512.png", "/icons/icon-maskable.png", "/manifest.webmanifest", "/__gofastr/pwa/offline")
	admin := func() appspec.AppSpec {
		bp := base()
		bp.App.Admin.Enabled, bp.App.Admin.Path = true, "/staff"
		return bp
	}
	assertNavHrefCounts(t, admin, "", 1, "/staff/nowhere")
}

func TestNavHrefStaticUnderOutDir(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	clitest.WriteFileAll(t, "gofastr.yml", "app:\n  name: Demo\n  module: example.com/demo\n  static_dir: public\nscreens:\n  - name: home\n    route: /\nnav:\n  - label: Brochure\n    href: /brochure.pdf\n")
	clitest.WriteFileAll(t, filepath.Join("gen", "public", "brochure.pdf"), "%PDF")
	out := clitest.CovT_capStdout(t, func() {
		GenerateFromAppSpec(GenerateOptions{Spec: "gofastr.yml", outputDir: "gen", outputSet: true, dryRun: true})
	})
	assertNotContains(t, out, "nav[0].href")
}

func TestNavHrefEscapedSlashMatchesScreenRouter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		route, href string
		warn        bool
	}{
		{"/{slug}", "/a%2Fb", false}, {"/a/b", "/a%2Fb", true},
		{"/a/b", "/a/b", false}, {"/café", "/caf%C3%A9", false},
		{"/{slug}", "/en/a%2Fb", false}, {"/a/b", "/%65n/a/b", false},
	} {
		t.Run(tc.route+tc.href, func(t *testing.T) {
			bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", LocalePrefixes: true}, Screens: []appspec.AppSpecScreen{{Name: "page", Route: tc.route}}, Nav: []appspec.AppSpecNavItem{{Href: tc.href}}}
			if (len(LintNavHrefs(bp, "")) > 0) != tc.warn {
				t.Fatalf("want warning=%t", tc.warn)
			}
		})
	}
}

func TestNavHrefSkipsFragmentsAndServesLLMMD(t *testing.T) {
	t.Parallel()
	frag := appspec.AppSpec{Screens: []appspec.AppSpecScreen{{Name: "page", Route: "/page"}}, Nav: []appspec.AppSpecNavItem{{Href: "/project-only"}}}
	frag.MarkFragment()
	if got := LintNavHrefs(frag, ""); len(got) != 0 {
		t.Fatalf("fragment want no finding, got %v", got)
	}
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Demo", LLMMD: true},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}, {Name: "page", Route: "/page"}},
		Nav:     []appspec.AppSpecNavItem{{Href: "/page/llm.md"}, {Href: "/llm.md"}},
	}
	if got := LintNavHrefs(bp, ""); len(got) != 0 {
		t.Fatalf("app.llm_md want no finding, got %v", got)
	}
	bp.App.LLMMD = false
	if got := LintNavHrefs(bp, ""); len(got) != 2 {
		t.Fatalf("without app.llm_md want 2 findings, got %v", got)
	}
}

func ownerUniqueEntity() framework.EntityDeclaration {
	return framework.EntityDeclaration{
		Name:  "customers",
		Scope: &framework.ScopeDeclaration{OwnerField: "user_id"},
		Fields: []framework.FieldDeclaration{
			{Name: "email", Type: "string"},
			{Name: "user_id", Type: "string", Hidden: true},
		},
	}
}

func TestOwnerScopedUniqueFieldWarns(t *testing.T) {
	decl := ownerUniqueEntity()
	decl.Fields[0].Unique = true
	got := LintOwnerScopedUnique(appspec.AppSpec{Entities: []framework.EntityDeclaration{decl}})
	if len(got) != 1 {
		t.Fatalf("want 1 finding, got %d: %+v", len(got), got)
	}
	assertContains(t, got[0].Message(), `"customers"`, "email", "user_id", "indices", "409")
}

func TestOwnerScopedUniqueIndexWarns(t *testing.T) {
	decl := ownerUniqueEntity()
	decl.Indices = []framework.Index{{Name: "idx_email", Columns: []string{"email"}, Unique: true}}
	got := LintOwnerScopedUnique(appspec.AppSpec{Entities: []framework.EntityDeclaration{decl}})
	if len(got) != 1 || !strings.Contains(got[0].Message(), "idx_email") {
		t.Fatalf("want 1 finding naming idx_email, got %+v", got)
	}
}

func TestOwnerScopedUniqueIndexWithoutANameWarns(t *testing.T) {
	decl := ownerUniqueEntity()
	decl.Indices = []framework.Index{{Columns: []string{"email", "title"}, Unique: true}}
	got := LintOwnerScopedUnique(appspec.AppSpec{Entities: []framework.EntityDeclaration{decl}})
	if len(got) != 1 {
		t.Fatalf("want 1 finding, got %+v", got)
	}
	assertContains(t, got[0].Message(), "unique index on (email, title) leaves out user_id", "[user_id, email, title]")
}

func TestOwnerScopedUniqueQuietCases(t *testing.T) {
	cases := map[string]func(*framework.EntityDeclaration){
		"composite with owner": func(d *framework.EntityDeclaration) {
			d.Indices = []framework.Index{{Name: "i", Columns: []string{"user_id", "email"}, Unique: true}}
		},
		"non-unique index": func(d *framework.EntityDeclaration) {
			d.Indices = []framework.Index{{Name: "i", Columns: []string{"email"}}}
		},
		"unique owner column": func(d *framework.EntityDeclaration) { d.Fields[1].Unique = true },
		"read_only field":     func(d *framework.EntityDeclaration) { d.Fields[0].Unique, d.Fields[0].ReadOnly = true, true },
		"read_only index": func(d *framework.EntityDeclaration) {
			d.Fields[0].ReadOnly = true
			d.Indices = []framework.Index{{Name: "i", Columns: []string{"email", "created_at"}, Unique: true}}
		},
		"no owner_field": func(d *framework.EntityDeclaration) { d.Scope = nil; d.Fields[0].Unique = true },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			decl := ownerUniqueEntity()
			mutate(&decl)
			if got := LintOwnerScopedUnique(appspec.AppSpec{Entities: []framework.EntityDeclaration{decl}}); len(got) != 0 {
				t.Fatalf("want no findings, got %+v", got)
			}
		})
	}
}

func TestGenerateWarnsOwnerScopedUnique(t *testing.T) {
	dir := setupOwnerCollisionDir(t)
	out := clitest.CovT_capStdout(t, func() {
		clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", dryRun: true})
		})
	})
	unique := strings.Index(out, "uniqueness spans every account")
	collision := strings.Index(out, "ambiguous import")
	if unique < 0 || collision < 0 || unique >= collision {
		t.Fatalf("generate should print the uniqueness warning before the module collision:\n%s", out)
	}
}

//gofastr:test-reads examples/*/gofastr.yml internal/testapps/*/gofastr.yml
func TestShippedAppSpecsScopeUnique(t *testing.T) {
	t.Parallel()
	paths := clitest.ExampleAppSpecPaths(t)
	if len(paths) == 0 {
		t.Fatal("no shipped app specs found")
	}
	for _, path := range paths {
		bp, lerr := appspec.LoadAppSpec(path)
		if lerr != nil {
			t.Fatalf("load %s: %v", path, lerr)
		}
		for _, f := range LintOwnerScopedUnique(bp) {
			t.Errorf("%s: %s", path, f.Message())
		}
	}
}

func TestGenerateRefusesUnscopedPII(t *testing.T) {
	assertGenerateRefusesPII(t, false)
	assertGenerateRefusesPII(t, true)
	assertGenerateAllowsOwnerPII(t)
}

func assertGenerateRefusesPII(t *testing.T, asJSON bool) {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.WriteFileAll(t, filepath.Join(dir, "bp.yml"), clitest.PiiTripYML)
	var code int
	var stdout string
	stderr := clitest.CovT_capStderr(t, func() {
		stdout = clitest.CovT_capStdout(t, func() {
			code = clitest.CovT_capExit(t, func() {
				GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", outputSet: true, dryRun: false, json: asJSON})
			})
		})
	})
	if code != 1 {
		t.Fatalf("unscoped PII (json=%v) must exit 1, got %d\nstdout=%s\nstderr=%s", asJSON, code, stdout, stderr)
	}
	if asJSON {
		assertPIIJSONError(t, stdout)
	} else {
		if stdout != "" {
			t.Fatalf("text mode wrote unexpected stdout: %q", stdout)
		}
		assertContains(t, stderr, "patients", "owner_field")
	}
	entries, err := os.ReadDir(dir)
	mustNoErr(t, err)
	if len(entries) != 1 || entries[0].Name() != "bp.yml" {
		t.Fatalf("generate (json=%v) wrote files despite unscoped PII: %v", asJSON, entries)
	}
}

func assertPIIJSONError(t *testing.T, stdout string) {
	t.Helper()
	var doc struct {
		Files  []any `json:"files"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatalf("json stdout did not parse: %v\n%s", err, stdout)
	}
	if len(doc.Errors) != 1 || !strings.Contains(doc.Errors[0].Message, "patients") || !strings.Contains(doc.Errors[0].Message, "owner_field") {
		t.Fatalf("json errors = %+v, want 1 finding naming patients and owner_field", doc.Errors)
	}
}

func assertGenerateAllowsOwnerPII(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.WriteFileAll(t, filepath.Join(dir, "bp.yml"), clitest.PiiOwnerYML)
	var code int
	clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			GenerateFromAppSpec(GenerateOptions{Spec: filepath.Join(dir, "bp.yml"), outputDir: "gen", outputSet: true})
		})
	})
	if code != -1 {
		t.Fatalf("owner-scoped PII control failed with exit %d", code)
	}
	assertPathExists(t, filepath.Join(dir, "gen", "entities", "patients.go"))
}

func loadSignedOutSpec(t *testing.T, app, entity string) appspec.AppSpec {
	t.Helper()
	return mustLoadAppSpec(t, "app:\n  name: Shop\n"+app+"entities:\n  - name: packages\n"+entity+`    fields:
      - name: name
        type: string
  - name: notes
    public: true
    fields:
      - name: body
        type: string
screens:
  - name: list
    route: /packages
    title: Packages
    body:
      - kind: entity_list
        entity: packages
        fields: [name]
        create: true
  - name: dash
    route: /
    title: Home
    body:
      - kind: section
        children:
          - kind: entity_list
            entity: packages
            fields: [name]
      - kind: entity_list
        entity: notes
        fields: [body]
`)
}

func TestSignedOutScreenWarns(t *testing.T) {
	t.Parallel()
	got := LintSignedOutScreens(loadSignedOutSpec(t, "", ""))
	if len(got) != 1 {
		t.Fatalf("want one finding (packages; notes is public), got %d: %+v", len(got), got)
	}
	assertContains(t, got[0].Message(), `"packages"`, `"list"`, `"dash"`, "app.auth.enabled", "public: true")
}

func TestSignedOutScreenQuiet(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ app, entity string }{
		"auth on":       {app: "  auth:\n    enabled: true\n"},
		"public entity": {entity: "    public: true\n"},
		"access gate":   {entity: "    access:\n      create: packages:write\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := LintSignedOutScreens(loadSignedOutSpec(t, tc.app, tc.entity)); len(got) != 0 {
				t.Fatalf("want no finding, got %+v", got)
			}
		})
	}
}

func TestSignedOutScreenFragmentReadsProject(t *testing.T) {
	t.Parallel()
	bp := loadSignedOutSpec(t, "", "")
	bp.App = appspec.AppSpecApp{}
	bp.SetProjectApp(appspec.AppSpecApp{Auth: appspec.AppSpecAuth{Enabled: true}})
	if got := LintSignedOutScreens(bp); len(got) != 0 {
		t.Fatalf("project has auth on, want no finding, got %+v", got)
	}
}

func TestLintUnscopedFlagsNonPIIEntities(t *testing.T) {
	t.Parallel()
	bp := mustLoadAppSpec(t, `
entities:
  - name: journal_entries
    fields:
      - name: user_id
        type: string
      - name: notes
        type: text
  - name: scoped_notes
    owner_field: user_id
    fields:
      - name: user_id
        type: string
      - name: notes
        type: text
  - name: gated
    access:
      create: gated:write
    fields:
      - name: body
        type: text
  - name: read_gated
    access:
      read: gated:read
    fields:
      - name: body
        type: text
  - name: hidden
    crud: false
    fields:
      - name: body
        type: text
`)
	got := lintUnscopedEntities(bp)
	if len(got) != 2 || got[0].Entity != "journal_entries" || got[1].Entity != "gated" {
		t.Fatalf("lintUnscopedEntities = %+v, want journal_entries and gated", got)
	}
	assertContains(t, got[0].Message(), "authenticated user", "owner_field", "access.read")
	assertNotContains(t, got[0].Message(), "anonymous", "multi_tenant")
	assertContains(t, got[1].Message(), "anonymous callers can read")
	assertNotContains(t, got[1].Message(), "session is already required")
}

func TestLintPublicEntitiesFlagsPublicTrue(t *testing.T) {
	t.Parallel()
	bp := mustLoadAppSpec(t, `
entities:
  - name: announcements
    public: true
    fields:
      - name: title
        type: string
  - name: journal_entries
    fields:
      - name: notes
        type: text
`)
	got := lintPublicEntities(bp)
	if len(got) != 1 || got[0].Entity != "announcements" {
		t.Fatalf("lintPublicEntities = %+v, want exactly announcements", got)
	}
	assertContains(t, got[0].Message(), "anonymous", "delete")
}

func TestUploadFieldWithoutStorageWarns(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{Entities: []framework.EntityDeclaration{
		{Name: "customers", Fields: []framework.FieldDeclaration{
			{Name: "name", Type: "string"}, {Name: "logo", Type: "image"}, {Name: "contract", Type: " File "},
			{Name: "thumb", Type: "image", ReadOnly: true}, {Name: "scan", Type: "file", Hidden: true},
		}},
		{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "body", Type: "text"}}},
	}}
	got := LintUploadFields(bp)
	if len(got) != 1 {
		t.Fatalf("findings = %v, want one for customers", got)
	}
	assertContains(t, got[0].Message(), `"customers"`, "logo", "contract", "framework.WithFileStorage", "400")
	assertNotContains(t, got[0].Message(), "name,", "notes", "thumb", "scan")
	bp.Entities = []framework.EntityDeclaration{{Name: "avatars", Fields: []framework.FieldDeclaration{{Name: "thumb", Type: "image", ReadOnly: true}}}}
	if got := LintUploadFields(bp); len(got) != 0 {
		t.Errorf("entity with only a read-only image warned: %v", got)
	}
	bp.Entities = []framework.EntityDeclaration{{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "body", Type: "text"}}}}
	if got := LintUploadFields(bp); len(got) != 0 {
		t.Errorf("spec without upload fields warned: %v", got)
	}
}
