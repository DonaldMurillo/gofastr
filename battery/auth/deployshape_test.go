package auth

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

func TestCheckDeployShapeRefusesMemorySessionsOnReplicas(t *testing.T) {
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	if got := m.CheckDeployShape(framework.DeployShape{Replicas: 1}); len(got) != 0 {
		t.Fatalf("1 replica on memory sessions: %+v", got)
	}
	got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 3}))
	if len(got) != 1 || !got[0].Refuse || !strings.Contains(got[0].Problem, "3 replicas") {
		t.Fatalf("3 replicas on memory sessions, AllowInMemoryStores set: %+v", got)
	}
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	if got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 3})); len(got) != 0 {
		t.Fatalf("3 replicas on a durable store: %+v", got)
	}
}

// storeFindings drops the rate limiter findings, which every manager on
// default limits has.
func storeFindings(got []framework.DeployFinding) []framework.DeployFinding {
	var out []framework.DeployFinding
	for _, f := range got {
		if !strings.Contains(f.Problem, "rate limiters") {
			out = append(out, f)
		}
	}
	return out
}

// stubDurableSessions stands for a shared store: any SessionStore that is
// not the in-memory one.
type stubDurableSessions struct{ SessionStore }

func TestCheckDeployShapeNamesEveryMemoryStore(t *testing.T) {
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(NewTwoFAPlugin(TwoFAConfig{}))
	m.Use(NewMagicLinkPlugin(MagicLinkConfig{}))
	got := storeFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true}))
	if len(got) != 2 || !got[0].Refuse || got[1].Refuse {
		t.Fatalf("want a refusal and a warning: %+v", got)
	}
	for _, store := range []string{"2FA enrollments", "magic-link tokens"} {
		if !strings.Contains(got[0].Problem, store) || !strings.Contains(got[1].Problem, store) {
			t.Fatalf("%s not named: %+v", store, got)
		}
	}
}

// memorySessionsPlugin swaps a durable session store for the in-memory one
// in its Init, after the manager was built with the durable one.
type memorySessionsPlugin struct{}

func (memorySessionsPlugin) Name() string { return "memory-sessions" }
func (memorySessionsPlugin) Init(m *AuthManager) error {
	m.SetSessionStore(NewMemorySessionStore())
	return nil
}

func TestDeployShapeSeesASessionStoreSwappedInInit(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(),
		framework.WithSecret("0123456789abcdef0123456789abcdef"),
		framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(memorySessionsPlugin{})
	app.RegisterBattery(m)
	if err := bootErr(t, app); err == nil || !strings.Contains(err.Error(), "auth keeps sessions in memory") {
		t.Fatalf("an auth plugin swapped in memory sessions on 2 replicas: %v", err)
	}
}

// durableSessionsPlugin replaces the in-memory session store with a shared
// one in its Init.
type durableSessionsPlugin struct{}

func (durableSessionsPlugin) Name() string { return "durable-sessions" }
func (durableSessionsPlugin) Init(m *AuthManager) error {
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	return nil
}

func TestDeployShapeAcceptsASessionStoreMadeDurableInInit(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(),
		framework.WithSecret("0123456789abcdef0123456789abcdef"),
		framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	m.Use(durableSessionsPlugin{})
	app.RegisterBattery(m)
	app.OnReady(func(string) {
		go func() { _ = app.Shutdown(context.Background()) }()
	})
	if err := bootErr(t, app); err != nil {
		t.Fatalf("a durable store installed in Init was refused: %v", err)
	}
}

// bootErr starts app and returns the error that ends its boot; an app that
// serves instead fails the test.
func bootErr(t *testing.T, app *framework.App) error {
	t.Helper()
	// Serving renames os.Args[0] for the process title; tests that re-run
	// this binary read it, so put it back even when an app serves.
	argv0 := os.Args[0]
	t.Cleanup(func() { os.Args[0] = argv0 })
	done := make(chan error, 1)
	go func() { done <- app.Start("127.0.0.1:0") }()
	select {
	case err := <-done:
		return err
	case <-time.After(30 * time.Second):
		t.Fatal("the app served instead of refusing its deploy shape")
		return nil
	}
}

// A manager set up with Init(app), never registered as a battery, is how
// generated apps and the auth quickstart wire auth; the boot still asks it.
func TestInitAppChecksTheDeployShape(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(),
		framework.WithSecret("0123456789abcdef0123456789abcdef"),
		framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	if err := m.Init(app); err != nil {
		t.Fatal(err)
	}
	if err := bootErr(t, app); err == nil || !strings.Contains(err.Error(), "auth keeps sessions in memory") {
		t.Fatalf("boot with memory sessions on 2 replicas: %v", err)
	}
}

func TestCheckDeployShapeSkipsWorkers(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(), framework.WithRole(framework.RoleWorker))
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	if err := m.Init(app); err != nil {
		t.Fatal(err)
	}
	if got := m.CheckDeployShape(framework.DeployShape{Replicas: 3}); len(got) != 0 {
		t.Fatalf("worker replicas, which resolve no sessions, got findings: %+v", got)
	}
}
