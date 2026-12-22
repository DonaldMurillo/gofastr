package main

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework"
)

// TestAnonymousRoutes checks that every page and action but the public ones turns a visitor away.
func TestAnonymousRoutes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DATABASE_URL", "file:"+filepath.Join(dir, "test.db"))
	t.Setenv("UPLOAD_DIR", filepath.Join(dir, "uploads"))
	t.Setenv("JWT_SECRET", "test-only-not-a-secret-test-only-000")
	app, _, err := buildApp()
	if err != nil {
		t.Fatal(err)
	}
	visitor := framework.TestHarness(t, app)
	for _, path := range []string{"/", "/login", "/register"} {
		visitor.Get(path).AssertStatus(t, http.StatusOK)
	}
	for _, path := range []string{
		"/welcome", "/join", "/team", "/agents", "/audit", "/search", "/board",
		"/jobs", "/jobs/create", "/customers", "/sites", "/technicians", "/job_notes", "/job_files", "/emails",
	} {
		if code := visitor.Get(path).Status(); code != http.StatusSeeOther && code != http.StatusUnauthorized {
			t.Errorf("anonymous GET %s = %d, want 303 or 401", path, code)
		}
	}
	visitor.Get("/files/uploads/job_files/file/any.png").AssertStatus(t, http.StatusUnauthorized)
	for _, path := range []string{"/welcome", "/join", "/team/invite", "/team/remove", "/agents/create", "/agents/revoke"} {
		if code := visitor.Post(path, nil).Status(); code < 300 || code == http.StatusOK {
			t.Errorf("anonymous POST %s = %d, want a refusal", path, code)
		}
	}
}
