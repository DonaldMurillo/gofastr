package entity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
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

func relKind(t RelationType) string {
	return map[RelationType]string{RelHasOne: "has_one", RelHasMany: "has_many", RelManyToOne: "belongs_to", RelManyToMany: "many_to_many"}[t]
}

func TestHidesRelation(t *testing.T) {
	ent := Define("notes", EntityConfig{
		Fields: []schema.Field{
			{Name: "body", Type: schema.String},
			{Name: "audit_trail", Type: schema.String, Hidden: true},
			{Name: "editor_id", Type: schema.String, Hidden: true},
			{Name: "note_id", Type: schema.String, Hidden: true},
			{Name: "author_id", Type: schema.Relation, To: "users"},
			{Name: "owner_ref", Type: schema.Relation, To: "users", Hidden: true},
		},
	})
	for _, tc := range []struct {
		rel  Relation
		want bool
	}{
		{HasMany("audit_trail", "audits", "note_id"), true},
		{BelongsTo("editor", "users", "editor_id"), true},
		{BelongsTo("owner_ref", "users", "owner_ref"), true},
		{HasMany("replies", "replies", "note_id"), false},
		{HasOne("summary", "summaries", "editor_id"), false},
		{BelongsTo("author_id", "users", "author_id"), false},
	} {
		if got := ent.HidesRelation(tc.rel); got != tc.want {
			t.Errorf("HidesRelation(%s %q fk %v) = %v, want %v", relKind(tc.rel.Type), tc.rel.Name, tc.rel.ForeignKey, got, tc.want)
		}
	}
}

func TestHidesRelationBehindNoQueryKey(t *testing.T) {
	ent := Define("payments", EntityConfig{
		Fields: []schema.Field{
			{Name: "memo", Type: schema.String},
			{Name: "account_id", Type: schema.String, Mask: func(_ context.Context, v any) any { return "****" }},
			{Name: "payer_ref", Type: schema.Relation, To: "accounts", NoQuery: true},
			{Name: "region", Type: schema.String, NoQuery: true},
			{Name: "ledger_id", Type: schema.Relation, To: "ledgers"},
		},
	})
	for _, tc := range []struct {
		rel  Relation
		want bool
	}{
		{BelongsTo("account", "accounts", "account_id"), true},
		{BelongsTo("payer_ref", "accounts", "payer_ref"), true},
		{BelongsTo("route", "routes", "region", "ledger_id"), true},
		{BelongsTo("ledger_id", "ledgers", "ledger_id"), false},
		{HasMany("refunds", "refunds", "account_id"), false},
		{HasOne("receipt", "receipts", "payer_ref"), false},
		{HasMany("region", "regions", "payment_id"), false},
	} {
		if got := ent.HidesRelation(tc.rel); got != tc.want {
			t.Errorf("HidesRelation(%s %q fk %v) = %v, want %v", relKind(tc.rel.Type), tc.rel.Name, tc.rel.ForeignKey, got, tc.want)
		}
	}
}

func TestForeignKeyToPrefersAVisibleKey(t *testing.T) {
	note := func(relations ...Relation) *Entity {
		return Define("notes", EntityConfig{
			Fields:    []schema.Field{{Name: "reviewer_id", Type: schema.String, NoQuery: true}, {Name: "assignee_id", Type: schema.String}},
			Scope:     &ScopeConfig{OwnerField: "user_id"},
			Relations: relations,
		})
	}
	author, reviewer, assignee := BelongsTo("user", "users", "user_id"), BelongsTo("reviewer", "users", "reviewer_id"), BelongsTo("assignee", "users", "assignee_id")
	for _, tc := range []struct {
		relations []Relation
		want      []string
	}{
		{[]Relation{author, reviewer, assignee}, []string{"assignee_id"}},
		{[]Relation{assignee, author}, []string{"assignee_id"}},
		{[]Relation{author, reviewer}, []string{"user_id"}},
		{nil, nil},
	} {
		if got := note(tc.relations...).ForeignKeyTo("users"); !slices.Equal(got, tc.want) {
			t.Errorf("ForeignKeyTo(%v) = %v, want %v", tc.relations, got, tc.want)
		}
	}
}

func TestRelationHiddenOptsOut(t *testing.T) {
	ent := Define("users", EntityConfig{Fields: []schema.Field{{Name: "email", Type: schema.String}}})
	owned := HasMany("owned_notes", "notes", "owner_ref")
	if ent.HidesRelation(owned) {
		t.Fatal("has_many hidden by default")
	}
	owned.Hidden = true
	if !ent.HidesRelation(owned) {
		t.Fatal("Hidden relation not hidden")
	}
}

func TestRelationFieldDerivesBelongsTo(t *testing.T) {
	e := Define("posts", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}, {Name: "author", Type: schema.Relation, To: "users"}},
	})
	idx := slices.IndexFunc(e.Config.Relations, func(r Relation) bool { return r.Name == "author" })
	if idx < 0 {
		t.Fatalf("missing derived author relation: %+v", e.Config.Relations)
	}
	rel := e.Config.Relations[idx]
	if rel.Type != RelManyToOne || rel.Entity != "users" || !slices.Equal(rel.ForeignKey, []string{"author"}) {
		t.Fatalf("unexpected derived relation: %+v", rel)
	}
}

func TestRelationFieldDoesNotOverrideExplicitRelation(t *testing.T) {
	e := Define("posts", EntityConfig{
		Fields:    []schema.Field{{Name: "author_id", Type: schema.Relation, To: "users"}},
		Relations: []Relation{BelongsTo("author_id", "people", "author_id")},
	})
	count := 0
	for _, r := range e.Config.Relations {
		if r.Name == "author_id" {
			count++
			if r.Entity != "people" {
				t.Errorf("explicit relation overridden: %+v", r)
			}
		}
	}
	if count != 1 {
		t.Errorf("expected 1 relation, got %d", count)
	}
}

func checkRelationSliceOwnership(t *testing.T, length int) {
	t.Helper()
	shared := make([]Relation, length, 4)
	if length > 0 {
		shared[0] = BelongsTo("owner", "users", "owner_id", "owner_region")
	}
	define := func(name, target string) *Entity {
		return Define(name, EntityConfig{Fields: []schema.Field{{Name: target + "_id", Type: schema.Relation, To: target}}, Relations: shared})
	}
	first, second := define("first", "authors"), define("second", "teams")
	if first.Config.Relations[length].Entity != "authors" || second.Config.Relations[length].Entity != "teams" {
		t.Fatalf("derived relations share backing storage")
	}
	if length == 0 {
		return
	}
	shared[0].ForeignKey[0], shared[0].ForeignKey[1], shared[0].Entity = "mutated", "mutated_region", "changed"
	for _, ent := range []*Entity{first, second} {
		if ent.Config.Relations[0].Entity != "users" || !slices.Equal(ent.Config.Relations[0].ForeignKey, []string{"owner_id", "owner_region"}) {
			t.Fatal("caller mutation changed registered relation")
		}
	}
}

func TestDefineOwnsRelationSlices(t *testing.T) {
	for _, length := range []int{0, 1} {
		checkRelationSliceOwnership(t, length)
	}
}

func TestRelationNamesDoNotShadowScalars(t *testing.T) {
	for _, field := range []schema.Field{
		{Type: schema.String}, {Type: schema.Text}, {Type: schema.Int}, {Type: schema.JSON},
		{Type: schema.JSON, Hidden: true}, {Type: schema.UUID, AutoGenerate: schema.AutoUUID, Hidden: true},
	} {
		field.Name = "profile"
		for _, relation := range []Relation{
			BelongsTo("profile", "profiles", "profile_id").Cascade(),
			HasOne("profile", "profiles", "record_id"),
			HasMany("profile", "profiles", "record_id"),
			ManyToMany("profile", "profiles", "record_profiles", "record_id", "profile_id"),
		} {
			cfg := EntityConfig{Fields: []schema.Field{field, {Name: "profile_id", Type: schema.String}}, Relations: []Relation{relation}}
			if err := Define("records", cfg).Validate(); err == nil || !strings.Contains(err.Error(), "profile") {
				t.Errorf("scalar field %v relation %v accepted: %v", field, relation.Type, err)
			}
		}
	}
	for _, cfg := range []EntityConfig{
		{Fields: []schema.Field{{Name: "profile", Type: schema.Relation, To: "profiles"}}},
		{Fields: []schema.Field{{Name: "profile", Type: schema.Relation, To: "profiles"}}, Relations: []Relation{BelongsTo("profile", "profiles", "profile")}},
		{Fields: []schema.Field{{Name: "profile_id", Type: schema.String}}, Relations: []Relation{BelongsTo("profile", "profiles", "profile_id")}},
	} {
		if err := Define("records", cfg).Validate(); err != nil {
			t.Errorf("valid relation refused: %v", err)
		}
	}
}

func checkScalarFKRelations(t *testing.T, field schema.Field) {
	t.Helper()
	for _, relation := range []Relation{
		BelongsTo(field.Name, "owners", field.Name),
		BelongsTo(field.Name, "owners", field.Name).Cascade(),
		BelongsTo(field.Name, "owners", field.Name, "region"),
		BelongsTo(field.Name, "owners", "other_key"),
		HasOne(field.Name, "owners", field.Name),
		HasMany(field.Name, "owners", field.Name),
		ManyToMany(field.Name, "owners", "record_owners", "record_id", field.Name),
	} {
		err := Define("records", EntityConfig{
			Fields:    []schema.Field{field, {Name: "region", Type: schema.String}, {Name: "other_key", Type: schema.String}},
			Relations: []Relation{relation},
		}).Validate()
		valid := relation.Type == RelManyToOne && !relation.CascadeWrite && len(relation.ForeignKey) == 1 && relation.ForeignKey[0] == field.Name
		if valid && err != nil {
			t.Errorf("own FK relation refused: %v", err)
		}
		if !valid && (err == nil || !strings.Contains(err.Error(), "conflicts with scalar field")) {
			t.Errorf("ambiguous relation %+v accepted: %v", relation, err)
		}
	}
}

func TestScalarFKRelationNames(t *testing.T) {
	for _, field := range []schema.Field{
		{Name: "author_id", Type: schema.String},
		{Name: "account_ref", Type: schema.UUID},
		{Name: "tenant_no", Type: schema.Int},
	} {
		t.Run(field.Name, func(t *testing.T) { checkScalarFKRelations(t, field) })
	}
}

type pivotReg []*Entity

func (r pivotReg) All() map[string]*Entity {
	out := map[string]*Entity{}
	for _, e := range r {
		out[e.GetName()+"@"+e.Version] = e
	}
	return out
}
func (r pivotReg) AllSorted() []*Entity             { return r }
func (r pivotReg) Get(name string) (*Entity, error) { return nil, fmt.Errorf("not found: %s", name) }
func pivotAt(version string) *Entity {
	return &Entity{Config: EntityConfig{Name: "enrollments", Table: "enrollments"}, Version: version}
}

func checkPivot(t *testing.T, got *Entity, err error, want string, wantErr bool) {
	t.Helper()
	if wantErr {
		if err == nil || !strings.Contains(err.Error(), "2 versions") {
			t.Fatalf("PivotEntity = %v, %v; want ambiguity error", got, err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case want == "-" && got != nil:
		t.Fatalf("PivotEntity = %q, want nil", got.Version)
	case want != "-" && (got == nil || got.Version != want):
		t.Fatalf("PivotEntity = %v, want version %q", got, want)
	}
}

func TestPivotEntityPicksVersion(t *testing.T) {
	v1 := &Entity{Config: EntityConfig{Name: "students"}, Version: "/v1"}
	for _, tc := range []struct {
		name string
		reg  pivotReg
		want string
		err  bool
	}{
		{"source version", pivotReg{pivotAt(""), pivotAt("/v1"), pivotAt("/v2")}, "/v1", false},
		{"unversioned", pivotReg{pivotAt("/v2"), pivotAt(""), pivotAt("/v3")}, "", false},
		{"only one", pivotReg{pivotAt("/v2")}, "/v2", false},
		{"several others", pivotReg{pivotAt("/v2"), pivotAt("/v3")}, "", true},
		{"none", pivotReg{}, "-", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := PivotEntity(tc.reg, v1, "Enrollments")
			checkPivot(t, got, err, tc.want, tc.err)
		})
	}
	two := pivotReg{pivotAt("/v1"), pivotAt("")}
	for name, tc := range map[string]struct {
		reg   Registry
		src   *Entity
		table string
		want  string
	}{
		"nil registry": {nil, v1, "Enrollments", "-"},
		"empty table":  {two, v1, "", "-"},
		"nil source":   {two, nil, "Enrollments", ""},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := PivotEntity(tc.reg, tc.src, tc.table)
			checkPivot(t, got, err, tc.want, false)
		})
	}
}

func TestPivotEntityRefusesSchemaSpellingMismatch(t *testing.T) {
	members := &Entity{Config: EntityConfig{Name: "memberships", Table: "memberships"}}
	qualified := &Entity{Config: EntityConfig{Name: "memberships", Table: "public.memberships"}}
	for name, tc := range map[string]struct {
		reg   pivotReg
		table string
		want  string
	}{
		"qualified through":        {pivotReg{members}, "public.memberships", "!"},
		"qualified table":          {pivotReg{qualified}, "memberships", "!"},
		"qualified through, case":  {pivotReg{members}, "public.Memberships", "!"},
		"same qualified spelling":  {pivotReg{qualified}, "PUBLIC.memberships", "memberships"},
		"same bare spelling":       {pivotReg{members}, "Memberships", "memberships"},
		"other schema":             {pivotReg{qualified}, "audit.memberships", "-"},
		"other table, same schema": {pivotReg{qualified}, "public.roles", "-"},
		"bare other table":         {pivotReg{members}, "public.roles", "-"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := PivotEntity(tc.reg, nil, tc.table)
			switch {
			case tc.want == "!":
				if err == nil || !strings.Contains(err.Error(), "spell") {
					t.Fatalf("PivotEntity = %v, %v; want spelling refusal", got, err)
				}
			case err != nil:
				t.Fatal(err)
			case tc.want == "-" && got != nil:
				t.Fatalf("PivotEntity = %q, want none", got.GetName())
			case tc.want != "-" && (got == nil || got.GetName() != tc.want):
				t.Fatalf("PivotEntity = %v, want %q", got, tc.want)
			}
		})
	}
}

func TestJoinKeySingleIsRaw(t *testing.T) {
	for _, v := range []string{"7", "a/b", "50%", "x y"} {
		if got := JoinKey([]string{v}); got != v {
			t.Errorf("JoinKey(%q) = %q", v, got)
		}
		if got, err := SplitKey(v, 1); err != nil || !slices.Equal(got, []string{v}) {
			t.Errorf("SplitKey(%q, 1) = %q, %v", v, got, err)
		}
	}
}

func TestJoinKeyRoundTrip(t *testing.T) {
	for _, parts := range [][]string{{"s1", "c9"}, {"a/b", "c"}, {"50%", "x y", "é"}} {
		id := JoinKey(parts)
		if got, err := SplitKey(id, len(parts)); err != nil || !slices.Equal(got, parts) {
			t.Errorf("SplitKey(JoinKey(%q)) = %q, %v (id %q)", parts, got, err, id)
		}
	}
	if got := JoinKey([]string{"a/b", "c"}); got != "a%2Fb/c" {
		t.Errorf("slash escape: %q", got)
	}
}

func TestSplitKeyRefusesBadIDs(t *testing.T) {
	for _, id := range []string{"s1", "s1/c9/x", "s1/", "/c9", "s1/%zz", "%61/b", "a%40b/c"} {
		if _, err := SplitKey(id, 2); !errors.Is(err, ErrBadKey) {
			t.Errorf("SplitKey(%q, 2) err = %v, want ErrBadKey", id, err)
		}
	}
}

func TestRowKey(t *testing.T) {
	camel := func(c string) string {
		if c == "course_id" {
			return "courseId"
		}
		return c
	}
	row := map[string]any{"student": "s1", "courseId": 9}
	if got, ok := RowKey(row, []string{"student", "course_id"}, camel); !ok || got != "s1/9" {
		t.Errorf("RowKey = %q, %v", got, ok)
	}
	if _, ok := RowKey(row, []string{"student", "term"}, camel); ok {
		t.Error("missing key column named a record")
	}
	if _, ok := RowKey(map[string]any{"id": nil}, []string{"id"}, nil); ok {
		t.Error("nil key value named a record")
	}
}

func TestKeyColumnsDefault(t *testing.T) {
	if got := (&Entity{}).KeyColumns(); !slices.Equal(got, []string{"id"}) {
		t.Errorf("KeyColumns() = %q", got)
	}
	if got := (&Entity{Config: EntityConfig{PrimaryKey: []string{"code"}}}).KeyColumns(); !slices.Equal(got, []string{"code"}) {
		t.Errorf("KeyColumns() = %q", got)
	}
}

func TestCompositeKeyNoID(t *testing.T) {
	e := Define("enrollments", EntityConfig{
		PrimaryKey: []string{"student_id", "course_id"},
		Fields:     []schema.Field{{Name: "student_id", Type: schema.String}, {Name: "course_id", Type: schema.String}},
	})
	if !slices.Equal(e.KeyColumns(), []string{"student_id", "course_id"}) || slices.ContainsFunc(e.GetFields(), func(f schema.Field) bool { return f.Name == "id" }) {
		t.Fatalf("unexpected composite key fields: %+v", e.GetFields())
	}
}

func TestPrimaryKeyRefusals(t *testing.T) {
	for name, pk := range map[string][]string{
		"undeclared": {"student_id", "nope"}, "repeated": {"student_id", "student_id"},
		"hidden": {"student_id", "secret"}, "noquery": {"student_id", "opaque"}, "tenant": {"tenant_id", "student_id"},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("Define accepted PrimaryKey %q", pk)
				}
			}()
			Define("enrollments", EntityConfig{
				PrimaryKey: pk,
				Fields:     []schema.Field{{Name: "student_id", Type: schema.String}, {Name: "secret", Type: schema.String, Hidden: true}, {Name: "opaque", Type: schema.String, NoQuery: true}},
				Scope:      &ScopeConfig{MultiTenant: true},
				Pagination: &PaginationConfig{CursorField: "student_id"},
			})
		})
	}
}

func defineReadingsKey(f schema.Field) (msg string) {
	defer func() {
		if r := recover(); r != nil {
			msg = fmt.Sprint(r)
		}
	}()
	f.Name = "at"
	Define("readings", EntityConfig{
		PrimaryKey: []string{"sensor", "at"},
		Fields:     []schema.Field{{Name: "sensor", Type: schema.String}, f},
	})
	return ""
}

func TestKeyColumnTypes(t *testing.T) {
	for _, typ := range []schema.FieldType{schema.Float, schema.Decimal, schema.Bool, schema.Date, schema.Timestamp, schema.JSON} {
		if msg := defineReadingsKey(schema.Field{Type: typ, Values: []string{"a"}}); !strings.Contains(msg, "more than one spelling") {
			t.Errorf("type %v: Define = %q", typ, msg)
		}
	}
	for _, typ := range []schema.FieldType{schema.String, schema.Text, schema.Int, schema.Enum, schema.UUID} {
		if msg := defineReadingsKey(schema.Field{Type: typ, Values: []string{"a"}}); msg != "" {
			t.Errorf("type %v refused: %s", typ, msg)
		}
	}
}

func TestKeyColumnRawType(t *testing.T) {
	for _, f := range []schema.Field{
		{Type: schema.UUID, RawType: "UUID"}, {Type: schema.String, RawType: "CITEXT"},
		{Type: schema.Int, RawType: "NUMERIC(10,0)"}, {Type: schema.Int, RawType: "ınt"},
	} {
		if msg := defineReadingsKey(f); !strings.Contains(msg, "more than one spelling") {
			t.Errorf("%v %q: Define = %q", f.Type, f.RawType, msg)
		}
	}
	for _, raw := range []string{"BIGINT", "integer", " bigserial "} {
		if msg := defineReadingsKey(schema.Field{Type: schema.Int, RawType: raw}); msg != "" {
			t.Errorf("Int %q refused: %s", raw, msg)
		}
	}
}

func TestKeyValues(t *testing.T) {
	fields := []schema.Field{{Name: "room", Type: schema.Int}, {Name: "code", Type: schema.String}}
	cols := []string{"room", "code"}
	if got, err := KeyValues("12/01", cols, fields); err != nil || !slices.Equal(got, []any{int64(12), "01"}) {
		t.Fatalf("KeyValues = %v, %v", got, err)
	}
	for _, id := range []string{"012/a", "+12/a", "12.0/a", "1e2/a", "12"} {
		if _, err := KeyValues(id, cols, fields); !errors.Is(err, ErrBadKey) {
			t.Errorf("KeyValues(%q) = %v, want ErrBadKey", id, err)
		}
	}
	if _, err := KeyValues("x", nil, fields); !errors.Is(err, ErrBadKey) {
		t.Errorf("KeyValues(nil cols) = %v", err)
	}
}

var line = Define("line", EntityConfig{Fields: []schema.Field{
	{Name: "s", Type: schema.String}, {Name: "c", Type: schema.String}, {Name: "note", Type: schema.String},
}})

func staged(field, stamp string) *Entity {
	return Define("line", EntityConfig{
		Fields: line.GetFields(),
		States: &StatesConfig{Field: field, Transitions: []Transition{{Key: "go", From: []string{"a"}, To: "b", Stamp: stamp}}},
	})
}

func TestCheckRelationKeys(t *testing.T) {
	one := Define("course", EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	two := Define("enrollment", EntityConfig{
		PrimaryKey: []string{"student_id", "course_id"},
		Fields:     []schema.Field{{Name: "student_id", Type: schema.String}, {Name: "course_id", Type: schema.String}},
	})
	for _, c := range []struct {
		name           string
		source, target *Entity
		rel            Relation
		wantComposite  bool
	}{
		{"belongs_to from composite", two, one, BelongsTo("course", "course", "course_id"), false},
		{"belongs_to to composite", one, two, BelongsTo("e", "enrollment", "e_id"), true},
		{"has_many to composite", one, two, HasMany("es", "enrollment", "course_id"), false},
		{"cascade has_many to composite", one, two, HasMany("es", "enrollment", "course_id").WithCascadeWrite(true), true},
		{"has_many from composite", two, one, HasMany("cs", "course", "e_id"), true},
		{"has_one from composite", two, one, HasOne("c", "course", "e_id"), true},
		{"m2m from composite", two, one, ManyToMany("cs", "course", "p", "a", "b"), true},
		{"m2m to composite", one, two, ManyToMany("es", "enrollment", "p", "a", "b"), true},
		{"m2m unknown target", one, nil, ManyToMany("xs", "x", "p", "a", "b"), false},
		{"cascade belongs_to two cols", line, two, BelongsTo("e", "enrollment", "s", "c").WithCascadeWrite(true), true},
	} {
		if err := CheckRelationKeys(c.source, c.rel, c.target); errors.Is(err, ErrCompositeKey) != c.wantComposite {
			t.Errorf("%s: err = %v, want composite=%v", c.name, err, c.wantComposite)
		}
	}
}

func TestCompositeForeignKey(t *testing.T) {
	one := Define("course", EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	two := Define("enrollment", EntityConfig{
		PrimaryKey: []string{"student_id", "course_id"},
		Fields:     []schema.Field{{Name: "student_id", Type: schema.String}, {Name: "course_id", Type: schema.String}},
	})
	for _, c := range []struct {
		name           string
		source, target *Entity
		rel            Relation
		want           error
	}{
		{"belongs_to", line, two, BelongsTo("e", "enrollment", "s", "c"), nil},
		{"case differs", line, two, BelongsTo("e", "enrollment", "S", "C"), ErrForeignKeyShape},
		{"has_many", two, line, HasMany("lines", "line", "s", "c"), nil},
		{"has_one", two, line, HasOne("line", "line", "s", "c"), nil},
		{"too many columns", line, two, BelongsTo("e", "enrollment", "s", "c", "note"), ErrForeignKeyShape},
		{"to one-column key", line, one, BelongsTo("c", "course", "s", "c"), ErrForeignKeyShape},
		{"has_many from one-column", one, line, HasMany("lines", "line", "s", "c"), ErrForeignKeyShape},
		{"repeated column", line, two, BelongsTo("e", "enrollment", "s", "s"), ErrForeignKeyShape},
		{"undeclared column", line, two, BelongsTo("e", "enrollment", "s", "x"), ErrForeignKeyShape},
		{"has_many undeclared child", two, line, HasMany("lines", "line", "s", "x"), ErrForeignKeyShape},
		{"unknown target", line, nil, BelongsTo("e", "enrollment", "s", "c"), ErrForeignKeyShape},
		{"m2m two columns", one, one, Relation{Type: RelManyToMany, Name: "x", ForeignKey: []string{"a", "b"}}, ErrForeignKeyShape},
		{"cascade has_many", two, line, HasMany("lines", "line", "s", "c").WithCascadeWrite(true), ErrCompositeKey},
		{"state field", staged("s", ""), two, BelongsTo("e", "enrollment", "s", "c"), ErrForeignKeyShape},
		{"transition stamp", staged("note", "c"), two, BelongsTo("e", "enrollment", "s", "c"), ErrForeignKeyShape},
		{"states elsewhere", staged("note", "note"), two, BelongsTo("e", "enrollment", "s", "c"), nil},
	} {
		err := CheckRelationKeys(c.source, c.rel, c.target)
		if (c.want == nil) != (err == nil) || (c.want != nil && !errors.Is(err, c.want)) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestForeignKeyConstructors(t *testing.T) {
	if got := BelongsTo("a", "t", "x").ForeignKey; !slices.Equal(got, []string{"x"}) {
		t.Errorf("one column = %v", got)
	}
	if got := HasMany("a", "t", "x", "y").ForeignKey; !slices.Equal(got, []string{"x", "y"}) {
		t.Errorf("two columns = %v", got)
	}
	if got := ManyToMany("a", "t", "p", "l", "f").ForeignKey; got != nil {
		t.Errorf("many_to_many ForeignKey = %v", got)
	}
}

func statesFields() []schema.Field {
	return []schema.Field{
		{Name: "number", Type: schema.String, Required: true},
		{Name: "status", Type: schema.Enum, Default: "draft", Values: []string{"draft", "open", "paid", "void"}},
		{Name: "amount", Type: schema.Decimal},
		{Name: "paid_on", Type: schema.Date},
	}
}

func statesFixture() *StatesConfig {
	return &StatesConfig{
		Field:   "status",
		Initial: []string{"draft", "open"},
		Transitions: []Transition{
			{Key: "issue", Label: "Issue", From: []string{"draft"}, To: "open"},
			{Key: "pay", Label: "Record payment", From: []string{"open"}, To: "paid", Stamp: "paid_on"},
			{Key: "void", From: []string{"draft", "open", "paid"}, To: "void"},
			{Key: "mark_overdue", From: []string{"open"}, To: "void", System: true},
		},
	}
}

func statesEntityErr(t *testing.T, mutate func(c *EntityConfig, s *StatesConfig)) error {
	t.Helper()
	fields, st := statesFields(), statesFixture()
	cfg := EntityConfig{Name: "invoices", Table: "invoices", Fields: fields, States: st}
	if mutate != nil {
		mutate(&cfg, st)
	}
	return Define("invoices", cfg).Validate()
}

func TestStatesFixturePassesBootCheck(t *testing.T) {
	if err := statesEntityErr(t, nil); err != nil {
		t.Fatalf("fixture states rejected: %v", err)
	}
	if e := Define("invoices", EntityConfig{Fields: statesFields()}); e.Config.States != nil {
		t.Fatalf("nil States must stay nil, got %+v", e.Config.States)
	}
}

func TestStatesBootRefusalsNameOffender(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(c *EntityConfig, s *StatesConfig)
		want   string
	}{
		{"missing field", func(_ *EntityConfig, s *StatesConfig) { s.Field = "" }, `entity "invoices": states field is empty`},
		{"undeclared field", func(_ *EntityConfig, s *StatesConfig) { s.Field = "stage" }, `states field "stage" is not a declared field`},
		{"non-Enum field", func(c *EntityConfig, _ *StatesConfig) { c.Fields[1].Type = schema.String }, `states field "status" must be an Enum`},
		{"initial not in values", func(_ *EntityConfig, s *StatesConfig) { s.Initial = []string{"draft", "settled"} }, `states initial value "settled" is not one of status's values`},
		{"no initial and no default", func(c *EntityConfig, s *StatesConfig) { s.Initial = nil; c.Fields[1].Default = nil }, `states lists no initial value and field "status" has no Default`},
		{"default outside initial", func(c *EntityConfig, _ *StatesConfig) { c.Fields[1].Default = "paid" }, `field "status" defaults to "paid", which states initial [draft open] does not hold`},
		{"bad key grammar", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "Issue" }, `states transitions[0] key "Issue" must be lowercase segments joined by single underscores`},
		{"double underscore key", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "mark__paid" }, `states transitions[0] key "mark__paid" must be lowercase segments joined by single underscores`},
		{"trailing underscore key", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "mark_paid_" }, `states transitions[0] key "mark_paid_" must be lowercase segments joined by single underscores`},
		{"digit-led segment key", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "a_1" }, `states transitions[0] key "a_1" must be lowercase segments joined by single underscores`},
		{"normalized pair", func(_ *EntityConfig, s *StatesConfig) {
			s.Transitions[0].Key = "mark_paid"
			s.Transitions[1].Key = "mark__paid"
		}, `states transitions[1] key "mark__paid" must be lowercase segments joined by single underscores`},
		{"reserved key patch", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "patch" }, `key "patch" is reserved: it collides with the entity's own OpenAPI id patch_<Schema> and client method Patch<Entity>`},
		{"reserved key transition", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "transition" }, `key "transition" is reserved: it collides with the JS SDK resource's own transition method`},
		{"reserved key client", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "client" }, `key "client" is reserved: it collides with the JS SDK resource's own client field`},
		{"reserved key table", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "table" }, `key "table" is reserved: it collides with the JS SDK resource's own table field`},
		{"reserved key columns", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "columns" }, `key "columns" is reserved: it collides with the JS SDK resource's own columns field`},
		{"reserved key constructor", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "constructor" }, `key "constructor" is reserved: it collides with the JS SDK resource's constructor`},
		{"reserved key events", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "events" }, `key "events" is reserved: it collides with the entity's own OpenAPI id events_<Schema> (the SSE subscription)`},
		{"duplicate key", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].Key = "issue" }, `states declares move "issue" more than once`},
		{"empty From", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].From = nil }, `states move "pay" has no From`},
		{"From not in values", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].From = []string{"opened"} }, `states move "pay" from "opened" is not one of status's values`},
		{"duplicate From value", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].From = []string{"open", "open"} }, `states move "pay" lists from value "open" twice`},
		{"To not in values", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].To = "settled" }, `states move "pay" to "settled" is not one of status's values`},
		{"bad variant", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].Variant = "Primary" }, `states move "pay" variant "Primary" must be a lowercase slug`},
		{"stamp undeclared", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].Stamp = "settled_on" }, `states move "pay" stamp "settled_on" is not a declared field`},
		{"stamp is state field", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[1].Stamp = "status" }, `states move "pay" stamps the state field itself`},
		{"stamp wrong type", func(c *EntityConfig, s *StatesConfig) {
			c.Fields = append(c.Fields, schema.Field{Name: "note", Type: schema.String})
			s.Transitions[1].Stamp = "note"
		}, `states move "pay" stamp "note" must be a Date or Timestamp field`},
		{"stamp with Default", func(c *EntityConfig, s *StatesConfig) {
			c.Fields = append(c.Fields, schema.Field{Name: "cleared_on", Type: schema.Date, Default: "2026-01-01"})
			s.Transitions[1].Stamp = "cleared_on"
		}, `states move "pay" stamp "cleared_on" has a Default`},
		{"stamp auto-generated", func(c *EntityConfig, s *StatesConfig) {
			c.Fields = append(c.Fields, schema.Field{Name: "closed_at", Type: schema.Timestamp, AutoGenerate: schema.AutoTimestamp})
			s.Transitions[1].Stamp = "closed_at"
		}, `states move "pay" stamp "closed_at" is auto-generated`},
		{"stamp is soft-delete", func(c *EntityConfig, s *StatesConfig) {
			c.Scope = &ScopeConfig{SoftDelete: true}
			s.Transitions[1].Stamp = "deleted_at"
		}, `states move "pay" stamp "deleted_at" is the soft-delete column; delete and restore write it, a move never may`},
		{"state field auto-generated", func(c *EntityConfig, _ *StatesConfig) { c.Fields[1].AutoGenerate = schema.AutoTimestamp }, `states field "status" is auto-generated`},
		{"state field is owner", func(c *EntityConfig, _ *StatesConfig) { c.Scope = &ScopeConfig{OwnerField: "status"} }, `states field "status" is the owner field`},
		{"state field is tenant", func(c *EntityConfig, _ *StatesConfig) {
			c.Scope = &ScopeConfig{MultiTenant: true, TenantField: "status"}
		}, `states field "status" is the tenant column`},
		{"non-string Default", func(c *EntityConfig, _ *StatesConfig) { c.Fields[1].Default = 42 }, `field "status" has an invalid Default 42: must be a string`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := statesEntityErr(t, tc.mutate); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestStatesDeepCopiedByDefine(t *testing.T) {
	st, want := statesFixture(), statesFixture()
	e := Define("invoices", EntityConfig{Fields: statesFields(), States: st})
	st.Initial[0], st.Transitions[1].From[0], st.Transitions[1].Stamp, st.Transitions[1].To = "mutated", "mutated", "mutated", "mutated"
	if !reflect.DeepEqual(e.Config.States, want) {
		t.Fatalf("mutating caller slices moved states:\ngot  %+v\nwant %+v", e.Config.States, want)
	}
}

func TestStatesJSONStrictAndRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, json string }{
		{"unknown key in states", `{"field":"status","bogus":true}`},
		{"unknown key in transition", `{"field":"status","initial":["draft"],"transitions":[{"key":"pay","from":["open"],"to":"paid","lado":"x"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var st StatesConfig
			if err := json.Unmarshal([]byte(tc.json), &st); err == nil {
				t.Fatalf("unknown key accepted: %+v", st)
			}
		})
	}
	const decl = `{"name":"invoices","table":"invoices","fields":[{"name":"number","type":"string","required":true},{"name":"status","type":"enum","values":["draft","open","paid","void"],"default":"draft"},{"name":"paid_on","type":"date"}],"states":{"field":"status","initial":["draft","open"],"transitions":[{"key":"issue","label":"Issue","from":["draft"],"to":"open"},{"key":"pay","from":["open"],"to":"paid","stamp":"paid_on","permission":"invoices:pay"},{"key":"mark_overdue","from":["open"],"to":"void","system":true}]}}`
	var d EntityDeclaration
	if err := json.Unmarshal([]byte(decl), &d); err != nil {
		t.Fatal(err)
	}
	cfg, err := d.Config()
	if err != nil {
		t.Fatal(err)
	}
	want := &StatesConfig{
		Field: "status", Initial: []string{"draft", "open"},
		Transitions: []Transition{
			{Key: "issue", Label: "Issue", From: []string{"draft"}, To: "open"},
			{Key: "pay", From: []string{"open"}, To: "paid", Stamp: "paid_on", Permission: "invoices:pay"},
			{Key: "mark_overdue", From: []string{"open"}, To: "void", System: true},
		},
	}
	if !reflect.DeepEqual(cfg.States, want) {
		t.Fatalf("got %+v, want %+v", cfg.States, want)
	}
}

func TestValidateStatesRunsBootChecksOverDeclarations(t *testing.T) {
	if err := ValidateStates("invoices", EntityConfig{Name: "invoices", Table: "invoices", Fields: statesFields(), States: statesFixture()}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(c *EntityConfig, s *StatesConfig)
		want   string
	}{
		{"non-string Default", func(c *EntityConfig, _ *StatesConfig) { c.Fields[1].Default = 42 }, `states field "status" has a non-string Default (int)`},
		{"soft-delete stamp", func(c *EntityConfig, s *StatesConfig) {
			c.Scope = &ScopeConfig{SoftDelete: true}
			s.Transitions[1].Stamp = "deleted_at"
		}, `states move "pay" stamp "deleted_at" is the soft-delete column`},
		{"reserved key remove", func(_ *EntityConfig, s *StatesConfig) { s.Transitions[0].Key = "remove" }, `key "remove" is reserved: it collides with the JS SDK resource's own remove member`},
		{"Define refusal", func(c *EntityConfig, _ *StatesConfig) { c.SearchFields = []string{"nope"} }, `SearchFields entry "nope" is not a declared field`},
		{"valid fixture row", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields, st := statesFields(), statesFixture()
			cfg := EntityConfig{Name: "invoices", Table: "invoices", Fields: fields, States: st}
			if tc.mutate != nil {
				tc.mutate(&cfg, st)
			}
			err := ValidateStates("invoices", cfg)
			if tc.want == "" && err != nil {
				t.Fatalf("ValidateStates rejected: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
	if err := ValidateStates("invoices", EntityConfig{Name: "invoices", Table: "invoices", Fields: statesFields()}); err != nil {
		t.Fatal(err)
	}
}

func statusDefault(t *testing.T, fields []schema.Field) any {
	t.Helper()
	for _, f := range fields {
		if f.Name == "status" {
			return f.Default
		}
	}
	t.Fatal("no status field")
	return nil
}

func TestDefineFillsStateDefault(t *testing.T) {
	for _, tc := range []struct {
		name          string
		declare, want any
	}{{"none", nil, "draft"}, {"empty", "", "draft"}, {"declared", "open", "open"}} {
		t.Run(tc.name, func(t *testing.T) {
			fields := statesFields()
			fields[1].Default = tc.declare
			e := Define("invoices", EntityConfig{Fields: fields, States: statesFixture()})
			if statusDefault(t, e.Config.Fields) != tc.want || statusDefault(t, fields) != tc.declare {
				t.Fatalf("status Default mismatch")
			}
			if err := e.Validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestValidateTakesNilData(t *testing.T) {
	vr := NewValidationRegistry()
	vr.RegisterValidator(func(_ context.Context, data map[string]any) map[string]string { data["seen"] = true; return nil })
	if errs := vr.Validate(context.Background(), nil); len(errs) != 0 {
		t.Fatalf("errs = %v", errs)
	}
}

func TestBuiltinValidatorsTranslate(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", "validation.required", i18n.Message{Text: "es obligatorio"})
	cat.Set("es", "validation.unique_taken", i18n.Message{Text: "ya está en uso"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	vr := NewValidationRegistry()
	vr.RegisterValidator(Required("name"))
	vr.RegisterValidator(Unique("email", func(context.Context, any) bool { return false }))
	if errs := vr.Validate(ctx, map[string]any{"email": "a@b.c"}); errs["name"] != "es obligatorio" || errs["email"] != "ya está en uso" {
		t.Fatalf("errs = %v", errs)
	}
	if got := vr.Validate(context.Background(), map[string]any{"email": "a@b.c"}); got["name"] != "is required" {
		t.Fatalf("default name = %q", got["name"])
	}
}

func TestRequiredRejectsTypedNil(t *testing.T) {
	var title *string
	if _, ok := Required("title")(context.Background(), map[string]any{"title": title})["title"]; !ok {
		t.Fatal("required field accepted typed nil")
	}
}

func TestRequiredRejectsZeroNamedScalar(t *testing.T) {
	type title string
	type score float32
	if errs := Required("title", "score")(context.Background(), map[string]any{"title": title(""), "score": score(0)}); len(errs) != 2 {
		t.Fatalf("required accepted zero scalars: %v", errs)
	}
}

func TestFormatValidationErrorsUsesFieldOrder(t *testing.T) {
	want := []string{"a missing", "b invalid", "c too long"}
	for range 100 {
		if got := FormatValidationErrors(map[string]string{"c": "too long", "b": "invalid", "a": "missing"}); !slices.Equal(got, want) {
			t.Fatalf("errors = %v, want %v", got, want)
		}
	}
}

func TestRequiredOwnsFieldNames(t *testing.T) {
	fields := []string{"title"}
	validate := Required(fields...)
	fields[0] = "author"
	if _, ok := validate(t.Context(), nil)["title"]; !ok {
		t.Fatal("caller changed required field names")
	}
}

func TestTypedColumnQuotesKeyword(t *testing.T) {
	for _, c := range [][2]string{
		{NewStringColumn("order").Eq("x").SQL(), `"order" = $1`},
		{NewIntColumn("limit").Gte(1).SQL(), `"limit" >= $1`},
		{NewStringColumn("user").In("a").SQL(), `"user" IN ($1)`},
		{NewStringColumn("desc").IsNull().SQL(), `"desc" IS NULL`},
		{NewStringColumn("title").Eq("x").SQL(), `title = $1`},
		{NewStringColumn("title").IsNull().SQL(), `title IS NULL`},
		{NewBoolColumn("group").Eq(true).SQL(), `"group" = $1`},
		{NewStringColumn("Status").Eq("x").SQL(), `Status = $1`},
	} {
		if c[0] != c[1] {
			t.Errorf("got %s, want %s", c[0], c[1])
		}
	}
	qb := query.Select("*").From("posts")
	NewIntColumn("order").Desc().Apply(qb)
	if sql, _ := qb.Build(); sql != `SELECT * FROM posts ORDER BY "order" DESC` {
		t.Errorf("Desc on order = %s", sql)
	}
}

func TestColumnConditions(t *testing.T) {
	s, i, f, b, ts, u := NewStringColumn("name"), NewIntColumn("age"), NewFloatColumn("score"), NewBoolColumn("active"), NewTimestampColumn("created_at"), NewUUIDColumn("id")
	for want, cond := range map[string]Condition{
		"name = $1": s.Eq("x"), "name != $1": s.Neq("x"), "name IN ($1, $2)": s.In("a", "b"),
		"age = $1": i.Eq(1), "age != $1": i.Neq(1), "age > $1": i.Gt(1), "age >= $1": i.Gte(1), "age < $1": i.Lt(1), "age <= $1": i.Lte(1), "age IN ($1, $2)": i.In(1, 2),
		"score = $1": f.Eq(1), "score != $1": f.Neq(1), "score > $1": f.Gt(1), "score >= $1": f.Gte(1), "score < $1": f.Lt(1), "score <= $1": f.Lte(1),
		"active = $1": b.Eq(true), "created_at = $1": ts.Eq(1), "created_at > $1": ts.Gt(1), "created_at >= $1": ts.Gte(1), "created_at < $1": ts.Lt(1), "created_at <= $1": ts.Lte(1),
		"id = $1": u.Eq("x"), "id != $1": u.Neq("x"), "id IN ($1, $2)": u.In("a", "b"),
		"name IS NULL": s.IsNull(), "name IS NOT NULL": s.IsNotNull(),
	} {
		if got := cond.SQL(); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	if b.IsTrue().SQL() != "active = $1" || b.IsTrue().Args()[0] != true || b.IsFalse().Args()[0] != false {
		t.Error("Bool sugar mismatch")
	}
	qb := query.Select("name").From("t")
	s.Asc().Apply(qb)
	i.Desc().Apply(qb)
	if osql, _ := qb.Build(); !strings.Contains(strings.ToUpper(osql), "ASC") || !strings.Contains(strings.ToUpper(osql), "DESC") {
		t.Errorf("order missing: %s", osql)
	}
}

func TestEnumColumnBindsPlainStrings(t *testing.T) {
	type status string
	c := NewEnumColumn[status]("status")
	for want, cond := range map[string]Condition{
		"status = $1": c.Eq("live"), "status != $1": c.Neq("live"), "status IN ($1, $2)": c.In("draft", "live"),
	} {
		if cond.SQL() != want {
			t.Errorf("SQL = %q, want %q", cond.SQL(), want)
		}
		for _, a := range cond.Args() {
			if _, ok := a.(string); !ok {
				t.Errorf("%q binds %T, want string", want, a)
			}
		}
	}
	if got := c.In().SQL(); got != "1 = 0" {
		t.Errorf("empty In = %q", got)
	}
}

func TestConditionCombinators(t *testing.T) {
	a, b := NewIntColumn("a").Eq(1), NewIntColumn("b").Eq(2)
	if And().SQL() != "1 = 1" || And(a).SQL() != a.SQL() || And(a, b).SQL() != "(a = $1 AND b = $1)" ||
		Or().SQL() != "1 = 0" || Or(a).SQL() != a.SQL() || Or(a, b).SQL() != "(a = $1 OR b = $1)" ||
		Not(a).SQL() != "NOT (a = $1)" || NewIntColumn("x").In().SQL() != "1 = 0" || len(And(a, b).Args()) != 2 {
		t.Fatal("condition combinator mismatch")
	}
}

func TestConditionApplyOnQueryBuilder(t *testing.T) {
	qb := query.Select("id").From("t")
	NewIntColumn("a").Eq(7).Apply(qb)
	NewStringColumn("a").Asc().Apply(qb)
	if sql, args := qb.Build(); !strings.Contains(sql, "a = $1") || !strings.Contains(strings.ToUpper(sql), "ORDER BY") || len(args) != 1 || args[0] != 7 {
		t.Errorf("apply: %s %v", sql, args)
	}
}

func TestDeclarationConfigAndField(t *testing.T) {
	if _, err := (EntityDeclaration{}).Config(); err == nil {
		t.Error("empty name")
	}
	if _, err := (EntityDeclaration{Name: "x", Fields: []FieldDeclaration{{Name: "f", Type: "bogus"}}}).Config(); err == nil {
		t.Error("bad field type")
	}
	tsTrue := true
	if cfg, err := (EntityDeclaration{Name: "x", Timestamps: &tsTrue, Fields: []FieldDeclaration{{Name: "f", Type: "string"}}}).Config(); err != nil || cfg.Timestamps == nil || !*cfg.Timestamps {
		t.Fatalf("timestamps: %v %+v", err, cfg)
	}
	if _, err := (FieldDeclaration{}).Field(); err == nil {
		t.Error("empty field name")
	}
	if _, err := (FieldDeclaration{Name: "f", Type: "string", AutoGenerate: "bogus"}).Field(); err == nil {
		t.Error("bad auto_generate")
	}
	if f, err := (FieldDeclaration{Name: "f", Type: "uuid", AutoGenerate: "uuid"}).Field(); err != nil || f.Type != schema.UUID || f.AutoGenerate != schema.AutoUUID {
		t.Fatalf("field ok: %v %+v", err, f)
	}
}

func TestParseFieldType(t *testing.T) {
	for in, want := range map[string]schema.FieldType{
		"": schema.String, "string": schema.String, "text": schema.Text, "int": schema.Int, "integer": schema.Int,
		"float": schema.Float, "number": schema.Float, "decimal": schema.Decimal, "bool": schema.Bool, "boolean": schema.Bool,
		"enum": schema.Enum, "uuid": schema.UUID, "timestamp": schema.Timestamp, "datetime": schema.Timestamp,
		"date": schema.Date, "json": schema.JSON, "relation": schema.Relation, "image": schema.Image, "file": schema.File,
	} {
		if got, err := parseFieldType(in); err != nil || got != want {
			t.Errorf("parseFieldType(%q)=%v,%v want %v", in, got, err, want)
		}
	}
	if _, err := parseFieldType("bogus"); err == nil {
		t.Error("unknown type accepted")
	}
}

func TestParseAutoGenerate(t *testing.T) {
	for in, want := range map[string]schema.AutoGenerate{
		"": schema.AutoNone, "none": schema.AutoNone, "uuid": schema.AutoUUID,
		"timestamp": schema.AutoTimestamp, "increment": schema.AutoIncrement, "auto_increment": schema.AutoIncrement,
	} {
		if got, err := parseAutoGenerate(in); err != nil || got != want {
			t.Errorf("parseAutoGenerate(%q)=%v,%v want %v", in, got, err, want)
		}
	}
	if _, err := parseAutoGenerate("bogus"); err == nil {
		t.Error("unknown auto_generate accepted")
	}
}

func TestEntityString(t *testing.T) {
	if got := Define("posts", EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}}).String(); !strings.Contains(got, "posts") {
		t.Errorf("String()=%q", got)
	}
}

func TestEntityValidate(t *testing.T) {
	if err := (&Entity{Config: EntityConfig{Name: "x", Table: "x", Fields: []schema.Field{{Name: "a", Type: schema.String}}}}).Validate(); err != nil {
		t.Errorf("valid: %v", err)
	}
	for _, bad := range []*Entity{
		{}, {Config: EntityConfig{Name: "x"}}, {Config: EntityConfig{Name: "x", Table: "x"}},
		{Config: EntityConfig{Name: "x", Table: "x", Fields: []schema.Field{{Name: ""}}}},
		{Config: EntityConfig{Name: "x", Table: "x", Fields: []schema.Field{{Name: "a"}, {Name: "a"}}}},
		{Config: EntityConfig{Name: "x", Table: "x", Fields: []schema.Field{{Name: "a", Type: schema.Relation}}}},
	} {
		if err := bad.Validate(); err == nil {
			t.Errorf("expected error for %+v", bad.Config)
		}
	}
}

func TestToSnake(t *testing.T) {
	for in, want := range map[string]string{
		"already_snake": "already_snake", "CamelCase": "camel_case", "kebab-case": "kebab_case",
		"with space": "with_space", "HTTPServer": "h_t_t_p_server",
	} {
		if got := toSnake(in); got != want {
			t.Errorf("toSnake(%q)=%q want %q", in, got, want)
		}
	}
}

func TestDefine_SkipsPreDeclaredInjectedColumns(t *testing.T) {
	ts := true
	e := Define("things", EntityConfig{
		Timestamps: &ts, Scope: &ScopeConfig{SoftDelete: true, MultiTenant: true},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String}, {Name: "created_at", Type: schema.Timestamp},
			{Name: "updated_at", Type: schema.Timestamp}, {Name: "deleted_at", Type: schema.Timestamp},
			{Name: "tenant_id", Type: schema.String},
		},
	})
	counts := map[string]int{}
	for _, f := range e.Config.Fields {
		counts[f.Name]++
	}
	for _, col := range []string{"created_at", "updated_at", "deleted_at", "tenant_id"} {
		if counts[col] != 1 {
			t.Errorf("%s appears %d times", col, counts[col])
		}
	}
}

func TestRequired_IsZeroAllKinds(t *testing.T) {
	errs := Required("a", "b", "c", "d", "e", "f", "g")(context.Background(), map[string]any{
		"a": "", "b": 0, "c": int64(0), "d": 0.0, "e": false, "f": nil, "g": []string{},
	})
	for _, k := range []string{"a", "b", "c", "d", "e", "f"} {
		if errs[k] == "" {
			t.Errorf("expected %q flagged", k)
		}
	}
	if errs["g"] != "" || Required("z")(context.Background(), map[string]any{})["z"] == "" || len(Required("a")(context.Background(), map[string]any{"a": "x"})) != 0 {
		t.Fatal("Required mismatch")
	}
}

func TestFormatValidationErrors(t *testing.T) {
	if FormatValidationErrors(nil) != nil {
		t.Error("empty -> nil")
	}
	if out := FormatValidationErrors(map[string]string{"title": "is required"}); !slices.Equal(out, []string{"title is required"}) {
		t.Errorf("format: %v", out)
	}
}

func TestCustomValidator(t *testing.T) {
	v := Custom("c", func(_ context.Context, data map[string]any) map[string]string {
		if data["x"] == nil {
			return map[string]string{"x": "missing"}
		}
		return nil
	})
	if len(v(context.Background(), map[string]any{})) != 1 {
		t.Error("custom should flag")
	}
}

func TestSeedDataFromContext(t *testing.T) {
	if _, err := SeedDataFromContext(context.Background()); err == nil {
		t.Error("missing seed FS should error")
	}
	if ctx := WithSeedDataContext(context.Background(), nil, "x"); ctx != context.Background() {
		t.Error("nil fs should return original ctx")
	}
	fsys := fstest.MapFS{"data/seed.json": {Data: []byte(`[{"id":1}]`)}}
	if got, err := SeedDataFromContext(WithSeedDataContext(context.Background(), fsys, "data/seed.json")); err != nil || string(got) != `[{"id":1}]` {
		t.Fatalf("seed read: %v %q", err, got)
	}
}

func TestSweepEntityStateFieldIsNotTheKey(t *testing.T) {
	if err := statesEntityErr(t, func(c *EntityConfig, _ *StatesConfig) { c.PrimaryKey = []string{"status"} }); err == nil || !strings.Contains(err.Error(), `states field "status" is the primary key`) {
		t.Fatalf("Validate = %v", err)
	}
}

func TestSweepEntityValidateDisplayReturnsDefinePanic(t *testing.T) {
	err := ValidateDisplay("memos", EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}, SearchFields: []string{"nope"}, Display: &DisplayConfig{}})
	if err == nil || !strings.Contains(err.Error(), `SearchFields entry "nope"`) {
		t.Fatalf("ValidateDisplay = %v", err)
	}
}

func TestSweepEntityGuardedHoldsFieldAndStamps(t *testing.T) {
	s := statesFixture()
	s.Transitions = append(s.Transitions, Transition{Key: "repay", From: []string{"void"}, To: "paid", Stamp: "paid_on"})
	if got := s.Guarded(); !slices.Equal(got, []string{"status", "paid_on"}) {
		t.Fatalf("Guarded() = %v", got)
	}
}

func TestSweepEntityViewAsIsTableOrCards(t *testing.T) {
	fields := []schema.Field{{Name: "title", Type: schema.String}}
	for as, ok := range map[string]bool{"": true, "table": true, "cards": true, "grid": false} {
		if err := (&DisplayConfig{Views: []ListView{{Key: "open", As: as}}}).validate("memos", fields, nil); (err == nil) != ok {
			t.Errorf("view as %q: err=%v want ok=%v", as, err, ok)
		}
	}
}

func TestSweepEntityUnsafeTenantFieldPanics(t *testing.T) {
	expectDefinePanic(t, "TenantField", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Scope:  &ScopeConfig{MultiTenant: true, TenantField: "tenant; DROP"},
	})
}

func TestSweepEntityNoQuerySearchFieldPanics(t *testing.T) {
	expectDefinePanic(t, `SearchFields entry "secret" is NoQuery`, EntityConfig{
		Fields: []schema.Field{{Name: "secret", Type: schema.String, NoQuery: true}}, SearchFields: []string{"secret"},
	})
}

func TestSweepEntityDeclarationRefusesHiddenCompositeKey(t *testing.T) {
	d := EntityDeclaration{Name: "links", PrimaryKey: []string{"a", "b"}, Fields: []FieldDeclaration{{Name: "a", Type: "string"}, {Name: "b", Type: "string", Hidden: true}}}
	if _, err := d.Config(); err == nil || !strings.Contains(err.Error(), `composite key column "b" is Hidden or NoQuery`) {
		t.Fatalf("Config() = %v", err)
	}
}

func TestSweepEntityManyRelationDerivesNoBelongsTo(t *testing.T) {
	if e := Define("posts", EntityConfig{Fields: []schema.Field{{Name: "tags", Type: schema.Relation, To: "tags", Many: true}}}); len(e.Config.Relations) != 0 {
		t.Fatalf("derived %v", e.Config.Relations)
	}
}

func TestSweepEntityDeclarationRefusesBadPrimaryKey(t *testing.T) {
	for name, pk := range map[string][]string{"undeclared": {"a", "nope"}, "empty": {}} {
		if _, err := (EntityDeclaration{Name: "links", PrimaryKey: pk, Fields: []FieldDeclaration{{Name: "a", Type: "string"}}}).Config(); err == nil {
			t.Errorf("%s primary key %v accepted", name, pk)
		}
	}
	if _, err := (EntityDeclaration{Name: "links", PrimaryKey: []string{"a", "nope"}, Fields: []FieldDeclaration{{Name: "a", Type: "string"}}}).Config(); err == nil || !strings.Contains(err.Error(), `primary key column "nope" is not a declared field`) {
		t.Errorf("Config() = %v", err)
	}
}

func TestSweepEntityRawTableWithNoKeyNamesNoRecord(t *testing.T) {
	if err := (&Entity{Config: EntityConfig{Name: "logs", PrimaryKey: []string{}}}).CheckRecordKey(); err == nil {
		t.Fatal("CheckRecordKey accepted keyless table")
	}
}

func TestSweepEntityRawTypeKeysOnlyIntegers(t *testing.T) {
	if keyable(schema.Field{Name: "code", Type: schema.String, RawType: "INTEGER"}) || keyable(schema.Field{Name: "n", Type: schema.Int, RawType: "ＩＮＴ"}) {
		t.Fatal("non-keyable RawType accepted")
	}
}

func TestSweepEntityInjectsHiddenScopeColumns(t *testing.T) {
	e := Define("notes", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String}},
		Scope:  &ScopeConfig{MultiTenant: true, TenantField: "org_id", SoftDelete: true},
	})
	for _, col := range []string{"org_id", "deleted_at"} {
		i := slices.IndexFunc(e.Config.Fields, func(f schema.Field) bool { return f.Name == col })
		if i < 0 || !e.Config.Fields[i].Hidden || !e.Config.Fields[i].ReadOnly {
			t.Errorf("injected %q missing or not Hidden+ReadOnly", col)
		}
	}
}

func TestSweepEntityDefineCopiesSubConfigs(t *testing.T) {
	crud, ts := true, true
	scope := &ScopeConfig{OwnerField: "owner_id"}
	pag := &PaginationConfig{CursorFields: []string{"title"}}
	rs := &ReadScopeConfig{Filter: []RowPredicate{{Field: "title", Value: "x"}}}
	rels := []Relation{{Name: "author", Type: RelManyToOne, Entity: "users", ForeignKey: []string{"author_id"}}}
	e := Define("notes", EntityConfig{
		Fields: []schema.Field{{Name: "title", Type: schema.String, Required: true}, {Name: "author_id", Type: schema.String}},
		Scope:  scope, Pagination: pag, Exposure: &ExposureConfig{CRUD: &crud, ReadScope: rs}, Timestamps: &ts, Relations: rels,
	})
	scope.OwnerField, pag.CursorFields[0], crud, ts, rs.Filter[0].Field, rels[0].ForeignKey[0] = "other", "other", false, false, "other", "other"
	c := e.Config
	if c.Scope.OwnerField != "owner_id" || c.Pagination.CursorFields[0] != "title" || !*c.Exposure.CRUD ||
		c.Exposure.ReadScope.Filter[0].Field != "title" || !*c.Timestamps || c.Relations[0].ForeignKey[0] != "author_id" {
		t.Fatalf("caller edit reached entity: %+v", c)
	}
}

func TestSweepEntityUniqueKeyNames(t *testing.T) {
	if got := UniqueKeyName("app.users", "email"); got != "users_email_key" {
		t.Errorf("UniqueKeyName = %q", got)
	}
	if LegacyUniqueKeyName("users", "email") != UniqueKeyName("users", "email") {
		t.Error("short legacy/current names differ")
	}
	long := strings.Repeat("t", 70)
	if LegacyUniqueKeyName(long, "email") == UniqueKeyName(long, "email") {
		t.Error("long legacy/current names match")
	}
}

func TestSweepEntityAccessAndTenantDefaults(t *testing.T) {
	if !(AccessControl{Read: "posts:read"}).Declared() || (EntityConfig{}).TenantColumn() != "tenant_id" {
		t.Error("access/tenant default mismatch")
	}
}

func TestSweepEntityOrderKeepsRawKeywordName(t *testing.T) {
	if col, dir := NewStringColumn("order").Asc().Term(); col != "order" || dir != "ASC" {
		t.Fatalf("Asc().Term() = %q %q", col, dir)
	}
}

type sweepReg map[string]*Entity

func (r sweepReg) All() map[string]*Entity { return r }
func (r sweepReg) AllSorted() []*Entity {
	out := make([]*Entity, 0, len(r))
	for _, e := range r {
		out = append(out, e)
	}
	return out
}
func (r sweepReg) Get(name string) (*Entity, error) {
	if e, ok := r[name]; ok {
		return e, nil
	}
	return nil, errors.New("not found: " + name)
}

func TestSweepEntityKeyColumnsIsACopy(t *testing.T) {
	e := Define("links", EntityConfig{PrimaryKey: []string{"a", "b"}, Fields: []schema.Field{{Name: "a", Type: schema.String}, {Name: "b", Type: schema.String}}})
	e.KeyColumns()[0] = "x"
	if e.KeyColumns()[0] != "a" {
		t.Fatal("editing KeyColumns changed entity")
	}
}

func TestSweepEntityForeignKeyRepeatIgnoresCase(t *testing.T) {
	target := Define("orders", EntityConfig{PrimaryKey: []string{"store", "no"}, Fields: []schema.Field{{Name: "store", Type: schema.String}, {Name: "no", Type: schema.String}}})
	source := Define("lines", EntityConfig{Fields: []schema.Field{{Name: "a", Type: schema.String}, {Name: "A", Type: schema.String}}})
	if err := CheckRelationKeys(source, BelongsTo("order", "orders", "a", "A"), target); !errors.Is(err, ErrForeignKeyShape) {
		t.Fatalf("CheckRelationKeys = %v", err)
	}
}

func TestSweepEntityValueFieldsFollowIntegerKeys(t *testing.T) {
	users := Define("users", EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}}})
	profiles := Define("profiles", EntityConfig{PrimaryKey: []string{"user_id"}, Fields: []schema.Field{{Name: "user_id", Type: schema.Relation, To: "users", Required: true}}})
	notes := Define("notes", EntityConfig{Fields: []schema.Field{{Name: "profile_id", Type: schema.Relation, To: "profiles"}}})
	nodes := Define("nodes", EntityConfig{PrimaryKey: []string{"parent"}, Fields: []schema.Field{{Name: "parent", Type: schema.Relation, To: "nodes", Required: true}}})
	reg := sweepReg{"users": users, "profiles": profiles, "notes": notes, "nodes": nodes}
	for _, f := range ValueFields(reg, notes) {
		if f.Name == "profile_id" && f.Type != schema.Int {
			t.Fatalf("notes.profile_id typed %v", f.Type)
		}
	}
	if RelationHoldsInt(reg, nodes, "parent") {
		t.Fatal("self-referencing key holds int")
	}
}

func TestSweepEntityDeclarationConfigOwnsItsSlices(t *testing.T) {
	d := EntityDeclaration{
		Name: "links", PrimaryKey: []string{"a", "b"}, Fields: []FieldDeclaration{{Name: "a", Type: "string"}, {Name: "b", Type: "string"}},
		Pagination: &PaginationDeclaration{CursorFields: []string{"a"}},
		Exposure:   &ExposureDeclaration{ReadScope: &ReadScopeDeclaration{Filter: []RowPredicateDeclaration{{Field: "a", Op: "in", Values: []string{"x"}}}}},
	}
	cfg, err := d.Config()
	if err != nil {
		t.Fatal(err)
	}
	d.PrimaryKey[0], d.Pagination.CursorFields[0], d.Exposure.ReadScope.Filter[0].Values[0] = "z", "z", "z"
	if cfg.PrimaryKey[0] != "a" || cfg.Pagination.CursorFields[0] != "a" || cfg.Exposure.ReadScope.Filter[0].Values[0] != "x" {
		t.Fatalf("edit reached config: %+v", cfg)
	}
}

func TestStatesConfigLookupsAndNilReceivers(t *testing.T) {
	s := statesFixture()
	if tr, ok := s.Transition("pay"); !ok || tr.To != "paid" || tr.Stamp != "paid_on" {
		t.Errorf("Transition(pay) = %+v, %v", tr, ok)
	}
	if _, ok := s.Transition("refund"); ok {
		t.Error("an undeclared transition was found")
	}
	if got := s.Open("open"); !slices.Equal(got, []string{"pay", "void", "mark_overdue"}) {
		t.Errorf("Open(open) = %v", got)
	}
	if got := s.Guarded(); !slices.Equal(got, []string{"status", "paid_on"}) {
		t.Errorf("Guarded() = %v", got)
	}
	byDefault := &StatesConfig{Field: "status"}
	if got := byDefault.InitialValues(statesFields()); !slices.Equal(got, []string{"draft"}) {
		t.Errorf("InitialValues from the field default = %v", got)
	}
	if got := byDefault.InitialValues([]schema.Field{{Name: "status", Type: schema.Enum}}); got != nil {
		t.Errorf("InitialValues without a default = %v", got)
	}
	var none *StatesConfig
	if _, ok := none.Transition("pay"); ok || none.Open("open") != nil || none.Guarded() != nil || none.InitialValues(statesFields()) != nil {
		t.Error("a nil StatesConfig reported moves")
	}
	e := Define("invoices", EntityConfig{Fields: statesFields()})
	if e.Audited() {
		t.Fatal("a fresh entity reports an audit log")
	}
	if e.MarkAudited(); !e.Audited() {
		t.Error("MarkAudited did not stick")
	}
}

func TestDateColumnComparesByCalendarDay(t *testing.T) {
	noon := time.Date(2026, 3, 4, 12, 30, 0, 0, time.UTC)
	var nilTime *time.Time
	col := NewDateColumn("due_on")
	for _, tc := range []struct {
		cond Condition
		sql  string
		arg  any
	}{
		{col.Eq(noon), "due_on = $1", "2026-03-04"},
		{col.Gt(&noon), "due_on > $1", "2026-03-04"},
		{col.Gte("2026-03-04T23:59:00Z"), "due_on >= $1", "2026-03-04"},
		{col.Lt("2026-03-04"), "due_on < $1", "2026-03-04"},
		{col.Lte(nilTime), "due_on <= $1", nilTime},
	} {
		if tc.cond.SQL() != tc.sql || len(tc.cond.Args()) != 1 || tc.cond.Args()[0] != tc.arg || tc.cond.ComparedTimestamps() != nil {
			t.Errorf("%s: sql=%q args=%v timestamps=%v", tc.sql, tc.cond.SQL(), tc.cond.Args(), tc.cond.ComparedTimestamps())
		}
	}
	if got := NewTimestampColumn("created_at").Gt(noon).ComparedTimestamps(); !slices.Equal(got, []string{"created_at"}) {
		t.Errorf("timestamp comparison names %v", got)
	}
}

type versionedSweepReg struct{ sweepReg }

func (r versionedSweepReg) GetVersioned(name, version string) (*Entity, error) {
	return r.Get(name + "@" + version)
}

func TestResolveTargetPrefersSourceVersionThenUnversioned(t *testing.T) {
	v2, bare, sole := &Entity{Version: "v2"}, &Entity{Config: EntityConfig{Name: "users"}}, &Entity{Config: EntityConfig{Name: "teams"}}
	reg := versionedSweepReg{sweepReg{"users@v2": v2, "users@": bare, "teams": sole}}
	source := &Entity{Config: EntityConfig{Name: "posts"}, Version: "v2"}
	for _, tc := range []struct {
		name   string
		source *Entity
		target string
		want   *Entity
	}{
		{"own version", source, "users", v2},
		{"unversioned for a nil source", nil, "users", bare},
		{"sole version through Get", source, "teams", sole},
	} {
		if got, err := ResolveTarget(reg, tc.source, tc.target); err != nil || got != tc.want {
			t.Errorf("%s: got %p (%v), want %p", tc.name, got, err, tc.want)
		}
	}
	if got, err := ResolveTarget(sweepReg{"teams": sole}, source, "teams"); err != nil || got != sole {
		t.Errorf("plain registry: %p, %v", got, err)
	}
	if _, err := ResolveTarget(nil, source, "users"); err == nil || !strings.Contains(err.Error(), `no registry to resolve "users"`) {
		t.Errorf("nil registry err = %v", err)
	}
}

func TestRelationHoldsIntFollowsOnlyIntegerKeys(t *testing.T) {
	rel := func(fk, target string) Relation {
		return Relation{Name: target, Type: RelManyToOne, Entity: target, ForeignKey: []string{fk}}
	}
	keyed := func(name string, key schema.Field, rels ...Relation) *Entity {
		return &Entity{Config: EntityConfig{Name: name, PrimaryKey: []string{key.Name}, Fields: []schema.Field{key}, Relations: rels}}
	}
	reg := sweepReg{
		"ints":    keyed("ints", schema.Field{Name: "id", Type: schema.Int}),
		"texts":   keyed("texts", schema.Field{Name: "id", Type: schema.String}),
		"chained": keyed("chained", schema.Field{Name: "int_id", Type: schema.Relation}, rel("int_id", "ints")),
		"looped":  keyed("looped", schema.Field{Name: "self_id", Type: schema.Relation}, rel("self_id", "looped")),
		"pairs":   {Config: EntityConfig{Name: "pairs", PrimaryKey: []string{"a", "b"}}},
		"keyless": {Config: EntityConfig{Name: "keyless", PrimaryKey: []string{"gone"}}},
	}
	holder := &Entity{Config: EntityConfig{Name: "holder", Fields: []schema.Field{
		{Name: "int_ref", Type: schema.Relation}, {Name: "text_ref", Type: schema.Relation}, {Name: "raw_ref", Type: schema.Relation, RawType: "BIGINT"}, {Name: "title", Type: schema.String},
	}, Relations: []Relation{
		{Name: "many", Type: RelHasMany, Entity: "ints", ForeignKey: []string{"int_ref"}},
		rel("int_ref", "ints"), rel("text_ref", "texts"), rel("chain_ref", "chained"), rel("loop_ref", "looped"),
		rel("pair_ref", "pairs"), rel("keyless_ref", "keyless"), rel("lost_ref", "absent"),
	}}}
	want := map[string]bool{"int_ref": true, "INT_REF": true, "chain_ref": true, "text_ref": false, "loop_ref": false, "pair_ref": false, "keyless_ref": false, "lost_ref": false, "title": false}
	for _, col := range slices.Sorted(maps.Keys(want)) {
		if got := RelationHoldsInt(reg, holder, col); got != want[col] {
			t.Errorf("RelationHoldsInt(%s) = %v, want %v", col, got, want[col])
		}
	}
	typed := ValueFields(reg, holder)
	if typed[0].Type != schema.Int || typed[1].Type != schema.Relation || typed[2].Type != schema.Relation || holder.Config.Fields[0].Type != schema.Relation {
		t.Errorf("ValueFields = %+v (holder %+v)", typed, holder.Config.Fields)
	}
	if plain := ValueFields(nil, holder); plain[0].Type != schema.Relation {
		t.Errorf("ValueFields without a registry retyped a column: %+v", plain)
	}
}

func TestEntityAccessorsAndSmallHelpers(t *testing.T) {
	var none *Entity
	if got := none.KeyColumns(); !slices.Equal(got, []string{"id"}) {
		t.Errorf("nil entity KeyColumns = %v", got)
	}
	if err := checkForeignKey(Relation{Name: "owner", ForeignKey: []string{"owner_id"}}, nil, nil); err != nil {
		t.Errorf("a one-column key to an unknown entity was refused: %v", err)
	}
	if got := DefaultIndexName("billing.invoices", []string{"org_id", "number"}); got != "idx_invoices_org_id_number" {
		t.Errorf("DefaultIndexName = %q", got)
	}
	r := Relation{}.OnDeleteAction(OnDeleteSetNull)
	if r.OnDelete != OnDeleteSetNull || r.OnDeleteCascade().OnDelete != OnDeleteCascade || !r.Cascade().CascadeWrite {
		t.Errorf("relation builders: %+v", r)
	}
	withSystem := EntityConfig{Name: "notes", Fields: []schema.Field{{Name: "body", Type: schema.Text}}}.WithSystemFields()
	has := func(name string) bool {
		return slices.ContainsFunc(withSystem.Fields, func(f schema.Field) bool { return f.Name == name })
	}
	if !has("id") || !has("created_at") || !has("body") {
		t.Errorf("WithSystemFields = %+v", withSystem.Fields)
	}
	e := Define("notes", EntityConfig{Fields: []schema.Field{{Name: "body", Type: schema.Text}}})
	if e.SetDB(nil); e.DB != nil || e.GetTable() != "notes" || len(e.Schema().Fields) != len(e.GetFields()) {
		t.Errorf("SetDB/GetTable/Schema: %v %q %d", e.DB, e.GetTable(), len(e.Schema().Fields))
	}
	if keyable(schema.Field{Type: schema.FieldType(999)}) {
		t.Error("an unknown field type was accepted as a key")
	}
	for in, want := range map[any]any{int64(7): "7", float32(1.5): "1.5", "9.10": "9.10"} {
		if got := defaultAsWireValue(schema.Field{Type: schema.Decimal, Default: in}); got != want {
			t.Errorf("decimal default %v (%T) -> %v, want %v", in, in, got, want)
		}
	}
}

func TestValidateDefaultsReportsDefineAndDefaultFailures(t *testing.T) {
	ok := EntityConfig{Fields: []schema.Field{{Name: "status", Type: schema.Enum, Values: []string{"a", "b"}, Default: "a"}}}
	if err := ValidateDefaults("tasks", ok); err != nil {
		t.Fatalf("a valid default was refused: %v", err)
	}
	bad := EntityConfig{Fields: []schema.Field{{Name: "status", Type: schema.Enum, Values: []string{"a", "b"}, Default: "z"}}}
	if err := ValidateDefaults("tasks", bad); err == nil || !strings.Contains(err.Error(), "status") {
		t.Errorf("an out-of-set default: %v", err)
	}
	floatKey := EntityConfig{PrimaryKey: []string{"n"}, Fields: []schema.Field{{Name: "n", Type: schema.Float}}}
	if err := ValidateDefaults("tasks", floatKey); err == nil || !strings.Contains(err.Error(), "more than one spelling") {
		t.Errorf("a Define panic was not returned as an error: %v", err)
	}
}

func TestValidationRegistryCountsAndUniqueSkipsAbsentFields(t *testing.T) {
	vr := NewValidationRegistry()
	asked := 0
	vr.RegisterValidator(Unique("email", func(_ context.Context, v any) bool { asked++; return v != "taken@example.com" }))
	vr.RegisterValidator(Required("kind"))
	if vr.Validators() != 2 {
		t.Fatalf("Validators() = %d", vr.Validators())
	}
	if errs := vr.Validate(context.Background(), map[string]any{"kind": struct{}{}}); len(errs) != 0 || asked != 0 {
		t.Errorf("absent unique field: errs=%v asked=%d", errs, asked)
	}
	if errs := vr.Validate(context.Background(), map[string]any{"kind": [0]int{}, "email": "taken@example.com"}); len(errs) != 1 || errs["email"] == "" {
		t.Errorf("taken value: %v", errs)
	}
}
