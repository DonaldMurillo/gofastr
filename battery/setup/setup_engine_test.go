package setup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func helperBuildRunner(t *testing.T, steps []Step, completeVal *bool) *Runner {
	t.Helper()
	return New(Config{
		Steps:    steps,
		Complete: func(context.Context) (bool, error) { return *completeVal, nil },
	})
}

func buildTestRunner(t *testing.T, disableToken bool, completeVal *bool) *Runner {
	t.Helper()
	return New(Config{
		DisableToken: disableToken,
		Complete:     func(context.Context) (bool, error) { return *completeVal, nil },
		Steps: []Step{{
			Name:   "test",
			Fields: []Field{{Name: "FOO", Label: i18n.Define("setup_test.foo", "Foo")}},
			Run:    func(context.Context, map[string]string) error { return nil },
		}},
	})
}

func doGet(handler http.Handler, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Sec-Fetch-Site", "none")
	handler.ServeHTTP(w, req)
	return w
}

func doPost(handler http.Handler, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	handler.ServeHTTP(w, req)
	return w
}

func setupCookieFrom(w *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == setupCookieName {
			return c
		}
	}
	return nil
}

func exchangeCookie(t *testing.T, h http.Handler, tok string) *http.Cookie {
	t.Helper()
	w := doGet(h, "/setup?token="+tok)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("token exchange returned %d, want 303", w.Code)
	}
	c := setupCookieFrom(w)
	if c == nil || c.Value == "" {
		t.Fatal("token exchange set no usable setup cookie")
	}
	return c
}

func setupSQLite(t *testing.T) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	_, err := db.Exec(`CREATE TABLE auth_users (
		id TEXT PRIMARY KEY,
		email TEXT UNIQUE NOT NULL,
		password_hash TEXT NOT NULL DEFAULT '',
		roles TEXT DEFAULT '[]',
		password_set BOOLEAN NOT NULL DEFAULT FALSE
	)`)
	if err != nil {
		t.Fatalf("create auth_users table: %v", err)
	}
	return db
}

func setupAuthManager(t *testing.T) (*auth.AuthManager, *sql.DB) {
	t.Helper()
	db := setupSQLite(t)
	mgr := auth.New(auth.AuthConfig{
		JWTSecret: "test-secret",
		UserStore: auth.NewEntityUserStore(db, "auth_users"),
		DevMode:   true,
	})
	if err := mgr.Init(nil); err != nil {
		t.Fatalf("auth Init: %v", err)
	}
	return mgr, db
}

func TestAllFieldsFromEnv_AllPresent(t *testing.T) {
	t.Setenv("TEST_EMAIL", "a@b.c")
	t.Setenv("TEST_NAME", "alice")
	if !allFieldsFromEnv([]Step{{Name: "s1", Fields: []Field{{Name: "email", EnvVar: "TEST_EMAIL"}, {Name: "name", EnvVar: "TEST_NAME"}}}}) {
		t.Fatal("expected headless=true when all env present")
	}
}

func TestAllFieldsFromEnv_PartialMissing(t *testing.T) {
	t.Setenv("TEST_EMAIL", "a@b.c")
	if allFieldsFromEnv([]Step{{Name: "s1", Fields: []Field{{Name: "email", EnvVar: "TEST_EMAIL"}, {Name: "name", EnvVar: "TEST_MISSING_NAME"}}}}) {
		t.Fatal("expected headless=false when an env var is missing")
	}
}

func TestAllFieldsFromEnv_NoEnvVarField(t *testing.T) {
	if allFieldsFromEnv([]Step{{Name: "s1", Fields: []Field{{Name: "manual"}}}}) {
		t.Fatal("expected headless=false when a field has no EnvVar")
	}
}

func TestCanRunHeadless_AllPresent(t *testing.T) {
	t.Setenv("TEST_HEADLESS_E", "x")
	t.Setenv("TEST_HEADLESS_P", "y")
	done := false
	r := helperBuildRunner(t, []Step{{Name: "s1", Fields: []Field{{Name: "e", EnvVar: "TEST_HEADLESS_E"}, {Name: "p", EnvVar: "TEST_HEADLESS_P"}}}}, &done)
	if can, err := r.CanRunHeadless(context.Background()); err != nil || !can {
		t.Fatalf("CanRunHeadless = %v, %v; want true", can, err)
	}
}

func TestCanRunHeadless_PartialMissing(t *testing.T) {
	t.Setenv("TEST_PARTIAL_E", "x")
	done := false
	r := helperBuildRunner(t, []Step{{Name: "s1", Fields: []Field{{Name: "e", EnvVar: "TEST_PARTIAL_E"}, {Name: "p", EnvVar: "TEST_PARTIAL_MISSING"}}}}, &done)
	if can, err := r.CanRunHeadless(context.Background()); err != nil || can {
		t.Fatalf("CanRunHeadless = %v, %v; want false", can, err)
	}
}

func TestRunSteps_StepErrorNamesStep(t *testing.T) {
	wantErr := errors.New("boom")
	done := false
	r := helperBuildRunner(t, []Step{
		{Name: "good", Fields: []Field{{Name: "x", EnvVar: "X"}}, Run: func(context.Context, map[string]string) error { return nil }},
		{Name: "bad", Fields: []Field{{Name: "y", EnvVar: "Y"}}, Run: func(context.Context, map[string]string) error { return wantErr }},
	}, &done)
	t.Setenv("X", "1")
	t.Setenv("Y", "2")
	err := r.RunSteps(context.Background())
	if !errors.Is(err, wantErr) || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("RunSteps err = %v, want wrapped %v naming 'bad'", err, wantErr)
	}
}

func TestRunSteps_ValidationErrorNamesField(t *testing.T) {
	done := false
	r := helperBuildRunner(t, []Step{{
		Name:   "s1",
		Fields: []Field{{Name: "x", EnvVar: "VX", Validate: func(string) error { return fmt.Errorf("too short") }}},
		Run:    func(context.Context, map[string]string) error { return nil },
	}}, &done)
	t.Setenv("VX", "short")
	if err := r.RunSteps(context.Background()); err == nil || !strings.Contains(err.Error(), "too short") {
		t.Fatalf("RunSteps err = %v, want 'too short'", err)
	}
}

func TestRunSteps_AllSucceed(t *testing.T) {
	done := false
	var order []string
	var mu sync.Mutex
	record := func(name string) func(context.Context, map[string]string) error {
		return func(context.Context, map[string]string) error {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return nil
		}
	}
	r := helperBuildRunner(t, []Step{
		{Name: "first", Fields: []Field{{Name: "a", EnvVar: "EA"}}, Run: record("first")},
		{Name: "second", Fields: []Field{{Name: "b", EnvVar: "EB"}}, Run: record("second")},
	}, &done)
	t.Setenv("EA", "1")
	t.Setenv("EB", "2")
	if err := r.RunSteps(context.Background()); err != nil {
		t.Fatalf("RunSteps: %v", err)
	}
	if len(order) != 2 || order[0] != "first" || order[1] != "second" {
		t.Fatalf("expected [first second], got %v", order)
	}
}

func TestSecretNeverPrefilled(t *testing.T) {
	t.Setenv("GOFASTR_SETUP_PW", "super-secret-value")
	t.Setenv("GOFASTR_SETUP_NAME", "prefilled-name")
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name: "create",
			Fields: []Field{
				{Name: "NAME", Label: i18n.Define("setup_test.name", "Name"), EnvVar: "GOFASTR_SETUP_NAME"},
				{Name: "PW", Label: i18n.Define("setup_test.password", "Password"), EnvVar: "GOFASTR_SETUP_PW", Secret: true},
			},
			Run: func(context.Context, map[string]string) error { return nil },
		}},
	})
	w := doGet(r.Handler(func() {}, nil, nil), "/setup")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /setup expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "super-secret-value") {
		t.Fatal("Secret field value must not appear in rendered HTML")
	}
	if !strings.Contains(body, "prefilled-name") || !strings.Contains(body, `type="password"`) {
		t.Fatal("expected prefilled non-secret and type=password secret field")
	}
}

func TestConcurrentStepExecution_OneRun(t *testing.T) {
	var runCount atomic.Int64
	runEntered, releaseRun := make(chan struct{}), make(chan struct{})
	cfg := Config{
		Steps: []Step{{
			Name:   "create",
			Fields: []Field{{Name: "x", EnvVar: "CONCURRENT_X"}},
			Run: func(context.Context, map[string]string) error {
				runCount.Add(1)
				runEntered <- struct{}{}
				<-releaseRun
				return nil
			},
		}},
		Complete: func(context.Context) (bool, error) { return false, nil },
	}
	r := New(cfg)
	aDone, bDone := make(chan error, 1), make(chan error, 1)
	go func() { aDone <- r.runStepSerialized(context.Background(), 0, cfg.Steps[0], nil) }()
	<-runEntered
	go func() { bDone <- r.runStepSerialized(context.Background(), 0, cfg.Steps[0], nil) }()
	select {
	case err := <-bDone:
		if err != nil {
			t.Fatalf("caller B: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("caller B never returned from stepInFlight guard")
	}
	close(releaseRun)
	if err := <-aDone; err != nil {
		t.Fatalf("caller A: %v", err)
	}
	if got := runCount.Load(); got != 1 {
		t.Fatalf("expected step.Run called once, got %d", got)
	}
}

func TestCompletePanicLeavesRunnerUsable(t *testing.T) {
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { panic("complete boom") },
		Steps:        []Step{{Name: "s", Run: func(context.Context, map[string]string) error { return nil }}},
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected Complete panic to unwind")
			}
		}()
		_ = r.runStepSerialized(context.Background(), 0, r.cfg.Steps[0], nil)
	}()
	if !r.mu.TryLock() {
		t.Fatal("r.mu still locked after Complete panicked")
	}
	r.mu.Unlock()
	r.cfg.Complete = func(context.Context) (bool, error) { return false, nil }
	if err := r.runStepSerialized(context.Background(), 0, r.cfg.Steps[0], nil); err != nil {
		t.Fatalf("post-panic runStepSerialized: %v", err)
	}
	if r.currentStep != 1 {
		t.Fatalf("currentStep = %d, want 1", r.currentStep)
	}
}

func TestIncomplete_ReturnsTrueWhenNotDone(t *testing.T) {
	done := false
	if inc, err := helperBuildRunner(t, nil, &done).Incomplete(context.Background()); err != nil || !inc {
		t.Fatalf("Incomplete = %v, %v; want true", inc, err)
	}
}

func TestIncomplete_ReturnsFalseWhenDone(t *testing.T) {
	done := true
	if inc, err := helperBuildRunner(t, nil, &done).Incomplete(context.Background()); err != nil || inc {
		t.Fatalf("Incomplete = %v, %v; want false", inc, err)
	}
}

func TestNew_PanicsWithoutComplete(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic when Config.Complete is nil")
		}
	}()
	_ = New(Config{})
}

func TestConcurrentStepExecution_IntermediateStep(t *testing.T) {
	var runCount atomic.Int64
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{
			{Name: "first", Fields: []Field{{Name: "A"}}, Run: func(context.Context, map[string]string) error { runCount.Add(1); return nil }},
			{Name: "second", Fields: []Field{{Name: "B"}}, Run: func(context.Context, map[string]string) error { return nil }},
		},
	})
	h := r.Handler(func() {}, nil, nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { doPost(h, "/setup", "A=value", nil) })
	}
	wg.Wait()
	if got := runCount.Load(); got != 1 {
		t.Fatalf("expected step1.Run called once, got %d", got)
	}
}

var classAttrRe = regexp.MustCompile(`class="([^"]*)"`)

func assertDesignSystemClasses(t *testing.T, page, body string) {
	t.Helper()
	for _, m := range classAttrRe.FindAllStringSubmatch(body, -1) {
		for cls := range strings.FieldsSeq(m[1]) {
			if !strings.HasPrefix(cls, "ui-") && !strings.HasPrefix(cls, "fui-") {
				t.Errorf("%s: class %q is not a design-system class:\n%s", page, cls, body)
			}
		}
	}
	if strings.Contains(body, `"ui-input"`) {
		t.Errorf("%s: ui-input is an invented class", page)
	}
}

func TestRender_NoHandRolledClasses(t *testing.T) {
	done := false
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done, nil },
		Steps:        []Step{{Name: "step1", Fields: []Field{{Name: "X", Label: i18n.Define("setup_test.x", "X")}}}},
	})
	h := r.Handler(func() {}, nil, nil)
	assertDesignSystemClasses(t, "step page", doGet(h, "/setup").Body.String())
	done = true
	assertDesignSystemClasses(t, "completion page", doGet(h, "/setup").Body.String())
}

func holdInteractiveStep(t *testing.T, r *Runner) {
	t.Helper()
	started, release := make(chan struct{}), make(chan struct{})
	finished := make(chan error, 1)
	t.Cleanup(func() {
		close(release)
		if err := <-finished; err != nil {
			t.Error(err)
		}
	})
	go func() {
		finished <- r.runStepSerialized(t.Context(), 0, Step{
			Name: "interactive",
			Run: func(context.Context, map[string]string) error {
				close(started)
				<-release
				return nil
			},
		}, nil)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("interactive step did not start")
	}
}

func checkRunStepsCancelsBeforeClaim(t *testing.T, busy bool) {
	t.Helper()
	var checks, runs atomic.Int32
	r := New(Config{
		Complete: func(context.Context) (bool, error) { checks.Add(1); return false, nil },
		Steps:    []Step{{Name: "headless", Run: func(context.Context, map[string]string) error { runs.Add(1); return nil }}},
	})
	var wantChecks int32
	var ctx context.Context
	var cancel context.CancelFunc
	wantErr := context.Canceled
	if busy {
		holdInteractiveStep(t, r)
		wantChecks, wantErr = 1, context.DeadlineExceeded
		ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	} else {
		ctx, cancel = context.WithCancel(t.Context())
		cancel()
	}
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- r.RunSteps(ctx) }()
	select {
	case err := <-result:
		if !errors.Is(err, wantErr) {
			t.Errorf("RunSteps = %v, want %v", err, wantErr)
		}
	case <-time.After(time.Second):
		t.Fatal("RunSteps did not return before setup claim was released")
	}
	if got := checks.Load(); got != wantChecks || runs.Load() != 0 {
		t.Errorf("checks=%d runs=%d, want %d and 0", got, runs.Load(), wantChecks)
	}
}

func TestRunStepsCancelsBeforeClaim(t *testing.T) {
	for _, busy := range []bool{true, false} {
		t.Run(map[bool]string{true: "busy", false: "free"}[busy], func(t *testing.T) {
			checkRunStepsCancelsBeforeClaim(t, busy)
		})
	}
}

func TestSetupCallbacksReenterRunner(t *testing.T) {
	for _, mode := range []string{"headless", "interactive"} {
		t.Run(mode, func(t *testing.T) {
			var r *Runner
			query := func() error { _, err := r.CanRunHeadless(context.Background()); return err }
			step := Step{
				Name:   "reentrant",
				Fields: []Field{{Name: "value", Validate: func(string) error { return query() }}},
				Run:    func(context.Context, map[string]string) error { return query() },
			}
			r = New(Config{
				Complete: func(context.Context) (bool, error) { return false, query() },
				Steps:    []Step{step},
			})
			result := make(chan error, 1)
			go func() {
				if mode == "headless" {
					result <- r.RunSteps(context.Background())
					return
				}
				result <- r.runStepSerialized(context.Background(), 0, step, nil)
			}()
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("setup did not return after callback queried runner")
			}
		})
	}
}

func TestCredentialsDuringTokenExchange(t *testing.T) {
	complete := false
	r := buildTestRunner(t, false, &complete)
	const setupURL = "http://localhost/setup"
	for range 30 {
		h := r.Handler(nil, nil, nil)
		exchangeURL := r.SetupURL("http", "localhost")
		start := make(chan struct{})
		var exchange, wizard int
		var requests sync.WaitGroup
		requests.Go(func() {
			<-start
			req := httptest.NewRequest(http.MethodGet, exchangeURL, nil)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			exchange = rec.Code
		})
		requests.Go(func() { <-start; wizard = doGet(h, "/setup").Code })
		requests.Go(func() {
			<-start
			for range 100 {
				if got := r.SetupURL("http", "localhost"); got != setupURL && got != exchangeURL {
					t.Errorf("SetupURL during exchange = %q", got)
				}
			}
		})
		close(start)
		requests.Wait()
		if exchange != http.StatusSeeOther || wizard != http.StatusForbidden {
			t.Fatalf("exchange=%d wizard=%d", exchange, wizard)
		}
	}
}

func TestAdminStepCanonicalizesEmail(t *testing.T) {
	ctx := context.Background()
	t.Run("default canonicalization", func(t *testing.T) {
		mgr, db := setupAuthManager(t)
		step, _ := AdminStep(mgr, db, "auth_users")
		if err := step.Run(ctx, map[string]string{
			"ADMIN_EMAIL": " Ops@Example.com" + string(rune(0xFEFF)), "ADMIN_PASSWORD": "securepass123",
		}); err != nil {
			t.Fatalf("AdminStep.Run: %v", err)
		}
		want, _ := auth.CanonicalEmail("Ops@Example.com")
		if _, _, err := mgr.UserStore().FindByEmail(ctx, want); err != nil {
			t.Fatalf("admin not found under %q: %v", want, err)
		}
	})
	t.Run("host override", func(t *testing.T) {
		db := setupSQLite(t)
		mgr := auth.New(auth.AuthConfig{
			JWTSecret: "test-secret", UserStore: auth.NewEntityUserStore(db, "auth_users"), DevMode: true,
			CanonicalizeEmail: func(e string) (string, error) {
				if strings.Contains(e, "!") {
					return "", errors.New("refused")
				}
				local, domain, _ := strings.Cut(strings.ToLower(e), "@")
				local, _, _ = strings.Cut(local, "+")
				return local + "@" + domain, nil
			},
		})
		if err := mgr.Init(nil); err != nil {
			t.Fatalf("auth Init: %v", err)
		}
		step, _ := AdminStep(mgr, db, "auth_users")
		if err := step.Run(ctx, map[string]string{"ADMIN_EMAIL": "Ops+setup@Example.com", "ADMIN_PASSWORD": "securepass123"}); err != nil {
			t.Fatalf("AdminStep.Run: %v", err)
		}
		if _, _, err := mgr.UserStore().FindByEmail(ctx, "ops@example.com"); err != nil {
			t.Fatalf("admin not stored under canonical form: %v", err)
		}
		if err := step.Run(ctx, map[string]string{"ADMIN_EMAIL": "bad!@example.com", "ADMIN_PASSWORD": "securepass123"}); err == nil {
			t.Fatal("refused address must fail step")
		}
	})
}

func checkUnstorableAdminEmail(t *testing.T, invalid string, override func(string) (string, error)) {
	t.Helper()
	database := setupSQLite(t)
	manager := auth.New(auth.AuthConfig{UserStore: auth.NewEntityUserStore(database, "auth_users"), DevMode: true, CanonicalizeEmail: override})
	if err := manager.Init(nil); err != nil {
		t.Fatal(err)
	}
	step, _ := AdminStep(manager, database, "auth_users")
	if err := step.Run(t.Context(), map[string]string{"ADMIN_EMAIL": invalid, "ADMIN_PASSWORD": "securepass123"}); err == nil {
		t.Errorf("admin step accepts %q", invalid)
	}
	if override != nil {
		manager = auth.New(auth.AuthConfig{CanonicalizeEmail: func(string) (string, error) { return invalid, nil }})
		if _, err := canonicalAdminEmail(manager, "safe@example.com"); err == nil {
			t.Errorf("admin override emits %q", invalid)
		}
	}
	var count int
	if err := database.QueryRow(`SELECT COUNT(*) FROM auth_users`).Scan(&count); err != nil || count != 0 {
		t.Errorf("refused step wrote %d accounts: %v", count, err)
	}
}

func TestAdminRefusesUnstorableEmail(t *testing.T) {
	for _, invalid := range []string{"bad\x00@example.com", "bad\xff\u200b@example.com", "bad\xe2\x82@example.com"} {
		for _, override := range []func(string) (string, error){
			nil,
			func(string) (string, error) { return "safe@example.com", nil },
			func(string) (string, error) { return invalid, nil },
		} {
			checkUnstorableAdminEmail(t, invalid, override)
		}
	}
}

func TestMixedCaseAdminStepDone(t *testing.T) {
	run := func(t *testing.T, db *sql.DB) {
		ctx := context.Background()
		members := entity.Define("Members", entity.EntityConfig{Table: "Members", Fields: auth.UserEntityFields()}.WithTimestamps(false))
		if err := migrate.MigrateEntity(db, members); err != nil {
			t.Fatalf("MigrateEntity: %v", err)
		}
		mgr := auth.New(auth.AuthConfig{JWTSecret: "test-secret", UserStore: auth.NewEntityUserStore(db, "Members"), DevMode: true})
		if err := mgr.Init(nil); err != nil {
			t.Fatalf("auth Init: %v", err)
		}
		step, done := AdminStep(mgr, db, "Members")
		if ok, err := done(ctx); err != nil || ok {
			t.Fatalf("done before = %v, %v; want false", ok, err)
		}
		if err := step.Run(ctx, map[string]string{"ADMIN_EMAIL": "admin@mc.test", "ADMIN_PASSWORD": "securepass123"}); err != nil {
			t.Fatalf("AdminStep.Run: %v", err)
		}
		if ok, err := done(ctx); err != nil || !ok {
			t.Fatalf("done after = %v, %v; want true", ok, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) { run(t, setupSQLite(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func TestWizardStoresSecretAsTyped(t *testing.T) {
	mgr, db := setupAuthManager(t)
	step, complete := AdminStep(mgr, db, "auth_users")
	h := New(Config{DisableToken: true, Complete: complete, Steps: []Step{step}}).Handler(func() {}, nil, nil)
	const typed = " correct horse "
	form := url.Values{"ADMIN_EMAIL": {" admin@example.com "}, "ADMIN_PASSWORD": {typed}}
	if w := doPost(h, "/setup", form.Encode(), nil); w.Code != http.StatusOK {
		t.Fatalf("POST /setup: got %d, want 200", w.Code)
	}
	_, hash, err := mgr.UserStore().FindByEmail(context.Background(), "admin@example.com")
	if err != nil {
		t.Fatalf("admin not created under trimmed address: %v", err)
	}
	if !auth.CheckPassword(typed, hash) {
		t.Fatal("typed password does not verify")
	}
}

func TestWizardValidatesSecretAsTyped(t *testing.T) {
	var got string
	done := false
	h := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done, nil },
		Steps: []Step{{
			Name:   "s",
			Fields: []Field{{Name: "KEY", Secret: true, Validate: func(v string) error { got = v; return nil }}},
			Run:    func(context.Context, map[string]string) error { done = true; return nil },
		}},
	}).Handler(func() {}, nil, nil)
	doPost(h, "/setup", url.Values{"KEY": {"  abc  "}}.Encode(), nil)
	if got != "  abc  " {
		t.Fatalf("Validate saw %q, want value as typed", got)
	}
}

func checkRejectedStepBody(t *testing.T, validation bool) {
	t.Helper()
	t.Setenv("SETUP_TEST_NAME", "environment")
	t.Setenv("SETUP_TEST_SECRET", "environment-secret")
	name := Field{Name: "name", Label: pageContinue, EnvVar: "SETUP_TEST_NAME"}
	if validation {
		name.Validate = func(string) error { return errors.New("invalid") }
	}
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name:   "profile",
			Title:  pageContinue,
			Fields: []Field{name, {Name: "empty", Label: pageContinue, EnvVar: "SETUP_TEST_NAME"}, {Name: "password", Label: pageContinue, Secret: true, EnvVar: "SETUP_TEST_SECRET"}},
			Run:    func(context.Context, map[string]string) error { return errors.New("step failed") },
		}},
	})
	w := doPost(r.Handler(func() {}, nil, nil), "/setup", "name=Alice+%26+Bob&empty=&password=private-value", nil)
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `value="Alice &amp; Bob"`) || strings.Contains(body, `value="environment"`) {
		t.Fatalf("status=%d body=%s", w.Code, body)
	}
	for _, secret := range []string{"private-value", "environment-secret"} {
		if strings.Contains(body, secret) {
			t.Errorf("secret echoed: %s", secret)
		}
	}
}

func TestRejectedStepKeepsPublicValues(t *testing.T) {
	for _, validation := range []bool{true, false} {
		t.Run(map[bool]string{true: "validate", false: "run"}[validation], func(t *testing.T) {
			checkRejectedStepBody(t, validation)
		})
	}
}

func TestWizardTrimsPlainFields(t *testing.T) {
	var got string
	done := false
	h := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return done, nil },
		Steps: []Step{{
			Name:   "s",
			Fields: []Field{{Name: "HOST"}},
			Run:    func(_ context.Context, v map[string]string) error { got = v["HOST"]; done = true; return nil },
		}},
	}).Handler(func() {}, nil, nil)
	doPost(h, "/setup", url.Values{"HOST": {"  db.example.com \n"}}.Encode(), nil)
	if got != "db.example.com" {
		t.Fatalf("Run saw %q, want trimmed", got)
	}
}

func TestEmptyCookieBeforeExchangeIsRefused(t *testing.T) {
	h := New(Config{Complete: func(context.Context) (bool, error) { return false, nil }, Steps: []Step{{Name: "s"}}}).Handler(func() {}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/setup", nil)
	req.AddCookie(&http.Cookie{Name: setupCookieName, Value: ""})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("empty setup cookie before exchange got %d, want 403", rec.Code)
	}
}
