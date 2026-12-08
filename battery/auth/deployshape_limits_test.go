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

type stubLimitStore struct{}

func (stubLimitStore) Allow(context.Context, string, RateLimiterConfig) (bool, time.Duration, error) {
	return true, 0, nil
}

func limiterFinding(got []framework.DeployFinding) string {
	for _, f := range got {
		if strings.Contains(f.Problem, "rate limiters") {
			return f.Problem
		}
	}
	return ""
}

func TestCheckDeployShapeNamesInMemoryRateLimiters(t *testing.T) {
	shared := &RateLimiterConfig{MaxAttempts: 30, Window: time.Minute, Store: stubLimitStore{}}
	m := withCore(t, AuthConfig{LoginRateLimit: shared})
	if got := limiterFinding(m.CheckDeployShape(framework.DeployShape{Replicas: 1, Disk: framework.DiskEphemeral})); got != "" {
		t.Fatalf("1 replica: %s", got)
	}
	got := limiterFinding(m.CheckDeployShape(framework.DeployShape{Replicas: 2}))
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
	if got := limiterFinding(m.CheckDeployShape(framework.DeployShape{ScaleToZero: true})); !strings.Contains(got, "emailcode_challenge") {
		t.Fatalf("scale to zero, email codes: %q", got)
	}
}

// withCore returns a manager on cfg with the core plugin set up, which
// builds the login and register limiters in Init.
func withCore(t *testing.T, cfg AuthConfig) *AuthManager {
	t.Helper()
	cfg.JWTSecret = "test-secret-0123456789abcdef0123"
	cfg.AllowInMemoryStores = true
	m := New(cfg)
	m.Use(NewCorePlugin())
	if err := m.Init(nil); err != nil {
		t.Fatal(err)
	}
	return m
}

// One finding per fact of the shape, and none when every limiter counts in
// a shared store.
func TestLimiterFindingsFollowTheShape(t *testing.T) {
	m := withCore(t, AuthConfig{})
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 2})); len(got) != 1 || !strings.Contains(got[0], "2 replicas") {
		t.Fatalf("2 replicas: %q", got)
	}
	if got := limiterFindings(m.CheckDeployShape(framework.DeployShape{Replicas: 1, ScaleToZero: true})); len(got) != 1 || !strings.Contains(got[0], "idle app") {
		t.Fatalf("scale to zero: %q", got)
	}
	shared := func() *RateLimiterConfig {
		return &RateLimiterConfig{MaxAttempts: 30, Window: time.Minute, Store: stubLimitStore{}}
	}
	all := withCore(t, AuthConfig{LoginRateLimit: shared(), LoginRateLimitPerAccount: shared(), RegisterRateLimit: shared()})
	if got := limiterFindings(all.CheckDeployShape(framework.DeployShape{Replicas: 2, ScaleToZero: true})); len(got) != 0 {
		t.Fatalf("every limiter on a shared store: %q", got)
	}
}

// rateLimiters lists every limiter the manager's plugins hold once set up,
// so a limiter added to a plugin without listing it fails here.
func TestRateLimitersListsEveryPluginLimiter(t *testing.T) {
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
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
	listed := m.rateLimiters()
	limiterType := reflect.TypeOf((*RateLimiter)(nil))
	fields := 0
	for _, name := range m.order {
		rv := reflect.ValueOf(m.plugins[name]).Elem()
		for i := range rv.NumField() {
			f := rv.Field(i)
			if f.Type() != limiterType || f.IsNil() {
				continue
			}
			fields++
			rl := (*RateLimiter)(f.UnsafePointer())
			if !slices.Contains(listed, rl) {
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

func limiterFindings(got []framework.DeployFinding) []string {
	var out []string
	for _, p := range problems(got) {
		if strings.Contains(p, "rate limiters") {
			out = append(out, p)
		}
	}
	return out
}

// The per-code guess limit has no config of its own, so it counts in the
// verify limit's store: on replicas a guesser gets no extra tries per code.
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
	m := New(AuthConfig{JWTSecret: "test-secret-0123456789abcdef0123", AllowInMemoryStores: true})
	m.Use(random)
	if !strings.Contains(strings.Join(problems(m.CheckDeployShape(framework.DeployShape{Replicas: 2})), "\n"), "OAuth2Plugin signs its state") {
		t.Fatal("the manager did not ask the OAuth2 plugin")
	}
}

func problems(got []framework.DeployFinding) []string {
	var out []string
	for _, f := range got {
		out = append(out, f.Problem)
	}
	return out
}
