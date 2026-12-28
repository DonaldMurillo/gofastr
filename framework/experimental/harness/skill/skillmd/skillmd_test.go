package skillmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseBytesMinimal(t *testing.T) {
	if s, err := ParseBytes([]byte("---\nname: read-files\ndescription: Reads files for the agent\n---\n\nThis is the skill body.\n")); err != nil || s.Name != "read-files" || s.Description != "Reads files for the agent" || !strings.Contains(s.Body, "skill body") {
		t.Fatalf("s=%+v err=%v", s, err)
	}
}
func TestParseTriggers(t *testing.T) {
	if s, err := ParseBytes([]byte("---\nname: gofastr-ui\ndescription: GoFastr UI\ntriggers:\n  - \"*.tsx\"\n  - \"core-ui/**\"\n  - SSR\n---\n\nbody\n")); err != nil || len(s.Triggers) != 3 || s.Triggers[0] != "*.tsx" || s.Triggers[2] != "SSR" {
		t.Fatalf("triggers=%v err=%v", s.Triggers, err)
	}
}
func TestValidateRejectsBadName(t *testing.T) {
	if _, err := ParseBytes([]byte("---\nname: BadName_With_Underscores\ndescription: x\n---\n\nbody\n")); err == nil {
		t.Fatal("expected error for invalid chars")
	}
}
func TestValidateRequiresName(t *testing.T) {
	if _, err := ParseBytes([]byte("---\ndescription: x\n---\n\nbody\n")); err == nil {
		t.Fatal("expected error for missing name")
	}
}
func TestParseFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "SKILL.md")
	_ = os.WriteFile(path, []byte("---\nname: x\ndescription: y\n---\n\nbody\n"), 0o644)
	if s, err := Parse(path); err != nil || s.SHA256 == "" || s.Dir != dir {
		t.Fatalf("s=%+v err=%v", s, err)
	}
}
func TestParseRefusesSymlinkedSKILLmd(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "SKILL.md")
	mustOK(t, os.WriteFile(target, []byte("---\nname: x\ndescription: outside\n---\n\nOUTSIDE"), 0o644))
	path := filepath.Join(dir, "SKILL.md")
	if err := os.Symlink(target, path); err != nil {
		t.Skip(err)
	}
	if s, err := Parse(path); err == nil {
		t.Fatalf("Parse escaped via symlink: %q", s.Body)
	}
}
func TestParseFollowsALinkInsideTheDirectory(t *testing.T) {
	dir := t.TempDir()
	mustOK(t, os.WriteFile(filepath.Join(dir, "other.md"), []byte("---\nname: x\ndescription: inside\n---\n\nINSIDE"), 0o644))
	path := filepath.Join(dir, "SKILL.md")
	if err := os.Symlink("other.md", path); err != nil {
		t.Skip(err)
	}
	if s, err := Parse(path); err != nil || (s.Body != "\nINSIDE" && s.Body != "INSIDE") {
		t.Fatalf("s=%+v err=%v", s, err)
	}
}
func TestParseBytesEnforcesSpecLimits(t *testing.T) {
	doc := func(name, desc string) []byte {
		return []byte("---\nname: " + name + "\ndescription: " + desc + "\n---\nbody")
	}
	for label, src := range map[string][]byte{
		"name over 64": doc(strings.Repeat("a", 65), "d"), "description missing": doc("ok", ""),
		"description over 1024": doc("ok", strings.Repeat("d", 1025)), "no frontmatter": []byte("xxxname: ok\ndescription: d\n---\nbody"),
	} {
		if _, err := ParseBytes(src); err == nil {
			t.Errorf("%s: ParseBytes accepted it", label)
		}
	}
	if _, err := ParseBytes(doc(strings.Repeat("a", 64), strings.Repeat("d", 1024))); err != nil {
		t.Errorf("limits inclusive: %v", err)
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
