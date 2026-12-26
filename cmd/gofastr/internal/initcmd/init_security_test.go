package initcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/agentscmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/settings"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

const initDotPrecious = "precious user content\n"

func initDotSymlink(t *testing.T, target, link string) {
	t.Helper()
	noErr(t, os.MkdirAll(filepath.Dir(link), 0o755))
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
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
