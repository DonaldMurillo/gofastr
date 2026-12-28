package access

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	"github.com/DonaldMurillo/gofastr/sqlite/stdlib"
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

func openAccessDB(t *testing.T) *sql.DB {
	t.Helper()
	return sqltest.OpenMemory(t)
}

func seedStore(t *testing.T, db *sql.DB, role string, perms ...Permission) (*GrantStore, *RolePolicy) {
	t.Helper()
	ctx := context.Background()
	policy := NewRolePolicy()
	if err := policy.Grant(role, perms...); err != nil {
		t.Fatalf("policy.Grant: %v", err)
	}
	store := NewGrantStore(db, policy)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	if err := store.LoadInto(ctx, policy); err != nil {
		t.Fatalf("LoadInto: %v", err)
	}
	return store, policy
}

func hasPerm(perms []Permission, want string) bool {
	for _, p := range perms {
		if string(p) == want {
			return true
		}
	}
	return false
}

func pollAccessUntil(timeout time.Duration, fn func() bool) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func storeRoleDirtyCleared(a *grantFanout) bool {
	a.dirtyMu.Lock()
	defer a.dirtyMu.Unlock()
	return len(a.dirty) == 0
}

type gateState struct {
	mu       sync.Mutex
	armed    bool
	parked   bool
	parkedAt int
	entered  chan struct{}
	release  chan struct{}
	seen     []string
}

func newGateState() *gateState {
	return &gateState{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *gateState) onExec(q string) {
	g.mu.Lock()
	g.seen = append(g.seen, q)
	armed := g.armed
	g.mu.Unlock()
	if !armed || !strings.Contains(q, "DELETE FROM") || !strings.Contains(q, "_revoked") {
		return
	}
	g.mu.Lock()
	first := !g.parked
	if first {
		g.parkedAt = len(g.seen)
	}
	g.parked = true
	g.mu.Unlock()
	if first {
		close(g.entered)
	}
	<-g.release
}

func (g *gateState) sawGrantRowDelete() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.parked {
		return false
	}
	for _, q := range g.seen[g.parkedAt:] {
		if strings.Contains(q, "DELETE FROM") && !strings.Contains(q, "_revoked") {
			return true
		}
	}
	return false
}

func (g *gateState) arm()    { g.mu.Lock(); g.armed = true; g.mu.Unlock() }
func (g *gateState) disarm() { g.mu.Lock(); g.armed = false; g.mu.Unlock() }
func (g *gateState) queries() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.seen...)
}

type gateConn struct{ driver.Conn }

func (c *gateConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if h := gateForConns; h != nil {
		h.onExec(query)
	}
	if ex, ok := c.Conn.(driver.ExecerContext); ok {
		return ex.ExecContext(ctx, query, args)
	}
	st, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	vals := make([]driver.Value, len(args))
	for i, nv := range args {
		vals[i] = nv.Value
	}
	return st.Exec(vals)
}

type gatedDriver struct{ inner driver.Driver }

func (d gatedDriver) Open(dsn string) (driver.Conn, error) {
	c, err := d.inner.Open(dsn)
	if err != nil {
		return nil, err
	}
	return &gateConn{Conn: c}, nil
}

var (
	gateForConns    *gateState
	registerGatedDB sync.Once
)

func openGatedDB(t *testing.T) (*sql.DB, *gateState) {
	t.Helper()
	gate := newGateState()
	gateForConns = gate
	registerGatedDB.Do(func() { sql.Register("access-gated-sqlite", gatedDriver{inner: &stdlib.SQLiteDriver{}}) })
	dsn := "file:" + filepath.Join(t.TempDir(), "grants.db") + "?_pragma=busy_timeout(5000)"
	db, err := sql.Open("access-gated-sqlite", dsn)
	if err != nil {
		t.Fatalf("open gated db: %v", err)
	}
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = db.Close() })
	return db, gate
}

func attachInProcessFanout(t *testing.T, f fanout.Fanout, stores ...*GrantStore) {
	t.Helper()
	for _, s := range stores {
		stop, err := s.SetFanout(f)
		if err != nil {
			t.Fatalf("SetFanout: %v", err)
		}
		t.Cleanup(stop)
	}
}

func TestGrantRevokeCrossReplicaConverge(t *testing.T) {
	db, gate := openGatedDB(t)
	ctx := context.Background()
	storeA, policyA := seedStore(t, db, "editor", Permission("posts:read"))
	storeB, policyB := seedStore(t, db, "editor", Permission("posts:read"))
	attachInProcessFanout(t, fanout.NewInProcess(), storeA, storeB)

	gate.arm()
	grantErr, revokeErr := make(chan error, 1), make(chan error, 1)
	go func() { grantErr <- storeA.Grant(ctx, "editor", Permission("posts:read")) }()
	select {
	case <-gate.entered:
	case <-time.After(10 * time.Second):
		gate.disarm()
		t.Fatalf("gate never observed tombstone DELETE; seen: %v", gate.queries())
	}
	go func() { revokeErr <- storeB.Revoke(ctx, "editor", Permission("posts:read")) }()
	if !pollAccessUntil(10*time.Second, gate.sawGrantRowDelete) {
		close(gate.release)
		t.Fatalf("never saw Revoke's grant-row DELETE; seen: %v", gate.queries())
	}
	close(gate.release)
	if err := <-grantErr; err != nil {
		t.Fatalf("Grant on A: %v", err)
	}
	if err := <-revokeErr; err != nil {
		t.Fatalf("Revoke on B: %v", err)
	}
	gate.disarm()

	if err := storeA.reloadAll(ctx); err != nil {
		t.Fatalf("reloadAll A: %v", err)
	}
	if err := storeB.reloadAll(ctx); err != nil {
		t.Fatalf("reloadAll B: %v", err)
	}
	canA := policyA.Can(WithRoles(WithPolicy(ctx, policyA), []string{"editor"}), Permission("posts:read"))
	canB := policyB.Can(WithRoles(WithPolicy(ctx, policyB), []string{"editor"}), Permission("posts:read"))
	if canA != canB {
		t.Fatalf("SECURITY: [access-fanout] cross-replica split-brain: A=%v B=%v", canA, canB)
	}
}

func TestHandleRemoteIgnoresMalformedSignals(t *testing.T) {
	db := openAccessDB(t)
	store, _ := seedStore(t, db, "editor", Permission("posts:read"))
	attachInProcessFanout(t, fanout.NewInProcess(), store)
	attachment := store.attachment
	for i, raw := range [][]byte{nil, []byte(""), []byte("not json at all"), []byte(`{"node":"broken`)} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("SECURITY: [access] handleRemote panicked on payload #%d: %v", i, r)
				}
			}()
			attachment.handleRemote(raw)
		}()
	}
	attachment.handleRemote(fanout.Wrap("foreign-node", []byte("garbage-body")))
	if !storeRoleDirtyCleared(attachment) {
		t.Errorf("malformed signals marked roles dirty")
	}
	attachment.handleRemote(fanout.Wrap("foreign-node", []byte(`{"role":"editor"}`)))
	if !pollAccessUntil(2*time.Second, func() bool { return storeRoleDirtyCleared(attachment) }) {
		t.Fatal("worker never drained the well-formed signal")
	}
}

func TestEmptyRoleSignalConvergesDrift(t *testing.T) {
	db := openAccessDB(t)
	store, policy := seedStore(t, db, "editor", Permission("posts:read"))
	attachInProcessFanout(t, fanout.NewInProcess(), store)
	if err := policy.Grant("editor", Permission("drift:only")); err != nil {
		t.Fatalf("drift grant: %v", err)
	}
	store.attachment.handleRemote(fanout.Wrap("foreign-node", []byte(`{"role":""}`)))
	if !pollAccessUntil(3*time.Second, func() bool { return len(policy.PermissionsOf("editor")) == 1 }) {
		t.Errorf("SECURITY: [access] empty-role signal did not converge drift: %v", policy.PermissionsOf("editor"))
	}
}

func TestSetFanoutStopThenLateActivityQuiet(t *testing.T) {
	db := openAccessDB(t)
	store, policy := seedStore(t, db, "editor", Permission("posts:read"))
	stop, err := store.SetFanout(fanout.NewInProcess())
	if err != nil {
		t.Fatalf("SetFanout: %v", err)
	}
	attachment := store.attachment
	stop()
	stop()
	before := policy.PermissionsOf("editor")
	quiet := func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("SECURITY: [access] post-stop activity panicked: %v", r)
			}
		}()
		store.publish("editor")
		attachment.handleRemote(fanout.Wrap("f", []byte(`{"role":"x"}`)))
		attachment.handleRemote(fanout.Wrap("f", []byte(`{"role":""}`)))
	}
	quiet()
	quiet()
	if got := policy.PermissionsOf("editor"); len(got) != len(before) {
		t.Errorf("policy mutated after stop: %v -> %v", before, got)
	}
}

func TestRefreshCoalescingLosesNoRoles(t *testing.T) {
	db := openAccessDB(t)
	ctx := context.Background()
	storeA, _ := seedStore(t, db, "r0", Permission("seed:0"))
	storeB, policyB := seedStore(t, db, "r0", Permission("seed:0"))
	attachInProcessFanout(t, fanout.NewInProcess(), storeA, storeB)
	roles := []string{"r1", "r2", "r3", "r4", "r5"}
	for _, r := range roles {
		if err := storeA.Grant(ctx, r, Permission("p")); err != nil {
			t.Fatalf("Grant %s: %v", r, err)
		}
	}
	ok := pollAccessUntil(3*time.Second, func() bool {
		for _, r := range roles {
			if len(policyB.PermissionsOf(r)) == 0 {
				return false
			}
		}
		return true
	})
	if !ok {
		t.Errorf("SECURITY: [access] coalesced invalidations lost roles: %v", policyB.Snapshot())
	}
}

func TestRevokePropagatesToPeer(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	storeA, policyA := seedStore(t, db, "editor", Permission("posts:read"))
	storeB, policyB := seedStore(t, db, "editor", Permission("posts:read"))
	if !hasPerm(policyA.PermissionsOf("editor"), "posts:read") || !hasPerm(policyB.PermissionsOf("editor"), "posts:read") {
		t.Fatal("seed grant missing before revoke")
	}
	if err := storeA.Revoke(ctx, "editor", Permission("posts:read")); err != nil {
		t.Fatalf("Revoke on A: %v", err)
	}
	if err := storeB.reloadRole(ctx, "editor"); err != nil {
		t.Fatalf("B reloadRole: %v", err)
	}
	if hasPerm(policyB.PermissionsOf("editor"), "posts:read") {
		t.Fatalf("B resurrected revoked grant: %v", policyB.PermissionsOf("editor"))
	}
}

func TestRevokeSurvivesPeerBoot(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	storeA, _ := seedStore(t, db, "editor", Permission("posts:read"))
	if err := storeA.Revoke(ctx, "editor", Permission("posts:read")); err != nil {
		t.Fatalf("Revoke on A: %v", err)
	}
	if _, policyC := seedStore(t, db, "editor", Permission("posts:read")); hasPerm(policyC.PermissionsOf("editor"), "posts:read") {
		t.Fatalf("fresh boot resurrected revoked grant: %v", policyC.PermissionsOf("editor"))
	}
}

func TestRegrantLiftsTombstone(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	storeA, _ := seedStore(t, db, "editor", Permission("posts:read"))
	if err := storeA.Revoke(ctx, "editor", Permission("posts:read")); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, policyB := seedStore(t, db, "editor", Permission("posts:read")); hasPerm(policyB.PermissionsOf("editor"), "posts:read") {
		t.Fatal("B should deny after revoke")
	}
	if err := storeA.Grant(ctx, "editor", Permission("posts:read")); err != nil {
		t.Fatalf("regrant: %v", err)
	}
	if _, policyD := seedStore(t, db, "editor", Permission("posts:read")); !hasPerm(policyD.PermissionsOf("editor"), "posts:read") {
		t.Fatalf("regrant did not lift tombstone: %v", policyD.PermissionsOf("editor"))
	}
}

func TestTombstoneWinsOverGrantRow(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	store, policy := seedStore(t, db, "editor", Permission("posts:read"))
	if _, err := db.Exec(`INSERT INTO access_grants (role, permission) VALUES ('editor', 'posts:read')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO access_grants_revoked (role, permission) VALUES ('editor', 'posts:read')`); err != nil {
		t.Fatal(err)
	}
	if err := store.reloadRole(ctx, "editor"); err != nil {
		t.Fatal(err)
	}
	if hasPerm(policy.PermissionsOf("editor"), "posts:read") {
		t.Fatalf("tombstone did not win over grant row: %v", policy.PermissionsOf("editor"))
	}
}

func TestGrantRevokeReloadConcurrentRace(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	store, policy := seedStore(t, db, "editor", Permission("posts:read"), Permission("posts:write"))
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			_ = store.Grant(ctx, "editor", Permission("posts:read"))
			_ = store.Revoke(ctx, "editor", Permission("posts:write"))
			_ = store.reloadRole(ctx, "editor")
		})
	}
	wg.Wait()
	if err := store.Revoke(ctx, "editor", Permission("posts:write")); err != nil {
		t.Fatalf("final Revoke: %v", err)
	}
	if err := store.reloadRole(ctx, "editor"); err != nil {
		t.Fatalf("final reloadRole: %v", err)
	}
	if hasPerm(policy.PermissionsOf("editor"), "posts:write") {
		t.Fatalf("posts:write present after final revoke: %v", policy.PermissionsOf("editor"))
	}
}

func TestRevokeSurvivesReload(t *testing.T) {
	ctx := context.Background()
	store, policy := seedStore(t, openAccessDB(t), "admin", Permission("users:delete"), Permission("users:read"))
	if err := store.Revoke(ctx, "admin", Permission("users:delete")); err != nil {
		t.Fatal(err)
	}
	if err := store.reloadRole(ctx, "admin"); err != nil {
		t.Fatal(err)
	}
	if hasPerm(policy.PermissionsOf("admin"), "users:delete") || !hasPerm(policy.PermissionsOf("admin"), "users:read") {
		t.Fatalf("unexpected perms after reload: %v", policy.PermissionsOf("admin"))
	}
	if err := store.Grant(ctx, "admin", Permission("users:delete")); err != nil {
		t.Fatal(err)
	}
	if err := store.reloadRole(ctx, "admin"); err != nil {
		t.Fatal(err)
	}
	if !hasPerm(policy.PermissionsOf("admin"), "users:delete") {
		t.Fatalf("regranted permission lost after reload: %v", policy.PermissionsOf("admin"))
	}
}

func atomicStore(t *testing.T) (*sql.DB, *GrantStore, *RolePolicy) {
	t.Helper()
	ctx := context.Background()
	db := openAccessDB(t)
	policy := NewRolePolicy()
	store := NewGrantStore(db, policy)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.LoadInto(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := store.Grant(ctx, "admin", Permission("users:delete")); err != nil {
		t.Fatal(err)
	}
	return db, store, policy
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE role = 'admin' AND permission = 'users:delete'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRevokeFailedTombstoneKeepsGrant(t *testing.T) {
	db, store, policy := atomicStore(t)
	if _, err := db.Exec(`CREATE TRIGGER no_stone BEFORE INSERT ON access_grants_revoked BEGIN SELECT RAISE(ABORT, 'tombstone write refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.Revoke(context.Background(), "admin", Permission("users:delete")); err == nil {
		t.Fatal("Revoke succeeded with tombstone write refused")
	}
	if n := countRows(t, db, "access_grants"); n != 1 || !hasPerm(policy.PermissionsOf("admin"), "users:delete") {
		t.Errorf("failed revoke altered state: rows=%d perms=%v", n, policy.PermissionsOf("admin"))
	}
}

func TestGrantFailedLiftKeepsNoRow(t *testing.T) {
	db, store, policy := atomicStore(t)
	ctx := context.Background()
	if err := store.Revoke(ctx, "admin", Permission("users:delete")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER no_lift BEFORE DELETE ON access_grants_revoked BEGIN SELECT RAISE(ABORT, 'tombstone delete refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := store.Grant(ctx, "admin", Permission("users:delete")); err == nil {
		t.Fatal("Grant succeeded with tombstone delete refused")
	}
	if n := countRows(t, db, "access_grants"); n != 0 || hasPerm(policy.PermissionsOf("admin"), "users:delete") {
		t.Errorf("failed grant altered state: rows=%d perms=%v", n, policy.PermissionsOf("admin"))
	}
}

func TestGrantRefreshRetriesAfterOutage(t *testing.T) {
	db := openAccessDB(t)
	ctx := context.Background()
	policy := NewRolePolicy()
	s := NewGrantStore(db, policy)
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	attachInProcessFanout(t, fanout.NewInProcess(), s)
	attachment := s.attachment
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	can := func(role string) bool {
		return Can(WithRoles(WithPolicy(ctx, policy), []string{role}), Permission("posts:read"))
	}
	exec(`INSERT INTO access_grants (role, permission) VALUES ('editor', 'posts:read')`)
	attachment.markDirty("editor")
	if !pollAccessUntil(reloadTimeout+3*time.Second, func() bool { return can("editor") }) {
		t.Fatal("editor grant never loaded")
	}
	exec(`ALTER TABLE access_grants RENAME TO access_grants_away`)
	attachment.dirtyMu.Lock()
	attachment.dirty["editor"] = true
	attachment.dirtyMu.Unlock()
	attachment.markDirty("viewer")
	time.Sleep(200 * time.Millisecond)
	exec(`DELETE FROM access_grants_away WHERE role = 'editor'`)
	exec(`INSERT INTO access_grants_away (role, permission) VALUES ('viewer', 'posts:read')`)
	exec(`ALTER TABLE access_grants_away RENAME TO access_grants`)
	if !pollAccessUntil(reloadTimeout+3*time.Second, func() bool { return can("viewer") && !can("editor") }) {
		t.Fatalf("outage retry did not converge: viewer=%v editor=%v", can("viewer"), can("editor"))
	}
}

func TestRevokeWildcardUngantsExpansion(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	policy := NewRolePolicy()
	policy.Register("teams:read", "teams:write", "teams:invite")
	store := NewGrantStore(db, policy)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.LoadInto(ctx, policy); err != nil {
		t.Fatal(err)
	}
	if err := store.Grant(ctx, "editor", "teams:*"); err != nil || len(policy.PermissionsOf("editor")) != 3 {
		t.Fatalf("Grant(teams:*): err=%v perms=%v", err, policy.PermissionsOf("editor"))
	}
	if err := store.Revoke(ctx, "editor", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if len(policy.PermissionsOf("editor")) != 0 {
		t.Fatalf("SECURITY: [rbac-revoke] survived in memory: %v", policy.PermissionsOf("editor"))
	}
	if err := store.reloadRole(ctx, "editor"); err != nil || len(policy.PermissionsOf("editor")) != 0 {
		t.Fatalf("SECURITY: [rbac-revoke] survived reload: err=%v perms=%v", err, policy.PermissionsOf("editor"))
	}

	mem := NewRolePolicy()
	mem.Register("teams:read", "teams:write", "teams:invite")
	if err := mem.Grant("editor", "teams:*"); err != nil || len(mem.PermissionsOf("editor")) != 3 {
		t.Fatalf("mem Grant: err=%v perms=%v", err, mem.PermissionsOf("editor"))
	}
	mem.Revoke("editor", "teams:*")
	if len(mem.PermissionsOf("editor")) != 0 {
		t.Fatalf("SECURITY: [rbac-revoke] mem left %v", mem.PermissionsOf("editor"))
	}

	lit := NewRolePolicy()
	if err := lit.Grant("editor", "teams:*"); err != nil {
		t.Fatal(err)
	}
	lit.Register("teams:read", "teams:write", "teams:invite")
	lit.Revoke("editor", "teams:*")
	if got := lit.PermissionsOf("editor"); len(got) != 0 {
		t.Fatalf("SECURITY: [rbac-revoke] literal wildcard survived: %v", got)
	}
}

func TestReloadKeepsWildcardRevoke(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	p0 := NewRolePolicy()
	p0.Register("posts:read")
	s0 := NewGrantStore(db, p0)
	if err := s0.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s0.LoadInto(ctx, p0); err != nil {
		t.Fatal(err)
	}
	if err := s0.Grant(ctx, "analyst", "reports:*"); err != nil {
		t.Fatal(err)
	}
	boot := func() (*GrantStore, *RolePolicy) {
		p := NewRolePolicy()
		p.Register("posts:read", "reports:read", "reports:delete")
		s := NewGrantStore(db, p)
		if err := s.LoadInto(ctx, p); err != nil {
			t.Fatal(err)
		}
		return s, p
	}
	sa, pa := boot()
	sb, pb := boot()
	if err := sa.Revoke(ctx, "analyst", "reports:delete"); err != nil {
		t.Fatal(err)
	}
	for _, st := range []struct {
		name   string
		reload func() error
		policy *RolePolicy
	}{
		{"peer reloadRole", func() error { return sb.reloadRole(ctx, "analyst") }, pb},
		{"origin reloadRole", func() error { return sa.reloadRole(ctx, "analyst") }, pa},
		{"peer reloadAll", func() error { return sb.reloadAll(ctx) }, pb},
	} {
		if err := st.reload(); err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if held := st.policy.PermissionsOf("analyst"); permIn(held, "reports:delete") || !permIn(held, "reports:read") {
			t.Fatalf("%s: held = %v", st.name, held)
		}
	}
}

func TestLoadIntoExpandsWildcardTombstone(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	p0 := NewRolePolicy()
	p0.Register("posts:read")
	s0 := NewGrantStore(db, p0)
	if err := s0.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s0.LoadInto(ctx, p0); err != nil {
		t.Fatal(err)
	}
	if err := s0.Grant(ctx, "analyst", "reports:read", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if err := s0.Revoke(ctx, "analyst", "reports:*"); err != nil {
		t.Fatal(err)
	}
	p := NewRolePolicy()
	p.Register("posts:read", "reports:read", "reports:delete")
	if err := p.Grant("analyst", "reports:read", "reports:delete"); err != nil {
		t.Fatal(err)
	}
	s := NewGrantStore(db, p)
	if err := s.LoadInto(ctx, p); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		held := p.PermissionsOf("analyst")
		if permIn(held, "reports:read") || permIn(held, "reports:delete") || !permIn(held, "posts:read") {
			t.Errorf("%s: analyst holds %v", when, held)
		}
	}
	check("after boot")
	if err := s.reloadAll(ctx); err != nil {
		t.Fatal(err)
	}
	check("after reloadAll")
}

func teamsBoot(t *testing.T, db *sql.DB) (*GrantStore, *RolePolicy) {
	t.Helper()
	ctx := context.Background()
	p := NewRolePolicy()
	p.Register("teams:read", "teams:write")
	s := NewGrantStore(db, p)
	if err := s.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.LoadInto(ctx, p); err != nil {
		t.Fatal(err)
	}
	return s, p
}

func TestRegrantWildcardLiftsItsTombstone(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	sa, pa := teamsBoot(t, db)
	sb, pb := teamsBoot(t, db)
	if err := sa.Grant(ctx, "lead", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if err := sa.Revoke(ctx, "lead", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if err := sa.Grant(ctx, "lead", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if err := sb.reloadRole(ctx, "lead"); err != nil {
		t.Fatal(err)
	}
	if err := sa.reloadAll(ctx); err != nil {
		t.Fatal(err)
	}
	_, pc := teamsBoot(t, db)
	for name, p := range map[string]*RolePolicy{"origin": pa, "peer": pb, "fresh boot": pc} {
		if got := p.PermissionsOf("lead"); !permIn(got, "teams:read") || !permIn(got, "teams:write") {
			t.Errorf("%s lacks re-granted perms: %v", name, got)
		}
	}
}

func TestNarrowGrantUnderWildcardRevoke(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	sa, pa := teamsBoot(t, db)
	sb, pb := teamsBoot(t, db)
	if err := sa.Grant(ctx, "lead", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if err := sa.Revoke(ctx, "lead", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if err := sa.CheckGrant(ctx, "lead", "teams:read"); !errors.Is(err, ErrRevokedByWildcard) {
		t.Fatalf("CheckGrant(teams:read) = %v", err)
	}
	if err := sa.CheckGrant(ctx, "lead", "teams:*"); err != nil {
		t.Fatalf("CheckGrant(teams:*) = %v", err)
	}
	if err := sa.Grant(ctx, "lead", "teams:read"); !errors.Is(err, ErrRevokedByWildcard) || permIn(pa.PermissionsOf("lead"), "teams:read") {
		t.Fatalf("narrow grant = %v perms=%v", err, pa.PermissionsOf("lead"))
	}
	var rows, stones int
	_ = db.QueryRow(`SELECT count(*) FROM access_grants WHERE role = 'lead'`).Scan(&rows)
	_ = db.QueryRow(`SELECT count(*) FROM access_grants_revoked WHERE role = 'lead' AND permission = 'teams:read'`).Scan(&stones)
	if rows != 0 || stones != 1 {
		t.Fatalf("rows=%d stones=%d, want 0/1", rows, stones)
	}
	if err := sa.Grant(ctx, "lead", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if err := sa.Revoke(ctx, "lead", "teams:write"); err != nil {
		t.Fatal(err)
	}
	if err := sb.reloadRole(ctx, "lead"); err != nil {
		t.Fatal(err)
	}
	_, pc := teamsBoot(t, db)
	for name, p := range map[string]*RolePolicy{"origin": pa, "peer": pb, "fresh boot": pc} {
		if got := p.PermissionsOf("lead"); !permIn(got, "teams:read") || permIn(got, "teams:write") {
			t.Errorf("%s holds %v, want teams:read alone", name, got)
		}
	}
}

func TestNarrowGrantUnderLiteralRevoke(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	p0 := NewRolePolicy()
	p0.Register("posts:read")
	s0 := NewGrantStore(db, p0)
	if err := s0.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s0.LoadInto(ctx, p0); err != nil {
		t.Fatal(err)
	}
	if err := s0.Revoke(ctx, "lead", "teams:*", Wildcard); err != nil {
		t.Fatal(err)
	}
	sa, pa := teamsBoot(t, db)
	if err := sa.Grant(ctx, "lead", "teams:write"); !errors.Is(err, ErrRevokedByWildcard) {
		t.Fatalf("grant under literal teams:* = %v", err)
	}
	if err := sa.Grant(ctx, "lead", "posts:read"); err != nil {
		t.Fatalf("grant under global wildcard revoke: %v", err)
	}
	_, pc := teamsBoot(t, db)
	for name, p := range map[string]*RolePolicy{"origin": pa, "fresh boot": pc} {
		if got := p.PermissionsOf("lead"); !permIn(got, "posts:read") || permIn(got, "teams:write") {
			t.Errorf("%s holds %v", name, got)
		}
	}
}

type attachmentTestFanout struct {
	receive func([]byte)
	stops   atomic.Int32
}

func (*attachmentTestFanout) Publish(context.Context, string, []byte) error { return nil }
func (f *attachmentTestFanout) Subscribe(_ string, receive func([]byte)) (func(), error) {
	f.receive = receive
	return func() { f.stops.Add(1) }, nil
}

func TestGrantStoreReplacesRunningFanout(t *testing.T) {
	s := NewGrantStore(nil, nil, WithReconcileInterval(time.Microsecond))
	first, second := &attachmentTestFanout{}, &attachmentTestFanout{}
	stopFirst, err := s.SetFanout(first)
	if err != nil {
		t.Fatal(err)
	}
	payload := fanout.Wrap("remote-node", []byte(`{"role":"reader"}`))
	delivering, finished := make(chan struct{}), make(chan struct{})
	var deliveries sync.WaitGroup
	deliveries.Go(func() {
		first.receive(payload)
		close(delivering)
		for {
			select {
			case <-finished:
				return
			default:
				first.receive(payload)
			}
		}
	})
	<-delivering
	stopSecond, err := s.SetFanout(second)
	close(finished)
	deliveries.Wait()
	if err != nil {
		stopFirst()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var stops sync.WaitGroup
		stops.Go(stopFirst)
		stops.Go(stopSecond)
		stops.Wait()
	})
	if first.stops.Load() != 1 {
		t.Fatalf("first attachment canceled %d times, want 1", first.stops.Load())
	}
	stopFirst()
	if second.stops.Load() != 0 || first.stops.Load() != 1 {
		t.Fatalf("stale stop counts: first=%d second=%d", first.stops.Load(), second.stops.Load())
	}
}

func TestSweepAccessRevokeLeavesBaselineAlone(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	a, policyA := seedStore(t, db, "editor", "posts:read")
	b, policyB := seedStore(t, db, "editor", "posts:read")
	if err := b.Revoke(ctx, "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM access_grants_revoked`); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*GrantStore{a, b} {
		if err := s.reloadRole(ctx, "editor"); err != nil {
			t.Fatal(err)
		}
	}
	if permIn(policyA.PermissionsOf("editor"), "posts:read") != permIn(policyB.PermissionsOf("editor"), "posts:read") {
		t.Fatal("replicas disagree from the same shared rows")
	}
}

func TestSweepAccessTransitionsSerialize(t *testing.T) {
	ctx := context.Background()
	store, policy := seedStore(t, openAccessDB(t), "editor", "posts:read")
	steps := map[string]func(){
		"reloadRole":     func() { _ = store.reloadRole(ctx, "editor") },
		"reloadRole all": func() { _ = store.reloadRole(ctx, "") },
		"Grant":          func() { _ = store.Grant(ctx, "editor", "posts:write") },
		"Revoke":         func() { _ = store.Revoke(ctx, "editor", "posts:write") },
		"LoadInto":       func() { _ = store.LoadInto(ctx, policy) },
	}
	for name, step := range steps {
		store.transitionMu.Lock()
		done := make(chan struct{})
		go func() { step(); close(done) }()
		select {
		case <-done:
			store.transitionMu.Unlock()
			t.Fatalf("%s ran while transitionMu held", name)
		case <-time.After(100 * time.Millisecond):
		}
		store.transitionMu.Unlock()
		<-done
	}
}

func TestSweepAccessExportsBothTables(t *testing.T) {
	store := NewGrantStore(openAccessDB(t), NewRolePolicy(), WithGrantTable("sweep_grants"))
	if err := store.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, e := range datexport.All() {
		found[e.Table] = true
	}
	for _, table := range []string{"sweep_grants", "sweep_grants_revoked"} {
		if !found[table] {
			t.Errorf("table %q not registered for data export", table)
		}
	}
}

type sweepFailingFanout struct{ published int }

func (f *sweepFailingFanout) Publish(context.Context, string, []byte) error {
	f.published++
	return nil
}
func (f *sweepFailingFanout) Subscribe(string, func([]byte)) (func(), error) {
	return nil, errors.New("subscribe refused")
}

func TestSweepAccessSubscribeFailureDisarmsPublish(t *testing.T) {
	store, _ := seedStore(t, openAccessDB(t), "editor")
	f := &sweepFailingFanout{}
	if _, err := store.SetFanout(f); err == nil {
		t.Fatal("SetFanout succeeded with failing Subscribe")
	}
	if err := store.Grant(context.Background(), "editor", "posts:read"); err != nil {
		t.Fatal(err)
	}
	store.fanoutMu.Lock()
	attachment := store.attachment
	store.fanoutMu.Unlock()
	if attachment != nil || f.published != 0 {
		t.Fatalf("attached=%v published=%d", attachment != nil, f.published)
	}
}

func TestSweepAccessRemoteSignalDoesNotReloadInline(t *testing.T) {
	store, _ := seedStore(t, openAccessDB(t), "editor", "posts:read")
	attachInProcessFanout(t, fanout.NewInProcess(), store)
	payload, _ := json.Marshal(accessInvalidateMsg{Role: "editor"})
	store.transitionMu.Lock()
	done := make(chan struct{})
	go func() {
		store.attachment.handleRemote(fanout.Wrap("other-node", payload))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		store.transitionMu.Unlock()
		t.Fatal("handleRemote blocked on reload")
	}
	store.transitionMu.Unlock()
}

type sweepStalledFanout struct{ release chan struct{} }

func (f *sweepStalledFanout) Publish(ctx context.Context, _ string, _ []byte) error {
	select {
	case <-f.release:
	case <-ctx.Done():
	}
	return nil
}
func (f *sweepStalledFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

func TestSweepAccessStalledBusDoesNotBlockGrant(t *testing.T) {
	store, _ := seedStore(t, openAccessDB(t), "editor")
	f := &sweepStalledFanout{release: make(chan struct{})}
	attachInProcessFanout(t, f, store)
	defer close(f.release)
	done := make(chan error, 2)
	go func() {
		done <- store.Grant(context.Background(), "editor", "posts:read")
		done <- store.Revoke(context.Background(), "editor", "posts:read")
	}()
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Grant/Revoke blocked on stalled fanout")
		}
	}
}

func TestSweepAccessGrantTableMustBeSafe(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("WithGrantTable accepted unsafe identifier")
		}
	}()
	NewGrantStore(nil, NewRolePolicy(), WithGrantTable(`grants; DROP TABLE users`))
}

func bootWithCaps(t *testing.T, db *sql.DB, caps ...Permission) (*GrantStore, *RolePolicy) {
	t.Helper()
	ctx := context.Background()
	policy := NewRolePolicy()
	policy.Register(caps...)
	if slices.Contains(caps, "posts:write") {
		if err := policy.Grant("editor", "posts:write"); err != nil {
			t.Fatal(err)
		}
	}
	store := NewGrantStore(db, policy)
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.LoadInto(ctx, policy); err != nil {
		t.Fatal(err)
	}
	return store, policy
}

func TestSweepAccessBootUnderTombstoneKeepsBaseline(t *testing.T) {
	ctx := context.Background()
	db := openAccessDB(t)
	old, _ := bootWithCaps(t, db, "posts:read")
	early, policyEarly := bootWithCaps(t, db, "posts:read", "posts:write")
	if err := old.Revoke(ctx, "editor", "posts:*"); err != nil {
		t.Fatal(err)
	}
	late, policyLate := bootWithCaps(t, db, "posts:read", "posts:write")
	if permIn(policyLate.PermissionsOf("editor"), "posts:write") {
		t.Fatal("boot under tombstone allowed posts:write")
	}
	if err := old.Grant(ctx, "editor", "posts:*"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*GrantStore{early, late} {
		if err := s.reloadRole(ctx, "editor"); err != nil {
			t.Fatal(err)
		}
	}
	var stones int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM access_grants_revoked`).Scan(&stones); err != nil || stones != 0 {
		t.Fatalf("stones=%d err=%v", stones, err)
	}
	_, policyFresh := bootWithCaps(t, db, "posts:read", "posts:write")
	want := permIn(policyFresh.PermissionsOf("editor"), "posts:write")
	if !want || permIn(policyEarly.PermissionsOf("editor"), "posts:write") != want || permIn(policyLate.PermissionsOf("editor"), "posts:write") != want {
		t.Fatal("code grant with no tombstone diverged across replicas")
	}
}
