package setup

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

func servedLikeFramework(r *Runner) (http.Handler, *atomic.Int32) {
	realApp := http.NewServeMux()
	for _, p := range []string{"/{$}", "/orders"} {
		realApp.HandleFunc("GET "+p, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "real app") })
	}
	var cell atomic.Pointer[http.Handler]
	var swaps atomic.Int32
	var once sync.Once
	setupH := r.Handler(func() {
		once.Do(func() {
			swaps.Add(1)
			var h http.Handler = realApp
			cell.Store(&h)
		})
	}, nil, nil)
	cell.Store(&setupH)
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		(*cell.Load()).ServeHTTP(w, req)
	}), &swaps
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestSwap_PreSetupReturns503(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doGet(h, "/some/path"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", w.Code)
	}
}

func TestSwap_HealthzReturns200(t *testing.T) {
	done := false
	healthz := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}
	h := buildTestRunner(t, true, &done).Handler(func() {}, healthz, nil)
	if w := doGet(h, "/healthz"); w.Code != http.StatusOK {
		t.Fatalf("expected 200 for /healthz, got %d", w.Code)
	}
}

func TestSwap_WizardCompletesAndSwaps(t *testing.T) {
	var swapped atomic.Int32
	done := false
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done, nil },
		Steps: []Step{{
			Name:   "create",
			Fields: []Field{{Name: "NAME", Label: i18n.Define("setup_test.name", "Name")}},
			Run:    func(context.Context, map[string]string) error { done = true; return nil },
		}},
	})
	h := r.Handler(func() { swapped.Store(1) }, nil, nil)
	if w := doGet(h, "/"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("pre-setup GET /: got %d, want 503", w.Code)
	}
	if w := doGet(h, "/setup"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "create") {
		t.Fatalf("GET /setup: code=%d missing step name", w.Code)
	}
	if w := doPost(h, "/setup", "NAME=alice", nil); w.Code != http.StatusOK || swapped.Load() != 1 || !done {
		t.Fatalf("POST /setup: code=%d swapped=%d done=%v", w.Code, swapped.Load(), done)
	}
}

func TestSwap_PRGRedirectBetweenSteps(t *testing.T) {
	done := false
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done, nil },
		Steps: []Step{
			{Name: "first", Fields: []Field{{Name: "A", Label: i18n.Define("setup_test.a", "A")}}, Run: func(context.Context, map[string]string) error { return nil }},
			{Name: "second", Fields: []Field{{Name: "B", Label: i18n.Define("setup_test.b", "B")}}, Run: func(context.Context, map[string]string) error { done = true; return nil }},
		},
	})
	if w := doPost(r.Handler(func() {}, nil, nil), "/setup", "A=value", nil); w.Code != http.StatusSeeOther {
		t.Fatalf("expected 303 PRG redirect, got %d", w.Code)
	}
}

func TestSwap_CrashMidSetupReEnters(t *testing.T) {
	done := false
	steps := []Step{
		{Name: "first", Fields: []Field{{Name: "A"}}, Run: func(context.Context, map[string]string) error { return nil }},
		{Name: "second", Fields: []Field{{Name: "B"}}, Run: func(context.Context, map[string]string) error { done = true; return nil }},
	}
	r := New(Config{DisableToken: true, Complete: func(context.Context) (bool, error) { return done, nil }, Steps: steps})
	r.currentStep = 1
	ctx := context.Background()
	if inc, err := r.Incomplete(ctx); err != nil || !inc {
		t.Fatalf("Incomplete after crash = %v, %v; want true", inc, err)
	}
	r2 := New(Config{DisableToken: true, Complete: func(context.Context) (bool, error) { return done, nil }, Steps: steps})
	if inc, _ := r2.Incomplete(ctx); !inc {
		t.Fatal("new Runner after crash must report incomplete")
	}
}

func TestHeadless_AllEnvPresent(t *testing.T) {
	t.Setenv("HL_NAME", "alice")
	var stepRan bool
	r := New(Config{
		Complete: func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name:   "s1",
			Fields: []Field{{Name: "NAME", EnvVar: "HL_NAME"}},
			Run: func(_ context.Context, vals map[string]string) error {
				if vals["NAME"] != "alice" {
					t.Fatalf("NAME = %q, want alice", vals["NAME"])
				}
				stepRan = true
				return nil
			},
		}},
	})
	if can, err := r.CanRunHeadless(context.Background()); err != nil || !can {
		t.Fatalf("CanRunHeadless = %v, %v", can, err)
	}
	if err := r.RunSteps(context.Background()); err != nil || !stepRan {
		t.Fatalf("RunSteps err=%v stepRan=%v", err, stepRan)
	}
}

func TestHeadless_BadPasswordFails(t *testing.T) {
	t.Setenv("HL_PW", "short")
	r := New(Config{
		Complete: func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name: "s1",
			Fields: []Field{{Name: "PW", EnvVar: "HL_PW", Validate: func(v string) error {
				if len(v) < 8 {
					return io.ErrUnexpectedEOF
				}
				return nil
			}}},
			Run: func(context.Context, map[string]string) error { return nil },
		}},
	})
	if err := r.RunSteps(context.Background()); err == nil {
		t.Fatal("expected validation error for short password")
	}
}

func TestConsumerGating_DeferredUntilSwap(t *testing.T) {
	var started atomic.Int32
	done := false
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done, nil },
		Steps:        []Step{{Name: "s1", Fields: []Field{{Name: "X"}}, Run: func(context.Context, map[string]string) error { done = true; return nil }}},
	})
	h := r.Handler(func() { started.Store(1) }, nil, nil)
	if started.Load() != 0 {
		t.Fatal("consumer started before setup completed")
	}
	if w := doPost(h, "/setup", "X=val", nil); w.Code != http.StatusOK || started.Load() != 1 {
		t.Fatalf("code=%d started=%d, want 200 and 1", w.Code, started.Load())
	}
}

func TestAdminStep_CreatesAdminWithRole(t *testing.T) {
	mgr, db := setupAuthManager(t)
	ctx := context.Background()
	step, completeFn := AdminStep(mgr, db, "auth_users")
	if done, err := completeFn(ctx); err != nil || done {
		t.Fatalf("before: done=%v err=%v", done, err)
	}
	if err := step.Run(ctx, map[string]string{"ADMIN_EMAIL": "admin@test.com", "ADMIN_PASSWORD": "securepass123"}); err != nil {
		t.Fatalf("AdminStep.Run: %v", err)
	}
	if done, err := completeFn(ctx); err != nil || !done {
		t.Fatalf("after: done=%v err=%v", done, err)
	}
	user, hash, err := mgr.UserStore().FindByEmail(ctx, "admin@test.com")
	if err != nil {
		t.Fatalf("FindByEmail: %v", err)
	}
	if !slices.Contains(user.GetRoles(), "admin") {
		t.Fatalf("expected role admin, got %v", user.GetRoles())
	}
	if !auth.CheckPassword("securepass123", hash) {
		t.Fatal("password hash did not verify")
	}
}

func TestAdminStep_WeakPasswordFails(t *testing.T) {
	mgr, db := setupAuthManager(t)
	step, _ := AdminStep(mgr, db, "auth_users")
	if err := step.Fields[1].Validate("short"); err == nil {
		t.Fatal("expected error for short password")
	}
}

func TestAdminStep_DuplicateEmailFails(t *testing.T) {
	mgr, db := setupAuthManager(t)
	ctx := context.Background()
	step, _ := AdminStep(mgr, db, "auth_users")
	if err := step.Run(ctx, map[string]string{"ADMIN_EMAIL": "admin@test.com", "ADMIN_PASSWORD": "securepass123"}); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	if err := step.Run(ctx, map[string]string{"ADMIN_EMAIL": "admin@test.com", "ADMIN_PASSWORD": "anotherpass123"}); err == nil {
		t.Fatal("expected error for duplicate email")
	}
}

func TestAdminStep_EmailRequired(t *testing.T) {
	mgr, db := setupAuthManager(t)
	step, _ := AdminStep(mgr, db, "auth_users")
	if err := step.Fields[0].Validate(""); err == nil {
		t.Fatal("expected error for empty email")
	}
	if err := step.Fields[0].Validate("valid@test.com"); err != nil {
		t.Fatalf("valid email should pass: %v", err)
	}
}

func TestAdminStep_EnvVars(t *testing.T) {
	mgr, db := setupAuthManager(t)
	step, _ := AdminStep(mgr, db, "auth_users")
	if step.Fields[0].EnvVar != "GOFASTR_ADMIN_EMAIL" || step.Fields[1].EnvVar != "GOFASTR_ADMIN_PASSWORD" || !step.Fields[1].Secret {
		t.Fatalf("unexpected admin step fields: %+v", step.Fields)
	}
}

func TestRender_PageContainsComponents(t *testing.T) {
	r := New(Config{
		DisableToken: true,
		Title:        i18n.Define("setup_test.title", "Test Setup"),
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps:        []Step{{Name: "step1", Fields: []Field{{Name: "X", Label: i18n.Define("setup_test.x", "X")}}}},
	})
	body := doGet(r.Handler(func() {}, nil, nil), "/setup").Body.String()
	for _, marker := range []string{`data-cui-comp="ui-auth-card"`, `data-cui-comp="ui-progress-steps"`, `data-cui-comp="ui-form"`} {
		if !strings.Contains(body, marker) {
			t.Errorf("wizard body lacks %s", marker)
		}
	}
	if strings.Contains(body, "<style") {
		t.Error("wizard must not contain inline <style> tags")
	}
}

func TestAdminStep_CustomTableName(t *testing.T) {
	const customTable = "my_app_users"
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE ` + customTable + ` (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL DEFAULT '', roles TEXT DEFAULT '[]', password_set BOOLEAN NOT NULL DEFAULT FALSE)`); err != nil {
		t.Fatalf("create custom table: %v", err)
	}
	mgr := auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: auth.NewEntityUserStore(db, customTable), DevMode: true})
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("auth Init: %v", err)
	}
	step, completeFn := AdminStep(mgr, db, customTable)
	ctx := context.Background()
	if done, err := completeFn(ctx); err != nil || done {
		t.Fatalf("before: done=%v err=%v", done, err)
	}
	if err := step.Run(ctx, map[string]string{"ADMIN_EMAIL": "admin@test.com", "ADMIN_PASSWORD": "securepass123"}); err != nil {
		t.Fatalf("AdminStep.Run: %v", err)
	}
	if done, err := completeFn(ctx); err != nil || !done {
		t.Fatalf("after: done=%v err=%v", done, err)
	}
}

func TestAdminStep_EmptyTablePanics(t *testing.T) {
	mgr, db := setupAuthManager(t)
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for empty usersTable")
		}
	}()
	AdminStep(mgr, db, "")
}

func TestSwap_CompleteStuckFalseIsHonest(t *testing.T) {
	var swapped atomic.Int32
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps:        []Step{{Name: "create", Fields: []Field{{Name: "NAME", Label: i18n.Define("setup_test.name", "Name")}}, Run: func(context.Context, map[string]string) error { return nil }}},
	})
	body := doPost(r.Handler(func() { swapped.Store(1) }, nil, nil), "/setup", "NAME=alice", nil).Body.String()
	if swapped.Load() != 0 || strings.Contains(body, "Setup Complete") || !strings.Contains(body, "incomplete") {
		t.Fatalf("swapped=%d body=%.200s", swapped.Load(), body)
	}
}

func TestSwap_CompleteErrorRecovers(t *testing.T) {
	var swapped atomic.Int32
	var failing atomic.Bool
	failing.Store(true)
	ran := false
	r := New(Config{
		DisableToken: true,
		Complete: func(context.Context) (bool, error) {
			if failing.Load() {
				return false, errors.New("db hiccup")
			}
			return ran, nil
		},
		Steps: []Step{{Name: "create", Fields: []Field{{Name: "NAME", Label: i18n.Define("setup_test.name", "Name")}}, Run: func(context.Context, map[string]string) error { ran = true; return nil }}},
	})
	h := r.Handler(func() { swapped.Store(1) }, nil, nil)
	if w := doPost(h, "/setup", "NAME=alice", nil); strings.Contains(w.Body.String(), "Setup Complete") || swapped.Load() != 0 || ran {
		t.Fatalf("while erroring: swapped=%d ran=%v", swapped.Load(), ran)
	}
	failing.Store(false)
	if w := doPost(h, "/setup", "NAME=alice", nil); swapped.Load() != 1 || !strings.Contains(w.Body.String(), "Setup Complete") {
		t.Fatalf("after heal: code=%d swapped=%d", w.Code, swapped.Load())
	}
}

func TestForceKeepsWizardUntilStepsRun(t *testing.T) {
	t.Setenv("GOFASTR_SETUP", "force")
	var runs atomic.Int32
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return true, nil },
		Steps:        []Step{{Name: "rescue", Fields: []Field{{Name: "A", Label: i18n.Define("setup_test.a", "A")}}, Run: func(context.Context, map[string]string) error { runs.Add(1); return nil }}},
	})
	h, swaps := servedLikeFramework(r)
	if w := doGet(h, "/setup"); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Setup Complete") || swaps.Load() != 0 {
		t.Fatalf("force GET: code=%d swaps=%d", w.Code, swaps.Load())
	}
	if w := doPost(h, "/setup", "A=x", nil); runs.Load() != 1 || !strings.Contains(w.Body.String(), "Setup Complete") || swaps.Load() != 1 {
		t.Fatalf("force POST: code=%d runs=%d swaps=%d", w.Code, runs.Load(), swaps.Load())
	}
	if w := doGet(h, "/"); w.Body.String() != "real app" {
		t.Fatalf("after wizard / served %q", w.Body.String())
	}
}

func TestWizardRunsStepsAfterComplete(t *testing.T) {
	var done atomic.Bool
	var healthRuns atomic.Int32
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done.Load(), nil },
		Steps: []Step{
			{Name: "admin", Fields: []Field{{Name: "A", Label: i18n.Define("setup_test.a", "A")}}, Run: func(context.Context, map[string]string) error { done.Store(true); return nil }},
			{Name: "health", Run: func(context.Context, map[string]string) error { healthRuns.Add(1); return nil }},
		},
	})
	h, swaps := servedLikeFramework(r)
	if w := doPost(h, "/setup", "A=x", nil); w.Code != http.StatusSeeOther || swaps.Load() != 0 {
		t.Fatalf("step 1 POST: code=%d swaps=%d", w.Code, swaps.Load())
	}
	if w := doGet(h, "/setup"); strings.Contains(w.Body.String(), "Setup Complete") || !strings.Contains(w.Body.String(), "health") || swaps.Load() != 0 {
		t.Fatalf("GET step 2: code=%d swaps=%d", w.Code, swaps.Load())
	}
	if w := doPost(h, "/setup", "", nil); healthRuns.Load() != 1 || !strings.Contains(w.Body.String(), "Setup Complete") || swaps.Load() != 1 {
		t.Fatalf("step 2 POST: code=%d healthRuns=%d swaps=%d", w.Code, healthRuns.Load(), swaps.Load())
	}
}

func TestNoSwapWhileFirstStepRuns(t *testing.T) {
	var done atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done.Load(), nil },
		Steps: []Step{
			{Name: "admin", Fields: []Field{{Name: "A"}}, Run: func(context.Context, map[string]string) error {
				done.Store(true)
				close(started)
				<-release
				return nil
			}},
			{Name: "health", Run: func(context.Context, map[string]string) error { return nil }},
		},
	})
	h, swaps := servedLikeFramework(r)
	posted := make(chan int)
	go func() { posted <- doPost(h, "/setup", "A=x", nil).Code }()
	<-started
	w := doGet(h, "/setup")
	close(release)
	if code := <-posted; code != http.StatusSeeOther {
		t.Fatalf("step 1 POST = %d, want 303", code)
	}
	if swaps.Load() != 0 || strings.Contains(w.Body.String(), "Setup Complete") {
		t.Fatalf("GET during step 1: swaps=%d", swaps.Load())
	}
}

func TestWizardDoneWhenCompleteAtEntry(t *testing.T) {
	var runs atomic.Int32
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return true, nil },
		Steps:        []Step{{Name: "s", Fields: []Field{{Name: "A"}}, Run: func(context.Context, map[string]string) error { runs.Add(1); return nil }}},
	})
	h, swaps := servedLikeFramework(r)
	if w := doGet(h, "/setup"); !strings.Contains(w.Body.String(), "Setup Complete") || swaps.Load() != 1 || runs.Load() != 0 {
		t.Fatalf("swaps=%d runs=%d", swaps.Load(), runs.Load())
	}
}

func newRecheckReplica(t *testing.T) (*Runner, *atomic.Bool, *atomic.Int32, *fakeClock) {
	t.Helper()
	var done atomic.Bool
	var probes atomic.Int32
	r := New(Config{
		Complete: func(context.Context) (bool, error) { probes.Add(1); return done.Load(), nil },
		Steps:    []Step{{Name: "s", Fields: []Field{{Name: "A"}}, Run: func(context.Context, map[string]string) error { return nil }}},
	})
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	r.now = clk.now
	return r, &done, &probes, clk
}

func testCompletedElsewhereAppPath(t *testing.T) {
	r, done, probes, clk := newRecheckReplica(t)
	h, swaps := servedLikeFramework(r)
	if w := doGet(h, "/orders"); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("before completion: %d, want 503", w.Code)
	}
	done.Store(true)
	before := probes.Load()
	for range 20 {
		if w := doGet(h, "/orders"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("inside interval: %d, want 503", w.Code)
		}
	}
	if probes.Load()-before != 0 {
		t.Fatalf("probed %d times inside interval", probes.Load()-before)
	}
	clk.advance(time.Second)
	w := doGet(h, "/orders")
	if swaps.Load() != 1 || w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/orders" {
		t.Fatalf("after interval: swaps=%d code=%d loc=%q", swaps.Load(), w.Code, w.Header().Get("Location"))
	}
	if w = doGet(h, "/orders"); w.Body.String() != "real app" {
		t.Fatalf("after swap /orders served %q", w.Body.String())
	}
}

func testCompletedElsewhereNotComplete(t *testing.T) {
	r, _, _, clk := newRecheckReplica(t)
	h, swaps := servedLikeFramework(r)
	for range 3 {
		if doGet(h, "/setup").Code != http.StatusForbidden || doGet(h, "/orders").Code != http.StatusServiceUnavailable {
			t.Fatal("unexpected status while incomplete")
		}
		clk.advance(time.Second)
	}
	if swaps.Load() != 0 {
		t.Fatal("swapped while Complete reports false")
	}
}

func TestCompletedElsewhereSwapsOnAnyPath(t *testing.T) {
	t.Run("app path", testCompletedElsewhereAppPath)
	t.Run("double-slash path", func(t *testing.T) {
		r, done, _, clk := newRecheckReplica(t)
		h, _ := servedLikeFramework(r)
		done.Store(true)
		clk.advance(time.Second)
		if w := doGet(h, "//evil.example/x?q=1"); w.Code != http.StatusTemporaryRedirect || w.Header().Get("Location") != "/evil.example/x?q=1" {
			t.Fatalf("code=%d loc=%q", w.Code, w.Header().Get("Location"))
		}
	})
	t.Run("setup without cookie", func(t *testing.T) {
		r, done, _, _ := newRecheckReplica(t)
		h, swaps := servedLikeFramework(r)
		done.Store(true)
		if w := doGet(h, "/setup"); swaps.Load() != 1 || !strings.Contains(w.Body.String(), "Setup Complete") {
			t.Fatalf("code=%d swaps=%d", w.Code, swaps.Load())
		}
	})
	t.Run("not complete", testCompletedElsewhereNotComplete)
	t.Run("force", func(t *testing.T) {
		t.Setenv("GOFASTR_SETUP", "force")
		r, done, _, _ := newRecheckReplica(t)
		h, swaps := servedLikeFramework(r)
		done.Store(true)
		if doGet(h, "/orders").Code != http.StatusServiceUnavailable || swaps.Load() != 0 {
			t.Fatal("force mode must return 503 and not swap")
		}
	})
}

func TestRecheckOnePerInterval(t *testing.T) {
	var probes atomic.Int32
	r := New(Config{
		Complete: func(context.Context) (bool, error) { probes.Add(1); return false, nil },
		Steps:    []Step{{Name: "s", Run: func(context.Context, map[string]string) error { return nil }}},
	})
	clk := &fakeClock{t: time.Unix(1_700_000_000, 0)}
	r.now = clk.now
	h := r.Handler(func() {}, nil, nil)
	var wg sync.WaitGroup
	gate := make(chan struct{})
	for range 64 {
		wg.Go(func() { <-gate; h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/x", nil)) })
	}
	close(gate)
	wg.Wait()
	if got := probes.Load(); got != 1 {
		t.Fatalf("64 concurrent 503s probed Complete %d times, want 1", got)
	}
}

func TestSetupProbeErrorFailsClosed(t *testing.T) {
	var runs atomic.Int32
	r := New(Config{
		DisableToken: true,
		Steps: []Step{{
			Name:   "Create Admin",
			Fields: []Field{{Name: "ADMIN_EMAIL", Label: i18n.Define("setup_test.admin_email", "Admin email"), EnvVar: "GOFASTR_ADMIN_EMAIL", Validate: func(string) error { return nil }}},
			Run:    func(context.Context, map[string]string) error { runs.Add(1); return nil },
		}},
		Complete: func(context.Context) (bool, error) { return false, errors.New("probe unreachable") },
	})
	w := doPost(r.Handler(func() {}, nil, nil), "/setup", url.Values{"ADMIN_EMAIL": {"attacker@example.com"}}.Encode(), nil)
	if runs.Load() != 0 {
		t.Fatalf("step.Run executed %d times while probe errored (status %d)", runs.Load(), w.Code)
	}
}

func TestSetupTokenNotReplayableAsCookie(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	leaked := r.token
	if w := doGet(h, "/setup?token="+leaked); w.Code != http.StatusSeeOther {
		t.Fatalf("exchange returned %d, want 303", w.Code)
	}
	w := getWithCookie(h, "/setup", &http.Cookie{Name: setupCookieName, Value: leaked})
	if w.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: [setup] exchanged token replayed as cookie returned %d, want 403", w.Code)
	}
}

func TestRunStepsRefusesWhenComplete(t *testing.T) {
	var runs atomic.Int32
	r := New(Config{
		Complete: func(context.Context) (bool, error) { return true, nil },
		Steps: []Step{{
			Name:   "Create Admin",
			Fields: []Field{{Name: "ADMIN_EMAIL", Label: i18n.Define("setup_test.admin_email", "Admin email")}},
			Run:    func(context.Context, map[string]string) error { runs.Add(1); return nil },
		}},
	})
	_ = r.RunSteps(context.Background())
	if runs.Load() != 0 {
		t.Fatalf("SECURITY: [setup] RunSteps ran %d steps when Complete=true", runs.Load())
	}
}

func TestSetupFormCapsBody(t *testing.T) {
	var runs atomic.Int32
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps:        []Step{{Name: "probe", Run: func(context.Context, map[string]string) error { runs.Add(1); return nil }}},
	})
	w := doPost(r.Handler(func() {}, nil, nil), "/setup", "pad="+strings.Repeat("a", 4<<20), nil)
	if w.Code != http.StatusRequestEntityTooLarge || runs.Load() != 0 {
		t.Errorf("SECURITY: [setup-body-cap] status=%d runs=%d, want 413 and 0", w.Code, runs.Load())
	}
}

func TestSetupForceReRunsCompletedSteps(t *testing.T) {
	newRunner := func(runs *atomic.Int32) *Runner {
		return New(Config{
			DisableToken: true,
			Complete:     func(context.Context) (bool, error) { return true, nil },
			Steps:        []Step{{Name: "probe", Run: func(context.Context, map[string]string) error { runs.Add(1); return nil }}},
		})
	}
	t.Run("wizard submit", func(t *testing.T) {
		t.Setenv("GOFASTR_SETUP", "force")
		var runs atomic.Int32
		if w := doPost(newRunner(&runs).Handler(func() {}, nil, nil), "/setup", "probe=1", nil); runs.Load() == 0 {
			t.Errorf("CONTRACT: [setup-force] POST returned %d with 0 runs", w.Code)
		}
	})
	t.Run("headless RunSteps", func(t *testing.T) {
		t.Setenv("GOFASTR_SETUP", "force")
		var runs atomic.Int32
		if err := newRunner(&runs).RunSteps(context.Background()); err != nil || runs.Load() == 0 {
			t.Fatalf("RunSteps under force: err=%v runs=%d", err, runs.Load())
		}
	})
}

func localeCtx(ctx context.Context, tag string) context.Context {
	cat := i18n.NewMapCatalog()
	for _, l := range []string{"fr", "ar"} {
		cat.Set(l, "setup.title", i18n.Message{Text: "Setup " + l})
	}
	cat.Set("ar", "setup.admin_step", i18n.Message{Text: "إنشاء المسؤول"})
	cat.Set("ar", "setup.admin_email", i18n.Message{Text: "بريد المسؤول"})
	cat.Set("ar", "setup.email_required", i18n.Message{Text: "البريد مطلوب"})
	return i18n.WithContext(i18n.WithTranslator(ctx, i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: tag})
}

func TestWizardDeclaresReaderLang(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	for _, tc := range []struct{ tag, want string }{
		{"", `<html dir="ltr" lang="en">`},
		{"fr", `<html dir="ltr" lang="fr">`},
		{"ar", `<html dir="rtl" lang="ar">`},
	} {
		req := httptest.NewRequest(http.MethodGet, "/setup", nil)
		if tc.tag != "" {
			req = req.WithContext(localeCtx(req.Context(), tc.tag))
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("locale %q: want %s", tc.tag, tc.want)
		}
	}
}

func TestAdminStepSpeaksLocale(t *testing.T) {
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name: "admin", Title: adminStepTitle,
			Fields: []Field{{Name: "ADMIN_EMAIL", Label: adminEmailLabel, Validate: validateAdminEmail}},
			Run:    func(context.Context, map[string]string) error { return nil },
		}},
	})
	h := r.Handler(func() {}, nil, nil)
	get := httptest.NewRequest(http.MethodGet, "/setup", nil)
	get = get.WithContext(localeCtx(get.Context(), "ar"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, get)
	for _, want := range []string{"<title>Setup ar</title>", "إنشاء المسؤول", "بريد المسؤول"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("wizard lacks %q", want)
		}
	}
	post := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader("ADMIN_EMAIL="))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.Header.Set("Sec-Fetch-Site", "same-origin")
	post = post.WithContext(localeCtx(post.Context(), "ar"))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, post)
	if !strings.Contains(w.Body.String(), "البريد مطلوب") {
		t.Errorf("validation error not localized:\n%s", w.Body.String())
	}
}

func TestSetupUnavailableUsesLocale(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	for _, locale := range []string{"en", "fr", "ar"} {
		t.Run(locale, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/app", nil)
			ctx := req.Context()
			want := "Service is in first-run setup mode.\nComplete setup at /setup to enable this service.\n"
			if locale != "en" {
				cat := i18n.NewMapCatalog()
				cat.Set(locale, "setup.unavailable", i18n.Message{Text: "setup " + locale})
				cat.Set(locale, "setup.unavailable_help", i18n.Message{Text: "visit /setup " + locale})
				ctx = i18n.WithContext(i18n.WithTranslator(ctx, i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: locale})
				want = "setup " + locale + "\nvisit /setup " + locale + "\n"
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req.WithContext(ctx))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "60" || w.Body.String() != want {
				t.Fatalf("locale %s: code=%d retry=%q body=%q want=%q", locale, w.Code, w.Header().Get("Retry-After"), w.Body.String(), want)
			}
		})
	}
}
