package openapi

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/entity"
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
