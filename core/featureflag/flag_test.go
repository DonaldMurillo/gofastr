package featureflag

import (
	"context"
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func featureflagCtx(ctx context.Context, user, tenant, env string) context.Context {
	return WithContext(ctx, EvalContext{UserID: user, TenantID: tenant, Env: env})
}

func memEval(f Flag) *Evaluator {
	s := NewMemoryStore()
	_ = s.Set(f)
	return NewEvaluator(s)
}

func testSubject(i int) string {
	b := []byte("subject-")
	for n := i; ; n /= 10 {
		b = append(b, byte('0'+n%10))
		if n < 10 {
			break
		}
	}
	return string(b)
}

func TestMemoryStore_GetMissingReturnsNil(t *testing.T) {
	if f, err := NewMemoryStore().Get(context.Background(), "nope"); err != nil || f != nil {
		t.Fatalf("got (%v, %v), want (nil, nil)", f, err)
	}
}

func TestMemoryStore_SetEmptyKeyErrors(t *testing.T) {
	if err := NewMemoryStore().Set(Flag{}); err == nil {
		t.Fatal("expected error on empty key")
	}
}

func TestMemoryStore_RolloutClamped(t *testing.T) {
	s := NewMemoryStore()
	for _, tc := range []struct {
		key      string
		in, want int
	}{{"x", 200, 100}, {"y", -5, 0}} {
		if err := s.Set(Flag{Key: tc.key, Enabled: true, Rollout: tc.in}); err != nil {
			t.Fatal(err)
		}
		if f, _ := s.Get(context.Background(), tc.key); f.Rollout != tc.want {
			t.Fatalf("%s rollout = %d, want %d", tc.key, f.Rollout, tc.want)
		}
	}
}

func TestMemoryStoreDeployShape(t *testing.T) {
	deploytest.Run(t, NewMemoryStore(), []deploytest.Case{
		{Shape: deploy.Shape{Replicas: 1, ScaleToZero: true, Disk: deploy.Ephemeral}, Want: nil},
		{Shape: deploy.Shape{Replicas: 2}, Want: []string{deploytest.Warn}},
	})
}

func TestEvaluator_DisabledKillsEverything(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: false, Rollout: 100, Users: []string{"u1"}})
	if e.Bool(featureflagCtx(context.Background(), "u1", "", ""), "x") {
		t.Fatal("disabled flag should be off")
	}
}

func TestEvaluator_UserAllowlist(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Users: []string{"alice"}})
	for _, tc := range []struct {
		userID string
		want   bool
	}{{"alice", true}, {"bob", false}, {"", false}} {
		if got := e.Bool(featureflagCtx(context.Background(), tc.userID, "", ""), "x"); got != tc.want {
			t.Fatalf("userID=%q: got %v want %v", tc.userID, got, tc.want)
		}
	}
}

func TestEvaluator_TenantAllowlist(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Tenants: []string{"acme"}})
	if !e.Bool(featureflagCtx(context.Background(), "", "acme", ""), "x") {
		t.Fatal("acme tenant should match")
	}
	if e.Bool(featureflagCtx(context.Background(), "", "beta", ""), "x") {
		t.Fatal("beta tenant should not match")
	}
}

func TestEvaluator_RolloutZeroOff(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Rollout: 0})
	for i := range 100 {
		if e.Bool(featureflagCtx(context.Background(), "u"+string(rune('0'+i%10)), "", ""), "x") {
			t.Fatal("rollout 0 should be off")
		}
	}
}

func TestEvaluator_RolloutHundredOn(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Rollout: 100})
	for i := range 100 {
		if !e.Bool(featureflagCtx(context.Background(), "u"+string(rune('0'+i%10)), "", ""), "x") {
			t.Fatal("rollout 100 should be on")
		}
	}
}

func TestEvaluator_RolloutStableAcrossCalls(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Rollout: 50})
	ctx := featureflagCtx(context.Background(), "alice", "", "")
	first := e.Bool(ctx, "x")
	for i := range 20 {
		if e.Bool(ctx, "x") != first {
			t.Fatalf("flipped on call %d", i)
		}
	}
}

func TestEvaluator_RolloutPartiallyDistributes(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Rollout: 50})
	on := 0
	for i := range 1000 {
		if e.Bool(featureflagCtx(context.Background(), testSubject(i), "", ""), "x") {
			on++
		}
	}
	if on < 400 || on > 600 {
		t.Fatalf("50%% rollout = %d/1000", on)
	}
}

func TestEvaluator_EnvAllowlistGatesByEvalContextEnv(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Rollout: 100, Envs: []string{"staging"}})
	if !e.Bool(featureflagCtx(context.Background(), "u", "", "staging"), "x") {
		t.Fatal("staging should match")
	}
	if e.Bool(featureflagCtx(context.Background(), "u", "", "production"), "x") {
		t.Fatal("production should not match")
	}
}

func TestEvaluator_EnvEmptyEnvsMeansAnyEnv(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Rollout: 100})
	for _, env := range []string{"", "dev", "staging", "production"} {
		if !e.Bool(featureflagCtx(context.Background(), "u", "", env), "x") {
			t.Fatalf("env=%q should match", env)
		}
	}
}

func TestEvaluator_EnvAllowlistOverridesUserAllowlist(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Users: []string{"alice"}, Envs: []string{"dev"}})
	if !e.Bool(featureflagCtx(context.Background(), "alice", "", "dev"), "x") {
		t.Fatal("alice in dev should match")
	}
	if e.Bool(featureflagCtx(context.Background(), "alice", "", "production"), "x") {
		t.Fatal("alice in prod must not bypass Envs")
	}
}

func TestEvaluator_MissingFlagFalse(t *testing.T) {
	if NewEvaluator(NewMemoryStore()).Bool(context.Background(), "absent") {
		t.Fatal("absent flag should be false")
	}
}

func TestEvaluator_NilStoreFalse(t *testing.T) {
	if NewEvaluator(nil).Bool(context.Background(), "x") {
		t.Fatal("nil store should be false")
	}
}

func TestDefault_Helpers(t *testing.T) {
	prev := Default()
	SetDefault(memEval(Flag{Key: "x", Enabled: true, Rollout: 100}))
	defer SetDefault(prev)
	if !Bool(context.Background(), "x") {
		t.Fatal("global Bool should consult Default()")
	}
}

func TestDefault_NilAfterClear(t *testing.T) {
	prev := Default()
	SetDefault(nil)
	defer SetDefault(prev)
	if Bool(context.Background(), "anything") {
		t.Fatal("Bool with nil default should return false")
	}
}

func TestFromContext_ZeroValue(t *testing.T) {
	for _, ctx := range []context.Context{context.Background(), nil} {
		if got := FromContext(ctx); got.UserID != "" || got.TenantID != "" || got.Env != "" || got.Attrs != nil {
			t.Fatalf("got %+v", got)
		}
	}
}

func TestEvaluator_BoolDefaultReturnsFallbackWhenKeyMissing(t *testing.T) {
	e := NewEvaluator(NewMemoryStore())
	if !e.BoolDefault(context.Background(), "absent", true) || e.BoolDefault(context.Background(), "absent", false) {
		t.Fatal("missing key must return fallback")
	}
}

func TestEvaluator_BoolDefaultRespectsExplicitDisabled(t *testing.T) {
	if memEval(Flag{Key: "x", Enabled: false, Rollout: 100}).BoolDefault(context.Background(), "x", true) {
		t.Fatal("disabled flag must override default=true")
	}
}

func TestEvaluator_BoolDefaultRespectsExplicitEnabled(t *testing.T) {
	if !memEval(Flag{Key: "x", Enabled: true, Rollout: 100}).BoolDefault(featureflagCtx(context.Background(), "u1", "", ""), "x", false) {
		t.Fatal("enabled flag must override default=false")
	}
}

func TestEvaluator_EmptySubjectOffBelowFullRollout(t *testing.T) {
	e := memEval(Flag{Key: "x", Enabled: true, Rollout: 50})
	ctx := WithContext(context.Background(), EvalContext{})
	for range 20 {
		if e.Bool(ctx, "x") {
			t.Fatal("anonymous subject must not see partial rollout")
		}
	}
}

func TestEvaluator_EmptySubjectOnAtFullRollout(t *testing.T) {
	if !memEval(Flag{Key: "x", Enabled: true, Rollout: 100}).Bool(WithContext(context.Background(), EvalContext{}), "x") {
		t.Fatal("anonymous subject at rollout=100 should see flag")
	}
}

func TestEvaluator_SaltShiftsBuckets(t *testing.T) {
	s := NewMemoryStore()
	_ = s.Set(Flag{Key: "k", Enabled: true, Rollout: 50})
	e1, e2 := NewEvaluatorWithSalt(s, "process-a"), NewEvaluatorWithSalt(s, "process-b")
	disagreements := 0
	for i := range 200 {
		c := featureflagCtx(context.Background(), fmt.Sprintf("user-%c%c", 'A'+i%26, '0'+i%10), "", "")
		if e1.Bool(c, "k") != e2.Bool(c, "k") {
			disagreements++
		}
	}
	if disagreements < 10 {
		t.Fatalf("salted evaluators disagreed only %d/200", disagreements)
	}
}

func TestAllSnapshotDoesNotShareSlices(t *testing.T) {
	store := NewMemoryStore()
	ctx := featureflagCtx(context.Background(), "admin", "t1", "prod")
	if err := store.Set(Flag{Key: "beta", Enabled: true, Users: []string{"alice@example.com", "bob@example.com"}, Tenants: []string{"t-prod"}, Envs: []string{"prod"}}); err != nil {
		t.Fatal(err)
	}
	snap := store.All()
	if len(snap) != 1 {
		t.Fatalf("All: len %d", len(snap))
	}
	snap[0].Users[0], snap[0].Tenants[0] = "SCRUBBED@example.invalid", "SCRUBBED"
	if got, err := store.Get(ctx, "beta"); err != nil || got == nil || got.Users[0] != "alice@example.com" || got.Tenants[0] != "t-prod" {
		t.Fatalf("SECURITY: [flag-snapshot-alias] got=%+v err=%v", got, err)
	}
	users := []string{"carol@example.com"}
	if err := store.Set(Flag{Key: "beta2", Enabled: true, Users: users}); err != nil {
		t.Fatal(err)
	}
	users[0] = "mallory@example.com"
	if got, err := store.Get(ctx, "beta2"); err != nil || got == nil || got.Users[0] != "carol@example.com" {
		t.Fatalf("SECURITY: [flag-set-alias] got=%+v err=%v", got, err)
	}
	snap2 := store.All()
	for i := range snap2 {
		snap2[i].Enabled = false
	}
	if g, _ := store.Get(ctx, "beta"); g != nil && !g.Enabled {
		t.Error("value-field edits leaked into store")
	}
}

func TestSweepFeatureflagEmptyTenantNeverMatches(t *testing.T) {
	if memEval(Flag{Key: "f", Enabled: true, Tenants: []string{""}}).Bool(context.Background(), "f") {
		t.Fatal("empty Tenants entry matched caller with no tenant")
	}
}

func TestSweepFeatureflagContextEvaluatorWins(t *testing.T) {
	SetDefault(memEval(Flag{Key: "f", Enabled: true, Rollout: 100}))
	t.Cleanup(func() { SetDefault(nil) })
	if !Bool(context.Background(), "f") {
		t.Fatal("Bool ignored Default")
	}
	if Bool(WithEvaluator(context.Background(), nil), "f") {
		t.Fatal("nil evaluator fell back to Default")
	}
	if Bool(WithEvaluator(context.Background(), NewEvaluator(NewMemoryStore())), "f") {
		t.Fatal("context evaluator lost to Default")
	}
}

func TestSweepFeatureflagGetReturnsACopy(t *testing.T) {
	s := NewMemoryStore()
	_ = s.Set(Flag{Key: "f", Enabled: true, Users: []string{"1"}})
	got, _ := s.Get(context.Background(), "f")
	got.Users[0] = "2"
	if again, _ := s.Get(context.Background(), "f"); again.Users[0] != "1" {
		t.Fatal("Get returned aliased slice")
	}
	in := Flag{Key: "g", Enabled: true, Users: []string{"1"}}
	_ = s.Set(in)
	in.Users[0] = "2"
	if g, _ := s.Get(context.Background(), "g"); g.Users[0] != "1" {
		t.Fatal("Set aliased caller slice")
	}
}
