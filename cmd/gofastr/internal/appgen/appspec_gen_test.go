package appgen

import (
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/dsnredact"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestScreenAPIBaseMatchesTheFrameworkMount(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"v1//api", "./v1/api", "v1/api/."} {
		t.Run(prefix, func(t *testing.T) {
			files := mustRenderSpec(t, "app:\n  name: Prefix\n  module: example.com/prefix\n  api_prefix: \""+prefix+"\"\n  db:\n    driver: sqlite\n    url: file:test.db\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\nscreens:\n  - name: write\n    route: /write\n    body:\n      - kind: entity_form\n        entity: posts\n        fields: [title]\n")
			assertFileContains(t, files, "screen_write.go", `interactive.Post("/v1/api/posts")`)
		})
	}
}

func checkAPIPrefixSpelling(t *testing.T, prefix string) {
	t.Helper()
	const head = "app:\n  name: Prefix\n  module: example.com/prefix\n  api_prefix: \"%s\"\n  pwa:\n    enabled: true\n  db:\n    driver: sqlite\n    url: file:test.db\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n"
	load := func(rest string) (appspec.AppSpec, error) {
		_, path := specWorkspace(t, strings.Replace(head, "%s", prefix, 1)+rest)
		return appspec.LoadAppSpec(path)
	}
	bp, err := load("screens:\n  - name: write\n    route: /write\n    body:\n      - kind: entity_form\n        entity: posts\n        fields: [title]\n")
	mustNoErr(t, err)
	if bp.App.APIBase() != "/v1/api" {
		t.Errorf("APIBase() = %q, want /v1/api", bp.App.APIBase())
	}
	raw := bp
	raw.App.APIPrefix = prefix
	for _, b := range []appspec.AppSpec{bp, raw} {
		assertContains(t, appSpecPWAOptionLiteral(b), `DenyPaths: []string{"/v1/api"}`)
	}
	assertFileContains(t, filesByName(mustRenderAppSpecFiles(t, bp)), "screen_write.go", `interactive.Post("/v1/api/posts")`)
	_, err = load("screens:\n  - name: clash\n    route: /v1/api/posts\n    body:\n      - kind: markdown\n        text: hi\n")
	assertErrContains(t, err, "screen on api mount", "/v1/api/posts")
	if _, err := load("endpoints:\n  - name: feature\n    entity: posts\n    method: POST\n    path: \"{id}/feature\"\n    handler: entities/posts_endpoints.go#Feature\n"); err != nil {
		t.Errorf("single endpoint: %v", err)
	}
	_, err = load("endpoints:\n  - name: feature\n    entity: posts\n    method: GET\n    path: \"{id}/feature\"\n    handler: entities/posts_endpoints.go#Feature\n  - name: search\n    entity: posts\n    method: GET\n    path: \"search/{term}\"\n    handler: entities/posts_endpoints.go#Search\n")
	assertErrContains(t, err, "overlapping endpoints", "GET /v1/api/posts/search/{term}")
}

func TestAPIPrefixSpellingsShareTheFrameworkMount(t *testing.T) {
	for _, prefix := range []string{"v1/api", "/v1/api/", "v1//api", "./v1/api", "v1/api/.", "v1/x/../api"} {
		t.Run(prefix, func(t *testing.T) { checkAPIPrefixSpelling(t, prefix) })
	}
}

func TestAppSpecMainEmitsAppIcon(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Theme: map[string]string{"primary": "#4338CA"}}}
	assertContains(t, RenderAppSpecMain(bp),
		`uihost.WithAppIcons(fwimage.AppIcons(appIconPNG()))`,
		`func appIconPNG() []byte`,
		`fwimage "github.com/DonaldMurillo/gofastr/framework/image"`,
		`"#4338CA"`,
	)
}

func TestAppSpecMainEmitsRobots(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}}
	assertContains(t, RenderAppSpecMain(bp), `uihost.WithRobots(uihost.RobotsConfig{Disallow: []string{"/__gofastr/"}})`)
}

func TestAppSpecIconStopsFallBackOnNonHexPrimary(t *testing.T) {
	t.Parallel()
	from, to := appSpecIconStops(appspec.AppSpec{App: appspec.AppSpecApp{Theme: map[string]string{"primary": "oklch(0.82 0.155 78)"}}})
	if !strings.HasPrefix(from, "#") || len(from) != 7 || !strings.HasPrefix(to, "#") || len(to) != 7 {
		t.Errorf("stops must be #RRGGBB, got %q %q", from, to)
	}
}

func TestAppSpecIconStopsDarkenPrimary(t *testing.T) {
	t.Parallel()
	from, to := appSpecIconStops(appspec.AppSpec{App: appspec.AppSpecApp{Theme: map[string]string{"primary": "#4338CA"}}})
	if from != "#4338CA" || to == from {
		t.Errorf("stops = %q %q, want #4338CA and darkened variant", from, to)
	}
}

func TestFontFetchChecksThePathNotTheQuery(t *testing.T) {
	for _, u := range []string{"https://fonts.gstatic.com/evil?x=.woff2", "https://fonts.gstatic.com/evil#.woff2"} {
		if appSpecIsGstaticWoff2(u) {
			t.Errorf("%s accepted", u)
		}
	}
}

type fontRoundTrip func(*http.Request) (*http.Response, error)

func (f fontRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFontFetchRefusesARedirectOffTheHost(t *testing.T) {
	var fetched []string
	old := appSpecFontHTTPClient.Transport
	t.Cleanup(func() { appSpecFontHTTPClient.Transport = old })
	appSpecFontHTTPClient.Transport = fontRoundTrip(func(r *http.Request) (*http.Response, error) {
		fetched = append(fetched, r.URL.String())
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("woff2")), Request: r}
		if r.URL.Host == "fonts.gstatic.com" && r.URL.Path != "/s/moved.woff2" {
			resp.StatusCode = http.StatusFound
			resp.Header.Set("Location", r.URL.Query().Get("to"))
		}
		return resp, nil
	})
	for _, to := range []string{"https://attacker.test/x.woff2", "http://fonts.gstatic.com/s/moved.woff2"} {
		fetched = nil
		if _, err := appSpecFontHTTPGet("https://fonts.gstatic.com/s/x.woff2?to=" + url.QueryEscape(to)); err == nil {
			t.Errorf("redirect to %s was followed", to)
		}
		if len(fetched) != 1 {
			t.Errorf("redirect to %s: requests %v", to, fetched)
		}
	}
	data, err := appSpecFontHTTPGet("https://fonts.gstatic.com/s/x.woff2?to=" + url.QueryEscape("https://fonts.gstatic.com/s/moved.woff2"))
	if err != nil || string(data) != "woff2" {
		t.Errorf("same-host https redirect: %q, %v", data, err)
	}
}

func TestPWAAppGetsAStaticDirAndItsMountsDenied(t *testing.T) {
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", APIPrefix: "v1", PWA: appspec.AppSpecPWA{Enabled: true}}}
	if got := appSpecEffectiveStaticDir(bp); got != "static" {
		t.Errorf("static dir = %q, want static", got)
	}
	assertContains(t, appSpecPWAOptionLiteral(bp), `"/v1"`)
}

func TestFontFromAMovedCDNIsReportedMissing(t *testing.T) {
	var hosts []string
	prevFetch, prevRT := FontFetcher, appSpecFontHTTPClient.Transport
	t.Cleanup(func() { FontFetcher, appSpecFontHTTPClient.Transport = prevFetch, prevRT })
	FontFetcher = fetchGoogleFontWoff2
	appSpecFontHTTPClient.Transport = fontRoundTrip(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		css := "/* latin */\n@font-face { src: url(https://fonts.moved.example/s/x.woff2) format('woff2'); }"
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(css)), Request: r}, nil
	})
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Fonts", Module: "example.com/fonts", Theme: map[string]string{"font_heading": "Test Sans"}}}
	files := mustRenderAppSpecFiles(t, bp)
	if got := appSpecMissingFontSlugs(bp, files); len(got) != 1 || got[0] != "static/fonts/test-sans.woff2" {
		t.Errorf("missing fonts = %v", got)
	}
	if len(hosts) == 0 {
		t.Fatal("generation fetched no font")
	}
	for _, h := range hosts {
		if h != "fonts.googleapis.com" {
			t.Errorf("fetched from %s", h)
		}
	}
}

func appGoFor(t *testing.T, bp appspec.AppSpec) string {
	t.Helper()
	mustNoErr(t, appspec.ValidateAppSpec(bp), "validateAppSpec")
	return filesByName(mustRenderAppSpecFiles(t, bp))["app.go"]
}

func TestDarkOverlayKeepsDefaultPalette(t *testing.T) {
	t.Parallel()
	appGo := appGoFor(t, bpTheme(map[string]string{"primary": "#2563EB"}, map[string]string{"primary": "#ff0000"}))
	seed := strings.Index(appGo, "theme.DarkColors = uitheme.Default().DarkColors")
	over := strings.Index(appGo, `theme.DarkColors["primary"] = "#ff0000"`)
	ink := strings.Index(appGo, `theme.DarkColors["primary-fg"] = theme.Colors.PrimaryFg.Value`)
	if seed < 0 || over < seed || ink < over {
		t.Fatalf("dark palette ordering wrong (seed@%d, over@%d, ink@%d)", seed, over, ink)
	}
	assertContains(t, appGo, `uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"`)
}

func TestDarkOnlyThemeEmitsAppTheme(t *testing.T) {
	t.Parallel()
	appGo := appGoFor(t, bpTheme(map[string]string{}, map[string]string{"primary": "#ff0000"}))
	assertContains(t, appGo, "func appTheme() style.Theme", "site.WithTheme(appTheme())", `theme.DarkColors["primary"] = "#ff0000"`)
}

func TestAppFollowsTheURLsEngine(t *testing.T) {
	t.Parallel()
	for url, driver := range map[string]string{
		"postgres://demo@localhost/demo": "postgres", "PostgreSQL://demo:fixture@localhost/demo": "postgres",
		"file:demo.db": "sqlite", "file:x.db?note=postgres://demo@localhost/x": "sqlite",
	} {
		files := mustRenderSpec(t, e2eAppSpecYAML(t, "", url))
		assertFileContains(t, files, "main.go", `getEnv("DB_DRIVER", "`+driver+`")`)
		for _, name := range []string{"e2e_test.go", "axe_test.go"} {
			if got := strings.Contains(files[name], "DB_DRIVER=postgres"); got != (driver == "postgres") {
				t.Errorf("url %s: %s postgres=%v, want %v", url, name, got, driver == "postgres")
			}
		}
	}
}

func TestKeywordDSNNeedsADriver(t *testing.T) {
	t.Parallel()
	const dsn = `"host=db dbname=app password=fixture"`
	_, err := RenderAppSpecCode(mustLoadAppSpec(t, e2eAppSpecYAML(t, "", dsn)))
	assertErrContains(t, err, "keyword DSN without driver", "app.db.driver")
	assertNotContains(t, err.Error(), "fixture")
	if _, err := RenderAppSpecCode(mustLoadAppSpec(t, e2eAppSpecYAML(t, "postgres", dsn))); err != nil {
		t.Errorf("with app.db.driver set: %v", err)
	}
}

func stubFontFetcher(t *testing.T, fn func(family string) ([]byte, error)) {
	t.Helper()
	prev := FontFetcher
	FontFetcher = fn
	t.Cleanup(func() { FontFetcher = prev })
}

type stubErr struct{ s string }

func (e *stubErr) Error() string { return e.s }

var errStubOffline = &stubErr{"offline"}

func TestFontsShippedMatchCSS(t *testing.T) {
	stubFontFetcher(t, func(family string) ([]byte, error) { return []byte("wOF2-" + family), nil })
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Fonts", Module: "example.com/fonts", Theme: map[string]string{"font_heading": "Test Sans", "font_body": "Demo Serif"}}}
	files := filesByName(mustRenderAppSpecFiles(t, bp))
	for _, want := range []string{"static/fonts/test-sans.woff2", "static/fonts/demo-serif.woff2"} {
		if _, ok := files[want]; !ok {
			t.Fatalf("missing font file %s", want)
		}
	}
	assertFileContains(t, files, "app.go", `Family: "Test Sans"`, `Family: "Demo Serif"`)
	assertFileNotContains(t, files, "app.go", "@font-face {")
	assertContains(t, appSpecFontFaceCSS(bp.App.Theme), "/fonts/test-sans.woff2", "/fonts/demo-serif.woff2")
	if len(appSpecMissingFontSlugs(bp, mustRenderAppSpecFiles(t, bp))) != 0 {
		t.Fatal("no font file should be missing when fetch succeeds")
	}
}

func TestFontsOfflineReportedMissing(t *testing.T) {
	stubFontFetcher(t, func(string) ([]byte, error) { return nil, errStubOffline })
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Fonts", Module: "example.com/fonts", Theme: map[string]string{"font_heading": "Test Sans"}}}
	fontFiles, missing := appSpecFontAssets(bp)
	if len(fontFiles) != 0 || len(missing) != 1 || missing[0] != "static/fonts/test-sans.woff2" {
		t.Fatalf("fontFiles=%d missing=%v", len(fontFiles), missing)
	}
	if got := appSpecMissingFontSlugs(bp, mustRenderAppSpecFiles(t, bp)); len(got) != 1 {
		t.Fatalf("missing=%v, want 1", got)
	}
}

func mainFuncCalls(t *testing.T, src, name string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	mustNoErr(t, err, "parse main.go")
	found := false
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "buildApp" || fn.Recv != nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
					found = true
				}
			}
			return !found
		})
	}
	return found
}

func TestFontsBootCheckEmitted(t *testing.T) {
	stubFontFetcher(t, func(string) ([]byte, error) { return []byte("x"), nil })
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Fonts", Module: "example.com/fonts", Theme: map[string]string{"font_heading": "Test Sans"}}}
	main := RenderAppSpecMain(bp)
	assertContains(t, main, "static/fonts/test-sans.woff2", "os.Stat(fontFile)")
	if !mainFuncCalls(t, main, "warnMissingWebfonts") {
		t.Fatal("buildApp never calls warnMissingWebfonts")
	}
}

func TestGeneratedE2ESetsSemanticCoverageEnv(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			e2e := e2eTestGo(t, driver)
			common := strings.Index(e2e, `srv.Env = append(os.Environ(), "PORT="+e2eAnyPort, "GOFASTR_SEMANTIC_COVERAGE=1")`)
			database := strings.Index(e2e, `srv.Env = append(srv.Env, "DATABASE_URL`)
			if common < 0 || database < common {
				t.Error("semantic coverage must be set before driver-specific env")
			}
		})
	}
}

func TestEnvValueReadsBackVerbatim(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"plain", "a$b", " lead ${HOME}", `"quoted`, "'single", "tab\tend ", "x${PATH} ", ` x\`, ` a\$HOME`} {
		got, err := dotenv.Parse(strings.NewReader("K=" + envQuote(v) + "\n"))
		if err != nil {
			t.Fatalf("%q: %v", v, err)
		}
		if got["K"] != v {
			t.Errorf("envQuote(%q) read back as %q", v, got["K"])
		}
	}
}

func TestSiteDescriptionIsNeverEmpty(t *testing.T) {
	t.Parallel()
	assertFileContains(t, mustRenderSpec(t, "app:\n  name: Bare\n  module: example.com/bare\nscreens:\n  - name: home\n    route: /\n"), "main.go", `uihost.WithDescription("Bare, built with GoFastr.")`)
}

func TestFileSetShipsTestsAndNoCatalog(t *testing.T) {
	t.Parallel()
	files := renderSpecYAML(t, wiringSpec)
	byName := filesByName(files)
	for _, name := range []string{"axe_test.go", "e2e_test.go", "i18n_test.go", "i18n.go", "locales/README.md"} {
		if byName[name] == "" {
			t.Errorf("%s is missing", name)
		}
	}
	for _, f := range files {
		if strings.HasPrefix(f.Name, "locales/") && strings.HasSuffix(f.Name, ".json") {
			t.Errorf("generator wrote catalog %s", f.Name)
		}
	}
}

func TestAuthFormScreenGetsTheHooksSeam(t *testing.T) {
	t.Parallel()
	assertContains(t, fileContent(renderSpecYAML(t, wiringSpec), "auth_hooks.go"), "func authError(ctx context.Context) render.HTML")
}

func TestPWAAppShipsItsIcons(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Pwa", Module: "example.com/pwa", StaticDir: "static", PWA: appspec.AppSpecPWA{Enabled: true}},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}}}
	icons := 0
	for _, f := range mustRenderAppSpecFiles(t, bp) {
		if strings.HasPrefix(f.Name, "static/icons/") && strings.HasSuffix(f.Name, ".png") {
			icons++
		}
	}
	if icons == 0 {
		t.Error("PWA app ships no icons")
	}
}

func TestPWADoesNotTurnOnLLMMD(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Pwa", Module: "example.com/pwa", StaticDir: "static", PWA: appspec.AppSpecPWA{Enabled: true}},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}}}
	assertNotContains(t, fileContent(mustRenderAppSpecFiles(t, bp), "main.go"), "WithPublicLLMMD")
}

func TestDerivedDescriptionPluralizes(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Shop"}, Entities: []framework.EntityDeclaration{{Name: "category"}, {Name: "day"}, {Name: "news"}}}
	if got, want := AppSpecSiteDescription(bp), "Shop: manage categories, days, and news."; got != want {
		t.Errorf("description = %q, want %q", got, want)
	}
}

func TestAggregatedScreensImportNoSQL(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Agg", Module: "example.com/agg"}, Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/"}}}
	assertNotContains(t, RenderAppSpecScreens(bp), `"database/sql"`)
	assertContains(t, fileContent(mustRenderAppSpecFiles(t, bp), "screen_home.go"), `"database/sql"`)
}

func TestAdminRoleDefaultsToAdmin(t *testing.T) {
	t.Parallel()
	assertContains(t, fileContent(renderSpecYAML(t, wiringSpec), "main.go"), `AdminRole: "admin"`)
}

func TestGitignoreShipsWithoutSecrets(t *testing.T) {
	t.Parallel()
	files := filesByName(renderSpecYAML(t, "app:\n  name: Plain\n  module: example.com/plain\nscreens:\n  - name: home\n    route: /\n"))
	if files[".env"] != "" {
		t.Fatal("secret-free spec emitted .env")
	}
	assertFileContains(t, files, ".gitignore", "\n.gofastr/\n", "\n*.db\n", "\ndist/browser/\n", "\ndist/cloudflare/*\n", "\n!dist/cloudflare/wrangler.jsonc\n")
}

func TestFooterLanguageMenuFollowsPrefixes(t *testing.T) {
	t.Parallel()
	const menu = "Language: ui.LanguageMenu(ui.LanguageMenuConfig{Ctx: ctx, Position: ui.MenuTopStart}),"
	prefixed := strings.Replace(clitest.ChromeAppSpecYAML(), "  module: github.com/example/chroma\n", "  module: github.com/example/chroma\n  locale_prefixes: true\n", 1)
	assertFileContains(t, mustRenderSpec(t, prefixed), "app.go", menu)
	assertFileNotContains(t, mustRenderSpec(t, clitest.ChromeAppSpecYAML()), "app.go", "LanguageMenu")
}

func TestMainReturnsDotenvError(t *testing.T) {
	t.Parallel()
	var sb strings.Builder
	writeAppSpecMainPrelude(&sb)
	assertNotContains(t, sb.String(), "_ = dotenv.LoadAndApply")
	assertContains(t, sb.String(), "if err := dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...); err != nil {\n\t\treturn nil, \"\", err")
}

func TestMainBuildsTheAppInsideMainFunc(t *testing.T) {
	t.Parallel()
	for _, bp := range []appspec.AppSpec{
		{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}},
		{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Admin: appspec.AppSpecAdmin{Enabled: true}},
			Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}}},
	} {
		src := RenderAppSpecMain(bp)
		if err := clitest.MainHandsOff([]byte(src)); err != nil {
			t.Error(err)
		}
		checkBuildApp(t, renderedFuncs(t, src)["buildApp"])
	}
}

func TestSetupErrorsReturnToBuildApp(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Auth: appspec.AppSpecAuth{Enabled: true}}}
	appFns, mainFns, i18nFns := renderedFuncs(t, RenderAppSpecApp(bp)), renderedFuncs(t, RenderAppSpecMain(bp)), renderedFuncs(t, appSpecI18nGo)
	for _, c := range []struct {
		fn     *ast.FuncDecl
		callee string
	}{
		{appFns["registerAuth"], "authMgr.Init"}, {appFns["RegisterGenerated"], "registerAuth"},
		{mainFns["buildApp"], "RegisterGenerated"}, {mainFns["buildApp"], "translatorOption"},
		{i18nFns["translatorOption"], "i18n.LoadJSONCatalog"},
	} {
		if c.fn == nil {
			t.Fatalf("no function calls %s", c.callee)
		}
		if !returnsErrorOf(c.fn, c.callee) {
			t.Errorf("%s does not return error of %s", c.fn.Name.Name, c.callee)
		}
	}
}

func returnsErrorOf(fn *ast.FuncDecl, callee string) bool {
	list := fn.Body.List
	for i, st := range list {
		if ifs, ok := st.(*ast.IfStmt); ok && assignsErrFrom(ifs.Init, callee) && returnsErr(ifs) {
			return true
		}
		if assignsErrFrom(st, callee) && i+1 < len(list) {
			if ifs, ok := list[i+1].(*ast.IfStmt); ok && ifs.Init == nil && returnsErr(ifs) {
				return true
			}
		}
	}
	return false
}

func assignsErrFrom(st ast.Stmt, callee string) bool {
	as, ok := st.(*ast.AssignStmt)
	if !ok || len(as.Rhs) != 1 {
		return false
	}
	call, ok := as.Rhs[0].(*ast.CallExpr)
	if !ok || nodeText(call.Fun) != callee {
		return false
	}
	last, ok := as.Lhs[len(as.Lhs)-1].(*ast.Ident)
	return ok && last.Name == "err"
}

func returnsErr(ifs *ast.IfStmt) bool {
	if nodeText(ifs.Cond) != "err != nil" || len(ifs.Body.List) != 1 {
		return false
	}
	ret, ok := ifs.Body.List[0].(*ast.ReturnStmt)
	if !ok || len(ret.Results) == 0 {
		return false
	}
	holds := false
	ast.Inspect(ret.Results[len(ret.Results)-1], func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name == "err" {
			holds = true
		}
		return !holds
	})
	return holds
}

func renderedFuncs(t *testing.T, src string) map[string]*ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", src, 0)
	mustNoErr(t, err)
	funcs := map[string]*ast.FuncDecl{}
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok {
			funcs[fn.Name.Name] = fn
		}
	}
	return funcs
}

func checkBuildApp(t *testing.T, build *ast.FuncDecl) {
	t.Helper()
	if build == nil {
		t.Fatal("no buildApp")
	}
	var parts []string
	for _, st := range build.Body.List {
		parts = append(parts, nodeText(st))
	}
	assertNotContains(t, strings.Join(parts, "\n"), "log.Fatal", "framework.Main(")
	last := build.Body.List[len(build.Body.List)-1]
	if ret, ok := last.(*ast.ReturnStmt); !ok || len(ret.Results) != 3 || nodeText(ret.Results[0]) != "fwApp" {
		t.Errorf("buildApp does not end by returning fwApp")
	}
}

func nodeText(n ast.Node) string {
	var b strings.Builder
	_ = printer.Fprint(&b, token.NewFileSet(), n)
	return b.String()
}

func TestScreenWordsArePhrases(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop"},
		Screens: []appspec.AppSpecScreen{{
			Name: "home", Route: "/", Title: "Welcome",
			Body: []appspec.AppSpecBlock{
				{Kind: "page_header", Props: map[string]any{"title": "Welcome", "subtitle": "Fresh bread daily."}},
				{Type: "paragraph", Text: "Fresh bread daily."},
			},
		}},
	}
	src := filesByName(mustRenderAppSpecFiles(t, bp))["screen_home.go"]
	assertContains(t, src,
		`"github.com/DonaldMurillo/gofastr/core/i18n"`,
		`homeScreenTextWelcome = i18n.Define("shop.screens.home.welcome", "Welcome")`,
		`homeScreenTextFreshBreadDaily = i18n.Define("shop.screens.home.fresh_bread_daily", "Fresh bread daily.")`,
		`ScreenTitle(ctx context.Context) string { return homeScreenTextWelcome.Text(ctx) }`,
		`ui.PageHeaderConfig{Title: homeScreenTextWelcome.Text(ctx), Subtitle: homeScreenTextFreshBreadDaily.Text(ctx)`,
		`render.Text(homeScreenTextFreshBreadDaily.Text(ctx))`,
	)
	if n := strings.Count(src, `"Fresh bread daily."`); n != 1 {
		t.Errorf("English declared %d times, want 1", n)
	}
}

func TestCrudPhrasesOwnNamespace(t *testing.T) {
	t.Parallel()
	p, s, c := appSpecCrudPhrases("Shop", "orders", "orders_crud"), appSpecScreenPhrases("Shop", "orders", "orders"), appSpecChromePhrases("Shop")
	got := []string{p.Use("Orders"), s.Use("Orders"), c.Use("Orders")}
	if got[0] == got[1] || got[1] == got[2] || got[0] == got[2] {
		t.Fatalf("variables collide: %v", got)
	}
	want := []string{"shop.screens.orders_crud.orders", "shop.screens.orders.orders", "shop.chrome.orders"}
	for i, key := range []string{p.Decls[0].Key, s.Decls[0].Key, c.Decls[0].Key} {
		if key != want[i] {
			t.Errorf("key %d = %q, want %q", i, key, want[i])
		}
	}
}

func TestFoldedScreenNamesOwnKeys(t *testing.T) {
	t.Parallel()
	screen := func(name, route, title string) appspec.AppSpecScreen {
		return appspec.AppSpecScreen{Name: name, Route: route, Title: title, Body: []appspec.AppSpecBlock{{Type: "paragraph", Text: title}}}
	}
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop"},
		Screens: []appspec.AppSpecScreen{screen("PostsList", "/a", "Posts"), screen("postslist", "/b", "Posts!"), screen("home", "/", "Welcome")},
	}
	mustNoErr(t, appspec.ValidateAppSpec(bp), "validate")
	english := map[string]string{}
	define := regexp.MustCompile(`i18n\.Define\(("(?:[^"\\]|\\.)*"), ("(?:[^"\\]|\\.)*")\)`)
	for _, f := range mustRenderAppSpecFiles(t, bp) {
		for _, m := range define.FindAllStringSubmatch(f.Content, -1) {
			key, _ := strconv.Unquote(m[1])
			text, _ := strconv.Unquote(m[2])
			if prev, dup := english[key]; dup && prev != text {
				t.Errorf("%s: key %s says %q and %q", f.Name, key, prev, text)
			}
			english[key] = text
		}
	}
	if english["shop.screens.home.welcome"] != "Welcome" {
		t.Errorf("home key moved: %v", english)
	}
}

func TestPhraseSlugCollisionNumbered(t *testing.T) {
	t.Parallel()
	p := appSpecScreenPhrases("Shop", "home", "home")
	a, b := p.Use("Sign in"), p.Use("Sign in!")
	if a == b || p.Decls[1].Key != "shop.screens.home.sign_in_2" || b != "homeScreenTextSignIn2" {
		t.Errorf("got %s / %s / %s", a, b, p.Decls[1].Key)
	}
}

func loadE2EAppSpec(t *testing.T, yml string) appspec.AppSpec {
	t.Helper()
	return mustLoadAppSpec(t, yml)
}

func fileNames(files []GeneratedFile) []string {
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = f.Name
	}
	return names
}

func sectionAround(src, needle string) string {
	var out []string
	for _, line := range strings.Split(src, "\n") {
		if strings.Contains(line, needle) {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		return "(no line mentions " + needle + ")"
	}
	return strings.Join(out, "\n")
}

func loadSpecYAML(t *testing.T, yml string) appspec.AppSpec {
	t.Helper()
	return mustLoadAppSpec(t, yml)
}

func renderSpecYAML(t *testing.T, yml string) []GeneratedFile {
	t.Helper()
	return mustRenderAppSpecFiles(t, mustLoadAppSpec(t, yml))
}

const wiringSpec = `app:
  name: Wiring
  module: example.com/wiring
  db:
    driver: sqlite
    url: file:wiring.db
  auth:
    enabled: true
    dev_mode: true
  admin:
    enabled: true
    seed_email: admin@example.com
    seed_password: correct-horse-battery
  theme:
    primary: "#2563eb"
    font_body: Inter
entities:
  - name: posts
    owner_field: user_id
    access:
      read: posts:read
      create: posts:write
    states:
      field: status
      initial: [draft]
      transitions:
        - key: publish
          from: [draft]
          to: published
    fields:
      - name: title
        type: string
        required: true
      - name: status
        type: enum
        values: [draft, published]
      - name: user_id
        type: string
screens:
  - name: home
    route: /
    body:
      - kind: card
        props:
          heading: Welcome
      - kind: section
        props:
          heading: Recent
        children:
          - kind: card
            props:
              heading: Inside
  - name: login
    route: /login
    body:
      - kind: login_form
nav:
  - label: Home
    href: /
    icon: home
  - label: Back office
    href: /admin
    items:
      - label: Staff
        href: /admin/staff
        role: admin
seed:
  - entity: posts
    rows:
      - title: Hello
        status: published
`

func TestGeneratedAppWiresRolesAndAccess(t *testing.T) {
	t.Parallel()
	notesFirst := strings.Replace(wiringSpec, "entities:\n  - name: posts\n", "entities:\n  - name: notes\n    fields:\n      - name: body\n        type: string\n  - name: posts\n", 1)
	if notesFirst == wiringSpec {
		t.Fatal("wiringSpec no longer lists posts first")
	}
	for _, spec := range []string{wiringSpec, notesFirst} {
		assertContains(t, fileContent(renderSpecYAML(t, spec), "app.go"),
			"ui.SetRolesExtractor(access.RequestUserRoles)",
			"rolePolicy = access.NewRolePolicy()",
			"fwApp.Use(access.Middleware(rolePolicy, access.RequestUserRoles))",
		)
	}
}

func TestGeneratedSidebarResolvesPerRequest(t *testing.T) {
	t.Parallel()
	assertContains(t, fileContent(renderSpecYAML(t, wiringSpec), "app.go"),
		"component.SafeRenderCtx(ctx, ui.Sidebar(sidebarConfig(ctx)))",
		"ui.MountSidebarFunc(routerMounter{fwApp.Router()}, sidebarConfig)",
	)
}

func TestNavIconGoesThroughTheIconRegistry(t *testing.T) {
	t.Parallel()
	bp := loadSpecYAML(t, wiringSpec)
	bp.Nav = append(bp.Nav, appspec.AppSpecNavItem{Label: "Bad", Href: "/bad", Icon: "<b>x</b>"})
	appGo := fileContent(mustRenderAppSpecFiles(t, bp), "app.go")
	assertContains(t, appGo, `Icon: ui.Icon("home", ui.IconConfig{})`)
	assertNotContains(t, appGo, "<b>")
}

func TestAdminSeamShipsWithTheBackOffice(t *testing.T) {
	t.Parallel()
	files := filesByName(renderSpecYAML(t, wiringSpec))
	assertFileContains(t, files, "admin_register.go", "var adminBatteryConfigurators []func(*admin.Config)")
	assertFileContains(t, files, "main.go", "applyAdminBatteryConfigurators(&adminCfg)")
}

func TestSeedRunsAfterTheAdminUnderTheStateOverride(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, wiringSpec), "main.go")
	register, seed := strings.Index(main, "RegisterGenerated(fwApp, site, db)"), strings.Index(main, "fwApp.WithSeed(")
	if register < 0 || seed < 0 || seed < register {
		t.Fatalf("seed registered before RegisterGenerated (%d < %d)", seed, register)
	}
	assertContains(t, main, `ctx = framework.WithStateOverride(ctx, "seed")`, "return seedCreateError(s.Entity, i+1, err)", "fwApp.WithAuditLog(framework.AuditConfig{})")
}

func TestAdminTurnsOnTheAuditLog(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(wiringSpec, "seed:\n  - entity: posts\n    rows:\n      - title: Hello\n        status: published\n", "", 1)
	assertContains(t, fileContent(renderSpecYAML(t, spec), "main.go"), "fwApp.WithAuditLog(framework.AuditConfig{})")
}

func TestMissingWebfontWarnsAtBoot(t *testing.T) {
	t.Parallel()
	assertContains(t, fileContent(renderSpecYAML(t, wiringSpec), "main.go"), "webfont %s is missing", "inter.woff2")
}

func TestCardHeadingLevelFollowsItsAncestors(t *testing.T) {
	t.Parallel()
	assertContains(t, fileContent(renderSpecYAML(t, wiringSpec), "screen_home.go"),
		`ui.Card(ui.CardConfig{Heading: homeScreenTextWelcome.Text(ctx), Description: "", HeadingLevel: 2})`,
		`ui.Card(ui.CardConfig{Heading: homeScreenTextInside.Text(ctx), Description: ""})`,
	)
}

func TestSelfReferencingSecretIsAPlaceholder(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(wiringSpec, "    dev_mode: true\n", "    dev_mode: true\n    jwt_secret: ${JWT_SECRET}\n", 1)
	env := fileContent(renderSpecYAML(t, spec), ".env")
	assertNotContains(t, env, "JWT_SECRET=${JWT_SECRET}")
	assertContains(t, env, "# JWT_SECRET=")
}

func TestOwnerScopedSeedRunsAsTheAdmin(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, wiringSpec), "main.go")
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", main, 0)
	mustNoErr(t, err)
	src := func(n ast.Node) string {
		var b strings.Builder
		mustNoErr(t, printer.Fprint(&b, fset, n))
		return b.String()
	}
	var found bool
	ast.Inspect(f, func(n ast.Node) bool {
		ifs, ok := n.(*ast.IfStmt)
		if !ok || ifs.Init == nil || src(ifs.Init) != `u, _, err := auth.NewEntityUserStore(db, "auth_users").FindByEmail(ctx, "admin@example.com")` {
			return true
		}
		found = true
		if got := src(ifs.Cond); got != "err == nil && u != nil" {
			t.Errorf("admin lookup guard = %q", got)
		}
		if len(ifs.Body.List) != 1 || src(ifs.Body.List[0]) != "ctx = handler.SetUser(ctx, u)" || ifs.Else != nil {
			t.Errorf("admin lookup body wrong:\n%s", src(ifs))
		}
		return false
	})
	if !found {
		t.Errorf("owner-scoped seed does not look up admin by seed email")
	}
}

func TestGeneratedCatchAllMountMatchesRouter(t *testing.T) {
	t.Parallel()
	screen := appspec.AppSpecScreen{Name: "docs", Route: "/docs/{path...}"}
	router := app.NewRouter()
	mounted := &app.Screen{Path: screen.Route, Component: screenRouteProbe{}}
	router.Screen(mounted, nil)
	assertContains(t, AppSpecScreenMountStmt(screen, appspec.AppSpec{}), strconv.Quote(mounted.Path))
}

func TestAddEquivalentScreenRoutesRefused(t *testing.T) {
	for _, tc := range []struct{ name, existing, fragment, collision string }{
		{"authored", "/docs/:old", "screens:\n  - name: newdocs\n    route: /docs/{slug}\n    title: Docs\n", "newdocs"},
		{"incoming synthesized", "/docs/:old/create", "screens:\n  - name: posts\n    route: /docs/{slug}\n    title: Posts\n    body:\n      - kind: entity_list\n        entity: posts\n        fields: [title]\n        create: true\n", "posts_create"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, spec := clitest.AddSetup(t, addTestAppSpec("example.com/addtest")+"screens:\n  - name: existing\n    route: "+tc.existing+"\n    title: Existing\n")
			clitest.CovT_capStdout(t, func() { GenerateFromAppSpec(GenerateOptions{Spec: spec}) })
			fragment := filepath.Join(dir, "fragment.yml")
			mustWriteFile(t, fragment, tc.fragment)
			out, _ := expectExit(t, 1, func() { GenerateFromAppSpec(GenerateOptions{Spec: fragment, add: true, json: true}) })
			assertContains(t, out, tc.collision, "collides with a route already mounted")
		})
	}
}

func TestNavHrefRequiresGET(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:       appspec.AppSpecApp{Auth: appspec.AppSpecAuth{Enabled: true, BasePath: "/session"}},
		Entities:  []framework.EntityDeclaration{{Name: "posts"}},
		Endpoints: []settings.Endpoint{{Entity: "posts", Path: "custom/submit", Method: "POST"}, {Entity: "posts", Path: "custom/read", Method: "GET"}},
		Nav:       []appspec.AppSpecNavItem{{Href: "/session/logout"}, {Href: "/session/me"}, {Href: "/posts/custom/submit"}, {Href: "/posts/custom/read"}, {Href: "/login"}},
	}
	got := LintNavHrefs(bp, "")
	if len(got) != 2 || got[0].Href != "/session/logout" || got[1].Href != "/posts/custom/submit" {
		t.Errorf("findings = %+v", got)
	}
}

func TestPostFormFollowsMountedScreenPatterns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route, action string
		want                bool
	}{
		{"catch-all", "/docs/{rest...}", "/docs/install/linux", true},
		{"typed match", "/orders/{id:int}", "/orders/42?x=1", true},
		{"typed miss", "/orders/{id:int}", "/orders/abc", false},
		{"escaped segment", "/orders/{id}", "/orders/a%2Fb", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bp := appspec.AppSpec{Screens: []appspec.AppSpecScreen{
				{Name: "sender", Route: "/send", Body: []appspec.AppSpecBlock{{Kind: "custom_form", Props: map[string]any{"action": tc.action}}}},
				{Name: "target", Route: tc.route},
			}}
			if (len(LintPostFormsOnScreens(bp)) != 0) != tc.want {
				t.Errorf("want warning %t", tc.want)
			}
		})
	}
	t.Run("composite key mount", func(t *testing.T) {
		bp := appspec.AppSpec{
			Entities: []framework.EntityDeclaration{{Name: "orders", PrimaryKey: []string{"store", "number"}}},
			Screens: []appspec.AppSpecScreen{
				{Name: "sender", Route: "/send", Body: []appspec.AppSpecBlock{{Kind: "custom_form", Props: map[string]any{"action": "/orders/shop/42"}}}},
				{Name: "target", Route: "/orders/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "orders"}}},
			},
		}
		if got := LintPostFormsOnScreens(bp); len(got) != 1 || got[0].Route != "/orders/{id}" {
			t.Errorf("composite findings = %+v", got)
		}
	})
}

func TestCreateFormsOwnMountActionsAndControlIDs(t *testing.T) {
	t.Parallel()
	form := appspec.AppSpecBlock{Kind: "entity_form", Entity: "posts"}
	screen := appspec.AppSpecScreen{Name: "forms", Body: []appspec.AppSpecBlock{form, {Kind: "stack", Children: []appspec.AppSpecBlock{form}}}}
	entities := map[string]framework.EntityDeclaration{
		"posts":      {Name: "posts", Fields: []framework.FieldDeclaration{{Name: "category_id", Type: "relation", To: "categories"}}},
		"categories": {Name: "categories"},
	}
	actions := screenActions(screen, entities, "/api")
	if len(actions) != 2 || actions[0].Name == actions[1].Name {
		t.Fatalf("actions = %+v", actions)
	}
	idPattern := regexp.MustCompile(`ID: "([^"]+)"`)
	ids := map[string]bool{}
	for i, path := range [][]int{{0}, {1, 0}} {
		src := appSpecEntityFormExpr(appspec.AppSpec{}, screen, form, path, entities, "/api")
		match := idPattern.FindStringSubmatch(src)
		if len(match) != 2 || ids[match[1]] {
			t.Errorf("form %v bad/dup ID: %v", path, match)
		} else {
			ids[match[1]] = true
		}
		assertContains(t, src, `"data-action-mount": "`+actions[i].Name+`"`)
		assertContains(t, actions[i].ClientJS, `[data-action-mount="`+actions[i].Name+`"]`)
	}
}

func TestMarkdownH1LowersFollowingListHeading(t *testing.T) {
	t.Parallel()
	list := appspec.AppSpecBlock{Kind: "entity_list", Entity: "posts", Text: "Posts"}
	screen := appspec.AppSpecScreen{Name: "home", Body: []appspec.AppSpecBlock{{Kind: "stack", Children: []appspec.AppSpecBlock{{Type: "markdown", Text: "# Overview"}}}, list}}
	if !AppSpecScreenDrawsH1(screen.Body[:1]) {
		t.Fatal("Markdown must suppress fallback H1")
	}
	if h1, done := appSpecH1Before(screen.Body, list.Entity); !h1 || !done {
		t.Errorf("Markdown H1 before list = %t, done = %t", h1, done)
	}
}

func TestScaffoldCSSUsesOwnedSheets(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Styles", Module: "example.com/styles", StaticDir: "static"}, Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home"}}}
	files := filesByName(mustRenderAppSpecFiles(t, bp))
	assertFileContains(t, files, "main.go", "WithCustomCSS(fontFaceCSS)", ".style.css")
	assertFileNotContains(t, files, "main.go", "appBaseCSS", "ReadCustomCSSFile")
	assertFileNotContains(t, files, "app.go", "appBaseCSS", "ReadCustomCSSFile")
}

func TestHelperRedeclaringGeneratedFails(t *testing.T) {
	t.Parallel()
	bp := hookBp(validHook)
	bp.Helpers = []appspec.AppSpecNamedStub{{Name: "register_generated"}}
	_, err := RenderAppSpecFiles(bp)
	assertErrContains(t, err, "redeclaring RegisterGenerated", "RegisterGenerated", "stubs.go", "app.go")
}

func TestHookShadowingImportFails(t *testing.T) {
	t.Parallel()
	h := validHook
	h.Handler = "http"
	bp := hookBp(h)
	bp.Middleware = []appspec.AppSpecNamedStub{{Name: "audit"}}
	_, err := RenderAppSpecFiles(bp)
	assertErrContains(t, err, "hook shadowing import", "imports as a package name")
}

func TestDistinctStubNamesRender(t *testing.T) {
	t.Parallel()
	bp := hookBp(validHook)
	bp.Helpers = []appspec.AppSpecNamedStub{{Name: "format_price"}}
	bp.Middleware = []appspec.AppSpecNamedStub{{Name: "audit"}}
	if _, err := RenderAppSpecFiles(bp); err != nil {
		t.Fatalf("distinct stub names must render: %v", err)
	}
}

func TestEndpointHandlerClashNamesTheEndpoint(t *testing.T) {
	t.Parallel()
	bp := loadSpecYAML(t, "app:\n  name: Clash\n  module: example.com/clash\n  db:\n    driver: sqlite\n    url: file:clash.db\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\nendpoints:\n  - name: feature\n    entity: posts\n    method: POST\n    path: \"{id}/feature\"\n    handler: entities/posts_endpoints.go#Posts\n")
	_, err := RenderAppSpecFiles(bp)
	assertErrContains(t, err, "endpoint handler clash", "PostsInput", "entities/posts_endpoints.go", "entities/posts.go", "endpoint handler")
}

func TestLoginFormNextIsARelativePath(t *testing.T) {
	t.Parallel()
	assertContains(t, fileContent(renderSpecYAML(t, wiringSpec), "screen_login.go"), `handler.SafeRelativePathOr(app.QueryFromContext(ctx).Get("next"), "/")`)
}

func TestSeedExpansionLeavesSpareCapacityAlone(t *testing.T) {
	t.Parallel()
	rows := make([]map[string]any, 1, 8)
	rows[0] = map[string]any{"title": "authored"}
	bp := appspec.AppSpec{
		Entities: []framework.EntityDeclaration{{Name: "posts", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}}}},
		Seed:     []appspec.AppSpecSeedEntity{{Entity: "posts", Rows: rows, Count: 3}},
	}
	if got := ExpandAppSpecSeed(bp).Seed[0].Rows; len(got) != 4 {
		t.Fatalf("expanded %d rows, want 4", len(got))
	}
	if spare := rows[:4]; spare[1] != nil || spare[3] != nil {
		t.Errorf("expansion wrote into caller's array: %v", spare)
	}
}

func TestCodeRenderFetchesNoFont(t *testing.T) {
	calls := 0
	stubFontFetcher(t, func(string) ([]byte, error) { calls++; return []byte("woff2"), nil })
	bp := loadSpecYAML(t, wiringSpec)
	if _, err := RenderAppSpecCode(bp); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Errorf("RenderAppSpecCode fetched %d font(s)", calls)
	}
	mustRenderAppSpecFiles(t, bp)
	if calls == 0 {
		t.Error("RenderAppSpecFiles fetched no font")
	}
}

func parsedFiles(t *testing.T, srcs map[string]string) []parsedGoFile {
	t.Helper()
	var out []parsedGoFile
	for name, src := range srcs {
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		mustNoErr(t, err)
		out = append(out, parsedGoFile{name: name, file: f})
	}
	return out
}

func TestExternalTestPackageIsCheckedApart(t *testing.T) {
	t.Parallel()
	if err := assertAppSpecDeclsUnique(parsedFiles(t, map[string]string{
		"app.go": "package main\n\nfunc helper() {}\n", "app_test.go": "package main_test\n\nfunc helper() {}\n",
	})); err != nil {
		t.Errorf("main and main_test checked as one: %v", err)
	}
}

func TestMajorVersionImportBindsTheModuleName(t *testing.T) {
	t.Parallel()
	if err := assertAppSpecDeclsUnique(parsedFiles(t, map[string]string{
		"a.go": "package main\n\nimport \"example.com/widget/v2\"\n\nvar _ = widget.X\n", "b.go": "package main\n\nfunc widget() {}\n",
	})); err == nil {
		t.Error("func named like /v2 import passed")
	}
	if err := assertAppSpecDeclsUnique(parsedFiles(t, map[string]string{
		"a.go": "package main\n\nimport \"example.com/widget/v2\"\n\nvar _ = widget.X\n", "b.go": "package main\n\nfunc v2() {}\n",
	})); err != nil {
		t.Errorf("func named v2 rejected: %v", err)
	}
}

func TestStateSeedTurnsOnTheAuditLog(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(wiringSpec, "  admin:\n    enabled: true\n    seed_email: admin@example.com\n    seed_password: correct-horse-battery\n", "", 1)
	spec = strings.Replace(spec, "    owner_field: user_id\n", "", 1)
	main := fileContent(renderSpecYAML(t, spec), "main.go")
	assertNotContains(t, main, "admin.Config")
	assertContains(t, main, "fwApp.WithAuditLog(framework.AuditConfig{})")
}

func TestDatabaseURLReferenceIsNoFallback(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, strings.Replace(wiringSpec, "    url: file:wiring.db\n", "    url: ${DATABASE_URL}\n", 1)), "main.go")
	assertContains(t, main, `getEnv("DATABASE_URL", "")`)
	assertNotContains(t, main, `"${DATABASE_URL}"`)
}

func TestNoFallbackDSNRefusesAnEmptyDatabaseURL(t *testing.T) {
	t.Parallel()
	const refusal = "\tif dsn == \"\" {\n\t\treturn nil, fmt.Errorf(\"DATABASE_URL is not set"
	for _, tc := range []struct {
		driver, url string
		refuses     bool
	}{
		{"postgres", "postgres://app:fixturecredential@db:5432/app", true},
		{"postgres", "${DATABASE_URL}", true},
		{"sqlite", "file:plain.db", false},
	} {
		main := RenderAppSpecMain(appspec.AppSpec{App: appspec.AppSpecApp{Name: "store", Module: "local/store", DBDriver: tc.driver, DBURL: tc.url}})
		openDB := main[strings.Index(main, "func openDB"):]
		at, resolve := strings.Index(openDB, refusal), strings.Index(openDB, "runtimeIsolation.Database(")
		if (at >= 0 && at < resolve) != tc.refuses {
			t.Errorf("DSN %q: refuses=%v, want %v", tc.url, at >= 0 && at < resolve, tc.refuses)
		}
	}
}

func TestDevBaseURLIsAConstant(t *testing.T) {
	t.Parallel()
	assertContains(t, fileContent(renderSpecYAML(t, wiringSpec), "main.go"), `getEnv("APP_BASE_URL", devBaseURL)`, "const devBaseURL = ")
	declared := fileContent(renderSpecYAML(t, strings.Replace(wiringSpec, "  module: example.com/wiring\n", "  module: example.com/wiring\n  base_url: https://wiring.example\n", 1)), "main.go")
	assertContains(t, declared, `getEnv("APP_BASE_URL", "https://wiring.example")`)
	assertNotContains(t, declared, "devBaseURL")
}

func TestPackageRefIsASelectorOnTheBareName(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{"html.Div(html.DivConfig{})": true, "x.html.Div": false, "html.div": false, `"html.Div"`: false} {
		if got := emitsPkgRef(code, "html"); got != want {
			t.Errorf("emitsPkgRef(%q) = %v, want %v", code, got, want)
		}
	}
}

func TestScreenWithActionsWrapsItsStack(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Acts", Module: "example.com/acts", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{
			{Name: "authors", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
			{Name: "books", Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "author_id", Type: "relation", To: "authors"}}},
		},
		Screens: []appspec.AppSpecScreen{{Name: "write", Route: "/write", Body: []appspec.AppSpecBlock{{Kind: "entity_form", Entity: "books"}}}},
	}
	assertContains(t, fileContent(mustRenderAppSpecFiles(t, bp), "screen_write.go"), `return html.Div(html.DivConfig{ExtraAttrs: html.Attrs{"data-component": s.ComponentID()}}, `+AppSpecScreenStackOpen)
}

func TestAppSpecNeverInlinesSecrets(t *testing.T) {
	files := mustRenderAppSpecFiles(t, mustLoadAppSpec(t, `
app:
  name: Secrets
  module: example.com/secrets
  db:
    driver: postgres
    url: postgres://app:sup3rsecretpw@db:5432/app
  auth:
    enabled: true
    dev_mode: false
    jwt_secret: topsecret-jwt-key
  admin:
    enabled: true
    login_path: /login
    seed_email: admin@example.com
    seed_password: hunter2-admin
entities:
  - name: posts
    fields:
      - name: title
        type: string
screens:
  - name: dashboard
    route: /dashboard
    access:
      auth: true
    body:
      - kind: entity_list
        entity: posts
        fields: [title]
`))
	byName := filesByName(files)
	if _, ok := byName["e2e_test.go"]; !ok {
		t.Fatal("expected e2e_test.go")
	}
	secrets := []string{"sup3rsecretpw", "topsecret-jwt-key", "hunter2-admin"}
	for _, f := range files {
		if strings.HasSuffix(f.Name, ".go") {
			assertNotContains(t, f.Content, secrets...)
		}
	}
	assertFileContains(t, byName, ".env", secrets...)
	assertFileContains(t, byName, ".gitignore", ".env")
	lines := strings.Split(byName[".gitignore"], "\n")
	for _, line := range []string{"bin/", "*.db", "*.db-shm", "*.db-wal"} {
		if !slices.Contains(lines, line) {
			t.Errorf(".gitignore missing %s", line)
		}
	}
	assertFileContains(t, byName, "app.go", `os.Getenv("JWT_SECRET")`, `os.Getenv("ADMIN_SEED_PASSWORD")`)
	assertFileContains(t, byName, "main.go", `getEnv("DATABASE_URL"`, "dotenv.LoadAndApply")
}

func TestAppSpecNoEnvWithoutSecrets(t *testing.T) {
	t.Parallel()
	byName := mustRenderSpec(t, "app:\n  name: Plain\n  module: example.com/plain\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	if env := byName[".env"]; env != "" {
		t.Fatalf("secret-free spec emitted .env:\n%s", env)
	}
}

func TestDSNRedactionFailsClosed(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ dsn, redacted string }{
		"unparseable url":    {"postgres://app:pa%zzword@db:5432/app", "postgres://app@db:5432/app"},
		"quoted kv password": {"host=db user=app password='se cret' dbname=x", "host=db user=app dbname=x"}, // not-a-secret: made-up DSN for the redaction test
		"plain kv password":  {"host=db password=pw dbname=x", "host=db dbname=x"},
	} {
		if !dsnredact.HasSecret(c.dsn) {
			t.Errorf("%s: HasSecret false", name)
		}
		if got := redactDSN(c.dsn); got != c.redacted {
			t.Errorf("%s: redactDSN = %q, want %q", name, got, c.redacted)
		}
	}
}

func TestAppSpecMainEmitsStrictDefaults(t *testing.T) {
	t.Parallel()
	assertContains(t, RenderAppSpecMain(appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}}),
		`uihost.WithStrict()`, `AppConfig{Name: appName, APIPrefix: apiPrefix, BaseURL: os.Getenv("APP_BASE_URL")}`, `uihost.WithSitemap(uihost.SitemapConfig{BaseURL: appBaseURL()`, `uihost.WithDescription(`, `func appBaseURL() string`, `APP_BASE_URL`)
}

func TestAppSpecSiteDescriptionPrefersAppSpecValue(t *testing.T) {
	t.Parallel()
	assertContains(t, RenderAppSpecMain(appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Description: "Freight quotes in seconds."}}),
		`uihost.WithDescription("Freight quotes in seconds.")`)
}

func TestAppSpecSiteDescriptionDerivesFromEntities(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}, Entities: []framework.EntityDeclaration{{Name: "product"}, {Name: "order"}}}
	assertContains(t, RenderAppSpecMain(bp), `uihost.WithDescription("Demo: manage products and orders.")`)
}

func TestAppSpecSitemapAndRobotsExcludeAdmin(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Admin: appspec.AppSpecAdmin{Enabled: true}}}
	assertContains(t, RenderAppSpecMain(bp), `ExcludePaths: []string{"/admin"}`, `Disallow: []string{"/__gofastr/", "/admin"}`)
}

func TestAppSpecScreenWithoutDescriptionOptsOutViaScreenSEO(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}, Screens: []appspec.AppSpecScreen{{Name: "about", Route: "/about", Title: "About"}}}
	got := RenderAppSpecScreens(bp)
	assertContains(t, got, `func (s *AboutScreen) ScreenSEO(ctx context.Context) uihost.SEO { return uihost.SEO{} }`, `"github.com/DonaldMurillo/gofastr/framework/uihost"`)
	assertNotContains(t, got, `func (s *AboutScreen) ScreenDescription()`)
}

func TestAppSpecUntitledScreenFallsBackToName(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}, Screens: []appspec.AppSpecScreen{{Name: "about", Route: "/about"}}}
	assertNotContains(t, RenderAppSpecScreens(bp), `ScreenTitle(ctx context.Context) string { return "" }`)
}

func TestAppSpecEmitsAxeTest(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"}, Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home"}}}
	assertContains(t, renderAppSpecAxeTest(bp), `func TestAxeEveryScreen(`, `framework/testkit/axetest`, `/sitemap.xml`, `allow-skip`, `axetest.Schemes`, `redirected to`, `var axeExtraPages []string`)
}

func TestAppSpecAxeTestScansGatedWithSeparateAuthedBrowser(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Auth: appspec.AppSpecAuth{Enabled: true}, Admin: appspec.AppSpecAdmin{Enabled: true, SeedEmail: "a@x.io", SeedPassword: "pw123456"}}, // not-a-secret: synthetic test fixture
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home"}, {Name: "board", Route: "/board", Title: "Board", Access: appspec.AppSpecAccess{Auth: true}}},
	}
	assertContains(t, renderAppSpecAxeTest(bp), `"/board"`, `authed := axetest.NewBrowser`, `func axeLogin(`, "gated[page]")
}

func TestAppSpecAxeTestFailsLoudlyOnGatedWithoutCreds(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Auth: appspec.AppSpecAuth{Enabled: true}},
		Screens: []appspec.AppSpecScreen{{Name: "home", Route: "/", Title: "Home"}, {Name: "board", Route: "/board", Title: "Board", Access: appspec.AppSpecAccess{Auth: true}}},
	}
	got := renderAppSpecAxeTest(bp)
	assertContains(t, got, `cannot be scanned: no seeded admin`)
	assertNotContains(t, got, "func axeLogin(")
}

func TestAppSpecMainTrimsAdminPathTrailingSlash(t *testing.T) {
	t.Parallel()
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo", Admin: appspec.AppSpecAdmin{Enabled: true, Path: "/admin/"}}}
	assertContains(t, RenderAppSpecMain(bp), `ExcludePaths: []string{"/admin"}`, `Disallow: []string{"/__gofastr/", "/admin"}`)
}

func TestAppSpecGitignoreCoversManifestDir(t *testing.T) {
	t.Parallel()
	assertContains(t, appSpecGitignore, ".gofastr/")
}

func checkStubsImportsUsed(t *testing.T, bp appspec.AppSpec) {
	t.Helper()
	src := RenderAppSpecStubs(bp)
	f, err := parser.ParseFile(token.NewFileSet(), "stubs.go", src, 0)
	mustNoErr(t, err, "stubs.go parse")
	used := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
		return true
	})
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if !used[path.Base(p)] {
			t.Errorf("stubs.go imports unused %s", p)
		}
	}
}

func TestStubsImportOnlyWhatTheEmittedStubsUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		bp   appspec.AppSpec
	}{
		{"only a skipped hook", appspec.AppSpec{Hooks: []appspec.AppSpecHook{{ID: "bad", Entity: "posts", When: "before_create", Handler: "os.Exit"}}}},
		{"only a skipped middleware", appspec.AppSpec{Middleware: []appspec.AppSpecNamedStub{{Name: "2bad"}}}},
		{"only a skipped plugin", appspec.AppSpec{Plugins: []appspec.AppSpecNamedStub{{Name: "9bad"}}}},
		{"a skipped and a kept stub of each kind", appspec.AppSpec{
			Hooks:      []appspec.AppSpecHook{{ID: "bad", Handler: "os.Exit"}, {ID: "good", Handler: "auditPost"}},
			Middleware: []appspec.AppSpecNamedStub{{Name: "2bad"}, {Name: "audit"}},
			Plugins:    []appspec.AppSpecNamedStub{{Name: "9bad"}, {Name: "metrics"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { checkStubsImportsUsed(t, tc.bp) })
	}
}

func TestAppSpec_NestedCRUDBlocksSynthesized(t *testing.T) {
	t.Parallel()
	section := func(children ...appspec.AppSpecBlock) []appspec.AppSpecBlock {
		return []appspec.AppSpecBlock{{Kind: "section", Props: map[string]any{"heading": "Rows"}, Children: []appspec.AppSpecBlock{{Kind: "card", Children: children}}}}
	}
	bp := appspec.AppSpec{
		App:      appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{{Name: "widgets", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string", Required: true}}}},
		Nav:      []appspec.AppSpecNavItem{{Label: "Widgets", Href: "/app/widgets"}},
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/app/widgets", Layout: "app", Body: section(appspec.AppSpecBlock{Kind: "entity_list", Entity: "widgets", Fields: []string{"name"}, Create: true})},
			{Name: "widget_detail", Route: "/app/widgets/{id}", Layout: "app", Body: section(appspec.AppSpecBlock{Kind: "entity_detail", Entity: "widgets"})},
		},
	}
	mustNoErr(t, appspec.ValidateAppSpec(bp), "validateAppSpec")
	crudFile := fileContent(mustRenderAppSpecFiles(t, bp), "screen_widgets_crud.go")
	assertContains(t, crudFile, `appUI.Create("widgets").Base("/app/widgets")`, `"/app/widgets/create"`, `record.Intercept = &app.Intercept{From: "/app/widgets", As: app.ScreenDrawer}`)
	if target, ok := appSpecE2EWritableTarget(bp); !ok || target.newRoute != "/app/widgets/create" || target.detailBase != "/app/widgets" {
		t.Fatalf("e2e target = %+v, %v", target, ok)
	}
}

func TestAppSpec_ExtensionSeamShipsAlways(t *testing.T) {
	t.Parallel()
	assertContains(t, appSpecExtensionsGo, `"github.com/DonaldMurillo/gofastr/framework/entityui"`, "var appExtensions = entityui.Extensions{}")
	assertNotContains(t, appSpecExtensionsGo, "appResources", "ui/resource")
	bp := appspec.AppSpec{App: appspec.AppSpecApp{Name: "Seam", Module: "example.com/seam"}}
	if fileContent(mustRenderAppSpecFiles(t, bp), "extensions.go") == "" {
		t.Fatal("extensions.go must ship even with no entities")
	}
}
