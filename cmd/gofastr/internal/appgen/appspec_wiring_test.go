package appgen

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func loadSpecYAML(t *testing.T, yaml string) appspec.AppSpec {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	clitest.WriteTestFile(t, path, yaml)
	bp, err := appspec.LoadAppSpec(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return bp
}

func renderSpecYAML(t *testing.T, yaml string) []GeneratedFile {
	t.Helper()
	return mustRenderAppSpecFiles(t, loadSpecYAML(t, yaml))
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
		t.Fatal("wiringSpec no longer lists posts first under entities")
	}
	for name, spec := range map[string]string{"access entity first": wiringSpec, "access entity after one without access": notesFirst} {
		appGo := fileContent(renderSpecYAML(t, spec), "app.go")
		for _, want := range []string{
			"ui.SetRolesExtractor(access.RequestUserRoles)",
			"rolePolicy = access.NewRolePolicy()",
			"fwApp.Use(access.Middleware(rolePolicy, access.RequestUserRoles))",
		} {
			if !strings.Contains(appGo, want) {
				t.Errorf("%s: app.go lacks %q", name, want)
			}
		}
	}
}

func TestGeneratedSidebarResolvesPerRequest(t *testing.T) {
	t.Parallel()
	appGo := fileContent(renderSpecYAML(t, wiringSpec), "app.go")
	for _, want := range []string{
		"component.SafeRenderCtx(ctx, ui.Sidebar(sidebarConfig(ctx)))",
		"ui.MountSidebarFunc(routerMounter{fwApp.Router()}, sidebarConfig)",
	} {
		if !strings.Contains(appGo, want) {
			t.Errorf("app.go lacks %q", want)
		}
	}
}

// The emitter also serves renders validation never saw (--add fragments).
func TestNavIconGoesThroughTheIconRegistry(t *testing.T) {
	t.Parallel()
	bp := loadSpecYAML(t, wiringSpec)
	bp.Nav = append(bp.Nav, appspec.AppSpecNavItem{Label: "Bad", Href: "/bad", Icon: "<b>x</b>"})
	appGo := fileContent(mustRenderAppSpecFiles(t, bp), "app.go")
	if !strings.Contains(appGo, `Icon: ui.Icon("home", ui.IconConfig{})`) {
		t.Errorf("a plain icon name does not reach ui.Icon")
	}
	if strings.Contains(appGo, "<b>") {
		t.Errorf("a markup icon reached app.go")
	}
}

func TestAdminSeamShipsWithTheBackOffice(t *testing.T) {
	t.Parallel()
	files := renderSpecYAML(t, wiringSpec)
	if !strings.Contains(fileContent(files, "admin_register.go"), "var adminBatteryConfigurators []func(*admin.Config)") {
		t.Fatal("admin_register.go is missing with the admin on")
	}
	if !strings.Contains(fileContent(files, "main.go"), "applyAdminBatteryConfigurators(&adminCfg)") {
		t.Error("main.go does not route the admin config through the seam")
	}
}

func TestSeedRunsAfterTheAdminUnderTheStateOverride(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, wiringSpec), "main.go")
	register := strings.Index(main, "RegisterGenerated(fwApp, site, db)")
	seed := strings.Index(main, "fwApp.WithSeed(")
	if register < 0 || seed < 0 || seed < register {
		t.Fatalf("the data seed is registered before RegisterGenerated (register@%d, seed@%d)", register, seed)
	}
	for _, want := range []string{
		`ctx = framework.WithStateOverride(ctx, "seed")`,
		"return seedCreateError(s.Entity, i+1, err)",
		"fwApp.WithAuditLog(framework.AuditConfig{})",
	} {
		if !strings.Contains(main, want) {
			t.Errorf("main.go lacks %q", want)
		}
	}
}

func TestAdminTurnsOnTheAuditLog(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(wiringSpec, "seed:\n  - entity: posts\n    rows:\n      - title: Hello\n        status: published\n", "", 1)
	if !strings.Contains(fileContent(renderSpecYAML(t, spec), "main.go"), "fwApp.WithAuditLog(framework.AuditConfig{})") {
		t.Error("an admin app without a seed does not enable the audit log")
	}
}

func TestMissingWebfontWarnsAtBoot(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, wiringSpec), "main.go")
	if !strings.Contains(main, "webfont %s is missing") || !strings.Contains(main, "inter.woff2") {
		t.Error("main.go does not check the theme's woff2 at boot")
	}
}

func TestCardHeadingLevelFollowsItsAncestors(t *testing.T) {
	t.Parallel()
	home := fileContent(renderSpecYAML(t, wiringSpec), "screen_home.go")
	for _, want := range []string{
		`ui.Card(ui.CardConfig{Heading: homeScreenTextWelcome.Text(ctx), Description: "", HeadingLevel: 2})`,
		`ui.Card(ui.CardConfig{Heading: homeScreenTextInside.Text(ctx), Description: ""})`,
	} {
		if !strings.Contains(home, want) {
			t.Errorf("screen_home.go lacks %s", want)
		}
	}
}

func TestSelfReferencingSecretIsAPlaceholder(t *testing.T) {
	t.Parallel()
	spec := strings.Replace(wiringSpec, "    dev_mode: true\n", "    dev_mode: true\n    jwt_secret: ${JWT_SECRET}\n", 1)
	env := fileContent(renderSpecYAML(t, spec), ".env")
	if strings.Contains(env, "JWT_SECRET=${JWT_SECRET}") || !strings.Contains(env, "# JWT_SECRET=") {
		t.Errorf(".env writes the reference back as the value:\n%s", env)
	}
}

func TestOwnerScopedSeedRunsAsTheAdmin(t *testing.T) {
	t.Parallel()
	main := fileContent(renderSpecYAML(t, wiringSpec), "main.go")
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "main.go", main, 0)
	if err != nil {
		t.Fatal(err)
	}
	src := func(n ast.Node) string {
		var b strings.Builder
		if err := printer.Fprint(&b, fset, n); err != nil {
			t.Fatal(err)
		}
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
			t.Errorf("the admin lookup is guarded by %q, want err == nil && u != nil", got)
		}
		if len(ifs.Body.List) != 1 || src(ifs.Body.List[0]) != "ctx = handler.SetUser(ctx, u)" || ifs.Else != nil {
			t.Errorf("the guarded admin lookup does not only set the seed's user:\n%s", src(ifs))
		}
		return false
	})
	if !found {
		t.Errorf("the owner-scoped seed does not look the admin up by its seed email:\n%s", main)
	}
}
