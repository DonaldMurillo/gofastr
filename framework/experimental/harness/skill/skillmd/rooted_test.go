package skillmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseRefusesSymlinkedSKILLmd(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "SKILL.md")
	if err := os.WriteFile(target, []byte("---\nname: x\ndescription: outside\n---\n\nOUTSIDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if s, err := Parse(path); err == nil {
		t.Fatalf("Parse read through a symlinked SKILL.md: %q", s.Body)
	}
}

// A link to another file in the same directory stays inside the root, so
// it is read: the rule refuses escapes, not symlinks as such.
func TestParseFollowsALinkInsideTheDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "other.md"), []byte("---\nname: x\ndescription: inside\n---\n\nINSIDE"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "SKILL.md")
	if err := os.Symlink("other.md", path); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	s, err := Parse(path)
	if err != nil {
		t.Fatalf("Parse refused a SKILL.md linking inside its own directory: %v", err)
	}
	if s.Body != "\nINSIDE" && s.Body != "INSIDE" {
		t.Fatalf("body = %q, want the linked file's", s.Body)
	}
}
