package memory

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newTestStore(t *testing.T) (string, *Store) {
	t.Helper()
	dir := t.TempDir()
	s, err := New(dir)
	must(t, err)
	return dir, s
}

func TestSaveAndReload(t *testing.T) {
	dir, s := newTestStore(t)
	must(t, s.Save(Entry{Name: "user_role", Description: "User is a senior Go engineer", Type: TypeUser, Body: "Frame explanations in Go terms.\n"}))
	if got, err := os.ReadFile(filepath.Join(dir, "user_role.md")); err != nil || !strings.Contains(string(got), "name: user_role") {
		t.Fatalf("file err=%v content=%q", err, got)
	}
	if idx, _ := os.ReadFile(filepath.Join(dir, "MEMORY.md")); !strings.Contains(string(idx), "user_role") {
		t.Errorf("MEMORY.md missing entry: %q", idx)
	}
	s2, err := New(dir)
	must(t, err)
	if entries := s2.All(); len(entries) != 1 || entries[0].Name != "user_role" || entries[0].Type != TypeUser {
		t.Errorf("reloaded entries = %+v", entries)
	}
}

func TestByType(t *testing.T) {
	_, s := newTestStore(t)
	for _, e := range []Entry{{Name: "u", Description: "u", Type: TypeUser, Body: "a"}, {Name: "f", Description: "f", Type: TypeFeedback, Body: "b"}, {Name: "p", Description: "p", Type: TypeProject, Body: "c"}} {
		must(t, s.Save(e))
	}
	if len(s.ByType(TypeUser)) != 1 || len(s.ByType(TypeFeedback)) != 1 || len(s.ByType(TypeReference)) != 0 {
		t.Error("ByType counts mismatch")
	}
}

func TestDelete(t *testing.T) {
	dir, s := newTestStore(t)
	must(t, s.Save(Entry{Name: "x", Description: "x", Type: TypeUser, Body: "a"}))
	must(t, s.Delete("x"))
	if _, ok := s.Get("x"); ok {
		t.Error("entry not deleted from in-memory map")
	}
	if _, err := os.Stat(filepath.Join(dir, "x.md")); !os.IsNotExist(err) {
		t.Error("file not removed")
	}
}

func TestRelevantScoring(t *testing.T) {
	_, s := newTestStore(t)
	for _, e := range []Entry{
		{Name: "no-commit-binaries", Description: "Never commit binaries", Type: TypeFeedback, Body: "Audit on every commit."},
		{Name: "test-naming", Description: "Tests should be short", Type: TypeFeedback, Body: "Drop the essays."},
		{Name: "harness-plan", Description: "Harness build decisions", Type: TypeProject, Body: "v0.1 ships OpenRouter + ZAI."},
	} {
		must(t, s.Save(e))
	}
	if picks := s.Relevant("about to commit a binary", 2); len(picks) == 0 || picks[0].Name != "no-commit-binaries" {
		t.Errorf("relevant picks = %+v, want no-commit-binaries first", picks)
	}
}

func TestParseRejectsMissingFields(t *testing.T) {
	if _, err := parse("---\nname: x\n---\n\nbody\n"); err == nil {
		t.Fatal("expected error for missing description")
	}
}

func TestSaveRejectsMissingDescriptionAndUnknownType(t *testing.T) {
	_, s := newTestStore(t)
	if s.Save(Entry{Name: "a", Type: TypeUser}) == nil || s.Save(Entry{Name: "b", Description: "d", Type: "secret"}) == nil {
		t.Error("Save accepted missing description or unknown type")
	}
}

func TestSaveRejectsPathEscape(t *testing.T) {
	root, s := newTestStore(t)
	for _, name := range []string{"../escaped", "../../../etc/passwd", "sub/nested", `..\windows`, "with\x00nul"} {
		if s.Save(Entry{Name: name, Description: "d", Type: TypeUser, Body: "b"}) == nil {
			t.Errorf("Save(%q) accepted", name)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escaped.md")); err == nil {
		t.Fatal("an entry escaped the memory root")
	}
}

func TestSaveAcceptsSlugName(t *testing.T) {
	root, s := newTestStore(t)
	must(t, s.Save(Entry{Name: "user_prefers-tabs", Description: "d", Type: TypeUser, Body: "b"}))
	if _, err := os.Stat(filepath.Join(root, "user_prefers-tabs.md")); err != nil {
		t.Fatalf("entry not written: %v", err)
	}
}

func TestMemoryRedOverwriteTightened(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	dir, s := newTestStore(t)
	must(t, s.Save(Entry{Name: "user_role", Description: "Senior Go engineer", Type: TypeUser, Body: "Frame in Go terms.\n"}))
	index := filepath.Join(dir, "MEMORY.md")
	must(t, os.Chmod(index, 0o644))
	must(t, s.Save(Entry{Name: "feedback_testing", Description: "Prefers table-driven tests", Type: TypeFeedback, Body: "Audit on every commit.\n"}))
	if body, err := os.ReadFile(index); err != nil || !strings.Contains(string(body), "feedback_testing") {
		t.Fatalf("MEMORY.md err=%v body=%q", err, body)
	}
	filepermtest.AssertOwnerOnly(t, index, 0o600)
}

func TestEntryOverwriteTightened(t *testing.T) {
	dir, s := newTestStore(t)
	p := filepath.Join(dir, "user_role.md")
	must(t, os.WriteFile(p, []byte("stale"), 0o644))
	must(t, os.Chmod(p, 0o644))
	must(t, s.Save(Entry{Name: "user_role", Description: "d", Type: TypeUser, Body: "b"}))
	filepermtest.AssertOwnerOnly(t, p, 0o600)
}
