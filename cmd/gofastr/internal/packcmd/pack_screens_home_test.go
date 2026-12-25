package packcmd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func stubFontFetcher(t *testing.T, fn func(family string) ([]byte, error)) {
	t.Helper()
	prev := appgen.FontFetcher
	appgen.FontFetcher = fn
	t.Cleanup(func() { appgen.FontFetcher = prev })
}

const appHomeSpec = `app:
  name: Home
  module: example.com/home
  auth:
    enabled: true
screens:
  - name: home
    route: /
    title: Home
    body:
      - kind: heading
        text: Welcome
  - name: pricing
    route: /pricing
    layout: marketing
    title: Pricing
    body:
      - kind: heading
        text: Pricing
  - name: login
    route: /login
    layout: marketing
    title: Sign in
    body:
      - kind: login_form
  - name: signup
    route: /signup
    layout: marketing
    title: Create your account
    body:
      - kind: signup_form
  - name: dashboard
    route: /app
    layout: app
    title: Dashboard
    access:
      auth: true
    body:
      - kind: heading
        text: Dashboard
  - name: reports
    route: /reports
    layout: app
    title: Reports
    body:
      - kind: heading
        text: Reports
`

func TestPackKeepsTheAppHome(t *testing.T) {
	variants := map[string]string{
		"nav":          appHomeSpec + "nav:\n  - label: Dashboard\n    href: /app\n  - label: Reports\n    href: /reports\n",
		"no-nav":       appHomeSpec,
		"default-home": strings.ReplaceAll(strings.Replace(appHomeSpec, "route: /\n", "route: /welcome\n", 1), "    layout: app\n", "") + "nav:\n  - label: Dashboard\n    href: /app\n",
	}
	for name, yml := range variants {
		t.Run(name, func(t *testing.T) {
			spec := mustDecodeSpec(t, yml)
			packed := mustPackDir(t, materializeAppSpec(t, spec))
			assertRegenCodeEqual(t, spec, mustDecodeSpec(t, mustEncodeSpec(t, packed)))
		})
	}
}

func TestAppHomeSkipsSymlinkedAppGo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	const src = "package main\nfunc marketingHeader() {\n\tif u := handler.GetUser(ctx); u != nil {\n\t\t_ = ui.Link{Href: \"/linked\"}\n\t}\n}\n"
	mustWriteFile(t, filepath.Join(dir, "real.txt"), src)
	mustWriteFile(t, filepath.Join(dir, "app.go"), src)
	if got := packReadAppHome(dir); got != "/linked" {
		t.Fatalf("regular app.go: home = %q, want /linked", got)
	}
	if err := os.Remove(filepath.Join(dir, "app.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.txt", filepath.Join(dir, "app.go")); err != nil {
		t.Fatal(err)
	}
	if got := packReadAppHome(dir); got != "" {
		t.Fatalf("symlinked app.go parsed: home = %q", got)
	}
}

func TestPackRoundTripPerScreenFiles(t *testing.T) {
	crud := true
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "T", Module: "example.com/rt", DBDriver: "sqlite"},
		Entities: []framework.EntityDeclaration{{
			Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{},
			Name: "zebra", Exposure: &framework.ExposureDeclaration{CRUD: &crud},
			Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}},
		}},
		Screens: []appspec.AppSpecScreen{
			{Name: "zebra", Route: "/zebra", Title: "Zebras", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "zebra", Create: true}}},
			{Name: "alpha", Route: "/alpha", Title: "Alpha"},
			{Name: "zebra_detail", Route: "/zebra/{id}", Title: "Zebra", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "zebra"}}},
		},
	}
	got, err := packReadScreens(materializeAppSpec(t, bp))
	if err != nil {
		t.Fatalf("packReadScreens: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("packed %d screens, want 3: %+v", len(got), got)
	}
	gotNames := make([]string, len(got))
	for i, s := range got {
		gotNames[i] = s.Name
	}
	if want := []string{"zebra", "alpha", "zebra_detail"}; !reflect.DeepEqual(want, gotNames) {
		t.Fatalf("screen order not recovered: want %v, got %v", want, gotNames)
	}
}

func TestPackLegacyAggregatedScreens(t *testing.T) {
	dir := t.TempDir()
	mustWriteFile(t, filepath.Join(dir, "screens.go"), `package main
import (
	"context"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
)
type HomeScreen struct{}
func (s *HomeScreen) ScreenTitle(ctx context.Context) string { return "Home" }
func (s *HomeScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (s *HomeScreen) Render() render.HTML { return render.Tag("div", nil, nil) }
`)
	mustWriteFile(t, filepath.Join(dir, "app.go"), `package main
import "database/sql"
import (
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework"
)
func RegisterGenerated(fwApp *framework.App, site *app.App, db *sql.DB) {
	site.Register("/", &HomeScreen{}, nil)
}
`)
	got, err := packReadScreens(dir)
	if err != nil || len(got) != 1 || got[0].Name != "home" || got[0].Route != "/" {
		t.Fatalf("legacy fallback: got=%+v err=%v", got, err)
	}
}

func generatedFuncBody(src, name string) string {
	start := strings.Index(src, "func "+name+"(")
	if start < 0 {
		return ""
	}
	depth := 0
	for i := start; i < len(src); i++ {
		if src[i] == '{' {
			depth++
		} else if src[i] == '}' {
			depth--
			if depth == 0 {
				return src[start : i+1]
			}
		}
	}
	return ""
}

func registeredScreenRoutes(files []appgen.GeneratedFile) map[string]bool {
	registered := map[string]bool{}
	re1 := regexp.MustCompile(`\bsite\.Register\("([^"]+)"`)
	re2 := regexp.MustCompile(`\bsite\.RegisterScreen\(app\.NewScreen\("([^"]+)"`)
	for _, f := range files {
		for _, m := range re1.FindAllStringSubmatch(f.Content, -1) {
			registered[m[1]] = true
		}
		for _, m := range re2.FindAllStringSubmatch(f.Content, -1) {
			registered[m[1]] = true
		}
	}
	return registered
}

func collectMarketingHrefs(t *testing.T, appGo string) (map[string]string, []string) {
	t.Helper()
	hrefRe := regexp.MustCompile(`Href: "([^"]+)"`)
	bodies := map[string]string{}
	var hrefs []string
	for _, fn := range []string{"marketingHeader", "marketingFooter"} {
		body := generatedFuncBody(appGo, fn)
		found := hrefRe.FindAllStringSubmatch(body, -1)
		if body == "" || len(found) == 0 {
			t.Fatalf("app.go %s missing or emits no Href:\n%s", fn, body)
		}
		bodies[fn] = body
		for _, m := range found {
			hrefs = append(hrefs, m[1])
		}
	}
	return bodies, hrefs
}

func checkMarketingChromeLinks(t *testing.T, withAuth bool) {
	t.Helper()
	files := mustRenderAppSpecFiles(t, mustLoadSpecYAML(t, clitest.MarketingLinksFixtureYAML(withAuth)))
	registered := registeredScreenRoutes(files)
	for _, mustExist := range []string{"/", "/pricing"} {
		if !registered[mustExist] {
			t.Fatalf("fixture route %s not registered; registered=%v", mustExist, slices.Sorted(maps.Keys(registered)))
		}
	}
	appGo := inlinePhrases(fileByName(files, "app.go"))
	if appGo == "" {
		t.Fatal("generation produced no app.go")
	}
	bodies, hrefs := collectMarketingHrefs(t, appGo)
	for _, href := range hrefs {
		if !registered[href] {
			t.Errorf("marketing chrome links to %q, not registered (%v)", href, slices.Sorted(maps.Keys(registered)))
		}
	}
	for _, absent := range []string{"/about", "/terms", "/privacy"} {
		if slices.Contains(hrefs, absent) {
			t.Errorf("chrome still links %q though no screen registers it", absent)
		}
	}
	assertContains(t, bodies["marketingHeader"], `Href: "/pricing"`)
	assertContains(t, bodies["marketingFooter"], `Title: "Product"`)
	assertContains(t, bodies["marketingFooter"], `{Label: "Pricing", Href: "/pricing"}`)
}

func TestMarketingChromeLinksMatchRegisteredScreens(t *testing.T) {
	for _, tc := range []struct {
		name     string
		withAuth bool
	}{{"plain", false}, {"auth_header", true}} {
		t.Run(tc.name, func(t *testing.T) { checkMarketingChromeLinks(t, tc.withAuth) })
	}
}

func websitesAppSpec() appspec.AppSpec {
	return appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop", StaticDir: "static", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{
			{Name: "categories", Fields: []framework.FieldDeclaration{{Name: "name", Type: "string"}}},
			{Name: "items", Fields: []framework.FieldDeclaration{
				{Name: "name", Type: "string", Required: true},
				{Name: "status", Type: "enum", Values: []string{"draft", "published"}},
				{Name: "category_id", Type: "relation", To: "categories"},
				{Name: "price", Type: "decimal"},
			}},
		},
		Screens: []appspec.AppSpecScreen{
			{Name: "dashboard", Route: "/", Body: []appspec.AppSpecBlock{
				{Kind: "section", Props: map[string]any{"class": "wrap"}, Children: []appspec.AppSpecBlock{
					{Kind: "entity_list", Entity: "items", Fields: []string{"name", "status"}, Limit: 5},
				}},
				{Kind: "entity_form", Entity: "items", Mode: "create"},
			}},
			{Name: "item_detail", Route: "/items/{id}", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "items"}}},
		},
		Seed: []appspec.AppSpecSeedEntity{
			{Entity: "categories", Rows: []map[string]any{{"name": "Tools"}}},
			{Entity: "items", Rows: []map[string]any{{"name": "Hammer", "price": 9.99}}},
		},
	}
}

func TestAppSpec_APIPrefixAndSeedWiring(t *testing.T) {
	main := appgen.RenderAppSpecMain(websitesAppSpec())
	assertContains(t, main, "APIPrefix: apiPrefix", "fwApp.WithSeed(", "seedData()",
		"CountAll(ctx, framework.ListOptions{})", `uihost.WithStaticDir("static"), uihost.WithCustomCSS(fontFaceCSS)`)
	assertNotContains(t, main, "appBaseCSS", "ReadCustomCSSFile")
}

func TestAppSpec_AppConstsAndRoutes(t *testing.T) {
	bp := websitesAppSpec()
	app := appgen.RenderAppSpecApp(bp)
	assertContains(t, app, `apiPrefix = "api"`)
	assertContains(t, allScreenContent(mustRenderAppSpecFiles(t, bp)), `site.Register("/items/:id"`)
	assertNotContains(t, app, "appBaseCSS", ".gofastr-entity", ".gofastr-auth")
}

func TestAppSpec_ScreensAreKilnFree(t *testing.T) {
	screens := appgen.RenderAppSpecScreens(websitesAppSpec())
	assertNotContains(t, screens, "gofastr/kiln")
	if strings.Contains(screens, "noderender") && !strings.Contains(screens, "core-ui/noderender") {
		t.Error("screens use a non-first-party noderender")
	}
}

func TestAppSpec_NestedEntityListRenders(t *testing.T) {
	screens := appgen.RenderAppSpecScreens(websitesAppSpec())
	assertNotContains(t, screens, `Kind: "entity_list"`)
	assertContains(t, screens, `appUI.List("items")`)
}

func TestAppSpec_FormEnumAndRelationFields(t *testing.T) {
	screens := appgen.RenderAppSpecScreens(websitesAppSpec())
	assertContains(t, screens, `interactive.Post("/api/items")`, `Value: "draft"`, `Value: "published"`, `"data-rel-entity": "categories"`)
	assertNotContains(t, screens, `"data-cui-rpc": "/api/items"`)
}

func TestAppSpec_AppCRUDScreensSynthesized(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop", APIPrefix: "api"},
		Entities: []framework.EntityDeclaration{{Name: "widgets", Fields: []framework.FieldDeclaration{
			{Name: "name", Type: "string", Required: true},
			{Name: "status", Type: "enum", Values: []string{"draft", "live"}},
		}}},
		Nav: []appspec.AppSpecNavItem{{Label: "Widgets", Href: "/app/widgets"}},
		Screens: []appspec.AppSpecScreen{
			{Name: "widgets", Route: "/app/widgets", Layout: "app", Body: []appspec.AppSpecBlock{{Kind: "entity_list", Entity: "widgets", Fields: []string{"name", "status"}, Create: true}}},
			{Name: "widget_detail", Route: "/app/widgets/{id}", Layout: "app", Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "widgets"}}},
		},
	}
	files := mustRenderAppSpecFiles(t, bp)
	screens := allScreenContent(files)
	crudFile := fileByName(files, "screen_widgets_crud.go")
	if crudFile == "" {
		t.Fatalf("missing screen_widgets_crud.go; files=%v", sortedNames(files))
	}
	assertContains(t, screens, `appUI.Create("widgets").Base("/app/widgets")`, `appUI.Record("widgets", s.id).Delete().Duplicate()`, `appUI.List("widgets").Columns("name", "status")`, `"/app/widgets/create"`)
	assertNotContains(t, screens, `appUI.List("widgets").Columns("name", "status").NoCreate()`, "/edit")
	assertContains(t, crudFile, `record.Intercept = &app.Intercept{From: "/app/widgets", As: app.ScreenDrawer}`)
	appGo := fileByName(files, "app.go")
	assertNotContains(t, appGo, `appUI.List("widgets")`)
	assertContains(t, appGo, "var appUI *entityui.UI", "appUI = fwApp.EntityUI(withViewStubs(fwApp, appExtensions))")
	assertContains(t, fileByName(files, "extensions.go"), "var appExtensions = entityui.Extensions{}")
}

func TestAppSpec_LoginScreenAndAdminWiring(t *testing.T) {
	bp := websitesAppSpec()
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
	bp.App.Admin = appspec.AppSpecAdmin{
		Enabled: true, Path: "/admin", Role: "admin", LoginPath: "/login",
		SeedEmail: "admin@example.com", SeedPassword: "secret-123", // not-a-secret: test fixture
	}
	bp.Screens = append(bp.Screens, appspec.AppSpecScreen{
		Name: "login", Route: "/login",
		Body: []appspec.AppSpecBlock{{Kind: "login_form", Props: map[string]any{"action": "/auth/login", "next": "/admin"}}},
	})
	assertContains(t, appgen.RenderAppSpecScreens(bp), "ui.AuthCard(", `Action: "/auth/login"`, `Name: "email"`, `Name: "password"`)
	assertContains(t, appgen.RenderAppSpecMain(bp), "battery/admin", "admin.New(", "admin.Config{", "applyAdminBatteryConfigurators(&adminCfg)", `LoginPath: "/login"`, `AdminRole: "admin"`)
	assertContains(t, appgen.RenderAppSpecApp(bp), "fwApp.WithSeed(func(ctx context.Context) error", "auth.HashPassword(", `CreateUser(ctx, "admin@example.com"`, `[]string{"admin", "user"}`)
}

func TestAdminMainAuditsEntityWrites(t *testing.T) {
	for _, tc := range []struct {
		name   string
		states bool
	}{{"plain", false}, {"states and seed", true}} {
		t.Run(tc.name, func(t *testing.T) {
			bp := websitesAppSpec()
			bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
			bp.App.Admin = appspec.AppSpecAdmin{Enabled: true, Role: "admin", LoginPath: "/login"}
			if tc.states {
				bp.Entities[1].States = &framework.StatesConfig{
					Field: "status", Initial: []string{"draft"},
					Transitions: []framework.Transition{{Key: "publish", From: []string{"draft"}, To: "published"}},
				}
			}
			main := appgen.RenderAppSpecMain(bp)
			if n := strings.Count(main, "fwApp.WithAuditLog(framework.AuditConfig{})"); n != 1 {
				t.Fatalf("WithAuditLog count = %d, want 1:\n%s", n, main)
			}
			e, a, r := strings.Index(main, "entities.RegisterAll(fwApp)"), strings.Index(main, "fwApp.WithAuditLog("), strings.Index(main, "fwApp.RegisterBattery(admin.New(adminCfg))")
			if e < 0 || r < 0 || e > a || a > r {
				t.Fatalf("WithAuditLog ordering wrong:\n%s", main)
			}
			if strings.Count(main, `AuditTable: "audit_log"`) != 1 {
				t.Errorf("admin.Config must name AuditTable: audit_log once")
			}
		})
	}
}

func TestAppSpec_AdminSeedAfterMigrate(t *testing.T) {
	bp := websitesAppSpec()
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
	bp.App.Admin = appspec.AppSpecAdmin{
		Enabled: true, Role: "admin", LoginPath: "/login",
		SeedEmail: "admin@example.com", SeedPassword: "secret-123", // not-a-secret: test fixture
	}
	app := appgen.RenderAppSpecApp(bp)
	assertContains(t, app, "fwApp.WithSeed(func(ctx context.Context) error")
	assertNotContains(t, app, "FindByEmail(context.Background()")
}

func TestAppSpec_AdminAndRBACAdditiveSeam(t *testing.T) {
	bp := websitesAppSpec()
	bp.App.Auth = appspec.AppSpecAuth{Enabled: true, DevMode: true}
	bp.App.Admin = appspec.AppSpecAdmin{Enabled: true, Role: "admin", LoginPath: "/login"}
	bp.Entities[0].Exposure = &entity.ExposureDeclaration{Access: &entity.AccessDeclaration{Read: "items:read"}}
	app := appgen.RenderAppSpecApp(bp)
	assertContains(t, app, "var (", "\tauthMgr *auth.AuthManager", "\trolePolicy *access.RolePolicy", "authMgr = auth.New(authCfg)", "rolePolicy = access.NewRolePolicy()", "access.Middleware(rolePolicy,")
	assertNotContains(t, app, "authMgr := auth.New", "rbac := access.NewRolePolicy")
	seam := fileByName(mustRenderAppSpecFiles(t, bp), "admin_register.go")
	if seam == "" {
		t.Fatal("admin_register.go not emitted when admin.Enabled")
	}
	assertContains(t, seam, "var adminBatteryConfigurators []func(*admin.Config)", "func applyAdminBatteryConfigurators(cfg *admin.Config)", "// admin_rbac.go (your file, additive)")
}

func TestAppSpec_SeedOrderedAndDecimalCoerced(t *testing.T) {
	stubs := appgen.RenderAppSpecStubs(websitesAppSpec())
	assertContains(t, stubs, "[]seedEntity{")
	ci, ii := strings.Index(stubs, `Entity: "categories"`), strings.Index(stubs, `Entity: "items"`)
	if ci < 0 || ii < 0 || ci > ii {
		t.Errorf("seed order not preserved (categories=%d items=%d)", ci, ii)
	}
	assertContains(t, stubs, `"price": "9.99"`)
}

func TestAppSpec_DynamicScreenGetsSetParams(t *testing.T) {
	for _, tt := range []struct{ name, screen, route, heading, setParams string }{
		{"brace route", "article", "/articles/{slug}", "Article", "func (s *ArticleScreen) SetParams("},
		{"colon route", "post", "/posts/:slug", "Post", "func (s *PostScreen) SetParams("},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bp := websitesAppSpec()
			bp.Screens = append(bp.Screens, appspec.AppSpecScreen{
				Name: tt.screen, Route: tt.route,
				Body: []appspec.AppSpecBlock{{Kind: "heading", Props: map[string]any{"level": int64(1), "text": tt.heading}}},
			})
			screens := appgen.RenderAppSpecScreens(bp)
			assertContains(t, screens, tt.setParams)
			assertContains(t, screens, `p["slug"]`)
		})
	}
}

func TestAppSpec_NestedRouteReadsRecordParam(t *testing.T) {
	bp := websitesAppSpec()
	bp.Screens = append(bp.Screens, appspec.AppSpecScreen{
		Name: "item_detail", Route: "/categories/{category_id}/items/{id}",
		Body: []appspec.AppSpecBlock{{Kind: "entity_detail", Entity: "items"}},
	})
	assertContains(t, appgen.RenderAppSpecScreens(bp), `func (s *ItemDetailScreen) SetParams(p map[string]string) { s.id = p["id"] }`)
	bp2 := websitesAppSpec()
	bp2.Screens = append(bp2.Screens, appspec.AppSpecScreen{
		Name: "member_detail", Route: "/orgs/{org_slug}/members/{member_slug}",
		Body: []appspec.AppSpecBlock{{Kind: "heading", Props: map[string]any{"level": int64(1), "text": "Member"}}},
	})
	assertContains(t, appgen.RenderAppSpecScreens(bp2), `p["member_slug"]`)
}

func pwaTestAppSpec(t *testing.T, appExtras string) appspec.AppSpec {
	t.Helper()
	return mustLoadSpecYAML(t, "app:\n  name: Demo\n  module: example.com/demo\n"+appExtras+"\nscreens:\n  - name: home\n    route: /\n    title: Home\n")
}

func pwaRenderedMain(t *testing.T, bp appspec.AppSpec) (string, []appgen.GeneratedFile) {
	t.Helper()
	files := mustRenderAppSpecFiles(t, bp)
	mainGo := fileByName(files, "main.go")
	if mainGo == "" {
		t.Fatal("no main.go in rendered files")
	}
	return mainGo, files
}

const pwaBlockYAML = `  pwa:
    enabled: true
    short_name: Dm
    description: Demo tracker
    theme_color: "#112233"
    background_color: "#ffffff"
    display: minimal-ui
`

func TestAppSpecDecodesPWA(t *testing.T) {
	bp := pwaTestAppSpec(t, pwaBlockYAML+"  llm_md: true\n")
	p := bp.App.PWA
	if !p.Enabled || p.ShortName != "Dm" || p.Description != "Demo tracker" || p.ThemeColor != "#112233" || p.BackgroundColor != "#ffffff" || p.Display != "minimal-ui" {
		t.Fatalf("unexpected pwa decode: %#v", p)
	}
	if !bp.App.LLMMD {
		t.Errorf("llm_md should decode true")
	}
}

func TestAppSpecPWAEmitsWithPWA(t *testing.T) {
	mainGo, files := pwaRenderedMain(t, pwaTestAppSpec(t, pwaBlockYAML))
	for _, want := range []string{
		"uihost.WithPWA(uihost.PWAConfig{", "uihost.PWADisplayMinimalUI",
		`"/icons/icon-192.png"`, `"/icons/icon-512.png"`, `"/icons/icon-maskable.png"`,
		"uihost.PWAIconPurposeMaskable",
	} {
		assertContains(t, mainGo, want)
	}
	assertNotContains(t, mainGo, "WithPublicLLMMD")
	for _, name := range []string{"static/icons/icon-192.png", "static/icons/icon-512.png", "static/icons/icon-maskable.png"} {
		body := fileByName(files, name)
		if body == "" || !strings.HasPrefix(body, "\x89PNG\r\n\x1a\n") {
			t.Errorf("missing or non-PNG scaffolded icon %s", name)
		}
	}
}

func TestAppSpecPWACustomPrefixesDenied(t *testing.T) {
	mainGo, _ := pwaRenderedMain(t, pwaTestAppSpec(t, "  api_prefix: v1\n"+pwaBlockYAML+"  auth:\n    enabled: true\n    base_path: /account\n"))
	assertContains(t, mainGo, `DenyPaths: []string{"/v1", "/account"}`)
	plainMain, _ := pwaRenderedMain(t, pwaTestAppSpec(t, pwaBlockYAML))
	assertNotContains(t, plainMain, "DenyPaths")
}

func TestAppSpecLLMMDEmitsOption(t *testing.T) {
	mainGo, files := pwaRenderedMain(t, pwaTestAppSpec(t, "  llm_md: true\n"))
	assertContains(t, mainGo, "uihost.WithPublicLLMMD()")
	assertNotContains(t, mainGo, "WithPWA")
	for _, f := range files {
		if strings.Contains(f.Name, "icons/") {
			t.Errorf("llm_md alone must not scaffold icons: %s", f.Name)
		}
	}
}

func TestAppSpecPWALLMMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, extras      string
		wantPWA, wantLLMM bool
	}{
		{"neither", "", false, false},
		{"pwa-only", pwaBlockYAML, true, false},
		{"both", pwaBlockYAML + "  llm_md: true\n", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mainGo, _ := pwaRenderedMain(t, pwaTestAppSpec(t, tc.extras))
			if got := strings.Contains(mainGo, "uihost.WithPWA("); got != tc.wantPWA {
				t.Errorf("WithPWA = %v, want %v", got, tc.wantPWA)
			}
			if got := strings.Contains(mainGo, "uihost.WithPublicLLMMD()"); got != tc.wantLLMM {
				t.Errorf("WithPublicLLMMD = %v, want %v", got, tc.wantLLMM)
			}
		})
	}
}

func TestPackReadsPWAAndLLMMD(t *testing.T) {
	bp := pwaTestAppSpec(t, pwaBlockYAML+"  llm_md: true\n")
	got, err := packReadApp(materializeAppSpec(t, bp))
	if err != nil {
		t.Fatalf("packReadApp: %v", err)
	}
	if got.PWA != bp.App.PWA || !got.LLMMD {
		t.Errorf("pack pwa/llm_md mismatch: got=%+v want=%+v", got, bp.App)
	}
}

func TestAppToMapSerializesPWAAndLLMMD(t *testing.T) {
	m := appToMap(pwaTestAppSpec(t, pwaBlockYAML+"  llm_md: true\n").App)
	pwa, ok := m["pwa"].(map[string]any)
	if !ok || pwa["display"] != "minimal-ui" || pwa["theme_color"] != "#112233" || m["llm_md"] != true {
		t.Fatalf("appToMap pwa/llm_md = %#v", m)
	}
	pm := appToMap(pwaTestAppSpec(t, "").App)
	if _, has := pm["pwa"]; has {
		t.Errorf("no pwa key expected when disabled")
	}
	if _, has := pm["llm_md"]; has {
		t.Errorf("no llm_md key expected when disabled")
	}
}

func TestAppSpecLocalePrefixesOption(t *testing.T) {
	mainGo, _ := pwaRenderedMain(t, pwaTestAppSpec(t, "  locale_prefixes: true\n"))
	assertContains(t, mainGo, "framework.WithLocalePrefixes(),")
	plain, _ := pwaRenderedMain(t, pwaTestAppSpec(t, ""))
	assertNotContains(t, plain, "WithLocalePrefixes")
}

func TestLocalesReadmeFollowsPrefixes(t *testing.T) {
	readme := func(extra string) string {
		_, files := pwaRenderedMain(t, pwaTestAppSpec(t, extra))
		body := fileByName(files, "locales/README.md")
		if body == "" {
			t.Fatal("no locales/README.md")
		}
		return body
	}
	got := readme("  locale_prefixes: true\n")
	assertContains(t, got, "`/es/` serves es.json")
	assertNotContains(t, got, "Accept-Language")
	plain := readme("")
	assertContains(t, plain, "Accept-Language picks the locale")
	assertNotContains(t, plain, "{{pick}}")
}

func collectPhraseEnglish(file *ast.File) map[string]string {
	english := map[string]string{}
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			if len(vs.Values) != 1 {
				continue
			}
			if call, ok := vs.Values[0].(*ast.CallExpr); ok && PackIsSel(call.Fun, "i18n", "Define") && len(call.Args) == 2 {
				english[vs.Names[0].Name], _ = AstStringLit(call.Args[1])
			}
		}
	}
	return english
}

func inlinePhrases(src string) string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, 0)
	if err != nil {
		return src
	}
	english := collectPhraseEnglish(file)
	type span struct {
		start, end int
		lit        string
	}
	var spans []span
	ast.Inspect(file, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if en, ok := PackPhraseEnglish(call, english); ok {
				spans = append(spans, span{fset.Position(call.Pos()).Offset, fset.Position(call.End()).Offset, strconv.Quote(en)})
				return false
			}
		}
		return true
	})
	sort.Slice(spans, func(i, j int) bool { return spans[i].start > spans[j].start })
	for _, s := range spans {
		src = src[:s.start] + s.lit + src[s.end:]
	}
	return src
}

func TestPackInlinesScreenPhrases(t *testing.T) {
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Shop", Module: "example.com/shop"},
		Screens: []appspec.AppSpecScreen{{
			Name: "home", Route: "/", Title: "Welcome",
			Body: []appspec.AppSpecBlock{{Kind: "page_header", Props: map[string]any{"title": "Hello"}}},
		}},
	}
	file, err := parser.ParseFile(token.NewFileSet(), "screen_home.go", filesByName(mustRenderAppSpecFiles(t, bp))["screen_home.go"], 0)
	if err != nil {
		t.Fatal(err)
	}
	packResolvePhrases(file)
	var lits []string
	ast.Inspect(file, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "Text" {
			if id, ok := sel.X.(*ast.Ident); ok && strings.HasPrefix(id.Name, "homeScreenText") {
				t.Errorf("phrase read %s.Text left unresolved", id.Name)
			}
		}
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			lits = append(lits, lit.Value)
		}
		return true
	})
	joined := strings.Join(lits, " ")
	for _, want := range []string{`"Welcome"`, `"Hello"`} {
		if strings.Count(joined, want) < 2 {
			t.Errorf("%s not read back as a literal: %s", want, joined)
		}
	}
}

func TestChartSourceNeedsNoRegistry(t *testing.T) {
	crudOn := true
	bp := appspec.AppSpec{
		App: appspec.AppSpecApp{Name: "Dash", Module: "example.com/dash"},
		Entities: []framework.EntityDeclaration{{
			Scope: &framework.ScopeDeclaration{}, Pagination: &framework.PaginationDeclaration{},
			Name: "tickets", Exposure: &framework.ExposureDeclaration{CRUD: &crudOn},
			Fields: []framework.FieldDeclaration{{Name: "title", Type: "string"}, {Name: "status", Type: "enum", Values: []string{"open", "closed"}}},
		}},
		Screens: []appspec.AppSpecScreen{{Name: "dashboard", Route: "/", Body: []appspec.AppSpecBlock{{
			Kind: "bar_chart", Props: map[string]any{"title": "By status", "source": map[string]any{"entity": "tickets", "group_by": "status"}},
		}}}},
	}
	files := mustRenderAppSpecFiles(t, bp)
	assertContains(t, allScreenContent(files), `appUI.GroupBars(ctx, "tickets", "status")`)
	if f := filesByName(files)["screen_tickets_crud.go"]; f != "" {
		t.Fatalf("screen-less sourced entity must not grow crud file:\n%s", f)
	}
	if f := filesByName(files)["resource.go"]; f != "" {
		t.Fatalf("resource.go should not exist:\n%s", f)
	}
}

func TestAppSpecScreenWithDescriptionKeepsDescriber(t *testing.T) {
	bp := appspec.AppSpec{
		App:     appspec.AppSpecApp{Name: "Demo", Module: "example.com/demo"},
		Screens: []appspec.AppSpecScreen{{Name: "about", Route: "/about", Title: "About", Description: "Who we are."}},
	}
	got := inlinePhrases(appgen.RenderAppSpecScreens(bp))
	assertContains(t, got, `func (s *AboutScreen) ScreenDescription(ctx context.Context) string { return "Who we are." }`)
	assertNotContains(t, got, `func (s *AboutScreen) ScreenSEO(`)
}
