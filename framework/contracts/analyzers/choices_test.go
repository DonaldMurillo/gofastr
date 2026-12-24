package analyzers_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
)

func postsEntity(exposure string) string {
	return entityImports + `
func declare(app *framework.App) {
	app.Entity("posts", entity.EntityConfig{` + exposure + `})
}
`
}

func TestEntityRouteByHand(t *testing.T) {
	const write = "\tr.Handle(\"POST\", \"/posts\", nil)\n\tr.Handle(\"PUT\", \"/api/posts/{id}\", nil)"
	for _, tc := range []struct{ name, exposure, crud string }{
		{"crud on", "", "on"},
		{"crud off", "Exposure: &entity.ExposureConfig{CRUD: boolPtr(false)}", "off"},
		{"crud in a variable", "Exposure: &entity.ExposureConfig{CRUD: &noCRUD}", "unread"},
		{"exposure from a call", "Exposure: headless()", "unread"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds := fixture(t, map[string]string{"main.go": routerFile(write), "entities.go": postsEntity(tc.exposure)})
			d := assertHas(t, ds, contracts.RuleEntityRouteByHand)
			if d.Evidence["crud"] != tc.crud || d.Evidence["methods"] != "POST,PUT" {
				t.Errorf("evidence = %v, want crud %s and methods POST,PUT", d.Evidence, tc.crud)
			}
			if n := rules(ds)[contracts.RuleEntityRouteByHand]; n != 1 {
				t.Errorf("%d findings, want one for the entity", n)
			}
		})
	}
}

func TestEntityRouteByHandLeavesCustomOperations(t *testing.T) {
	for name, route := range map[string]string{
		"deeper path":    `r.Handle("POST", "/posts/{id}/publish", nil)`,
		"parent record":  `r.Handle("POST", "/users/{id}/posts", nil)`,
		"webhook":        `r.Handle("POST", "/webhooks/stripe/posts", nil)`,
		"other API":      `r.Handle("POST", "/backoffice/posts", nil)`,
		"two parameters": `r.Handle("POST", "/posts/{id}/{action}", nil)`,
		"read":           `r.Handle("GET", "/posts", nil)`,
		"another record": `r.Handle("POST", "/orders", nil)`,
	} {
		ds := fixture(t, map[string]string{"main.go": routerFile("\t" + route), "entities.go": postsEntity("")})
		assertNot(t, ds, contracts.RuleEntityRouteByHand, name)
	}
}

func TestEntityRouteByHandUnderAnAPIPath(t *testing.T) {
	for _, tc := range []struct{ setup, route string }{
		{"", "/v2/api/posts"},
		{`framework.WithAPIPrefix("/Backoffice/data/")`, "/backoffice/data/posts"},
		{`framework.AppConfig{APIPrefix: "backoffice"}`, "/backoffice/posts/{id}"},
	} {
		files := map[string]string{"main.go": routerFile(`	r.Handle("POST", "` + tc.route + `", nil)`), "entities.go": postsEntity("")}
		if tc.setup != "" {
			files["app.go"] = "package main\n\nimport \"github.com/DonaldMurillo/gofastr/framework\"\n\nvar _ = " + tc.setup + "\n"
		}
		assertHas(t, fixture(t, files), contracts.RuleEntityRouteByHand)
	}
}

func TestEntityRouteByHandMatchesTheTableName(t *testing.T) {
	ds := fixture(t, map[string]string{
		"main.go":     routerFile(`	r.Handle("DELETE", "/blog_posts/{id}", nil)`),
		"entities.go": postsEntity(`Table: "blog_posts"`),
	})
	assertHas(t, ds, contracts.RuleEntityRouteByHand)
}

func TestForeignRouter(t *testing.T) {
	const app = "package main\n\nimport \"github.com/DonaldMurillo/gofastr/framework\"\n\nvar _ = framework.NewApp\n"
	mux := "package main\n\nimport \"net/http\"\n\nvar mux = http.NewServeMux()\n"
	assertHas(t, fixture(t, map[string]string{"app.go": app, "mux.go": mux}), contracts.RuleForeignRouter)
	chi := "package main\n\nimport \"github.com/go-chi/chi/v5\"\n\nvar _ = chi.NewRouter\n"
	assertHas(t, fixture(t, map[string]string{"app.go": app, "chi.go": chi}), contracts.RuleForeignRouter)
	assertNot(t, fixture(t, map[string]string{"mux.go": mux}), contracts.RuleForeignRouter, "a program without framework has no router to use instead")
	assertNot(t, fixture(t, map[string]string{"app.go": app, "mux_test.go": mux}), contracts.RuleForeignRouter, "a test may build a mux")
}

func TestSafeDefaultOff(t *testing.T) {
	src := func(body string) string {
		return "package main\n\nimport (\n\t\"github.com/DonaldMurillo/gofastr/battery/auth\"\n\t\"github.com/DonaldMurillo/gofastr/framework\"\n)\n\nfunc wire(dev bool) {\n\tvar cfg auth.AuthConfig\n\t_, _ = cfg, framework.NewApp\n\t" + body + "\n}\n"
	}
	for _, body := range []string{
		"framework.NewApp(framework.WithoutDefaultMiddleware())",
		"_ = auth.AuthConfig{AllowInMemoryStores: true}",
		"cfg.DevMode = true",
		"made := auth.DefaultConfig()\n\tmade.DevMode = true",
		"hidden := load()\n\thidden.DevMode = true",
		"app.auth.DevMode = true",
		"_ = []auth.AuthConfig{{DevMode: true}}",
	} {
		assertHas(t, fixture(t, map[string]string{"main.go": src(body)}), contracts.RuleSafeDefaultOff)
	}
	for name, body := range map[string]string{
		"false keeps the protection":  "_ = auth.AuthConfig{DevMode: false}",
		"a variable can follow env":   "_ = auth.AuthConfig{DevMode: dev}",
		"setup's option, not auth's":  "_ = other{DisableToken: true}",
		"the app's own type":          "_ = options{DevMode: true}",
		"another package's type":      "_ = tool.Options{DevMode: true}",
		"the app's own variable":      "opts := &options{}\n\topts.DevMode = true",
		"the app's own var":           "var opts options\n\topts.DevMode = true",
		"a method of another package": "db.WithoutDefaultMiddleware()",
	} {
		assertNot(t, fixture(t, map[string]string{"main.go": src(body)}), contracts.RuleSafeDefaultOff, name)
	}
}

func TestSafeDefaultOffByMethod(t *testing.T) {
	const src = "package main\n\nimport \"github.com/DonaldMurillo/gofastr/battery/semantic\"\n\nvar _ = semantic.New(nil).WithInsecureNoAuth()\n"
	assertHas(t, fixture(t, map[string]string{"main.go": src}), contracts.RuleSafeDefaultOff)
	assertNot(t, fixture(t, map[string]string{"main.go": strings.Replace(src, "gofastr/battery", "other/battery", 1)}),
		contracts.RuleSafeDefaultOff, "another package's method")
}

func uiFile(expr string) string {
	return "package main\n\nimport (\n\t\"github.com/DonaldMurillo/gofastr/core-ui/html\"\n\t\"github.com/DonaldMurillo/gofastr/core/render\"\n)\n\nvar _ = render.Raw\nvar _ = html.Div\n\nfunc view() any { return " + expr + " }\n"
}

func TestHandrolledComponent(t *testing.T) {
	for expr, component := range map[string]string{
		"html.Table(html.TableConfig{})":                         "ui.DataTable",
		`render.Tag("details", nil)`:                             "ui.Collapsible",
		"render.Raw(`<select name=\"a\"></select>`)":             "ui.Select",
		`html.Div(html.DivConfig{Role: "tablist"})`:              "ui.Tabs",
		`html.Div(html.DivConfig{}, html.Attrs{"role":"menu"})`:  "ui.Dropdown or ui.Menu",
		"render.Raw(`<div class=\"x\" role=\"tooltip\"></div>`)": "ui.Tooltip",
	} {
		d := assertHas(t, fixture(t, map[string]string{"view.go": uiFile(expr)}), contracts.RuleHandrolledComponent)
		if d.Evidence["component"] != component {
			t.Errorf("%s names %q, want %q", expr, d.Evidence["component"], component)
		}
	}
	for name, src := range map[string]string{
		"layout elements":       uiFile("html.Div(html.DivConfig{}, html.Paragraph(html.TextConfig{}))"),
		"prose quoting a tag":   uiFile("render.Text(\"Switch renders an <button> with role=\\\"switch\\\"\")"),
		"an email's own markup": strings.Replace(uiFile("render.Raw(`<table></table>`)"), "import (", "import (\n\t_ \"github.com/DonaldMurillo/gofastr/battery/email\"", 1),
		"no UI import":          "package main\n\nvar tpl = `<table></table>`\n",
	} {
		assertNot(t, fixture(t, map[string]string{"view.go": src}), contracts.RuleHandrolledComponent, name)
	}
}

func TestHandrolledComponentReportsAFileOnce(t *testing.T) {
	ds := fixture(t, map[string]string{"view.go": uiFile("[]any{html.Table(html.TableConfig{}), html.Table(html.TableConfig{})}")})
	if d := assertHas(t, ds, contracts.RuleHandrolledComponent); d.Evidence["count"] != "2" || rules(ds)[contracts.RuleHandrolledComponent] != 1 {
		t.Errorf("want one finding with count 2, got %v and %v", rules(ds), d.Evidence)
	}
}

const registersPing = `package main

import (
	_ "embed"

	"github.com/DonaldMurillo/gofastr/core-ui/registry"
)

//go:embed ping.js
var pingJS string

var _ = registry.RegisterBehavior("ping", pingJS, registry.Markers("[data-ping]"))
`

func TestHandrolledScript(t *testing.T) {
	d := assertHas(t, fixture(t, map[string]string{
		"main.go": "package main\n", "static/app.js": "fetch('/x')\nsetInterval(tick, 5)\n",
	}), contracts.RuleHandrolledScript)
	if d.Evidence["instead"] != "data-cui-rpc, data-cui-poll" || d.Evidence["lines"] != "2" {
		t.Errorf("evidence = %v", d.Evidence)
	}
	assertNot(t, fixture(t, map[string]string{"main.go": registersPing, "ping.js": "fetch('/x')\n"}),
		contracts.RuleHandrolledScript, "a registered behaviour is the supported way to ship a script")
	assertHas(t, fixture(t, map[string]string{"main.go": registersPing, "ping.js": "1\n", "other.js": "2\n"}), contracts.RuleHandrolledScript)
	for _, name := range []string{"testdata/a.js", "app.test.js", "app.spec.js", "playwright.config.js", "chart.min.js"} {
		assertNot(t, fixture(t, map[string]string{"main.go": "package main\n", name: "fetch('/x')\n"}), contracts.RuleHandrolledScript, name)
	}
	for _, tc := range []struct {
		name, path, src string
	}{
		{"env node", "scripts/build.mjs", "#!/usr/bin/env node\nfetch('/x')\n"},
		{"env -S node", "bench/run.mjs", "#!/usr/bin/env -S node --experimental-strip-types\nfetch('/x')\n"},
		{"env -S var node", "bench/prod.mjs", "#!/usr/bin/env -S NODE_ENV=production node\nfetch('/x')\n"},
		{"env -S unset node", "bench/clean.mjs", "#!/usr/bin/env -S --unset NODE_OPTIONS node\nfetch('/x')\n"},
		{"direct node", "tools/cli.mjs", "#!/usr/bin/node\nfetch('/x')\n"},
		{"bom env node", "tools/bom.mjs", "\xef\xbb\xbf#!/usr/bin/env node\nfetch('/x')\n"},
	} {
		assertNot(t, fixture(t, map[string]string{"main.go": "package main\n", tc.path: tc.src}), contracts.RuleHandrolledScript, tc.name)
	}
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/app.js": "// #!/usr/bin/env node\nfetch('/x')\n"}), contracts.RuleHandrolledScript)
	assertHas(t, fixture(t, map[string]string{"main.go": "package main\n", "static/scripts/app.js": "fetch('/x')\n"}), contracts.RuleHandrolledScript)
}

func TestChoicesSkipTheFrameworkButNotItsExamples(t *testing.T) {
	files := func(dir string) map[string]string {
		return map[string]string{
			"go.mod":           "module github.com/DonaldMurillo/gofastr\n\ngo 1.26\n",
			dir + "/view.go":   uiFile("html.Table(html.TableConfig{})"),
			dir + "/script.js": "fetch('/x')\n",
		}
	}
	ds := fixture(t, files("internal/tool"))
	assertNot(t, ds, contracts.RuleHandrolledComponent, "the framework's own source")
	assertNot(t, ds, contracts.RuleHandrolledScript, "the framework's own source")
	ds = fixture(t, files("examples/shop"))
	assertHas(t, ds, contracts.RuleHandrolledComponent)
	assertHas(t, ds, contracts.RuleHandrolledScript)
}

func TestReadUsage(t *testing.T) {
	dir := t.TempDir()
	seedFixture(t, dir, map[string]string{
		"go.mod":              "module example.com/app\n\ngo 1.26\n",
		"entities.go":         postsEntity("Exposure: headless()"),
		"ping.go":             registersPing,
		"ping.js":             "1\n",
		"static/app.js":       "1\n2\n",
		"home.style.css":      ".a{}\n",
		"static/old.css":      ".b{}\n",
		"testdata/ignore.css": ".c{}\n",
		"view.go": `package main

import (
	"github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

var _ = log.New

func view(site *app.App) {
	site.Router.Screen(app.NewScreen("/", home{}), nil)
	site.Register("/about", home{}, nil)
	ui.Button(ui.ButtonConfig{})
	ui.Button(ui.ButtonConfig{})
	ui.Card(ui.CardConfig{})
	html.Div(html.DivConfig{})
}
`,
		"routes.go": routerFile("\tr.Handle(\"POST\", \"/x\", nil)\n\tr.Handle(\"GET\", \"/y\", nil)\n\tg := r.Group(\"/admin\", guard)\n\tg.Handle(\"DELETE\", \"/z\", nil)"),
	})
	pass, err := contracts.NewPass(filepath.Clean(dir), contracts.DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	u := analyzers.ReadUsage(pass)
	if u.Entities != (analyzers.EntityUsage{Declared: 1, CRUDUnread: 1}) {
		t.Errorf("entities = %+v", u.Entities)
	}
	if u.Routes != (analyzers.RouteUsage{Screens: 2, Handler: 3, Writes: 2, GuardedWrites: 1}) {
		t.Errorf("routes = %+v", u.Routes)
	}
	if u.UI != (analyzers.UIUsage{Kit: 3, Components: 2, Elements: 1}) {
		t.Errorf("ui = %+v", u.UI)
	}
	if u.Styles != (analyzers.StyleUsage{Owned: 1, Other: 1}) {
		t.Errorf("styles = %+v", u.Styles)
	}
	if u.Scripts != (analyzers.ScriptUsage{Registered: 1, Other: 1, OtherLines: 2}) {
		t.Errorf("scripts = %+v", u.Scripts)
	}
	if len(u.Batteries) != 1 || u.Batteries[0] != "log" {
		t.Errorf("batteries = %v", u.Batteries)
	}
}
