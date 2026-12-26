package initcmd

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appspec"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/cli"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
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
