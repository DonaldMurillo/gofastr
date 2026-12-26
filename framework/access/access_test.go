package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type secResolverUser string

func (u secResolverUser) GetID() string { return string(u) }

func secResolverCtx(id string) context.Context {
	return handler.SetUser(context.Background(), secResolverUser(id))
}

func collectEvaluations(t *testing.T) *[]Evaluation {
	t.Helper()
	var mu sync.Mutex
	var seen []Evaluation
	SetObserver(func(e Evaluation) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, e)
	})
	t.Cleanup(func() { SetObserver(nil) })
	return &seen
}

func approverCtx(t *testing.T, scopes []string, d Decider) context.Context {
	t.Helper()
	p := NewRolePolicy()
	if err := p.Grant("admin", "orders:approve", "orders:update"); err != nil {
		t.Fatal(err)
	}
	ctx := WithRoles(WithPolicy(context.Background(), p), []string{"admin"})
	if d != nil {
		ctx = WithDecider(ctx, d)
	}
	if scopes != nil {
		ctx = WithHeldScopes(ctx, scopes)
	}
	return ctx
}

func TestScopeMatch_Algebra(t *testing.T) {
	cases := []struct {
		granted  []Permission
		required Permission
		want     bool
	}{
		{[]Permission{"posts:read"}, "posts:read", true},
		{[]Permission{"posts:read"}, "posts:write", false},
		{[]Permission{"posts:*"}, "posts:read", true},
		{[]Permission{"posts:*"}, "posts:delete", true},
		{[]Permission{"posts:*"}, "users:read", false},
		{[]Permission{"*:read"}, "posts:read", true},
		{[]Permission{"*:read"}, "users:read", true},
		{[]Permission{"*:read"}, "posts:write", false},
		{[]Permission{"*:*"}, "anything:here", true},
		{[]Permission{"*:*"}, "posts:read", true},
		{[]Permission{"posts:read", "users:*"}, "users:delete", true},
		{[]Permission{"posts:read", "users:*"}, "posts:write", false},
	}
	for _, c := range cases {
		if got := ScopeMatch(c.granted, c.required); got != c.want {
			t.Errorf("ScopeMatch(%v, %q) = %v, want %v", c.granted, c.required, got, c.want)
		}
	}
}

func TestScopeMatch_EmptyGrantsDeny(t *testing.T) {
	if ScopeMatch(nil, "posts:read") || ScopeMatch([]Permission{}, "posts:read") {
		t.Error("empty grants must deny")
	}
}

func TestScopeMatch_InvalidRequiredDenies(t *testing.T) {
	for _, req := range []Permission{"no-colon", ":verb", "res:", ""} {
		if ScopeMatch([]Permission{"*:*"}, req) {
			t.Errorf("ScopeMatch(*:*, %q) = true; malformed required must deny", req)
		}
	}
}

func TestScopeMatch_DoesNotExpandWildcards(t *testing.T) {
	granted := []Permission{"teams:*"}
	for _, req := range []Permission{"teams:read", "teams:write", "teams:delete"} {
		if !ScopeMatch(granted, req) {
			t.Errorf("ScopeMatch(teams:*, %q) = false", req)
		}
	}
	if ScopeMatch(granted, "posts:read") {
		t.Error("ScopeMatch(teams:*, posts:read) = true")
	}
}

func TestValidScope(t *testing.T) {
	for _, s := range []string{"posts:read", "posts:*", "*:read", "*:*", "resource-name:verb-name", "abc123:x-y_z"} {
		if !ValidScope(s) {
			t.Errorf("ValidScope(%q) = false, want true", s)
		}
	}
	for _, s := range []string{"", "posts", ":verb", "res:", "a:b:c", "POSTS:read", "posts:read extra", "posts.read:write"} {
		if ValidScope(s) {
			t.Errorf("ValidScope(%q) = true, want false", s)
		}
	}
}

func TestGetRoles_RoundTrips(t *testing.T) {
	if got := GetRoles(WithRoles(context.Background(), []string{"editor", "admin"})); !reflect.DeepEqual(got, []string{"editor", "admin"}) {
		t.Fatalf("GetRoles = %v, want [editor admin]", got)
	}
}

func TestGetRoles_NilCtx(t *testing.T) {
	if got := GetRoles(nil); got != nil {
		t.Fatalf("GetRoles(nil) = %v, want nil", got)
	}
}

func TestGetRoles_NoRoles(t *testing.T) {
	if got := GetRoles(context.Background()); got != nil {
		t.Fatalf("GetRoles(empty) = %v, want nil", got)
	}
}

func TestCanResourceExactSkipsWildcard(t *testing.T) {
	policy := NewRolePolicy()
	if err := policy.Grant("root", Wildcard); err != nil {
		t.Fatal(err)
	}
	if err := policy.Grant("payer", "invoices:pay"); err != nil {
		t.Fatal(err)
	}
	ref := Ref{Type: "invoices", ID: "i1"}
	root := WithRoles(WithPolicy(context.Background(), policy), []string{"root"})
	payer := WithRoles(WithPolicy(context.Background(), policy), []string{"payer"})
	if !CanResource(root, "invoices:pay", ref) || CanResourceExact(root, "invoices:pay", ref) || !CanResourceExact(payer, "invoices:pay", ref) {
		t.Fatal("wildcard vs exact grant check failed")
	}
	allow := WithDecider(root, func(context.Context, []string, Permission, Ref) Decision { return DecisionAllow })
	deny := WithDecider(payer, func(context.Context, []string, Permission, Ref) Decision { return DecisionDeny })
	if !CanResourceExact(allow, "invoices:pay", ref) || CanResourceExact(deny, "invoices:pay", ref) {
		t.Fatal("decider override check failed")
	}
	var nilCtx context.Context
	if CanResourceExact(nilCtx, "invoices:pay", ref) {
		t.Error("CanResourceExact: a nil context passed")
	}
}

func TestCan_NoPolicyDenies(t *testing.T) {
	if Can(context.Background(), "posts:read") {
		t.Fatal("Can returned true with no policy in context")
	}
}

func TestMiddleware_InstallsPolicyAndRoles(t *testing.T) {
	policy := NewRolePolicy()
	policy.Grant("editor", "posts:write")
	var sawWrite, sawDelete bool
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		sawWrite = Can(r.Context(), "posts:write")
		sawDelete = Can(r.Context(), "posts:delete")
	})
	Middleware(policy, func(context.Context) []string { return []string{"editor"} })(next).ServeHTTP(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/posts", nil),
	)
	if !sawWrite || sawDelete {
		t.Errorf("sawWrite=%v sawDelete=%v, want true/false", sawWrite, sawDelete)
	}
}

func TestDefaultResolverCachesFor30Seconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		loads := 0
		r := NewCachedResolver(func(context.Context) []string { loads++; return []string{"member"} })
		r.Resolve(secResolverCtx("u1"))
		time.Sleep(30*time.Second - time.Nanosecond)
		if r.Resolve(secResolverCtx("u1")); loads != 1 {
			t.Errorf("roles loaded %d times within 30s, want once", loads)
		}
		time.Sleep(time.Nanosecond)
		if r.Resolve(secResolverCtx("u1")); loads != 2 {
			t.Errorf("roles loaded %d times after 30s, want twice", loads)
		}
	})
}

func TestDefaultResolverHolds100000Keys(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewCachedResolver(func(context.Context) []string { return nil })
		for i := range 100_000 {
			r.Resolve(secResolverCtx("u" + strconv.Itoa(i)))
		}
		if n := len(r.entries); n != 100_000 {
			t.Errorf("%d keys cached after 100,000 users", n)
		}
		r.Resolve(secResolverCtx("one-more"))
		if n := len(r.entries); n > 100_000 {
			t.Errorf("%d keys cached, want at most 100,000", n)
		}
	})
}

func TestCanObservesBothVerdicts(t *testing.T) {
	seen := collectEvaluations(t)
	policy := NewRolePolicy()
	policy.Grant("editor", "posts:write")
	ctx := WithRoles(WithPolicy(context.Background(), policy), []string{"editor"})
	if !Can(ctx, "posts:write") || Can(ctx, "posts:delete") {
		t.Fatal("unexpected Can verdict")
	}
	got := map[Permission]bool{}
	for _, e := range *seen {
		got[e.Permission] = e.Granted
		if e.Path != "can" {
			t.Errorf("%s: path = %q, want can", e.Permission, e.Path)
		}
	}
	if len(got) != 2 || !got["posts:write"] || got["posts:delete"] {
		t.Errorf("evaluations = %+v", *seen)
	}
}

func TestCanObservesTheUnwiredRequest(t *testing.T) {
	seen := collectEvaluations(t)
	if Can(context.Background(), "posts:read") {
		t.Fatal("an unwired context granted a permission")
	}
	if len(*seen) != 1 || (*seen)[0].Granted {
		t.Errorf("evaluations = %+v", *seen)
	}
}

func TestRequirePermissionObservesItsCheck(t *testing.T) {
	seen := collectEvaluations(t)
	policy := NewRolePolicy()
	policy.Grant("admin", "users:delete")
	handler := RequirePermission("users:delete")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, tc := range []struct {
		role string
		code int
	}{{"admin", http.StatusNoContent}, {"viewer", http.StatusForbidden}} {
		req := httptest.NewRequest(http.MethodDelete, "/users/1", nil)
		req = req.WithContext(WithRoles(WithPolicy(req.Context(), policy), []string{tc.role}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.code {
			t.Fatalf("%s got %d, want %d", tc.role, rec.Code, tc.code)
		}
	}
	if len(*seen) != 2 || !(*seen)[0].Granted || (*seen)[1].Granted {
		t.Fatalf("evaluations = %+v", *seen)
	}
	for _, e := range *seen {
		if e.Path != "require-permission" || e.Permission != "users:delete" {
			t.Errorf("unexpected evaluation: %+v", e)
		}
	}
}

func TestClearedObserverIsNotCalled(t *testing.T) {
	called := false
	SetObserver(func(Evaluation) { called = true })
	SetObserver(nil)
	Can(context.Background(), "posts:read")
	if called {
		t.Error("observer fired after being cleared")
	}
}

func TestCanIsConcurrencySafeWithAnObserver(t *testing.T) {
	var mu sync.Mutex
	count := 0
	SetObserver(func(Evaluation) { mu.Lock(); count++; mu.Unlock() })
	t.Cleanup(func() { SetObserver(nil) })
	policy := NewRolePolicy()
	policy.Grant("editor", "posts:write")
	ctx := WithRoles(WithPolicy(context.Background(), policy), []string{"editor"})
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() { Can(ctx, "posts:write") })
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	if count != 32 {
		t.Errorf("observed %d evaluations, want 32", count)
	}
}

func TestPanickingObserverKeepsVerdict(t *testing.T) {
	SetObserver(func(Evaluation) { panic("observer boom") })
	defer SetObserver(nil)
	policy := NewRolePolicy()
	policy.Grant("editor", "posts:read")
	ctx := WithRoles(WithPolicy(context.Background(), policy), []string{"editor"})
	if !Can(ctx, "posts:read") || Can(ctx, "posts:delete") {
		t.Fatal("verdict changed after panicking observer")
	}
}

func TestHeldScopesOnlyNarrow(t *testing.T) {
	ctx := context.Background()
	if !ScopeAllows(ctx, "invoices:read") {
		t.Fatal("unscoped ctx refused")
	}
	scoped := WithHeldScopes(ctx, []string{"customers:*"})
	if !ScopeAllows(scoped, "customers:read") || ScopeAllows(scoped, "invoices:read") {
		t.Fatal("scoped ctx mismatch")
	}
	empty := WithHeldScopes(ctx, nil)
	if _, ok := HeldScopes(empty); !ok || ScopeAllows(empty, "customers:read") {
		t.Fatal("empty scope list failed closed check")
	}
}

func TestCanFamilyHonorsTokenScopes(t *testing.T) {
	allow := func(context.Context, []string, Permission, Ref) Decision { return DecisionAllow }
	ref := Ref{Type: "orders", ID: "1"}
	for _, tc := range []struct {
		name   string
		scopes []string
		d      Decider
		want   bool
	}{
		{"session", nil, nil, true},
		{"narrow token", []string{"orders:update"}, nil, false},
		{"empty token", []string{}, nil, false},
		{"granting token", []string{"orders:approve"}, nil, true},
		{"verb wildcard", []string{"orders:*"}, nil, true},
		{"decider allow", []string{"orders:update"}, allow, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := approverCtx(t, tc.scopes, tc.d)
			if tc.d == nil && Can(ctx, "orders:approve") != tc.want {
				t.Errorf("Can != %v", tc.want)
			}
			if CanResource(ctx, "orders:approve", ref) != tc.want || CanResourceExact(ctx, "orders:approve", ref) != tc.want {
				t.Errorf("CanResource/Exact != %v", tc.want)
			}
		})
	}
}

func TestResolverReclaimsExpiredEntries(t *testing.T) {
	resolver := NewCachedResolver(func(context.Context) []string { return []string{"member"} }, WithTTL(time.Millisecond))
	for i := range 1000 {
		_ = resolver.Resolve(secResolverCtx(fmt.Sprintf("u-%04d", i)))
	}
	time.Sleep(10 * time.Millisecond)
	_ = resolver.Resolve(secResolverCtx("fresh-user"))
	resolver.mu.Lock()
	retained := len(resolver.entries)
	resolver.mu.Unlock()
	if retained > 2 {
		t.Fatalf("SECURITY: [resolver-cache] %d expired entries retained past TTL", retained)
	}
}

func TestResolverShedsPastEntryCap(t *testing.T) {
	resolver := NewCachedResolver(func(context.Context) []string { return nil })
	resolver.mu.Lock()
	for i := range maxResolverEntries + 500 {
		resolver.entries[resolverKey{user: fmt.Sprintf("u-%06d", i)}] = &cachedRoleEntry{
			roles: []string{"member"}, expiresAt: time.Now().Add(time.Hour),
		}
	}
	resolver.mu.Unlock()
	resolver.sweep()
	resolver.mu.Lock()
	retained := len(resolver.entries)
	resolver.mu.Unlock()
	if lowWater := maxResolverEntries * 9 / 10; retained > lowWater {
		t.Fatalf("SECURITY: [resolver-cache] %d live entries retained past %d cap", retained, maxResolverEntries)
	}
}

func TestResolverSkipsCacheOnCanceledCtx(t *testing.T) {
	resolver := NewCachedResolver(func(ctx context.Context) []string {
		if ctx.Err() != nil {
			return nil
		}
		return []string{"admin"}
	}, WithTTL(time.Minute))
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if roles := resolver.Resolve(handler.SetUser(canceled, secResolverUser("u-1"))); roles != nil {
		t.Fatalf("canceled resolve returned %v, want nil", roles)
	}
	if got := resolver.Resolve(secResolverCtx("u-1")); len(got) == 0 || got[0] != "admin" {
		t.Fatalf("SECURITY: [resolver-cache] canceled nil poisoned cache: %v", got)
	}
}

func TestEnsureSchema_TransientDialectProbeFailsClosed(t *testing.T) {
	sqltest.AssertTransientDialectProbeFailsClosed(t, func(ctx context.Context, db *sql.DB) error {
		return NewGrantStore(db, NewRolePolicy()).EnsureSchema(ctx)
	})
	t.Run("cancelled context stops probe", func(t *testing.T) {
		db, _, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := NewGrantStore(db, NewRolePolicy()).EnsureSchema(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("EnsureSchema(canceled) = %v, want context.Canceled", err)
		}
	})
}

func TestGrantStoreCaseKeptTableRefusedPG(t *testing.T) {
	for _, older := range []string{"Grants", "Grants_revoked"} {
		t.Run(older, func(t *testing.T) {
			db := pgtest.DB(t)
			if _, err := db.Exec(`CREATE TABLE "` + older + `" (role TEXT, permission TEXT)`); err != nil {
				t.Fatalf("create older table: %v", err)
			}
			err := NewGrantStore(db, NewRolePolicy(), WithGrantTable("Grants")).EnsureSchema(context.Background())
			want := `ALTER TABLE "` + older + `" RENAME TO "` + strings.ToLower(older) + `"`
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("EnsureSchema over %q: err = %v, want %s", older, err, want)
			}
		})
	}
}

func TestSweepAccessMiddlewareRolesFollowRecheck(t *testing.T) {
	current := []string{"editor"}
	var held context.Context
	h := Middleware(NewRolePolicy(), func(context.Context) []string { return current })(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		held = r.Context()
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	current = nil
	refreshed, ok := handler.RecheckPrincipal(held)
	if !ok || len(GetRoles(refreshed)) != 0 {
		t.Fatalf("recheck ok=%v roles=%v", ok, GetRoles(refreshed))
	}
}

func TestSweepAccessInvalidAuthTenantDeniesBeforeLookup(t *testing.T) {
	resolver := NewCachedResolver(func(context.Context) []string {
		t.Fatal("invalid tenant reached the role loader")
		return nil
	})
	for _, ctx := range []context.Context{context.Background(), handler.SetUser(context.Background(), secResolverUser("alice"))} {
		if roles := resolver.Resolve(handler.SetTenant(ctx, new(int))); len(roles) != 0 {
			t.Fatalf("invalid tenant got roles %v", roles)
		}
	}
}
