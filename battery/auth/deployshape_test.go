package auth

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework"
)

const deployTestSecret = "test-secret-0123456789abcdef0123"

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

type stubLimitStore struct{}

func (stubLimitStore) Allow(context.Context, string, RateLimiterConfig) (bool, time.Duration, error) {
	return true, 0, nil
}

type initHookPlugin struct {
	name string
	init func(*AuthManager) error
}

func (p initHookPlugin) Name() string              { return p.name }
func (p initHookPlugin) Init(m *AuthManager) error { return p.init(m) }

func newDeployMgr(cfg AuthConfig) *AuthManager {
	cfg.JWTSecret = deployTestSecret
	cfg.AllowInMemoryStores = true
	return New(cfg)
}

func newDeployCoreMgr(t *testing.T, cfg AuthConfig) *AuthManager {
	t.Helper()
	m := newDeployMgr(cfg)
	m.Use(NewCorePlugin())
	if err := m.Init(nil); err != nil {
		t.Fatal(err)
	}
	return m
}

func newDeployApp(opts ...framework.AppOption) *framework.App {
	base := []framework.AppOption{
		framework.WithoutDefaultMiddleware(),
		framework.WithSecret("0123456789abcdef0123456789abcdef"),
	}
	return framework.NewApp(append(base, opts...)...)
}

func bootErr(t *testing.T, app *framework.App) error {
	t.Helper()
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

func limiterFindings(got []framework.DeployFinding) []string {
	var out []string
	for _, f := range got {
		if strings.Contains(f.Problem, "rate limiters") {
			out = append(out, f.Problem)
		}
	}
	return out
}

func TestCheckDeployShapeRefusesMemorySessionsOnReplicas(t *testing.T) {
	m := newDeployMgr(AuthConfig{})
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

func TestCheckDeployShapeNamesEveryMemoryStore(t *testing.T) {
	m := newDeployMgr(AuthConfig{})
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

func TestDeployShapeSeesASessionStoreSwappedInInit(t *testing.T) {
	app := newDeployApp(framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := newDeployMgr(AuthConfig{})
	m.SetSessionStore(stubDurableSessions{m.SessionStore()})
	m.Use(initHookPlugin{"memory-sessions", func(m *AuthManager) error {
		m.SetSessionStore(NewMemorySessionStore())
		return nil
	}})
	app.RegisterBattery(m)
	if err := bootErr(t, app); err == nil || !strings.Contains(err.Error(), "auth keeps sessions in memory") {
		t.Fatalf("an auth plugin swapped in memory sessions on 2 replicas: %v", err)
	}
}

func TestDeployShapeAcceptsASessionStoreMadeDurableInInit(t *testing.T) {
	app := newDeployApp(framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := newDeployMgr(AuthConfig{})
	m.Use(initHookPlugin{"durable-sessions", func(m *AuthManager) error {
		m.SetSessionStore(stubDurableSessions{m.SessionStore()})
		return nil
	}})
	app.RegisterBattery(m)
	app.OnReady(func(string) { go func() { _ = app.Shutdown(context.Background()) }() })
	if err := bootErr(t, app); err != nil {
		t.Fatalf("a durable store installed in Init was refused: %v", err)
	}
}

func TestInitAppChecksTheDeployShape(t *testing.T) {
	app := newDeployApp(framework.WithDeployShape(framework.DeployShape{Replicas: 2}))
	m := newDeployMgr(AuthConfig{})
	if err := m.Init(app); err != nil {
		t.Fatal(err)
	}
	if err := bootErr(t, app); err == nil || !strings.Contains(err.Error(), "auth keeps sessions in memory") {
		t.Fatalf("boot with memory sessions on 2 replicas: %v", err)
	}
}

func TestCheckDeployShapeSkipsWorkers(t *testing.T) {
	app := framework.NewApp(framework.WithoutDefaultMiddleware(), framework.WithRole(framework.RoleWorker))
	m := newDeployMgr(AuthConfig{})
	if err := m.Init(app); err != nil {
		t.Fatal(err)
	}
	if got := m.CheckDeployShape(framework.DeployShape{Replicas: 3}); len(got) != 0 {
		t.Fatalf("worker replicas, which resolve no sessions, got findings: %+v", got)
	}
}

func TestCheckDeployShapeNamesInMemoryRateLimiters(t *testing.T) {
	shared := &RateLimiterConfig{MaxAttempts: 30, Window: time.Minute, Store: stubLimitStore{}}
	m := newDeployCoreMgr(t, AuthConfig{LoginRateLimit: shared})
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 1, Disk: framework.DiskEphemeral})); len(got) != 0 {
		t.Fatalf("1 replica: %q", got)
	}
	got := strings.Join(limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2})), "\n")
	if !strings.Contains(got, "register") || !strings.Contains(got, "2 replicas") {
		t.Fatalf("2 replicas on default limits: %q", got)
	}
	if strings.Contains(got, "login_ip") {
		t.Fatalf("a limiter on a shared store was named: %q", got)
	}
	if strings.Contains(got, "mail_address") {
		t.Fatalf("the per-address mail cooldown, which auth.md advises keeping in memory, was named: %q", got)
	}
	m.Use(NewEmailCodePlugin(EmailCodeConfig{}))
	if got := strings.Join(limiterFindings(m.CheckDeployShape(framework.DeployShape{ScaleToZero: true})), "\n"); !strings.Contains(got, "emailcode_challenge") {
		t.Fatalf("scale to zero, email codes: %q", got)
	}
}

func TestLimiterFindingsFollowTheShape(t *testing.T) {
	m := newDeployCoreMgr(t, AuthConfig{})
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2})); len(got) != 1 || !strings.Contains(got[0], "2 replicas") {
		t.Fatalf("2 replicas: %q", got)
	}
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 1, ScaleToZero: true})); len(got) != 1 || !strings.Contains(got[0], "idle app") {
		t.Fatalf("scale to zero: %q", got)
	}
	shared := func() *RateLimiterConfig {
		return &RateLimiterConfig{MaxAttempts: 30, Window: time.Minute, Store: stubLimitStore{}}
	}
	all := newDeployCoreMgr(t, AuthConfig{LoginRateLimit: shared(), LoginRateLimitPerAccount: shared(), RegisterRateLimit: shared()})
	if got := limiterFindings(all.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true})); len(got) != 0 {
		t.Fatalf("every limiter on a shared store: %q", got)
	}
}

func TestRateLimitersListsEveryPluginLimiter(t *testing.T) {
	m := newDeployMgr(AuthConfig{})
	m.Use(NewCorePlugin().WithTwoFactorURL("/2fa"))
	m.Use(NewTwoFAPlugin(TwoFAConfig{}))
	m.Use(NewMagicLinkPlugin(MagicLinkConfig{BaseURL: "https://app.example", TwoFactorURL: "/2fa"}))
	m.Use(NewEmailCodePlugin(EmailCodeConfig{TwoFactorURL: "/2fa"}))
	m.Use(NewPasskeyPlugin(PasskeyConfig{RPID: "app.example", RPName: "x", Origins: []string{"https://app.example"}, NoAddedNotice: true, TwoFactorURL: "/2fa"}))
	m.Use(NewPasswordResetPlugin(PasswordResetConfig{BaseURL: "https://app.example"}))
	m.Use(NewEmailVerificationPlugin(EmailVerificationConfig{BaseURL: "https://app.example"}))
	if err := m.Init(nil); err != nil {
		t.Fatal(err)
	}
	listed, limiterType, fields := m.rateLimiters(), reflect.TypeOf((*RateLimiter)(nil)), 0
	for _, name := range m.order {
		rv := reflect.ValueOf(m.plugins[name]).Elem()
		for i := range rv.NumField() {
			f := rv.Field(i)
			if f.Type() != limiterType || f.IsNil() {
				continue
			}
			fields++
			if !slices.Contains(listed, (*RateLimiter)(f.UnsafePointer())) {
				t.Errorf("%s.%s is not in rateLimiters()", rv.Type().Name(), rv.Type().Field(i).Name)
			}
		}
	}
	if fields == 0 {
		t.Fatal("found no limiter fields")
	}
	if slices.Contains(listed, m.mailAddressLimit) {
		t.Error("the per-address mail cooldown is listed")
	}
}

func TestEmailCodeChallengeLimitSharesTheVerifyStore(t *testing.T) {
	p := NewEmailCodePlugin(EmailCodeConfig{VerifyRateLimit: &RateLimiterConfig{MaxAttempts: 5, Window: time.Minute, Store: stubLimitStore{}}})
	if !p.challenge.Shared() {
		t.Fatal("the challenge limiter counts in memory while the verify limiter has a store")
	}
}

func TestOAuth2NeedsAStateSecretOnReplicas(t *testing.T) {
	random := NewOAuth2Plugin(OAuth2Config{})
	if got := random.CheckDeployShape(framework.DeployShape{Replicas: 1}); len(got) != 0 {
		t.Fatalf("1 replica: %+v", got)
	}
	if got := random.CheckDeployShape(framework.DeployShape{Replicas: 2}); len(got) != 1 || !got[0].Refuse {
		t.Fatalf("2 replicas, random state key: %+v", got)
	}
	if got := random.CheckDeployShape(framework.DeployShape{Replicas: 1, ScaleToZero: true}); len(got) != 1 || got[0].Refuse {
		t.Fatalf("scale to zero, random state key: want one warning, got %+v", got)
	}
	set := NewOAuth2Plugin(OAuth2Config{StateSecret: "0123456789abcdef"})
	if got := set.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true}); len(got) != 0 {
		t.Fatalf("2 replicas with a StateSecret: %+v", got)
	}
	m := newDeployMgr(AuthConfig{})
	m.Use(random)
	found := false
	for _, f := range m.CheckDeployShape(framework.DeployShape{Replicas: 2}) {
		if strings.Contains(f.Problem, "OAuth2Plugin signs its state") {
			found = true
		}
	}
	if !found {
		t.Fatal("the manager did not ask the OAuth2 plugin")
	}
}
