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
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
)

func TestInitTemplateFileSets(t *testing.T) {
	fullstack := []string{"main.go", "layout.go", "screens.go", "screens_auth.go", "entities/entities.go",
		"migrations/.gitkeep", "static/.gitkeep", ".env", settings.FileName, ".gitignore",
		"AGENTS.md", "CLAUDE.md", ".claude/skills/gofastr-host/SKILL.md", ".mcp.json", "go.mod", ".git"}
	ui := []string{"main.go", "layout.go", "screens.go", "static/.gitkeep", ".env", settings.FileName, ".gitignore",
		"AGENTS.md", "CLAUDE.md", ".claude/skills/gofastr-host/SKILL.md", ".mcp.json", "go.mod", ".git"}
	minimal := []string{"main.go", "screens.go", "static/.gitkeep", ".env", settings.FileName, ".gitignore",
		"AGENTS.md", "CLAUDE.md", ".claude/skills/gofastr-host/SKILL.md", ".mcp.json", "go.mod", ".git"}
	barebones := []string{"main.go", ".env", ".gitignore", "AGENTS.md", "CLAUDE.md", "go.mod", ".git"}
	all := []string{"main.go", "layout.go", "screens.go", "screens_auth.go", "entities", "migrations", "static",
		".env", settings.FileName, ".gitignore", "AGENTS.md", "CLAUDE.md", ".claude", ".mcp.json", "go.mod", ".git"}

	for _, tc := range []templateFileSetCase{
		{name: "default", want: fullstack,
			mainHas:   []string{"site.SetDefaultLayout(app.NewLayout(", `site.Register("/interactive", &InteractiveScreen{}, nil)`, `site.Register("/login", &LoginScreen{}, nil)`, "fwApp.Router().Get(pingIslandPath, pingIslandHandler)", "framework.WithDB(db)", staticMount},
			mainLacks: nil},
		{name: "fullstack", flags: []string{"--template=fullstack"}, want: fullstack,
			mainHas: []string{"site.SetDefaultLayout(app.NewLayout(", "auth.SessionMiddleware(authMgr)", staticMount}},
		{name: "ui", flags: []string{"--template=ui"}, want: ui,
			mainHas:   []string{"site.SetDefaultLayout(app.NewLayout(", `site.Register("/interactive", &InteractiveScreen{}, nil)`, "fwApp.Router().Get(pingIslandPath, pingIslandHandler)", staticMount},
			mainLacks: []string{"WithDB", "battery/auth", "entities", "/login", "migrations"}},
		{name: "ui_space_form", flags: []string{"--template", "ui"}, want: ui,
			mainHas: []string{`site.Register("/interactive", &InteractiveScreen{}, nil)`}, mainLacks: []string{"WithDB"}},
		{name: "minimal", flags: []string{"--template=minimal"}, want: minimal,
			// The get-started tutorial edits main.go at this exact mount line.
			mainHas:   []string{`site.Register("/", &HomeScreen{}, nil)`, "fwApp.Mount(uihost.New(site))"},
			mainLacks: []string{"SetDefaultLayout", "/interactive", "pingIsland", "WithDB", "battery/auth"}},
		{name: "no_entity", flags: []string{"--no-entity"}, want: minimal,
			mainHas: []string{`site.Register("/", &HomeScreen{}, nil)`}, mainLacks: []string{"SetDefaultLayout", "/interactive"}},
		{name: "no_entity_and_minimal", flags: []string{"--no-entity", "--template=minimal"}, want: minimal},
		{name: "barebones", flags: []string{"--template=barebones"}, want: barebones,
			mainHas:   []string{`"github.com/DonaldMurillo/gofastr/core/router"`, "router.New()", "func getEnv(", `dotenv.LoadAndApply(".env.local", ".env")`},
			mainLacks: []string{"gofastr/framework", "uihost", "WithDB"}},
		{name: "core_alias", flags: []string{"--template=core"}, want: barebones,
			mainHas: []string{"router.New()"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := scaffoldApp(t, append([]string{"app"}, tc.flags...)...)
			want := checkTemplateFiles(t, root, tc.name, tc.want, all)
			checkMainGoMentions(t, root, tc.mainHas, tc.mainLacks)
			checkInitEnv(t, root, want["entities/entities.go"])
			checkGofmtClean(t, root)
			if want["screens.go"] {
				if screens := clitest.ReadFile(t, root, "screens.go"); strings.Contains(screens, "DESIGN.md") {
					t.Errorf("screens.go names DESIGN.md, which no template writes:\n%s", screens)
				}
			}
		})
	}
}

type templateFileSetCase struct {
	name               string
	flags              []string
	want               []string
	mainHas, mainLacks []string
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

func checkMainGoMentions(t *testing.T, root string, has, lacks []string) {
	t.Helper()
	mainGo := clitest.ReadFile(t, root, "main.go")
	for _, s := range has {
		if !strings.Contains(mainGo, s) {
			t.Errorf("main.go missing %q:\n%s", s, mainGo)
		}
	}
	for _, s := range lacks {
		if strings.Contains(mainGo, s) {
			t.Errorf("main.go contains %q:\n%s", s, mainGo)
		}
	}
}

func checkInitEnv(t *testing.T, root string, hasDB bool) {
	t.Helper()
	env := clitest.ReadFile(t, root, ".env")
	if strings.Contains(env, "DATABASE_URL=") != hasDB || strings.Contains(env, "JWT_SECRET=") != hasDB {
		t.Errorf(".env database and secret lines present = %v, want %v:\n%s", !hasDB, hasDB, env)
	}
	if !strings.Contains(env, "PORT=localhost:8080") {
		t.Errorf(".env has no loopback PORT:\n%s", env)
	}
}

const staticMount = `fwApp.Mount(uihost.New(site, uihost.WithStaticDir("static")))`

func wantsUnder(want []string, dir string) bool {
	for _, f := range want {
		if strings.HasPrefix(f, dir+"/") {
			return true
		}
	}
	return false
}

func TestInitLayoutNavMatchesTemplate(t *testing.T) {
	full := clitest.ReadFile(t, scaffoldApp(t, "app"), "layout.go")
	if !strings.Contains(full, `ui.Link(ui.LinkConfig{Href: "/login", Text: "Sign in"})`) {
		t.Errorf("fullstack layout.go has no sign-in link:\n%s", full)
	}
	ui := clitest.ReadFile(t, scaffoldApp(t, "app", "--template=ui"), "layout.go")
	if strings.Contains(ui, "/login") {
		t.Errorf("ui layout.go links to /login, which the ui template does not serve:\n%s", ui)
	}
	screens := clitest.ReadFile(t, scaffoldApp(t, "app", "--template=ui"), "screens.go")
	if strings.Contains(screens, "/login") || strings.Contains(screens, "entities/entities.go") {
		t.Errorf("ui screens.go points at sign-in or entities it does not have:\n%s", screens)
	}
}

func TestInitRejectsUnknownTemplate(t *testing.T) {
	for _, choice := range []string{"bogus", "", "Fullstack"} {
		inPlaceDir(t, "work")
		code, stderr := clitest.CovT_capUsage(t, func() { RunInit([]string{"app", "--template=" + choice}) })
		if code != 2 {
			t.Fatalf("--template=%q exited %d, want 2", choice, code)
		}
		if !strings.Contains(stderr, templateChoices) {
			t.Errorf("--template=%q refusal does not list the templates:\n%s", choice, stderr)
		}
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
		{args: []string{"app", "--no-entity", "--template=ui"}, want: "--no-entity is the same as --template=minimal"},
		{args: []string{"app", "--no-entity", "--template=fullstack"}, want: "--no-entity is the same as --template=minimal"},
		{args: []string{"app", "--template=barebones", "--no-entity"}, want: "--no-entity is the same as --template=minimal"},
		{args: []string{"app", "--template=ui", "--db=postgres"}, want: "--db applies to --template=fullstack only"},
		{args: []string{"app", "--template=minimal", "--db=sqlite"}, want: "--db applies to --template=fullstack only"},
		{args: []string{"app", "--db", "postgres", "--template", "core"}, want: "--db applies to --template=fullstack only"},
		{args: []string{"app", "--no-entity", "--db=postgres"}, want: "--db applies to --template=fullstack only"},
		{args: []string{"app", "--reinit", "--template=ui"}, want: "--reinit refreshes only the onboarding files"},
		{args: []string{"app", "--reinit", "--no-entity"}, want: "--no-entity picks what a new project scaffolds"},
		{args: []string{"app", "--reinit", "--db=postgres"}, want: "--db picks what a new project scaffolds"},
		{args: []string{"app", "--reinit", "--module=example.com/app"}, want: "--module picks what a new project scaffolds"},
	} {
		inPlaceDir(t, "work")
		code, stderr := clitest.CovT_capUsage(t, func() { RunInit(tc.args) })
		if code != 2 {
			t.Errorf("init %q exited %d, want 2", tc.args, code)
		}
		if !strings.Contains(stderr, tc.want) {
			t.Errorf("init %q refusal missing %q:\n%s", tc.args, tc.want, stderr)
		}
		if _, err := os.Stat("app"); err == nil {
			t.Errorf("init %q created the project before refusing it", tc.args)
		}
	}
}

func TestInitTemplateFullstackTakesDB(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=fullstack", "--db=postgres")
	if main := clitest.ReadFile(t, root, "main.go"); !strings.Contains(main, `_ "github.com/lib/pq"`) {
		t.Errorf("--template=fullstack --db=postgres did not wire Postgres:\n%s", main)
	}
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
		inPlaceDir(t, "inplace-app")
		if err := os.WriteFile(tc.present, []byte("// mine\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		code := runInitCode(t, append([]string{"."}, tc.flags...)...)
		if tc.refused {
			if code != 1 {
				t.Errorf("init . %q with %s exited %d, want 1", tc.flags, tc.present, code)
			}
			if got, _ := os.ReadFile(tc.present); string(got) != "// mine\n" {
				t.Errorf("init . %q replaced %s", tc.flags, tc.present)
			}
			continue
		}
		if code != -1 {
			t.Errorf("init . %q with an unrelated %s exited %d", tc.flags, tc.present, code)
		}
		if got, _ := os.ReadFile(tc.present); string(got) != "// mine\n" {
			t.Errorf("init . %q touched %s, which it does not write", tc.flags, tc.present)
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
	for _, want := range []string{"go run .", "go test ./...", "gofastr docs core-packages", "gofastr agents init"} {
		if !strings.Contains(body, want) {
			t.Errorf("barebones AGENTS.md missing %q:\n%s", want, body)
		}
	}
	for _, absent := range []string{".agents/", "DESIGN.md", "CLAUDE.md", "gofastr dev", "gofastr-host", "entities/entities.go"} {
		if strings.Contains(body, absent) {
			t.Errorf("barebones AGENTS.md mentions %q, which a core/ app does not have:\n%s", absent, body)
		}
	}
}

func TestReinitKeepsBarebonesLean(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=barebones")
	agents := clitest.ReadFile(t, root, "AGENTS.md")
	claude := clitest.ReadFile(t, root, "CLAUDE.md")
	if code := runInitCode(t, "app", "--reinit"); code != -1 {
		t.Fatalf("init --reinit on a barebones project exited %d", code)
	}
	for _, f := range []string{".agents", ".claude", "DESIGN.md"} {
		if clitest.FileExists(root, f) {
			t.Errorf("--reinit wrote %s into a barebones project", f)
		}
	}
	if got := clitest.ReadFile(t, root, "AGENTS.md"); got != agents {
		t.Errorf("--reinit changed the stock barebones AGENTS.md:\n%s", got)
	}
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != claude {
		t.Errorf("--reinit changed the stock barebones CLAUDE.md:\n%s", got)
	}

	const mine = "# my notes\n"
	if err := os.WriteFile(filepath.Join(root, "CLAUDE.md"), []byte(mine), 0o644); err != nil {
		t.Fatal(err)
	}
	runInitCode(t, "app", "--reinit")
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != mine {
		t.Errorf("--reinit replaced an edited barebones CLAUDE.md without --force:\n%s", got)
	}
	runInitCode(t, "app", "--reinit", "--force")
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != claude {
		t.Errorf("--reinit --force did not restore the barebones CLAUDE.md:\n%s", got)
	}
	if clitest.FileExists(root, ".agents") || clitest.FileExists(root, ".claude") {
		t.Error("--reinit --force wrote framework onboarding into a barebones project")
	}
}

func TestReinitUpgradesBarebonesOnboarding(t *testing.T) {
	root := scaffoldApp(t, "app", "--template=barebones")
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), agentscmd.BuildAgentsMD(root), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "CLAUDE.md")); err != nil {
		t.Fatal(err)
	}
	if code := runInitCode(t, "app", "--reinit"); code != -1 {
		t.Fatalf("init --reinit exited %d", code)
	}
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != claudeMD {
		t.Errorf("--reinit left CLAUDE.md as %q after the framework AGENTS.md went in", got)
	}
	if !clitest.FileExists(root, ".claude/skills/gofastr-host/SKILL.md") {
		t.Error("--reinit did not write the host skill for a framework project")
	}
	if clitest.FileExists(root, ".agents") {
		t.Error("--reinit wrote .agents/, which no release writes now")
	}
}

func TestInitBarebonesServesOnBarePort(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/")
	root := scaffoldApp(t, "app", "--template=barebones")
	clitest.WriteAddGoMod(t, root, "local/app")
	bin := clitest.TestExecutablePath(filepath.Join(t.TempDir(), "app"))
	build := exec.Command("go", "build", "-mod=mod", "-o", bin, ".")
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("barebones app did not build: %v\n%s", err, out)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
	l.Close()
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("PORT="+port+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "PORT=") {
			env = append(env, kv)
		}
	}
	var stdout bytes.Buffer
	run := exec.Command(bin)
	run.Dir, run.Env, run.Stdout, run.Stderr = root, env, &stdout, &stdout
	if err := run.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = run.Process.Kill(); _ = run.Wait() })

	var body []byte
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		resp, err := http.Get("http://127.0.0.1:" + port + "/api/ping")
		if err != nil {
			continue
		}
		body, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		break
	}
	if !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("GET /api/ping on bare PORT=%s answered %q; output:\n%s", port, body, stdout.String())
	}
	if want := "http://localhost:" + port; !strings.Contains(stdout.String(), want) {
		t.Errorf("startup line does not print %s:\n%s", want, stdout.String())
	}
}
