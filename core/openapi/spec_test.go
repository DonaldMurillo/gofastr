package openapi

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

func keys(m map[string]map[string]any) []string {
	var k []string
	for key := range m {
		k = append(k, key)
	}
	return k
}

func mustPanicVal(t *testing.T, want string, fn func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		if want != "" && r != want {
			t.Fatalf("panic = %v, want %q", r, want)
		}
	}()
	fn()
}

func TestBuildProducesValidOpenAPI31Structure(t *testing.T) {
	s := NewSpec("Test API", "1.0.0")
	s.AddTag("users", "User operations")
	s.SetSecurityScheme("bearerAuth", map[string]any{"type": "http", "scheme": "bearer", "bearerFormat": "JWT"})
	doc := s.Build()
	info, ok := doc["info"].(map[string]any)
	if doc["openapi"] != "3.1.0" || !ok || info["title"] != "Test API" || info["version"] != "1.0.0" {
		t.Fatalf("invalid header: %v", doc)
	}
	if _, ok := doc["paths"]; !ok {
		t.Fatal("missing paths")
	}
	if tags := doc["tags"].([]map[string]any); len(tags) != 1 || tags[0]["name"] != "users" {
		t.Fatalf("tags = %v", tags)
	}
	schemes := doc["components"].(map[string]any)["securitySchemes"].(map[string]map[string]any)
	if _, ok := schemes["bearerAuth"]; !ok {
		t.Fatal("missing bearerAuth")
	}
}

func TestPathParamConversion(t *testing.T) {
	s := NewSpec("API", "1.0.0")
	op := NewOperation()
	op.Summary, op.Tags = "Get user", []string{"users"}
	s.AddPath("GET", "/users/:id", *op)
	paths := s.Build()["paths"].(map[string]map[string]any)
	item, ok := paths["/users/{id}"]
	if !ok {
		t.Fatalf("expected /users/{id}, got %v", keys(paths))
	}
	for _, p := range item["get"].(map[string]any)["parameters"].([]map[string]any) {
		if p["name"] == "id" && p["in"] == "path" {
			if p["required"] != true {
				t.Fatal("path param should be required")
			}
			return
		}
	}
	t.Fatal("missing path param id")
}

func checkCatchAllParameter(t *testing.T, pattern, wantType string, declared bool) {
	t.Helper()
	spec, op := NewSpec("API", "1"), NewOperation()
	if declared {
		op.AddParameter("path", "path", "A file.", true, map[string]any{"type": wantType})
	}
	spec.AddPath(http.MethodGet, pattern, *op)
	item := spec.Build()["paths"].(map[string]map[string]any)["/files/{path}"]
	if item == nil {
		t.Fatalf("missing /files/{path}")
	}
	params := item["get"].(map[string]any)["parameters"].([]map[string]any)
	if len(params) != 1 || params[0]["name"] != "path" || params[0]["in"] != "path" || params[0]["required"] != true {
		t.Fatalf("parameters = %v", params)
	}
	if got := params[0]["schema"].(map[string]any)["type"]; got != wantType {
		t.Errorf("type = %v, want %q", got, wantType)
	}
	desc, _ := params[0]["description"].(string)
	if strings.Contains(desc, catchAllDescription) != router.IsCatchAllParam(pattern, "path") {
		t.Errorf("desc = %q mismatch for %q", desc, pattern)
	}
	if declared && (!strings.HasPrefix(desc, "A file.") || op.Parameters[0]["description"] != "A file.") {
		t.Errorf("desc = %q orig = %q", desc, op.Parameters[0]["description"])
	}
}

func TestAddPathCatchAll(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, wantType string
		declared                bool
	}{
		{"synthesized", "/files/{path...}", "string", false},
		{"declared", "/files/{path...}", "integer", true},
		{"single-segment control", "/files/{path}", "string", false},
	} {
		t.Run(tc.name, func(t *testing.T) { checkCatchAllParameter(t, tc.pattern, tc.wantType, tc.declared) })
	}
}

func checkCatchAllOverlap(t *testing.T, spec *Spec, single string) {
	t.Helper()
	paths := spec.Build()["paths"].(map[string]map[string]any)
	item := paths[single]
	if len(paths) != 1 || item == nil {
		t.Fatalf("path keys = %v, want only %s", keys(paths), single)
	}
	if get, _ := item["get"].(map[string]any); get["operationId"] != "single" {
		t.Fatalf("GET = %v", get)
	}
	fallbacks, _ := item[catchAllOperationsKey].(map[string]map[string]any)
	fb := fallbacks["get"]
	if op, _ := fb["operation"].(map[string]any); fb["path"] != "/files/{path}" || op["operationId"] != "catchAll" {
		t.Fatalf("overlapping GET = %v", fb)
	}
	if _, found := fallbacks["post"]; found || item["post"] == nil {
		t.Errorf("uncontested POST should stay standard: %v", item)
	}
}

func TestAddPathCatchAllOverlap(t *testing.T) {
	for _, tc := range []struct {
		name, single  string
		catchAllFirst bool
	}{
		{"single first", "/files/{path}", false},
		{"catch-all first", "/files/{path}", true},
		{"different parameter names", "/files/{file}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, single, catchAll := NewSpec("API", "1"), Operation{OperationID: "single"}, Operation{OperationID: "catchAll"}
			if tc.catchAllFirst {
				spec.AddPath(http.MethodGet, "/files/{path...}", catchAll)
				spec.AddPath(http.MethodGet, tc.single, single)
			} else {
				spec.AddPath(http.MethodGet, tc.single, single)
				spec.AddPath(http.MethodGet, "/files/{path...}", catchAll)
			}
			spec.AddPath(http.MethodPost, tc.single, single)
			checkCatchAllOverlap(t, spec, tc.single)
		})
	}
}

func checkCatchAllOverlapAcrossMethods(t *testing.T, spec *Spec, single string) {
	t.Helper()
	const greedy = "/files/{path}"
	paths := spec.Build()["paths"].(map[string]map[string]any)
	item := paths[single]
	if len(paths) != 1 || item == nil {
		t.Fatalf("path keys = %v, want only %s", keys(paths), single)
	}
	if op, _ := item["get"].(map[string]any); op["operationId"] != "single" {
		t.Fatalf("GET = %v", op)
	}
	fallbacks, _ := item[catchAllOperationsKey].(map[string]map[string]any)
	if single == greedy {
		if op, _ := item["post"].(map[string]any); op["operationId"] != "catchAll" || fallbacks["post"] != nil {
			t.Fatalf("path item = %v", item)
		}
		return
	}
	fb := fallbacks["post"]
	if op, _ := fb["operation"].(map[string]any); fb["path"] != greedy || op["operationId"] != "catchAll" || item["post"] != nil {
		t.Fatalf("path item = %v", item)
	}
}

func TestAddPathCatchAllOverlapAcrossMethods(t *testing.T) {
	for _, tc := range []struct {
		name, single  string
		catchAllFirst bool
	}{
		{"single first", "/files/{file}", false},
		{"catch-all first", "/files/{file}", true},
		{"matching parameter names", "/files/{path}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec, single, catchAll := NewSpec("API", "1"), Operation{OperationID: "single"}, Operation{OperationID: "catchAll"}
			if tc.catchAllFirst {
				spec.AddPath(http.MethodPost, "/files/{path...}", catchAll)
				spec.AddPath(http.MethodGet, tc.single, single)
			} else {
				spec.AddPath(http.MethodGet, tc.single, single)
				spec.AddPath(http.MethodPost, "/files/{path...}", catchAll)
			}
			checkCatchAllOverlapAcrossMethods(t, spec, tc.single)
		})
	}
}

func TestMultiplePathParams(t *testing.T) {
	s := NewSpec("API", "1.0.0")
	s.AddPath("GET", "/orgs/:orgId/users/:userId", *NewOperation())
	paths := s.Build()["paths"].(map[string]map[string]any)
	item := paths["/orgs/{orgId}/users/{userId}"]
	if item == nil || len(item["get"].(map[string]any)["parameters"].([]map[string]any)) != 2 {
		t.Fatalf("got %v", paths)
	}
}

func TestPathParamGo122Style(t *testing.T) {
	s, op := NewSpec("API", "1.0.0"), NewOperation()
	op.Summary = "Get user"
	s.AddPath("GET", "/users/{id}", *op)
	params := s.Build()["paths"].(map[string]map[string]any)["/users/{id}"]["get"].(map[string]any)["parameters"].([]map[string]any)
	for _, p := range params {
		if p["name"] == "id" && p["in"] == "path" {
			return
		}
	}
	t.Fatal("missing path param id")
}

func TestMixedPathParamStyles(t *testing.T) {
	s := NewSpec("API", "1.0.0")
	s.AddPath("GET", "/a/:x", *NewOperation())
	s.AddPath("GET", "/b/{y}", *NewOperation())
	paths := s.Build()["paths"].(map[string]map[string]any)
	if paths["/a/{x}"] == nil || paths["/b/{y}"] == nil {
		t.Fatalf("got %v", keys(paths))
	}
}

func TestFieldToSchema(t *testing.T) {
	for _, tt := range []struct {
		name  string
		field schema.Field
		want  map[string]any
	}{
		{"string", schema.Field{Name: "name", Type: schema.String}, map[string]any{"type": "string"}},
		{"int", schema.Field{Name: "age", Type: schema.Int}, map[string]any{"type": "integer"}},
		{"float", schema.Field{Name: "score", Type: schema.Float}, map[string]any{"type": "number"}},
		{"bool", schema.Field{Name: "active", Type: schema.Bool}, map[string]any{"type": "boolean"}},
		{"enum", schema.Field{Name: "role", Type: schema.Enum, Values: []string{"admin", "user"}}, map[string]any{"type": "string", "enum": []string{"admin", "user"}}},
		{"uuid", schema.Field{Name: "id", Type: schema.UUID}, map[string]any{"type": "string", "format": "uuid"}},
		{"timestamp", schema.Field{Name: "created", Type: schema.Timestamp}, map[string]any{"type": "string", "format": "date-time"}},
		{"date", schema.Field{Name: "dob", Type: schema.Date}, map[string]any{"type": "string", "format": "date"}},
		{"relation single", schema.Field{Name: "author", Type: schema.Relation, To: "users"}, map[string]any{"type": "string", "format": "uuid", "x-relation": "users"}},
		{"relation many", schema.Field{Name: "tags", Type: schema.Relation, To: "tags", Many: true}, map[string]any{"type": "string", "format": "uuid", "x-relation": "tags", "x-many": true}},
		{"image", schema.Field{Name: "avatar", Type: schema.Image}, map[string]any{"type": "string", "format": "uri"}},
		{"decimal", schema.Field{Name: "price", Type: schema.Decimal}, map[string]any{"type": "string", "format": "decimal"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := FieldToSchema(tt.field)
			for k, wantV := range tt.want {
				wj, _ := json.Marshal(wantV)
				gj, _ := json.Marshal(got[k])
				if _, ok := got[k]; !ok || string(wj) != string(gj) {
					t.Errorf("key %q: got %s, want %s", k, gj, wj)
				}
			}
		})
	}
}

func TestFieldsToSchema(t *testing.T) {
	obj := FieldsToSchema([]schema.Field{{Name: "id", Type: schema.UUID, Required: true}, {Name: "name", Type: schema.String, Required: true}, {Name: "age", Type: schema.Int}})
	if obj["type"] != "object" || len(obj["properties"].(map[string]any)) != 3 || len(obj["required"].([]string)) != 2 {
		t.Fatalf("unexpected obj: %v", obj)
	}
}

func TestTagsGroupedCorrectly(t *testing.T) {
	s := NewSpec("API", "1.0.0")
	s.AddTag("users", "User management")
	s.AddTag("posts", "Post management")
	op1, op2 := NewOperation(), NewOperation()
	op1.Tags, op1.Summary = []string{"users"}, "List users"
	op2.Tags, op2.Summary = []string{"posts"}, "List posts"
	s.AddPath("GET", "/users", *op1)
	s.AddPath("GET", "/posts", *op2)
	doc := s.Build()
	if len(doc["tags"].([]map[string]any)) != 2 {
		t.Fatalf("tags = %v", doc["tags"])
	}
	if tagList := doc["paths"].(map[string]map[string]any)["/users"]["get"].(map[string]any)["tags"].([]string); len(tagList) != 1 || tagList[0] != "users" {
		t.Fatalf("GET /users tags = %v", tagList)
	}
}

func TestSecuritySchemesIncluded(t *testing.T) {
	s := NewSpec("API", "1.0.0")
	s.SetSecurityScheme("bearerAuth", map[string]any{"type": "http", "scheme": "bearer", "bearerFormat": "JWT"})
	s.SetSecurityScheme("apiKey", map[string]any{"type": "apiKey", "in": "header", "name": "X-API-Key"})
	schemes := s.Build()["components"].(map[string]any)["securitySchemes"].(map[string]map[string]any)
	if len(schemes) != 2 || schemes["bearerAuth"]["scheme"] != "bearer" || schemes["apiKey"]["type"] != "apiKey" {
		t.Fatalf("schemes = %v", schemes)
	}
}

func TestSecurityRequirement(t *testing.T) {
	s := NewSpec("API", "1.0.0")
	s.SetSecurityScheme("bearerAuth", map[string]any{"type": "http", "scheme": "bearer"})
	s.AddSecurityRequirement("bearerAuth", []string{})
	if sec := s.Build()["security"].([]map[string][]string); len(sec) != 1 || sec[0]["bearerAuth"] == nil {
		t.Fatalf("security = %v", sec)
	}
}

func TestHandlerServesJSON(t *testing.T) {
	s := NewSpec("Test", "1.0.0")
	s.AddPath("GET", "/ping", *NewOperation())
	rec := serveDocs(Handler(s), "/openapi.json", true)
	var doc map[string]any
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" || json.Unmarshal(rec.Body.Bytes(), &doc) != nil || doc["openapi"] != "3.1.0" {
		t.Fatalf("code=%d ct=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
}

func TestDocsHandler(t *testing.T) {
	h := DocsHandler(NewSpec("Test", "1.0.0"), "/docs", false)
	if rec := serveDocs(h, "/docs/openapi.json", true); rec.Code != http.StatusOK {
		t.Fatalf("spec status = %d", rec.Code)
	}
	if rec := serveDocs(h, "/docs/", true); rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Fatalf("ui status=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
}

func TestServers(t *testing.T) {
	s := NewSpec("API", "1.0.0")
	s.AddServer("https://api.example.com", "production")
	s.AddServer("http://localhost:3000", "development")
	if servers := s.Build()["servers"].([]map[string]any); len(servers) != 2 || servers[0]["url"] != "https://api.example.com" {
		t.Fatalf("servers = %v", servers)
	}
}

func TestOperationRequestBody(t *testing.T) {
	op := NewOperation()
	op.SetRequestBody("application/json", map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}}, true)
	if op.RequestBody == nil || (*op.RequestBody)["required"] != true {
		t.Fatalf("requestBody = %v", op.RequestBody)
	}
}

func TestOperationResponses(t *testing.T) {
	op := NewOperation()
	op.AddResponse(200, "Success", map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string"}}})
	op.AddResponse(404, "Not Found", nil)
	if len(op.Responses) != 2 || op.Responses[200]["description"] != "Success" || op.Responses[200]["content"] == nil || op.Responses[404]["description"] != "Not Found" || op.Responses[404]["content"] != nil {
		t.Fatalf("responses = %v", op.Responses)
	}
}

func TestOperationSecurity(t *testing.T) {
	op := NewOperation()
	op.AddSecurity("bearerAuth", nil)
	op.AddSecurity("cookieAuth", nil)
	if len(op.Security) != 2 || op.Security[0]["bearerAuth"] == nil {
		t.Fatalf("security = %v", op.Security)
	}
	if sec, ok := op.ToMap()["security"].([]map[string][]string); !ok || len(sec) != 2 {
		t.Fatalf("ToMap security = %T %v", op.ToMap()["security"], sec)
	}
}

func TestSecurityRequirementNilScopes(t *testing.T) {
	spec := NewSpec("API", "1")
	spec.AddSecurityRequirement("bearerAuth", nil)
	data, err := json.Marshal(spec.Build()["security"])
	if err != nil || string(data) != `[{"bearerAuth":[]}]` {
		t.Fatalf("security = %s, %v", data, err)
	}
}

func TestSpecHandlersReportMarshalFailure(t *testing.T) {
	spec := NewSpec("API", "1")
	spec.AddSchema("invalid", map[string]any{"default": make(chan int)})
	for name, h := range map[string]http.Handler{"public": PublicHandler(spec), "private": Handler(spec)} {
		t.Run(name, func(t *testing.T) {
			if rec := serveDocs(h, "/openapi.json", true); rec.Code != http.StatusInternalServerError {
				t.Errorf("status = %d, want 500", rec.Code)
			}
		})
	}
}

func TestAddSchemaPanicsOnDuplicateName(t *testing.T) {
	s := NewSpec("T", "1")
	s.AddSchema("Posts", map[string]any{"type": "object"})
	mustPanicVal(t, "", func() { s.AddSchema("Posts", map[string]any{"type": "string"}) })
}

func TestAddPathPanicsOnDuplicateMethod(t *testing.T) {
	s := NewSpec("T", "1")
	s.AddPath("GET", "/posts", *NewOperation())
	s.AddPath("POST", "/posts", *NewOperation())
	mustPanicVal(t, "", func() { s.AddPath("GET", "/posts", *NewOperation()) })
}

func TestAddPathPanicsOnDuplicateCatchAll(t *testing.T) {
	for _, tc := range []struct{ name, first, second, template string }{
		{"same name", "/files/{path...}", "/files/{path...}", "/files/{path}"},
		{"different names", "/files/{a...}", "/files/{b...}", "/files/{b}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := NewSpec("T", "1")
			s.AddPath("GET", tc.first, *NewOperation())
			want := "openapi: AddPath: GET " + tc.template + " is already registered — two entities or endpoints resolve to the same operation; use distinct paths or versions"
			mustPanicVal(t, want, func() { s.AddPath("GET", tc.second, *NewOperation()) })
		})
	}
}

func TestSetDescription(t *testing.T) {
	s := NewSpec("Orders", "2.0.0")
	s.SetDescription("Order intake for the warehouse.")
	if info := s.Build()["info"].(map[string]any); info["description"] != "Order intake for the warehouse." || info["title"] != "Orders" {
		t.Fatalf("info = %v", info)
	}
	s.SetDescription("")
	if _, ok := s.Build()["info"].(map[string]any)["description"]; ok {
		t.Fatal("SetDescription(\"\") must remove description")
	}
}

func TestRequestViewKeepsDescription(t *testing.T) {
	s := NewSpec("Orders", "2.0.0")
	s.SetDescription("Order intake.")
	s.RequestView = func(*http.Request) *Spec { return NewSpec("Orders", "2.0.0") }
	r := httptest.NewRequest("GET", "/openapi.json", nil)
	r = r.WithContext(handler.SetUser(r.Context(), "u1"))
	rec := httptest.NewRecorder()
	Handler(s).ServeHTTP(rec, r)
	var doc struct {
		Info map[string]any `json:"info"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil || doc.Info["description"] != "Order intake." {
		t.Fatalf("served info = %v, err=%v", doc.Info, err)
	}
}

func TestOpenAPIHugeMaxLength(t *testing.T) {
	huge := 1e30
	for _, typ := range []schema.FieldType{schema.String, schema.Text} {
		if prop := FieldToSchema(schema.Field{Name: "s", Type: typ, Min: &huge, Max: &huge}); prop["maxLength"] != math.MaxInt32 || prop["minLength"] != math.MaxInt32 {
			t.Errorf("%v: min=%v max=%v", typ, prop["minLength"], prop["maxLength"])
		}
	}
}

func TestPathParameterIsAlwaysRequired(t *testing.T) {
	op := NewOperation()
	op.AddParameter("id", "path", "", false, nil)
	if op.Parameters[0]["required"] != true {
		t.Fatal("path param must be required")
	}
}

func TestZeroOperationAcceptsResponses(t *testing.T) {
	var op Operation
	op.AddResponse(200, "OK", nil)
	if op.Responses[200]["description"] != "OK" {
		t.Fatal("response missing")
	}
}

func TestSecurityScopesSnapshot(t *testing.T) {
	scopes := []string{"read"}
	req := securityRequirement("oauth", scopes)
	scopes[0] = "write"
	if got := req["oauth"][0]; got != "read" {
		t.Fatalf("scope changed to %q", got)
	}
}

func TestTextSchemaIncludesPattern(t *testing.T) {
	if got := FieldToSchema(schema.Field{Type: schema.Text, Pattern: "^ok$"}); got["pattern"] != "^ok$" {
		t.Fatal(got)
	}
}

func TestWireAliasesInOpenAPISchema(t *testing.T) {
	got := FieldsToSchema([]schema.Field{{Name: "db_name", WireName: "name", Required: true}})
	if _, ok := got["properties"].(map[string]any)["name"]; !ok {
		t.Fatal(got)
	}
}

func TestEnumSchemaOwnsValues(t *testing.T) {
	v := []string{"a"}
	p := FieldToSchema(schema.Field{Type: schema.Enum, Values: v})
	p["enum"].([]string)[0] = "b"
	if v[0] != "a" {
		t.Fatal("schema mutated source")
	}
}

func checkFieldAgreesWithJSONSchema(t *testing.T, ft schema.FieldType) {
	t.Helper()
	lo, hi := 2.5, 9.5
	f := schema.Field{Name: "f", Type: ft, Min: &lo, Max: &hi, Values: []string{"a", "b"}, Default: "a", To: "t", Many: true}
	if ft == schema.String || ft == schema.Text {
		f.Pattern = "^a+$"
	}
	oa := FieldToSchema(f)
	js := schema.JSONSchema([]schema.Field{f})["properties"].(map[string]any)["f"].(map[string]any)
	keys := []string{"type", "minLength", "maxLength", "minimum", "maximum", "enum", "default", "x-relation", "x-many"}
	if ft != schema.UUID {
		keys = append(keys, "pattern")
	}
	if ft != schema.Relation && ft != schema.File {
		keys = append(keys, "format")
	}
	for _, k := range keys {
		if !reflect.DeepEqual(oa[k], js[k]) {
			t.Errorf("type %d: %s = %v in OpenAPI, %v in JSONSchema", ft, k, oa[k], js[k])
		}
	}
}

func TestSweepOpenAPIFieldSchemaAgreesWithJSONSchema(t *testing.T) {
	for ft := schema.String; ft <= schema.File; ft++ {
		checkFieldAgreesWithJSONSchema(t, ft)
	}
	for _, values := range [][]string{nil, {}} {
		f := schema.Field{Name: "f", Type: schema.Enum, Values: values}
		oa := FieldToSchema(f)
		js := schema.JSONSchema([]schema.Field{f})["properties"].(map[string]any)["f"].(map[string]any)
		if _, inOA := oa["enum"]; inOA {
			t.Errorf("OpenAPI enum = %v, want none", oa["enum"])
		}
		if _, inJS := js["enum"]; inJS {
			t.Errorf("JSONSchema enum = %v, want none", js["enum"])
		}
	}
}
