package access_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/tenant"
)

type docPolicy struct{}

func (docPolicy) Can(context.Context, access.Permission) bool { return false }

var _ access.Policy = docPolicy{}

func ctxFor(rp *access.RolePolicy, roles ...string) context.Context {
	return access.WithRoles(access.WithPolicy(context.Background(), rp), roles)
}

func ctxWithDecider(role, capability string, decision access.Decision) context.Context {
	rp := access.NewRolePolicy()
	rp.Grant(role, access.Permission(capability))
	return access.WithDecider(ctxFor(rp, role), func(_ context.Context, _ []string, _ access.Permission, _ access.Ref) access.Decision {
		return decision
	})
}

type resolverUser string

func (u resolverUser) GetID() string { return string(u) }

func resolverCtx(id string) context.Context {
	return handler.SetUser(context.Background(), resolverUser(id))
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &logs
}

func TestCanResource_NoDeciderMatchesCan(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("editor", "posts:write")
	ctx := ctxFor(rp, "editor")
	got, want := access.CanResource(ctx, "posts:write", access.Ref{Type: "posts", ID: "42"}), access.Can(ctx, "posts:write")
	if got != want || !got {
		t.Fatalf("CanResource=%v Can=%v, want true/true", got, want)
	}
}

func TestCanResource_AllowDeciderPermits(t *testing.T) {
	t.Parallel()
	ctx := access.WithDecider(context.Background(), func(_ context.Context, _ []string, _ access.Permission, _ access.Ref) access.Decision {
		return access.DecisionAllow
	})
	if !access.CanResource(ctx, "projects:update", access.Ref{Type: "projects", ID: "42"}) {
		t.Fatalf("DecisionAllow must permit without role-policy grant")
	}
}

func TestCanResource_DenyDeciderBlocks(t *testing.T) {
	t.Parallel()
	if access.CanResource(ctxWithDecider("editor", "projects:update", access.DecisionDeny), "projects:update", access.Ref{Type: "projects", ID: "42"}) {
		t.Fatalf("DecisionDeny must block")
	}
}

func TestCanResource_AbstainFallsThrough(t *testing.T) {
	t.Parallel()
	if !access.CanResource(ctxWithDecider("editor", "projects:update", access.DecisionAbstain), "projects:update", access.Ref{Type: "projects", ID: "42"}) {
		t.Fatalf("Abstain must fall through to Can")
	}
}

func TestCanResource_AbstainFallsThroughDeny(t *testing.T) {
	t.Parallel()
	if access.CanResource(ctxWithDecider("editor", "projects:read", access.DecisionAbstain), "projects:update", access.Ref{Type: "projects", ID: "42"}) {
		t.Fatalf("Abstain must fall through to deny")
	}
}

func TestDecider_ReceivesRolesCapAndRef(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("editor", "projects:update")
	var gotRoles []string
	var gotCap access.Permission
	var gotRef access.Ref
	ctx := access.WithDecider(ctxFor(rp, "editor", "viewer"), func(_ context.Context, roles []string, cap access.Permission, ref access.Ref) access.Decision {
		gotRoles, gotCap, gotRef = roles, cap, ref
		return access.DecisionAbstain
	})
	access.CanResource(ctx, "projects:update", access.Ref{Type: "projects", ID: "42"})
	if !reflect.DeepEqual(gotRoles, []string{"editor", "viewer"}) || gotCap != "projects:update" || gotRef != (access.Ref{Type: "projects", ID: "42"}) {
		t.Fatalf("decider saw roles=%v cap=%q ref=%+v", gotRoles, gotCap, gotRef)
	}
}

func TestCanResource_NilContextFailsClosed(t *testing.T) {
	t.Parallel()
	if access.CanResource(nil, "posts:read", access.Ref{Type: "posts"}) {
		t.Fatalf("CanResource(nil) must fail closed")
	}
}

func TestDecision_ZeroValueIsAbstain(t *testing.T) {
	t.Parallel()
	var d access.Decision
	if d != access.DecisionAbstain {
		t.Fatalf("zero Decision = %v, want DecisionAbstain", d)
	}
}

func TestWithDecider_GetDeciderRoundtrip(t *testing.T) {
	t.Parallel()
	if access.GetDecider(context.Background()) != nil {
		t.Fatalf("GetDecider on bare ctx must be nil")
	}
	ctx := access.WithDecider(context.Background(), func(_ context.Context, _ []string, _ access.Permission, _ access.Ref) access.Decision {
		return access.DecisionAllow
	})
	if access.GetDecider(ctx) == nil {
		t.Fatalf("GetDecider returned nil after WithDecider")
	}
}

func TestCanResource_NilDeciderFallsThrough(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("editor", "posts:write")
	ctx := access.WithDecider(ctxFor(rp, "editor"), func(_ context.Context, _ []string, _ access.Permission, _ access.Ref) access.Decision {
		return access.DecisionAbstain
	})
	if !access.CanResource(ctx, "posts:write", access.Ref{Type: "posts"}) {
		t.Fatalf("Abstain decider must fall through")
	}
}

func TestDeciderMiddleware_InstallsDecider(t *testing.T) {
	t.Parallel()
	consulted := false
	decider := func(_ context.Context, _ []string, _ access.Permission, _ access.Ref) access.Decision {
		consulted = true
		return access.DecisionAllow
	}
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if !access.CanResource(r.Context(), "teams:update", access.Ref{Type: "teams", ID: "7"}) {
			t.Error("downstream CanResource denied")
		}
	})
	access.DeciderMiddleware(decider)(next).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/teams/7", nil))
	if !consulted {
		t.Fatal("DeciderMiddleware did not invoke decider")
	}
}

func TestEveryEntrypointTakesTheDecidersVerdict(t *testing.T) {
	entrypoints := map[string]func(ctx context.Context, p access.Permission) bool{
		"CanResource": func(ctx context.Context, p access.Permission) bool {
			return access.CanResource(ctx, p, access.Ref{Type: "posts", ID: "1"})
		},
		"CanResourceExact": func(ctx context.Context, p access.Permission) bool {
			return access.CanResourceExact(ctx, p, access.Ref{Type: "posts", ID: "1"})
		},
		"RequirePermission": func(ctx context.Context, p access.Permission) bool {
			passed := false
			h := access.RequirePermission(p)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { passed = true }))
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
			return passed
		},
	}
	for _, verdict := range []access.Decision{access.DecisionAllow, access.DecisionDeny, access.DecisionAbstain} {
		for _, granted := range []bool{true, false} {
			rp := access.NewRolePolicy()
			if granted {
				rp.Grant("editor", "posts:write")
			}
			ctx := access.WithDecider(ctxFor(rp, "editor"), func(context.Context, []string, access.Permission, access.Ref) access.Decision {
				return verdict
			})
			want := verdict == access.DecisionAllow || (verdict == access.DecisionAbstain && granted)
			for name, ask := range entrypoints {
				if got := ask(ctx, "posts:write"); got != want {
					t.Errorf("%s verdict=%d granted=%v: got %v want %v", name, verdict, granted, got, want)
				}
			}
		}
	}
}

func TestStrictErrorIsTyped(t *testing.T) {
	policy := access.NewRolePolicy().StrictCapabilities()
	policy.Register("teams:admin")
	var unknown *access.UnknownCapabilityError
	if err := policy.Grant("editor", "temas:admin"); !errors.As(err, &unknown) || unknown.Grant != "temas:admin" || unknown.Nearest != "teams:admin" {
		t.Fatalf("got err=%v unknown=%+v", err, unknown)
	}
}

func TestCapabilitiesSorted(t *testing.T) {
	policy := access.NewRolePolicy()
	policy.Register("teams:write", "teams:read", "teams:write")
	want := []access.Permission{"teams:read", "teams:write"}
	got := policy.Capabilities()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Capabilities() = %v, want %v", got, want)
	}
	got[0] = "changed"
	if next := policy.Capabilities(); !reflect.DeepEqual(next, want) {
		t.Fatalf("Capabilities() exposed internal state: %v", next)
	}
}

func TestCapabilitiesConcurrent(t *testing.T) {
	policy := access.NewRolePolicy()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { policy.Register("teams:read", "teams:write") })
		wg.Go(func() { _ = policy.Capabilities() })
	}
	wg.Wait()
	if got := policy.Capabilities(); !reflect.DeepEqual(got, []access.Permission{"teams:read", "teams:write"}) {
		t.Fatalf("Capabilities() = %v", got)
	}
}

func TestGrantDeduplicates(t *testing.T) {
	policy := access.NewRolePolicy()
	if err := policy.Grant("editor", "teams:read", "teams:read"); err != nil {
		t.Fatal(err)
	}
	if err := policy.Grant("editor", "teams:read"); err != nil {
		t.Fatal(err)
	}
	if got := policy.PermissionsOf("editor"); !reflect.DeepEqual(got, []access.Permission{"teams:read"}) {
		t.Fatalf("PermissionsOf = %v", got)
	}
}

func TestUnknownGrantWarns(t *testing.T) {
	logs := captureLogs(t)
	policy := access.NewRolePolicy()
	policy.Register("teams:admin", "teams:read")
	if err := policy.Grant("editor", "temas:admin"); err != nil {
		t.Fatal(err)
	}
	logged := logs.String()
	for _, want := range []string{"temas:admin", "teams:admin", "will never match"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("warning %q missing %q", logged, want)
		}
	}
	if got := policy.PermissionsOf("editor"); !reflect.DeepEqual(got, []access.Permission{"temas:admin"}) {
		t.Fatalf("got %v", got)
	}
}

func TestStrictGrantRejects(t *testing.T) {
	policy := access.NewRolePolicy().StrictCapabilities()
	policy.Register("teams:admin", "teams:read")
	if err := policy.Grant("editor", "temas:admin"); err == nil || !strings.Contains(err.Error(), "teams:admin") {
		t.Fatalf("err = %v", err)
	}
	if got := policy.PermissionsOf("editor"); len(got) != 0 {
		t.Fatalf("strict Grant persisted rejected capability: %v", got)
	}
}

func TestResourceWildcardExpands(t *testing.T) {
	policy := access.NewRolePolicy()
	policy.Register("posts:read", "teams:write", "teams:read")
	if err := policy.Grant("editor", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if got := policy.PermissionsOf("editor"); !reflect.DeepEqual(got, []access.Permission{"teams:read", "teams:write"}) {
		t.Fatalf("PermissionsOf = %v", got)
	}
	ctx := ctxFor(policy, "editor")
	if !policy.Can(ctx, "teams:read") || !policy.Can(ctx, "teams:write") || policy.Can(ctx, "posts:read") || policy.Can(ctx, "teams:*") {
		t.Fatal("expanded capabilities mismatch")
	}
}

func TestEmptyRegistryWildcardWarns(t *testing.T) {
	logs := captureLogs(t)
	policy := access.NewRolePolicy()
	if err := policy.Grant("editor", "teams:*"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "will never match") || !reflect.DeepEqual(policy.PermissionsOf("editor"), []access.Permission{"teams:*"}) {
		t.Fatalf("logs=%q perms=%v", logs.String(), policy.PermissionsOf("editor"))
	}
}

func TestCan_GrantedActionAllowed(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("editor", "posts:write")
	if !rp.Can(ctxFor(rp, "editor"), "posts:write") {
		t.Fatal("expected true")
	}
}

func TestCan_UngrantedActionDenied(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("editor", "posts:write")
	if rp.Can(ctxFor(rp, "editor"), "posts:delete") {
		t.Fatal("expected false")
	}
}

func TestCan_RevokedActionDenied(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("editor", "posts:write", "posts:delete")
	rp.Revoke("editor", "posts:delete")
	ctx := ctxFor(rp, "editor")
	if !rp.Can(ctx, "posts:write") || rp.Can(ctx, "posts:delete") {
		t.Fatal("revoke verdict mismatch")
	}
}

func TestCan_NoRolesDenied(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("editor", "posts:write")
	if rp.Can(access.WithPolicy(context.Background(), rp), "posts:write") {
		t.Fatal("expected false without roles")
	}
}

func TestCan_PermissionFromOneOfManyRoles(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("reader", "posts:read")
	rp.Grant("editor", "posts:write")
	ctx := ctxFor(rp, "reader", "editor")
	if !rp.Can(ctx, "posts:read") || !rp.Can(ctx, "posts:write") || rp.Can(ctx, "posts:delete") {
		t.Fatal("multi-role union mismatch")
	}
}

func TestContext_NilContext(t *testing.T) {
	t.Parallel()
	var perms []access.Permission
	panicked := true
	func() {
		defer func() {
			if recover() != nil {
				panicked = true
			}
		}()
		//nolint:staticcheck // intentionally passing nil to verify guard
		perms = access.GetPermissions(nil)
		panicked = false
	}()
	if panicked || perms != nil {
		t.Fatalf("SECURITY: [context-nil] panicked=%v perms=%v", panicked, perms)
	}
}

func TestCanNilContextFailsClosed(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("access.Can(nil) panicked: %v", r)
		}
	}()
	//nolint:staticcheck // intentionally passing nil to verify guard
	if access.Can(nil, "posts:read") {
		t.Fatal("access.Can(nil) granted")
	}
}

func runSubprocessTest(t *testing.T, testName, envKey string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(), envKey+"=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("SECURITY: [rbac-concurrent] %s crashed: %v\n%s", testName, err, out)
	}
}

func TestRBAC_ConcurrentGrant(t *testing.T) {
	t.Parallel()
	if os.Getenv("GOFASTR_SUB_GRANT") != "1" {
		runSubprocessTest(t, "TestRBAC_ConcurrentGrant", "GOFASTR_SUB_GRANT")
		return
	}
	rp := access.NewRolePolicy()
	for round := range 20 {
		var wg sync.WaitGroup
		for i := range 100 {
			wg.Go(func() { rp.Grant("worker", access.Permission(fmt.Sprintf("perm:r%d:%d", round, i))) })
		}
		wg.Wait()
	}
}

func TestRBAC_ConcurrentRevoke(t *testing.T) {
	t.Parallel()
	if os.Getenv("GOFASTR_SUB_REVOKE") != "1" {
		runSubprocessTest(t, "TestRBAC_ConcurrentRevoke", "GOFASTR_SUB_REVOKE")
		return
	}
	rp := access.NewRolePolicy()
	for i := range 50 {
		rp.Grant("worker", access.Permission(fmt.Sprintf("perm:%d", i)))
	}
	for range 20 {
		var wg sync.WaitGroup
		for i := range 50 {
			wg.Go(func() { rp.Revoke("worker", access.Permission(fmt.Sprintf("perm:%d", i))) })
		}
		wg.Wait()
	}
}

func TestRBAC_ConcurrentGrantRevokeWithReads(t *testing.T) {
	t.Parallel()
	rp := access.NewRolePolicy()
	rp.Grant("worker", "base:read")
	ctx := ctxFor(rp, "worker")
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() { rp.Grant("worker", access.Permission(fmt.Sprintf("g:%d", i))) })
		wg.Go(func() { rp.Revoke("worker", access.Permission(fmt.Sprintf("g:%d", i))) })
		wg.Go(func() { _ = access.GetPermissions(ctx) })
	}
	wg.Wait()
}

func TestCanWildcardGrantsOnlyGlobalStar(t *testing.T) {
	t.Parallel()
	policy := access.NewRolePolicy()
	for _, grant := range []access.Permission{"posts:*", "*:read"} {
		if err := policy.Grant("editor", grant); err != nil {
			t.Fatal(err)
		}
	}
	ctx := ctxFor(policy, "editor")
	if access.Can(ctx, "posts:read") || access.Can(ctx, "users:read") {
		t.Fatal("SECURITY: [rbac-wildcard] partial wildcard matched")
	}
	h := access.RequirePermission("posts:read")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("RequirePermission returned %d, want 403", rec.Code)
	}
	star := access.NewRolePolicy()
	if err := star.Grant("sudo", access.Wildcard); err != nil {
		t.Fatal(err)
	}
	if !access.Can(ctxFor(star, "sudo"), "posts:read") {
		t.Fatal("global * must pass")
	}
}

func TestRequirePermissionHonorsDecider(t *testing.T) {
	policy := access.NewRolePolicy()
	policy.Register("projects:update")
	if err := policy.Grant("editor", "projects:update"); err != nil {
		t.Fatal(err)
	}
	denier := func(_ context.Context, _ []string, _ access.Permission, res access.Ref) access.Decision {
		if res.Type == "projects" || res.Type == "" {
			return access.DecisionDeny
		}
		return access.DecisionAbstain
	}
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	h := access.Middleware(policy, func(context.Context) []string { return []string{"editor"} })(
		access.DeciderMiddleware(denier)(access.RequirePermission("projects:update")(ok)),
	)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/7", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("SECURITY: [decider-deny] RequirePermission returned %d, want 403", rec.Code)
	}
}

func TestRequirePermissionNarrowsByScope(t *testing.T) {
	t.Parallel()
	policy := access.NewRolePolicy()
	if err := policy.Grant("admin", access.Wildcard); err != nil {
		t.Fatal(err)
	}
	base := ctxFor(policy, "admin")
	allowAll := access.WithDecider(base, func(context.Context, []string, access.Permission, access.Ref) access.Decision {
		return access.DecisionAllow
	})
	gate := access.RequirePermission("posts:write")(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"session admin", base, http.StatusOK},
		{"token without scope", access.WithHeldScopes(base, []string{"customers:read"}), http.StatusForbidden},
		{"token, decider allows", access.WithHeldScopes(allowAll, []string{"customers:read"}), http.StatusForbidden},
		{"empty-scoped token", access.WithHeldScopes(base, nil), http.StatusForbidden},
		{"token with posts:write", access.WithHeldScopes(base, []string{"posts:write"}), http.StatusOK},
		{"token with posts:*", access.WithHeldScopes(base, []string{"posts:*"}), http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		gate.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil).WithContext(tc.ctx))
		if rec.Code != tc.want {
			t.Errorf("SECURITY: %s: got %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
}

func TestResolverCachesPerUser(t *testing.T) {
	var calls atomic.Int32
	resolver := access.NewCachedResolver(func(context.Context) []string { calls.Add(1); return []string{"member"} })
	if got := resolver.Resolve(resolverCtx("alice")); !reflect.DeepEqual(got, []string{"member"}) {
		t.Fatalf("Resolve(alice) = %v", got)
	}
	_ = resolver.Resolve(resolverCtx("alice"))
	_ = resolver.Resolve(resolverCtx("bob"))
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestResolverTTLExpires(t *testing.T) {
	var calls atomic.Int32
	resolver := access.NewCachedResolver(func(context.Context) []string { calls.Add(1); return []string{"member"} }, access.WithTTL(0))
	_ = resolver.Resolve(resolverCtx("alice"))
	_ = resolver.Resolve(resolverCtx("alice"))
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestResolverInvalidatesUser(t *testing.T) {
	var calls atomic.Int32
	resolver := access.NewCachedResolver(func(context.Context) []string { calls.Add(1); return []string{"member"} })
	ctx := resolverCtx("alice")
	_ = resolver.Resolve(ctx)
	resolver.Invalidate("alice")
	_ = resolver.Resolve(ctx)
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestResolverInvalidatesAll(t *testing.T) {
	var calls atomic.Int32
	resolver := access.NewCachedResolver(func(context.Context) []string { calls.Add(1); return []string{"member"} })
	alice, bob := resolverCtx("alice"), resolverCtx("bob")
	_ = resolver.Resolve(alice)
	_ = resolver.Resolve(bob)
	resolver.InvalidateAll()
	_ = resolver.Resolve(alice)
	_ = resolver.Resolve(bob)
	if calls.Load() != 4 {
		t.Fatalf("calls = %d, want 4", calls.Load())
	}
}

func TestResolverSingleFlight(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	resolver := access.NewCachedResolver(func(context.Context) []string {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return []string{"member"}
	})
	ctx := resolverCtx("alice")
	var wg sync.WaitGroup
	results := make(chan []string, 20)
	for range 20 {
		wg.Go(func() { results <- resolver.Resolve(ctx) })
	}
	<-started
	close(release)
	wg.Wait()
	close(results)
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
	for got := range results {
		if !reflect.DeepEqual(got, []string{"member"}) {
			t.Fatalf("Resolve result = %v", got)
		}
	}
}

func TestResolverInvalidatesFlight(t *testing.T) {
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	resolver := access.NewCachedResolver(func(context.Context) []string {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return []string{"member"}
	})
	ctx := resolverCtx("alice")
	firstDone := make(chan struct{})
	go func() { _ = resolver.Resolve(ctx); close(firstDone) }()
	<-started
	resolver.Invalidate("alice")
	close(release)
	<-firstDone
	_ = resolver.Resolve(ctx)
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestResolverReturnsCopies(t *testing.T) {
	resolver := access.NewCachedResolver(func(context.Context) []string { return []string{"member"} })
	ctx := resolverCtx("alice")
	first := resolver.Resolve(ctx)
	first[0] = "admin"
	if got := resolver.Resolve(ctx); !reflect.DeepEqual(got, []string{"member"}) {
		t.Fatalf("cached roles mutated: %v", got)
	}
}

func TestResolverSkipsAnonymousCache(t *testing.T) {
	var calls atomic.Int32
	resolver := access.NewCachedResolver(func(context.Context) []string { calls.Add(1); return nil })
	_ = resolver.Resolve(context.Background())
	_ = resolver.Resolve(context.Background())
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
}

func TestResolverFitsMiddleware(t *testing.T) {
	resolver := access.NewCachedResolver(func(context.Context) []string { return []string{"member"} })
	var middlewareResolver func(context.Context) []string = resolver.Resolve
	if got := middlewareResolver(context.Background()); len(got) != 1 || got[0] != "member" {
		t.Fatalf("got %v, want [member]", got)
	}
}

func TestResolverKeysByTenant(t *testing.T) {
	var calls atomic.Int32
	resolver := access.NewCachedResolver(func(ctx context.Context) []string {
		calls.Add(1)
		if tenant.GetTenantID(ctx) == "A" {
			return []string{"admin"}
		}
		return []string{"viewer"}
	})
	inA, inB := tenant.SetTenantID(resolverCtx("alice"), "A"), tenant.SetTenantID(resolverCtx("alice"), "B")
	if !reflect.DeepEqual(resolver.Resolve(inA), []string{"admin"}) || !reflect.DeepEqual(resolver.Resolve(inB), []string{"viewer"}) {
		t.Fatal("tenant isolation failed")
	}
	_ = resolver.Resolve(inA)
	_ = resolver.Resolve(inB)
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	resolver.Invalidate("alice")
	_ = resolver.Resolve(inA)
	_ = resolver.Resolve(inB)
	if calls.Load() != 4 {
		t.Fatalf("after Invalidate: calls = %d, want 4", calls.Load())
	}
	resolver.InvalidateAll()
	_ = resolver.Resolve(inA)
	if calls.Load() != 5 {
		t.Fatalf("after InvalidateAll: calls = %d, want 5", calls.Load())
	}
}

func TestResolverKeysByAuthTenant(t *testing.T) {
	resolver := access.NewCachedResolver(func(ctx context.Context) []string {
		if v, _ := handler.GetTenant(ctx); v == "A" {
			return []string{"admin"}
		}
		return []string{"viewer"}
	})
	_ = resolver.Resolve(handler.SetTenant(resolverCtx("alice"), "A"))
	if got := resolver.Resolve(handler.SetTenant(resolverCtx("alice"), "B")); !reflect.DeepEqual(got, []string{"viewer"}) {
		t.Fatalf("Resolve(alice@B) = %v, want viewer", got)
	}
}

func TestResolverRejectsInvalidTenantEvenWithWarmCache(t *testing.T) {
	ctx := resolverCtx("alice")
	resolver := access.NewCachedResolver(func(context.Context) []string { return []string{"admin"} })
	if len(resolver.Resolve(ctx)) != 1 {
		t.Fatal("missing unscoped control role")
	}
	for _, bad := range []any{struct{ ID string }{"A"}, struct{ ID string }{"B"}, 42, "", "  "} {
		if got := resolver.Resolve(handler.SetTenant(ctx, bad)); len(got) != 0 {
			t.Errorf("tenant %#v returned %v", bad, got)
		}
	}
}

func TestZeroTTLWaitersShareFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		resolver := access.NewCachedResolver(func(context.Context) []string {
			calls.Add(1)
			<-release
			return []string{"member"}
		}, access.WithTTL(0))
		ctx := resolverCtx("alice")
		var wg sync.WaitGroup
		results := make(chan []string, 10)
		for range 10 {
			wg.Go(func() { results <- resolver.Resolve(ctx) })
		}
		synctest.Wait()
		close(release)
		wg.Wait()
		close(results)
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}
		for got := range results {
			if !reflect.DeepEqual(got, []string{"member"}) {
				t.Fatalf("result = %v", got)
			}
		}
		_ = resolver.Resolve(ctx)
		if calls.Load() != 2 {
			t.Fatalf("calls after expiry = %d, want 2", calls.Load())
		}
	})
}

func TestInvalidatedFlightNotShared(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		resolver := access.NewCachedResolver(func(context.Context) []string {
			if calls.Add(1) == 1 {
				<-release
				return []string{"admin"}
			}
			return []string{"member"}
		})
		ctx := resolverCtx("alice")
		go resolver.Resolve(ctx)
		synctest.Wait()
		waited := make(chan []string, 1)
		go func() { waited <- resolver.Resolve(ctx) }()
		synctest.Wait()
		resolver.Invalidate("alice")
		close(release)
		if got := <-waited; !reflect.DeepEqual(got, []string{"member"}) {
			t.Fatalf("waiter got %v, want [member]", got)
		}
	})
}
