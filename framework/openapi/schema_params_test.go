package openapi

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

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
