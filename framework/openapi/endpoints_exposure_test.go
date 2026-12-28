package openapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

func resp200(t *testing.T, op map[string]any) map[string]any {
	t.Helper()
	rs, ok := op["responses"].(map[int]map[string]any)
	if !ok {
		t.Fatalf("responses is %T, not map[int]map[string]any", op["responses"])
	}
	r, ok := rs[200]
	if !ok {
		t.Fatalf("no 200 response")
	}
	return r
}

func resp200Schema(t *testing.T, op map[string]any) map[string]any {
	t.Helper()
	return getMap(t, getMap(t, getMap(t, resp200(t, op), "content"), "application/json"), "schema")
}

func reqBodySchema(t *testing.T, op map[string]any) map[string]any {
	t.Helper()
	return getMap(t, getMap(t, getMap(t, getMap(t, op, "requestBody"), "content"), "application/json"), "schema")
}

func TestPublicScopedEntityStillDeclares401(t *testing.T) {
	for name, cfg := range map[string]entity.EntityConfig{
		"owned":  {Scope: &entity.ScopeConfig{OwnerField: "owner_id"}, Exposure: &entity.ExposureConfig{Public: true}},
		"tenant": {Scope: &entity.ScopeConfig{MultiTenant: true}, Exposure: &entity.ExposureConfig{Public: true}},
		"rbac":   {Exposure: &entity.ExposureConfig{Public: true, Access: entity.AccessControl{Read: "rbac:read"}}},
	} {
		cfg.Table = name
		cfg.Fields = []schema.Field{{Name: "owner_id", Type: schema.String}, {Name: "amount", Type: schema.Int}}
		doc := EntityOpenAPI(reg(entity.Define(name, cfg)), "Test", "1.0.0", nil).Build()
		for label, op := range gatedOpsFor(t, doc, name) {
			if !hasResponse(op, "401") {
				t.Errorf("%s: Public but scoped op %q must declare 401", name, label)
			}
		}
	}
}

func TestRequestViewFollowsTokenScopes(t *testing.T) {
	customers := entity.Define("customers", entity.EntityConfig{Table: "customers", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	invoices := entity.Define("invoices", entity.EntityConfig{Table: "invoices", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "total", Type: schema.Int}}})
	s := EntityOpenAPI(reg(customers, invoices), "Test", "1.0.0", nil)
	req := httptest.NewRequest("GET", "/openapi.json", nil)
	scoped := req.WithContext(access.WithHeldScopes(req.Context(), []string{"customers:read"}))
	paths := getMap(t, s.RequestView(scoped).Build(), "paths")
	if _, ok := paths["/customers"]; !ok {
		t.Error("customers:read view dropped customers")
	}
	if _, ok := paths["/invoices"]; ok {
		t.Error("customers:read view kept invoices")
	}
	if _, ok := getMap(t, s.RequestView(req).Build(), "paths")["/invoices"]; !ok {
		t.Error("unscoped view dropped invoices")
	}
}

func TestEndpointMethodIgnoresCase(t *testing.T) {
	for _, raw := range []string{"get", "head", "delete", " get ", " head "} {
		t.Run(raw, func(t *testing.T) {
			method := strings.TrimSpace(raw)
			def := entity.Define("posts", entity.EntityConfig{
				Fields: []schema.Field{{Name: "title", Type: schema.String}},
				Endpoints: []entity.Endpoint{{Method: raw, Path: "search", SDK: true,
					InputSchema: []schema.Field{{Name: "rank", Type: schema.Int, Required: true}}}},
			})
			op := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(def), "test", "1", nil).Build(), "paths"), "/posts/search"), method)
			if op["requestBody"] != nil {
				t.Error("lowercase method incorrectly requires a JSON body")
			}
			if method != "head" {
				ps, _ := op["parameters"].([]map[string]any)
				if len(ps) != 1 || ps[0]["name"] != "rank" || ps[0]["in"] != "query" {
					t.Errorf("SDK query parameter missing: %v", ps)
				}
			}
		})
	}
}

func TestSpecBracketsControlNamedFilter(t *testing.T) {
	e := entity.Define("transfers", entity.EntityConfig{Table: "transfers", Fields: []schema.Field{{Name: "direction", Type: schema.String}}}.WithTimestamps(false))
	params := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/transfers"), "get")["parameters"]
	count := 0
	for _, p := range params.([]map[string]any) {
		if p["name"] == "direction" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("spec lists %d direction parameters, want 1", count)
	}
	p := findParam(params, "direction[eq]")
	if p == nil {
		t.Fatal("spec has no direction[eq] filter")
	}
	if desc, _ := p["description"].(string); !strings.Contains(desc, "a bare direction is the list control") {
		t.Errorf("direction[eq] description = %q", desc)
	}
}

func TestCatchAllInputStaysInPath(t *testing.T) {
	const pattern = `^[a-z/]+$`
	def := entity.Define("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{{
			Method: http.MethodGet, Path: "files/{path...}", Public: true, SDK: true,
			InputSchema: []schema.Field{{Name: "path", Type: schema.String, Pattern: pattern, Required: true}},
		}},
	})
	op := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(def), "test", "1", nil).Build(), "paths"), "/posts/files/{path}"), "get")
	params, _ := op["parameters"].([]map[string]any)
	if len(params) != 1 || params[0]["name"] != "path" || params[0]["in"] != "path" || params[0]["required"] != true {
		t.Fatalf("parameters = %v", params)
	}
	if got := getMap(t, params[0], "schema")["pattern"]; got != pattern {
		t.Errorf("pattern = %v, want %q", got, pattern)
	}
}

func TestColonInputStaysInPath(t *testing.T) {
	def := entity.Define("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: ":id/publish", InputSchema: []schema.Field{
			{Name: "id", Type: schema.Int, Required: true}, {Name: "rank", Type: schema.Int, Required: true},
		}}},
	})
	op := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(def), "test", "1", nil).Build(), "paths"), "/posts/{id}/publish"), "post")
	if getMap(t, reqBodySchema(t, op), "properties")["id"] != nil {
		t.Error("colon path id required in JSON body")
	}
	ps, _ := op["parameters"].([]map[string]any)
	found := false
	for _, p := range ps {
		if p["name"] == "id" && p["in"] == "path" {
			found = reflect.DeepEqual(p["schema"], map[string]any{"type": "integer"})
		}
	}
	if !found {
		t.Errorf("typed colon path parameter missing: %v", ps)
	}
}

func TestSharedRouteGroupTagDeclaredOnce(t *testing.T) {
	posts, users := entity.Define("posts", entity.EntityConfig{}), entity.Define("users", entity.EntityConfig{})
	for _, ent := range []*entity.Entity{posts, users} {
		ent.Version, ent.OpenAPITag = "/v1", "v1"
	}
	doc := EntityOpenAPI(reg(posts, users), "Test", "1", nil).Build()
	if tags, _ := doc["tags"].([]map[string]any); len(tags) != 1 || tags[0]["name"] != "v1" {
		t.Fatalf("tags = %v, want one v1", tags)
	}
	paths := getMap(t, doc, "paths")
	for _, p := range []string{"/v1/posts", "/v1/users"} {
		if names, _ := getMap(t, getMap(t, paths, p), "get")["tags"].([]string); len(names) != 1 || names[0] != "v1" {
			t.Errorf("GET %s tags = %v", p, names)
		}
	}
}

func TestSchemaNameCollisionPanics(t *testing.T) {
	versioned := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false))
	versioned.Version = "/api/v1"
	shadow := entity.Define("posts_api_v1", entity.EntityConfig{Table: "posts_api_v1", Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false))
	defer func() {
		if recover() == nil {
			t.Fatal("colliding schema names did not panic")
		}
	}()
	EntityOpenAPI(reg(versioned, shadow), "Test", "1.0.0", nil)
}

func TestCRUDDisabledEntityEmitsNoPaths(t *testing.T) {
	off := entity.Define("secrets", entity.EntityConfig{Table: "secrets", Fields: []schema.Field{{Name: "value", Type: schema.String}}, Exposure: &entity.ExposureConfig{CRUD: new(false)}}.WithTimestamps(false))
	on := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}}.WithTimestamps(false))
	paths := getMap(t, EntityOpenAPI(reg(off, on), "Test", "1.0.0", nil).Build(), "paths")
	for p := range paths {
		if strings.Contains(p, "/secrets") {
			t.Errorf("CRUD-disabled entity advertised %q", p)
		}
	}
	if _, ok := paths["/posts"]; !ok {
		t.Errorf("CRUD-enabled entity lost /posts: %v", mapKeys(paths))
	}
}

func TestCrudMountedPredicateOverridesExposure(t *testing.T) {
	auto := entity.Define("posts", entity.EntityConfig{
		Table:     "posts",
		Fields:    []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: "/posts/{id}/publish", Description: "publish"}},
	}.WithTimestamps(false))
	paths := getMap(t, EntityOpenAPI(reg(auto), "Test", "1.0.0", func(*entity.Entity) bool { return false }).Build(), "paths")
	if _, ok := paths["/posts"]; ok {
		t.Errorf("predicate=false kept /posts")
	}
	if _, ok := paths["/posts/{id}/publish"]; !ok {
		t.Errorf("custom endpoint dropped: %v", mapKeys(paths))
	}
}

func TestNilCRUDStillEmitsPaths(t *testing.T) {
	auto := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}, Exposure: &entity.ExposureConfig{}}.WithTimestamps(false))
	if _, ok := getMap(t, EntityOpenAPI(reg(auto), "Test", "1.0.0", nil).Build(), "paths")["/posts"]; !ok {
		t.Error("nil Exposure.CRUD dropped /posts")
	}
}

func TestCRUDDisabledEntityKeepsSchema(t *testing.T) {
	off := entity.Define("secrets", entity.EntityConfig{Table: "secrets", Fields: []schema.Field{{Name: "value", Type: schema.String}}, Exposure: &entity.ExposureConfig{CRUD: new(false)}}.WithTimestamps(false))
	if _, ok := getMap(t, getMap(t, EntityOpenAPI(reg(off), "Test", "1.0.0", nil).Build(), "components"), "schemas")["secrets"]; !ok {
		t.Error("schema component dropped with paths")
	}
}

func TestCRUDDisabledEntityKeepsEndpoints(t *testing.T) {
	off := entity.Define("secrets", entity.EntityConfig{
		Table:     "secrets",
		Fields:    []schema.Field{{Name: "value", Type: schema.String}},
		Exposure:  &entity.ExposureConfig{CRUD: new(false)},
		Endpoints: []entity.Endpoint{{Method: "POST", Path: "reveal", Description: "Reveal one secret"}},
	}.WithTimestamps(false))
	doc := EntityOpenAPI(reg(off), "Test", "1.0.0", nil).Build()
	paths := getMap(t, doc, "paths")
	if _, ok := paths["/secrets/reveal"]; !ok {
		t.Errorf("custom endpoint missing: %v", mapKeys(paths))
	}
	if _, ok := paths["/secrets"]; ok {
		t.Error("CRUD-disabled entity advertised /secrets")
	}
	tags, _ := doc["tags"].([]map[string]any)
	found := false
	for _, tm := range tags {
		if tm["name"] == "secrets" {
			found = true
		}
	}
	if !found {
		t.Errorf("entity tag missing: %v", tags)
	}
}

func postsWithEndpoint(typed bool) *entity.Entity {
	ep := entity.Endpoint{Method: "POST", Path: "{id}/publish"}
	if typed {
		ep.InputSchema = []schema.Field{{Name: "notify", Type: schema.Bool, Required: true}}
		ep.OutputSchema = []schema.Field{{Name: "published_at", Type: schema.String}}
	}
	return entity.Define("posts", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "title", Type: schema.String, Required: true}},
		Endpoints: []entity.Endpoint{ep},
	})
}

func TestEndpointTypedRequestBody(t *testing.T) {
	op := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(postsWithEndpoint(true)), "t", "1", nil).Build(), "paths"), "/posts/{id}/publish"), "post")
	if _, ok := getMap(t, reqBodySchema(t, op), "properties")["notify"]; !ok {
		t.Fatal("requestBody schema missing notify")
	}
	if _, ok := getMap(t, resp200Schema(t, op), "properties")["published_at"]; !ok {
		t.Fatal("200 response schema missing published_at")
	}
}

func TestEndpointBareUnchanged(t *testing.T) {
	op := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(postsWithEndpoint(false)), "t", "1", nil).Build(), "paths"), "/posts/{id}/publish"), "post")
	if _, ok := op["requestBody"]; ok {
		t.Fatal("bare endpoint emitted requestBody")
	}
	if got := resp200Schema(t, op); !reflect.DeepEqual(got, map[string]any{"type": "object"}) {
		t.Fatalf("bare 200 schema = %v", got)
	}
}

func TestEndpointMCPInputSchema(t *testing.T) {
	got := EndpointInputSchema(postsWithEndpoint(true).Config.Endpoints[0])
	if props, ok := got["properties"].(map[string]any); !ok || props["notify"] == nil {
		t.Fatalf("typed MCP input schema = %v", got)
	}
	if bare := EndpointInputSchema(postsWithEndpoint(false).Config.Endpoints[0]); !reflect.DeepEqual(bare, map[string]any{"type": "object"}) {
		t.Fatalf("bare MCP input schema = %v", bare)
	}
}

func TestEndpointInputSplitsByLocation(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{
			{Method: "POST", Path: "{id}/feature", SDK: true, InputSchema: []schema.Field{
				{Name: "id", Type: schema.Int, Required: true}, {Name: "rank", Type: schema.Int, Required: true},
			}},
			{Method: "DELETE", Path: "{id}/cache", SDK: true, InputSchema: []schema.Field{
				{Name: "id", Type: schema.String, Required: true}, {Name: "scope", Type: schema.String},
			}},
		},
	})
	paths := getMap(t, EntityOpenAPI(reg(ent), "t", "1", nil).Build(), "paths")
	feature := getMap(t, getMap(t, paths, "/posts/{id}/feature"), "post")
	if props := getMap(t, reqBodySchema(t, feature), "properties"); props["id"] != nil || props["rank"] == nil {
		t.Errorf("feature body props = %v", mapKeys(props))
	}
	if id := findParam(feature["parameters"], "id"); id == nil || id["in"] != "path" || !reflect.DeepEqual(id["schema"], map[string]any{"type": "integer"}) {
		t.Errorf("feature id param = %v", id)
	}
	cache := getMap(t, getMap(t, paths, "/posts/{id}/cache"), "delete")
	if _, ok := cache["requestBody"]; ok {
		t.Error("DELETE endpoint advertised requestBody")
	}
	if scope := findParam(cache["parameters"], "scope"); scope == nil || scope["in"] != "query" || scope["required"] != false {
		t.Errorf("cache scope param = %v", scope)
	}
}

func TestEndpointReturnsNamesResponse(t *testing.T) {
	ent := entity.Define("posts", entity.EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Endpoints: []entity.Endpoint{
			{Method: "GET", Path: "search", SDK: true, Returns: "[]posts"},
			{Method: "POST", Path: "{id}/feature", SDK: true, Returns: "posts"},
		},
	})
	paths := getMap(t, EntityOpenAPI(reg(ent), "t", "1", nil).Build(), "paths")
	ref := map[string]any{"$ref": "#/components/schemas/posts"}
	if got := resp200Schema(t, getMap(t, getMap(t, paths, "/posts/search"), "get")); !reflect.DeepEqual(got, map[string]any{"type": "array", "items": ref}) {
		t.Errorf("search 200 = %v", got)
	}
	if got := resp200Schema(t, getMap(t, getMap(t, paths, "/posts/{id}/feature"), "post")); !reflect.DeepEqual(got, ref) {
		t.Errorf("feature 200 = %v", got)
	}
}

func requestBodyProps(t *testing.T, op map[string]any) map[string]any {
	t.Helper()
	return reqBodySchema(t, op)
}

func propEnum(v any) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	switch enum := m["enum"].(type) {
	case []string:
		return enum
	case []any:
		var out []string
		for _, e := range enum {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func propEnumHasNull(v any) bool {
	m, _ := v.(map[string]any)
	enum, _ := m["enum"].([]any)
	return slices.Contains(enum, nil)
}

func TestFieldsParamDocumentsRequiredKeys(t *testing.T) {
	e := entity.Define("items", entity.EntityConfig{
		Table: "items",
		Fields: []schema.Field{
			{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
			{Name: "title", Type: schema.String},
		},
	}.WithTimestamps(false))
	listOp := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/items"), "get")
	fp := findParam(listOp["parameters"], "fields")
	if fp == nil {
		t.Fatal("list op missing fields param")
	}
	if desc, _ := fp["description"].(string); !strings.Contains(desc, "required fields are always included") {
		t.Errorf("fields description = %q", desc)
	}
}

func TestListGetDeclareFields(t *testing.T) {
	e := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	paths := getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths")
	for _, p := range []string{"/posts", "/posts/{id}"} {
		if findParam(getMap(t, getMap(t, paths, p), "get")["parameters"], "fields") == nil {
			t.Errorf("%s missing fields parameter", p)
		}
	}
}

func TestSoftDeleteListDeclaresTrashed(t *testing.T) {
	soft := entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{SoftDelete: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	listOp := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(soft), "Test", "1.0.0", nil).Build(), "paths"), "/notes"), "get")
	if findParam(listOp["parameters"], "trashed") == nil {
		t.Error("soft-delete list op missing trashed")
	}
}

func TestNonSoftDeleteHasNoTrashed(t *testing.T) {
	hard := entity.Define("posts", entity.EntityConfig{Table: "posts", Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	listOp := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(hard), "Test", "1.0.0", nil).Build(), "paths"), "/posts"), "get")
	if findParam(listOp["parameters"], "trashed") != nil {
		t.Error("non-soft-delete list op declared trashed")
	}
}

func TestListParamsDocumentOffsetPerPageStream(t *testing.T) {
	e := entity.Define("items", entity.EntityConfig{
		Table: "items",
		Fields: []schema.Field{
			{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
			{Name: "title", Type: schema.String},
		},
	}.WithTimestamps(false))
	params := getMap(t, getMap(t, getMap(t, EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build(), "paths"), "/items"), "get")["parameters"]
	for _, tc := range []struct{ name, needle string }{
		{"per_page", "alias"}, {"per_page", "limit"}, {"offset", "rows to skip"},
		{"offset", "offset mode"}, {"offset", "ignored with ?cursor"}, {"stream", "stream"},
	} {
		p := findParam(params, tc.name)
		if p == nil {
			t.Fatalf("missing ?%s=", tc.name)
		}
		if desc, _ := p["description"].(string); !strings.Contains(strings.ToLower(desc), tc.needle) {
			t.Errorf("?%s= description %q missing %q", tc.name, desc, tc.needle)
		}
	}
	for name, wantType := range map[string]string{"per_page": "integer", "offset": "integer", "stream": "boolean"} {
		if p := findParam(params, name); p != nil {
			if sch := getMap(t, p, "schema"); sch["type"] != wantType {
				t.Errorf("%s schema = %v, want %s", name, sch, wantType)
			}
		}
	}
}

func TestWriteSchemasFollowCrudWrites(t *testing.T) {
	notes := entity.Define("notes", entity.EntityConfig{
		Table: "notes",
		Fields: []schema.Field{
			{Name: "body", Type: schema.String, Required: true},
			{Name: "kind", Type: schema.Enum, Values: []string{"note", "page"}, Required: true, Default: "note"},
			{Name: "user_id", Type: schema.String, Required: true},
			{Name: "tenant_id", Type: schema.String, Required: true},
		},
		Scope: &entity.ScopeConfig{OwnerField: "user_id", MultiTenant: true},
	}.WithTimestamps(false))
	doc := EntityOpenAPI(reg(notes), "Test", "1.0.0", nil).Build()
	paths := getMap(t, doc, "paths")

	create := requestBodyProps(t, getMap(t, getMap(t, paths, "/notes"), "post"))
	if req, _ := create["required"].([]string); !slices.Equal(req, []string{"body"}) {
		t.Errorf("create required = %v, want [body]", req)
	}
	createProps := create["properties"].(map[string]any)
	if createProps["body"] == nil || createProps["kind"] == nil || createProps["userId"] != nil || createProps["tenantId"] != nil {
		t.Errorf("create props wrong: %v", mapKeys(createProps))
	}
	for _, verb := range []string{"put", "patch"} {
		body := requestBodyProps(t, getMap(t, getMap(t, paths, "/notes/{id}"), verb))
		if req, has := body["required"]; has {
			t.Errorf("%s required = %v, want none", verb, req)
		}
		props := body["properties"].(map[string]any)
		if props["userId"] != nil || props["tenantId"] != nil || props["kind"] == nil {
			t.Errorf("%s props wrong: %v", verb, mapKeys(props))
		}
	}
	resp := getMap(t, getMap(t, getMap(t, doc, "components"), "schemas"), "notes")
	if req, _ := resp["required"].([]string); !slices.Contains(req, "kind") {
		t.Errorf("response required = %v, want kind", req)
	}
}

func TestWireNameInFieldsDescAndRequestExclusion(t *testing.T) {
	e := entity.Define("posts", entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
			{Name: "body_text", Type: schema.String, WireName: "content"},
			{Name: "role_code", Type: schema.String, WireName: "role", ReadOnly: true},
		},
	}.WithTimestamps(false))
	doc := EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build()
	paths := getMap(t, doc, "paths")
	fp := findParam(getMap(t, getMap(t, paths, "/posts"), "get")["parameters"], "fields")
	if fp == nil {
		t.Fatal("missing fields param")
	}
	if desc, _ := fp["description"].(string); !strings.Contains(desc, "content") || strings.Contains(desc, "bodyText") {
		t.Errorf("fields desc = %q", desc)
	}
	props := getMap(t, reqBodySchema(t, getMap(t, getMap(t, paths, "/posts"), "post")), "properties")
	if props["role"] != nil || props["content"] == nil {
		t.Errorf("POST props = %v", mapKeys(props))
	}
	entProps := getMap(t, getMap(t, getMap(t, getMap(t, doc, "components"), "schemas"), "posts"), "properties")
	if entProps["content"] == nil || entProps["bodyText"] != nil {
		t.Errorf("response props = %v", mapKeys(entProps))
	}
}

var typeNames = map[schema.FieldType]string{
	schema.String: "string", schema.Text: "text", schema.Int: "int", schema.Float: "float",
	schema.Decimal: "decimal", schema.Bool: "bool", schema.Enum: "enum", schema.UUID: "uuid",
	schema.Timestamp: "timestamp", schema.Date: "date", schema.JSON: "json", schema.Relation: "relation",
	schema.Image: "image", schema.File: "file",
}

func TestSpecFilterOpsMatchCheckOpType(t *testing.T) {
	for ft, name := range typeNames {
		f := schema.Field{Name: "col", Type: ft}
		if ft == schema.Enum {
			f.Values = []string{"a", "b"}
		}
		e := entity.Define("parity_"+name, entity.EntityConfig{Table: "parity_" + name, Fields: []schema.Field{f}}.WithTimestamps(false))
		doc := EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build()
		params := getMap(t, getMap(t, getMap(t, doc, "paths"), "/"+e.GetTable()), "get")["parameters"]
		for _, o := range advertisedFilterOps {
			pName := "col" + o.suffix
			advertised := findParam(params, pName) != nil
			accepted := filter.CheckOpType("col", o.op, ft) == nil
			if advertised != accepted {
				t.Errorf("%s %q: advertised=%v accepted=%v", name, pName, advertised, accepted)
			}
		}
	}
}

func slicesEqualAny(got, want any) bool {
	g, gok := got.([]any)
	w, wok := want.([]any)
	if gok != wok {
		return false
	}
	if gok {
		return slices.Equal(g, w)
	}
	return got == want
}

func TestEntitySchemaNullsOnlyOptionalFields(t *testing.T) {
	keyed := entity.Define("currencies", entity.EntityConfig{
		Table: "currencies", PrimaryKey: []string{"code"},
		Fields: []schema.Field{
			{Name: "code", Type: schema.String},
			{Name: "rate", Type: schema.Int, Required: true},
			{Name: "label", Type: schema.String},
			{Name: "kind", Type: schema.Enum, Values: []string{"fiat", "crypto"}, Default: "fiat"},
			{Name: "meta", Type: schema.JSON},
		},
	})
	plain := entity.Define("notes", entity.EntityConfig{Table: "notes", Fields: []schema.Field{{Name: "body", Type: schema.Text}}})
	schemas := getMap(t, getMap(t, EntityOpenAPI(reg(keyed, plain), "Test", "1.0.0", nil).Build(), "components"), "schemas")
	currencies := getMap(t, getMap(t, schemas, "currencies"), "properties")
	notes := getMap(t, getMap(t, schemas, "notes"), "properties")
	for _, c := range []struct {
		props    map[string]any
		key      string
		wantType any
	}{
		{currencies, "code", "string"}, {currencies, "rate", "integer"},
		{currencies, "label", []any{"string", "null"}}, {currencies, "kind", []any{"string", "null"}},
		{notes, "id", "string"}, {notes, "createdAt", "string"}, {notes, "body", []any{"string", "null"}},
	} {
		if got := getMap(t, c.props, c.key)["type"]; !slicesEqualAny(got, c.wantType) {
			t.Errorf("%s type = %v, want %v", c.key, got, c.wantType)
		}
	}
	if enum, _ := getMap(t, currencies, "kind")["enum"].([]any); !slices.Equal(enum, []any{"fiat", "crypto", nil}) {
		t.Errorf("kind enum = %v", enum)
	}
	if _, typed := getMap(t, currencies, "meta")["type"]; typed {
		t.Error("JSON field gained a type")
	}
}

func TestManyRelationSchemaTakesWhatValidateTakes(t *testing.T) {
	fields := []schema.Field{{Name: "title", Type: schema.String}, {Name: "tag_ids", Type: schema.Relation, To: "tags", Many: true}}
	r := &testRegistry{ents: []*entity.Entity{
		entity.Define("tags", entity.EntityConfig{Fields: []schema.Field{{Name: "label", Type: schema.String}}, Exposure: &entity.ExposureConfig{CRUD: new(true)}}),
		entity.Define("posts", entity.EntityConfig{Fields: fields, Exposure: &entity.ExposureConfig{CRUD: new(true)}}),
	}}
	raw, err := json.Marshal(EntityOpenAPI(r, "t", "1", func(*entity.Entity) bool { return true }).Build())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	prop := doc["components"].(map[string]any)["schemas"].(map[string]any)["posts"].(map[string]any)["properties"].(map[string]any)["tagIds"].(map[string]any)
	const id = "5f0c1d1e-8a54-4f0e-9d51-6b7f6d3f2a10"
	if schema.Validate(fields[1], id) != nil || schema.Validate(fields[1], []any{id}) == nil {
		t.Fatal("schema.Validate assumption violated")
	}
	documented := map[string]bool{}
	switch typ := prop["type"].(type) {
	case string:
		documented[typ] = true
	case []any:
		for _, v := range typ {
			documented[v.(string)] = true
		}
	}
	if documented["array"] || !documented["string"] || prop["items"] != nil {
		t.Fatalf("tagIds documented wrong: %v", prop)
	}
}

func TestBulkPathsOnlyForMounted(t *testing.T) {
	notes := entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	posts := entity.Define("posts", entity.EntityConfig{Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	paths := getMap(t, EntityOpenAPIWithBulk(reg(notes, posts), "Test", "1.0.0", nil, func(e *entity.Entity) bool { return e.GetName() == "notes" }).Build(), "paths")

	bulk := getMap(t, getMap(t, paths, "/notes/_bulk"), "post")
	if bulk["operationId"] != "bulk_notes" {
		t.Errorf("bulk operationId = %v", bulk["operationId"])
	}
	body := requestBodyProps(t, bulk)
	props := body["properties"].(map[string]any)
	if got := propEnum(props["scope"]); !slices.Equal(got, []string{"selected", "page", "every", "record", "deleted"}) {
		t.Errorf("bulk scope enum = %v", got)
	}
	if _, ok := props["match"]; !ok {
		t.Error("bulk body missing match")
	}
	if then, _ := body["then"].(map[string]any); !slices.Equal(then["required"].([]string), []string{"match"}) {
		t.Errorf("scope every does not require match: %v", then)
	}
	responses, _ := bulk["responses"].(map[int]map[string]any)
	if responses[409] == nil || responses[415] == nil {
		t.Errorf("bulk responses lack 409/415: %v", responses)
	}
	export := getMap(t, getMap(t, paths, "/notes/_export.csv"), "get")
	if export["operationId"] != "export_notes" {
		t.Errorf("export operationId = %v", export["operationId"])
	}
	for label, op := range map[string]map[string]any{"bulk": bulk, "export": export} {
		if !hasOpScheme(op, "bearerAuth") || !hasOpScheme(op, "cookieAuth") {
			t.Errorf("gated %s missing auth schemes: %v", label, op["security"])
		}
	}
	if paths["/posts/_bulk"] != nil || paths["/posts/_export.csv"] != nil || paths["/posts"] == nil {
		t.Errorf("posts bulk/CRUD paths wrong")
	}
}

func TestBulkPathsFollowRequestView(t *testing.T) {
	notes := entity.Define("notes", entity.EntityConfig{Table: "notes", Scope: &entity.ScopeConfig{OwnerField: "user_id"}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	posts := entity.Define("posts", entity.EntityConfig{Table: "posts", Exposure: &entity.ExposureConfig{Public: true}, Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	s := EntityOpenAPIWithBulk(reg(notes, posts), "Test", "1.0.0", nil, func(*entity.Entity) bool { return true })
	paths := getMap(t, s.RequestView(httptest.NewRequest("GET", "/openapi.json", nil)).Build(), "paths")
	if paths["/posts/_bulk"] == nil || paths["/notes/_bulk"] != nil {
		t.Errorf("bulk request view wrong: posts=%v notes=%v", paths["/posts/_bulk"] != nil, paths["/notes/_bulk"] != nil)
	}
}

func keyedEntity(name string, key []string, fields ...schema.Field) *entity.Entity {
	return entity.Define(name, entity.EntityConfig{Table: name, Fields: fields, PrimaryKey: key}.WithTimestamps(false))
}

func pathParams(op map[string]any) []string {
	var out []string
	ps, _ := op["parameters"].([]map[string]any)
	for _, p := range ps {
		if p["in"] == "path" {
			out = append(out, p["name"].(string))
		}
	}
	return out
}

func batchItemAllOf(t *testing.T, paths map[string]any, path string) []any {
	t.Helper()
	batch := requestBodyProps(t, getMap(t, getMap(t, paths, path), "patch"))
	return getMap(t, getMap(t, getMap(t, batch, "properties"), "items"), "items")["allOf"].([]any)
}

func TestCompositeKeyRecordPaths(t *testing.T) {
	ent := keyedEntity("enrollments", []string{"student_id", "fields"},
		schema.Field{Name: "student_id", Type: schema.String, Required: true},
		schema.Field{Name: "fields", Type: schema.String, Required: true},
		schema.Field{Name: "grade", Type: schema.String})
	paths := getMap(t, EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build(), "paths")
	if _, has := paths["/enrollments/{id}"]; has {
		t.Fatal("composite entity still documents /enrollments/{id}")
	}
	item := getMap(t, paths, "/enrollments/{studentId}/{fields}")
	for _, verb := range []string{"get", "put", "patch", "delete"} {
		if got := pathParams(getMap(t, item, verb)); !slices.Equal(got, []string{"studentId", "fields"}) {
			t.Errorf("%s path params = %v", verb, got)
		}
	}
	if got := batchItemAllOf(t, paths, "/enrollments/_batch")[1].(map[string]any)["required"].([]string); !slices.Equal(got, []string{"studentId", "fields"}) {
		t.Errorf("batch item required = %v", got)
	}
}

func TestSingleKeyBatchItemNamesKeyColumn(t *testing.T) {
	ent := keyedEntity("products", []string{"sku"},
		schema.Field{Name: "sku", Type: schema.String, Required: true},
		schema.Field{Name: "title", Type: schema.String})
	paths := getMap(t, EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build(), "paths")
	getMap(t, paths, "/products/{id}")
	if got := batchItemAllOf(t, paths, "/products/_batch")[1].(map[string]any)["required"].([]string); !slices.Equal(got, []string{"sku"}) {
		t.Errorf("batch item required = %v", got)
	}
}

func TestCompositeIntKeyBatchItemTypes(t *testing.T) {
	ent := keyedEntity("seats", []string{"room_no", "seat_no"},
		schema.Field{Name: "room_no", Type: schema.Int, Required: true},
		schema.Field{Name: "seat_no", Type: schema.Int, Required: true})
	paths := getMap(t, EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build(), "paths")
	props := batchItemAllOf(t, paths, "/seats/_batch")[1].(map[string]any)["properties"].(map[string]any)
	for _, k := range []string{"roomNo", "seatNo"} {
		if p, _ := props[k].(map[string]any); p["type"] != "integer" || p["readOnly"] != nil {
			t.Errorf("batch item %s = %v", k, p)
		}
	}
}

func TestBatchItemRequiresOnlyKey(t *testing.T) {
	ent := keyedEntity("posts", []string{"id"},
		schema.Field{Name: "id", Type: schema.String, Required: true},
		schema.Field{Name: "title", Type: schema.String, Required: true},
		schema.Field{Name: "views", Type: schema.Int})
	paths := getMap(t, EntityOpenAPI(reg(ent), "Test", "1.0.0", nil).Build(), "paths")
	if req, has := batchItemAllOf(t, paths, "/posts/_batch")[0].(map[string]any)["required"]; has {
		t.Errorf("batch item body requires %v", req)
	}
}

func compName(t *testing.T, ref string) string {
	t.Helper()
	const p = "#/components/schemas/"
	if !strings.HasPrefix(ref, p) || len(ref) == len(p) {
		t.Fatalf("bad $ref %q", ref)
	}
	return ref[len(p):]
}

func TestListEnvelopesRefEntitySchema(t *testing.T) {
	e := entity.Define("items", entity.EntityConfig{
		Table: "items",
		Fields: []schema.Field{
			{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
			{Name: "title", Type: schema.String, Required: true},
		},
	}.WithTimestamps(false))
	doc := EntityOpenAPI(reg(e), "Test", "1.0.0", nil).Build()
	schemas := getMap(t, getMap(t, doc, "components"), "schemas")
	oneOf, _ := resp200Schema(t, getMap(t, getMap(t, getMap(t, doc, "paths"), "/items"), "get"))["oneOf"].([]any)
	if len(oneOf) != 2 {
		t.Fatalf("oneOf arms = %d, want 2", len(oneOf))
	}
	for i, arm := range oneOf {
		refName, _ := arm.(map[string]any)["$ref"].(string)
		envSchema := getMap(t, schemas, compName(t, refName))
		if got := getMap(t, getMap(t, getMap(t, envSchema, "properties"), "data"), "items")["$ref"]; got != "#/components/schemas/items" {
			t.Fatalf("arm %d data.items = %v", i, got)
		}
	}
	for _, gone := range []string{"ListResponse", "CursorPage"} {
		if _, dup := schemas[gone]; dup {
			t.Errorf("shared untyped component %s still registered", gone)
		}
	}
}

func TestListEnvelopeNameCollidingEntityGoesInline(t *testing.T) {
	def := func(name string) *entity.Entity {
		return entity.Define(name, entity.EntityConfig{
			Table: name,
			Fields: []schema.Field{
				{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID},
				{Name: "title", Type: schema.String, Required: true},
			},
		}.WithTimestamps(false))
	}
	doc := EntityOpenAPI(reg(def("items"), def("itemsListResponse")), "Test", "1.0.0", nil).Build()
	schemas := getMap(t, getMap(t, doc, "components"), "schemas")
	if _, hasData := getMap(t, getMap(t, schemas, "itemsListResponse"), "properties")["data"]; hasData {
		t.Fatal("itemsListResponse component is list envelope instead of entity")
	}
	oneOf, _ := resp200Schema(t, getMap(t, getMap(t, getMap(t, doc, "paths"), "/items"), "get"))["oneOf"].([]any)
	listArm := oneOf[0].(map[string]any)
	if listArm["$ref"] != nil {
		t.Fatalf("offset arm is $ref: %v", listArm)
	}
	if got := getMap(t, getMap(t, getMap(t, listArm, "properties"), "data"), "items")["$ref"]; got != "#/components/schemas/items" {
		t.Fatalf("inline offset arm data.items = %v", got)
	}
	if ref := oneOf[1].(map[string]any)["$ref"]; ref != "#/components/schemas/itemsCursorPage" {
		t.Fatalf("cursor arm = %v", ref)
	}
}

func invoicesStates(advisory bool) *entity.Entity {
	return entity.Define("invoices", entity.EntityConfig{
		Table: "invoices",
		Fields: []schema.Field{
			{Name: "number", Type: schema.String, Required: true},
			{Name: "amount", Type: schema.Decimal},
			{Name: "status", Type: schema.Enum, Values: []string{"draft", "open", "paid", "void"}, Default: "draft"},
			{Name: "paid_on", Type: schema.Date},
		},
		States: &entity.StatesConfig{
			Field: "status", Initial: []string{"draft", "open"}, Advisory: advisory,
			Transitions: []entity.Transition{
				{Key: "issue", From: []string{"draft"}, To: "open"},
				{Key: "pay", Label: "Pay", From: []string{"open"}, To: "paid", Stamp: "paid_on", Permission: "invoices:pay"},
				{Key: "void", From: []string{"draft", "open"}, To: "void", Variant: "danger"},
				{Key: "mark_overdue", From: []string{"open"}, To: "open", System: true},
			},
		},
	}.WithTimestamps(false))
}

func TestStatesNarrowWriteRequestSchemas(t *testing.T) {
	doc := EntityOpenAPI(reg(invoicesStates(false)), "Test", "1.0.0", nil).Build()
	paths := getMap(t, doc, "paths")
	createProps := requestBodyProps(t, getMap(t, getMap(t, paths, "/invoices"), "post"))["properties"].(map[string]any)
	createStatus := createProps["status"]
	if !slices.Equal(propEnum(createStatus), []string{"draft", "open"}) || propEnumHasNull(createStatus) || createStatus.(map[string]any)["type"] != "string" {
		t.Errorf("create status = %v", createStatus)
	}
	if createProps["paidOn"] != nil {
		t.Error("create body offers paid_on stamp")
	}
	for _, verb := range []string{"put", "patch"} {
		props := requestBodyProps(t, getMap(t, getMap(t, paths, "/invoices/{id}"), verb))["properties"].(map[string]any)
		if props["status"] != nil || props["paidOn"] != nil {
			t.Errorf("%s body offers state or stamp", verb)
		}
	}
	respProps := getMap(t, getMap(t, getMap(t, getMap(t, doc, "components"), "schemas"), "invoices"), "properties")
	if len(propEnum(respProps["status"])) != 4 || respProps["paidOn"] == nil {
		t.Errorf("response schema altered: status=%v paidOn=%v", respProps["status"], respProps["paidOn"])
	}
}

func assertPayTransitionOp(t *testing.T, post map[string]any) {
	t.Helper()
	if post["operationId"] != "pay_invoices" || post["summary"] != "Pay invoices" {
		t.Errorf("pay opId/summary = %v / %v", post["operationId"], post["summary"])
	}
	desc, _ := post["description"].(string)
	for _, want := range []string{"status", "open", "paid", "paid_on", "Content-Type: application/json"} {
		if !strings.Contains(desc, want) {
			t.Errorf("pay desc %q missing %q", desc, want)
		}
	}
	responses := post["responses"].(map[int]map[string]any)
	for _, code := range []int{200, 403, 404, 409, 415} {
		if responses[code] == nil {
			t.Errorf("pay missing response %d", code)
		}
	}
	if responses[422] != nil || getMap(t, post, "requestBody")["required"] != true {
		t.Errorf("pay 422 or required mismatch")
	}
	if sch := reqBodySchema(t, post); sch["type"] != "object" || sch["maxProperties"] != 0 || sch["additionalProperties"] != false {
		t.Errorf("pay requestBody schema = %v", sch)
	}
}

func TestStatesDocumentTransitionOperations(t *testing.T) {
	paths := getMap(t, EntityOpenAPI(reg(invoicesStates(false)), "Test", "1.0.0", nil).Build(), "paths")
	assertPayTransitionOp(t, getMap(t, getMap(t, paths, "/invoices/{id}/transitions/pay"), "post"))
	if paths["/invoices/{id}/transitions/{key}"] != nil || paths["/invoices/{id}/transitions/issue"] == nil || paths["/invoices/{id}/transitions/mark_overdue"] != nil {
		t.Errorf("transition paths wrong: %v", mapKeys(paths))
	}
	for _, p := range []struct{ path, verb string }{{"/invoices", "post"}, {"/invoices/{id}", "put"}, {"/invoices/{id}", "patch"}} {
		if resps := getMap(t, getMap(t, paths, p.path), p.verb)["responses"].(map[int]map[string]any); resps[422] == nil {
			t.Errorf("%s %s missing 422", p.verb, p.path)
		}
	}
}

func TestStatesAdvisoryKeepsFieldListsMoves(t *testing.T) {
	paths := getMap(t, EntityOpenAPI(reg(invoicesStates(true)), "Test", "1.0.0", nil).Build(), "paths")
	createOp := getMap(t, getMap(t, paths, "/invoices"), "post")
	if len(propEnum(requestBodyProps(t, createOp)["properties"].(map[string]any)["status"])) != 4 {
		t.Error("advisory create narrowed status")
	}
	if requestBodyProps(t, getMap(t, getMap(t, paths, "/invoices/{id}"), "put"))["properties"].(map[string]any)["status"] == nil {
		t.Error("advisory update dropped status")
	}
	if paths["/invoices/{id}/transitions/pay"] == nil {
		t.Error("advisory entity lost pay move")
	}
	if createOp["responses"].(map[int]map[string]any)[422] != nil {
		t.Error("advisory create documents 422")
	}
}

func TestTransitionSummaryUppercasesTheFirstLetter(t *testing.T) {
	inv := invoicesStates(false)
	inv.Config.States.Transitions[1].Label = "éditer"
	raw, err := json.Marshal(EntityOpenAPI(reg(inv), "Test", "1.0.0", nil).Build())
	if err != nil {
		t.Fatal(err)
	}
	if want := `"summary":"Éditer invoices"`; !strings.Contains(string(raw), want) {
		t.Errorf("missing %s: %q", want, regexp.MustCompile(`"summary":"[^"]*diter invoices"`).Find(raw))
	}
}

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
