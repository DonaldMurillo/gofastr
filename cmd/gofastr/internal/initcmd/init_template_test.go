package initcmd

import (
	"bytes"
	"go/format"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
)

const staticMount = `fwApp.Mount(uihost.New(site, uihost.WithStaticDir("static"),`

type templateFileSetCase struct {
	name               string
	flags              []string
	want               []string
	mainHas, mainLacks []string
}

func TestInitTemplateFileSets(t *testing.T) {
	common := []string{"static/.gitkeep", ".env", settings.FileName, ".gitignore", "AGENTS.md", "CLAUDE.md", ".claude/skills/gofastr-host/SKILL.md", ".mcp.json", "go.mod", ".git"}
	fullstack := append([]string{"main.go", "layout.go", "screens.go", "screens_auth.go", "entities/entities.go", "migrations/.gitkeep"}, common...)
	ui := append([]string{"main.go", "layout.go", "screens.go"}, common...)
	minimal := append([]string{"main.go", "screens.go"}, common...)
	barebones := []string{"main.go", ".env", ".gitignore", "AGENTS.md", "CLAUDE.md", "go.mod", ".git"}
	all := []string{"main.go", "layout.go", "screens.go", "screens_auth.go", "entities", "migrations", "static",
		".env", settings.FileName, ".gitignore", "AGENTS.md", "CLAUDE.md", ".claude", ".mcp.json", "go.mod", ".git"}

	for _, tc := range []templateFileSetCase{
		{name: "default", want: fullstack,
			mainHas: []string{"site.SetDefaultLayout(app.NewLayout(", `site.Register("/interactive", &InteractiveScreen{}, nil)`, `site.Register("/login", &LoginScreen{}, nil)`, "fwApp.Router().Get(pingIslandPath, pingIslandHandler)", "framework.WithDB(db)", staticMount}},
		{name: "fullstack", flags: []string{"--template=fullstack"}, want: fullstack,
			mainHas: []string{"site.SetDefaultLayout(app.NewLayout(", "auth.SessionMiddleware(authMgr)", staticMount}},
		{name: "ui", flags: []string{"--template=ui"}, want: ui,
			mainHas:   []string{"site.SetDefaultLayout(app.NewLayout(", `site.Register("/interactive", &InteractiveScreen{}, nil)`, "fwApp.Router().Get(pingIslandPath, pingIslandHandler)", staticMount},
			mainLacks: []string{"WithDB", "battery/auth", "entities", "/login", "migrations"}},
		{name: "ui_space_form", flags: []string{"--template", "ui"}, want: ui,
			mainHas: []string{`site.Register("/interactive", &InteractiveScreen{}, nil)`}, mainLacks: []string{"WithDB"}},
		{name: "minimal", flags: []string{"--template=minimal"}, want: minimal,
			mainHas:   []string{`site.Register("/", &HomeScreen{}, nil)`, "fwApp.Mount(uihost.New(site,"},
			mainLacks: []string{"SetDefaultLayout", "/interactive", "pingIsland", "WithDB", "battery/auth"}},
		{name: "no_entity", flags: []string{"--no-entity"}, want: minimal,
			mainHas: []string{`site.Register("/", &HomeScreen{}, nil)`}, mainLacks: []string{"SetDefaultLayout", "/interactive"}},
		{name: "no_entity_and_minimal", flags: []string{"--no-entity", "--template=minimal"}, want: minimal},
		{name: "barebones", flags: []string{"--template=barebones"}, want: barebones,
			mainHas:   []string{`"github.com/DonaldMurillo/gofastr/core/router"`, "router.New()", "func getEnv(", `dotenv.LoadAndApply(".env.local", ".env")`},
			mainLacks: []string{"gofastr/framework", "uihost", "WithDB"}},
		{name: "core_alias", flags: []string{"--template=core"}, want: barebones, mainHas: []string{"router.New()"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := scaffoldApp(t, append([]string{"app"}, tc.flags...)...)
			want := checkTemplateFiles(t, root, tc.name, tc.want, all)
			mainGo := clitest.ReadFile(t, root, "main.go")
			assertContainsAll(t, "main.go", mainGo, tc.mainHas...)
			assertLacksAll(t, "main.go", mainGo, tc.mainLacks...)
			checkInitEnv(t, root, want["entities/entities.go"])
			checkGofmtClean(t, root)
			if want["screens.go"] {
				assertContainsAll(t, "main.go", mainGo, `BaseURL: os.Getenv("APP_BASE_URL")}`, "uihost.WithRobots(", "uihost.WithSitemap(", "AutoCanonical: true")
				assertLacksAll(t, "screens.go", clitest.ReadFile(t, root, "screens.go"), "DESIGN.md")
			}
		})
	}
}

func checkTemplateFiles(t *testing.T, root, name string, wantFiles, all []string) map[string]bool {
	t.Helper()
	want := map[string]bool{}
	for _, f := range wantFiles {
		want[f] = true
		if !clitest.FileExists(root, f) {
			t.Errorf("%s missing", f)
		}
	}
	for _, f := range all {
		if !want[f] && !wantsUnder(wantFiles, f) && clitest.FileExists(root, f) {
			t.Errorf("%s written, but the %s template has no %s", f, name, f)
		}
	}
	return want
}

func checkGofmtClean(t *testing.T, root string) {
	t.Helper()
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".go" {
			return err
		}
		files++
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		formatted, err := format.Source(src)
		if err != nil {
			return err
		}
		if !bytes.Equal(src, formatted) {
			t.Errorf("gofmt changes the new app's %s", filepath.Base(path))
		}
		return nil
	})
	if err != nil || files == 0 {
		t.Errorf("checked %d Go files: %v", files, err)
	}
}

func checkInitEnv(t *testing.T, root string, hasDB bool) {
	t.Helper()
	env := clitest.ReadFile(t, root, ".env")
	if strings.Contains(env, "DATABASE_URL=") != hasDB || strings.Contains(env, "JWT_SECRET=") != hasDB {
		t.Errorf(".env database and secret lines present = %v, want %v:\n%s", !hasDB, hasDB, env)
	}
	assertContainsAll(t, ".env", env, "PORT=localhost:8080")
}

func wantsUnder(want []string, dir string) bool {
	for _, f := range want {
		if strings.HasPrefix(f, dir+"/") {
			return true
		}
	}
	return false
}

func TestInitLayoutNavMatchesTemplate(t *testing.T) {
	assertContainsAll(t, "fullstack layout.go", clitest.ReadFile(t, scaffoldApp(t, "app"), "layout.go"), `ui.Link(ui.LinkConfig{Href: "/login", Text: "Sign in"})`)
	uiRoot := scaffoldApp(t, "app", "--template=ui")
	assertLacksAll(t, "ui layout.go", clitest.ReadFile(t, uiRoot, "layout.go"), "/login")
	assertLacksAll(t, "ui screens.go", clitest.ReadFile(t, uiRoot, "screens.go"), "/login", "entities/entities.go")
}

func TestInitRejectsUnknownTemplate(t *testing.T) {
	for _, choice := range []string{"bogus", "", "Fullstack"} {
		inPlaceDir(t, "work")
		code, stderr := clitest.CovT_capUsage(t, func() { RunInit([]string{"app", "--template=" + choice}) })
		if code != 2 {
			t.Fatalf("--template=%q exited %d, want 2", choice, code)
		}
		assertContainsAll(t, "--template="+choice, stderr, templateChoices)
		if _, err := os.Stat("app"); err == nil {
			t.Errorf("--template=%q created the project before refusing it", choice)
		}
	}
}

func TestInitTemplateFlagConflicts(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"app", "--no-entity", "--template=ui"}, "--no-entity is the same as --template=minimal"},
		{[]string{"app", "--no-entity", "--template=fullstack"}, "--no-entity is the same as --template=minimal"},
		{[]string{"app", "--template=barebones", "--no-entity"}, "--no-entity is the same as --template=minimal"},
		{[]string{"app", "--template=ui", "--db=postgres"}, "--db applies to --template=fullstack only"},
		{[]string{"app", "--template=minimal", "--db=sqlite"}, "--db applies to --template=fullstack only"},
		{[]string{"app", "--db", "postgres", "--template", "core"}, "--db applies to --template=fullstack only"},
		{[]string{"app", "--no-entity", "--db=postgres"}, "--db applies to --template=fullstack only"},
		{[]string{"app", "--reinit", "--template=ui"}, "--reinit refreshes only the onboarding files"},
		{[]string{"app", "--reinit", "--no-entity"}, "--no-entity picks what a new project scaffolds"},
		{[]string{"app", "--reinit", "--db=postgres"}, "--db picks what a new project scaffolds"},
		{[]string{"app", "--reinit", "--module=example.com/app"}, "--module picks what a new project scaffolds"},
	} {
		inPlaceDir(t, "work")
		code, stderr := clitest.CovT_capUsage(t, func() { RunInit(tc.args) })
		if code != 2 {
			t.Errorf("init %q exited %d, want 2", tc.args, code)
		}
		assertContainsAll(t, strings.Join(tc.args, " "), stderr, tc.want)
		if _, err := os.Stat("app"); err == nil {
			t.Errorf("init %q created the project before refusing it", tc.args)
		}
	}
}

func TestInitTemplateFullstackTakesDB(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=fullstack", "--db=postgres")
	assertContainsAll(t, "main.go", clitest.ReadFile(t, root, "main.go"), `_ "github.com/lib/pq"`)
}

func TestInitDotGuardsTemplateFiles(t *testing.T) {
	for _, tc := range []struct {
		flags   []string
		present string
		refused bool
	}{
		{present: "layout.go", refused: true},
		{flags: []string{"--template=ui"}, present: "layout.go", refused: true},
		{flags: []string{"--template=minimal"}, present: "layout.go"},
		{flags: []string{"--template=barebones"}, present: "screens.go"},
		{present: "DESIGN.md"},
		{flags: []string{"--template=barebones"}, present: "main.go", refused: true},
	} {
		dir := inPlaceDir(t, "inplace-app")
		writeFileMode(t, tc.present, "// mine\n", 0o644)
		wantCode := -1
		if tc.refused {
			wantCode = 1
		}
		if code := runInitCode(t, append([]string{"."}, tc.flags...)...); code != wantCode {
			t.Errorf("init . %q with %s exited %d, want %d", tc.flags, tc.present, code, wantCode)
		}
		if clitest.ReadFile(t, dir, tc.present) != "// mine\n" {
			t.Errorf("init . %q modified %s", tc.flags, tc.present)
		}
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ internal/primitives/ /go.mod /go.sum
func TestInitTemplatesBuild(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/")
	bin := clitest.BuildGofastrBinary(t)
	for _, tmpl := range []initTemplate{templateFullstack, templateUI, templateMinimal, templateBarebones} {
		t.Run(string(tmpl), func(t *testing.T) {
			root := scaffoldApp(t, "app", "--template="+string(tmpl))
			clitest.UseLocalGoFastr(t, root)
			runProjectCommand(t, root, true, "go", "mod", "tidy")
			clitest.BuildGenerated(t, root)
			runProjectCommand(t, root, true, bin, "test")
			runProjectCommand(t, root, true, bin, "primitives", "prove", "--plan")
		})
	}
}

//gofastr:test-reads cmd/gofastr/ cmd/primitives/ cmd/mutate/ internal/primitives/ /go.mod /go.sum
func TestPostgresStarterProvesDatabaseURL(t *testing.T) {
	root := scaffoldApp(t, "app", "--db=postgres")
	clitest.UseLocalGoFastr(t, root)
	runProjectCommand(t, root, true, "go", "mod", "tidy")
	source := clitest.ReadFile(t, root, "main.go")
	out := runProjectCommand(t, root, true, clitest.BuildGofastrBinary(t), "primitives", "prove")
	if !strings.Contains(out, "TestDatabaseURL") || clitest.ReadFile(t, root, "main.go") != source {
		t.Errorf("expected a proven database guard and restored main.go: %s", out)
	}
}

func TestInitBarebonesOnboardingIsCoreOnly(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=barebones")
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != claudeMD {
		t.Errorf("barebones CLAUDE.md = %q, want %q", got, claudeMD)
	}
	body := clitest.ReadFile(t, root, "AGENTS.md")
	assertContainsAll(t, "barebones AGENTS.md", body, "go run .", "go test ./...", "gofastr docs core-packages", "gofastr agents init")
	assertLacksAll(t, "barebones AGENTS.md", body, ".agents/", "DESIGN.md", "CLAUDE.md", "gofastr dev", "gofastr-host", "entities/entities.go")
}

func TestReinitKeepsBarebonesLean(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=barebones")
	agents, claude := clitest.ReadFile(t, root, "AGENTS.md"), clitest.ReadFile(t, root, "CLAUDE.md")
	if code := runInitCode(t, "app", "--reinit"); code != -1 {
		t.Fatalf("init --reinit on a barebones project exited %d", code)
	}
	for _, f := range []string{".agents", ".claude", "DESIGN.md"} {
		if clitest.FileExists(root, f) {
			t.Errorf("--reinit wrote %s into a barebones project", f)
		}
	}
	if clitest.ReadFile(t, root, "AGENTS.md") != agents || clitest.ReadFile(t, root, "CLAUDE.md") != claude {
		t.Error("--reinit changed stock barebones onboarding files")
	}
	const mine = "# my notes\n"
	writeFileMode(t, filepath.Join(root, "CLAUDE.md"), mine, 0o644)
	runInitCode(t, "app", "--reinit")
	if clitest.ReadFile(t, root, "CLAUDE.md") != mine {
		t.Error("--reinit replaced edited barebones CLAUDE.md without --force")
	}
	runInitCode(t, "app", "--reinit", "--force")
	if clitest.ReadFile(t, root, "CLAUDE.md") != claude || clitest.FileExists(root, ".agents") || clitest.FileExists(root, ".claude") {
		t.Error("--reinit --force broke barebones onboarding")
	}
}

func TestReinitUpgradesBarebonesOnboarding(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=barebones")
	noErr(t, os.WriteFile(filepath.Join(root, "AGENTS.md"), agentscmd.BuildAgentsMD(root), 0o644))
	noErr(t, os.Remove(filepath.Join(root, "CLAUDE.md")))
	if code := runInitCode(t, "app", "--reinit"); code != -1 {
		t.Fatalf("init --reinit exited %d", code)
	}
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != claudeMD {
		t.Errorf("--reinit left CLAUDE.md as %q", got)
	}
	if !clitest.FileExists(root, ".claude/skills/gofastr-host/SKILL.md") || clitest.FileExists(root, ".agents") {
		t.Error("--reinit framework upgrade mismatch")
	}
}

func TestInitBarebonesServesOnBarePort(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/")
	root := scaffoldApp(t, "app", "--template=barebones")
	clitest.WriteAddGoMod(t, root, "local/app")
	bin := clitest.TestExecutablePath(filepath.Join(t.TempDir(), "app"))
	runProjectCommand(t, root, true, "go", "build", "-mod=mod", "-o", bin, ".")
	l := must(net.Listen("tcp", "127.0.0.1:0"))(t)
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	writeFileMode(t, filepath.Join(root, ".env"), "PORT="+port+"\n", 0o600)
	var stdout bytes.Buffer
	run := exec.Command(bin)
	run.Dir, run.Env, run.Stdout, run.Stderr = root, envWithout("PORT="), &stdout, &stdout
	noErr(t, run.Start())
	t.Cleanup(func() { _ = run.Process.Kill(); _ = run.Wait() })
	body := pollPing(port)
	if !strings.Contains(body, `"status":"ok"`) {
		t.Fatalf("GET /api/ping on bare PORT=%s answered %q; output:\n%s", port, body, stdout.String())
	}
	assertContainsAll(t, "startup line", stdout.String(), "http://localhost:"+port)
}

func envWithout(prefix string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, prefix) {
			env = append(env, kv)
		}
	}
	return env
}

func pollPing(port string) string {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		resp, err := http.Get("http://127.0.0.1:" + port + "/api/ping")
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return string(body)
	}
	return ""
}

func TestEvalStarterTemplateMatchesTextTemplate(t *testing.T) {
	sources := must(template.ParseFS(starterSources, "scaffold/*.tmpl"))(t)
	for _, name := range []string{"primitive.yml", "main_test.go"} {
		raw := string(must(starterSources.ReadFile("scaffold/" + name + ".tmpl"))(t))
		for mask := range 8 {
			assertStarterTemplateParity(t, sources, name, raw, mask&1 != 0, mask&2 != 0, mask&4 != 0)
		}
	}
}

func assertStarterTemplateParity(t *testing.T, sources *template.Template, name, raw string, ui, fullstack, tests bool) {
	t.Helper()
	var want bytes.Buffer
	opts := struct{ UI, Fullstack, Tests bool }{ui, fullstack, tests}
	noErr(t, sources.ExecuteTemplate(&want, name+".tmpl", opts))
	got := must(evalStarterTemplate(raw, starterFlags{ui: ui, fullstack: fullstack, tests: tests}))(t)
	if got != want.String() {
		t.Fatalf("%s (%+v) drifted from text/template:\ngot:\n%q\nwant:\n%q", name, opts, got, want.String())
	}
}
