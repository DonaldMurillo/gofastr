package tenant

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

// A host middleware that called SetTenantID once left a held stream on
// the tenant it read at connect: RecheckPrincipal refreshed the user and
// replayed the old tenant, so a member removed from a tenant kept its feed
// (2026-10-27 D24). ResolveMiddleware re-runs the lookup on each re-check.
func TestResolveMiddlewareRechecksTenant(t *testing.T) {
	var mu sync.Mutex
	member := map[string]string{"u1": "tenant-a"}
	resolve := func(ctx context.Context) string {
		u, ok := handler.GetUser(ctx)
		if !ok {
			return ""
		}
		mu.Lock()
		defer mu.Unlock()
		return member[u.(string)]
	}
	var held context.Context
	h := ResolveMiddleware(resolve)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		held = r.Context()
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(handler.SetTenantID(handler.SetUser(req.Context(), "u1"), "stale"))
	h.ServeHTTP(httptest.NewRecorder(), req)

	if got := GetTenantID(held); got != "tenant-a" {
		t.Fatalf("request tenant = %q, want tenant-a", got)
	}
	fresh, ok := handler.RecheckPrincipal(held)
	if !ok || GetTenantID(fresh) != "tenant-a" {
		t.Fatalf("unchanged membership re-check = %q, %v; want tenant-a, true", GetTenantID(fresh), ok)
	}
	mu.Lock()
	member["u1"] = "tenant-b"
	mu.Unlock()
	if fresh, _ := handler.RecheckPrincipal(held); GetTenantID(fresh) != "tenant-b" {
		t.Errorf("SECURITY: a re-check kept tenant %q after the member moved to tenant-b", GetTenantID(fresh))
	}
	mu.Lock()
	delete(member, "u1")
	mu.Unlock()
	if fresh, _ := handler.RecheckPrincipal(held); GetTenantID(fresh) != "" {
		t.Errorf("SECURITY: a re-check kept tenant %q after the member left", GetTenantID(fresh))
	}
}

func TestApplyTenantFilterWithNoTenantMatchesNothing(t *testing.T) {
	qb := query.Select("id").From("items")
	ApplyTenantFilter(qb, "")
	sqlStr, args := qb.Build()
	if !strings.Contains(sqlStr, "1=0") || len(args) != 0 {
		t.Fatalf("empty tenant built %q %v, want a predicate that can never be true", sqlStr, args)
	}
}

func TestWithMultiTenantKeepsADeclaredColumn(t *testing.T) {
	ent := &entity.Entity{Config: entity.EntityConfig{Name: "notes", Fields: []schema.Field{{Name: "id", Type: schema.UUID}, {Name: "org_id", Type: schema.String}}}}
	WithMultiTenant(ent, TenantConfig{Field: "org_id"})
	if n := len(ent.Config.Fields); n != 2 {
		t.Fatalf("fields = %d, want the declared org_id reused, not added again", n)
	}
}

func TestResolveMiddlewareRefusesNilResolve(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("ResolveMiddleware(nil) did not panic")
		}
	}()
	ResolveMiddleware(nil)
}

func TestTenantMiddleware_DoesNotTrustClientHeader(t *testing.T) {
	var seen string
	h := TenantMiddleware("X-Tenant-ID")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = GetTenantID(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Tenant-ID", "victim-tenant")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if seen != "" {
		t.Fatalf("SECURITY: [tenant] middleware trusted raw client header and set tenant=%q. Attack: forged tenant identity via X-Tenant-ID.", seen)
	}
}

func TestApplyTenantFilter_EmptyTenantDoesNotLeaveQueryUnscoped(t *testing.T) {
	qb := query.Select("id").From("items")
	ApplyTenantFilter(qb, "")
	sqlStr, _ := qb.Build()
	sqlLower := strings.ToLower(sqlStr)
	if !strings.Contains(sqlLower, "tenant_id") && !strings.Contains(sqlLower, "where 1=0") && !strings.Contains(sqlLower, "where false") {
		t.Fatalf("SECURITY: [tenant] empty tenant left query unscoped: %s", sqlStr)
	}
}

// Property: the tenant helpers fail CLOSED on a missing tenant, and the
// injection leg must be symmetric with the filter leg pinned above
// (empty tenant → WHERE 1=0, never unscoped). InjectTenantID documents
// that it "ensures records are associated with the current tenant from
// the context"; with NO tenant in the context it currently no-ops,
// leaving any caller-supplied tenant_id in the write payload untouched —
// a request body naming another tenant's id then writes a cross-tenant
// row on exactly the requests where tenant resolution failed.
func TestInjectTenantIDFailsClosedNoTenant(t *testing.T) {
	// Attack shape: request-body tenant_id survives the inject step.
	data := map[string]any{"tenant_id": "victim-tenant", "name": "x"}
	InjectTenantID(data, context.Background())
	if v, ok := data["tenant_id"]; ok {
		t.Fatalf("SECURITY: [tenant] InjectTenantID left caller-supplied tenant_id=%v in the write payload with no tenant in ctx. Attack: body-named tenant id becomes the row's tenant when tenant resolution fails.", v)
	}
	// Sibling keys are untouched either way.
	if data["name"] != "x" {
		t.Fatalf("unrelated key mutated: %v", data)
	}
	// Positive control: a resolved tenant still overwrites the body value.
	data2 := map[string]any{"tenant_id": "victim-tenant"}
	InjectTenantID(data2, SetTenantID(context.Background(), "real-tenant"))
	if data2["tenant_id"] != "real-tenant" {
		t.Fatalf("resolved tenant did not overwrite body value: %v", data2["tenant_id"])
	}
}

func TestBlankTenantFailsClosed(t *testing.T) {
	for _, b := range []string{"", " ", "\t\n"} {
		qb := query.Select("id").From("items")
		ApplyTenantFilter(qb, b)
		sqlStr, args := qb.Build()
		if !strings.Contains(sqlStr, "tenant_id IS NULL AND 1=0") || len(args) != 0 {
			t.Fatalf("ApplyTenantFilter(%q) = (%q, %v); want fail-closed tenant_id IS NULL AND 1=0 with no args", b, sqlStr, args)
		}

		data := map[string]any{"tenant_id": "victim", "name": "x"}
		InjectTenantID(data, SetTenantID(context.Background(), b))
		if v, ok := data["tenant_id"]; ok {
			t.Fatalf("InjectTenantID with blank tenant %q left tenant_id=%v", b, v)
		}

		var mwSeen string
		h := TenantMiddleware("X-Tenant-ID")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mwSeen = GetTenantID(r.Context())
		}))
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req = req.WithContext(handler.SetTenant(req.Context(), b))
		h.ServeHTTP(httptest.NewRecorder(), req)
		if mwSeen != "" {
			t.Fatalf("TenantMiddleware set blank tenant %q -> %q", b, mwSeen)
		}

		var resSeen string
		rh := ResolveMiddleware(func(context.Context) string { return b })(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			resSeen = GetTenantID(r.Context())
		}))
		rh.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
		if resSeen != "" {
			t.Fatalf("ResolveMiddleware set blank tenant %q -> %q", b, resSeen)
		}
		if got := handler.GetTenantID(SetTenantID(context.Background(), b)); got != "" {
			t.Fatalf("SetTenantID(%q) stored %q; want empty", b, got)
		}
		if got := GetTenantID(handler.SetTenantID(context.Background(), b)); got != "" {
			t.Fatalf("GetTenantID(handler.SetTenantID(%q)) = %q; want empty", b, got)
		}
	}
}

func TestDefaultTenantConfig(t *testing.T) {
	c := DefaultTenantConfig()
	if c.Field != "tenant_id" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestWithMultiTenant_FieldBranches(t *testing.T) {
	// Custom column flows into TenantField.
	custom := WithMultiTenant(&entity.Entity{}, TenantConfig{Field: "org_id"})
	if !custom.Config.Scope.MultiTenant || custom.Config.Scope.TenantField != "org_id" {
		t.Fatalf("custom field not honored: %+v", custom.Config)
	}
	// Blank field leaves TenantField unset (default applies).
	blank := WithMultiTenant(&entity.Entity{}, TenantConfig{Field: ""})
	if !blank.Config.Scope.MultiTenant || blank.Config.Scope.TenantField != "" {
		t.Fatalf("blank field should leave TenantField empty: %+v", blank.Config)
	}
	// Explicit default "tenant_id" also leaves TenantField unset.
	def := WithMultiTenant(&entity.Entity{}, TenantConfig{Field: "tenant_id"})
	if !def.Config.Scope.MultiTenant || def.Config.Scope.TenantField != "" {
		t.Fatalf("default field should leave TenantField empty: %+v", def.Config)
	}
}

func TestApplyTenantFilter_NonEmptyParameterized(t *testing.T) {
	qb := query.Select("id").From("items")
	ApplyTenantFilter(qb, "acme")
	sqlStr, args := qb.Build()
	if !strings.Contains(strings.ToLower(sqlStr), "tenant_id = $1") {
		t.Fatalf("expected parameterized tenant filter, got: %s", sqlStr)
	}
	if len(args) != 1 || args[0] != "acme" {
		t.Fatalf("expected tenant arg [acme], got: %v", args)
	}
}

func TestTenantMiddleware_ServerResolvedTenant(t *testing.T) {
	// Positive path: a server-resolved string tenant is propagated.
	var seen string
	h := TenantMiddleware("X-Tenant-ID")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = GetTenantID(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil).
		WithContext(handler.SetTenant(context.Background(), "acme"))
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != "acme" {
		t.Fatalf("expected resolved tenant acme, got %q", seen)
	}
}

func TestTenantMiddleware_NoTenant(t *testing.T) {
	// No tenant resolved on the context.
	if seen := runTenantMiddleware(context.Background()); seen != "" {
		t.Fatalf("expected empty tenant, got %q", seen)
	}
}

// runTenantMiddleware serves one request through TenantMiddleware with ctx
// on the request context and returns the tenant ID the handler observed.
func runTenantMiddleware(ctx context.Context) string {
	var seen = "sentinel"
	h := TenantMiddleware("X-Tenant-ID")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = GetTenantID(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	return seen
}

func TestTenantMiddleware_NonStringTenantIgnored(t *testing.T) {
	// A non-string resolved tenant must not be coerced.
	if seen := runTenantMiddleware(handler.SetTenant(context.Background(), 42)); seen != "" {
		t.Fatalf("non-string tenant should be ignored, got %q", seen)
	}
}

func TestTenantMiddleware_EmptyStringTenantIgnored(t *testing.T) {
	if seen := runTenantMiddleware(handler.SetTenant(context.Background(), "")); seen != "" {
		t.Fatalf("empty resolved tenant should not set, got %q", seen)
	}
}

func TestSetGetTenantID_RoundTrip(t *testing.T) {
	ctx := SetTenantID(context.Background(), "acme")
	if got := GetTenantID(ctx); got != "acme" {
		t.Fatalf("round trip failed: %q", got)
	}
	if got := GetTenantID(context.Background()); got != "" {
		t.Fatalf("missing tenant should be empty, got %q", got)
	}
}

func TestInjectTenantID(t *testing.T) {
	// With a tenant set, the column is injected.
	data := map[string]any{}
	InjectTenantID(data, SetTenantID(context.Background(), "acme"))
	if data["tenant_id"] != "acme" {
		t.Fatalf("expected injected tenant_id, got %v", data["tenant_id"])
	}
	// Without a tenant, nothing is injected.
	bare := map[string]any{}
	InjectTenantID(bare, context.Background())
	if _, ok := bare["tenant_id"]; ok {
		t.Fatalf("no tenant should inject nothing, got %v", bare)
	}
}
