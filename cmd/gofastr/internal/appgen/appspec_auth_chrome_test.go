package appgen

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core-ui/ownstyle"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
)

//gofastr:test-reads /examples/meridian/app.go examples/meridian/gofastr.yml

func authBaseSpec(base string) appspec.AppSpec {
	bp := appspec.AppSpec{}
	bp.App.Name = "acct"
	bp.App.Auth.Enabled = true
	bp.App.Auth.BasePath = base
	bp.App.Admin.SeedEmail = "admin@example.com"
	bp.App.Admin.SeedPassword = "admin-pw-123" // not-a-secret: synthetic test fixture
	bp.Nav = []appspec.AppSpecNavItem{{Label: "Dashboard", Href: "/dashboard"}}
	bp.Screens = []appspec.AppSpecScreen{
		{Name: "login", Route: "/login", Layout: "marketing", Body: []appspec.AppSpecBlock{{Kind: "login_form"}}},
		{Name: "signup", Route: "/signup", Body: []appspec.AppSpecBlock{{Kind: "signup_form"}}},
		{Name: "dashboard", Route: "/dashboard", Layout: "app", Access: appspec.AppSpecAccess{Auth: true}, Body: []appspec.AppSpecBlock{{Kind: "text", Text: "hi"}}},
	}
	return bp
}

func TestAuthPathsFollowBasePath(t *testing.T) {
	t.Parallel()
	bp := authBaseSpec("/account")
	login := renderAppSpecLoginFormExpr(bp, bp.Screens[0].Body[0])
	signup := renderAppSpecSignupFormExpr(bp, bp.Screens[1].Body[0])
	appGo := RenderAppSpecApp(bp)
	e2e := renderAppSpecE2ETest(bp)
	assertContains(t, login, `"/account/login"`)
	assertContains(t, signup, `"/account/register"`)
	assertContains(t, appGo,
		`actions = ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/", Action: "/account/logout"})`,
		`authAction = ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/", Action: "/account/logout"})`,
	)
	assertContains(t, e2e, `client.PostForm(base+"/account/login"`)
	for _, src := range []string{login, signup, appGo, e2e} {
		assertNotContains(t, src, `"/auth/`, `+"/auth/`)
	}
}

func TestAuthBaseReachesPWAAndAxe(t *testing.T) {
	t.Parallel()
	bp := authBaseSpec("/account")
	bp.App.PWA.Enabled = true
	assertContains(t, appSpecPWAOptionLiteral(bp), `DenyPaths: []string{"/account"}`)
	assertContains(t, renderAppSpecAxeTest(bp), `client.PostForm(base+"/account/login"`)
	assertNotContains(t, appSpecPWAOptionLiteral(authBaseSpec("")), "DenyPaths")
}

func TestAuthPathsDefaultBase(t *testing.T) {
	t.Parallel()
	bp := authBaseSpec("")
	assertContains(t, renderAppSpecLoginFormExpr(bp, bp.Screens[0].Body[0]), `"/auth/login"`)
	assertContains(t, renderAppSpecE2ETest(bp), `client.PostForm(base+"/auth/login"`)
	assertContains(t, RenderAppSpecApp(bp), `ui.SignOut(ui.SignOutConfig{Ctx: ctx, Next: "/"})`)
}

func TestAuthPolicyAsksTheDecider(t *testing.T) {
	t.Parallel()
	want := appSpecAuthPolicyFunc()
	assertContains(t, want, "auth.RolePolicy(")
	assertNotContains(t, want, "GetRoles()")
	files := mustRenderSpec(t, "app:\n  name: Gate\n  module: example.com/gate\n  auth:\n    enabled: true\nscreens:\n  - name: admin\n    route: /admin-only\n    access:\n      role: admin\n    body:\n      - kind: markdown\n        text: hi\n")
	assertFileContains(t, files, "app.go", want)
	assertContains(t, mustReadFile(t, filepath.Join("..", "..", "..", "..", "examples", "meridian", "app.go")), want)
}

func joinRenderedFiles(files []GeneratedFile) string {
	var all strings.Builder
	for _, f := range files {
		all.WriteString(f.Content)
	}
	return all.String()
}

func TestAuthGateRedirectsToTheAppSpecsLoginRoute(t *testing.T) {
	t.Parallel()
	bp := mustLoadAppSpec(t, `
app:
  name: Chroma
  module: github.com/example/chroma
  auth:
    enabled: true
    dev_mode: true
entities:
  - name: notes
    crud: true
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: signin
    route: /signin
    layout: marketing
    title: Sign in
    body:
      - kind: login_form
  - name: dashboard
    route: /dashboard
    layout: app
    title: Dashboard
    access:
      auth: true
    body:
      - kind: entity_list
        entity: notes
        text: Recent notes
        fields: [title]
        limit: 5
  - name: archive
    route: /archive
    layout: app
    title: Archive
    access:
      auth: true
    body:
      - kind: section
        props:
          heading: Archive
        children:
          - kind: entity_list
            entity: notes
            text: Older notes
            fields: [title]
            limit: 5
`)
	if got := appSpecLoginRoute(bp); got != "/signin" {
		t.Fatalf("appSpecLoginRoute = %q, want /signin", got)
	}
	out := joinRenderedFiles(mustRenderAppSpecFiles(t, bp))
	assertContains(t, out, "authPolicy(", `"/dashboard"`, `"/archive"`, `authPolicy("/signin"`)
	if strings.Count(out, "authPolicy(") < 2 {
		t.Fatalf("expected >= 2 authPolicy registrations")
	}
	assertNotContains(t, out, `authPolicy("/login"`)
}

func TestAuthGateSeesNestedAuthForms(t *testing.T) {
	t.Parallel()
	bp := mustLoadAppSpec(t, `
app:
  name: Chroma
  module: github.com/example/chroma
  auth:
    enabled: true
    dev_mode: true
entities:
  - name: notes
    crud: true
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: signin
    route: /signin
    layout: marketing
    title: Sign in
    body:
      - kind: section
        props:
          heading: Welcome back
        children:
          - kind: login_form
  - name: dashboard
    route: /dashboard
    layout: app
    title: Dashboard
    access:
      auth: true
    body:
      - kind: entity_list
        entity: notes
        text: Recent notes
        fields: [title]
        limit: 5
`)
	if got := appSpecLoginRoute(bp); got != "/signin" {
		t.Fatalf("appSpecLoginRoute = %q, want /signin", got)
	}
	out := joinRenderedFiles(mustRenderAppSpecFiles(t, bp))
	assertContains(t, out, ".WithPolicy(guestPolicy(", `authPolicy("/signin"`)
	assertNotContains(t, out, `authPolicy("/login"`)
}

func chromeFixture(t *testing.T) map[string]string {
	t.Helper()
	return mustRenderSpec(t, clitest.ChromeAppSpecYAML())
}

var chromeFileNames = []string{
	"sitefooter/sitefooter.go",
	"sitefooter/sitefooter.style.css",
	"sitefooter/sitefooter_chromium_test.go",
	"sitefooter/sitefooter_style.gen.go",
	"sitefooter/sitefooter_test.go",
	"siteheader/siteheader.go",
	"siteheader/siteheader.style.css",
	"siteheader/siteheader.tokens.css",
	"siteheader/siteheader_chromium_test.go",
	"siteheader/siteheader_style.gen.go",
	"siteheader/siteheader_test.go",
	"siteheader/siteheader_tokens.gen.go",
}

func TestMarketingChromeNeedsModule(t *testing.T) {
	t.Parallel()
	bp := mustLoadAppSpec(t, strings.Replace(clitest.ChromeAppSpecYAML(), "  module: github.com/example/chroma\n", "", 1))
	if bp.App.Module != "" {
		t.Fatalf("fixture still carries module: %q", bp.App.Module)
	}
	_, err := RenderAppSpecFiles(bp)
	assertErrContains(t, err, "missing module", "marketing screens need a Go module")
}

func TestMarketingChromeShipsOwnedPackages(t *testing.T) {
	t.Parallel()
	files := chromeFixture(t)
	var emitted []string
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.HasPrefix(name, "siteheader/") || strings.HasPrefix(name, "sitefooter/") {
			emitted = append(emitted, name)
		}
	}
	if !slices.Equal(emitted, chromeFileNames) {
		t.Errorf("chrome files = %v, want %v", emitted, chromeFileNames)
	}
	for _, name := range chromeFileNames {
		if strings.HasSuffix(name, ".go") {
			assertNotContains(t, files[name], "cmd/gofastr/packages")
		}
	}
	plain := mustRenderSpec(t, "app:\n  name: Plain\n  module: example.com/plain\nentities:\n  - name: notes\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: dashboard\n    route: /\n    title: Dashboard\n    body:\n      - kind: entity_list\n        entity: notes\n        fields: [title]\n")
	for name := range plain {
		if strings.HasPrefix(name, "siteheader/") || strings.HasPrefix(name, "sitefooter/") {
			t.Errorf("non-marketing app spec emits chrome file %s", name)
		}
	}
}

func TestMarketingChromeAppGoWiring(t *testing.T) {
	t.Parallel()
	files := chromeFixture(t)
	assertFileContains(t, files, "app.go",
		`"github.com/example/chroma/siteheader"`, `"github.com/example/chroma/sitefooter"`,
		"siteheader.Render(siteheader.Config{", "sitefooter.Render(sitefooter.Config{",
		"theme.Extend(siteheader.Tokens)",
	)
	assertFileNotContains(t, files, "app.go", "ui.SiteHeader", "ui.SiteFooter", "html.Header(html.HeaderConfig{Banner: true}")
	headerGo := files["siteheader/siteheader.go"]
	assertContains(t, headerGo, "html.Header(html.HeaderConfig{Banner: true}")
	if !strings.Contains(headerGo, "Trap:    true") && !strings.Contains(headerGo, "Trap: true") {
		t.Errorf("siteheader.go drops focus trap")
	}
	assertFileContains(t, files, "sitefooter/sitefooter.go", "html.Footer(html.FooterConfig{ContentInfo: true}")
}

func TestMarketingChromeThemeExtendWithoutPalette(t *testing.T) {
	t.Parallel()
	files := mustRenderSpec(t, clitest.MarketingLinksFixtureYAML(false))
	assertFileContains(t, files, "app.go", "theme.Default().Extend(siteheader.Tokens)", `"github.com/DonaldMurillo/gofastr/framework/ui/theme"`)
}

func TestMarketingChromeOwnedSheetsAreClean(t *testing.T) {
	t.Parallel()
	files := chromeFixture(t)
	builtins := style.ThemeToTokens(style.DefaultTheme())
	tokensSrc := ownstyle.SheetSource{File: "siteheader/siteheader.tokens.css", Src: files["siteheader/siteheader.tokens.css"]}
	_, appTokens, tokenDiags := ownstyle.CheckTokenFiles([]ownstyle.SheetSource{tokensSrc}, builtins)
	for _, d := range tokenDiags {
		if !ownstyle.Suppressed(tokensSrc.Src, d.Diag) {
			t.Errorf("%s:%d:%d: %s %s %s", d.File, d.Diag.Line, d.Diag.Col, d.Diag.Severity, d.Diag.Rule, d.Diag.Message)
		}
	}
	tokens := ownstyle.CheckTokens(builtins, appTokens)
	for _, sheet := range []string{"siteheader/siteheader.style.css", "sitefooter/sitefooter.style.css"} {
		src := files[sheet]
		diags := ownstyle.Check(sheet, src, ownstyle.KindScoped, tokens)
		parsedSheet, parseDiags := ownstyle.Parse(src)
		diags = append(diags, parseDiags...)
		if parsedSheet != nil {
			_, modelDiags := ownstyle.Model(parsedSheet)
			diags = append(diags, modelDiags...)
		}
		for _, d := range diags {
			if !ownstyle.Suppressed(src, d) {
				t.Errorf("%s:%d:%d: %s %s %s", sheet, d.Line, d.Col, d.Severity, d.Rule, d.Message)
			}
		}
	}
}

func TestMarketingChromeGeneratedFilesAreCurrent(t *testing.T) {
	t.Parallel()
	bp := mustLoadAppSpec(t, clitest.ChromeAppSpecYAML())
	stamped, err := StampGeneratedFiles("app", mustRenderAppSpecFiles(t, bp))
	if err != nil {
		t.Fatal(err)
	}
	files := filesByName(stamped)
	for _, tc := range []struct{ sheet, gen string }{
		{"siteheader/siteheader.style.css", "siteheader/siteheader_style.gen.go"},
		{"siteheader/siteheader.tokens.css", "siteheader/siteheader_tokens.gen.go"},
		{"sitefooter/sitefooter.style.css", "sitefooter/sitefooter_style.gen.go"},
	} {
		sheet, gen := files[tc.sheet], files[tc.gen]
		if sheet == "" || gen == "" {
			t.Fatalf("missing %s or %s", tc.sheet, tc.gen)
		}
		if _, _, ok := codegen.ReadMarker(tc.sheet, sheet); !ok {
			t.Errorf("%s carries no marker", tc.sheet)
		}
		assertContains(t, gen, "Source hash: sha256:"+ownstyle.SourceHash(codegen.StripMarker(tc.sheet, sheet)))
	}
}

func TestMarketingChromeLinksOnlyRegisteredRoutes(t *testing.T) {
	t.Parallel()
	appGo := fileContent(renderSpecYAML(t, "app:\n  name: Chrome\n  module: example.com/chrome\nscreens:\n  - name: home\n    route: /\n    layout: marketing\n  - name: pricing\n    route: /pricing\n    layout: marketing\n  - name: about_page\n    route: /about/{slug}\n    layout: marketing\n"), "app.go")
	assertContains(t, appGo, `Href: "/pricing"`)
	assertNotContains(t, appGo, `Href: "/about"`, `Href: "/terms"`, `Href: "/privacy"`)
}

func TestOutputDirMovesTheAppsImports(t *testing.T) {
	t.Parallel()
	files := filesByName(renderSpecYAML(t, "app:\n  name: Sub\n  module: example.com/sub\n  output_dir: ./web/\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: home\n    route: /\n    layout: marketing\n"))
	assertFileContains(t, files, "main.go", `"example.com/sub/web/entities"`)
	assertFileContains(t, files, "app.go", `"example.com/sub/web/siteheader"`)
}

func TestGatedScreenDefaultsToLogin(t *testing.T) {
	t.Parallel()
	screen := appspec.AppSpecScreen{Name: "secret", Route: "/secret", Access: appspec.AppSpecAccess{Auth: true}}
	assertContains(t, AppSpecScreenMountStmt(screen, appspec.AppSpec{Screens: []appspec.AppSpecScreen{screen}}), `authPolicy("/login", "")`)
}

func renderLoginSynthFiles(t *testing.T, auth, login string) map[string]string {
	t.Helper()
	const base = "\napp:\n  name: Shop\n  module: github.com/example/shop\n  auth:\n    enabled: %AUTH%\n    dev_mode: true\nentities:\n  - name: notes\n    crud: true\n    fields:\n      - name: title\n        type: string\n        required: true\nnav:\n  - label: Dashboard\n    href: /dashboard\nscreens:\n%LOGIN%  - name: dashboard\n    route: /dashboard\n    layout: app\n    title: Dashboard\n    access:\n      auth: %AUTH%\n    body:\n      - kind: entity_list\n        entity: notes\n        fields: [title]\n"
	bp := mustLoadAppSpec(t, strings.NewReplacer("%AUTH%", auth, "%LOGIN%", login).Replace(base))
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("ValidateAppSpec: %v", err)
	}
	return filesByName(mustRenderAppSpecFiles(t, bp))
}

func TestAppSpecSynthesizesLoginScreenWhenAuthHasNone(t *testing.T) {
	t.Run("auth with no login screen", func(t *testing.T) {
		out := renderLoginSynthFiles(t, "true", "")
		assertFileContains(t, out, "screen_login.go", `ui.AuthCard(`, `"/auth/login"`, `"/login"`)
		var all strings.Builder
		for _, c := range out {
			all.WriteString(c)
		}
		assertContains(t, all.String(), `authPolicy("/login"`, `SetDefaultLoginErrorPath("/login")`, `Href: "/login"`)
	})
	t.Run("authored login screen", func(t *testing.T) {
		if _, ok := renderLoginSynthFiles(t, "true", "  - name: signin\n    route: /signin\n    title: Sign in\n    body:\n      - kind: login_form\n")["screen_login.go"]; ok {
			t.Error("login screen synthesized beside authored one")
		}
	})
	t.Run("auth off", func(t *testing.T) {
		if _, ok := renderLoginSynthFiles(t, "false", "")["screen_login.go"]; ok {
			t.Error("login screen synthesized with auth off")
		}
	})
}

func TestAppSpecSetsRegisterErrorPath(t *testing.T) {
	t.Parallel()
	const base = "\napp:\n  name: Shop\n  module: github.com/example/shop\n  auth:\n    enabled: true\n    dev_mode: true\nentities:\n  - name: notes\n    crud: true\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: signin\n    route: /signin\n    title: Sign in\n    body:\n      - kind: login_form\n%SIGNUP%"
	render := func(signup string) string {
		bp := mustLoadAppSpec(t, strings.Replace(base, "%SIGNUP%", signup, 1))
		if err := appspec.ValidateAppSpec(bp); err != nil {
			t.Fatalf("ValidateAppSpec: %v", err)
		}
		return joinRenderedFiles(mustRenderAppSpecFiles(t, bp))
	}
	assertContains(t, render("  - name: join\n    route: /join\n    title: Join\n    body:\n      - kind: section\n        children:\n          - kind: signup_form\n"), `auth.SetDefaultRegisterErrorPath("/join")`)
	assertNotContains(t, render(""), "SetDefaultRegisterErrorPath")
}

func TestAppSpecOwnedFilesHaveNoGeneratedHeader(t *testing.T) {
	t.Parallel()
	bp, err := appspec.LoadAppSpec("../../../../examples/meridian/gofastr.yml")
	if err != nil {
		t.Fatalf("loadAppSpec: %v", err)
	}
	files := filesByName(mustRenderAppSpecFiles(t, bp))
	for _, want := range []string{"main.go", "extensions.go", "e2e_test.go"} {
		if files[want] == "" {
			t.Fatalf("fixture no longer emits %s", want)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if strings.Contains(files[name], "Code generated") && !strings.Contains(files[name], "DO NOT EDIT") {
			t.Errorf("%s is owned but carries a generated-code header", name)
		}
	}
}

func TestPhraseScopesNeverFold(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{Screens: []appspec.AppSpecScreen{{Name: "PostsList", Route: "/a"}, {Name: "postslist", Route: "/b"}}}
	scopes := appSpecPhraseScopes(bp)
	if scopes["screen:PostsList"] == scopes["screen:postslist"] {
		t.Fatalf("two screens share phrase scope %q", scopes["screen:PostsList"])
	}
}

func TestMergeEndpointsKeepsTheProjectsEntry(t *testing.T) {
	t.Parallel()
	got := mergeEndpoints(
		[]settings.Endpoint{{Name: "publish", Entity: "posts", Method: "POST"}},
		[]settings.Endpoint{{Name: "publish", Entity: "posts", Method: "GET"}, {Name: "archive", Entity: "posts", Method: "POST"}},
	)
	if len(got) != 2 || got[0].Method != "POST" || got[1].Name != "archive" {
		t.Fatalf("merge = %+v", got)
	}
}

func TestPluginAndHelperWithNoGoNameAreLeftOut(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Stubs", Module: "example.com/stubs"},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}},
		Plugins: []appspec.AppSpecNamedStub{{Name: "audit"}, {Name: "9bad"}},
		Helpers: []appspec.AppSpecNamedStub{{Name: "slugify"}, {Name: "9worse"}},
	}
	files := filesByName(mustRenderAppSpecFiles(t, bp))
	assertFileContains(t, files, "stubs.go", "type AuditPlugin struct{}", "func Slugify() {")
	assertFileContains(t, files, "app.go", "fwApp.RegisterPlugin(AuditPlugin{})")
	assertFileNotContains(t, files, "stubs.go", "9bad", "9worse")
	assertFileNotContains(t, files, "app.go", "9bad")
}

func TestSeedWeightsAreSorted(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Seed", Module: "example.com/seed", DBDriver: "sqlite", DBURL: "file:seed.db"},
		Entities: []framework.EntityDeclaration{{Name: "items", Fields: []framework.FieldDeclaration{
			{Name: "size", Type: "enum", Values: []string{"s", "m", "l", "x"}},
			{Name: "tone", Type: "enum", Values: []string{"red", "blue", "green", "gold"}},
		}}},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "items", Count: 2, Weights: map[string]map[string]int{
			"tone": {"red": 1, "gold": 2, "blue": 3, "green": 4},
			"size": {"x": 1, "l": 2, "s": 3, "m": 4},
		}}},
	}
	assertFileContains(t, filesByName(mustRenderAppSpecFiles(t, bp)), "stubs.go",
		`Weights: map[string]map[string]int{"size": {"l": 2, "m": 4, "s": 3, "x": 1}, "tone": {"blue": 3, "gold": 2, "green": 4, "red": 1}}`)
}

func marketingAppGo(t *testing.T, auth, dark bool) string {
	t.Helper()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Mkt", Module: "example.com/mkt"},
		Entities: []framework.EntityDeclaration{{Name: "notes", Fields: []framework.FieldDeclaration{{Name: "body", Type: "string"}}}},
		Screens: []appspec.AppSpecScreen{
			{Name: "home", Route: "/", Layout: "marketing"},
			{Name: "notes", Route: "/notes", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "notes"}}},
		},
	}
	if auth {
		bp.App.Auth.Enabled, bp.App.Auth.DevMode = true, true
		bp.Screens = append(bp.Screens, appspec.AppSpecScreen{Name: "login", Route: "/login", Body: []appspec.AppSpecBlock{{Kind: "login_form"}}})
	}
	if dark {
		bp.App.ThemeDark = map[string]string{"background": "#000000"}
	}
	return fileContent(mustRenderAppSpecFiles(t, bp), "app.go")
}

func sliceBetween(s, from, to string) string {
	i := strings.Index(s, from)
	if i < 0 {
		return ""
	}
	j := strings.Index(s[i:], to)
	if j < 0 {
		return s[i:]
	}
	return s[i : i+j]
}

func TestMarketingHeaderShape(t *testing.T) {
	t.Parallel()
	plain := sliceBetween(marketingAppGo(t, false, false), "func marketingHeader(", "func marketingFooter(")
	if plain == "" || strings.Contains(plain, "Links:") {
		t.Errorf("header with no surviving link emits Links:\n%s", plain)
	}
	authGo := marketingAppGo(t, true, true)
	header := sliceBetween(authGo, "func marketingHeader(", "func marketingFooter(")
	assertContains(t, header,
		"links = append(links, siteheader.Link{Label: chromeTextDashboard.Text(ctx), Href: ",
		"ui.ThemeToggle(ui.ThemeToggleConfig{Ctx: ctx, Variant: ui.ThemeToggleIcon})",
	)
	assertContains(t, authGo, "ui.Stack(ui.StackConfig{Screen: true, StickyHeader: true, Gap: ui.GapNone},")
}

func TestEntityScreensMountTheToastStack(t *testing.T) {
	t.Parallel()
	assertContains(t, marketingAppGo(t, false, false), `stack := preset.ToastStack("app-toasts").Build()`)
}

func TestFooterHasNoEmptyColumns(t *testing.T) {
	t.Parallel()
	footer := sliceBetween(marketingAppGo(t, false, false), "func marketingFooter(", "\n}\n")
	if footer == "" || strings.Contains(footer, "Columns:") {
		t.Errorf("footer emits columns with no surviving link:\n%s", footer)
	}
}

func TestAppUIIsBuiltBeforeTheScreensMount(t *testing.T) {
	t.Parallel()
	appGo := marketingAppGo(t, false, false)
	build, mount := strings.Index(appGo, "appUI = fwApp.EntityUI("), strings.Index(appGo, "\tmountGenerated(fwApp, site, db)")
	if build < 0 || mount < 0 || build > mount {
		t.Errorf("appUI built after screens mount (build@%d, mount@%d)", build, mount)
	}
}

//gofastr:test-reads /cmd/gofastr/internal/appgen/testdata/union/gofastr.yml

func e2eAppSpecYAML(t *testing.T, driver, dbURL string) string {
	t.Helper()
	return "app:\n  name: Demo\n  module: example.com/demo\n  db:\n    driver: " + driver +
		"\n    url: " + dbURL + "\nentities:\n  - name: posts\n    crud: true\n    fields:\n      - name: title\n        type: string\n        required: true\nscreens:\n  - name: home\n    route: /\n    title: Home\n    body:\n      - type: heading\n        level: 1\n        text: Demo\n"
}

func e2eTestGo(t *testing.T, driver string) string {
	t.Helper()
	url := "file:demo.db"
	if driver == "postgres" {
		url = "postgres://demo:demo@localhost:5432/demo?sslmode=disable"
	}
	byName := mustRenderSpec(t, e2eAppSpecYAML(t, driver, url))
	got, ok := byName["e2e_test.go"]
	if !ok {
		t.Fatalf("e2e_test.go not generated for driver=%q", driver)
	}
	return got
}

func TestE2ETemplateAppendsExeOnWindows(t *testing.T) {
	t.Parallel()
	assertContains(t, e2eTestGo(t, "sqlite"), `if runtime.GOOS == "windows"`, `bin += ".exe"`, `"runtime"`)
}

func TestE2ETemplateSQLiteKeepsFileDSN(t *testing.T) {
	t.Parallel()
	got := e2eTestGo(t, "sqlite")
	assertContains(t, got, `DATABASE_URL=file:`)
	assertNotContains(t, got, "e2ePostgresDSN", "DB_DRIVER=postgres")
}

func TestE2ETemplatePostgresProvisionsDB(t *testing.T) {
	t.Parallel()
	got := e2eTestGo(t, "postgres")
	assertContains(t, got,
		"func e2ePostgresDSN(t *testing.T) string",
		`os.Getenv("TEST_POSTGRES_DSN")`,
		`t.Skip("TEST_POSTGRES_DSN unset; skipping postgres e2e")`,
		`DATABASE_URL="+dbURL, "DB_DRIVER=postgres`,
		`testkit.NewIsolatedDBDSN(t, adminDSN)`,
		`"context"`,
	)
	assertNotContains(t, got, "CREATE DATABASE", "DROP DATABASE", "pg_terminate_backend", "url.Parse(adminDSN)", "DATABASE_URL=file:")
}

func TestE2ETemplatePostgresCompiles(t *testing.T) {
	t.Parallel()
	clitest.VariantBuild(t)
	root := clitest.RepoRootDir(t)
	goVersion, err := clitest.RepoGoVersion(root)
	if err != nil {
		t.Fatalf("repoGoVersion: %v", err)
	}
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module example.com/demo\n\ngo "+goVersion+"\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => "+root+"\n")
	if err := clitest.CopyGoSum(root, dir); err != nil {
		t.Fatalf("copy go.sum: %v", err)
	}
	bp := mustLoadAppSpec(t, e2eAppSpecYAML(t, "postgres", "postgres://demo:demo@localhost:5432/demo?sslmode=disable"))
	bp.App.OutputDir = "gen"
	for _, file := range mustRenderAppSpecFiles(t, bp) {
		clitest.WriteFileAll(t, filepath.Join(dir, "gen", file.Name), file.Content)
	}
	cmd := exec.Command("go", "test", "-short", "-mod=mod", "./gen/entities", "./gen")
	cmd.Dir = dir
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("postgres generated app did not compile: %v\n%s", err, output)
	}
}

func TestE2ELoadsTheSeedPasswordWithoutGatedScreens(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Auth: appspec.AppSpecAuth{Enabled: true}, Admin: appspec.AppSpecAdmin{SeedEmail: "a@example.com", SeedPassword: "x"}},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}},
	}
	assertContains(t, renderAppSpecE2ETest(bp), "dotenv.LoadAndApply")
}

func TestGeneratedE2ERequiresASession(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds and runs a generated suite")
	}
	root := clitest.RepoRootDir(t)
	dir := t.TempDir()
	version, err := clitest.RepoGoVersion(root)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(dir, "go.mod"), "module local/sessionprobe\n\ngo "+version+"\nrequire github.com/DonaldMurillo/gofastr v0.0.0\nreplace github.com/DonaldMurillo/gofastr => "+root+"\n")
	if err := clitest.CopyGoSum(root, dir); err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, filepath.Join(dir, "e2e_test.go"), renderAppSpecE2ETest(authBaseSpec("")))
	mustWriteFile(t, filepath.Join(dir, "main.go"), `package main
import ("fmt"; "net"; "net/http"; "os"; "strings")
func page(w http.ResponseWriter, text string) { fmt.Fprint(w, "<html><body>acct "+text+" ", strings.Repeat("padding ", 30), "</body></html>") }
func main() {
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { page(w, "home") })
	http.HandleFunc("/login", func(w http.ResponseWriter, r *http.Request) { page(w, "sign in") })
	http.HandleFunc("/signup", func(w http.ResponseWriter, r *http.Request) { page(w, "sign up") })
	http.HandleFunc("/dashboard", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("sess"); err != nil || c.Value != "ok" { http.Redirect(w, r, "/login?next=/dashboard", http.StatusSeeOther); return }
		page(w, "dashboard")
	})
	http.HandleFunc("/auth/login", func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("FAKE_LOGIN") == "ok" { http.SetCookie(w, &http.Cookie{Name: "sess", Value: "ok", Path: "/"}) }
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	ln, err := net.Listen("tcp", os.Getenv("PORT"))
	if err != nil { panic(err) }
	fmt.Printf("Now Listening: Podcasts server ready\nPID: %d\nListening: http://%s\n", os.Getpid(), ln.Addr())
	if err := http.Serve(ln, nil); err != nil { panic(err) }
}
`)
	for _, mode := range []string{"ok", "none"} {
		cmd := exec.Command("go", "test", "-run", "^TestE2E$", "-count=1")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "FAKE_LOGIN="+mode, "GOFLAGS=-mod=mod")
		out, err := cmd.CombinedOutput()
		if mode == "ok" {
			if err != nil {
				t.Fatalf("working session failed: %v\n%s", err, out)
			}
			continue
		}
		if err == nil || !strings.Contains(string(out), "authed screen /dashboard = 303") {
			t.Errorf("login %s: err=%v\n%s", mode, err, out)
		}
	}
}

func seedBp(fields []framework.FieldDeclaration, seeds ...appspec.AppSpecSeedEntity) appspec.AppSpec {
	return appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "SeedApp", Module: "example.com/seedapp", DBDriver: "sqlite", DBURL: "file:seed.db"},
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: fields}},
		Seed:     seeds,
	}
}

func seedStubs(t *testing.T, fields []framework.FieldDeclaration, row map[string]any) string {
	t.Helper()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Seed", Module: "example.com/seed", DBDriver: "sqlite", DBURL: "file:seed.db"},
		Entities: []framework.EntityDeclaration{{Name: "items", Fields: fields}},
		Seed:     []appspec.AppSpecSeedEntity{{Entity: "items", Rows: []map[string]any{row}}},
	}
	return fileContent(mustRenderAppSpecFiles(t, bp), "stubs.go")
}

func TestDecimalSeedIsAString(t *testing.T) {
	t.Parallel()
	assertContains(t, seedStubs(t, []framework.FieldDeclaration{{Name: "price", Type: "decimal"}}, map[string]any{"price": 12.5}), `"price": "12.5"`)
}

func TestSeedLiteralKeysAreSorted(t *testing.T) {
	t.Parallel()
	keys := []string{"h", "c", "f", "a", "g", "b", "e", "d"}
	var fields []framework.FieldDeclaration
	row, obj := map[string]any{}, map[string]any{}
	for i, k := range keys {
		fields = append(fields, framework.FieldDeclaration{Name: k, Type: "int"})
		row[k], obj[k] = i, i
	}
	fields = append(fields, framework.FieldDeclaration{Name: "meta", Type: "json"})
	row["meta"] = obj
	assertContains(t, seedStubs(t, fields, row), `{"a": 3, "b": 5, "c": 1, "d": 7, "e": 6, "f": 2, "g": 4, "h": 0, "meta": map[string]any{"a": 3, "b": 5, "c": 1, "d": 7, "e": 6, "f": 2, "g": 4, "h": 0}}`)
}

func TestSecondListTitleIsLevelTwo(t *testing.T) {
	t.Parallel()
	entities := []framework.EntityDeclaration{
		{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
		{Name: "gadgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
	}
	src := renderScreen(t, "screen_widgets_crud.go", entities, appspec.AppSpecScreen{Name: "home", Route: "/", Body: []appspec.AppSpecBlock{
		{Kind: "entity_list", Entity: "widgets", Text: "Widgets"},
		{Kind: "entity_list", Entity: "gadgets", Text: "Gadgets"},
	}})
	first, second := strings.Index(src, `appUI.List("widgets")`), strings.Index(src, `appUI.List("gadgets")`)
	if first < 0 || second < 0 {
		t.Fatalf("lists not on screen:\n%s", src)
	}
	assertContains(t, src[first:second], ".Text(ctx), 1)")
	assertContains(t, src[second:], ".Text(ctx), 2)")
}

func seedDetailAppSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App:  appspec.AppSpecApp{Name: "SeedDetail", Module: "example.com/seeddetail"},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "posts", Rows: []map[string]any{{"title": "Hello"}}}},
	}
}

func TestSeedCreateErrorCarriesFieldDetail(t *testing.T) {
	t.Parallel()
	assertContains(t, RenderAppSpecMain(seedDetailAppSpec()),
		"return seedCreateError(s.Entity, i+1, err)",
		"func seedCreateError(entity string, index int, err error) error",
		`return fmt.Errorf("seed %s row %d: %w", entity, index, err)`,
	)
}

func TestSeedErrorOmitsRowValues(t *testing.T) {
	t.Parallel()
	assertNotContains(t, RenderAppSpecMain(seedDetailAppSpec()), "seedRowLabel", `fmt.Sprintf("%v", row)`)
}

func TestRenderLeavesSeedRecipeAlone(t *testing.T) {
	t.Parallel()
	spec, err := appspec.LoadAppSpec(filepath.Join("testdata", "union", "gofastr.yml"))
	if err != nil {
		t.Fatal(err)
	}
	recipes := 0
	for _, s := range spec.Seed {
		if s.Count > 0 {
			recipes++
		}
	}
	if recipes == 0 {
		t.Fatal("union spec seeds no recipe")
	}
	before := deepCopySeed(spec.Seed)
	stubs := func() string {
		t.Helper()
		files, err := RenderAppSpecCode(spec)
		if err != nil {
			t.Fatal(err)
		}
		got := filesByName(files)["stubs.go"]
		if got == "" {
			t.Fatal("no stubs.go rendered")
		}
		return got
	}
	first := stubs()
	if !reflect.DeepEqual(spec.Seed, before) {
		t.Errorf("render mutated caller's seed")
	}
	if stubs() != first {
		t.Error("second render wrote different stubs.go")
	}
}

func deepCopySeed(in []appspec.AppSpecSeedEntity) []appspec.AppSpecSeedEntity {
	out := make([]appspec.AppSpecSeedEntity, len(in))
	for i, s := range in {
		out[i] = s
		if s.Rows != nil {
			out[i].Rows = make([]map[string]any, len(s.Rows))
			for j, row := range s.Rows {
				out[i].Rows[j], _ = deepCopyValue(row).(map[string]any)
			}
		}
		if s.Weights != nil {
			out[i].Weights = make(map[string]map[string]int, len(s.Weights))
			for col, w := range s.Weights {
				out[i].Weights[col] = maps.Clone(w)
			}
		}
	}
	return out
}

func deepCopyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		if x == nil {
			return x
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopyValue(e)
		}
		return out
	case []any:
		if x == nil {
			return x
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopyValue(e)
		}
		return out
	}
	return v
}

func TestSeedNullStaysNullForEveryType(t *testing.T) {
	t.Parallel()
	for _, typ := range []string{"string", "text", "int", "float", "decimal", "bool", "enum", "uuid", "timestamp", "date", "json", "image", "file", "relation"} {
		bp := seedBp(
			[]framework.FieldDeclaration{{Name: "blank", Type: typ, Values: []string{"a"}, To: "posts"}},
			appspec.AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"blank": nil}}},
		)
		assertContains(t, RenderAppSpecStubs(bp), `{"blank": nil},`)
	}
}

func checkComplexSeedValue(t *testing.T, value any, datum string) {
	t.Helper()
	bp := seedBp(
		[]framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}, {Name: "meta", Type: "json"}},
		appspec.AppSpecSeedEntity{Entity: "posts", Rows: []map[string]any{{"title": "T", "meta": value}}},
	)
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("fixture must validate: %v", err)
	}
	stubs := RenderAppSpecStubs(bp)
	i := strings.Index(stubs, `"meta":`)
	if i < 0 {
		t.Fatalf("seed row lost meta key:\n%s", stubs)
	}
	if strings.HasPrefix(stubs[i:], `"meta": nil`) {
		t.Fatalf("SECURITY: [seed] emitted value silently nulled:\n%s", stubs)
	}
	assertContains(t, stubs, datum)
	if _, err := parser.ParseFile(token.NewFileSet(), "stubs.go", stubs, parser.AllErrors); err != nil {
		t.Fatalf("emitted stubs.go does not parse: %v\n%s", err, stubs)
	}
}

func TestSeedComplexValueEmittedNotNulled(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		datum string
	}{
		{"object on json column", map[string]any{"a": int64(1)}, `"a":`},
		{"list inside list", []any{[]any{"x"}}, `"x"`},
		{"object inside list", []any{map[string]any{"b": int64(2)}}, `"b":`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkComplexSeedValue(t, tc.value, tc.datum) })
	}
}

func TestSeedRequiresDatabase(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "NoDB", Module: "example.com/nodb"},
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}}},
		Seed:     []appspec.AppSpecSeedEntity{{Entity: "posts", Rows: []map[string]any{{"title": "x"}}}},
	}
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("seeded spec without app.db must validate: %v", err)
	}
	assertFileContains(t, filesByName(mustRenderAppSpecFiles(t, bp)), "main.go", `getEnv("DB_DRIVER", "sqlite")`, `"file:gofastr.db"`)
	bp.App.DBDriver, bp.App.DBURL = "sqlite", "file:x.db"
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("seeded spec with db must validate: %v", err)
	}
}

func TestCountSeedRefusesUnfillableRequired(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "CntRel", Module: "example.com/cnt", DBDriver: "sqlite", DBURL: "file:cnt.db"},
		Entities: []framework.EntityDeclaration{
			{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}},
			{Name: "comments", Fields: []framework.FieldDeclaration{
				{Name: "body", Type: "string"},
				{Name: "post_id", Type: "relation", To: "posts", Required: true},
			}},
		},
		Seed: []appspec.AppSpecSeedEntity{{Entity: "comments", Count: 3}},
	}
	if err := appspec.ValidateAppSpec(bp); err == nil {
		t.Fatalf("SECURITY: [seed] count-seed on required relation accepted: %+v", ExpandAppSpecSeed(bp).Seed[0].Rows)
	}
	bp.Seed = []appspec.AppSpecSeedEntity{{Entity: "posts", Count: 3}}
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("scalar count-seed must validate: %v", err)
	}
}

var goLiteralBreakers = []string{
	"x`+PWN()+`y",
	`x"+PWN()+"y`,
	"x\nfunc PWN() {}\nvar y = \"",
	"x\r\nPWN()",
}

func TestAppSpecEmittersRejectOrNeutralizeLiteralBreakers(t *testing.T) {
	t.Parallel()
	for _, payload := range goLiteralBreakers {
		label := strings.NewReplacer("\n", "N", "\r", "R", "`", "BT", `"`, "Q").Replace(payload)
		for _, tc := range appSpecPayloadSites(payload) {
			t.Run(tc.site+"/"+label, func(t *testing.T) { renderBreakerSite(t, tc.site, tc.bp) })
		}
	}
}

func renderBreakerSite(t *testing.T, site string, bp appspec.AppSpec) {
	t.Helper()
	if err := appspec.ValidateAppSpec(bp); err != nil {
		return
	}
	files, err := RenderAppSpecFiles(bp)
	if err != nil {
		return
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name, ".go") {
			assertPayloadStayedData(t, site, f.Name, f.Content)
		}
	}
}

func assertPayloadStayedData(t *testing.T, site, name, src string) {
	t.Helper()
	if !strings.Contains(src, "PWN") {
		return
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.AllErrors)
	if err != nil {
		t.Fatalf("SECURITY: [injection] %s: emitted %s does not parse: %v", site, name, err)
	}
	var escaped bool
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && strings.Contains(id.Name, "PWN") {
			escaped = true
			return false
		}
		return true
	})
	if escaped {
		t.Fatalf("SECURITY: [injection] %s: payload became identifier in %s", site, name)
	}
}

type payloadSite struct {
	site string
	bp   appspec.AppSpec
}

func appSpecPayloadSites(payload string) []payloadSite {
	base := func() appspec.AppSpec {
		return appspec.AppSpec{
			App:      appspec.AppSpecApp{Name: "app"},
			Entities: []framework.EntityDeclaration{{Name: "tickets", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
			Screens:  []appspec.AppSpecScreen{{Name: "home", Route: "/", Type: "page"}},
		}
	}
	var out []payloadSite
	add := func(site string, mut func(*appspec.AppSpec)) {
		bp := base()
		mut(&bp)
		out = append(out, payloadSite{site, bp})
	}
	add("app.name", func(b *appspec.AppSpec) { b.App.Name = payload })
	add("app.description", func(b *appspec.AppSpec) { b.App.Description = payload })
	add("entity.table", func(b *appspec.AppSpec) { b.Entities[0].Table = payload })
	add("field.enum", func(b *appspec.AppSpec) { b.Entities[0].Fields[0].Values = []string{payload} })
	add("screen.route", func(b *appspec.AppSpec) { b.Screens[0].Route = "/" + payload })
	add("screen.title", func(b *appspec.AppSpec) { b.Screens[0].Title = payload })
	add("screen.description", func(b *appspec.AppSpec) { b.Screens[0].Description = payload })
	add("block.text", func(b *appspec.AppSpec) { b.Screens[0].Body = []appspec.AppSpecBlock{{Kind: "text", Text: payload}} })
	add("block.heading", func(b *appspec.AppSpec) {
		b.Screens[0].Body = []appspec.AppSpecBlock{{Kind: "heading", Level: 1, Text: payload}}
	})
	add("block.class", func(b *appspec.AppSpec) {
		b.Screens[0].Body = []appspec.AppSpecBlock{{Kind: "text", Text: "hi", Class: payload}}
	})
	add("block.href", func(b *appspec.AppSpec) {
		b.Screens[0].Body = []appspec.AppSpecBlock{{Kind: "text", Text: "hi", Href: payload}}
	})
	add("block.empty_text", func(b *appspec.AppSpec) {
		b.Screens[0].Body = []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "tickets", EmptyText: payload}}
	})
	return out
}

func TestHookWithANonIdentifierHandlerIsNotWired(t *testing.T) {
	t.Parallel()
	bp := loadSpecYAML(t, wiringSpec)
	bp.Hooks = append(bp.Hooks,
		appspec.AppSpecHook{ID: "good", Entity: "posts", When: "before_create", Handler: "auditPost"},
		appspec.AppSpecHook{ID: "bad", Entity: "posts", When: "before_create", Handler: "os.Exit"})
	files := filesByName(mustRenderAppSpecFiles(t, bp))
	assertFileContains(t, files, "main.go", "RegisterHook(framework.BeforeCreate, auditPost)")
	assertFileContains(t, files, "stubs.go", "func auditPost(")
	assertFileNotContains(t, files, "main.go", "os.Exit")
	assertFileNotContains(t, files, "stubs.go", "os.Exit")
}

func TestHookDescriptionStaysInItsComment(t *testing.T) {
	t.Parallel()
	bp := loadSpecYAML(t, wiringSpec)
	bp.Hooks = append(bp.Hooks, appspec.AppSpecHook{ID: "h", Entity: "posts", When: "before_create", Handler: "auditPost", Description: "audit\nfunc injected() {}"})
	assertFileNotContains(t, filesByName(mustRenderAppSpecFiles(t, bp)), "stubs.go", "\nfunc injected()")
}

func hookBp(h appspec.AppSpecHook) appspec.AppSpec {
	return appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "HookApp", Module: "example.com/hooks", DBDriver: "sqlite", DBURL: "file:hooks.db"},
		Entities: []framework.EntityDeclaration{{Name: "tasks", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string", Required: true}}}},
		Hooks:    []appspec.AppSpecHook{h},
	}
}

var validHook = appspec.AppSpecHook{
	ID: "tasks_before_create_validate", Entity: "tasks", When: "before_create",
	Handler: "validateTaskTitle", Description: "reject empty titles",
}

func TestAppSpecHooksReachGeneratedApp(t *testing.T) {
	t.Parallel()
	bp := hookBp(validHook)
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("fixture must validate: %v", err)
	}
	files := mustRenderAppSpecFiles(t, bp)
	for _, f := range files {
		if strings.Contains(f.Content, "validateTaskTitle") || strings.Contains(f.Content, "tasks_before_create_validate") {
			return
		}
	}
	t.Fatalf("SECURITY: [hooks] app spec hook %q appears in NO generated file: %v", validHook.ID, fileNames(files))
}

func TestNavItemIconReachesGeneratedApp(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "IconApp", Module: "example.com/icon", DBDriver: "sqlite", DBURL: "file:icon.db"},
		Nav: []appspec.AppSpecNavItem{{Label: "Home", Href: "/", Icon: "home"}},
	}
	if err := appspec.ValidateAppSpec(bp); err != nil {
		t.Fatalf("fixture must validate: %v", err)
	}
	files := mustRenderAppSpecFiles(t, bp)
	for _, f := range files {
		if strings.Contains(f.Content, `"home"`) {
			return
		}
	}
	t.Fatalf("SECURITY: [nav] nav item icon %q emitted nowhere: %v", "home", fileNames(files))
}

func TestFontFamilyCannotInjectCSS(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		`Evil'} body{background:url('https://attacker.test/exfil')}@font-face{font-family:'z`,
		`Inter"; } body { display:none } .x{`,
		"Inter\\3c/style\\3e",
	} {
		if got := appSpecFontFamilyName(in); strings.ContainsAny(got, `'"{}();\/<>:`) {
			t.Errorf("font family %q survived sanitisation as %q", in, got)
		}
	}
	for in, want := range map[string]string{"Inter": "Inter", "'Playfair Display', serif": "Playfair Display", "IBM Plex Sans": "IBM Plex Sans"} {
		if got := appSpecFontFamilyName(in); got != want {
			t.Errorf("appSpecFontFamilyName(%q) = %q, want %q", in, got, want)
		}
	}
}

// A port the test picks and hands over can be taken before the server binds
// it: CI lost one that way on 2026-12-27.
func TestE2EServerPicksItsOwnPort(t *testing.T) {
	const port, ready = `"PORT="+e2eAnyPort`, "e2eWaitReady(t, srv)"
	for _, driver := range []string{"sqlite", "postgres"} {
		var bp appspec.AppSpec
		bp.App.DBDriver = driver
		for name, src := range map[string]string{
			"e2e_test.go": e2eTestGo(t, driver),
			"axe_test.go": renderAppSpecAxeTest(bp),
		} {
			if strings.Contains(src, "net.Listen(") {
				t.Errorf("%s %s picks a port before the server starts", driver, name)
			}
			if !strings.Contains(src, port) || !strings.Contains(src, ready) {
				t.Errorf("%s %s does not take the address the server reports", driver, name)
			}
		}
	}
}
