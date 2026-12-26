package entity

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/core/upload"
)

func expectDefinePanic(t *testing.T, wantSubstr string, config EntityConfig) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("Define did not panic (want %q)", wantSubstr)
		}
		if msg, ok := r.(string); !ok || !strings.Contains(msg, wantSubstr) {
			t.Fatalf("panic = %v, want substring %q", r, wantSubstr)
		}
	}()
	Define("bad", config)
}

func validateFields(t *testing.T, fields ...schema.Field) error {
	t.Helper()
	return Define("things", EntityConfig{Fields: fields}).Validate()
}

func readScopeFields() []schema.Field {
	return []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "status", Type: schema.String},
		{Name: "secret_code", Type: schema.String, Hidden: true},
	}
}

func TestCrossOwnerReadRequiresOwnerField(t *testing.T) {
	expectDefinePanic(t, "CrossOwnerRead", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Scope:  &ScopeConfig{CrossOwnerRead: "things:read:all"},
	})
}

func TestCrossOwnerReadWithOwnerFieldOK(t *testing.T) {
	e := Define("tickets", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "user_id", Type: schema.String, Hidden: true}},
		Scope:  &ScopeConfig{OwnerField: "user_id", CrossOwnerRead: "tickets:read:all"},
	})
	if e.Config.Scope.CrossOwnerRead != "tickets:read:all" {
		t.Fatalf("CrossOwnerRead = %q", e.Config.Scope.CrossOwnerRead)
	}
}

func TestSearchFieldsUnknownColumnPanics(t *testing.T) {
	expectDefinePanic(t, "not a declared field", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}}, SearchFields: []string{"body"},
	})
}

func TestSearchFieldsHiddenColumnPanics(t *testing.T) {
	expectDefinePanic(t, "Hidden", EntityConfig{
		Fields: []schema.Field{{Name: "secret", Type: schema.String, Hidden: true}}, SearchFields: []string{"secret"},
	})
}

func TestSearchFieldsNonTextColumnPanics(t *testing.T) {
	expectDefinePanic(t, "must be String or Text", EntityConfig{
		Fields: []schema.Field{{Name: "weight", Type: schema.Float}}, SearchFields: []string{"weight"},
	})
}

func TestSearchFieldsValidColumnsOK(t *testing.T) {
	e := Define("posts", EntityConfig{
		Fields:       []schema.Field{{Name: "title", Type: schema.String}, {Name: "body", Type: schema.Text}},
		SearchFields: []string{"title", "body"},
	})
	if len(e.Config.SearchFields) != 2 {
		t.Fatalf("SearchFields = %v", e.Config.SearchFields)
	}
}

func TestValidateRelationFieldRequiresTo(t *testing.T) {
	e := Define("posts", EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "author", Type: schema.Relation}}})
	if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "must specify To") {
		t.Fatalf("want relation-To error, got: %v", err)
	}
	ok := Define("posts", EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "author", Type: schema.Relation, To: "users"}}})
	if err := ok.Validate(); err != nil {
		t.Fatalf("Relation field with To rejected: %v", err)
	}
}

func TestValidateRejectsMalformedDefaults(t *testing.T) {
	for _, c := range []struct {
		name  string
		field schema.Field
		want  string
	}{
		{"json default that is not JSON", schema.Field{Name: "flags", Type: schema.JSON, Default: "draft"}, "must be valid JSON"},
		{"enum default outside Values", schema.Field{Name: "flags", Type: schema.Enum, Values: []string{"draft", "published"}, Default: "archived"}, "must be one of"},
		{"required string defaulted to empty", schema.Field{Name: "flags", Type: schema.String, Required: true, Default: ""}, "is required"},
		{"int default out of range", schema.Field{Name: "flags", Type: schema.Int, Max: new(float64(10)), Default: 99}, "must be at most"},
		{"string default violating Pattern", schema.Field{Name: "flags", Type: schema.String, Pattern: "^[a-z]+$", Default: "NOPE"}, "must match pattern"},
		{"timestamp default that is not RFC 3339", schema.Field{Name: "flags", Type: schema.Timestamp, Default: "yesterday"}, "must be a valid RFC 3339 timestamp"},
		{"uuid default that is not a uuid", schema.Field{Name: "flags", Type: schema.UUID, Default: "nope"}, "must be a valid UUID"},
		{"decimal default that is not a number", schema.Field{Name: "flags", Type: schema.Decimal, Default: "abc"}, "must be a valid decimal number"},
		{"decimal default below Min", schema.Field{Name: "flags", Type: schema.Decimal, Min: new(float64(0)), Default: -1}, "must be at least"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := validateFields(t, c.field)
			if err == nil {
				t.Fatalf("Validate() accepted bad Default %#v", c.field.Default)
			}
			msg := err.Error()
			if !strings.Contains(msg, `"flags"`) || !strings.Contains(msg, c.want) || !strings.Contains(msg, "Default") {
				t.Errorf("error = %q, want flags + Default + %q", msg, c.want)
			}
		})
	}
}

func TestValidateAcceptsWorkingDefaults(t *testing.T) {
	for _, c := range []struct {
		name  string
		field schema.Field
	}{
		{"enum in Values", schema.Field{Name: "status", Type: schema.Enum, Values: []string{"draft", "published"}, Default: "draft"}},
		{"string", schema.Field{Name: "status", Type: schema.String, Default: "draft"}},
		{"int zero on a required field", schema.Field{Name: "stock", Type: schema.Int, Required: true, Min: new(float64(0)), Default: 0}},
		{"bool literal", schema.Field{Name: "active", Type: schema.Bool, Default: true}},
		{"bool as string", schema.Field{Name: "active", Type: schema.Bool, Default: "false"}},
		{"float", schema.Field{Name: "ratio", Type: schema.Float, Min: new(float64(0)), Default: 0}},
		{"decimal as string", schema.Field{Name: "mrr", Type: schema.Decimal, Min: new(float64(0)), Default: "0"}},
		{"decimal as int", schema.Field{Name: "tax", Type: schema.Decimal, Min: new(float64(0)), Default: 0}},
		{"decimal as float", schema.Field{Name: "tax", Type: schema.Decimal, Min: new(float64(0)), Default: 1.5}},
		{"json as map", schema.Field{Name: "flags", Type: schema.JSON, Default: map[string]any{"a": 1}}},
		{"json as slice", schema.Field{Name: "flags", Type: schema.JSON, Default: []any{"a"}}},
		{"json as JSON text", schema.Field{Name: "flags", Type: schema.JSON, Default: `{"a":1}`}},
		{"timestamp as RFC 3339", schema.Field{Name: "at", Type: schema.Timestamp, Default: "2026-01-02T15:04:05Z"}},
		{"timestamp as time.Time", schema.Field{Name: "at", Type: schema.Timestamp, Default: time.Unix(0, 0).UTC()}},
		{"date as time.Time", schema.Field{Name: "on", Type: schema.Date, Default: time.Unix(0, 0).UTC()}},
		{"text", schema.Field{Name: "body", Type: schema.Text, Default: ""}},
		{"relation", schema.Field{Name: "author_id", Type: schema.Relation, To: "users", Default: "sys"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := validateFields(t, c.field); err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}
}

func TestValidateSkipsAutoGeneratedDefaults(t *testing.T) {
	if err := validateFields(t, schema.Field{Name: "code", Type: schema.UUID, AutoGenerate: schema.AutoUUID, Default: "not-a-uuid"}); err != nil {
		t.Fatalf("Validate() = %v, want nil", err)
	}
}

func TestCursorFieldHiddenPanics(t *testing.T) {
	expectDefinePanic(t, `cursor field "internal_key" is Hidden`, EntityConfig{
		Fields:     []schema.Field{{Name: "title", Type: schema.String}, {Name: "internal_key", Type: schema.String, Hidden: true}},
		Pagination: &PaginationConfig{CursorField: "internal_key"},
	})
}

func TestCursorFieldNoQueryPanics(t *testing.T) {
	expectDefinePanic(t, `cursor field "slug" is NoQuery`, EntityConfig{
		Fields:     []schema.Field{{Name: "title", Type: schema.String}, {Name: "slug", Type: schema.String, NoQuery: true}},
		Pagination: &PaginationConfig{CursorField: "slug"},
	})
}

func TestCursorDefaultKeysetNoQueryPanics(t *testing.T) {
	expectDefinePanic(t, `cursor field "id" is NoQuery`, EntityConfig{
		Fields: []schema.Field{{Name: "id", Type: schema.String, NoQuery: true}, {Name: "title", Type: schema.String}},
	})
}

func TestCursorCompositeTiebreakNoQueryPanics(t *testing.T) {
	expectDefinePanic(t, `cursor field "id" is NoQuery`, EntityConfig{
		Fields:     []schema.Field{{Name: "id", Type: schema.String, NoQuery: true}, {Name: "title", Type: schema.String}, {Name: "created_at", Type: schema.Timestamp}},
		Pagination: &PaginationConfig{CursorFields: []string{"created_at"}},
	})
}

func TestCursorCompositeMemberHiddenPanics(t *testing.T) {
	expectDefinePanic(t, `cursor field "votes" is Hidden`, EntityConfig{
		Fields:     []schema.Field{{Name: "votes", Type: schema.Int, Hidden: true}, {Name: "title", Type: schema.String}},
		Pagination: &PaginationConfig{CursorFields: []string{"votes"}},
	})
}

func TestCursorCleanColumnsDefine(t *testing.T) {
	e := Define("posts", EntityConfig{
		Fields:     []schema.Field{{Name: "title", Type: schema.String}, {Name: "created_at", Type: schema.Timestamp, Required: true}},
		Pagination: &PaginationConfig{CursorFields: []string{"created_at"}},
	})
	if e.Config.Pagination.CursorFields[0] != "created_at" {
		t.Fatalf("CursorFields = %v", e.Config.Pagination.CursorFields)
	}
}

func TestCursorNullableColumnPanics(t *testing.T) {
	expectDefinePanic(t, `cursor field "published_at" can hold NULL`, EntityConfig{
		Fields:     []schema.Field{{Name: "title", Type: schema.String}, {Name: "published_at", Type: schema.Timestamp}},
		Pagination: &PaginationConfig{CursorFields: []string{"published_at"}},
	})
	expectDefinePanic(t, `cursor field "rank" can hold NULL`, EntityConfig{
		Fields: []schema.Field{{Name: "rank", Type: schema.Int}}, Pagination: &PaginationConfig{CursorField: "rank"},
	})
}

func TestCursorNonNullColumnsDefine(t *testing.T) {
	for _, cfg := range []EntityConfig{
		{Fields: []schema.Field{{Name: "rank", Type: schema.Int, Required: true}}, Pagination: &PaginationConfig{CursorField: "rank"}},
		{Fields: []schema.Field{{Name: "title", Type: schema.String}}, Pagination: &PaginationConfig{CursorFields: []string{"created_at", "id"}}},
		{Fields: []schema.Field{{Name: "title", Type: schema.String}}, Pagination: &PaginationConfig{CursorField: "id"}},
		{PrimaryKey: []string{"code"}, Fields: []schema.Field{{Name: "code", Type: schema.String}, {Name: "title", Type: schema.String}}, Pagination: &PaginationConfig{CursorField: "code"}},
	} {
		Define("ok", cfg)
	}
}

func TestCursorRejectsJSONColumns(t *testing.T) {
	for _, tc := range []struct {
		name string
		page PaginationConfig
	}{
		{"single", PaginationConfig{CursorField: "metadata"}},
		{"composite", PaginationConfig{CursorFields: []string{"created_at", "metadata"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectDefinePanic(t, `cursor field "metadata" is JSON`, EntityConfig{
				Fields: []schema.Field{{Name: "metadata", Type: schema.JSON, Required: true}}, Pagination: &tc.page,
			})
		})
	}
}

func TestCursorFieldUndeclaredPanics(t *testing.T) {
	expectDefinePanic(t, "is not a declared field", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}}, Pagination: &PaginationConfig{CursorField: "createdat"},
	})
}

func TestCursorCompositeMemberUndeclaredPanics(t *testing.T) {
	expectDefinePanic(t, "is not a declared field", EntityConfig{
		Fields:     []schema.Field{{Name: "title", Type: schema.String}, {Name: "created_at", Type: schema.Timestamp}},
		Pagination: &PaginationConfig{CursorFields: []string{"created_at", "postioned_at"}},
	})
}

func TestCursorFieldHiddenKeyPanics(t *testing.T) {
	expectDefinePanic(t, `cursor field "id" is Hidden`, EntityConfig{
		Fields:     []schema.Field{{Name: "id", Type: schema.String, Hidden: true}, {Name: "name", Type: schema.String, Required: true}},
		Pagination: &PaginationConfig{CursorField: "name"},
	})
}

func TestCursorFieldsListedTwicePanics(t *testing.T) {
	expectDefinePanic(t, "is listed twice", EntityConfig{
		Fields: []schema.Field{{Name: "body", Type: schema.Text, Required: true}}, Pagination: &PaginationConfig{CursorFields: []string{"body", "body"}},
	})
}

func TestDefine_InjectsUndeclaredOwnerField(t *testing.T) {
	e := Define("logs", EntityConfig{
		Fields: []schema.Field{{Name: "notes", Type: schema.String}},
		Scope:  &ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false))
	var owner *schema.Field
	for i := range e.Config.Fields {
		if e.Config.Fields[i].Name == "user_id" {
			owner = &e.Config.Fields[i]
			break
		}
	}
	if owner == nil || owner.Type != schema.String || !owner.Hidden || !owner.ReadOnly || owner.AutoGenerate != schema.AutoNone {
		t.Fatalf("injected owner = %+v", owner)
	}
}

func TestDefine_DeclaredOwnerFieldLeftUntouched(t *testing.T) {
	e := Define("logs", EntityConfig{
		Fields: []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "notes", Type: schema.String}},
		Scope:  &ScopeConfig{OwnerField: "user_id"},
	}.WithTimestamps(false))
	count := 0
	for _, f := range e.Config.Fields {
		if f.Name == "user_id" {
			count++
			if f.Hidden || f.ReadOnly {
				t.Errorf("declared owner field mutated: %+v", f)
			}
		}
	}
	if count != 1 {
		t.Fatalf("user_id appears %d times", count)
	}
}

func TestDefine_RejectsUnsafeOwnerField(t *testing.T) {
	expectDefinePanic(t, "not a valid SQL identifier", EntityConfig{
		Fields: []schema.Field{{Name: "id", Type: schema.String}},
		Scope:  &ScopeConfig{OwnerField: `user_id"; DROP TABLE notes--`},
	})
}

func TestReadScopeUnknownColumnPanics(t *testing.T) {
	expectDefinePanic(t, "not a declared field", EntityConfig{
		Fields: readScopeFields(), Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "stauts", Value: "published"}}}},
	})
}

func TestReadScopeHiddenColumnPanics(t *testing.T) {
	expectDefinePanic(t, "Hidden", EntityConfig{
		Fields: readScopeFields(), Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "secret_code", Value: "x"}}}},
	})
}

func TestReadScopeBadOpPanics(t *testing.T) {
	expectDefinePanic(t, "must be one of eq, neq, in, not_in", EntityConfig{
		Fields: readScopeFields(), Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "status", Op: "like", Value: "pub%"}}}},
	})
}

func TestReadScopeInWithoutValuesPanics(t *testing.T) {
	expectDefinePanic(t, "requires a non-empty Values", EntityConfig{
		Fields: readScopeFields(), Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "status", Op: "in"}}}},
	})
}

func TestReadScopeEqWithValuesPanics(t *testing.T) {
	expectDefinePanic(t, "must leave Values empty", EntityConfig{
		Fields: readScopeFields(), Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "status", Op: "eq", Value: "published", Values: []string{"x"}}}}},
	})
}

func TestReadScopeValidDeclarationOK(t *testing.T) {
	e := Define("posts", EntityConfig{
		Fields: readScopeFields(),
		Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{
			{Field: "status", Op: "in", Values: []string{"published", "archived"}},
			{Field: "title", Op: "neq", Value: "untitled"},
		}}},
	})
	if len(e.Config.Exposure.ReadScope.Filter) != 2 {
		t.Fatalf("Filter = %+v", e.Config.Exposure.ReadScope.Filter)
	}
}

func TestReadScopeEmptyOpMeansEq(t *testing.T) {
	e := Define("posts", EntityConfig{
		Fields:   readScopeFields(),
		Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "status", Value: "published"}}}},
	})
	if e.Config.Exposure.ReadScope.Filter[0].Field != "status" {
		t.Fatalf("Filter[0] = %+v", e.Config.Exposure.ReadScope.Filter[0])
	}
}

func TestReadScopePanicNamesField(t *testing.T) {
	expectDefinePanic(t, `"stauts"`, EntityConfig{
		Fields: readScopeFields(), Exposure: &ExposureConfig{ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "stauts", Value: "published"}}}},
	})
}

func TestReadScopeRefusesTwoInPredicatesOnOneField(t *testing.T) {
	expectDefinePanic(t, "status", EntityConfig{
		Fields: []schema.Field{{Name: "status", Type: schema.String}},
		Exposure: &ExposureConfig{Public: true, ReadScope: &ReadScopeConfig{Filter: []RowPredicate{
			{Field: "status", Op: "in", Values: []string{"draft"}},
			{Field: "status", Op: "in", Values: []string{"published"}},
		}}},
	}.WithTimestamps(false))
}

func TestReadScopeAllowsLegitimateSameFieldCombinations(t *testing.T) {
	for name, preds := range map[string][]RowPredicate{
		"two not_in on one field":    {{Field: "status", Op: "not_in", Values: []string{"draft"}}, {Field: "status", Op: "not_in", Values: []string{"archived"}}},
		"in plus neq on one field":   {{Field: "status", Op: "in", Values: []string{"draft", "published"}}, {Field: "status", Op: "neq", Value: "draft"}},
		"in on two different fields": {{Field: "status", Op: "in", Values: []string{"published"}}, {Field: "kind", Op: "in", Values: []string{"post"}}},
	} {
		t.Run(name, func(t *testing.T) {
			Define("notes_"+name, EntityConfig{
				Fields:   []schema.Field{{Name: "status", Type: schema.String}, {Name: "kind", Type: schema.String}},
				Exposure: &ExposureConfig{Public: true, ReadScope: &ReadScopeConfig{Filter: preds}},
			}.WithTimestamps(false))
		})
	}
}

func TestFlatReadScopeSurvivesDecoding(t *testing.T) {
	var d EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"posts","crud":true,"read_scope":{"unrestricted":"content:review","filter":[{"field":"status","op":"eq","value":"published"}]},"fields":[{"name":"status","type":"string"}]}`), &d); err != nil {
		t.Fatal(err)
	}
	if d.Exposure == nil || d.Exposure.ReadScope == nil || d.Exposure.ReadScope.Unrestricted != "content:review" || len(d.Exposure.ReadScope.Filter) != 1 {
		t.Fatalf("unexpected ReadScope: %+v", d.Exposure)
	}
	if f := d.Exposure.ReadScope.Filter[0]; f.Field != "status" || f.Value != "published" {
		t.Errorf("predicate = %+v", f)
	}
	if cfg, err := d.Config(); err != nil || cfg.Exposure == nil || cfg.Exposure.ReadScope == nil || len(cfg.Exposure.ReadScope.Filter) != 1 {
		t.Errorf("Config lost read scope: %+v err=%v", cfg.Exposure, err)
	}
}

func TestGroupedReadScopeAndConflictDetection(t *testing.T) {
	var g EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"posts","exposure":{"crud":true,"read_scope":{"filter":[{"field":"status","value":"published"}]}},"fields":[{"name":"status","type":"string"}]}`), &g); err != nil || g.Exposure == nil || g.Exposure.ReadScope == nil {
		t.Fatalf("grouped read scope: %+v err=%v", g.Exposure, err)
	}
	var b EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"posts","read_scope":{"filter":[{"field":"status","value":"published"}]},"exposure":{"read_scope":{"filter":[{"field":"status","value":"draft"}]}},"fields":[{"name":"status","type":"string"}]}`), &b); err == nil {
		t.Errorf("flat+grouped conflict accepted: %+v", b.Exposure.ReadScope)
	}
}

func TestReadScopeRefusesStrayValueOnIn(t *testing.T) {
	for _, op := range []string{"in", "not_in"} {
		t.Run(op, func(t *testing.T) {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(fmt.Sprint(r), "stray") {
					t.Fatalf("op %q panic = %v, want stray", op, r)
				}
			}()
			Define("notes_stray_"+op, EntityConfig{
				Fields:   []schema.Field{{Name: "status", Type: schema.String}},
				Exposure: &ExposureConfig{Public: true, ReadScope: &ReadScopeConfig{Filter: []RowPredicate{{Field: "status", Op: op, Value: "stray", Values: []string{"published"}}}}},
			}.WithTimestamps(false))
		})
	}
}

func TestValidateDefaultsMatchesBoot(t *testing.T) {
	ok := []schema.Field{
		{Name: "status", Type: schema.Enum, Values: []string{"draft", "live"}, Default: "draft"},
		{Name: "n", Type: schema.Int, Default: "5"},
		{Name: "price", Type: schema.Decimal, Default: "0"},
		{Name: "on", Type: schema.Bool, Default: "true"},
	}
	if err := ValidateDefaults("things", EntityConfig{Fields: ok}); err != nil {
		t.Fatalf("good defaults refused: %v", err)
	}
	for _, tc := range []struct {
		field schema.Field
		want  string
	}{
		{schema.Field{Name: "status", Type: schema.Enum, Values: []string{"draft", "live"}, Default: "shipped"}, "must be one of"},
		{schema.Field{Name: "n", Type: schema.Int, Default: "notanumber"}, "integer"},
		{schema.Field{Name: "on", Type: schema.Bool, Default: "maybe"}, `"on"`},
		{schema.Field{Name: "name", Type: schema.String, Required: true, Default: ""}, "required"},
	} {
		err := ValidateDefaults("things", EntityConfig{Fields: []schema.Field{tc.field}})
		if err == nil || !strings.Contains(err.Error(), "invalid Default") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.field.Name, err, tc.want)
		}
		if Define("things", EntityConfig{Fields: []schema.Field{tc.field}}).Validate() == nil {
			t.Errorf("%s: Validate accepts what ValidateDefaults refuses", tc.field.Name)
		}
	}
}

func TestValidateRefusesUnwritableUploadSegments(t *testing.T) {
	for _, tc := range []struct {
		name, entity, field string
		fieldType           schema.FieldType
		wantErr             bool
	}{
		{"plain", "posts", "cover", schema.Image, false},
		{"reserved entity", "aux", "cover", schema.Image, true},
		{"reserved entity with dot", "con.d", "doc", schema.File, true},
		{"reserved field", "posts", "nul", schema.File, true},
		{"reserved field upper", "posts", "COM1", schema.Image, true},
		{"entity ends in a dot", "posts.", "doc", schema.File, true},
		{"entity with colon", "a:b", "doc", schema.File, true},
		{"reserved names without a file field", "aux", "con", schema.String, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Define(tc.entity, EntityConfig{Table: "t", Fields: []schema.Field{{Name: tc.field, Type: tc.fieldType}}}).Validate()
			if (err != nil) != tc.wantErr || (err != nil && !errors.Is(err, upload.ErrInvalidKey)) {
				t.Fatalf("Validate() = %v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateDisplayMatchesBoot(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String, Required: true},
		{Name: "status", Type: schema.Enum, Values: []string{"a", "b"}},
		{Name: "secret", Type: schema.String, Hidden: true},
	}
	good := &DisplayConfig{TitleFields: []string{"title"}, Facets: []string{"status"}, Columns: []string{"title", "created_at"}}
	if err := ValidateDisplay("memos", EntityConfig{Fields: fields, Display: good}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDisplay("memos", EntityConfig{Fields: fields}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		d    *DisplayConfig
		want string
	}{
		{&DisplayConfig{TitleFields: []string{"missing_field"}}, `title_fields[0] names field "missing_field"`},
		{&DisplayConfig{Facets: []string{"title"}}, "must be an Enum, Bool or Relation"},
		{&DisplayConfig{Columns: []string{"secret"}}, "Hidden"},
		{&DisplayConfig{Views: []ListView{{Key: "Bad.Key"}}}, "lowercase slug"},
	} {
		if err := ValidateDisplay("memos", EntityConfig{Fields: fields, Display: tc.d}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("got %v, want %q", err, tc.want)
		}
		if Define("memos", EntityConfig{Fields: fields, Display: tc.d}).Validate() == nil {
			t.Errorf("Validate accepts what ValidateDisplay refuses")
		}
	}
}

func TestValidate_RejectsWireKeyCollision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields []schema.Field
		want   string
	}{
		{"WireName collides with literal Name", []schema.Field{{Name: "author_id", Type: schema.String, WireName: "writer"}, {Name: "writer", Type: schema.String}}, "writer"},
		{"two WireNames collide", []schema.Field{{Name: "a_col", Type: schema.String, WireName: "shared"}, {Name: "b_col", Type: schema.String, WireName: "shared"}}, "shared"},
		{"WireName collides with hidden field", []schema.Field{{Name: "secret", Type: schema.String, Hidden: true}, {Name: "public_col", Type: schema.String, WireName: "secret"}}, "secret"},
		{"WireName collides with camelCase", []schema.Field{{Name: "author_id", Type: schema.String}, {Name: "shadow", Type: schema.String, WireName: "authorId"}}, "authorId"},
		{"WireName is renamed column Name", []schema.Field{{Name: "body_text", Type: schema.String, WireName: "content"}, {Name: "content", Type: schema.String, WireName: "summary"}}, "content"},
		{"renamed column Name is later WireName", []schema.Field{{Name: "content", Type: schema.String, WireName: "summary"}, {Name: "body_text", Type: schema.String, WireName: "content"}}, "content"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Define("posts", EntityConfig{Table: "posts", Fields: tc.fields}.WithTimestamps(false)).Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidate_AllowsDistinctWireKeys(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields []schema.Field
	}{
		{"no WireNames", []schema.Field{{Name: "title", Type: schema.String}, {Name: "body", Type: schema.String}}},
		{"distinct WireNames", []schema.Field{{Name: "author_id", Type: schema.String, WireName: "writer"}, {Name: "editor_id", Type: schema.String, WireName: "editor"}}},
		{"alias own name", []schema.Field{{Name: "title", Type: schema.String, WireName: "title"}, {Name: "body", Type: schema.String}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := Define("posts", EntityConfig{Table: "posts", Fields: tc.fields}.WithTimestamps(false)).Validate(); err != nil {
				t.Fatalf("legitimate config rejected: %v", err)
			}
		})
	}
}

func TestEnumNeedsValues(t *testing.T) {
	for _, required := range []bool{false, true} {
		for _, values := range [][]string{nil, {}, {"draft"}} {
			err := validateFields(t, schema.Field{Name: "stage", Type: schema.Enum, Required: required, Values: values})
			if len(values) > 0 {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "stage") || !strings.Contains(err.Error(), "Values") {
				t.Fatalf("empty enum validation = %v", err)
			}
		}
	}
}

func TestDeclarationConfigOwnsEnumValues(t *testing.T) {
	decl := EntityDeclaration{
		Name:   "articles",
		Fields: []FieldDeclaration{{Name: "stage", Type: "enum", Values: []string{"draft", "published"}, Default: "draft"}},
	}
	first, err := decl.Config()
	if err != nil {
		t.Fatal(err)
	}
	second, err := decl.Config()
	if err != nil {
		t.Fatal(err)
	}
	second.Fields[0].Values[0], second.Fields[0].Default = "pending", "pending"
	if err := Define("reviews", second).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := Define("articles", first).Validate(); err != nil {
		t.Fatalf("customizing reviews changed articles: %v", err)
	}
}

func TestEntityConfigResolvedGroupsAreCanonical(t *testing.T) {
	crud := false
	e := Define("tickets", EntityConfig{
		Fields:     []schema.Field{{Name: "tenant_key", Type: schema.String}},
		Scope:      &ScopeConfig{MultiTenant: true, TenantField: "tenant_key", SoftDelete: true, OwnerField: "user_id"},
		Pagination: &PaginationConfig{CursorFields: []string{"created_at", "id"}, MaxListLimit: 25},
		Exposure:   &ExposureConfig{CRUD: &crud, MCP: true, Access: AccessControl{Read: "tickets:read"}},
	})
	cfg := e.Config
	if cfg.Scope == nil || !cfg.Scope.MultiTenant || !cfg.Scope.SoftDelete || cfg.Scope.TenantField != "tenant_key" || cfg.Scope.OwnerField != "user_id" ||
		cfg.Pagination == nil || len(cfg.Pagination.CursorFields) != 2 || cfg.Pagination.MaxListLimit != 25 ||
		cfg.Exposure == nil || cfg.Exposure.CRUD == nil || *cfg.Exposure.CRUD || !cfg.Exposure.MCP || cfg.Exposure.Access.Read != "tickets:read" {
		t.Fatalf("resolved config mismatch: %+v", cfg)
	}
	zero := Define("empty", EntityConfig{})
	if zero.Config.Scope == nil || zero.Config.Pagination == nil || zero.Config.Exposure == nil {
		t.Fatalf("resolved groups nil: %+v", zero.Config)
	}
	typ := reflect.TypeFor[EntityConfig]()
	for _, removed := range []string{"SoftDelete", "MultiTenant", "TenantField", "CRUD", "MCP", "CursorField", "CursorFields", "MaxListLimit", "OwnerField", "CrossOwnerRead", "Access", "Public"} {
		if _, ok := typ.FieldByName(removed); ok {
			t.Errorf("EntityConfig still exposes %s", removed)
		}
	}
}

func TestEntityDeclarationAcceptsGroupedSubConfigs(t *testing.T) {
	crud := false
	cfg, err := (EntityDeclaration{
		Name: "notes", Fields: []FieldDeclaration{{Name: "title", Type: "string"}},
		Scope: &ScopeDeclaration{OwnerField: "user_id"}, Pagination: &PaginationDeclaration{CursorField: "created_at", MaxListLimit: 50},
		Exposure: &ExposureDeclaration{CRUD: &crud, Access: &AccessDeclaration{Create: "notes:create"}},
	}).Config()
	if err != nil {
		t.Fatal(err)
	}
	e := Define("notes", cfg)
	if e.Config.Scope.OwnerField != "user_id" || e.Config.Pagination.CursorField != "created_at" || e.Config.Pagination.MaxListLimit != 50 ||
		e.Config.Exposure.CRUD == nil || *e.Config.Exposure.CRUD || e.Config.Exposure.Access.Create != "notes:create" {
		t.Fatalf("grouped declaration not preserved: %+v", e.Config)
	}
}

func TestEntityDeclarationFlatJSONNormalizesImmediatelyToGroups(t *testing.T) {
	var d EntityDeclaration
	raw := `{"name":"tickets","soft_delete":true,"multi_tenant":true,"tenant_field":"account_id","owner_field":"user_id","cross_owner_read":"tickets:read:all","cursor_fields":["created_at","id"],"max_list_limit":25,"crud":false,"mcp":true,"public":false,"access":{"read":"tickets:read"},"fields":[{"name":"title","type":"string"}]}`
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	if d.Scope == nil || !d.Scope.SoftDelete || !d.Scope.MultiTenant || d.Scope.TenantField != "account_id" || d.Scope.OwnerField != "user_id" || d.Scope.CrossOwnerRead != "tickets:read:all" ||
		d.Pagination == nil || len(d.Pagination.CursorFields) != 2 || d.Pagination.MaxListLimit != 25 ||
		d.Exposure == nil || d.Exposure.CRUD == nil || *d.Exposure.CRUD || !d.Exposure.MCP || d.Exposure.Public || d.Exposure.Access == nil || d.Exposure.Access.Read != "tickets:read" {
		t.Fatalf("flat json did not normalize: %+v", d)
	}
}

func TestDeclarationKeepsBigIntegers(t *testing.T) {
	var d EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"cards","fields":[{"name":"n","type":"int","default":9007199254740993},{"name":"m","type":"int","default":3}],"properties":{"seq":9007199254740993}}`), &d); err != nil {
		t.Fatal(err)
	}
	cfg, err := d.Config()
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal([]any{cfg.Fields[0].Default, cfg.Properties})
	if err != nil || string(got) != `[9007199254740993,{"seq":9007199254740993}]` {
		t.Fatalf("got=%s err=%v", got, err)
	}
	if def, ok := cfg.Fields[1].Default.(float64); !ok || def != 3 {
		t.Fatalf("ordinary default = %#v", cfg.Fields[1].Default)
	}
}

func TestEntityDeclarationRejectsConflictingFlatAndGroupedJSON(t *testing.T) {
	for name, pair := range map[string]string{
		"soft delete":      `"soft_delete":true,"scope":{"soft_delete":false}`,
		"multi tenant":     `"multi_tenant":true,"scope":{"multi_tenant":false}`,
		"tenant field":     `"tenant_field":"tenant_id","scope":{"tenant_field":"account_id"}`,
		"owner field":      `"owner_field":"user_id","scope":{"owner_field":"account_id"}`,
		"cross owner read": `"cross_owner_read":"read:a","scope":{"cross_owner_read":"read:b"}`,
		"cursor field":     `"cursor_field":"id","pagination":{"cursor_field":"created_at"}`,
		"cursor fields":    `"cursor_fields":["id"],"pagination":{"cursor_fields":["created_at","id"]}`,
		"max list limit":   `"max_list_limit":10,"pagination":{"max_list_limit":20}`,
		"crud":             `"crud":true,"exposure":{"crud":false}`,
		"mcp":              `"mcp":true,"exposure":{"mcp":false}`,
		"public":           `"public":true,"exposure":{"public":false}`,
		"access":           `"access":{"read":"read:a"},"exposure":{"access":{"read":"read:b"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			var d EntityDeclaration
			if err := json.Unmarshal([]byte(`{"name":"tickets","fields":[{"name":"title","type":"string"}],`+pair+`}`), &d); err == nil || !strings.Contains(err.Error(), "conflicting") {
				t.Fatalf("err = %v, want conflicting", err)
			}
		})
	}
}

func TestEntityConfigTimestampsUsesPointerTriState(t *testing.T) {
	field, ok := reflect.TypeFor[EntityConfig]().FieldByName("Timestamps")
	if !ok || field.Type.Kind() != reflect.Pointer || field.Type.Elem().Kind() != reflect.Bool {
		t.Fatalf("Timestamps field ok=%v type=%v", ok, field.Type)
	}
}

func TestDeclarationFlatKeysFillTheirGroup(t *testing.T) {
	for _, tc := range []struct {
		key, flat, other, group string
		set                     func(d EntityDeclaration) bool
	}{
		{"soft_delete", `true`, `false`, "scope", func(d EntityDeclaration) bool { return d.Scope.SoftDelete }},
		{"multi_tenant", `true`, `false`, "scope", func(d EntityDeclaration) bool { return d.Scope.MultiTenant }},
		{"tenant_field", `"t"`, `"u"`, "scope", func(d EntityDeclaration) bool { return d.Scope.TenantField == "t" }},
		{"owner_field", `"o"`, `"u"`, "scope", func(d EntityDeclaration) bool { return d.Scope.OwnerField == "o" }},
		{"cross_owner_read", `"r"`, `"u"`, "scope", func(d EntityDeclaration) bool { return d.Scope.CrossOwnerRead == "r" }},
		{"cursor_field", `"c"`, `"u"`, "pagination", func(d EntityDeclaration) bool { return d.Pagination.CursorField == "c" }},
		{"cursor_fields", `["c"]`, `["u"]`, "pagination", func(d EntityDeclaration) bool { return len(d.Pagination.CursorFields) == 1 }},
		{"max_list_limit", `7`, `8`, "pagination", func(d EntityDeclaration) bool { return d.Pagination.MaxListLimit == 7 }},
		{"crud", `true`, `false`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.CRUD != nil && *d.Exposure.CRUD }},
		{"mcp", `true`, `false`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.MCP }},
		{"public", `true`, `false`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.Public }},
		{"access", `{"read":"r"}`, `{"read":"u"}`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.Access != nil }},
		{"read_scope", `{"unrestricted":"a"}`, `{"unrestricted":"b"}`, "exposure", func(d EntityDeclaration) bool { return d.Exposure.ReadScope != nil }},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var d EntityDeclaration
			if err := json.Unmarshal([]byte(`{"name":"n","`+tc.key+`":`+tc.flat+`}`), &d); err != nil || !tc.set(d) {
				t.Fatalf("flat %s: err=%v d=%+v", tc.key, err, d)
			}
			if err := json.Unmarshal([]byte(`{"name":"n","`+tc.key+`":`+tc.flat+`,"`+tc.group+`":{"`+tc.key+`":`+tc.other+`}}`), &d); err == nil || !strings.Contains(err.Error(), tc.key+" and "+tc.group+"."+tc.key) {
				t.Fatalf("conflict: %v", err)
			}
		})
	}
	var d EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"n"}`), &d); err != nil || d.Scope != nil || d.Pagination != nil || d.Exposure != nil {
		t.Fatalf("no group keys: %+v, %v", d, err)
	}
}

func TestDeclarationConfigOwnsMetadataSlices(t *testing.T) {
	d := EntityDeclaration{
		Name: "articles",
		Fields: []FieldDeclaration{
			{Name: "title", Type: "string"},
			{Name: "stage", Type: "enum", Values: []string{"draft", "published"}},
		},
		Relations: []Relation{HasMany("comments", "comments", "article_id")},
		Endpoints: []Endpoint{{
			Method: "POST", Path: "{id}/publish",
			InputSchema:  []schema.Field{{Name: "audience", Type: schema.Enum, Values: []string{"all"}}},
			OutputSchema: []schema.Field{{Name: "result", Type: schema.Enum, Values: []string{"success"}}},
		}},
		SearchFields: []string{"title"},
		Indices:      []Index{{Name: "by_stage", Columns: []string{"stage"}}},
		Display:      &DisplayConfig{Form: &EntityForm{Main: []FormItem{{Row: []string{"title"}}}}},
		States:       &StatesConfig{Field: "stage", Initial: []string{"draft"}, Transitions: []Transition{{Key: "publish", From: []string{"draft"}, To: "published"}}},
	}
	cfg, err := d.Config()
	if err != nil {
		t.Fatal(err)
	}
	check := func(name string, source, converted *string) {
		t.Helper()
		want := *source
		*source = "changed"
		if *converted != want {
			t.Errorf("%s = %q, want %q", name, *converted, want)
		}
	}
	check("relation", &d.Relations[0].Name, &cfg.Relations[0].Name)
	check("foreign key", &d.Relations[0].ForeignKey[0], &cfg.Relations[0].ForeignKey[0])
	check("endpoint", &d.Endpoints[0].Path, &cfg.Endpoints[0].Path)
	check("input field", &d.Endpoints[0].InputSchema[0].Name, &cfg.Endpoints[0].InputSchema[0].Name)
	check("input enum", &d.Endpoints[0].InputSchema[0].Values[0], &cfg.Endpoints[0].InputSchema[0].Values[0])
	check("output field", &d.Endpoints[0].OutputSchema[0].Name, &cfg.Endpoints[0].OutputSchema[0].Name)
	check("output enum", &d.Endpoints[0].OutputSchema[0].Values[0], &cfg.Endpoints[0].OutputSchema[0].Values[0])
	check("search field", &d.SearchFields[0], &cfg.SearchFields[0])
	check("index", &d.Indices[0].Name, &cfg.Indices[0].Name)
	check("index column", &d.Indices[0].Columns[0], &cfg.Indices[0].Columns[0])
	check("form row", &d.Display.Form.Main[0].Row[0], &cfg.Display.Form.Main[0].Row[0])
	check("initial state", &d.States.Initial[0], &cfg.States.Initial[0])
	check("transition", &d.States.Transitions[0].From[0], &cfg.States.Transitions[0].From[0])
}

func TestEndpointWithInputSchemaEncodes(t *testing.T) {
	b, err := json.Marshal(Endpoint{Method: "POST", Path: "{id}/publish", Name: "publish", InputSchema: []schema.Field{{Name: "rank", Type: schema.Int, Required: true}}})
	if err != nil || !strings.Contains(string(b), `"inputSchema"`) {
		t.Fatalf("marshal: %s err=%v", b, err)
	}
}

func TestDeclarationWithEndpointSchemaRoundTrips(t *testing.T) {
	const src = `{"name":"posts","fields":[{"name":"title","type":"string"}],"endpoints":[{"method":"POST","path":"{id}/publish","inputSchema":[{"Name":"rank","Type":2,"Required":true}]}]}`
	var decl, again EntityDeclaration
	if err := json.Unmarshal([]byte(src), &decl); err != nil || len(decl.Endpoints) != 1 || len(decl.Endpoints[0].InputSchema) != 1 {
		t.Fatalf("decode: %+v err=%v", decl.Endpoints, err)
	}
	b, err := json.Marshal(decl)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &again); err != nil || len(again.Endpoints) != 1 || len(again.Endpoints[0].InputSchema) != 1 ||
		again.Endpoints[0].InputSchema[0].Name != "rank" || again.Endpoints[0].InputSchema[0].Type != schema.Int {
		t.Fatalf("round trip: %s err=%v", b, err)
	}
}

func TestFieldDeclarationPreservesNoQuery(t *testing.T) {
	if field, err := (FieldDeclaration{Name: "number", Type: "string", NoQuery: true}).Field(); err != nil || !field.NoQuery {
		t.Fatalf("Field() = %+v, %v", field, err)
	}
}

func TestFormItemUnknownKeyRefusalIsDeterministic(t *testing.T) {
	data := []byte(`{"k1":1,"k2":2,"k3":3,"k4":4}`)
	var fi FormItem
	first := json.Unmarshal(data, &fi)
	if first == nil {
		t.Fatal("unknown keys accepted")
	}
	for range 64 {
		var again FormItem
		if err := json.Unmarshal(data, &again); err == nil || err.Error() != first.Error() {
			t.Fatalf("refusal changed: %q then %v", first, err)
		}
	}
}
