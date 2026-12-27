//gofastr:test-reads .claude/skills/gofastr-host/SKILL.md
package agentscmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/agentsinv"
	"github.com/DonaldMurillo/gofastr/internal/atomicfile"

	_ "github.com/DonaldMurillo/gofastr/battery/admin"
	_ "github.com/DonaldMurillo/gofastr/battery/ai"
	_ "github.com/DonaldMurillo/gofastr/battery/auth"
	_ "github.com/DonaldMurillo/gofastr/battery/cache"
	_ "github.com/DonaldMurillo/gofastr/battery/consent"
	_ "github.com/DonaldMurillo/gofastr/battery/desktop"
	_ "github.com/DonaldMurillo/gofastr/battery/email"
	_ "github.com/DonaldMurillo/gofastr/battery/log"
	_ "github.com/DonaldMurillo/gofastr/battery/mdns"
	_ "github.com/DonaldMurillo/gofastr/battery/notify"
	_ "github.com/DonaldMurillo/gofastr/battery/print"
	_ "github.com/DonaldMurillo/gofastr/battery/queue"
	_ "github.com/DonaldMurillo/gofastr/battery/relay"
	_ "github.com/DonaldMurillo/gofastr/battery/rtc"
	_ "github.com/DonaldMurillo/gofastr/battery/search"
	_ "github.com/DonaldMurillo/gofastr/battery/semantic"
	_ "github.com/DonaldMurillo/gofastr/battery/service"
	_ "github.com/DonaldMurillo/gofastr/battery/setup"
	_ "github.com/DonaldMurillo/gofastr/battery/sitesearch"
	_ "github.com/DonaldMurillo/gofastr/battery/storage"
	_ "github.com/DonaldMurillo/gofastr/battery/telemetry"
	_ "github.com/DonaldMurillo/gofastr/battery/webhook"
	_ "github.com/DonaldMurillo/gofastr/framework"
	_ "github.com/DonaldMurillo/gofastr/framework/headless"
	_ "github.com/DonaldMurillo/gofastr/framework/localentity"
	_ "github.com/DonaldMurillo/gofastr/framework/ui"
)

func agentsExit(t *testing.T, fn func()) int {
	t.Helper()
	var code int
	clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, fn) })
	return code
}

func TestBuildAgentsMDTeachesPublicEscapeHatch(t *testing.T) {
	guide := string(BuildAgentsMD(t.TempDir()))
	for _, want := range []string{"Public: true", "OwnerField", "`battery/auth`", "auth.CSRF"} {
		mustContain(t, guide, want)
	}
}

func TestAgentsVerbsRefuseFlagsAndExtraArgs(t *testing.T) {
	verbs := map[string]func([]string){"init": runAgentsInit, "sync": runAgentsSync, "skill": runAgentsSkill}
	for name, run := range verbs {
		argsList := [][]string{{"--force"}, {"-f"}, {".", "extra"}, {"--dir=x"}}
		if name == "skill" {
			argsList = [][]string{{"-f"}, {".", "extra"}, {"--dir=x"}}
		}
		for _, args := range argsList {
			checkAgentsRefusedArgs(t, name, run, args)
		}
	}
}

func checkAgentsRefusedArgs(t *testing.T, name string, run func([]string), args []string) {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	code := -1
	out := clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, func() { run(args) }) })
	if code != 2 {
		t.Errorf("agents %s %q: exit %d, want 2:\n%s", name, args, code, out)
	}
	if !strings.Contains(out, "Usage: gofastr agents") {
		t.Errorf("agents %s %q printed no usage:\n%s", name, args, out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("agents %s %q wrote %s", name, args, filepath.Join(dir, e.Name()))
	}
}

func TestAgentsInitTakesADirectory(t *testing.T) {
	dir := t.TempDir()
	if code := agentsExit(t, func() { runAgentsInit([]string{dir}) }); code != -1 {
		t.Fatalf("agents init <dir> exited %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
}

func TestAgentsSyncPointsBarebonesAtInit(t *testing.T) {
	dir := t.TempDir()
	body := BarebonesAgentsMarker + "\n# AGENTS.md: barebones GoFastr app\n"
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { runAgentsSync([]string{dir}) }) })
	if code != 1 {
		t.Fatalf("agents sync on barebones exited %d, want 1", code)
	}
	if !strings.Contains(out, "delete it and run `gofastr agents init`") {
		t.Errorf("agents sync gives no way forward:\n%s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md")); string(got) != body {
		t.Errorf("agents sync changed barebones AGENTS.md:\n%s", got)
	}
}

func TestRunAgentsNoSubcmdExits(t *testing.T) {
	if code := agentsExit(t, func() { RunAgents(nil) }); code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunAgentsUnknownExits(t *testing.T) {
	if code := agentsExit(t, func() { RunAgents([]string{"bogus"}) }); code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunAgentsInitAndSync(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_capStdout(t, func() { RunAgents([]string{"init", dir}) })
	if _, err := os.Stat(filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatalf("AGENTS.md not written: %v", err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	out := clitest.CovT_capStdout(t, func() { RunAgents([]string{"sync", dir}) })
	if !strings.Contains(out, "already up to date") {
		t.Fatalf("sync of fresh AGENTS.md should report up to date: %s", out)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md")); string(after) != string(before) {
		t.Fatal("sync rewrote an up-to-date AGENTS.md")
	}
}

func TestRunAgentsInitExistingExits(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := agentsExit(t, func() { runAgentsInit([]string{dir}) }); code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestRunAgentsSyncMissingFileExits(t *testing.T) {
	if code := agentsExit(t, func() { runAgentsSync([]string{t.TempDir()}) }); code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestRunAgentsSkill(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_capStdout(t, func() { RunAgents([]string{"skill", dir}) })
	if _, err := os.Stat(filepath.Join(dir, ".claude", "skills", "gofastr-host", "SKILL.md")); err != nil {
		t.Fatalf("skill not written: %v", err)
	}
}

func TestWarnMissingMarkdownNamesEachEntry(t *testing.T) {
	all, miss := agentsinv.All(), agentsinv.MissingMarkdown()
	t.Cleanup(func() {
		agentsinv.Reset(t)
		for _, e := range append(all, miss...) {
			agentsinv.Register(e)
		}
	})
	agentsinv.Reset(t)
	if out := clitest.CovT_capStdout(t, warnMissingMarkdown); out != "" {
		t.Fatalf("no missing entries should print nothing, got %q", out)
	}
	agentsinv.Register(agentsinv.Entry{Name: "ghost", Kind: agentsinv.KindBattery, ImportPath: "example.com/ghost"})
	out := clitest.CovT_capStdout(t, warnMissingMarkdown)
	for _, want := range []string{"1 entry registered without agents.md", "battery:ghost (example.com/ghost)"} {
		mustContain(t, out, want)
	}
}

func TestPluralY(t *testing.T) {
	if pluralY(1) != "y" || pluralY(2) != "ies" {
		t.Fatal("pluralY")
	}
}

func TestRunAgentsSubcommandWriteFailureExits(t *testing.T) {
	for name, run := range map[string]func([]string){"init": runAgentsInit, "skill": runAgentsSkill} {
		t.Run(name, func(t *testing.T) {
			blocker := filepath.Join(t.TempDir(), "blk")
			if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
			if code := agentsExit(t, func() { run([]string{blocker}) }); code != 1 {
				t.Fatalf("want 1 got %d", code)
			}
		})
	}
}

func TestRunAgentsSyncCorruptMarkersExits(t *testing.T) {
	dir := t.TempDir()
	body := "preamble\n" + agentsAutoStart + "\nx\n" + agentsAutoEnd + "\n" + agentsAutoStart + "\ny\n" + agentsAutoEnd + "\n"
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if code := agentsExit(t, func() { runAgentsSync([]string{dir}) }); code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestRunAgentsSyncChangedRewrites(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_capStdout(t, func() { runAgentsInit([]string{dir}) })
	body, err := os.ReadFile(filepath.Join(dir, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	stale := string(body)
	if i := strings.Index(stale, agentsAutoStart); i >= 0 {
		stale = stale[:i] + agentsAutoStart + "\nSTALE\n" + agentsAutoEnd + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	held, err := atomicfile.Open(filepath.Join(dir, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if code := agentsExit(t, func() { runAgentsSync([]string{dir}) }); code != -1 {
		t.Fatalf("runAgentsSync exited %d", code)
	}
	if got, _ := io.ReadAll(held); string(got) != stale {
		t.Fatal("AGENTS.md was rewritten in place")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "AGENTS.md")); string(got) == stale {
		t.Fatal("sync did not refresh AGENTS.md")
	}
}

func TestEmbeddedHostSkillMatchesRepo(t *testing.T) {
	repoCopy, err := os.ReadFile("../../../../.claude/skills/gofastr-host/SKILL.md")
	if err != nil {
		t.Fatalf("read repo SKILL.md: %v", err)
	}
	if gofastrHostSkill != string(repoCopy) {
		t.Fatal("embedded skill drifted from .claude/skills/gofastr-host/SKILL.md")
	}
	flat := strings.Join(strings.Fields(gofastrHostSkill), " ")
	for _, want := range []string{"`AGENTS.md` is the guide", "`gofastr docs --grep <term>`", "<pkg>/agents.md", "`gofastr new component <slug>`", "`gofastr verify`", "sets `GOFASTR_DEV=1`"} {
		if !strings.Contains(flat, want) {
			t.Errorf("embedded host skill missing %q", want)
		}
	}
	if n := len(gofastrHostSkill); n > 2048 {
		t.Errorf("host skill is %d bytes; budget is 2 KiB", n)
	}
}

func TestWriteHostSkillDropsFileWithFrontmatter(t *testing.T) {
	dir := t.TempDir()
	if err := WriteHostSkill(dir, false); err != nil {
		t.Fatalf("WriteHostSkill: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, ".claude/skills/gofastr-host/SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	body := string(got)
	if !strings.HasPrefix(strings.ReplaceAll(body, "\r\n", "\n"), "---\n") {
		t.Fatalf("written skill missing frontmatter:\n%s", body[:120])
	}
	for _, want := range []string{"name: gofastr-host", "Don't reinvent"} {
		mustContain(t, body, want)
	}
}

func TestWriteHostSkillRejectsRegularFileRoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "project")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostSkill(path, false); err == nil {
		t.Fatal("WriteHostSkill accepted a regular file as project root")
	}
}

func TestWriteHostSkillRefusesHandWritten(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, hostSkillDir, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	handWritten := "---\nname: gofastr-host\ndescription: my own words\n---\n\nMy project's rules.\n"
	if err := os.WriteFile(skill, []byte(handWritten), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostSkill(dir, false); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected refusal naming --force, got %v", err)
	}
	if got, _ := os.ReadFile(skill); string(got) != handWritten {
		t.Error("refused run still wrote the file")
	}
	if err := WriteHostSkill(dir, true); err != nil {
		t.Fatalf("--force write: %v", err)
	}
	if got, _ := os.ReadFile(skill); !strings.HasPrefix(string(got), "---\n"+skillGenHeader) {
		t.Errorf("--force wrote file without generated header")
	}
}

func TestWriteHostSkillRefreshesGeneratedCopy(t *testing.T) {
	dir := t.TempDir()
	if err := WriteHostSkill(dir, false); err != nil {
		t.Fatalf("fresh write: %v", err)
	}
	skill := filepath.Join(dir, hostSkillDir, "SKILL.md")
	older := "---\n" + skillGenHeader + "\nname: gofastr-host\ndescription: old\n---\n\nOld body.\n"
	if err := os.WriteFile(skill, []byte(older), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostSkill(dir, false); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if got, _ := os.ReadFile(skill); string(got) == older || !strings.HasPrefix(string(got), "---\n"+skillGenHeader) {
		t.Error("generated copy was not refreshed with header")
	}
}

func TestWriteHostSkillRefreshesCRLFCopy(t *testing.T) {
	dir := t.TempDir()
	skill := filepath.Join(dir, hostSkillDir, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(skill), 0o755); err != nil {
		t.Fatal(err)
	}
	lf, err := os.ReadFile(filepath.Join("embedded", "gofastr-host-skill.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skill, []byte(strings.ReplaceAll(string(lf), "\n", "\r\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostSkill(dir, false); err != nil {
		t.Fatalf("CRLF copy refused: %v", err)
	}
	if got, _ := os.ReadFile(skill); !strings.HasPrefix(string(got), "---\n"+skillGenHeader) {
		t.Error("refreshed copy lost generated header")
	}
}

func linkedAgentsMD(t *testing.T, body string) (proj, victim string) {
	t.Helper()
	base := t.TempDir()
	proj, outside := filepath.Join(base, "proj"), filepath.Join(base, "outside")
	for _, d := range []string{proj, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	victim = filepath.Join(outside, "AGENTS.md")
	if body != "" {
		if err := os.WriteFile(victim, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(victim, filepath.Join(proj, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	return proj, victim
}

func TestAgentsSyncRefusesAnAGENTSmdLinkedOutside(t *testing.T) {
	stale := "# Mine\n\n" + agentsAutoStart + "\n\nstale table of contents\n\n" + agentsAutoEnd + "\n"
	proj, victim := linkedAgentsMD(t, stale)
	if code := agentsExit(t, func() { runAgentsSync([]string{proj}) }); code != 1 {
		t.Errorf("agents sync through linked AGENTS.md exited %d, want 1", code)
	}
	if got, _ := os.ReadFile(victim); string(got) != stale {
		t.Errorf("agents sync rewrote %s outside project", victim)
	}
}

func TestAgentsInitRefusesAnAGENTSmdLinkedOutside(t *testing.T) {
	for _, dangling := range []bool{true, false} {
		t.Run(map[bool]string{true: "dangling", false: "existing"}[dangling], func(t *testing.T) {
			const precious = "precious\n"
			body := precious
			if dangling {
				body = ""
			}
			proj, victim := linkedAgentsMD(t, body)
			if code := agentsExit(t, func() { runAgentsInit([]string{proj}) }); code != 1 {
				t.Errorf("agents init through linked AGENTS.md exited %d, want 1", code)
			}
			got, err := os.ReadFile(victim)
			if dangling && err == nil {
				t.Errorf("agents init created %s outside project", victim)
			}
			if !dangling && string(got) != precious {
				t.Errorf("agents init replaced %s: %q", victim, got)
			}
		})
	}
}

func TestProjectFileResolvesThroughInRootParentLinks(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "real", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct{ rel, body string }{{"real/target.md", "real\n"}, {"target.md", "decoy\n"}} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f.rel)), []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("real", "sub"), filepath.Join(dir, "docs")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", "target.md"), filepath.Join(dir, "real", "sub", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadProjectFile(dir, "docs/AGENTS.md"); err != nil || string(got) != "real\n" {
		t.Fatalf("ReadProjectFile = %q, %v; want real", got, err)
	}
	if err := WriteProjectFile(dir, "docs/AGENTS.md", []byte("fresh\n")); err != nil {
		t.Fatalf("WriteProjectFile: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "real", "target.md")); string(b) != "fresh\n" {
		t.Errorf("real/target.md = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "target.md")); string(b) != "decoy\n" {
		t.Errorf("decoy rewritten: %q", b)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "real", "sub", "AGENTS.md")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link replaced: %v, %v", fi, err)
	}
}

func TestProjectFileRefusesClimbOutThroughParentLink(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "proj")
	if err := os.MkdirAll(filepath.Join(dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(base, "victim")
	if err := os.WriteFile(victim, []byte("precious\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("a", filepath.Join(dir, "docs")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", "..", "victim"), filepath.Join(dir, "a", "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if err := WriteProjectFile(dir, "docs/AGENTS.md", []byte("x\n")); err == nil {
		t.Error("SECURITY: climb-out write accepted")
	}
	if b, _ := os.ReadFile(victim); string(b) != "precious\n" {
		t.Errorf("SECURITY: victim rewritten: %q", b)
	}
}

const escPrecious = "precious user content\n"

func TestAgentFilesStayInsideTheProject(t *testing.T) {
	t.Run("skill file linked out", func(t *testing.T) { escSkillFileLinkedOut(t, false) })
	t.Run("forced skill file linked out", func(t *testing.T) { escSkillFileLinkedOut(t, true) })
	t.Run("project file read through a link out", escProjectFileReadOut)
	t.Run("skill directory linked out", escSkillDirLinkedOut)
	t.Run("init AGENTS.md dangling out", escInitAgentsDangling)
	t.Run("sync AGENTS.md linked out", escSyncAgentsLinkedOut)
	t.Run("link inside the project is followed", escLinkInsideFollowed)
}

func escSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func escVictimFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(p, []byte(escPrecious), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func escUnchanged(t *testing.T, p string) {
	t.Helper()
	if got, err := os.ReadFile(p); err != nil || string(got) != escPrecious {
		t.Errorf("SECURITY: victim rewritten: %q, %v", got, err)
	}
}

func escSkillFileLinkedOut(t *testing.T, force bool) {
	dir, victim := t.TempDir(), escVictimFile(t)
	escSymlink(t, victim, filepath.Join(dir, ".claude", "skills", "gofastr-host", "SKILL.md"))
	_ = WriteHostSkill(dir, force)
	escUnchanged(t, victim)
}

func escProjectFileReadOut(t *testing.T) {
	dir, victim := t.TempDir(), escVictimFile(t)
	escSymlink(t, victim, filepath.Join(dir, "CLAUDE.md"))
	if got, err := ReadProjectFile(dir, "CLAUDE.md"); err == nil {
		t.Errorf("SECURITY: ReadProjectFile escaped: %q", got)
	}
}

func escSkillDirLinkedOut(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	escSymlink(t, out, filepath.Join(dir, ".claude"))
	_ = WriteHostSkill(dir, false)
	if ents, err := os.ReadDir(out); err != nil || len(ents) != 0 {
		t.Errorf("SECURITY: created files outside project: %v, %v", ents, err)
	}
}

func escInitAgentsDangling(t *testing.T) {
	dir, target := t.TempDir(), filepath.Join(t.TempDir(), "created")
	escSymlink(t, target, filepath.Join(dir, "AGENTS.md"))
	_ = agentsExit(t, func() { runAgentsInit([]string{dir}) })
	if _, err := os.Lstat(target); err == nil {
		t.Errorf("SECURITY: %s created through dangling symlink", target)
	}
}

func escSyncAgentsLinkedOut(t *testing.T) {
	dir, victim := t.TempDir(), filepath.Join(t.TempDir(), "AGENTS.md")
	stale := "mine\n" + agentsAutoStart + "\nSTALE\n" + agentsAutoEnd + "\n"
	if err := os.WriteFile(victim, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	escSymlink(t, victim, filepath.Join(dir, "AGENTS.md"))
	_ = agentsExit(t, func() { runAgentsSync([]string{dir}) })
	if got, _ := os.ReadFile(victim); string(got) != stale {
		t.Errorf("SECURITY: sync rewrote AGENTS.md outside project")
	}
}

func escLinkInsideFollowed(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "docs", "AGENTS.md")
	if err := os.MkdirAll(filepath.Dir(real), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := "mine\n" + agentsAutoStart + "\nSTALE\n" + agentsAutoEnd + "\n"
	if err := os.WriteFile(real, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	escSymlink(t, filepath.Join("docs", "AGENTS.md"), filepath.Join(dir, "AGENTS.md"))
	clitest.CovT_capStdout(t, func() { runAgentsSync([]string{dir}) })
	if got, err := os.ReadFile(real); err != nil || strings.Contains(string(got), "STALE") || !strings.HasPrefix(string(got), "mine\n") {
		t.Fatalf("sync did not refresh in-project link target: %q, %v", got, err)
	}
	if fi, err := os.Lstat(filepath.Join(dir, "AGENTS.md")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("in-project AGENTS.md link replaced: %v, %v", fi, err)
	}
}

func TestBuildAgentsMDTeachesUIAudit(t *testing.T) {
	guide := string(BuildAgentsMD(t.TempDir()))
	for _, want := range []string{"gofastr audit ui", "browser_audit_ui"} {
		mustContain(t, guide, want)
	}
}
