package entity

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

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
