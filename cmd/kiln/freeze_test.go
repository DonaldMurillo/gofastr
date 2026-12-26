package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func TestPrintFreezeDiffEmpty(t *testing.T) {
	var buf bytes.Buffer
	printFreezeDiff(&buf, journal.NewSession())
	out := buf.String()
	if !strings.Contains(out, "(empty world") {
		t.Errorf("expected empty-world note in output: %q", out)
	}
}

func TestPrintFreezeDiffPopulated(t *testing.T) {
	sess := journal.NewSession()
	sess.World.App = world.AppConfig{Name: "demo", JSONCase: "camel"}
	sess.World.Entities["posts"] = &world.Entity{
		Name:       "posts",
		SoftDelete: true,
		MCP:        true,
		Fields: []world.Field{
			{Name: "title", Type: "string", Required: true},
			{Name: "author_id", Type: "relation", To: "users"},
		},
	}
	sess.World.Pages["/dashboard"] = &world.Page{
		Path: "/dashboard", Title: "Dashboard",
		Tree: world.Node{Kind: "div"},
	}
	sess.World.Hooks = []*world.Hook{
		{ID: "audit", Entity: "posts", When: "after_create", Action: world.Action{Kind: "emit_event"}},
	}
	sess.World.Routes = []*world.Route{
		{Method: "GET", Path: "/health", Action: world.Action{Kind: "respond_json"}},
	}
	sess.World.Seeds = []*world.Seed{
		{Entity: "posts", Rows: []map[string]any{{"title": "first"}, {"title": "second"}}},
	}
	sess.Plans["p1"] = &journal.Plan{
		PlanID: "p1", Steps: []string{"drop posts"}, Approved: true,
		Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}},
	}

	var buf bytes.Buffer
	printFreezeDiff(&buf, sess)
	out := buf.String()

	// The big rocks are present.
	for _, want := range []string{
		`app: "demo"`, "json: camel",
		"entities (1):", "+ posts [2 fields] soft_delete mcp",
		"- title : string (required)",
		"- author_id : relation (→users)",
		"pages (1):", `/dashboard: "Dashboard"`,
		"hooks (1):", "audit on posts/after_create: emit_event",
		"routes (1):", "GET /health: respond_json",
		"seeds (1):", "+ posts [2 rows]",
		"plans (1):", "p1 [approved]", "targets: 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n--- got ---\n%s", want, out)
		}
	}
}

func freezeDiffOf(edit func(w *world.World)) string {
	sess := journal.NewSession()
	edit(sess.World)
	var buf bytes.Buffer
	printFreezeDiff(&buf, sess)
	return buf.String()
}

// A person reads the summary to decide whether to freeze, so an edit it
// leaves out is an edit nobody reviewed.
func TestFreezeDiffShowsEveryKindOfEdit(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(w *world.World)
		want []string
	}{
		"nav": {func(w *world.World) {
			w.Nav = []world.NavItem{{Label: "Home", Href: "/", Items: []world.NavItem{{Label: "News", Href: "/news"}}}}
		}, []string{"nav (1):", `"Home" → /`, `"News" → /news`}},
		"theme": {func(w *world.World) {
			w.App.Theme = map[string]string{"primary": "#123456"}
			w.App.ThemeDark = map[string]string{"primary": "#abcdef"}
		}, []string{"theme (2):", "+ primary: #123456", "+ dark primary: #abcdef"}},
		"middleware":      {func(w *world.World) { w.Middleware = []*world.Middleware{{Name: "cors"}} }, []string{"middleware (1):", "+ cors"}},
		"middleware stub": {func(w *world.World) { w.MiddlewareStubs = []world.NamedStub{{Name: "audit"}} }, []string{"middleware stubs (1):", "+ audit"}},
		"plugin":          {func(w *world.World) { w.Plugins = []world.NamedStub{{Name: "billing"}} }, []string{"plugins (1):", "+ billing"}},
		"helper":          {func(w *world.World) { w.Helpers = []world.NamedStub{{Name: "slug"}} }, []string{"helpers (1):", "+ slug"}},
		"endpoint": {func(w *world.World) {
			w.Endpoints = []*world.EndpointStub{{Method: "POST", Path: "/publish", Entity: "posts"}}
		}, []string{"endpoints (1):", "+ POST /publish on posts"}},
		"app settings": {func(w *world.World) {
			w.App = world.AppConfig{
				Module: "example.com/demo", DebugEndpoints: true, DBDriver: "postgres", DBURL: "postgres://u:hunter2@db/app",
				StaticDir: "public", OutputDir: "out", LLMMD: true,
				Admin: world.AdminConfig{SeedPassword: "hunter2"}, PWA: world.PWAConfig{Enabled: true}, // not-a-secret: test fixture
			}
		}, []string{"app settings (11):", "+ api_prefix", "+ auth", "+ db_url", "+ admin", "+ pwa"}},
		"seed made by count": {func(w *world.World) {
			w.Seeds = []*world.Seed{{Entity: "posts", Rows: []map[string]any{{"title": "a"}}, Count: 20}}
		}, []string{"seeds (1):", "+ posts [21 rows]"}},
		"app name": {func(w *world.World) { w.App.Name = "demo" }, []string{`app: "demo"`}},
	} {
		out := freezeDiffOf(tc.edit)
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s: the summary leaves out %q:\n%s", name, want, out)
			}
		}
		if strings.Contains(out, "empty world") || strings.Contains(out, "hunter2") {
			t.Errorf("%s: the summary calls the world empty or prints a password:\n%s", name, out)
		}
	}
}

// A setting added to AppConfig belongs in changedSettings, or --diff leaves
// it out. The other four fields have a place of their own in the summary.
func TestFreezeDiffKnowsEveryAppSetting(t *testing.T) {
	if n := reflect.TypeFor[world.AppConfig]().NumField(); n != 11+4 {
		t.Errorf("world.AppConfig has %d fields and changedSettings compares 11, with name, json_case, theme and theme_dark shown elsewhere: add the new one", n)
	}
}

func TestFreezeDiffNamesTheJSONCaseTheAppServes(t *testing.T) {
	if out := freezeDiffOf(func(*world.World) {}); !strings.Contains(out, "(json: camelCase)") {
		t.Errorf("an app that sets no json_case serves camelCase, and the summary says:\n%s", out)
	}
}

// The journal's text comes from an agent. It must not move the cursor of the
// terminal it is reviewed on or add a line of its own.
func TestFreezeDiffPrintsNoControlCodes(t *testing.T) {
	bad := "x\x1b[2J\n  + forged"
	out := freezeDiffOf(func(w *world.World) {
		w.App.JSONCase = bad
		w.App.Theme = map[string]string{bad: bad}
		w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Default: bad}}}
		w.Pages["/a"] = &world.Page{Path: "/a" + bad, Title: bad, Tree: world.Node{Kind: bad}}
		w.Nav = []world.NavItem{{Label: bad, Href: bad}}
		w.Hooks = []*world.Hook{{ID: bad}}
		w.Routes = []*world.Route{{Method: "GET", Path: bad}}
		w.Seeds = []*world.Seed{{Entity: bad}}
		w.Middleware = []*world.Middleware{{Name: bad}}
	})
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\n  + forged") {
		t.Errorf("the summary prints the journal's control codes or a line it forged:\n%q", out)
	}
	if !strings.Contains(out, "default=x%1b[2J%0a  + forged") {
		t.Errorf("the summary does not show the default with its codes escaped:\n%s", out)
	}
}

func TestArgumentNoFlagTakesIsAUsageError(t *testing.T) {
	bin := buildKiln(t)
	for _, args := range [][]string{
		{"freeze", "myapp"},
		{"serve", "--keep-db", "true", "--addr", "127.0.0.1:0"},
		{"mcp", "--no-http", "extra"},
	} {
		cmd, stderr := kilnCmd(t, bin, args...)
		if err := os.WriteFile(filepath.Join(cmd.Dir, ".kiln.session.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(stderr.String(), "unexpected argument") {
			t.Errorf("kiln %s ended with %v, want exit 2 and the argument named:\n%s", strings.Join(args, " "), err, stderr)
		}
		if _, err := os.Stat(filepath.Join(cmd.Dir, "build")); !os.IsNotExist(err) {
			t.Errorf("kiln %s wrote to build/ (stat: %v)", strings.Join(args, " "), err)
		}
	}
}
