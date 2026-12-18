package agentscmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The embedded copy under cmd/gofastr/internal/agentscmd/embedded/ must
// stay byte-equal to
// the canonical skill source in .claude/skills/gofastr-host/SKILL.md.
// If they drift, the binary ships stale content.
//
//gofastr:test-reads .claude/skills/gofastr-host/SKILL.md
func TestEmbeddedHostSkillMatchesRepo(t *testing.T) {
	repoCopy, err := os.ReadFile("../../../../.claude/skills/gofastr-host/SKILL.md")
	if err != nil {
		t.Fatalf("read repo SKILL.md: %v", err)
	}
	if gofastrHostSkill != string(repoCopy) {
		t.Fatalf("embedded skill drifted from .claude/skills/gofastr-host/SKILL.md — copy the latter over cmd/gofastr/internal/agentscmd/embedded/gofastr-host-skill.md")
	}
	// The skill points at AGENTS.md and the lookups rather than restating
	// them; line breaks are folded so a reflow does not count as a loss.
	flat := strings.Join(strings.Fields(gofastrHostSkill), " ")
	for _, want := range []string{
		"`AGENTS.md` is the guide",
		"`gofastr docs --grep <term>`",
		"<pkg>/agents.md",
		"`gofastr new component <slug>`",
		"`gofastr verify`",
		"sets `GOFASTR_DEV=1`",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("embedded host skill missing %q", want)
		}
	}
	if n := len(gofastrHostSkill); n > 2048 {
		t.Errorf("host skill is %d bytes; the onboarding budget gives it 2 KiB", n)
	}
}

func TestWriteHostSkillDropsFileWithFrontmatter(t *testing.T) {
	dir := t.TempDir()
	if err := WriteHostSkill(dir, false); err != nil {
		t.Fatalf("writeHostSkill: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, ".claude/skills/gofastr-host/SKILL.md"))
	if err != nil {
		t.Fatalf("read written skill: %v", err)
	}
	body := string(got)
	normalized := strings.ReplaceAll(body, "\r\n", "\n")
	if !strings.HasPrefix(normalized, "---\n") {
		t.Fatalf("written skill missing frontmatter:\n%s", body[:120])
	}
	if !strings.Contains(body, "name: gofastr-host") {
		t.Fatal("written skill missing name field")
	}
	if !strings.Contains(body, "Don't reinvent") {
		t.Fatal("written skill missing the reinvent-guidance heading")
	}
}

func TestWriteHostSkillRejectsRegularFileRoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "project")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteHostSkill(path, false); err == nil {
		t.Fatal("WriteHostSkill accepted a regular file as the project root")
	}
}
