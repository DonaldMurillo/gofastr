package initcmd

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/internal/filelock"
)

func TestSplitInitArgs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args      []string
		name      string
		flags     []string
		errSubstr string
	}{
		{args: []string{"app"}, name: "app"},
		{args: []string{"app", "--module=example.com/app"}, name: "app", flags: []string{"--module=example.com/app"}},
		{args: []string{"app", "--module", "example.com/app"}, name: "app", flags: []string{"--module=example.com/app"}},
		{args: []string{"--module", "example.com/app", "app"}, name: "app", flags: []string{"--module=example.com/app"}},
		{args: []string{"--no-entity", "app", "--db", "postgres"}, name: "app", flags: []string{"--no-entity", "--db=postgres"}},
		{args: []string{"--module=example.com/app"}, flags: []string{"--module=example.com/app"}},
		{args: []string{"app", "--template", "ui"}, name: "app", flags: []string{"--template=ui"}},
		{args: []string{"--template=core", "app"}, name: "app", flags: []string{"--template=core"}},
		{args: []string{"app", "--module"}, errSubstr: "--module needs a value"},
		{args: []string{"app", "--template"}, errSubstr: "--template needs a value"},
		{args: []string{"app", "--db", "--no-entity"}, errSubstr: "--db needs a value"},
		{args: []string{"app", "other"}, errSubstr: `unexpected argument "other"`},
		{args: []string{"app", "--bogus"}, name: "app", flags: []string{"--bogus"}},
	} {
		name, flags, err := splitInitArgs(tc.args)
		if tc.errSubstr != "" {
			if err == nil || !strings.Contains(err.Error(), tc.errSubstr) {
				t.Errorf("splitInitArgs(%q) err = %v, want %q", tc.args, err, tc.errSubstr)
			}
			continue
		}
		if err != nil || name != tc.name || !slices.Equal(flags, tc.flags) {
			t.Errorf("splitInitArgs(%q) = %q, %q, %v; want %q, %q, nil", tc.args, name, flags, err, tc.name, tc.flags)
		}
	}
}

func TestInitModuleFlagSpaceForm(t *testing.T) {
	inPlaceDir(t, "work")
	if code := runInitCode(t, "--no-entity", "app", "--module", "example.com/spaced"); code != -1 {
		t.Fatalf("init exited %d", code)
	}
	assertContainsAll(t, "go.mod", clitest.ReadFile(t, "app", "go.mod"), "module example.com/spaced\n")
}

func TestInitRefusesMalformedModuleBeforeWriting(t *testing.T) {
	inPlaceDir(t, "work")
	for _, mod := range []string{"bad module", "example.com/a//b", "/abs/path", "example.com/a\x01"} {
		if code := runInitCode(t, "app", "--module="+mod); code != 1 {
			t.Fatalf("init --module=%q exited %d, want 1", mod, code)
		}
		if _, err := os.Stat("app"); err == nil {
			t.Fatalf("init --module=%q created the project before refusing it", mod)
		}
	}
}

func TestInitReinitRefusesMissingProject(t *testing.T) {
	inPlaceDir(t, "work")
	if code := runInitCode(t, "my-ap", "--reinit"); code != 1 {
		t.Fatalf("init my-ap --reinit exited %d, want 1", code)
	}
	if _, err := os.Stat("my-ap"); err == nil {
		t.Fatal("init --reinit created the directory it was asked to refresh")
	}
	writeFileMode(t, "file", "", 0o600)
	if code := runInitCode(t, "file", "--reinit"); code != 1 {
		t.Fatalf("init file --reinit exited %d, want 1", code)
	}
}

func TestInitModuleFlagMissingValue(t *testing.T) {
	inPlaceDir(t, "work")
	if code := runInitCode(t, "app", "--module"); code != 2 {
		t.Fatalf("init app --module exited %d, want 2", code)
	}
	if _, err := os.Stat("app"); err == nil {
		t.Error("init with a valueless --module created the project")
	}
}

func TestInitUnknownFlagRefusedBeforeMissingName(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	code, errOut := clitest.CovT_capUsage(t, func() { RunInit([]string{"--zzz-unknown-flag=1"}) })
	if code != 2 {
		t.Fatalf("init --zzz-unknown-flag=1: exit %d, want 2", code)
	}
	assertContainsAll(t, "stderr", errOut, `Unknown flag "--zzz-unknown-flag=1"`)
	assertLacksAll(t, "stderr", errOut, "Project name is required")
	for _, e := range must(os.ReadDir(dir))(t) {
		t.Errorf("init with an unknown flag wrote %s", filepath.Join(dir, e.Name()))
	}
}

func TestInitDotModuleNamedAfterDir(t *testing.T) {
	dir := inPlaceDir(t, "inplace-app")
	if code := runInitCode(t, ".", "--no-entity"); code != -1 {
		t.Fatalf("init . exited %d", code)
	}
	mod, _ := parseGoMod(t, filepath.Join(dir, "go.mod"))
	if mod.Module.Mod.Path != "local/inplace-app" {
		t.Fatalf("module = %q, want local/inplace-app", mod.Module.Mod.Path)
	}
}

func TestInitDotKeepsExistingFiles(t *testing.T) {
	dir := inPlaceDir(t, "existing-app")
	keep := map[string]string{"main.go": "package main // mine\n", ".env": "GOFASTR_SECRET=keep\n"}
	for name, body := range keep {
		writeFileMode(t, name, body, 0o600)
	}
	if code := runInitCode(t, "."); code != 1 {
		t.Fatalf("init . over existing files exited %d, want 1", code)
	}
	for name, body := range keep {
		if got := clitest.ReadFile(t, dir, name); got != body {
			t.Errorf("init . replaced %s: %q", name, got)
		}
	}
	if clitest.FileExists(dir, "screens.go") {
		t.Error("a refused init . still wrote screens.go")
	}
}

func TestInitDotForceOverwrites(t *testing.T) {
	dir := inPlaceDir(t, "forced-app")
	writeFileMode(t, "main.go", "package main // mine\n", 0o644)
	if code := runInitCode(t, ".", "--no-entity", "--force"); code != -1 {
		t.Fatalf("init . --force exited %d", code)
	}
	assertLacksAll(t, "main.go", clitest.ReadFile(t, dir, "main.go"), "// mine")
}

func TestInitDotMergesGitignore(t *testing.T) {
	dir := inPlaceDir(t, "ignore-app")
	writeFileMode(t, ".gitignore", "node_modules/\n.env\n", 0o644)
	if code := runInitCode(t, ".", "--no-entity"); code != -1 {
		t.Fatalf("init . exited %d", code)
	}
	got := clitest.ReadFile(t, dir, ".gitignore")
	if !strings.HasPrefix(got, "node_modules/\n.env\n") || !strings.Contains(got, "\n.gofastr/\n") {
		t.Errorf(".gitignore not merged:\n%s", got)
	}
	if strings.Count(got, ".env\n") != 1 {
		t.Errorf(".gitignore repeats .env:\n%s", got)
	}
}

func TestInitRefusesUnknownFlag(t *testing.T) {
	inPlaceDir(t, "work")
	if code := runInitCode(t, "app", "--noentty"); code != 2 {
		t.Fatalf("unknown flag exited %d, want 2", code)
	}
	if _, err := os.Stat("app"); err == nil {
		t.Error("init with an unknown flag created the project")
	}
}

func TestInitReinitExistingDir(t *testing.T) {
	dir := inPlaceDir(t, "work")
	noErr(t, os.Mkdir("myapp", 0o755))
	if code := runInitCode(t, "myapp", "--reinit"); code != -1 {
		t.Fatalf("init myapp --reinit exited %d", code)
	}
	if !clitest.FileExists(dir, "myapp/AGENTS.md") {
		t.Error("reinit wrote no AGENTS.md")
	}
}

func TestInitDotUsesExistingModule(t *testing.T) {
	dir := inPlaceDir(t, "foo")
	writeFileMode(t, "go.mod", "module github.com/me/foo\n\ngo 1.27\n", 0o600)
	if code := runInitCode(t, "."); code != -1 {
		t.Fatalf("init . exited %d", code)
	}
	main := clitest.ReadFile(t, dir, "main.go")
	assertContainsAll(t, "main.go", main, `"github.com/me/foo/entities"`)
	assertLacksAll(t, "main.go", main, "local/foo")
	mod, _ := parseGoMod(t, filepath.Join(dir, "go.mod"))
	if mod.Module.Mod.Path != "github.com/me/foo" {
		t.Fatalf("module = %q, want github.com/me/foo", mod.Module.Mod.Path)
	}
}

func TestInitDotRefusesOtherModule(t *testing.T) {
	dir := inPlaceDir(t, "foo")
	writeFileMode(t, "go.mod", "module github.com/me/foo\n\ngo 1.27\n", 0o600)
	if code := runInitCode(t, ".", "--module=github.com/me/bar"); code != 1 {
		t.Fatalf("init . --module=<other> exited %d, want 1", code)
	}
	if clitest.FileExists(dir, "main.go") {
		t.Error("a refused init . still wrote main.go")
	}
}

func TestReinitBrokenAgentsMDAdvice(t *testing.T) {
	dir := inPlaceDir(t, "work")
	noErr(t, os.Mkdir("myapp", 0o755))
	agents := filepath.Join(dir, "myapp", "AGENTS.md")
	writeFileMode(t, agents, "# my notes, no markers\n", 0o600)
	out, code := capExitStdout(t, func() { RunInit([]string{"myapp", "--reinit"}) })
	if code != 1 {
		t.Fatalf("reinit over broken markers exited %d, want 1", code)
	}
	assertLacksAll(t, "reinit advice", out, "agents init --force")
	assertContainsAll(t, "reinit advice", out, "gofastr init myapp --reinit --force")
	if code := runInitCode(t, "myapp", "--reinit", "--force"); code != -1 {
		t.Fatalf("reinit --force exited %d", code)
	}
	assertLacksAll(t, "AGENTS.md", clitest.ReadFile(t, dir, "myapp/AGENTS.md"), "no markers")
}

func TestInitSkipsNestedGitInsideExistingRepo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{"ancestor .git directory", func(t *testing.T, root string) { noErr(t, os.Mkdir(filepath.Join(root, ".git"), 0o755)) }},
		{"ancestor .git worktree file", func(t *testing.T, root string) {
			writeFileMode(t, filepath.Join(root, ".git"), "gitdir: /tmp/parent/.git/worktrees/wt\n", 0o644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			tc.setup(t, root)
			t.Chdir(root)
			if code := runInitCode(t, "nested-app", "--template=minimal"); code != -1 {
				t.Fatalf("init exited %d", code)
			}
			if _, err := os.Lstat(filepath.Join(root, "nested-app", ".git")); !os.IsNotExist(err) {
				t.Errorf("expected no nested .git inside existing repo, got err=%v", err)
			}
		})
	}
}

func TestInitNoGitFlagSkipsGitSetup(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if code := runInitCode(t, "plain-app", "--template=minimal", "--no-git"); code != -1 {
		t.Fatalf("init --no-git exited %d", code)
	}
	if _, err := os.Lstat(filepath.Join(root, "plain-app", ".git")); !os.IsNotExist(err) {
		t.Errorf("expected --no-git to skip .git creation, got err=%v", err)
	}
}

func TestInitReinitRejectsNoGit(t *testing.T) {
	t.Chdir(t.TempDir())
	if code := runInitCode(t, ".", "--reinit", "--no-git"); code != 2 {
		t.Fatalf("expected --reinit --no-git to exit 2, got %d", code)
	}
}

func TestInitHelpDocumentsNoGit(t *testing.T) {
	out := clitest.CovT_capStdout(t, printInitHelp)
	assertContainsAll(t, "printInitHelp", out, "--no-git")
}

func TestInitDotInSymlinkedDirOutsideRepoInitializesGit(t *testing.T) {
	base := t.TempDir()
	repo, outside := filepath.Join(base, "repo"), filepath.Join(base, "outside")
	noErr(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	noErr(t, os.MkdirAll(outside, 0o755))
	link := filepath.Join(repo, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlink: %v", err)
	}
	if hasAncestorGit(link) {
		t.Fatalf("hasAncestorGit(%q) = true for symlink targeting outside repo %q", link, outside)
	}
	t.Chdir(link)
	if hasAncestorGit(".") {
		t.Fatal(`hasAncestorGit(".") = true inside symlink targeting outside repo`)
	}
}

func TestInitWaitsForSettingsWriter(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		t.Skip("OS file locks unavailable")
	}
	dir := t.TempDir()
	conf := filepath.Join(dir, settings.FileName)
	clitest.WriteTestFile(t, conf, "version: 1\n")
	noErr(t, os.Mkdir(filepath.Join(dir, ".gofastr"), 0o700))
	lock := must(os.Create(filepath.Join(dir, ".gofastr", settings.FileName+".lock")))(t)
	defer lock.Close()
	noErr(t, filelock.Lock(lock))
	done := make(chan error, 1)
	go func() { done <- initializeSettings(dir) }()
	select {
	case err := <-done:
		t.Fatalf("init returned while another writer held the lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	const updated = "version: 1\nprimitives:\n  strict: false\nunmounted: []\n"
	clitest.WriteTestFile(t, conf, updated)
	noErr(t, lock.Close())
	noErr(t, <-done)
	if got := clitest.ReadFile(t, dir, settings.FileName); got != updated {
		t.Fatalf("init lost a settings update: %q", got)
	}
	if info, err := os.Stat(conf); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("expected owner-only settings, got %v, %v", info, err)
	}
}

func TestInitPreflightsSettingsLock(t *testing.T) {
	root := inPlaceDir(t, "lock-conflict")
	clitest.WriteTestFile(t, filepath.Join(root, ".gofastr"), "keep")
	if code := runInitCode(t, ".", "--template=ui"); code != 1 {
		t.Fatalf("init with blocked settings lock exited %d", code)
	}
	if got := clitest.ReadFile(t, root, ".gofastr"); got != "keep" {
		t.Fatalf("changed .gofastr to %q", got)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 1 || entries[0].Name() != ".gofastr" {
		t.Errorf("wrote files before checking the settings lock: %v, %v", entries, err)
	}
}

func TestScaffoldLeadsWithDevLoop(t *testing.T) {
	root := scaffoldApp(t, "devapp", "--no-entity")
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != "@AGENTS.md\n" {
		t.Errorf("CLAUDE.md = %q, want the AGENTS.md import", got)
	}
	for _, c := range []struct{ file, before string }{
		{"AGENTS.md", "## Look it up"},
		{".claude/skills/gofastr-host/SKILL.md", ""},
	} {
		checkDevLoopPlacement(t, c.file, clitest.ReadFile(t, root, c.file), c.before)
	}
}

func checkDevLoopPlacement(t *testing.T, file, body, before string) {
	t.Helper()
	dev := strings.Index(body, "`gofastr dev`")
	if dev < 0 {
		t.Errorf("%s does not name `gofastr dev`", file)
		return
	}
	if anchor := strings.Index(body, before); before != "" && (anchor < 0 || dev > anchor) {
		t.Errorf("%s: `gofastr dev` (byte %d) must appear before %q (byte %d)", file, dev, before, anchor)
	}
	if run := strings.Index(body, "go run"); run >= 0 && run < dev {
		t.Errorf("%s: `go run` (byte %d) appears before `gofastr dev` (byte %d)", file, run, dev)
	}
	assertContainsAll(t, file, body, "GOFASTR_DEV=1")
}

func TestWriteEntitiesGoTeachesPublicEscapeHatch(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	noErr(t, os.MkdirAll(filepath.Join(dir, "entities"), 0o755))
	writeEntitiesGo(dir)
	body := clitest.ReadFile(t, dir, "entities/entities.go")
	assertContainsAll(t, "entities.go", body, "Public: true", "session", "battery/auth", "gofastr docs entity-declarations")
	guide, exp := strings.Index(body, "Public: true"), strings.Index(body, "Exposure:")
	if guide < 0 || exp < 0 {
		t.Fatalf("missing Exposure or guidance in:\n%s", body)
	}
	if d := guide - exp; d > 0 || d < -300 {
		t.Errorf("'Public: true' guidance sits %d bytes from the Exposure block", d)
	}
}

func TestPrintInitNextStepsTeachesPublicEscapeHatch(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { printInitNextSteps("myapp", templateFullstack) })
	assertContainsAll(t, "init next steps", out, "Public: true", "battery/auth")
	noEntity := clitest.CovT_capStdout(t, func() { printInitNextSteps("myapp", templateMinimal) })
	assertLacksAll(t, "--no-entity next steps", noEntity, "Public: true")
}

func TestInitAdviceWorksOnInitApp(t *testing.T) {
	root := scaffoldApp(t, "myapp")
	clitest.CovT_chdir(t, root)
	assertContainsAll(t, "AGENTS.md", clitest.ReadFile(t, root, "AGENTS.md"),
		"`entities/`", "`site.Register`", "`gofastr generate screen <name>`",
	)
	assertContainsAll(t, "entities.go", clitest.ReadFile(t, root, "entities/entities.go"), "func RegisterAll(")
	if code := clitest.CovT_capExit(t, func() { appgen.GenerateScaffoldScreen([]string{"about"}) }); code > 0 {
		t.Fatalf("documented screen command refused the init app (exit %d)", code)
	}
	if !strings.Contains(clitest.ReadFile(t, root, "main.go"), `site.Register("/about", &AboutScreen{}, nil)`) || !clitest.FileExists(root, "screen_about.go") {
		t.Fatal("documented screen command did not create and register About")
	}
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { appgen.GenerateScaffoldEntity([]string{"notes"}) })
	})
	if code != 1 || strings.Contains(out, "gofastr pack") || !strings.Contains(out, "gofastr init") {
		t.Errorf("entity refusal (exit %d) must name the init layout, not gofastr pack:\n%s", code, out)
	}
}

func TestInitIgnoresSQLiteSidecars(t *testing.T) {
	root := scaffoldApp(t, "myapp")
	lines := strings.Split(clitest.ReadFile(t, root, ".gitignore"), "\n")
	for _, want := range []string{"bin/", "dist/browser/", "dist/cloudflare/*", "!dist/cloudflare/wrangler.jsonc", "*.db", "*.db-shm", "*.db-wal", ".env", ".env.*", "!.env.example"} {
		if !slices.Contains(lines, want) {
			t.Errorf("init .gitignore does not ignore %s", want)
		}
	}
}

func TestEntitiesScaffoldScopesPostsToOwner(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	noErr(t, os.MkdirAll(filepath.Join(dir, "entities"), 0o755))
	writeEntitiesGo(dir)
	assertContainsAll(t, "entities.go", clitest.ReadFile(t, dir, "entities/entities.go"),
		`Scope: &entity.ScopeConfig{OwnerField: "user_id"}`,
		`user_id TEXT NOT NULL DEFAULT ''`,
		"framework.WithMigrations(entities.RegisterMigrations)",
	)
}

func TestUITemplateGuidanceFitsTheApp(t *testing.T) {
	root := scaffoldApp(t, "myui", "--template=ui")
	screens := clitest.ReadFile(t, root, "screens.go")
	assertContainsAll(t, "screens.go", screens, `"myui — myui"`)
	assertLacksAll(t, "screens.go", screens, "myapp")
	if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != claudeMD {
		t.Errorf("ui CLAUDE.md = %q, want %q", got, claudeMD)
	}
}

func TestEntitiesPointAtOwnedMigrateGenerate(t *testing.T) {
	t.Parallel()
	assertContainsAll(t, "entitiesGoTemplate", entitiesGoTemplate, "go run . migrate generate <name>")
	assertLacksAll(t, "entitiesGoTemplate", entitiesGoTemplate, "gofastr migrate generate", "do NOT have to edit")
}

func TestMigrationEmbedLivesInPackageMain(t *testing.T) {
	assertContainsAll(t, "entitiesGoTemplate", entitiesGoTemplate,
		"//go:embed migrations/*.sql", "from package main", "framework.WithMigrations(...)",
		"gofastr docs migrations", "gofastr migrate force",
	)
	assertLacksAll(t, "entitiesGoTemplate", entitiesGoTemplate, "migrations/*.sql here")
	root := scaffoldApp(t, "myapp")
	guide := strings.Join(strings.Fields(clitest.ReadFile(t, root, "AGENTS.md")), " ")
	assertContainsAll(t, "AGENTS.md", guide,
		"go run . migrate generate <name>", "`//go:embed migrations/*.sql` lives in `package main`", "framework.WithMigrations",
	)
	assertContainsAll(t, "main.go", clitest.ReadFile(t, root, "main.go"), "migrate generate <name>")
}

const onboardingBudget = 10 * 1024

func TestInitOnboardingFitsTheBudget(t *testing.T) {
	for _, tmpl := range []initTemplate{templateFullstack, templateUI, templateMinimal, templateBarebones} {
		t.Run(string(tmpl), func(t *testing.T) {
			root := scaffoldApp(t, "app", "--template="+string(tmpl))
			if got := clitest.ReadFile(t, root, "CLAUDE.md"); got != "@AGENTS.md\n" {
				t.Errorf("CLAUDE.md = %q, want @AGENTS.md\\n", got)
			}
			for _, absent := range []string{"DESIGN.md", ".agents", "agents"} {
				if clitest.FileExists(root, absent) {
					t.Errorf("init wrote %s", absent)
				}
			}
			if total, files := markdownBytes(t, root); total > onboardingBudget {
				t.Errorf("init wrote %d bytes of Markdown across %v; budget is %d", total, files, onboardingBudget)
			}
		})
	}
}

func markdownBytes(t *testing.T, root string) (int64, []string) {
	t.Helper()
	var total int64
	var files []string
	noErr(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		total += info.Size()
		files = append(files, rel)
		return nil
	}))
	return total, files
}
