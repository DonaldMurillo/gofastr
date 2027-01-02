package initcmd

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"golang.org/x/mod/modfile"
)

func TestMain(m *testing.M) { clitest.Main(m) }

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func writeFileMode(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	noErr(t, os.WriteFile(path, []byte(body), mode))
}

func inPlaceDir(t *testing.T, base string) string {
	t.Helper()
	setCLIVersion(t, "dev")
	t.Setenv("GOTOOLCHAIN", "local")
	dir := filepath.Join(t.TempDir(), base)
	noErr(t, os.Mkdir(dir, 0o755))
	clitest.CovT_chdir(t, dir)
	return dir
}

func setCLIVersion(t *testing.T, ver string) {
	t.Helper()
	old := cli.Version
	cli.Version = ver
	t.Cleanup(func() { cli.Version = old })
}

func scaffoldApp(t *testing.T, args ...string) string {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunInit(args) })
	return filepath.Join(dir, args[0])
}

func runInitCode(t *testing.T, args ...string) int {
	t.Helper()
	var code int
	clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, func() { RunInit(args) }) })
	return code
}

func capExitStdout(t *testing.T, fn func()) (string, int) {
	t.Helper()
	var code int
	out := clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, fn) })
	return out, code
}

func assertContainsAll(t *testing.T, label, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%s missing %q:\n%s", label, want, got)
		}
	}
}

func assertLacksAll(t *testing.T, label, got string, bad ...string) {
	t.Helper()
	for _, s := range bad {
		if strings.Contains(got, s) {
			t.Errorf("%s unexpectedly contains %q:\n%s", label, s, got)
		}
	}
}

func parseGoMod(t *testing.T, path string) (*modfile.File, string) {
	t.Helper()
	data := must(os.ReadFile(path))(t)
	return must(modfile.Parse("go.mod", data, nil))(t), string(data)
}

func missingDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "does", "not", "exist")
}

func assertExits(t *testing.T, want int, fn func()) {
	t.Helper()
	if _, code := capExitStdout(t, fn); code != want {
		t.Fatalf("want exit %d got %d", want, code)
	}
}

func checkGoLines(t *testing.T, name, mod string) {
	t.Helper()
	if want := "\ngo " + frameworkGoDirective + "\n"; !strings.Contains(mod, want) {
		t.Errorf("%s has no %q line; update the init constants:\n%s", name, strings.TrimSpace(want), mod)
	}
	toolchain := "\ntoolchain " + frameworkToolchain + "\n"
	if frameworkToolchain == "go"+frameworkGoDirective {
		if strings.Contains(mod, "\ntoolchain ") {
			t.Errorf("%s carries a toolchain line that repeats the go line:\n%s", name, mod)
		}
	} else if !strings.Contains(mod, toolchain) {
		t.Errorf("%s has no %q line; update the init constants:\n%s", name, strings.TrimSpace(toolchain), mod)
	}
}

func generateUISources(t *testing.T, tmpl initTemplate) (mainBody, homeBody, shell string) {
	t.Helper()
	projectDir := filepath.Join(t.TempDir(), "demo")
	noErr(t, os.Mkdir(projectDir, 0o755))
	writeMainGo(projectDir, "app", "example.com/demo", tmpl, "sqlite", "file:demo.db")
	writeScreensGo(projectDir, "app", tmpl)
	if tmpl.hasLayout() {
		writeLayoutGo(projectDir, tmpl)
		shell = clitest.ReadFile(t, projectDir, "layout.go")
	}
	return clitest.ReadFile(t, projectDir, "main.go"), clitest.ReadFile(t, projectDir, "screens.go"), shell
}

func TestRunInitFullProject(t *testing.T) {
	root := scaffoldApp(t, "myapp")
	for _, rel := range []string{
		"main.go", "screens.go", "entities/entities.go", ".env", ".gitignore", "AGENTS.md", "CLAUDE.md", "go.mod",
	} {
		if !clitest.FileExists(root, rel) {
			t.Errorf("missing %s", rel)
		}
	}
	if clitest.FileExists(root, "screens/styles.go") {
		t.Fatalf("generated app must not contain screens/styles.go")
	}
	assertContainsAll(t, "generated main.go", clitest.ReadFile(t, root, "main.go"),
		`uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"`,
		`app.NewApp("myapp").WithTheme(uitheme.Default())`,
	)
}

func TestRunInitPinsFrameworkToCLIRelease(t *testing.T) {
	setCLIVersion(t, "0.39.1")
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	out := clitest.CovT_capStdout(t, func() { RunInit([]string{"pinned"}) })
	mod := clitest.ReadFile(t, filepath.Join(dir, "pinned"), "go.mod")
	assertContainsAll(t, "pinned go.mod", mod, "github.com/DonaldMurillo/gofastr v0.39.1")
	assertContainsAll(t, "init output", out, "matching this CLI")
}

func TestInitGoModNamesFrameworkGo(t *testing.T) {
	root := scaffoldApp(t, "golined", "--no-entity")
	checkGoLines(t, "scaffold go.mod", clitest.ReadFile(t, root, "go.mod"))
}

func TestInitReleaseWithoutGoModExits(t *testing.T) {
	setCLIVersion(t, "0.39.1")
	clitest.CovT_chdir(t, t.TempDir())
	assertExits(t, 1, func() { RunInit([]string{"nomod", "--no-entity", "--module=bad path"}) })
}

func TestFrameworkGoMatchesGoMod(t *testing.T) {
	mod := string(must(os.ReadFile(filepath.Join("..", "..", "..", "..", "go.mod")))(t))
	checkGoLines(t, "go.mod", mod)
}

func TestRunInitNoNameExits(t *testing.T) {
	assertExits(t, 2, func() { RunInit(nil) })
}

func TestRunInitBadNameExits(t *testing.T) {
	assertExits(t, 1, func() { RunInit([]string{"Bad Name!"}) })
}

func TestRunInitExistingDirExits(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	noErr(t, os.Mkdir(filepath.Join(dir, "dup"), 0o755))
	assertExits(t, 1, func() { RunInit([]string{"dup"}) })
}

func TestRunInitEmptyModuleExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	assertExits(t, 1, func() { RunInit([]string{"app", "--module="}) })
}

func checkValidateNames(t *testing.T, good, bad []string, badSubstr string) {
	t.Helper()
	for _, n := range good {
		if err := validateProjectName(n); err != nil {
			t.Errorf("validateProjectName(%q) = %v, want nil", n, err)
		}
	}
	for _, n := range bad {
		err := validateProjectName(n)
		if err == nil || (badSubstr != "" && !strings.Contains(err.Error(), badSubstr)) {
			t.Errorf("validateProjectName(%q) = %v, want error containing %q", n, err, badSubstr)
		}
	}
}

func TestValidateProjectName(t *testing.T) {
	t.Parallel()
	checkValidateNames(t,
		[]string{".", "myapp", "my-blog-app", "a1_b2"},
		[]string{"", "Bad", "with space", "-lead", "_lead", "name!"}, "",
	)
}

func TestInitRefusesWindowsDeviceNames(t *testing.T) {
	t.Parallel()
	checkValidateNames(t,
		[]string{"console", "com10", "coma", "auxapp", "lpt"},
		[]string{"con", "prn", "aux", "nul", "com1", "com9", "lpt1", "lpt9"}, "",
	)
}

func TestProjectNameWindowsDevices(t *testing.T) {
	t.Parallel()
	checkValidateNames(t,
		[]string{"console", "null", "auxiliary", "com10", "lpt10", "con-app", "app_nul", "."},
		[]string{"con", "prn", "aux", "nul", "com0", "com1", "com2", "com3", "com4", "com5", "com6", "com7", "com8", "com9", "lpt0", "lpt1", "lpt2", "lpt3", "lpt4", "lpt5", "lpt6", "lpt7", "lpt8", "lpt9"},
		"reserved",
	)
}

func TestClaudeMDWrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	noErr(t, writeCLAUDEmd(dir, []byte(claudeMD)))
	if !clitest.FileExists(dir, "CLAUDE.md") {
		t.Fatal("CLAUDE.md not written")
	}
}

func TestRunReinitFreshAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_capStdout(t, func() { runReinit(dir, false) })
	for _, f := range []string{"AGENTS.md", "CLAUDE.md", ".claude/skills/gofastr-host/SKILL.md"} {
		if !clitest.FileExists(dir, f) {
			t.Errorf("reinit did not create %s", f)
		}
	}
	for _, f := range []string{"DESIGN.md", ".agents"} {
		if _, err := os.Lstat(filepath.Join(dir, f)); err == nil {
			t.Errorf("reinit created %s, which no release writes now", f)
		}
	}
	before := clitest.ReadFile(t, dir, "CLAUDE.md")
	out := clitest.CovT_capStdout(t, func() { runReinit(dir, false) })
	assertContainsAll(t, "second reinit", out, "CLAUDE.md already up to date")
	if after := clitest.ReadFile(t, dir, "CLAUDE.md"); !bytes.Equal([]byte(after), []byte(before)) {
		t.Errorf("second reinit changed CLAUDE.md: %q -> %q", before, after)
	}
}

func TestRunReinitLeavesDesignMD(t *testing.T) {
	dir := t.TempDir()
	const custom = "# Product-specific direction\n\nKeep this exact composition decision.\n"
	writeFileMode(t, filepath.Join(dir, "DESIGN.md"), custom, 0o644)
	clitest.CovT_capStdout(t, func() { runReinit(dir, true) })
	if got := clitest.ReadFile(t, dir, "DESIGN.md"); got != custom {
		t.Fatalf("reinit must leave DESIGN.md alone; got:\n%s", got)
	}
}

func TestRunReinitModifiedClaude(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_capStdout(t, func() { runReinit(dir, false) })
	writeFileMode(t, filepath.Join(dir, "CLAUDE.md"), "# my own edits\n", 0o644)
	clitest.CovT_capStdout(t, func() { runReinit(dir, false) })
	assertContainsAll(t, "preserved CLAUDE.md", clitest.ReadFile(t, dir, "CLAUDE.md"), "my own edits")
	clitest.CovT_capStdout(t, func() { runReinit(dir, true) })
	assertLacksAll(t, "overwritten CLAUDE.md", clitest.ReadFile(t, dir, "CLAUDE.md"), "my own edits")
}

func TestRunInitReinitFlag(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	clitest.CovT_capStdout(t, func() { RunInit([]string{".", "--reinit"}) })
	if !clitest.FileExists(dir, "AGENTS.md") {
		t.Fatal("reinit via runInit did not create AGENTS.md")
	}
}

func TestRunInitPostgresWithEntities(t *testing.T) {
	root := scaffoldApp(t, "pg", "--db=postgres")
	main := clitest.ReadFile(t, root, "main.go")
	if !strings.Contains(main, "postgres") && !strings.Contains(main, "pq") && !strings.Contains(main, "pgx") {
		t.Fatalf("postgres main.go should reference a pg driver:\n%s", main[:200])
	}
}

func TestWriteMainGoWriteFailureExits(t *testing.T) {
	assertExits(t, 1, func() { writeMainGo(missingDir(t), "app", "m", templateFullstack, "sqlite", "file:x.db") })
}

func TestWriteIsolationConfigWriteFailureExits(t *testing.T) {
	assertExits(t, 1, func() { writeSettingsFile(missingDir(t), "sqlite") })
}

func TestWriteScreensGoWriteFailureExits(t *testing.T) {
	assertExits(t, 1, func() { writeScreensGo(missingDir(t), "app", templateMinimal) })
}

func TestWriteEntitiesGoWriteFailureExits(t *testing.T) {
	assertExits(t, 1, func() { writeEntitiesGo(missingDir(t)) })
}

func TestWriteCLAUDEmdFailure(t *testing.T) {
	t.Parallel()
	if err := writeCLAUDEmd(missingDir(t), []byte(claudeMD)); err == nil {
		t.Fatal("writeCLAUDEmd should fail for missing parent dir")
	}
}

func TestRunReinitWriteFailureExits(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blk")
	writeFileMode(t, blocker, "x", 0o644)
	assertExits(t, 1, func() { runReinit(blocker, false) })
}

func TestWriteScreensGoNoEntityVsEntity(t *testing.T) {
	for _, tmpl := range []initTemplate{templateMinimal, templateUI, templateFullstack} {
		dir := t.TempDir()
		clitest.CovT_capStdout(t, func() { writeScreensGo(dir, "app", tmpl) })
		src := clitest.ReadFile(t, dir, "screens.go")
		assertContainsAll(t, string(tmpl), src, `Code:     "gofastr docs get-started\ngofastr new component\ngofastr verify",`)
		hasHint := strings.Contains(src, "entities/entities.go") && strings.Contains(src, "/posts")
		if hasHint != (tmpl == templateFullstack) {
			t.Errorf("%s: entity hint present = %v, want it only in fullstack:\n%s", tmpl, hasHint, src)
		}
	}
}

func TestInitGeneratedMainUsesIsolationHelpers(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	noErr(t, os.Mkdir("demo", 0o755))
	writeMainGo("demo", "app", "example.com/demo", templateFullstack, "sqlite", "file:demo.db")
	assertContainsAll(t, "generated main.go", clitest.ReadFile(t, "demo", "main.go"),
		`"github.com/DonaldMurillo/gofastr/framework/isolation"`,
		`runtimeIsolation, err := isolation.Resolve(".")`,
		`dsn := getEnv("DATABASE_URL", "file:demo.db")`,
		`runtimeIsolation.Database("sqlite3", dsn)`,
		`runtimeIsolation.Addr(getEnv("PORT", "localhost:8080"))`,
	)
}

func TestInitSQLiteDriverAgreesEndToEnd(t *testing.T) {
	t.Parallel()
	for _, dbDriver := range []string{"sqlite", "sqlite3"} {
		t.Run(dbDriver, func(t *testing.T) {
			projectDir := filepath.Join(t.TempDir(), "app")
			noErr(t, os.Mkdir(projectDir, 0o755))
			writeMainGo(projectDir, "app", "example.com/app", templateFullstack, dbDriver, "file:app.db")
			assertContainsAll(t, "dbDriver="+dbDriver, clitest.ReadFile(t, projectDir, "main.go"),
				`runtimeIsolation.Database("sqlite3",`,
				`_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"`,
				`framework.WithMigrations(entities.RegisterMigrations)`,
				`framework.MainFunc(buildApp)`,
				`return fwApp, addr, nil`,
			)
		})
	}
}

func TestInitGeneratedUIIsFrameworkComposed(t *testing.T) {
	for _, tmpl := range []initTemplate{templateMinimal, templateUI, templateFullstack} {
		t.Run(string(tmpl), func(t *testing.T) {
			mainBody, homeBody, shell := generateUISources(t, tmpl)
			assertLacksAll(t, string(tmpl), mainBody+"\n"+homeBody+"\n"+shell,
				"WithCustomCSS", "CreateStyleSheet", "style.NewStyleSheet", "render.Tag(",
			)
			assertContainsAll(t, string(tmpl), homeBody+shell,
				"ui.Container", "ui.Stack", "ui.PageHeader", "ui.Section",
			)
		})
	}
}

func TestInitIsolationConfigOmitsDecorativeStrategy(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	noErr(t, os.Mkdir("demo", 0o755))
	writeSettingsFile("demo", "sqlite")
	assertLacksAll(t, "gofastr.settings.yml", clitest.ReadFile(t, "demo", "gofastr.settings.yml"),
		"strategy: path", "strategy: offset",
	)
}

func TestRunInitGeneratesBuildableApp(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/")
	root := scaffoldApp(t, "myapp")
	clitest.WriteAddGoMod(t, root, "local/myapp")
	clitest.BuildGenerated(t, root)
}

func TestInitDoesNotCollideWithAppSpecFilename(t *testing.T) {
	root := scaffoldApp(t, "myapp")
	if clitest.FileExists(root, "gofastr.yml") {
		t.Fatal("init wrote gofastr.yml — that filename belongs to the app spec")
	}
	if !clitest.FileExists(root, "gofastr.settings.yml") {
		t.Fatal("init did not write gofastr.settings.yml")
	}
	bpPath := filepath.Join(root, "gofastr.yml")
	writeFileMode(t, bpPath, "app:\n  name: Myapp\n  module: example.com/myapp\n", 0o644)
	if _, err := appspec.LoadAppSpec(bpPath); err != nil {
		t.Fatalf("user app spec at gofastr.yml did not validate after init: %v", err)
	}
}

func TestInitRejectsUnknownDBDriver(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	var code int
	out := clitest.CovT_capStderr(t, func() {
		code = clitest.CovT_capExit(t, func() { RunInit([]string{"app", "--db=mysql"}) })
	})
	if code != 1 {
		t.Fatalf("unknown --db=mysql should exit 1, got %d", code)
	}
	assertContainsAll(t, "stderr", strings.ToLower(out), "sqlite", "postgres")
	if clitest.FileExists(dir, "app/main.go") {
		t.Fatal("unknown --db should not have created the project")
	}
}

func TestInitAcceptsDBDriverAliases(t *testing.T) {
	for _, tc := range []struct{ flag, want string }{
		{"--db=sqlite", `runtimeIsolation.Database("sqlite3",`},
		{"--db=sqlite3", `runtimeIsolation.Database("sqlite3",`},
		{"--db=postgres", "lib/pq"},
		{"--db=postgresql", "lib/pq"},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			root := scaffoldApp(t, "app", tc.flag)
			assertContainsAll(t, tc.flag, clitest.ReadFile(t, root, "main.go"), "tracing.OpenDB(driver", tc.want)
		})
	}
}

func TestInitScaffoldsWithConfigFirst(t *testing.T) {
	for _, args := range [][]string{{"app"}, {"app", "--no-entity"}} {
		root := scaffoldApp(t, args...)
		main := clitest.ReadFile(t, root, "main.go")
		cfg := strings.Index(main, "framework.WithConfig(")
		if cfg < 0 {
			t.Fatalf("%v: scaffolded main.go has no WithConfig", args)
		}
		if db := strings.Index(main, "framework.WithDB("); db >= 0 && db < cfg {
			t.Errorf("%v: WithDB at byte %d precedes WithConfig at %d", args, db, cfg)
		}
	}
}

func TestInitEntitiesReadByGenerators(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	noErr(t, os.Mkdir("entities", 0o755))
	writeEntitiesGo(".")
	decls := must(appgen.PackReadEntities("."))(t)
	if len(decls) != 1 || decls[0].Name != "posts" {
		t.Fatalf("generators read %d entities from the init scaffold, want [posts]: %+v", len(decls), decls)
	}
}

var jwtSecretLine = regexp.MustCompile(`(?m)^JWT_SECRET=([0-9a-f]{64})$`)

func TestInitWiresAuthAndAPIPrefix(t *testing.T) {
	root := scaffoldApp(t, "authapp")
	mainGo := clitest.ReadFile(t, root, "main.go")
	assertContainsAll(t, "main.go", mainGo,
		`framework.WithAPIPrefix("/api")`, `auth.NewEntityUserStore(db, "auth_users")`,
		`auth.NewEntitySessionStore(db, "auth_sessions")`, `auth.NewCorePlugin()`,
		`authMgr.Init(fwApp)`, `auth.SessionMiddleware(authMgr)`, `os.Getenv("JWT_SECRET")`,
		`DevMode:      dev.Enabled(),`, `site.Register("/login", &LoginScreen{}, nil)`,
		`site.Register("/register", &RegisterScreen{}, nil)`,
	)
	env := clitest.ReadFile(t, root, ".env")
	m := jwtSecretLine.FindStringSubmatch(env)
	if m == nil {
		t.Fatalf(".env must carry a 32-byte hex JWT_SECRET:\n%s", env)
	}
	assertLacksAll(t, "main.go secret", mainGo, m[1])
	assertLacksAll(t, ".env dev mode", env, "APP_ENV", "GOFASTR_DEV")
	filepermtest.AssertOwnerOnly(t, filepath.Join(root, ".env"), 0o600)
	other := jwtSecretLine.FindStringSubmatch(clitest.ReadFile(t, scaffoldApp(t, "authapp2"), ".env"))
	if other == nil || other[1] == m[1] {
		t.Error("each scaffold must mint its own JWT secret")
	}
	screens := clitest.ReadFile(t, root, "screens_auth.go")
	assertContainsAll(t, "screens_auth.go", screens,
		"type LoginScreen struct", "type RegisterScreen struct",
		`Action: "/auth/login"`, `Action: "/auth/register"`, `Value: "/login?registered=1"`,
		`next := q.Get("next")`, "Notice:", "func authError(ctx context.Context) render.HTML",
	)
	assertLacksAll(t, "screens_auth.go", screens, "already registered")
	assertContainsAll(t, "screens.go", clitest.ReadFile(t, root, "screens.go"), `Href: "/login"`, `Href: "/register"`, "/api/posts")
}

func TestInitNoEntitySkipsAuth(t *testing.T) {
	root := scaffoldApp(t, "uionly", "--no-entity")
	if clitest.FileExists(root, "screens_auth.go") {
		t.Error("--no-entity has no database for auth: screens_auth.go must not exist")
	}
	assertLacksAll(t, "main.go", clitest.ReadFile(t, root, "main.go"), "battery/auth", `framework.WithAPIPrefix(`, "LoginScreen")
	assertLacksAll(t, ".env", clitest.ReadFile(t, root, ".env"), "JWT_SECRET")
}

func TestInitRefusesTrackedEnv(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", ".")
	const original = "DATABASE_URL=postgres://keep-me\n"
	writeFileMode(t, ".env", original, 0o600)
	git("add", ".env")
	out, code := capExitStdout(t, func() { RunInit([]string{"."}) })
	if code != 1 {
		t.Fatalf("init . over a tracked .env exited %d, want 1:\n%s", code, out)
	}
	assertContainsAll(t, "refusal", out, "git rm --cached .env")
	if clitest.ReadFile(t, dir, ".env") != original {
		t.Error("tracked .env was rewritten")
	}
	if clitest.FileExists(dir, "main.go") {
		t.Error("init wrote main.go before refusing")
	}
}

func TestInitGoDirectives(t *testing.T) {
	want, _ := parseGoMod(t, filepath.Join("..", "..", "..", "..", "go.mod"))
	t.Setenv("GOTOOLCHAIN", "local")
	for _, release := range []string{"dev", "0.88.1"} {
		t.Run(release, func(t *testing.T) {
			setCLIVersion(t, release)
			root := scaffoldApp(t, "app", "--no-entity")
			got, data := parseGoMod(t, filepath.Join(root, "go.mod"))
			if got.Go == nil || got.Go.Version != want.Go.Version {
				t.Errorf("scaffold must use release go %s:\n%s", want.Go.Version, data)
			}
			if (got.Toolchain == nil) != (want.Toolchain == nil) || (want.Toolchain != nil && got.Toolchain.Name != want.Toolchain.Name) {
				t.Errorf("scaffold toolchain line must match the release go.mod's:\n%s", data)
			}
			if release != "dev" && (len(got.Require) != 1 || got.Require[0].Mod.Path != project.GofastrModule || got.Require[0].Mod.Version != "v"+release) {
				t.Errorf("scaffold lost release pin:\n%s", data)
			}
		})
	}
}

func runExistingGoModInit(t *testing.T, initial string) (*modfile.File, string) {
	t.Helper()
	setCLIVersion(t, "dev")
	t.Setenv("GOTOOLCHAIN", "local")
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	writeFileMode(t, "go.mod", initial, 0o644)
	clitest.CovT_capStdout(t, func() { RunInit([]string{".", "--module=local/existing", "--no-entity"}) })
	return parseGoMod(t, filepath.Join(dir, "go.mod"))
}

func TestInitKeepsHigherExistingGoRequirements(t *testing.T) {
	for _, toolchain := range []string{"go1.27.6", "default"} {
		t.Run(toolchain, func(t *testing.T) {
			initial := "module local/existing\n\ngo 1.27.5\n\ntoolchain " + toolchain + "\n\nrequire example.com/existing v1.0.0\n"
			mod, data := runExistingGoModInit(t, initial)
			if mod.Go.Version != "1.27.5" || mod.Toolchain == nil || mod.Toolchain.Name != toolchain {
				t.Fatalf("init . changed existing Go requirements:\n%s", data)
			}
			if len(mod.Require) != 1 || mod.Require[0].Mod.Path != "example.com/existing" {
				t.Fatalf("init . lost an existing dependency:\n%s", data)
			}
		})
	}
}

func TestInitKeepsGoAboveFloor(t *testing.T) {
	mod, data := runExistingGoModInit(t, "module local/existing\n\ngo 1.99.0\n")
	if mod.Go.Version != "1.99.0" || mod.Toolchain != nil {
		t.Fatalf("go.mod = go %s, toolchain %v; want go 1.99.0 and no toolchain:\n%s", mod.Go.Version, mod.Toolchain, data)
	}
}

func TestInitRaisesGoBelowFloor(t *testing.T) {
	mod, data := runExistingGoModInit(t, "module local/existing\n\ngo 1.27.2\n\ntoolchain go1.27.2\n")
	if mod.Go.Version != frameworkGoDirective || mod.Toolchain != nil {
		t.Fatalf("go.mod = go %s, toolchain %v; want go %s and no toolchain:\n%s", mod.Go.Version, mod.Toolchain, frameworkGoDirective, data)
	}
}

func TestScaffoldGoRequirementsToolchainMeetsHigherMinimum(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFileMode(t, filepath.Join(dir, "go.mod"), "module local/future\n\ngo 1.99.0\n", 0o644)
	minimum, preferred, err := scaffoldGoRequirements(dir)
	noErr(t, err)
	if minimum != "1.99.0" || preferred != "go1.99.0" {
		t.Fatalf("requirements = %q, %q; want future minimum and matching toolchain", minimum, preferred)
	}
}

const initDotPrecious = "precious user content\n"

func initDotSymlink(t *testing.T, target, link string) {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(link), 0o755))
	err := os.Symlink(target, link)
	if err != nil && runtime.GOOS == "windows" {
		t.Skipf("symlinks unavailable: %v", err)
	}
	noErr(t, err)
}

func assertUnchangedFiles(t *testing.T, files map[string]string) {
	t.Helper()
	for name, want := range files {
		if got, err := os.ReadFile(name); err != nil || string(got) != want {
			t.Errorf("refused init changed %s (%v)", name, err)
		}
	}
}

func initRefusesLinkedOut(t *testing.T, linked string) {
	inPlaceDir(t, "preflight-app")
	originals := map[string]string{".env": "DATABASE_URL=file:keep.db\nJWT_SECRET=keep\n", "main.go": "package main\n"}
	for name, body := range originals {
		writeFileMode(t, name, body, 0o600)
	}
	victim := filepath.Join(t.TempDir(), "victim.md")
	writeFileMode(t, victim, "outside\n", 0o600)
	initDotSymlink(t, victim, linked)
	if code := runInitCode(t, ".", "--force", "--no-entity"); code != 1 {
		t.Fatalf("refused init exit = %d, want 1", code)
	}
	assertUnchangedFiles(t, originals)
	if got, err := os.ReadFile(victim); err != nil || string(got) != "outside\n" {
		t.Errorf("init wrote through %s to outside file (%v)", linked, err)
	}
}

func TestInitChecksAgentPathsBeforeWrites(t *testing.T) {
	inPlaceDir(t, "preflight-app")
	originals := map[string]string{".env": "DATABASE_URL=file:keep.db\nJWT_SECRET=keep\n", "main.go": "package main\n", "AGENTS.md": "My instructions\n"}
	for name, body := range originals {
		writeFileMode(t, name, body, 0o600)
	}
	initDotSymlink(t, t.TempDir(), ".claude")
	if code := runInitCode(t, ".", "--force", "--no-entity"); code != 1 {
		t.Fatalf("refused init exit = %d, want 1", code)
	}
	assertUnchangedFiles(t, originals)
}

func TestInitChecksAgentsAndClaudeBeforeWrites(t *testing.T) {
	for _, linked := range []string{"AGENTS.md", "CLAUDE.md"} {
		t.Run(linked, func(t *testing.T) { initRefusesLinkedOut(t, linked) })
	}
}

func TestInitBarebonesSkipsSkillPreflight(t *testing.T) {
	inPlaceDir(t, "barebones-app")
	out := t.TempDir()
	initDotSymlink(t, out, ".claude")
	if code := runInitCode(t, ".", "--template=barebones"); code != -1 {
		t.Fatalf("barebones init with .claude linked out exited %d", code)
	}
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("barebones init wrote into linked .claude: %v", ents)
	}
}

func TestInitMainGoNeverInlinesDSN(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	if code := clitest.CovT_capExit(t, func() { RunInit([]string{"demo", "--db=postgres"}) }); code == 1 {
		t.Fatal("runInit postgres scaffold exited 1")
	}
	mainGo := clitest.ReadFile(t, filepath.Join(dir, "demo"), "main.go")
	assertLacksAll(t, "SECURITY [init-dsn] main.go", mainGo, "postgres://user:password@")
	assertContainsAll(t, "main.go", mainGo, `getEnv("DATABASE_URL"`, "DATABASE_URL is not set")
	assertContainsAll(t, ".env", clitest.ReadFile(t, filepath.Join(dir, "demo"), ".env"), "DATABASE_URL=postgres://user:password@localhost:5432/demo")

	sqlite := t.TempDir()
	clitest.CovT_chdir(t, sqlite)
	if code := clitest.CovT_capExit(t, func() { RunInit([]string{"lite"}) }); code == 1 {
		t.Fatal("runInit sqlite scaffold failed")
	}
	assertContainsAll(t, "sqlite main.go", clitest.ReadFile(t, filepath.Join(sqlite, "lite"), "main.go"), `getEnv("DATABASE_URL", "file:lite.db")`)
}

func TestEnvFileIsOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	for _, tc := range []struct {
		name    string
		preMode os.FileMode
	}{
		{"new file", 0},
		{"pre-existing world-readable", 0o644},
		{"pre-existing group-writable", 0o664},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), ".env")
			if tc.preMode != 0 {
				writeFileMode(t, path, "STALE=1\n", tc.preMode)
				noErr(t, os.Chmod(path, tc.preMode))
			}
			noErr(t, writeEnvFile(filepath.Dir(path), "GOFASTR_SECRET=shhh\n"))
			info := must(os.Stat(path))(t)
			if got := info.Mode().Perm(); got&0o077 != 0 {
				t.Errorf("SECURITY: .env is %04o — readable beyond its owner", got)
			}
			if string(must(os.ReadFile(path))(t)) != "GOFASTR_SECRET=shhh\n" {
				t.Error("unexpected .env content")
			}
		})
	}
}

func TestInitRewritesReplaceWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	env, gi, cfg := filepath.Join(dir, ".env"), filepath.Join(dir, "main.go"), filepath.Join(dir, settings.FileName)
	for _, p := range []string{env, gi, cfg} {
		writeFileMode(t, p, "old", 0o600)
	}
	filepermtest.AssertReplacesWhole(t, env, func() error { return writeEnvFile(dir, "NEW=1\n") })
	filepermtest.AssertReplacesWhole(t, gi, func() error { return writeScaffoldFile(dir, "main.go", []byte("package main\n")) })
	filepermtest.AssertReplacesWhole(t, cfg, func() error { writeSettingsFile(dir, "sqlite"); return nil })
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(gi); fi.Mode().Perm() != 0o600 {
			t.Fatalf("main.go mode %v, want 0600 kept", fi.Mode().Perm())
		}
	}
}

func TestInitDotSecretFilesRefuseAnySymlink(t *testing.T) {
	for _, name := range []string{".env", settings.FileName} {
		for _, tc := range []struct {
			label          string
			inside, exists bool
		}{
			{"existing in-project target", true, true},
			{"dangling in-project target", true, false},
			{"existing out-of-project target", false, true},
			{"dangling out-of-project target", false, false},
		} {
			t.Run(name+" "+tc.label, func(t *testing.T) {
				checkSecretFileSymlink(t, name, tc.inside, tc.exists)
			})
		}
	}
}

func checkSecretFileSymlink(t *testing.T, name string, inside, exists bool) {
	t.Helper()
	const robots = "User-agent: *\nDisallow:\n"
	dir := inPlaceDir(t, "app")
	target := filepath.Join(t.TempDir(), "robots.txt")
	linkTo := target
	if inside {
		noErr(t, os.MkdirAll(filepath.Join(dir, "static"), 0o755))
		target, linkTo = filepath.Join(dir, "static", "robots.txt"), filepath.Join("static", "robots.txt")
	}
	if exists {
		writeFileMode(t, target, robots, 0o644)
	}
	initDotSymlink(t, linkTo, filepath.Join(dir, name))
	if code := runInitCode(t, ".", "--force"); code != 1 {
		t.Errorf("SECURITY: [init-secret-link] init . --force with %s -> %s exited %d, want 1", name, linkTo, code)
	}
	got, err := os.ReadFile(target)
	if (exists && (err != nil || string(got) != robots)) || (!exists && err == nil) {
		t.Errorf("SECURITY: [init-secret-link] target %s modified: %.80q, %v", linkTo, got, err)
	}
	if fi, err := os.Lstat(filepath.Join(dir, name)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("%s is no longer a symlink (%v, %v)", name, fi, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "main.go")); err == nil {
		t.Errorf("init . wrote main.go before refusing %s link", name)
	}
}

func TestInitDotForceReplacesRegularSecretFiles(t *testing.T) {
	dir := inPlaceDir(t, "app")
	for _, name := range []string{".env", settings.FileName} {
		writeFileMode(t, filepath.Join(dir, name), "OLD=1\n", 0o644)
	}
	if code := runInitCode(t, ".", "--force"); code != -1 {
		t.Fatalf("init . --force over regular files exited %d", code)
	}
	assertContainsAll(t, ".env", clitest.ReadFile(t, dir, ".env"), "JWT_SECRET=")
	for _, name := range []string{".env", settings.FileName} {
		p := filepath.Join(dir, name)
		fi, err := os.Lstat(p)
		if err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s: %v, %v; want regular file", name, fi, err)
			continue
		}
		filepermtest.AssertOwnerOnly(t, p, 0o600)
	}
}

func TestInitDotStaysInsideTheProject(t *testing.T) {
	for _, f := range []struct {
		name  string
		force bool
	}{
		{".gitignore", false}, {"main.go", true}, {"screens.go", true}, {"layout.go", true},
		{"screens_auth.go", true}, {"AGENTS.md", true}, {"CLAUDE.md", true}, {".env", true},
		{"gofastr.settings.yml", true}, {"entities/entities.go", true}, {"go.mod", false},
	} {
		args := []string{"."}
		if f.force {
			args = append(args, "--force")
		}
		t.Run(f.name+" linked out", func(t *testing.T) { initDotFileLinkedOut(t, f.name, args) })
		t.Run(f.name+" dangling out", func(t *testing.T) { initDotFileDanglingOut(t, f.name, args) })
	}
	for _, d := range []string{"static", "migrations", "entities"} {
		t.Run(d+"/ linked out", func(t *testing.T) { initDotDirLinkedOut(t, d) })
	}
	t.Run("links inside the project are followed", initDotFollowsInProjectLinks)
}

func initDotFileLinkedOut(t *testing.T, name string, args []string) {
	dir := inPlaceDir(t, "app")
	victim := filepath.Join(t.TempDir(), "victim")
	writeFileMode(t, victim, initDotPrecious, 0o644)
	initDotSymlink(t, victim, filepath.Join(dir, filepath.FromSlash(name)))
	runInitCode(t, args...)
	if got, err := os.ReadFile(victim); err != nil || string(got) != initDotPrecious {
		t.Errorf("SECURITY: [init-symlink-escape] init . rewrote %s target: %.80q, %v", name, got, err)
	}
}

func initDotFileDanglingOut(t *testing.T, name string, args []string) {
	dir := inPlaceDir(t, "app")
	target := filepath.Join(t.TempDir(), "created")
	initDotSymlink(t, target, filepath.Join(dir, filepath.FromSlash(name)))
	runInitCode(t, args...)
	if _, err := os.Lstat(target); err == nil {
		t.Errorf("SECURITY: [init-symlink-escape] init . created %s target through dangling link", name)
	}
}

func initDotDirLinkedOut(t *testing.T, d string) {
	dir := inPlaceDir(t, "app")
	out := t.TempDir()
	initDotSymlink(t, out, filepath.Join(dir, d))
	runInitCode(t, ".")
	if ents, _ := os.ReadDir(out); len(ents) != 0 {
		t.Errorf("SECURITY: [init-symlink-escape] init . created files through %s/: %v", d, ents)
	}
}

func initDotFollowsInProjectLinks(t *testing.T) {
	dir := inPlaceDir(t, "app")
	noErr(t, os.MkdirAll(filepath.Join(dir, "config", "assets"), 0o755))
	writeFileMode(t, filepath.Join(dir, "config", "gitignore"), "node_modules/\n", 0o644)
	initDotSymlink(t, filepath.Join("config", "gitignore"), filepath.Join(dir, ".gitignore"))
	initDotSymlink(t, filepath.Join("config", "assets"), filepath.Join(dir, "static"))
	if code := runInitCode(t, ".", "--no-entity"); code != -1 {
		t.Fatalf("init . with in-project links exited %d", code)
	}
	got := clitest.ReadFile(t, dir, "config/gitignore")
	if !strings.HasPrefix(got, "node_modules/\n") || !strings.Contains(got, "\n.env\n") {
		t.Errorf("in-project .gitignore target not merged: %q", got)
	}
	if fi, err := os.Lstat(filepath.Join(dir, ".gitignore")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("in-project .gitignore link replaced: %v, %v", fi, err)
	}
	if !clitest.FileExists(dir, "config/assets/.gitkeep") {
		t.Error("static/.gitkeep did not land in the in-project link's target")
	}
}

type linkSurface struct {
	name, link string
	dir        bool
	write      func(string) error
}

func TestOnboardingWritersRefuseLinksOutOfTheProject(t *testing.T) {
	surfaces := []linkSurface{
		{"agents skill leaf", ".claude/skills/gofastr-host/SKILL.md", false, func(p string) error { return agentscmd.WriteHostSkill(p, true) }},
		{"agents skill parent", ".claude", true, func(p string) error { return agentscmd.WriteHostSkill(p, true) }},
		{"scaffold file", "main.go", false, func(p string) error { return writeScaffoldFile(p, "main.go", []byte("package main\n")) }},
		{"scaffold under a linked dir", "static", true, func(p string) error { return writeScaffoldFile(p, filepath.Join("static", ".gitkeep"), nil) }},
		{".env", ".env", false, func(p string) error { return writeEnvFile(p, "JWT_SECRET=s3cret\n") }},
		{".gitignore", ".gitignore", false, func(p string) error { return writeGitignore(p, ".env\n") }},
		{"settings file", settings.FileName, false, func(p string) error { return exitAsError(t, func() { writeSettingsFile(p, "") }) }},
	}
	for _, s := range surfaces {
		t.Run(s.name, func(t *testing.T) { checkWriterRefusesLink(t, s, false) })
		t.Run(s.name+" (dangling)", func(t *testing.T) { checkWriterRefusesLink(t, s, true) })
	}
}

func checkWriterRefusesLink(t *testing.T, s linkSurface, dangling bool) {
	base := t.TempDir()
	proj, outside := filepath.Join(base, "proj"), filepath.Join(base, "outside")
	noErr(t, os.MkdirAll(proj, 0o755))
	noErr(t, os.MkdirAll(outside, 0o755))
	target := filepath.Join(outside, "victim")
	if !dangling {
		if s.dir {
			noErr(t, os.Mkdir(target, 0o755))
		} else {
			writeFileMode(t, target, initDotPrecious, 0o644)
		}
	}
	initDotSymlink(t, target, filepath.Join(proj, filepath.FromSlash(s.link)))
	if err := s.write(proj); err == nil {
		t.Errorf("writer followed %s out of the project without error", s.link)
	}
	switch {
	case dangling:
		if _, err := os.Lstat(target); err == nil {
			t.Errorf("writer created %s outside through dangling %s", target, s.link)
		}
	case s.dir:
		if entries, _ := os.ReadDir(target); len(entries) > 0 {
			t.Errorf("writer put %d entries in %s through linked %s", len(entries), target, s.link)
		}
	default:
		if got, _ := os.ReadFile(target); string(got) != initDotPrecious {
			t.Errorf("writer replaced %s through %s: now %q", target, s.link, got)
		}
	}
}

func TestReinitRefusesALinkedSkill(t *testing.T) {
	base := t.TempDir()
	proj, outside := filepath.Join(base, "proj"), filepath.Join(base, "victim")
	writeFileMode(t, outside, "precious\n", 0o644)
	initDotSymlink(t, outside, filepath.Join(proj, ".claude", "skills", "gofastr-host", "SKILL.md"))
	assertExits(t, 1, func() { runReinit(proj, true) })
	if got, _ := os.ReadFile(outside); string(got) != "precious\n" {
		t.Errorf("reinit replaced file the skill links to: %q", got)
	}
}

func TestScaffoldWriterFollowsALinkInsideTheProject(t *testing.T) {
	t.Parallel()
	proj := t.TempDir()
	writeFileMode(t, filepath.Join(proj, "AGENTS.md"), "old\n", 0o644)
	initDotSymlink(t, "AGENTS.md", filepath.Join(proj, "CLAUDE.md"))
	noErr(t, writeScaffoldFile(proj, "CLAUDE.md", []byte("new\n")))
	assertContainsAll(t, "AGENTS.md", clitest.ReadFile(t, proj, "AGENTS.md"), "new")
	if fi, err := os.Lstat(filepath.Join(proj, "CLAUDE.md")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Error("CLAUDE.md is no longer a link")
	}
}

func TestInitRefusesGoModLinkedOutside(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dangling bool
	}{{"dangling", true}, {"existing", false}} {
		t.Run(tc.name, func(t *testing.T) { checkGoModLinkedOutside(t, tc.dangling) })
	}
}

func checkGoModLinkedOutside(t *testing.T, dangling bool) {
	t.Helper()
	dir := inPlaceDir(t, "linkapp")
	outsideDir := filepath.Join(filepath.Dir(dir), "other")
	noErr(t, os.Mkdir(outsideDir, 0o755))
	victim := filepath.Join(outsideDir, "go.mod")
	const precious = "module example.com/other\n\ngo 1.21\n"
	if !dangling {
		writeFileMode(t, victim, precious, 0o644)
	}
	initDotSymlink(t, victim, filepath.Join(dir, "go.mod"))
	if code := runInitCode(t, ".", "--no-entity"); code != 1 {
		t.Errorf("init . over linked go.mod exited %d, want 1", code)
	}
	got, err := os.ReadFile(victim)
	if (dangling && err == nil) || (!dangling && string(got) != precious) {
		t.Errorf("init . touched %s outside project through go.mod", victim)
	}
	if clitest.FileExists(dir, "main.go") {
		t.Error("init . wrote main.go before refusing linked go.mod")
	}
}

func TestInitRefusesGitDirLinkedOutside(t *testing.T) {
	dir := inPlaceDir(t, "gitlinkapp")
	outsideRepo := filepath.Join(filepath.Dir(dir), "outside-repo")
	noErr(t, os.Mkdir(outsideRepo, 0o755))
	initDotSymlink(t, outsideRepo, filepath.Join(dir, ".git"))
	if code := runInitCode(t, ".", "--no-entity"); code != 1 {
		t.Errorf("init . over linked .git exited %d, want 1", code)
	}
	if entries, _ := os.ReadDir(outsideRepo); len(entries) > 0 {
		t.Errorf("init . put %d entries in %s through linked .git", len(entries), outsideRepo)
	}
	if clitest.FileExists(dir, "main.go") {
		t.Error("init . wrote main.go before refusing linked .git")
	}
}

func exitAsError(t *testing.T, fn func()) error {
	t.Helper()
	if _, code := capExitStdout(t, fn); code != -1 && code != 0 {
		return fmt.Errorf("exit %d", code)
	}
	return nil
}

func TestInitRefusesALinkedScaffoldDir(t *testing.T) {
	for _, linked := range []string{"static", "entities", "migrations"} {
		t.Run(linked, func(t *testing.T) {
			dir := inPlaceDir(t, "linkdirapp")
			outside := filepath.Join(filepath.Dir(dir), "outside")
			noErr(t, os.Mkdir(outside, 0o755))
			initDotSymlink(t, outside, filepath.Join(dir, linked))
			if code := runInitCode(t, "."); code != 1 {
				t.Errorf("init . over linked %s/ exited %d, want 1", linked, code)
			}
			if entries, _ := os.ReadDir(outside); len(entries) > 0 {
				t.Errorf("init . put %d entries outside through linked %s/", len(entries), linked)
			}
			if _, err := os.Lstat(filepath.Join(dir, "main.go")); err == nil {
				t.Errorf("init . refused linked %s/ only after writing main.go", linked)
			}
		})
	}
}

func TestReinitStaysInsideTheProject(t *testing.T) {
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		t.Run(name+" dangling out", func(t *testing.T) {
			dir, target := t.TempDir(), filepath.Join(t.TempDir(), name)
			initDotSymlink(t, target, filepath.Join(dir, name))
			capExitStdout(t, func() { runReinit(dir, true) })
			if _, err := os.Lstat(target); err == nil {
				t.Errorf("SECURITY: [reinit-symlink-escape] reinit created %s outside through dangling symlink", name)
			}
		})
		t.Run(name+" linked out", func(t *testing.T) {
			dir, victim := t.TempDir(), filepath.Join(t.TempDir(), name)
			writeFileMode(t, victim, initDotPrecious, 0o644)
			initDotSymlink(t, victim, filepath.Join(dir, name))
			capExitStdout(t, func() { runReinit(dir, true) })
			if got, err := os.ReadFile(victim); err != nil || string(got) != initDotPrecious {
				t.Errorf("SECURITY: [reinit-symlink-escape] reinit --force rewrote %s outside: %.60q, %v", name, got, err)
			}
		})
	}
}

func assertQualitySettings(t *testing.T, root string) {
	t.Helper()
	raw := clitest.ReadFile(t, root, "gofastr.settings.yml")
	for _, want := range []string{
		"contracts:", "complexity:", "max: 15", "duplication:", "tokens: 80", "include_tests: true",
		"GOFASTR1003: error", "GOFASTR1906: error", "GOFASTR2001: error", "GOFASTR2013: error",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("gofastr.settings.yml missing %q:\n%s", want, raw)
		}
	}
}

func TestInitScaffoldIncludesAndPassesQualityContracts(t *testing.T) {
	// CI points these at the manifest the other packages' tests write, and the
	// coverage rules would hold the scaffold to routes those tests reached.
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", "")
	t.Setenv("GOFASTR_SEMANTIC_COVERAGE_DIR", "")
	for _, tmpl := range []string{"fullstack", "ui", "minimal", "barebones"} {
		t.Run(tmpl, func(t *testing.T) {
			root := scaffoldApp(t, "qapp", "--template="+tmpl)
			if tmpl != "barebones" {
				assertQualitySettings(t, root)
			}
			cfg, err := contracts.LoadConfig(root, "")
			noErr(t, err)
			pass, err := contracts.NewPass(root, cfg)
			noErr(t, err)
			rep, err := contracts.Run(pass, contracts.RunOptions{})
			noErr(t, err)
			if rep.Counts.Errors != 0 {
				t.Errorf("template %s tripped contract errors with default settings: %+v", tmpl, rep.Diagnostics)
			}
		})
	}
}
