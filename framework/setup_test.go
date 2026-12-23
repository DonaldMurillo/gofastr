package framework

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/hostenv"
)

func TestResolveSetupEnv_Off(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "off")
	mode, err := hostenv.Setup()
	if err != nil {
		t.Fatalf("hostenv.Setup: %v", err)
	}
	if mode != hostenv.SetupOff {
		t.Fatalf("expected SetupOff, got %d", mode)
	}
}

func TestResolveSetupEnv_Force(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "force")
	mode, err := hostenv.Setup()
	if err != nil {
		t.Fatalf("hostenv.Setup: %v", err)
	}
	if mode != hostenv.SetupForce {
		t.Fatalf("expected SetupForce, got %d", mode)
	}
}

func TestResolveSetupEnv_Auto(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "")
	mode, err := hostenv.Setup()
	if err != nil {
		t.Fatalf("hostenv.Setup: %v", err)
	}
	if mode != hostenv.SetupAuto {
		t.Fatalf("expected SetupAuto, got %d", mode)
	}
}

func TestResolveSetupEnv_Invalid(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "yes")
	_, err := hostenv.Setup()
	if err == nil {
		t.Fatal("expected error for invalid GOFASTR_SETUP")
	}
	if !strings.Contains(err.Error(), "yes") {
		t.Fatalf("error must name the bad value, got: %s", err.Error())
	}
}

func TestResolveSetupEnv_CaseInsensitive(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "OFF")
	mode, err := hostenv.Setup()
	if err != nil {
		t.Fatalf("hostenv.Setup: %v", err)
	}
	if mode != hostenv.SetupOff {
		t.Fatalf("expected SetupOff for 'OFF', got %d", mode)
	}
}

// TestWithSetup_NilPanics verifies WithSetup panics on nil.
func TestWithSetup_NilPanics(t *testing.T) {
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("expected panic for WithSetup(nil)")
		}
	}()
	_ = WithSetup(nil)
}

// TestWithSetup_StoresRunner verifies the runner is stored on the App.
func TestWithSetup_StoresRunner(t *testing.T) {
	mock := &mockSetupRunner{}
	app := NewApp(WithSetup(mock))
	if app.setup == nil {
		t.Fatal("expected Setup runner to be set")
	}
}

// ─── mock SetupRunner for framework-level tests ──────────────────────

type mockSetupRunner struct {
	incomplete    bool
	incompleteErr error
	canHeadless   bool
	headlessErr   error
	runStepsErr   error
	setupURL      string
}

func (m *mockSetupRunner) Incomplete(_ context.Context) (bool, error) {
	return m.incomplete, m.incompleteErr
}

func (m *mockSetupRunner) CanRunHeadless(_ context.Context) (bool, error) {
	return m.canHeadless, m.headlessErr
}

func (m *mockSetupRunner) RunSteps(_ context.Context) error {
	return m.runStepsErr
}

func (m *mockSetupRunner) Handler(_ func(), _, _ http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func (m *mockSetupRunner) SetupURL(_, _ string) string {
	return m.setupURL
}

// TestSetSetupWiresRunnerAfterNewApp pins the post-construction setup path.
// setup.HealthStep needs the *App to run readiness checks, so an app that
// wants a health step cannot pass WithSetup to NewApp, the runner does not
// exist yet. SetSetup is the supported way out; without it, the only spellings
// are an unexported field (in-package only) or re-applying the option as a
// function, which first-run.md used to document.
func TestSetSetupWiresRunnerAfterNewApp(t *testing.T) {
	app := NewApp(WithoutDefaultMiddleware())
	if app.setup != nil {
		t.Fatal("fresh app should have no setup runner")
	}
	mock := &mockSetupRunner{incomplete: true}
	if got := app.SetSetup(mock); got != app {
		t.Error("SetSetup should return the app for chaining")
	}
	if app.setup != SetupRunner(mock) {
		t.Error("SetSetup did not wire the runner")
	}
}

func TestSetSetupNilPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("SetSetup(nil) should panic like WithSetup(nil)")
		}
	}()
	NewApp(WithoutDefaultMiddleware()).SetSetup(nil)
}
