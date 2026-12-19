package check

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLintPartialCSSHeaderWriter_RejectsForeignWriters(t *testing.T) {
	dir := t.TempDir()
	bad := `package app

import "net/http"

func h(w http.ResponseWriter) {
	w.Header().Set("X-Gofastr-CSS", "10; names=a")
	w.Header().Add("x-gofastr-css", "10; names=a")
	w.Header()["X-Gofastr-Css"] = []string{"10; names=a"}
	_ = http.Header{"X-Gofastr-CSS": {"10; names=a"}}
}
`
	if err := os.WriteFile(filepath.Join(dir, "bad.go"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := LintPartialCSSHeaderWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 4 {
		t.Fatalf("got %d violations, want 4: %+v", len(res.Violations), res.Violations)
	}
}

func TestLintPartialCSSHeaderWriter_RequiresSafetyGatesInOwner(t *testing.T) {
	dir := t.TempDir()
	uihostDir := filepath.Join(dir, "framework", "uihost")
	if err := os.MkdirAll(uihostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	weakOwner := `package uihost

import "net/http"

type UIHost struct{}

func (ds *UIHost) writePartialCSSHeader(w http.ResponseWriter, r *http.Request, scanned string) string {
	w.Header().Set("X-Gofastr-CSS", "5; names=a")
	return "a{}"
}
`
	if err := os.WriteFile(filepath.Join(uihostDir, "partial.go"), []byte(weakOwner), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := LintPartialCSSHeaderWriter(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) != 2 {
		t.Fatalf("got %d violations for missing safety gates, want 2 (IsUnlayered + cssHasRelativeRef): %+v", len(res.Violations), res.Violations)
	}
}

func TestLintPartialCSSHeaderWriter_RepoIsClean(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	res, err := LintPartialCSSHeaderWriter(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Violations) > 0 {
		t.Fatalf("X-Gofastr-CSS writer lint failed:\n%+v", res.Violations)
	}
}
