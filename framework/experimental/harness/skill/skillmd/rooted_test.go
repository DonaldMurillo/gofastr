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
