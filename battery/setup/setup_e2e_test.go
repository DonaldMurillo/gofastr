package setup

import (
	"context"
	"crypto/tls"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/clientip"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/chromedp"
)

func TestSetupLinkClickedOnAnotherSite(t *testing.T) {
	browser := chromedptest.BrowserPath(t)
	done := false
	r := buildTestRunner(t, false, &done)
	app := httptest.NewServer(r.Handler(func() {}, nil, nil))
	defer app.Close()
	_, port, err := net.SplitHostPort(strings.TrimPrefix(app.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	link := "http://localhost:" + port + "/setup?token=" + r.token
	viewer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><title>logs</title><a id="setup-link" href="%s">setup</a>`, link)
	}))
	defer viewer.Close()

	ctx, cancel := context.WithTimeout(chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(browser))), 30*time.Second)
	defer cancel()
	var body, location string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(viewer.URL),
		chromedp.Click(chromedp.ID(`setup-link`)),
		chromedp.WaitVisible(chromedp.ID(`setup-field-FOO`)),
		chromedptest.Into(&location, chromedp.Location()),
		chromedptest.Into(&body, chromedp.Text(chromedp.CSS(`body`))),
	); err != nil {
		var text string
		_ = chromedp.Do(ctx, chromedptest.Into(&text, chromedp.Text(chromedp.CSS(`body`))))
		t.Fatalf("wizard never appeared after click: %v\npage: %q", err, text)
	}
	if location != "http://localhost:"+port+"/setup" {
		t.Fatalf("landed on %q, want /setup without token", location)
	}
}

func TestWizardRetryKeepsPublicInput(t *testing.T) {
	browser := chromedptest.BrowserPath(t)
	r := New(Config{
		DisableToken: true,
		Complete:     func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name: "admin", Title: pageContinue,
			Fields: []Field{
				{Name: "email", Label: pageContinue},
				{Name: "password", Label: pageContinue, Secret: true, Validate: func(string) error { return i18n.NewError(pageStepFailed) }},
			},
		}},
	})
	srv := httptest.NewServer(r.Handler(func() {}, nil, nil))
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(chromedp.ExecPath(browser)))
	var email, secret string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/setup"),
		chromedp.WaitVisible(chromedp.ID(`setup-field-email`)),
		chromedp.SetValue(chromedp.ID(`setup-field-email`), "operator@example.com"),
		chromedp.SetValue(chromedp.ID(`setup-field-password`), "weak"),
		chromedp.Click(chromedp.CSS(`button[type=submit]`)),
		chromedp.WaitVisible(chromedp.CSS(`[aria-invalid=true]`)),
		chromedptest.Into(&email, chromedp.Value(chromedp.ID(`setup-field-email`))),
		chromedptest.Into(&secret, chromedp.Value(chromedp.ID(`setup-field-password`))),
	); err != nil {
		t.Fatal(err)
	}
	if email != "operator@example.com" || secret != "" {
		t.Fatalf("retry email=%q password=%q", email, secret)
	}
	if dir := os.Getenv("GOFASTR_UI_PROOF_DIR"); dir != "" {
		var png []byte
		if err := chromedp.Do(ctx, chromedptest.Into(&png, chromedp.FullScreenshot(90))); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "setup-retry.png"), png, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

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

func crossSiteGet(h http.Handler, target string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "document")
	h.ServeHTTP(w, req)
	return w
}

func extractTokenFromURL(t *testing.T, setupURL string) string {
	t.Helper()
	u, err := url.Parse(setupURL)
	if err != nil {
		t.Fatalf("parse setup URL: %v", err)
	}
	tok := u.Query().Get("token")
	if tok == "" {
		t.Fatal("setup URL has no token")
	}
	return tok
}

func tokenStillGood(t *testing.T, h http.Handler, link, after string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, link, nil)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("after %s: status=%d, want 303", after, rec.Code)
	}
}

func getWithCookie(h http.Handler, target string, c *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil)
	req.AddCookie(c)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestToken_RequiredByDefault(t *testing.T) {
	done := false
	h := buildTestRunner(t, false, &done).Handler(func() {}, nil, nil)
	if w := doGet(h, "/setup"); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without cookie, got %d", w.Code)
	}
}

func TestToken_ValidTokenSetsCookie(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := r.token
	w := doGet(h, "/setup?token="+tok)
	if got := w.Result().Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/setup" {
		t.Fatalf("status=%d location=%q, want 303 /setup", w.Code, w.Header().Get("Location"))
	}
	c := setupCookieFrom(w)
	if c == nil || c.Value == "" {
		t.Fatal("expected non-empty setup cookie")
	}
	if c.Value == tok {
		t.Error("SECURITY: setup cookie carries URL token verbatim")
	}
	if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode {
		t.Errorf("cookie HttpOnly=%v SameSite=%v, want true and Strict", c.HttpOnly, c.SameSite)
	}
}

func TestToken_WrongTokenReturns403(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	last := "0"
	if strings.HasSuffix(r.token, last) {
		last = "1"
	}
	for _, tc := range []struct{ name, token string }{
		{"short token", "deadbeef"},
		{"one digit changed", r.token[:len(r.token)-1] + last},
	} {
		w := doGet(h, "/setup?token="+tc.token)
		if got := w.Result().Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s: expected 403, got %d", tc.name, w.Code)
		}
	}
}

func TestToken_CookieGrantsAccess(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	c := exchangeCookie(t, h, r.token)
	if w := getWithCookie(h, "/setup", c); w.Code != http.StatusOK {
		t.Fatalf("expected 200 with cookie, got %d", w.Code)
	}
}

func TestToken_DisableTokenSkipsAuth(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doGet(h, "/setup"); w.Code != http.StatusOK {
		t.Fatalf("expected 200 with DisableToken, got %d", w.Code)
	}
}

func TestToken_DisableTokenNoTokenInURL(t *testing.T) {
	done := false
	r := buildTestRunner(t, true, &done)
	_ = r.Handler(func() {}, nil, nil)
	if u := r.SetupURL("http", "localhost:8080"); strings.Contains(u, "token=") {
		t.Fatalf("DisableToken must not include token in URL, got %s", u)
	}
}

func TestToken_URLIncludesToken(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	_ = r.Handler(func() {}, nil, nil)
	if u := r.SetupURL("http", "localhost:8080"); !strings.Contains(u, "token="+r.token) {
		t.Fatalf("expected token in URL, got %s", u)
	}
}

func TestCrossSite_RejectedOnPost(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", map[string]string{"Sec-Fetch-Site": "cross-site"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
}

func TestCrossSite_SameOriginAllowed(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", map[string]string{"Sec-Fetch-Site": "same-origin"}); w.Code == http.StatusForbidden {
		t.Fatal("same-origin POST must not be rejected")
	}
}

func TestCrossSite_NoFetchMetadataAllowed(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", nil); w.Code == http.StatusForbidden {
		t.Fatal("POST without Fetch Metadata must not be rejected")
	}
}

func TestCrossSite_DifferentOriginRejected(t *testing.T) {
	done := false
	h := buildTestRunner(t, true, &done).Handler(func() {}, nil, nil)
	if w := doPost(h, "/setup", "FOO=bar", map[string]string{"Origin": "http://evil.com"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", w.Code)
	}
}

func TestCookie_SecureFlagFromRequest(t *testing.T) {
	for _, tt := range []struct {
		name, proto string
		tls         bool
		trusted     []string
		wantSecure  bool
	}{
		{"plain_http", "", false, nil, false},
		{"direct_tls", "", true, nil, true},
		{"forwarded_https_from_trusted_proxy", "https", false, []string{"192.0.2.0/24"}, true},
		{"forwarded_http_from_trusted_proxy", "http", false, []string{"192.0.2.0/24"}, false},
		{"forwarded_https_from_untrusted_peer", "https", false, nil, false},
		{"forwarded_https_from_unlisted_peer", "https", false, []string{"10.0.0.1"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/setup", nil)
			r = r.WithContext(clientip.WithTrusted(r.Context(), clientip.ParseProxies(tt.trusted)))
			if tt.tls {
				r.TLS = &tls.ConnectionState{}
			}
			if tt.proto != "" {
				r.Header.Set("X-Forwarded-Proto", tt.proto)
			}
			setSetupCookie(w, r, "secret", false)
			if cs := w.Result().Cookies(); len(cs) != 1 || cs[0].Secure != tt.wantSecure {
				t.Fatalf("cookies=%v, want 1 cookie with Secure=%v", cs, tt.wantSecure)
			}
		})
	}
}

func TestCookie_TrustAnyForwardedHTTPSOptOut(t *testing.T) {
	for _, tc := range []struct {
		name   string
		optOut bool
		protos []string
		want   bool
	}{
		{"default ignores unlisted https", false, []string{"https"}, false},
		{"opt-out rejects missing forwarded proto", true, nil, false},
		{"opt-out honors unlisted https", true, []string{"https"}, true},
		{"opt-out honors uppercase HTTPS", true, []string{"HTTPS"}, true},
		{"opt-out rejects http", true, []string{"http"}, false},
		{"opt-out rejects 5-byte non-https", true, []string{"httpx"}, false},
		{"opt-out rejects list", true, []string{"https,http"}, false},
		{"opt-out rejects disagreeing lines", true, []string{"https", "http"}, false},
		{"opt-out rejects homoglyph", true, []string{"http\u017f"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/setup", nil)
			for _, p := range tc.protos {
				r.Header.Add("X-Forwarded-Proto", p)
			}
			setSetupCookie(w, r, "secret", tc.optOut)
			if cs := w.Result().Cookies(); len(cs) != 1 || cs[0].Secure != tc.want {
				t.Fatalf("Secure=%v, want %v", cs, tc.want)
			}
		})
	}
	runner := New(Config{Complete: func(context.Context) (bool, error) { return false, nil }, TrustAnyForwardedHTTPS: true})
	h := runner.Handler(func() {}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/setup?token="+runner.token, nil)
	req.Header.Set("Sec-Fetch-Site", "none")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if cs := rec.Result().Cookies(); len(cs) != 1 || !cs[0].Secure {
		t.Fatalf("exchange with TrustAnyForwardedHTTPS: status=%d cookies=%v, want Secure=true", rec.Code, cs)
	}
}

func TestCookie_HTTPExchangeFlowWithJar(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := extractTokenFromURL(t, r.SetupURL("http", "127.0.0.1:8080"))
	server := httptest.NewServer(h)
	defer server.Close()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	resp, err := client.Get(server.URL + "/setup?token=" + tok)
	if err != nil {
		t.Fatalf("hop: %v", err)
	}
	resp.Body.Close()
	reload, ok := strings.CutPrefix(resp.Header.Get("Refresh"), "0;url=")
	if resp.StatusCode != http.StatusOK || !ok {
		t.Fatalf("first load: status=%d Refresh=%q", resp.StatusCode, resp.Header.Get("Refresh"))
	}
	resp, err = client.Get(server.URL + reload)
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("exchange expected 303, got %d", resp.StatusCode)
	}
	resp, err = client.Get(server.URL + "/setup")
	if err != nil {
		t.Fatalf("get /setup: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /setup after exchange expected 200, got %d", resp.StatusCode)
	}
}

func TestToken_SingleUse_SecondExchangeForbidden(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := extractTokenFromURL(t, r.SetupURL("http", "127.0.0.1:8080"))
	if w := doGet(h, "/setup?token="+tok); w.Code != http.StatusSeeOther {
		t.Fatalf("first exchange expected 303, got %d", w.Code)
	}
	if w := doGet(h, "/setup?token="+tok); w.Code != http.StatusForbidden {
		t.Fatalf("second exchange expected 403, got %d", w.Code)
	}
}

func TestToken_SingleUse_CookieSurvives(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	tok := r.token
	c := exchangeCookie(t, h, tok)
	if r.token != "" {
		t.Fatal("token should be empty after exchange")
	}
	if w := getWithCookie(h, "/setup", c); w.Code != http.StatusOK {
		t.Fatalf("GET /setup with cookie expected 200, got %d", w.Code)
	}
	if w := doGet(h, "/setup?token="+tok); w.Code != http.StatusForbidden {
		t.Fatalf("second exchange expected 403, got %d", w.Code)
	}
}

func TestToken_SingleUse_RestartMintsFresh(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	firstTok := r.token
	if w := doGet(h, "/setup?token="+firstTok); w.Code != http.StatusSeeOther {
		t.Fatalf("first exchange expected 303, got %d", w.Code)
	}
	r2 := buildTestRunner(t, false, &done)
	h2 := r2.Handler(func() {}, nil, nil)
	if r2.token == "" || r2.token == firstTok {
		t.Fatalf("restarted token = %q, want fresh non-empty token", r2.token)
	}
	if w := doGet(h2, "/setup?token="+r2.token); w.Code != http.StatusSeeOther {
		t.Fatalf("fresh exchange expected 303, got %d", w.Code)
	}
}

func TestCrossSiteArrivalKeepsToken(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/setup?token=" + r.token

	w := crossSiteGet(h, link)
	if w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 {
		t.Fatalf("cross-site arrival: status=%d cookies=%d, want 200 with 0 cookies", w.Code, len(w.Result().Cookies()))
	}
	if w.Header().Get("Refresh") != "0;url="+link || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected hop headers: %v", w.Header())
	}
	if !strings.Contains(w.Body.String(), `href="`+link+`"`) {
		t.Fatalf("hop page has no link:\n%s", w.Body.String())
	}

	follow := httptest.NewRequest(http.MethodGet, link, nil)
	follow.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, follow)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("reload answered %d, want 303", rec.Code)
	}
	c := setupCookieFrom(rec)
	if c == nil {
		t.Fatal("exchange set no setup cookie")
	}
	if w := getWithCookie(h, "/setup", c); w.Code != http.StatusOK {
		t.Fatalf("GET /setup with cookie answered %d, want 200", w.Code)
	}
}

func TestCrossSiteArrivalIsNoTokenOracle(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	good := crossSiteGet(h, "/setup?token="+r.token)
	bad := crossSiteGet(h, "/setup?token="+strings.Repeat("0", len(r.token))) // not-a-secret: test fixture
	if good.Code != bad.Code {
		t.Fatalf("good=%d bad=%d: hop tells them apart", good.Code, bad.Code)
	}
}

func TestCrossSiteArrivalRefusesForeignTarget(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/setup?token="+r.token, nil)
	req.URL.Path = "//evil.example/setup"
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if got := w.Header().Get("Refresh"); got != "" {
		t.Fatalf("Refresh = %q for scheme-relative path", got)
	}
}

func TestCrossSiteArrivalRefusesEncodedForeignTarget(t *testing.T) {
	for _, path := range []string{"/%5C%5Cevil.example/x", "/%5Cevil.example", "/%2F%2Fevil.example/x"} {
		done := false
		r := buildTestRunner(t, false, &done)
		h := r.Handler(func() {}, nil, nil)
		w := crossSiteGet(h, path+"?token="+r.token)
		if got := w.Header().Get("Refresh"); got != "" || strings.Contains(w.Body.String(), "evil.example") {
			t.Errorf("%s: Refresh=%q body=%q", path, got, w.Body.String())
		}
	}
}

func TestSetupPagesRefuseFraming(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/setup?token=" + r.token

	framed := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, link, nil)
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	req.Header.Set("Sec-Fetch-Dest", "iframe")
	h.ServeHTTP(framed, req)
	if got := framed.Header().Get("Refresh"); got != "" {
		t.Errorf("framed arrival got hop Refresh=%q", got)
	}

	hop := crossSiteGet(h, link)
	if hop.Header().Get("Refresh") == "" || hop.Header().Get("X-Frame-Options") != "DENY" ||
		!strings.Contains(hop.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("unexpected hop headers: %v", hop.Header())
	}
}

func TestCrossSiteSubresourceDoesNotSpendToken(t *testing.T) {
	for _, dest := range []string{"iframe", "image", "empty"} {
		done := false
		r := buildTestRunner(t, false, &done)
		h := r.Handler(func() {}, nil, nil)
		link := "/setup?token=" + r.token
		req := httptest.NewRequest(http.MethodGet, link, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		req.Header.Set("Sec-Fetch-Dest", dest)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden || len(w.Result().Cookies()) != 0 || w.Header().Get("Refresh") != "" {
			t.Errorf("dest %s: status=%d cookies=%d Refresh=%q", dest, w.Code, len(w.Result().Cookies()), w.Header().Get("Refresh"))
		}
		tokenStillGood(t, h, link, "cross-site "+dest)
	}
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	if w := crossSiteGet(h, "/%5C%5Cevil.example/x?token="+r.token); w.Code != http.StatusForbidden {
		t.Errorf("unsafe path: status=%d, want 403", w.Code)
	}
	tokenStillGood(t, h, "/setup?token="+r.token, "unsafe path") // not-a-secret: test fixture
}

func TestHopUnderLocalePrefixReloadsSamePath(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/es/setup?token=" + r.token
	w := crossSiteGet(h, link)
	if got := w.Header().Get("Refresh"); w.Code != http.StatusOK || got != "0;url="+link {
		t.Fatalf("got %d Refresh=%q, want 200 reloading %s", w.Code, got, link)
	}
	if !strings.Contains(w.Body.String(), `href="`+link+`"`) || strings.Contains(w.Body.String(), "/es/es/") {
		t.Fatalf("hop page does not link same path:\n%s", w.Body.String())
	}
}

func TestNoFetchMetadataClickHops(t *testing.T) {
	done := false
	r := buildTestRunner(t, false, &done)
	h := r.Handler(func() {}, nil, nil)
	link := "/setup?token=" + r.token

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, link, nil))
	if w.Code != http.StatusOK || len(w.Result().Cookies()) != 0 {
		t.Fatalf("no-FM click = %d with %d cookies, want 200 hop", w.Code, len(w.Result().Cookies()))
	}
	reload := link + "&" + handler.SameSiteHopParam + "=1"
	if got := w.Header().Get("Refresh"); got != "0;url="+reload {
		t.Fatalf("hop Refresh = %q, want 0;url=%s", got, reload)
	}
	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, reload, nil))
	if w.Code != http.StatusSeeOther || len(w.Result().Cookies()) == 0 || strings.Contains(w.Header().Get("Location"), "token=") {
		t.Fatalf("hop reload = %d cookies=%d loc=%q", w.Code, len(w.Result().Cookies()), w.Header().Get("Location"))
	}
}

func TestSetupRedSameSiteOriginRefused(t *testing.T) {
	var ran bool
	var gotEmail, gotPassword string
	r := New(Config{
		Complete: func(context.Context) (bool, error) { return false, nil },
		Steps: []Step{{
			Name: "Create Admin",
			Fields: []Field{
				{Name: "ADMIN_EMAIL", Label: i18n.Define("setup_test.admin_email", "Admin email")},
				{Name: "ADMIN_PASSWORD", Label: i18n.Define("setup_test.admin_password", "Admin password"), Secret: true},
			},
			Run: func(_ context.Context, values map[string]string) error {
				ran, gotEmail, gotPassword = true, values["ADMIN_EMAIL"], values["ADMIN_PASSWORD"]
				return nil
			},
		}},
	})
	h := r.Handler(func() {}, nil, nil)
	cookie := exchangeCookie(t, h, r.token)

	form := url.Values{"ADMIN_EMAIL": {"attacker@evil.example"}, "ADMIN_PASSWORD": {"Str0ngPass!x"}}
	req := httptest.NewRequest(http.MethodPost, "/setup", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "app.example.com"
	req.Header.Set("Sec-Fetch-Site", "same-site")
	req.Header.Set("Origin", "https://evil.example.com")
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden || ran {
		t.Errorf("SECURITY: [setup-samesite-csrf] returned %d ran=%v (email %q pw %q), want 403 and ran=false", w.Code, ran, gotEmail, gotPassword)
	}
}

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

func TestHealthStepNamesEveryFailedCheck(t *testing.T) {
	app := framework.NewApp()
	app.RegisterReadiness("cache", func(context.Context) error { return nil })
	step := HealthStep(app)
	if step.Name != "Verify Adapters" || len(step.Fields) != 0 {
		t.Fatalf("step = %q with %d fields", step.Name, len(step.Fields))
	}
	if err := step.Run(context.Background(), nil); err != nil {
		t.Fatalf("Run with every check passing = %v", err)
	}
	app.RegisterReadiness("mailer", func(context.Context) error { return errors.New("smtp refused") })
	app.RegisterReadiness("search", func(context.Context) error { return errors.New("index missing") })
	err := step.Run(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "readiness checks failed:\n  - mailer: ") || !strings.Contains(err.Error(), "\n  - search: ") || strings.Contains(err.Error(), "cache") {
		t.Fatalf("Run with two failing checks = %v", err)
	}
}

func TestSetupHandlerRoutesProbesAndRefusesWhatItCannotServe(t *testing.T) {
	complete := false
	h := buildTestRunner(t, true, &complete).Handler(func() {}, nil, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, "not ready: setup")
	})
	if w := doGet(h, "/readyz"); w.Code != http.StatusServiceUnavailable || w.Body.String() != "not ready: setup" {
		t.Errorf("/readyz = %d %q, want the app's own probe", w.Code, w.Body.String())
	}
	if w := doGet(h, "/healthz"); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "not ready: setup") {
		t.Errorf("/healthz with no probe of its own = %d %q, want the setup 503", w.Code, w.Body.String())
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/setup", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, POST" {
		t.Errorf("DELETE = %d with Allow %q", w.Code, w.Header().Get("Allow"))
	}
	if w := doPost(h, "/setup", "FOO=%zz", nil); w.Code != http.StatusBadRequest {
		t.Errorf("a form that does not parse = %d, want 400", w.Code)
	}
	stepless := New(Config{DisableToken: true, Complete: func(context.Context) (bool, error) { return complete, nil }})
	if w := doGet(stepless.Handler(func() {}, nil, nil), "/setup"); !strings.Contains(w.Body.String(), "The Complete predicate does not observe") || strings.Contains(w.Body.String(), "<form") {
		t.Errorf("a wizard with no steps = %d, want the page that says setup is not wired", w.Code)
	}
	if complete {
		t.Error("a refused request completed setup")
	}
}

func TestSetupStylesheetFollowsTheConfiguredTheme(t *testing.T) {
	complete := false
	theme := style.DefaultTheme()
	theme.Colors.Background.Value = "#0b7285"
	own := New(Config{DisableToken: true, Theme: theme, Complete: func(context.Context) (bool, error) { return complete, nil }})
	css := doGet(own.Handler(func() {}, nil, nil), "/__setup/style.css").Body.String()
	plain := doGet(buildTestRunner(t, true, &complete).Handler(func() {}, nil, nil), "/__setup/style.css").Body.String()
	if !strings.Contains(css, "#0b7285") || strings.Contains(plain, "#0b7285") {
		t.Fatalf("stylesheet with a theme has the colour: %t; without: %t", strings.Contains(css, "#0b7285"), strings.Contains(plain, "#0b7285"))
	}
}
