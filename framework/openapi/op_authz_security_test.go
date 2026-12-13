package openapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

func opAuthzFixture() (*entity.Entity, *entity.Entity) {
	posts := entity.Define("posts", entity.EntityConfig{
		Table:    "posts",
		Exposure: &entity.ExposureConfig{Public: true},
		Fields:   []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{
			{Method: "GET", Path: "feed", Public: true},
			{Method: "POST", Path: "admin-purge", Public: false},
		},
	}.WithTimestamps(false))
	invoices := entity.Define("invoices", entity.EntityConfig{
		Table: "invoices",
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{
			Read:   "invoices:read",
			Create: "admin:invoices",
			Update: "invoices:write",
			Delete: "admin:invoices",
		}},
		Fields: []schema.Field{
			{Name: "number", Type: schema.String, Required: true},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open", "void"}, Default: "draft"},
		},
		States: &entity.StatesConfig{
			Field:   "status",
			Initial: []string{"draft"},
			Transitions: []entity.Transition{
				{Key: "issue", From: []string{"draft"}, To: "open"},
				{Key: "void", From: []string{"open"}, To: "void", Permission: "finance:void"},
			},
		},
	}.WithTimestamps(false))
	return posts, invoices
}

func requestWithGrants(user, role string, perms ...access.Permission) *http.Request {
	pol := access.NewRolePolicy()
	pol.Grant(role, perms...)
	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	ctx := handler.SetUser(req.Context(), user)
	ctx = access.WithPolicy(ctx, pol)
	ctx = access.WithRoles(ctx, []string{role})
	return req.WithContext(ctx)
}

func assertPathsAbsent(t *testing.T, paths map[string]any, label string, forbidden ...string) {
	t.Helper()
	for _, p := range forbidden {
		if _, ok := paths[p]; ok {
			t.Errorf("SECURITY: [openapi-op-authz] %s enumerated %s", label, p)
		}
	}
}

// Property: RequestView advertises only the operations the caller may invoke —
// omitting non-public custom endpoints for anonymous callers, write CRUD,
// batch, bulk and custom routes for callers lacking write RBAC or
// <table>:write scope, and state transitions whose Permission is not held.
func TestRequestViewOmitsUnpermittedOps(t *testing.T) {
	posts, invoices := opAuthzFixture()
	all := func(*entity.Entity) bool { return true }
	s := EntityOpenAPIWithBulk(reg(posts, invoices), "Test", "1.0.0", all, all)

	t.Run("anon-hides-nonpublic-custom-endpoint", func(t *testing.T) {
		paths := getMap(t, s.RequestView(httptest.NewRequest(http.MethodGet, "/openapi.json", nil)).Build(), "paths")
		if _, ok := paths["/posts/feed"]; !ok {
			t.Fatal("anonymous view dropped Public custom endpoint /posts/feed")
		}
		assertPathsAbsent(t, paths, "anonymous RequestView", "/posts/admin-purge")
	})
	t.Run("readonly-rbac-omits-write-ops", func(t *testing.T) {
		assertReadOnlyRBACView(t, getMap(t, s.RequestView(requestWithGrants("u-read", "reader", "invoices:read")).Build(), "paths"))
	})
	t.Run("readonly-scope-omits-write-ops", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
		ctx := access.WithHeldScopes(handler.SetUser(req.Context(), "u-tok"), []string{"posts:read"})
		assertReadOnlyScopeView(t, getMap(t, s.RequestView(req.WithContext(ctx)).Build(), "paths"))
	})
	t.Run("writer-without-transition-perm-omits-gated-move", func(t *testing.T) {
		paths := getMap(t, s.RequestView(requestWithGrants("u-edit", "editor", "invoices:read", "invoices:write")).Build(), "paths")
		assertWriterTransitionView(t, paths)
	})
	t.Run("admin-sees-everything", func(t *testing.T) {
		paths := getMap(t, s.RequestView(requestWithGrants("u-admin", "admin",
			"invoices:read", "invoices:write", "admin:invoices", "finance:void")).Build(), "paths")
		assertAdminView(t, paths)
	})
}

func assertReadOnlyRBACView(t *testing.T, paths map[string]any) {
	t.Helper()
	if inv := getMap(t, paths, "/invoices"); inv["get"] == nil {
		t.Fatal("reader lost GET /invoices")
	} else if inv["post"] != nil {
		t.Errorf("SECURITY: [openapi-op-authz] read-only RBAC caller enumerated POST /invoices")
	}
	if rec := getMap(t, paths, "/invoices/{id}"); rec["put"] != nil || rec["patch"] != nil || rec["delete"] != nil {
		t.Errorf("SECURITY: [openapi-op-authz] read-only RBAC caller enumerated write ops on /invoices/{id}: %v", mapKeys(rec))
	}
	assertPathsAbsent(t, paths, "read-only RBAC caller",
		"/invoices/_batch", "/invoices/_bulk", "/invoices/_pick",
		"/invoices/{id}/transitions/issue", "/invoices/{id}/transitions/void")
	if _, ok := paths["/invoices/_export.csv"]; !ok {
		t.Errorf("read-only caller lost GET /invoices/_export.csv")
	}
}

func assertReadOnlyScopeView(t *testing.T, paths map[string]any) {
	t.Helper()
	if p := getMap(t, paths, "/posts"); p["get"] == nil {
		t.Fatal("posts:read token lost GET /posts")
	} else if p["post"] != nil {
		t.Errorf("SECURITY: [openapi-op-authz] posts:read token enumerated POST /posts")
	}
	assertPathsAbsent(t, paths, "posts:read token",
		"/posts/_batch", "/posts/_bulk", "/posts/_pick", "/posts/admin-purge")
}

func assertWriterTransitionView(t *testing.T, paths map[string]any) {
	t.Helper()
	if _, ok := paths["/invoices/{id}/transitions/issue"]; !ok {
		t.Errorf("editor lost unguarded transition /invoices/{id}/transitions/issue")
	}
	assertPathsAbsent(t, paths, "editor without finance:void", "/invoices/{id}/transitions/void")
	if rec := getMap(t, paths, "/invoices/{id}"); rec["delete"] != nil {
		t.Errorf("SECURITY: [openapi-op-authz] editor without admin:invoices enumerated DELETE /invoices/{id}")
	}
}

func assertAdminView(t *testing.T, paths map[string]any) {
	t.Helper()
	for _, want := range []string{"/posts/admin-purge", "/invoices/_bulk", "/invoices/{id}/transitions/void"} {
		if _, ok := paths[want]; !ok {
			t.Errorf("admin view dropped %s", want)
		}
	}
}
