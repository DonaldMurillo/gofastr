package entity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
)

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
