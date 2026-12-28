package context

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func repoDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o700))
	return dir
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0o700))
	must(t, os.WriteFile(p, []byte(body), 0o600))
}

func mustRead(t *testing.T, dir string, sources ...string) []Section {
	t.Helper()
	sections, err := (&Reader{WorkingDir: dir, Sources: sources}).Read()
	must(t, err)
	return sections
}

func TestReadAGENTSMDWalkUpward(t *testing.T) {
	root := repoDir(t)
	writeFile(t, filepath.Join(root, "AGENTS.md"), "root rule")
	writeFile(t, filepath.Join(root, "a", "AGENTS.md"), "nested rule")
	must(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o700))
	if got := mustRead(t, filepath.Join(root, "a", "b"), "AGENTS.md"); len(got) != 2 || !strings.Contains(got[0].Body, "nested") || !strings.Contains(got[1].Body, "root") || got[0].SHA256 == "" {
		t.Fatalf("sections = %+v", got)
	}
}

func TestReadFallbackFiles(t *testing.T) {
	root := repoDir(t)
	for _, f := range []string{"CLAUDE.md", ".cursorrules", "GEMINI.md"} {
		writeFile(t, filepath.Join(root, f), f)
	}
	var srcs []string
	for _, s := range mustRead(t, root, "CLAUDE.md", ".cursorrules", "GEMINI.md") {
		srcs = append(srcs, s.Source)
	}
	if !slices.Equal(srcs, []string{"claude-md", "cursorrules", "gemini-md"}) {
		t.Errorf("sources = %v", srcs)
	}
}

func TestReadMissingFilesSilent(t *testing.T) {
	if got := mustRead(t, repoDir(t), "AGENTS.md", "CLAUDE.md"); len(got) != 0 {
		t.Errorf("got %d sections, want 0", len(got))
	}
}

func TestReadRejectsUnknownSource(t *testing.T) {
	if _, err := (&Reader{WorkingDir: t.TempDir(), Sources: []string{"mystery.txt"}}).Read(); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatalf("err = %v, want unknown source error", err)
	}
}

func TestNormalizeNewlines(t *testing.T) {
	if got := nlNorm.Replace("a\r\nb\rc\n"); got != "a\nb\nc\n" {
		t.Errorf("normalize = %q", got)
	}
}

func TestReadRefusesSymlinkEscape(t *testing.T) {
	secret, dir := filepath.Join(t.TempDir(), "id_ed25519"), repoDir(t)
	writeFile(t, secret, "PRIVATE KEY BYTES")
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if err := os.Symlink(secret, filepath.Join(dir, name)); err != nil {
			t.Skip("symlinks unavailable:", err)
		}
	}
	for _, s := range mustRead(t, dir, "AGENTS.md", "CLAUDE.md") {
		if strings.Contains(s.Body, "PRIVATE KEY") {
			t.Fatalf("%s read through a symlink out of the repo", s.Path)
		}
	}
}

func TestReadFollowsSymlinkInsideDir(t *testing.T) {
	dir := repoDir(t)
	writeFile(t, filepath.Join(dir, "rules.md"), "inside rule")
	if err := os.Symlink("rules.md", filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if got := mustRead(t, dir, "AGENTS.md"); len(got) != 1 || got[0].Body != "inside rule" {
		t.Fatalf("sections = %+v", got)
	}
}

func TestReadSkipsOversizedFile(t *testing.T) {
	dir := repoDir(t)
	writeFile(t, filepath.Join(dir, "AGENTS.md"), strings.Repeat("x", maxContextFileBytes+1))
	if got := mustRead(t, dir, "AGENTS.md"); len(got) != 0 {
		t.Fatalf("oversized file read: %d bytes", len(got[0].Body))
	}
}

func TestReadRefusesLinkedGithubDir(t *testing.T) {
	outside, dir := t.TempDir(), repoDir(t)
	writeFile(t, filepath.Join(outside, "copilot-instructions.md"), "PRIVATE")
	if err := os.Symlink(outside, filepath.Join(dir, ".github")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	if got := mustRead(t, dir, ".github/copilot-instructions.md"); len(got) != 0 {
		t.Fatalf("read through a linked .github: %+v", got)
	}
}

func TestReadStopsAtRepoRoot(t *testing.T) {
	outer := t.TempDir()
	repo := filepath.Join(outer, "repo")
	writeFile(t, filepath.Join(outer, "AGENTS.md"), "outside repo")
	must(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o700))
	writeFile(t, filepath.Join(repo, "AGENTS.md"), "repo rule")
	if got := mustRead(t, repo, "AGENTS.md"); len(got) != 1 || got[0].Body != "repo rule" {
		t.Fatalf("sections = %+v", got)
	}
}

func TestReadSkipsRefusedFileKeepsRest(t *testing.T) {
	root := repoDir(t)
	writeFile(t, filepath.Join(root, "AGENTS.md"), "root rule")
	writeFile(t, filepath.Join(root, "sub", "AGENTS.md"), strings.Repeat("x", maxContextFileBytes+1))
	if got := mustRead(t, filepath.Join(root, "sub"), "AGENTS.md"); len(got) != 1 || got[0].Body != "root rule" {
		t.Fatalf("sections = %+v", got)
	}
}
