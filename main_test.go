package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
)

func TestPortOverride(t *testing.T) {
	t.Setenv("PORT", "9010")
	if got := getEnv("PORT", "8080"); got != "9010" {
		t.Errorf("configured port = %q, want 9010", got)
	}
	t.Setenv("PORT", "")
	if got := getEnv("PORT", "8080"); got != "8080" {
		t.Errorf("default port = %q, want 8080", got)
	}
}

func TestDatabaseURL(t *testing.T) {
	t.Setenv("DATABASE_URL", "configured")
	if got, err := databaseURL(); err != nil || got != "configured" {
		t.Error("the configured DATABASE_URL should take precedence")
	}
	t.Setenv("DATABASE_URL", "")
	got, err := databaseURL()
	if got == "" {
		if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") {
			t.Error("a missing database URL should explain how to configure it")
		}
	} else if err != nil || !strings.HasPrefix(got, "file:") {
		t.Error("only a local SQLite file can serve as the default")
	}
}

func TestLoginReturnPath(t *testing.T) {
	page := func(target string) string {
		req := httptest.NewRequest("GET", target, nil)
		return (&LoginScreen{}).RenderCtx(app.WithRequest(t.Context(), req)).String()
	}
	plain := page("/login")
	if !strings.Contains(plain, `value="/"`) || strings.Contains(plain, "Account created.") {
		t.Error("a direct visit should return home without a registration notice")
	}
	after := page("/login?registered=1&next=/profile")
	if !strings.Contains(after, `value="/profile"`) || !strings.Contains(after, "Account created.") {
		t.Error("registration should show a confirmation and preserve the return path")
	}
}
