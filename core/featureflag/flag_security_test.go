package featureflag

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/deploy"
	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func openSQLStore(t *testing.T) (*sql.DB, *SQLStore) {
	t.Helper()
	db := sqltest.OpenMemory(t)
	s, err := NewSQLStore(db)
	if err != nil {
		t.Fatalf("new: %v", err)
	}
	return db, s
}

type errOnNthGet struct {
	inner       Store
	fail, calls int
}

func (s *errOnNthGet) Get(ctx context.Context, key string) (*Flag, error) {
	s.calls++
	if s.calls == s.fail {
		return nil, errors.New("featureflag: transient store error")
	}
	return s.inner.Get(ctx, key)
}

type rawStore struct{ f *Flag }

func (r rawStore) Get(context.Context, string) (*Flag, error) { f := *r.f; return &f, nil }

func userFlag(t *testing.T, users ...string) *Evaluator {
	t.Helper()
	s := NewMemoryStore()
	if err := s.Set(Flag{Key: "beta", Enabled: true, Users: users}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	return NewEvaluator(s)
}

func evalUser(e *Evaluator, tenant, user string) bool {
	return e.Bool(featureflagCtx(context.Background(), user, tenant, ""), "beta")
}

func TestBoolDefaultFailsClosed(t *testing.T) {
	mem := NewMemoryStore()
	mustOK(t, mem.Set(Flag{Key: "kill-payments", Enabled: true, Rollout: 100}))
	for _, tc := range []struct {
		name  string
		store Store
	}{
		{"happy path returns evaluated value", mem},
		{"error on first fetch returns fallback", &errOnNthGet{inner: mem, fail: 1}},
		{"error on second fetch returns fallback", &errOnNthGet{inner: mem, fail: 2}},
		{"absent flag returns fallback", NewMemoryStore()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !NewEvaluator(tc.store).BoolDefault(context.Background(), "kill-payments", true) {
				t.Fatal("must yield true")
			}
		})
	}
}

func TestBoolStoreErrorFailsClosed(t *testing.T) {
	mem := NewMemoryStore()
	mustOK(t, mem.Set(Flag{Key: "danger", Enabled: true, Rollout: 100}))
	ctx := context.Background()
	var nilEval *Evaluator
	for _, e := range []*Evaluator{NewEvaluator(&errOnNthGet{inner: mem, fail: 1}), NewEvaluator(nil), nilEval} {
		if e.Bool(ctx, "danger") {
			t.Fatal("SECURITY: [featureflag] Bool failed open")
		}
	}
}

func TestSQLTableNameGuardShapes(t *testing.T) {
	for _, name := range []string{"users", "USER", "Migrations", "sessions", "select", "table", "1flags", "flag-table", `fl"ags`, "flags;drop", " flags", "", strings.Repeat("f", 65)} {
		db := sqltest.OpenMemory(t)
		_, err := NewSQLStore(db, WithSQLTable(name))
		db.Close()
		if err == nil || !strings.Contains(err.Error(), "unsafe table name") {
			t.Errorf("table %q: err=%v, want unsafe table name", name, err)
		}
	}
	db := sqltest.OpenMemory(t)
	for _, name := range []string{"feature_flags", "flags_v2", "_f"} {
		if _, err := NewSQLStore(db, WithSQLTable(name)); err != nil {
			t.Errorf("valid table %q rejected: %v", name, err)
		}
	}
	if _, err := NewSQLStore(db, WithSQLDialect("mysql")); err == nil {
		t.Error("unsupported dialect accepted")
	}
}

func TestSQLCorruptListColumnsFailLoud(t *testing.T) {
	db, s := openSQLStore(t)
	ctx := context.Background()
	mustOK(t, s.Set(Flag{Key: "checkout", Enabled: true, Rollout: 100, Users: []string{"u1"}}))
	for _, col := range []string{"users", "tenants", "envs"} {
		if _, err := db.ExecContext(ctx, "UPDATE feature_flags SET "+col+" = ? WHERE key = 'checkout'", "not-json"); err != nil {
			t.Fatalf("corrupt %s: %v", col, err)
		}
		if _, err := s.Get(ctx, "checkout"); err == nil {
			t.Errorf("SECURITY: [featureflag] Get tolerated corrupt %s", col)
		}
		if _, err := s.All(ctx); err == nil {
			t.Errorf("All tolerated corrupt %s", col)
		}
	}
	if NewEvaluator(s).Bool(featureflagCtx(ctx, "u1", "", ""), "checkout") {
		t.Error("evaluator answered true from corrupt row")
	}
}

func TestSQLAdversarialKeyRoundTrips(t *testing.T) {
	_, s := openSQLStore(t)
	ctx := context.Background()
	mustOK(t, s.Set(Flag{Key: "stable", Enabled: true}))
	evil := "x'; DROP TABLE feature_flags; --"
	if err := s.Set(Flag{Key: evil, Enabled: true, Rollout: 100}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, evil); err != nil || got == nil || !got.Enabled {
		t.Fatalf("hostile key: %v %+v", err, got)
	}
	if err := s.Delete(evil); err != nil {
		t.Fatal(err)
	}
	if stable, err := s.Get(ctx, "stable"); err != nil || stable == nil || !stable.Enabled {
		t.Fatalf("SECURITY: [featureflag] table damaged: %v %v", stable, err)
	}
}

func TestSQLStore_RoundTrip(t *testing.T) {
	_, s := openSQLStore(t)
	in := Flag{Key: "new-checkout", Enabled: true, Rollout: 25, Users: []string{"alice", "bob"}, Tenants: []string{"acme"}}
	if err := s.Set(in); err != nil {
		t.Fatal(err)
	}
	out, err := s.Get(context.Background(), "new-checkout")
	if err != nil || out == nil || out.Key != in.Key || out.Enabled != in.Enabled || out.Rollout != in.Rollout || !reflect.DeepEqual(out.Users, in.Users) || !reflect.DeepEqual(out.Tenants, in.Tenants) {
		t.Fatalf("got %+v (%v), want %+v", out, err, in)
	}
}

func TestSQLStore_GetMissingNil(t *testing.T) {
	_, s := openSQLStore(t)
	if got, err := s.Get(context.Background(), "nope"); err != nil || got != nil {
		t.Fatalf("got (%v, %v)", got, err)
	}
}

func TestSQLStore_UpsertReplacesExisting(t *testing.T) {
	_, s := openSQLStore(t)
	mustOK(t, s.Set(Flag{Key: "x", Enabled: false}))
	if err := s.Set(Flag{Key: "x", Enabled: true, Rollout: 100, Users: []string{"u"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(context.Background(), "x"); !got.Enabled || got.Rollout != 100 || len(got.Users) != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestSQLStore_Delete(t *testing.T) {
	_, s := openSQLStore(t)
	_ = s.Set(Flag{Key: "x", Enabled: true})
	if err := s.Delete("x"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(context.Background(), "x"); got != nil {
		t.Fatalf("still present: %+v", got)
	}
}

func TestSQLStore_All(t *testing.T) {
	_, s := openSQLStore(t)
	_ = s.Set(Flag{Key: "b", Enabled: true})
	_ = s.Set(Flag{Key: "a", Enabled: false})
	if all, err := s.All(context.Background()); err != nil || len(all) != 2 || all[0].Key != "a" || all[1].Key != "b" {
		t.Fatalf("All = %+v (%v)", all, err)
	}
}

func TestSQLStore_DriveEvaluator(t *testing.T) {
	_, s := openSQLStore(t)
	_ = s.Set(Flag{Key: "x", Enabled: true, Rollout: 100})
	if !NewEvaluator(s).Bool(context.Background(), "x") {
		t.Fatal("evaluator missed persisted flag")
	}
}

func TestSQLStore_EnvListRequiresJSONArray(t *testing.T) {
	db, s := openSQLStore(t)
	ctx := context.Background()
	mustOK(t, s.Set(Flag{Key: "checkout", Enabled: true, Rollout: 100}))
	e := NewEvaluator(s)
	if !e.BoolDefault(ctx, "checkout", false) {
		t.Fatal("empty env list should allow all")
	}
	for _, raw := range []string{"", "null"} {
		if _, err := db.ExecContext(ctx, "UPDATE feature_flags SET envs = ? WHERE key = 'checkout'", raw); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx, "checkout"); err == nil {
			t.Errorf("Get accepted envs=%q", raw)
		}
		if _, err := s.All(ctx); err == nil {
			t.Errorf("All accepted envs=%q", raw)
		}
		if e.BoolDefault(ctx, "checkout", false) {
			t.Errorf("BoolDefault ignored fallback for envs=%q", raw)
		}
	}
}

func TestSQLStore_UnsafeTableRejected(t *testing.T) {
	db, _ := openSQLStore(t)
	if _, err := NewSQLStore(db, WithSQLTable("not safe")); err == nil {
		t.Fatal("expected unsafe table name to be rejected")
	}
}

func TestNewSQLStore_TransientDialectProbeFailsClosed(t *testing.T) {
	t.Run("transient probe fails closed", func(t *testing.T) {
		sqltest.AssertTransientDialectProbeFailsClosed(t, func(_ context.Context, db *sql.DB) error {
			_, err := NewSQLStore(db)
			return err
		})
	})
	t.Run("explicit dialect skips probe", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		mock.ExpectExec("CREATE TABLE IF NOT EXISTS").WillReturnResult(sqlmock.NewResult(0, 0))
		if s, err := NewSQLStore(db, WithSQLDialect("postgres")); err != nil || s == nil {
			t.Fatalf("got (%v, %v)", s, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestUserAllowListRefusesOtherTenants(t *testing.T) {
	bare := userFlag(t, "42")
	if evalUser(bare, "acme", "42") || evalUser(bare, "beta", "42") {
		t.Error("SECURITY: [featureflag] bare id matched inside tenant")
	}
	scoped := userFlag(t, "acme:42")
	if !evalUser(scoped, "acme", "42") || evalUser(scoped, "beta", "42") || evalUser(scoped, "acme", "43") || evalUser(scoped, "", "42") {
		t.Error("scoped allow-list mismatch")
	}
}

func TestUserAllowListBareIDWithoutTenant(t *testing.T) {
	e := userFlag(t, "42", "alice@example.com")
	if !evalUser(e, "", "42") || !evalUser(e, "", "alice@example.com") || evalUser(e, "", "43") {
		t.Fatal("bare id matching broken")
	}
}

func TestUserAllowListReadsRequestTenant(t *testing.T) {
	bare, scoped := userFlag(t, "42"), userFlag(t, "acme:42")
	ctx := WithContext(handler.SetTenantID(context.Background(), "acme"), EvalContext{UserID: "42"})
	if bare.Bool(ctx, "beta") || !scoped.Bool(ctx, "beta") {
		t.Error("request tenant mismatch")
	}
	if scoped.Bool(WithContext(ctx, EvalContext{UserID: "42", TenantID: "beta"}), "beta") {
		t.Error("request tenant overrode explicit TenantID")
	}
	if !memEval(Flag{Key: "beta", Enabled: true, Tenants: []string{"acme"}}).Bool(WithContext(handler.SetTenantID(context.Background(), "acme"), EvalContext{}), "beta") {
		t.Error("Tenants list missed request tenant")
	}
}

func TestUserEntrySpellingIsUnambiguous(t *testing.T) {
	for _, c := range []struct{ tenant, user, entry string }{
		{"", "42", "42"}, {"", "google:42", ":google:42"}, {"acme", "42", "acme:42"},
		{"acme", "google:42", "acme:google:42"}, {"a:b", "c", "a%3Ab:c"}, {"50%", "x", "50%25:x"},
	} {
		if got := UserEntry(c.tenant, c.user); got != c.entry {
			t.Errorf("UserEntry(%q, %q) = %q, want %q", c.tenant, c.user, got, c.entry)
		}
		if ten, usr, err := ParseUserEntry(c.entry); err != nil || ten != c.tenant || usr != c.user {
			t.Errorf("ParseUserEntry(%q) = %q, %q, %v", c.entry, ten, usr, err)
		}
		if !evalUser(userFlag(t, c.entry), c.tenant, c.user) {
			t.Errorf("%q did not match (%q, %q)", c.entry, c.tenant, c.user)
		}
	}
	if e := userFlag(t, "a:b:c"); evalUser(e, "a:b", "c") || !evalUser(e, "a", "b:c") {
		t.Error("a:b:c split wrongly")
	}
	if evalUser(userFlag(t, "google:42"), "", "google:42") {
		t.Error("google:42 matched without tenant")
	}
}

func TestMalformedUserEntries(t *testing.T) {
	for _, entry := range []string{"", "acme:", ":", "%zz:42", "%3:42"} {
		if _, _, err := ParseUserEntry(entry); err == nil {
			t.Errorf("ParseUserEntry(%q) accepted", entry)
		}
		if err := NewMemoryStore().Set(Flag{Key: "k", Users: []string{"ok", entry}}); err == nil {
			t.Errorf("MemoryStore.Set accepted %q", entry)
		}
		_, s := openSQLStore(t)
		if err := s.Set(Flag{Key: "k", Users: []string{entry}}); err == nil {
			t.Errorf("SQLStore.Set accepted %q", entry)
		}
	}
	e := NewEvaluator(rawStore{f: &Flag{Key: "beta", Enabled: true, Users: []string{"acme:", "%zz:42", ""}}})
	for _, c := range [][2]string{{"acme", ""}, {"", "acme:"}, {"%zz", "42"}, {"", ""}} {
		if evalUser(e, c[0], c[1]) {
			t.Errorf("malformed entry matched (%q, %q)", c[0], c[1])
		}
	}
}

func TestRolloutBucketsPerTenantUser(t *testing.T) {
	s := NewMemoryStore()
	_ = s.Set(Flag{Key: "ramp", Enabled: true, Rollout: 50})
	e := NewEvaluatorWithSalt(s, "pepper")
	on := func(tenant, user string) bool {
		return e.Bool(featureflagCtx(context.Background(), user, tenant, ""), "ramp")
	}
	differ := 0
	for i := range 200 {
		u := fmt.Sprint("u", i)
		if on("acme", u) != on("beta", u) {
			differ++
		}
		if on("acme", u) != (bucket("pepper", "ramp", UserEntry("acme", u)) < 50) || on("", u) != (bucket("pepper", "ramp", u) < 50) {
			t.Fatalf("bucketing mismatch for %s", u)
		}
	}
	if differ == 0 || on("acme", "") != (bucket("pepper", "ramp", "acme") < 50) {
		t.Fatal("tenant rollout bucketing failed")
	}
}

func assertStoreEvalParity(t *testing.T, sets []Flag, mem, sq *Evaluator) {
	t.Helper()
	callers := []EvalContext{
		{}, {UserID: "1"}, {UserID: "7", TenantID: "acme"}, {UserID: "7", TenantID: "beta", Env: "prod"},
		{UserID: "9", Env: "prod"}, {UserID: "g:1", Env: "prod"}, {TenantID: "beta", Env: "dev"},
	}
	for i := range 40 {
		callers = append(callers, EvalContext{UserID: fmt.Sprint(i), TenantID: "t", Env: "prod"})
	}
	for _, f := range sets {
		for _, ec := range callers {
			ctx := WithContext(context.Background(), ec)
			if mem.Bool(ctx, f.Key) != sq.Bool(ctx, f.Key) || mem.BoolDefault(ctx, f.Key, true) != sq.BoolDefault(ctx, f.Key, true) {
				t.Errorf("parity mismatch for %q %+v", f.Key, ec)
			}
		}
	}
}

func TestSweepFeatureflagStoreParity(t *testing.T) {
	_, sqlStore := openSQLStore(t)
	stores := map[string]MutableStore{"memory": NewMemoryStore(), "sql": sqlStore}
	sets := []Flag{
		{Key: ""}, {Key: "bad-user", Enabled: true, Users: []string{"acme:"}},
		{Key: "bad-escape", Enabled: true, Users: []string{"a%zz:1"}},
		{Key: "over", Enabled: true, Rollout: 250}, {Key: "under", Enabled: true, Rollout: -5},
		{Key: "half", Enabled: true, Rollout: 50}, {Key: "off", Enabled: false, Rollout: 100, Users: []string{"1"}},
		{Key: "lists", Enabled: true, Users: []string{"acme:7", "9", ":g:1"}, Tenants: []string{"beta"}, Envs: []string{"prod"}},
		{Key: "k'; DROP TABLE feature_flags; --", Enabled: true, Rollout: 100},
	}
	errs := map[string][]string{}
	for name, s := range stores {
		for _, f := range sets {
			errs[name] = append(errs[name], fmt.Sprint(s.Set(f)))
		}
	}
	for i := range sets {
		if errs["memory"][i] != errs["sql"][i] {
			t.Errorf("Set(%q): memory %q, sql %q", sets[i].Key, errs["memory"][i], errs["sql"][i])
		}
	}
	assertStoreEvalParity(t, sets, NewEvaluator(stores["memory"]), NewEvaluator(stores["sql"]))
	for _, key := range []string{"over", "under"} {
		a, _ := stores["memory"].Get(context.Background(), key)
		b, _ := stores["sql"].Get(context.Background(), key)
		if a.Rollout != b.Rollout {
			t.Errorf("%s rollout: memory %d, sql %d", key, a.Rollout, b.Rollout)
		}
	}
}

func featureflagCtx(ctx context.Context, user, tenant, env string) context.Context {
	return WithContext(ctx, EvalContext{UserID: user, TenantID: tenant, Env: env})
}

func memEval(f Flag) *Evaluator {
	s := NewMemoryStore()
	if err := s.Set(f); err != nil {
		panic(err)
	}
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
	mustOK(t, s.Set(Flag{Key: "f", Enabled: true, Users: []string{"1"}}))
	got, _ := s.Get(context.Background(), "f")
	got.Users[0] = "2"
	if again, _ := s.Get(context.Background(), "f"); again.Users[0] != "1" {
		t.Fatal("Get returned aliased slice")
	}
	in := Flag{Key: "g", Enabled: true, Users: []string{"1"}}
	mustOK(t, s.Set(in))
	in.Users[0] = "2"
	if g, _ := s.Get(context.Background(), "g"); g.Users[0] != "1" {
		t.Fatal("Set aliased caller slice")
	}
}

func mustOK(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
