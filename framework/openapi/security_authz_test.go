package openapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
)

type testRegistry struct{ ents []*entity.Entity }

func (r *testRegistry) All() map[string]*entity.Entity {
	m := make(map[string]*entity.Entity, len(r.ents))
	for _, e := range r.ents {
		m[e.GetName()] = e
	}
	return m
}
func (r *testRegistry) AllSorted() []*entity.Entity { return r.ents }
func (r *testRegistry) Get(name string) (*entity.Entity, error) {
	for _, e := range r.ents {
		if e.GetName() == name {
			return e, nil
		}
	}
	return nil, entityNotFound(name)
}

type entityNotFound string

func (e entityNotFound) Error() string { return "entity not found: " + string(e) }

func reg(ents ...*entity.Entity) *testRegistry { return &testRegistry{ents: ents} }

func asMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[string]map[string]any:
		out := make(map[string]any, len(m))
		for k, vv := range m {
			out[k] = vv
		}
		return out, true
	default:
		return nil, false
	}
}

func getMap(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key]
	if !ok {
		t.Fatalf("missing key %q in %v", key, mapKeys(m))
	}
	mm, ok := asMap(v)
	if !ok {
		t.Fatalf("key %q is %T, not map", key, v)
	}
	return mm
}

func mapKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

func findParam(params any, name string) map[string]any {
	if list, ok := params.([]map[string]any); ok {
		for _, p := range list {
			if p["name"] == name {
				return p
			}
		}
		return nil
	}
	if anyList, ok := params.([]any); ok {
		for _, p := range anyList {
			if pm, ok := p.(map[string]any); ok && pm["name"] == name {
				return pm
			}
		}
	}
	return nil
}

func gatedOpsFor(t *testing.T, doc map[string]any, table string) map[string]map[string]any {
	t.Helper()
	paths := getMap(t, doc, "paths")
	base := getMap(t, paths, "/"+table)
	byID := getMap(t, paths, "/"+table+"/{id}")
	return map[string]map[string]any{
		"GET " + table:         getMap(t, base, "get"),
		"POST " + table:        getMap(t, base, "post"),
		"GET " + table + "/id": getMap(t, byID, "get"),
		"PUT " + table + "/id": getMap(t, byID, "put"),
		"DELETE " + table:      getMap(t, byID, "delete"),
	}
}

func allGatedOps(t *testing.T, doc map[string]any, table string) map[string]map[string]any {
	t.Helper()
	ops := gatedOpsFor(t, doc, table)
	paths := getMap(t, doc, "paths")
	batch := getMap(t, paths, "/"+table+"/_batch")
	ops["batchCreate"] = getMap(t, batch, "post")
	ops["batchUpdate"] = getMap(t, batch, "patch")
	ops["batchDelete"] = getMap(t, batch, "delete")
	ops["events"] = getMap(t, getMap(t, paths, "/"+table+"/_events"), "get")
	return ops
}

func hasResponse(op map[string]any, status string) bool {
	if resps, ok := op["responses"].(map[int]map[string]any); ok {
		code, err := strconv.Atoi(status)
		return err == nil && resps[code] != nil
	}
	rm, ok := op["responses"].(map[string]any)
	return ok && rm[status] != nil
}

func securitySchemesFor(doc map[string]any) map[string]map[string]any {
	components, ok := doc["components"].(map[string]any)
	if !ok {
		return nil
	}
	schemes, _ := components["securitySchemes"].(map[string]map[string]any)
	return schemes
}

func hasOpScheme(op map[string]any, scheme string) bool {
	sec, ok := op["security"].([]map[string][]string)
	if !ok {
		return false
	}
	for _, req := range sec {
		if _, ok := req[scheme]; ok {
			return true
		}
	}
	return false
}

func rbacOnlyEntity() *entity.Entity {
	return entity.Define("rbac_items", entity.EntityConfig{
		Table:  "rbac_items",
		Fields: []schema.Field{{Name: "name", Type: schema.String, Required: true}},
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{
			Read: "items:read", Create: "items:write", Update: "items:write", Delete: "items:write",
		}},
	})
}

func TestOwnerScopedOpsDeclare401(t *testing.T) {
	e := entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}})
	for label, op := range gatedOpsFor(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "notes") {
		if !hasResponse(op, "401") {
			t.Errorf("owner-scoped op %q missing 401", label)
		}
	}
}

func TestMultiTenantOpsDeclare401(t *testing.T) {
	e := entity.Define("invoices", entity.EntityConfig{Table: "invoices", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{{Name: "amount", Type: schema.Int, Required: true}}})
	for label, op := range gatedOpsFor(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "invoices") {
		if !hasResponse(op, "401") {
			t.Errorf("multi-tenant op %q missing 401", label)
		}
	}
}

func TestUnguardedOpsHaveNo401(t *testing.T) {
	e := entity.Define("public_posts", entity.EntityConfig{Table: "public_posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	if hasResponse(getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/public_posts"), "get"), "401") {
		t.Error("unguarded entity GET declared 401")
	}
}

func TestBoolFieldOmitsRangeFilters(t *testing.T) {
	e := entity.Define("flags", entity.EntityConfig{Table: "flags", Fields: []schema.Field{{Name: "active", Type: schema.Bool}}}.WithTimestamps(false))
	params := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/flags"), "get")["parameters"]
	if findParam(params, "active") == nil {
		t.Error("missing exact-match param active")
	}
	for _, suffix := range []string{"_gt", "_gte", "_lt", "_lte", "_like"} {
		if findParam(params, "active"+suffix) != nil {
			t.Errorf("bool field advertised %q", "active"+suffix)
		}
	}
}

func TestJSONFieldAdvertisesNoFilter(t *testing.T) {
	e := entity.Define("blobs", entity.EntityConfig{Table: "blobs", Fields: []schema.Field{{Name: "payload", Type: schema.JSON}}}.WithTimestamps(false))
	params := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/blobs"), "get")["parameters"]
	for _, suffix := range []string{"", "_ne", "_in", "_gt", "_gte", "_lt", "_lte", "_like"} {
		if findParam(params, "payload"+suffix) != nil {
			t.Errorf("JSON field advertised %q", "payload"+suffix)
		}
	}
}

func TestRBACAccessOpsDeclare401And403(t *testing.T) {
	for label, op := range gatedOpsFor(t, EntityOpenAPI(reg(rbacOnlyEntity()), "Test", "1.0.0", nil).Build(), "rbac_items") {
		if !hasResponse(op, "401") || !hasResponse(op, "403") {
			t.Errorf("RBAC op %q missing 401/403", label)
		}
	}
}

func TestBatchOpsDeclare401And403WhenGated(t *testing.T) {
	batch := getMap(t, getMap(t, EntityOpenAPI(reg(rbacOnlyEntity()), "Test", "1.0.0", nil).Build(), "paths"), "/rbac_items/_batch")
	for _, method := range []string{"post", "patch", "delete"} {
		if op := getMap(t, batch, method); !hasResponse(op, "401") || !hasResponse(op, "403") {
			t.Errorf("batch %s missing 401/403", method)
		}
	}
}

func TestSSEOpDeclares401And403WhenGated(t *testing.T) {
	get := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(rbacOnlyEntity()), "Test", "1.0.0", nil).Build(), "paths"), "/rbac_items/_events"), "get")
	if !hasResponse(get, "401") || !hasResponse(get, "403") {
		t.Error("_events missing 401/403 on RBAC entity")
	}
}

func TestUnguardedBatchAndSSEHaveNo401(t *testing.T) {
	e := entity.Define("pub_items", entity.EntityConfig{Table: "pub_items", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "val", Type: schema.Int}}}.WithTimestamps(false))
	paths := getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths")
	if hasResponse(getMap(t, getMap(t, paths, "/pub_items/_batch"), "post"), "401") {
		t.Error("unguarded batch POST declared 401")
	}
	if hasResponse(getMap(t, getMap(t, paths, "/pub_items/_events"), "get"), "401") {
		t.Error("unguarded _events GET declared 401")
	}
}

func TestComparableFieldsKeepRangeFilters(t *testing.T) {
	e := entity.Define("metrics", entity.EntityConfig{Table: "metrics", Fields: []schema.Field{{Name: "count", Type: schema.Int}, {Name: "label", Type: schema.String}}}.WithTimestamps(false))
	params := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/metrics"), "get")["parameters"]
	for _, name := range []string{"count_gt", "count_gte", "count_lt", "count_lte", "label_like", "count_ne", "label_ne"} {
		if findParam(params, name) == nil {
			t.Errorf("missing expected filter param %q", name)
		}
	}
}

func TestGatedEntityDeclaresSchemes(t *testing.T) {
	e := entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}}})
	schemes := securitySchemesFor(EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build())
	if schemes == nil {
		t.Fatal("missing components.securitySchemes")
	}
	if b := schemes["bearerAuth"]; b["type"] != "http" || b["scheme"] != "bearer" || b["bearerFormat"] != "JWT" {
		t.Errorf("bearerAuth = %v", b)
	}
	if c := schemes["cookieAuth"]; c["type"] != "apiKey" || c["in"] != "cookie" || c["name"] != "__Host-session" || c["description"] == nil {
		t.Errorf("cookieAuth = %v", c)
	}
}

func TestGatedOpsCarryBothSchemes(t *testing.T) {
	cases := []struct {
		name, table string
		ent         *entity.Entity
	}{
		{"owner-scoped", "notes", entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})},
		{"multi-tenant", "invoices", entity.Define("invoices", entity.EntityConfig{Table: "invoices", Scope: &entity.ScopeConfig{MultiTenant: true}, Fields: []schema.Field{{Name: "amount", Type: schema.Int}}})},
		{"rbac", "rbac_items", rbacOnlyEntity()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := EntityOpenAPI(reg(tc.ent), "Test", "1.0.0", nil).Build()
			for label, op := range allGatedOps(t, doc, tc.table) {
				if !hasOpScheme(op, "bearerAuth") || !hasOpScheme(op, "cookieAuth") {
					t.Errorf("%s op %q missing auth schemes", tc.name, label)
				}
			}
		})
	}
}

func TestUngatedEntityHasNoSecurity(t *testing.T) {
	e := entity.Define("public_posts", entity.EntityConfig{Table: "public_posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	doc := EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build()
	if securitySchemesFor(doc) != nil || doc["security"] != nil {
		t.Errorf("ungated entity declared security")
	}
	base := getMap(t, getMap(t, doc, "paths"), "/public_posts")
	for _, method := range []string{"get", "post"} {
		if _, ok := getMap(t, base, method)["security"]; ok {
			t.Errorf("ungated %s carries security", method)
		}
	}
}

func TestCustomEndpointSecurityFollowsPublic(t *testing.T) {
	ent := postsWithEndpoint(true)
	ent.Config.Exposure.Public = true
	doc := EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build()
	op := getMap(t, getMap(t, getMap(t, doc, "paths"), "/posts/{id}/publish"), "post")
	if op["security"] == nil || securitySchemesFor(doc)["bearerAuth"] == nil {
		t.Error("gated custom endpoint missing security or schemes")
	}
	ent = postsWithEndpoint(true)
	ent.Config.Exposure.CRUD = new(false)
	if securitySchemesFor(EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build())["bearerAuth"] == nil {
		t.Error("gated endpoint on CRUD-less entity missing schemes")
	}
	ent = postsWithEndpoint(true)
	ent.Config.Exposure.Public = true
	ent.Config.Endpoints[0].Public = true
	op = getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build(), "paths"), "/posts/{id}/publish"), "post")
	if op["security"] != nil {
		t.Error("Public custom endpoint carries security")
	}
}

func TestHiddenRelationFieldIsNotPublished(t *testing.T) {
	users := entity.Define("zusers", entity.EntityConfig{Table: "zusers", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "email", Type: schema.String}}})
	notes := entity.Define("znotes", entity.EntityConfig{
		Table: "znotes", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{
			{Name: "body", Type: schema.String},
			{Name: "secret_owner_ref", Type: schema.Relation, To: "zusers", Hidden: true},
			{Name: "covert_editor_id", Type: schema.UUID, Hidden: true},
			{Name: "author_id", Type: schema.Relation, To: "zusers"},
		},
		Relations: []entity.Relation{entity.BelongsTo("covert_editor", "zusers", "covert_editor_id")},
	})
	raw, err := json.Marshal(EntityOpenAPI(reg(users, notes), "Test", "1.0.0", nil).Build())
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	if !strings.Contains(doc, `"authorId"`) || !strings.Contains(doc, "Available: author_id.") {
		t.Fatalf("visible relation missing or wrong include list: %s", doc)
	}
	for _, leak := range []string{"secretOwnerRef", "secret_owner_ref", "covertEditor", "covert_editor"} {
		if strings.Contains(doc, leak) {
			t.Errorf("document publishes hidden %q", leak)
		}
	}
}

func TestRequestViewDoesNotNameUnreadableRelationTargets(t *testing.T) {
	ledger := entity.Define("ledger_entries", entity.EntityConfig{Table: "ledger_entries", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "amount", Type: schema.Int}}})
	notes := entity.Define("notes", entity.EntityConfig{
		Table: "notes", Exposure: &entity.ExposureConfig{Public: true},
		Fields:    []schema.Field{{Name: "body", Type: schema.String}, {Name: "entry_id", Type: schema.Relation, To: "ledger_entries"}},
		Relations: []entity.Relation{entity.HasMany("audits", "ledger_entries", "note_id")},
	})
	s := EntityOpenAPI(reg(ledger, notes), "Test", "1.0.0", nil)
	req := httptest.NewRequest("GET", "/openapi.json", nil)
	raw, err := json.Marshal(s.RequestView(req.WithContext(access.WithHeldScopes(req.Context(), []string{"notes:read"}))).Build())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"entryId"`) || strings.Contains(string(raw), "ledger_entries") {
		t.Errorf("scoped view wrong: %s", raw)
	}
	if full, _ := json.Marshal(s.Build()); !strings.Contains(string(full), `"x-relation":"ledger_entries"`) {
		t.Errorf("unfiltered spec lost x-relation")
	}
}

func assertUnreadableRelationHidden(t *testing.T, label string, doc map[string]any) {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if body := string(raw); strings.Contains(body, "ledger_entries") || strings.Contains(body, "ledgerEntries") {
		t.Errorf("SECURITY: [openapi-rel-view] %s leaked ledger_entries", label)
	}
	paths := getMap(t, doc, "paths")
	for _, p := range []string{"/notes", "/notes/{id}"} {
		desc, _ := findParam(getMap(t, getMap(t, paths, p), "get")["parameters"], "include")["description"].(string)
		if !strings.Contains(desc, "tags") || strings.Contains(desc, "entry_id") || strings.Contains(desc, "ledger_entries") {
			t.Errorf("%s %s include desc wrong: %s", label, p, desc)
		}
	}
	props := getMap(t, getMap(t, getMap(t, getMap(t, doc, "components"), "schemas"), "notes"), "properties")
	if props["entryId"] == nil || props["tags"] == nil {
		t.Errorf("%s dropped entryId or tags", label)
	}
}

func TestRequestViewHidesUnreadableRelations(t *testing.T) {
	ledger := entity.Define("ledger_entries", entity.EntityConfig{Table: "ledger_entries", Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "admin:read"}}, Fields: []schema.Field{{Name: "amount", Type: schema.Int}}}.WithTimestamps(false))
	tags := entity.Define("tags", entity.EntityConfig{Table: "tags", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "label", Type: schema.String}}}.WithTimestamps(false))
	notes := entity.Define("notes", entity.EntityConfig{
		Table: "notes", Exposure: &entity.ExposureConfig{Public: true},
		Fields:    []schema.Field{{Name: "body", Type: schema.String}, {Name: "entry_id", Type: schema.Relation, To: "ledger_entries"}},
		Relations: []entity.Relation{entity.HasMany("ledger_entries", "ledger_entries", "note_id"), entity.HasMany("tags", "tags", "note_id")},
	}.WithTimestamps(false))
	s := EntityOpenAPI(reg(ledger, tags, notes), "Test", "1.0.0", nil)
	rbacReq := requestWithGrants("u1", "member")
	scopeReq := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	scopeReq = scopeReq.WithContext(access.WithHeldScopes(scopeReq.Context(), []string{"notes:read", "tags:read"}))
	for name, req := range map[string]*http.Request{"rbac-denied": rbacReq, "scope-denied": scopeReq} {
		t.Run(name, func(t *testing.T) { assertUnreadableRelationHidden(t, name, s.RequestView(req).Build()) })
	}
	if full, _ := json.Marshal(s.Build()); !strings.Contains(string(full), "ledger_entries") {
		t.Error("unfiltered spec dropped ledger_entries")
	}
}

func requestWithGrants(user, role string, perms ...access.Permission) *http.Request {
	pol := access.NewRolePolicy()
	if len(perms) > 0 {
		pol.Grant(role, perms...)
	}
	req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	ctx := access.WithRoles(access.WithPolicy(handler.SetUser(req.Context(), user), pol), []string{role})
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

func opAuthzFixture() (*entity.Entity, *entity.Entity) {
	posts := entity.Define("posts", entity.EntityConfig{
		Table: "posts", Exposure: &entity.ExposureConfig{Public: true},
		Fields:    []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{{Method: "GET", Path: "feed", Public: true}, {Method: "POST", Path: "admin-purge", Public: false}},
	}.WithTimestamps(false))
	invoices := entity.Define("invoices", entity.EntityConfig{
		Table:    "invoices",
		Exposure: &entity.ExposureConfig{Access: entity.AccessControl{Read: "invoices:read", Create: "admin:invoices", Update: "invoices:write", Delete: "admin:invoices"}},
		Fields: []schema.Field{
			{Name: "number", Type: schema.String, Required: true},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open", "void"}, Default: "draft"},
		},
		States: &entity.StatesConfig{
			Field: "status", Initial: []string{"draft"},
			Transitions: []entity.Transition{{Key: "issue", From: []string{"draft"}, To: "open"}, {Key: "void", From: []string{"open"}, To: "void", Permission: "finance:void"}},
		},
	}.WithTimestamps(false))
	return posts, invoices
}

func assertReadOnlyRBACView(t *testing.T, paths map[string]any) {
	t.Helper()
	if inv := getMap(t, paths, "/invoices"); inv["get"] == nil || inv["post"] != nil {
		t.Errorf("read-only /invoices ops wrong: %v", mapKeys(inv))
	}
	if rec := getMap(t, paths, "/invoices/{id}"); rec["put"] != nil || rec["patch"] != nil || rec["delete"] != nil {
		t.Errorf("read-only /invoices/{id} exposed writes: %v", mapKeys(rec))
	}
	assertPathsAbsent(t, paths, "read-only RBAC", "/invoices/_batch", "/invoices/_bulk", "/invoices/_pick", "/invoices/{id}/transitions/issue", "/invoices/{id}/transitions/void")
	if paths["/invoices/_export.csv"] == nil {
		t.Error("read-only caller lost _export.csv")
	}
}

func assertAdminAndWriterViews(t *testing.T, viewPaths func(*http.Request) map[string]any) {
	t.Run("writer-without-transition-perm-omits-gated-move", func(t *testing.T) {
		paths := viewPaths(requestWithGrants("u-edit", "editor", "invoices:read", "invoices:write"))
		if paths["/invoices/{id}/transitions/issue"] == nil {
			t.Error("editor lost /invoices/{id}/transitions/issue")
		}
		assertPathsAbsent(t, paths, "editor without finance:void", "/invoices/{id}/transitions/void")
		if getMap(t, paths, "/invoices/{id}")["delete"] != nil {
			t.Error("editor without admin:invoices saw DELETE")
		}
	})
	t.Run("admin-sees-everything", func(t *testing.T) {
		paths := viewPaths(requestWithGrants("u-admin", "admin", "invoices:read", "invoices:write", "admin:invoices", "finance:void"))
		for _, want := range []string{"/posts/admin-purge", "/invoices/_bulk", "/invoices/{id}/transitions/void"} {
			if paths[want] == nil {
				t.Errorf("admin view dropped %s", want)
			}
		}
	})
}

func TestRequestViewOmitsUnpermittedOps(t *testing.T) {
	posts, invoices := opAuthzFixture()
	all := func(*entity.Entity) bool { return true }
	s := EntityOpenAPIWithBulk(reg(posts, invoices), "Test", "1.0.0", all, all)
	viewPaths := func(r *http.Request) map[string]any { return getMap(t, s.RequestView(r).Build(), "paths") }

	t.Run("anon-hides-nonpublic-custom-endpoint", func(t *testing.T) {
		paths := viewPaths(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
		if paths["/posts/feed"] == nil {
			t.Fatal("anonymous view dropped /posts/feed")
		}
		assertPathsAbsent(t, paths, "anonymous RequestView", "/posts/admin-purge")
	})
	t.Run("readonly-rbac-omits-write-ops", func(t *testing.T) {
		assertReadOnlyRBACView(t, viewPaths(requestWithGrants("u-read", "reader", "invoices:read")))
	})
	t.Run("readonly-scope-omits-write-ops", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
		ctx := access.WithHeldScopes(handler.SetUser(req.Context(), "u-tok"), []string{"posts:read"})
		paths := viewPaths(req.WithContext(ctx))
		if p := getMap(t, paths, "/posts"); p["get"] == nil || p["post"] != nil {
			t.Errorf("posts:read /posts ops wrong: %v", mapKeys(p))
		}
		assertPathsAbsent(t, paths, "posts:read token", "/posts/_batch", "/posts/_bulk", "/posts/_pick", "/posts/admin-purge")
	})
	assertAdminAndWriterViews(t, viewPaths)
}

func countQueryParams(op map[string]any, name string) int {
	n := 0
	if list, ok := op["parameters"].([]map[string]any); ok {
		for _, p := range list {
			if p["name"] == name && p["in"] == "query" {
				n++
			}
		}
		return n
	}
	if anyList, ok := op["parameters"].([]any); ok {
		for _, p := range anyList {
			if pm, ok := p.(map[string]any); ok && pm["name"] == name && pm["in"] == "query" {
				n++
			}
		}
	}
	return n
}

func TestFilterParamCollidesWithListControl(t *testing.T) {
	e := entity.Define("listopts", entity.EntityConfig{
		Table: "listopts", Exposure: &entity.ExposureConfig{Public: true},
		SearchFields: []string{"title"}, Scope: &entity.ScopeConfig{SoftDelete: true},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
			{Name: "sort", Type: schema.String}, {Name: "page", Type: schema.Int},
			{Name: "cursor", Type: schema.String}, {Name: "direction", Type: schema.String},
			{Name: "rank", Type: schema.String, WireName: "q"}, {Name: "trashed", Type: schema.Bool},
		},
	})
	op := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/listopts"), "get")
	for _, control := range []string{"sort", "page", "cursor", "direction", "q", "trashed"} {
		if n := countQueryParams(op, control); n != 1 {
			t.Errorf("query param %q declared %d times, want 1", control, n)
		}
	}
	suffix := entity.Define("suffixfold", entity.EntityConfig{
		Table: "suffixfold", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{{Name: "x", Type: schema.Int}, {Name: "x_in", Type: schema.String}},
	})
	op = getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(suffix), "Test", "1.0.0", nil).Build(), "paths"), "/suffixfold"), "get")
	if n := countQueryParams(op, "x_in"); n != 0 {
		t.Errorf("bare x_in declared %d times, want 0", n)
	}
	for _, name := range []string{"x[in]", "x_in[eq]", "x", "x_gte", "x_in_ne", "x_in_in"} {
		if n := countQueryParams(op, name); n != 1 {
			t.Errorf("query param %q declared %d times, want 1", name, n)
		}
	}
}

func collectOperationIDs(doc map[string]any) map[string]int {
	ids := map[string]int{}
	paths, ok := asMap(doc["paths"])
	if !ok {
		return ids
	}
	for _, v := range paths {
		methods, ok := asMap(v)
		if !ok {
			continue
		}
		for _, opv := range methods {
			if op, ok := opv.(map[string]any); ok {
				if id, ok := op["operationId"].(string); ok {
					ids[id]++
				}
			}
		}
	}
	return ids
}

func TestEndpointToolNameFoldCollides(t *testing.T) {
	for _, p := range [][2]string{{"/feed/items", "/feed-items"}, {"/items/{id}", "/items/id"}} {
		if a, b := DefaultEndpointToolName("posts", "GET", p[0]), DefaultEndpointToolName("posts", "GET", p[1]); a == b {
			t.Errorf("folded %q and %q onto %q", p[0], p[1], a)
		}
	}
	if DefaultEndpointToolName("my-posts", "GET", "/x") == DefaultEndpointToolName("my_posts", "GET", "/x") {
		t.Error("my-posts and my_posts folded")
	}
	if DefaultEndpointToolName("Posts", "GET", "/x") == DefaultEndpointToolName("posts", "GET", "/x") {
		t.Error("Posts and posts case-folded")
	}
	e := entity.Define("feed", entity.EntityConfig{
		Table: "feed", Exposure: &entity.ExposureConfig{Public: true},
		Fields:    []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{{Method: "GET", Path: "feed-items"}, {Method: "GET", Path: "feed/items"}},
	})
	for id, n := range collectOperationIDs(EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build()) {
		if n > 1 {
			t.Errorf("duplicate operationId %q (%d)", id, n)
		}
	}
}

func TestVersionedSpecDoubleAPIPrefix(t *testing.T) {
	versioned := entity.Define("posts", entity.EntityConfig{
		Table: "posts", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{{Name: "title", Type: schema.String}}, Endpoints: []entity.Endpoint{{Method: "POST", Path: "revoke"}},
	})
	versioned.Version = "/api/v1"
	paths := getMap(t, EntityOpenAPI(reg(versioned), "Test", "1.0.0", nil, "api").Build(), "paths")
	sawVersioned := false
	for key := range paths {
		if strings.Contains(key, "/api/api/") {
			t.Errorf("double-prefixed path %q", key)
		}
		if strings.HasPrefix(key, "/api/v1/") {
			sawVersioned = true
		}
	}
	if !sawVersioned || paths["/api/v1/posts/revoke"] == nil {
		t.Errorf("missing /api/v1 paths: %v", mapKeys(paths))
	}
}

func TestEndpointPathRejectsDotSegments(t *testing.T) {
	e := entity.Define("posts", entity.EntityConfig{Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	for _, ep := range []string{"../admin", "items/../../widgets", "/../root"} {
		for label, got := range map[string]string{
			"EntityEndpointPath":      EntityEndpointPath(e, ep),
			"EntityEndpointRoutePath": EntityEndpointRoutePath(e, ep, "/api"),
		} {
			if slices.Contains(strings.Split(strings.Trim(got, "/"), "/"), "..") || slices.Contains(strings.Split(strings.Trim(got, "/"), "/"), ".") {
				t.Errorf("%s(%q) = %q kept dot segment", label, ep, got)
			}
		}
	}
}

func TestNoQueryFieldOmitsFilterParams(t *testing.T) {
	e := entity.Define("cards", entity.EntityConfig{
		Table: "cards", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{{Name: "holder", Type: schema.String}, {Name: "card_number", Type: schema.String, NoQuery: true}},
	})
	params := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/cards"), "get")["parameters"]
	for _, name := range []string{"card_number", "card_number_ne", "card_number_like", "card_number_in", "cardNumber"} {
		if findParam(params, name) != nil {
			t.Errorf("NoQuery column advertised as %q", name)
		}
	}
	if findParam(params, "holder") == nil {
		t.Error("queryable column holder missing")
	}
}

var hiddenKeys = []string{"internal_note", "internalNote", "audit_meta", "auditMeta"}

func walkSchemaProps(n any, out *[]string) {
	if m, ok := asMap(n); ok {
		for k, child := range m {
			if k == "properties" {
				if props, ok := asMap(child); ok {
					*out = append(*out, mapKeys(props)...)
				}
			}
			walkSchemaProps(child, out)
		}
		return
	}
	walkSchemaSliceOrIntMap(n, out)
}

func walkSchemaSliceOrIntMap(n any, out *[]string) {
	switch t := n.(type) {
	case map[int]map[string]any:
		for _, child := range t {
			walkSchemaProps(child, out)
		}
	case []any:
		for _, child := range t {
			walkSchemaProps(child, out)
		}
	case []map[string]any:
		for _, child := range t {
			walkSchemaProps(child, out)
		}
	}
}

func schemaPropertyNames(v any) []string {
	var out []string
	walkSchemaProps(v, &out)
	return out
}

func checkPayloadHidden(t *testing.T, method, path, noun string, payload any) bool {
	t.Helper()
	names := schemaPropertyNames(payload)
	for _, hidden := range hiddenKeys {
		if slices.Contains(names, hidden) {
			t.Errorf("SECURITY: [openapi] %s %s %s leaks hidden %q", strings.ToUpper(method), path, noun, hidden)
		}
	}
	return slices.Contains(names, "title")
}

func forEachOpPayload(t *testing.T, doc map[string]any, key, noun string) int {
	t.Helper()
	seen, sawVisible := 0, false
	for path, item := range getMap(t, doc, "paths") {
		ops, _ := asMap(item)
		for method, op := range ops {
			o, _ := asMap(op)
			if payload, has := o[key]; has {
				seen++
				if checkPayloadHidden(t, method, path, noun, payload) {
					sawVisible = true
				}
			}
		}
	}
	if !sawVisible {
		t.Errorf("no %s exposed visible field", noun)
	}
	return seen
}

func assertNoHiddenInFilterParams(t *testing.T, params []map[string]any) {
	t.Helper()
	sawVisible := false
	for _, p := range params {
		name, _ := p["name"].(string)
		for _, hidden := range hiddenKeys {
			if name == hidden || strings.HasPrefix(name, hidden+"_") {
				t.Errorf("SECURITY: [openapi] hidden filter param %q", name)
			}
		}
		if name == "title" || strings.HasPrefix(name, "title_") {
			sawVisible = true
		}
	}
	if !sawVisible {
		t.Error("no visible filter param found")
	}
}

func TestHiddenFieldAbsentFromEverySurface(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "internal_note", Type: schema.String, Hidden: true, Required: true},
		{Name: "audit_meta", Type: schema.String, Hidden: true, Required: true, WireName: "auditMeta"},
	}
	ent := entity.Define("invoices", entity.EntityConfig{
		Table: "invoices", Fields: fields,
		Endpoints: []entity.Endpoint{{Method: "POST", Path: "export", InputSchema: fields, OutputSchema: fields}},
	}.WithTimestamps(false))
	doc := EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build()
	inv := getMap(t, getMap(t, getMap(t, doc, "components"), "schemas"), "invoices")
	props := getMap(t, inv, "properties")
	reqs, _ := inv["required"].([]string)
	if !slices.Contains(reqs, "title") {
		t.Fatalf("required = %v, want title", reqs)
	}
	for _, key := range hiddenKeys {
		if props[key] != nil || slices.Contains(reqs, key) {
			t.Errorf("SECURITY: [openapi] hidden field %q in schema", key)
		}
	}
	getOp := getMap(t, getMap(t, getMap(t, doc, "paths"), "/invoices"), "get")
	assertNoHiddenInFilterParams(t, getOp["parameters"].([]map[string]any))
	if desc, _ := findParam(getOp["parameters"], "fields")["description"].(string); !strings.Contains(desc, "title") || strings.Contains(desc, "internalNote") || strings.Contains(desc, "auditMeta") {
		t.Errorf("?fields= desc wrong: %s", desc)
	}
	if forEachOpPayload(t, doc, "requestBody", "request body") == 0 || forEachOpPayload(t, doc, "responses", "response schema") == 0 {
		t.Fatal("missing requestBody or responses")
	}
}

func TestEndpointSchemaHelpersExcludeHidden(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "internal_note", Type: schema.String, Hidden: true, Required: true},
		{Name: "audit_meta", Type: schema.String, Hidden: true, Required: true, WireName: "auditMeta"},
	}
	ep := entity.Endpoint{Method: "POST", Path: "export", InputSchema: fields, OutputSchema: fields}
	for name, sch := range map[string]map[string]any{
		"EndpointInputSchema":  EndpointInputSchema(ep),
		"EndpointOutputSchema": EndpointOutputSchema(ep),
	} {
		names := schemaPropertyNames(sch)
		if !slices.Contains(names, "title") {
			t.Fatalf("%s lost visible field", name)
		}
		reqs, ok := sch["required"].([]string)
		if !ok {
			t.Fatalf("%s required not []string: %#v", name, sch["required"])
		}
		for _, hidden := range hiddenKeys {
			if slices.Contains(names, hidden) || slices.Contains(reqs, hidden) {
				t.Errorf("SECURITY: [openapi] %s leaks hidden %q", name, hidden)
			}
		}
	}
}

func TestHiddenInputAbsentFromSDKEndpoints(t *testing.T) {
	inputs := []schema.Field{
		{Name: "q", Type: schema.String},
		{Name: "internal_note", Type: schema.String, Hidden: true, Required: true},
		{Name: "secret_token", Type: schema.Enum, Values: []string{"prod-secret"}, Hidden: true, Required: true},
	}
	ent := entity.Define("reports", entity.EntityConfig{
		Table: "reports", Exposure: &entity.ExposureConfig{Public: true},
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{
			{Method: "GET", Path: "search", SDK: true, InputSchema: inputs},
			{Method: "DELETE", Path: "purge", SDK: true, InputSchema: inputs},
			{Method: "GET", Path: "{secret_token}/info", SDK: true, InputSchema: inputs},
		},
	}.WithTimestamps(false))
	paths := getMap(t, EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build(), "paths")
	for _, tc := range []struct{ path, method string }{{"/reports/search", "get"}, {"/reports/purge", "delete"}} {
		params := getMap(t, getMap(t, paths, tc.path), tc.method)["parameters"]
		if findParam(params, "q") == nil || findParam(params, "internal_note") != nil || findParam(params, "secret_token") != nil {
			t.Errorf("%s %s query params wrong", tc.method, tc.path)
		}
	}
	if raw, _ := json.Marshal(getMap(t, getMap(t, paths, "/reports/{secret_token}/info"), "get")); strings.Contains(string(raw), "prod-secret") {
		t.Errorf("SECURITY: [openapi-hidden] path param leaked enum: %s", raw)
	}
}
