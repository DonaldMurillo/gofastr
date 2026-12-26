package filter

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
)

func whereBoolFields() []schema.Field {
	return []schema.Field{
		{Name: "published", Type: schema.Bool},
		{Name: "title", Type: schema.String},
	}
}

func vpFields() []schema.Field {
	return []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "score", Type: schema.Int},
		{Name: "active", Type: schema.Bool},
		{Name: "due_on", Type: schema.Date, WireName: "dueDate"},
		{Name: "secret", Type: schema.String, Hidden: true},
		{Name: "card", Type: schema.String, NoQuery: true},
	}
}

func aliasedFields() []schema.Field {
	return []schema.Field{
		{Name: "id", Type: schema.Int},
		{Name: "author_id", Type: schema.String, WireName: "writer"},
		{Name: "secret_col", Type: schema.String, Hidden: true, WireName: "leaky"},
	}
}

// --- Bool coercion (flat & where) ---

func TestBoolFilterValuesBindAsBools(t *testing.T) {
	fields := whereBoolFields()
	for _, tc := range []struct {
		raw  string
		want bool
	}{{"true", true}, {"false", false}, {"1", true}, {"0", false}} {
		filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?published="+tc.raw, nil), fields)
		if err != nil {
			t.Fatalf("published=%q: %v", tc.raw, err)
		}
		for _, args := range [][]any{
			func() []any { _, a := selectSQL(filters, "things"); return a }(),
			func() []any { _, a := countSQL(filters, "things"); return a }(),
		} {
			if len(args) != 1 || args[0] != tc.want {
				t.Errorf("published=%q bound %#v, want [%v]", tc.raw, args, tc.want)
			}
		}
	}
}

func TestBoolInFilterValuesBindAsBools(t *testing.T) {
	fields := []schema.Field{{Name: "published", Type: schema.Bool}}
	filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?published_in=true,false", nil), fields)
	if err != nil {
		t.Fatal(err)
	}
	_, args := selectSQL(filters, "things")
	if len(args) != 2 || args[0] != true || args[1] != false {
		t.Errorf("published_in bound %#v, want [true false]", args)
	}
}

func TestNonBoolFiltersStillBindStrings(t *testing.T) {
	filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?title=it's", nil), whereBoolFields())
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	_, args := selectSQL(filters, "things")
	if len(args) != 1 {
		t.Fatalf("got %d args (%v), want 1", len(args), args)
	}
	if s, ok := args[0].(string); !ok || s == "" {
		t.Errorf("bound %T(%v), want non-empty string", args[0], args[0])
	}
}

func TestBoolFilterRefusesNonParseBool(t *testing.T) {
	fields := []schema.Field{{Name: "published", Type: schema.Bool}}
	for _, v := range []string{"maybe", "yes", "on", "2", ""} {
		if _, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?published="+v, nil), fields); err == nil {
			t.Errorf("published=%q accepted", v)
		}
	}
	for _, v := range []string{"1", "t", "T", "TRUE", "true", "True", "0", "f", "F", "FALSE", "false", "False"} {
		if _, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?published="+v, nil), fields); err != nil {
			t.Errorf("published=%q refused: %v", v, err)
		}
	}
}

func TestWhereBoolValuesBindAsBools(t *testing.T) {
	cond := BuildPredicate(mustParseWith(t, whereBoolFields(), `{"field":"published","value":"true"}`))
	if len(cond.Args) != 1 || cond.Args[0] != true {
		t.Fatalf("args = %#v, want [true]", cond.Args)
	}
}

func TestWhereBoolInValuesBindAsBools(t *testing.T) {
	cond := BuildPredicate(mustParseWith(t, whereBoolFields(), `{"field":"published","op":"in","values":["true","false"]}`))
	if len(cond.Args) != 2 || cond.Args[0] != true || cond.Args[1] != false {
		t.Fatalf("args = %#v, want [true false]", cond.Args)
	}
}

func TestWhereNonBoolValuesStayStrings(t *testing.T) {
	cond := BuildPredicate(mustParseWith(t, whereBoolFields(), `{"field":"title","value":"true"}`))
	if len(cond.Args) != 1 || cond.Args[0] != "true" {
		t.Fatalf("args = %#v, want [\"true\"]", cond.Args)
	}
}

// --- Typed coercion, Postgres storability, determinism, LikeClause ---

func TestCoerceValueRefusesValuesPostgresCannotBind(t *testing.T) {
	for _, tc := range []struct {
		t   schema.FieldType
		raw string
	}{
		{schema.String, "a\xffb"}, {schema.String, "a\x00b"}, {schema.Text, "\xc3"},
		{schema.Enum, "x\x00"}, {schema.UUID, "\xff"}, {schema.Relation, "a\x00"},
		{schema.Decimal, "1e1001"}, {schema.Decimal, "1e-1001"}, {schema.Decimal, "1e99999999999999999999"},
		{schema.Timestamp, "0000-01-01"}, {schema.Timestamp, "0000-12-31T23:00:00Z"},
		{schema.Timestamp, "0001-01-01T00:30:00+01:00"}, {schema.Date, "0000-01-01"},
	} {
		if _, err := CoerceValue("f", tc.t, tc.raw); err == nil {
			t.Errorf("CoerceValue(%s, %q) accepted", fieldTypeName(tc.t), tc.raw)
		}
	}
	for _, tc := range []struct {
		t   schema.FieldType
		raw string
	}{
		{schema.String, "héllo ✓"}, {schema.Decimal, "1e1000"}, {schema.Decimal, "-2.5E-1000"},
		{schema.Timestamp, "0001-01-01"}, {schema.Date, "0001-01-01"},
	} {
		if _, err := CoerceValue("f", tc.t, tc.raw); err != nil {
			t.Errorf("CoerceValue(%s, %q): %v", fieldTypeName(tc.t), tc.raw, err)
		}
	}
	fields := []schema.Field{{Name: "title", Type: schema.String}}
	for _, raw := range []string{"title=a%FFb", "title_like=a%00b", "title_in=ok,a%FFb"} {
		if _, err := parseRaw(t, raw, fields); err == nil {
			t.Errorf("?%s accepted", raw)
		}
	}
	for _, raw := range []string{
		`{"field":"title","value":"a\u0000b"}`,
		`{"field":"title","op":"like","value":"a\u0000b"}`,
		`{"field":"title","op":"in","values":["a","b\u0000"]}`,
	} {
		if _, err := ParseWhere(raw, fields); err == nil {
			t.Errorf("?where=%s accepted", raw)
		}
	}
	if _, err := ValidatePredicate(&Predicate{Field: "title", Op: OpLike, Value: "\xff"}, fields); err == nil {
		t.Errorf("ValidatePredicate accepted invalid UTF-8 like")
	}
}

func TestParseFiltersIsDeterministic(t *testing.T) {
	fields := []schema.Field{
		{Name: "score", Type: schema.Int},
		{Name: "status", Type: schema.String},
		{Name: "tag", Type: schema.String},
	}
	q := url.Values{
		"score": {"5"}, "score_gt": {"3"}, "status_in": {"a,b"},
		"status": {"a"}, "tag_like": {"x"}, "tag_ne": {"y"},
	}
	first, err := ParseFiltersValues(q, fields)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	for i := range 200 {
		if got, err := ParseFiltersValues(q, fields); err != nil || !reflect.DeepEqual(got, first) {
			t.Fatalf("parse %d: %v / %v", i, got, err)
		}
	}
	has := map[FilterOp]bool{}
	for _, f := range first {
		if f.Field == "score" {
			has[f.Op] = true
		}
	}
	if !has[OpEq] || !has[OpGt] {
		t.Fatalf("score=5&score_gt=3 missing eq/gt: %v", first)
	}
}

func TestCoerceValueByType(t *testing.T) {
	for _, c := range []struct {
		t    schema.FieldType
		raw  string
		want any
	}{
		{schema.Int, "42", int64(42)}, {schema.Int, "-7", int64(-7)},
		{schema.Float, "1.5", 1.5}, {schema.Float, "2e3", 2000.0},
		{schema.Decimal, "1.2500", "1.2500"},
		{schema.Bool, "true", true}, {schema.Bool, "0", false}, {schema.Bool, "T", true},
		{schema.Timestamp, "2026-10-27T10:00:00Z", "2026-10-27T10:00:00.000000Z"},
		{schema.Timestamp, "2026-10-27T10:00:00.123456+02:00", "2026-10-27T08:00:00.123456Z"},
		{schema.Timestamp, "2026-10-27T10:00:00.1234567Z", "2026-10-27T10:00:00.123456Z"},
		{schema.Timestamp, "2026-10-27", "2026-10-27T00:00:00.000000Z"},
		{schema.Timestamp, "2026-10-27T10:00", "2026-10-27T10:00:00.000000Z"},
		{schema.Timestamp, "2026-10-27T10:00:30.5", "2026-10-27T10:00:30.500000Z"},
		{schema.Timestamp, "2026-10-27 10:00:30", "2026-10-27T10:00:30.000000Z"},
		{schema.Date, "2026-10-27", "2026-10-27"},
		{schema.String, "anything", "anything"}, {schema.UUID, "not-a-uuid", "not-a-uuid"},
	} {
		if got, err := CoerceValue("f", c.t, c.raw); err != nil || got != c.want {
			t.Errorf("CoerceValue(%s, %q) = %#v, %v; want %#v", fieldTypeName(c.t), c.raw, got, err, c.want)
		}
	}
	for _, c := range []struct {
		t   schema.FieldType
		raw string
	}{
		{schema.Int, "abc"}, {schema.Int, "1.5"}, {schema.Int, "1e3"}, {schema.Int, ""},
		{schema.Int, "0x10"}, {schema.Int, "1_000"},
		{schema.Float, "abc"}, {schema.Float, "NaN"}, {schema.Float, "Inf"}, {schema.Float, "0x1p-2"}, {schema.Float, "1_0"},
		{schema.Decimal, "abc"}, {schema.Decimal, "Infinity"}, {schema.Decimal, "0x10"},
		{schema.Bool, "yes"}, {schema.Bool, "on"}, {schema.Bool, ""},
		{schema.Timestamp, "yesterday"}, {schema.Timestamp, "2026-13-01"},
		{schema.Date, "2026-02-30"}, {schema.Date, "2026-10-27T00:00:00Z"},
	} {
		if got, err := CoerceValue("f", c.t, c.raw); err == nil || !strings.Contains(err.Error(), `"f"`) {
			t.Errorf("CoerceValue(%s, %q) = %#v, %v; want error naming f", fieldTypeName(c.t), c.raw, got, err)
		}
	}
}

func TestTimestampFilterBindsStoredLayout(t *testing.T) {
	fields := []schema.Field{{Name: "at", Type: schema.Timestamp}}
	got, err := ParseFiltersValues(url.Values{"at": {"2026-10-27T10:00:00Z"}}, fields)
	if err != nil || len(got) != 1 || got[0].BindValue() != "2026-10-27T10:00:00.000000Z" {
		t.Fatalf("BindValue = %v, %v", got, err)
	}
	if v := TypedBind(schema.Timestamp, "2026-10-27"); v != "2026-10-27T00:00:00.000000Z" {
		t.Errorf("TypedBind = %#v", v)
	}
}

func TestValueSurfacesRefuseWrongType(t *testing.T) {
	fields := []schema.Field{{Name: "n", Type: schema.Int}, {Name: "on", Type: schema.Bool}}
	for _, q := range []string{"n=abc", "n_gt=1.5", "n_in=1,abc", "on=yes", "on_in=true,nope"} {
		if _, err := parseRaw(t, q, fields); err == nil {
			t.Errorf("ParseFiltersValues(%s) accepted mistyped value", q)
		}
	}
	if _, err := parseRaw(t, "n=abc", fields, Lenient()); err == nil {
		t.Errorf("Lenient accepted n=abc")
	}
	for _, js := range []string{
		`{"field":"n","value":"abc"}`,
		`{"field":"n","op":"in","values":["1","x"]}`,
		`{"or":[{"field":"on","value":"true"},{"field":"on","value":"yes"}]}`,
	} {
		if _, err := ParseWhere(js, fields); err == nil {
			t.Errorf("ParseWhere(%s) accepted mistyped value", js)
		}
	}
	if _, err := ValidatePredicate(&Predicate{Field: "n", Op: OpLt, Value: "x"}, fields); err == nil {
		t.Errorf("ValidatePredicate accepted n < x")
	}
	p, err := ValidatePredicate(&Predicate{Field: "n", Op: OpIn, Values: []string{"1", "2"}}, fields)
	if err != nil {
		t.Fatalf("ValidatePredicate: %v", err)
	}
	if c := BuildPredicate(p); fmt.Sprint(c.Args) != "[1 2]" || reflect.TypeOf(c.Args[0]) != reflect.TypeFor[int64]() {
		t.Fatalf("args = %#v, want int64 binds", c.Args)
	}
}

func TestLikeClauseFoldsCase(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	fs, err := parseRaw(t, "status_like="+url.QueryEscape("OP%"), fields)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if sql, args := LikeClause("status", 1, fs[0].Value); sql != `LOWER(status) LIKE $1 ESCAPE '\'` || args != `%op\%%` {
		t.Fatalf("LikeClause = %q, %q", sql, args)
	}
	c := BuildPredicate(mustParseWith(t, fields, `{"field":"status","op":"like","value":"OP"}`))
	if c.SQL != `(LOWER(status) LIKE $1 ESCAPE '\')` || c.Args[0] != "%op%" {
		t.Fatalf("where like = %q %v", c.SQL, c.Args)
	}
}

func TestYearZeroFilterRefused(t *testing.T) {
	for _, c := range []struct {
		t   schema.FieldType
		raw string
	}{
		{schema.Date, "0000-01-01"},
		{schema.Timestamp, "0000-06-01T00:00:00Z"},
		{schema.Timestamp, "9999-12-31T23:00:00-01:00"},
		{schema.Timestamp, "0000-06-01"},
		{schema.Timestamp, "0001-01-01T00:30:00+01:00"},
	} {
		if v, err := CoerceValue("at", c.t, c.raw); err == nil {
			t.Errorf("CoerceValue(%s, %q) = %#v, want refused", fieldTypeName(c.t), c.raw, v)
		}
	}
	if _, err := CoerceValue("at", schema.Date, "0001-01-01"); err != nil {
		t.Errorf("year 1 date refused: %v", err)
	}
}

// --- OpNe & ValidatePredicate ---

func TestOpNeQuerySuffixParses(t *testing.T) {
	fs, err := ParseFiltersValues(url.Values{"status_ne": {"archived"}}, predFields())
	if err != nil || len(fs) != 1 || fs[0].Op != OpNe || fs[0].Field != "status" || fs[0].Value != "archived" {
		t.Fatalf("filters = %+v, %v", fs, err)
	}
}

func TestOpNeFilterSuffixTableEntry(t *testing.T) {
	for _, s := range FilterSuffixes {
		if s.Suffix == "_ne" && s.Op == OpNe {
			return
		}
	}
	t.Fatal("FilterSuffixes missing {\"_ne\", OpNe}")
}

func TestOpNeBuildsNotEqualSQL(t *testing.T) {
	c := BuildPredicate(mustParse(t, `{"field":"status","op":"ne","value":"archived"}`))
	if c.SQL != `(status != $1)` || len(c.Args) != 1 || c.Args[0] != "archived" {
		t.Fatalf("got %q %v", c.SQL, c.Args)
	}
}

func TestOpNeAppliesToQueryBuilder(t *testing.T) {
	fs, err := ParseFiltersValues(url.Values{"status_ne": {"archived"}}, predFields())
	if err != nil {
		t.Fatal(err)
	}
	cb := query.Count("t")
	applyFilters(cb, fs)
	if sql, _ := cb.Build(); !strings.Contains(sql, "status != $") {
		t.Fatalf("applyFilters did not render !=: %q", sql)
	}
}

func TestOpNeBoolCoerced(t *testing.T) {
	c := BuildPredicate(mustParseWith(t, vpFields(), `{"field":"active","op":"ne","value":"true"}`))
	if len(c.Args) != 1 || c.Args[0] != true {
		t.Fatalf("args = %#v, want [true]", c.Args)
	}
}

func TestOpNeNoNullArm(t *testing.T) {
	c := BuildPredicate(mustParse(t, `{"field":"status","op":"ne","value":"x"}`))
	if strings.Contains(strings.ToUpper(c.SQL), "IS NULL") {
		t.Fatalf("OpNe added IS NULL: %q", c.SQL)
	}
}

func TestWhereLikeOnIntRefused(t *testing.T) {
	if _, err := ParseWhere(`{"field":"score","op":"like","value":"1"}`, predFields()); err == nil {
		t.Fatal("like on Int must be refused")
	}
}

func TestWhereLikeOnBoolRefused(t *testing.T) {
	fields := append(predFields(), schema.Field{Name: "active", Type: schema.Bool})
	if _, err := ParseWhere(`{"field":"active","op":"like","value":"tru"}`, fields); err == nil {
		t.Fatal("like on Bool must be refused")
	}
}

func TestWhereComparisonOnBoolRefused(t *testing.T) {
	fields := append(predFields(), schema.Field{Name: "active", Type: schema.Bool})
	if _, err := ParseWhere(`{"field":"active","op":"gt","value":"false"}`, fields); err == nil {
		t.Fatal("gt on Bool must be refused")
	}
}

func TestWhereRangeOnJSONRefused(t *testing.T) {
	fields := append(predFields(), schema.Field{Name: "payload", Type: schema.JSON})
	for _, op := range []string{"gt", "gte", "lt", "lte"} {
		if _, err := ParseWhere(`{"field":"payload","op":"`+op+`","value":"1"}`, fields); err == nil {
			t.Errorf("%s on JSON must be refused", op)
		}
	}
}

func TestWhereNeSuitsEveryType(t *testing.T) {
	for _, tc := range []struct {
		f     schema.Field
		value string
	}{
		{schema.Field{Name: "s", Type: schema.String}, "x"},
		{schema.Field{Name: "i", Type: schema.Int}, "7"},
		{schema.Field{Name: "b", Type: schema.Bool}, "true"},
		{schema.Field{Name: "d", Type: schema.Date}, "2026-10-27"},
	} {
		if _, err := ParseWhere(`{"field":"`+tc.f.Name+`","op":"ne","value":"`+tc.value+`"}`, []schema.Field{tc.f}); err != nil {
			t.Errorf("ne on %s refused: %v", tc.f.Name, err)
		}
	}
}

func TestValidatePredicateNilOK(t *testing.T) {
	if p, err := ValidatePredicate(nil, vpFields()); err != nil || p != nil {
		t.Fatalf("nil predicate: (%#v, %v)", p, err)
	}
}

func TestValidatePredicateAcceptsValidTree(t *testing.T) {
	p := &Predicate{Or: true, Children: []Predicate{
		{Field: "status", Op: OpEq, Value: "open"},
		{Children: []Predicate{
			{Field: "score", Op: OpGte, Value: "10"},
			{Field: "status", Op: OpIn, Values: []string{"a", "b"}},
		}},
	}}
	if _, err := ValidatePredicate(p, vpFields()); err != nil {
		t.Fatalf("valid tree refused: %v", err)
	}
}

func TestValidatePredicateDefaultsMissingOpToEquality(t *testing.T) {
	input := &Predicate{Children: []Predicate{{Field: "score", Value: "42"}}}
	resolved, err := ValidatePredicate(input, vpFields())
	if err != nil || input.Children[0].Op != "" || resolved.Children[0].Op != OpEq {
		t.Fatalf("default op: err=%v input=%q resolved=%q", err, input.Children[0].Op, resolved.Children[0].Op)
	}
	if c := BuildPredicate(resolved); c.SQL != "((score = $1))" || len(c.Args) != 1 || c.Args[0] != int64(42) {
		t.Fatalf("typed equality = %q %#v", c.SQL, c.Args)
	}
}

func TestValidatePredicateRejectsValuesWithoutOp(t *testing.T) {
	if _, err := ValidatePredicate(&Predicate{Field: "status", Values: []string{"open", "closed"}}, vpFields()); err == nil {
		t.Error("omitted op silently ignored values")
	}
}

func TestValidatePredicateSetsBoolMarker(t *testing.T) {
	p, err := ValidatePredicate(&Predicate{Field: "active", Op: OpEq, Value: "true"}, vpFields())
	if err != nil || p.colType != schema.Bool {
		t.Fatalf("Bool marker: %+v, %v", p, err)
	}
	if c := BuildPredicate(p); c.Args[0] != true {
		t.Fatalf("arg = %#v, want true", c.Args[0])
	}
	q, err := ValidatePredicate(&Predicate{Field: "status", Op: OpEq, Value: "x", colType: schema.Bool}, vpFields())
	if err != nil || q.colType == schema.Bool {
		t.Fatalf("Bool marker not reset: %+v, %v", q, err)
	}
}

func TestValidatePredicateResolvesWireAlias(t *testing.T) {
	if p, err := ValidatePredicate(&Predicate{Field: "dueDate", Op: OpEq, Value: "2026-10-01"}, vpFields()); err != nil || p.Field != "due_on" {
		t.Fatalf("wire alias = %+v, %v", p, err)
	}
}

func TestValidatePredicateRefusesMetaCharsField(t *testing.T) {
	if _, err := ValidatePredicate(&Predicate{Field: "id; DROP TABLE x; --", Op: OpEq, Value: "1"}, vpFields()); err == nil {
		t.Fatal("metachar field must be refused")
	}
}

func TestValidatePredicateRefusesUnknownField(t *testing.T) {
	if _, err := ValidatePredicate(&Predicate{Field: "nope", Op: OpEq, Value: "x"}, vpFields()); err == nil {
		t.Fatal("unknown field must be refused")
	}
}

func TestValidatePredicateRefusesHiddenField(t *testing.T) {
	if _, err := ValidatePredicate(&Predicate{Field: "secret", Op: OpEq, Value: "x"}, vpFields()); err == nil {
		t.Fatal("Hidden field must be refused")
	}
}

func TestValidatePredicateRefusesNoQueryField(t *testing.T) {
	_, err := ValidatePredicate(&Predicate{Field: "card", Op: OpEq, Value: "4111"}, vpFields())
	if err == nil || !strings.Contains(err.Error(), "cannot be filtered") {
		t.Fatalf("NoQuery refusal = %v", err)
	}
}

func TestValidatePredicateRefusesLikeOnNonText(t *testing.T) {
	if _, err := ValidatePredicate(&Predicate{Field: "score", Op: OpLike, Value: "1"}, vpFields()); err == nil {
		t.Fatal("like on Int must be refused")
	}
}

func TestValidatePredicateRefusesEmptyIn(t *testing.T) {
	if _, err := ValidatePredicate(&Predicate{Field: "status", Op: OpIn}, vpFields()); err == nil {
		t.Fatal("empty OpIn must be refused")
	}
}

func TestValidatePredicateLeavesInputUntouched(t *testing.T) {
	in := &Predicate{Or: true, Children: []Predicate{
		{Field: "dueDate", Op: OpEq, Value: "2026-10-01"},
		{Field: "active", Op: OpEq, Value: "true", Values: []string{"x"}},
	}}
	resolved, err := ValidatePredicate(in, vpFields())
	if err != nil {
		t.Fatal(err)
	}
	if in.Field != "" || !in.Or || len(in.Children) != 2 || in.Children[0].Field != "dueDate" || in.Children[1].colType == schema.Bool {
		t.Fatalf("input mutated: %#v", in)
	}
	if resolved.Children[0].Field != "due_on" || resolved.Children[1].colType != schema.Bool {
		t.Fatalf("resolved copy incomplete: %#v", resolved)
	}
	resolved.Children[1].Values = append(resolved.Children[1].Values, "y")
	if len(in.Children[1].Values) != 1 {
		t.Fatal("resolved copy shares Values backing array")
	}
}

func TestValidatePredicateSharedTreeNoRace(t *testing.T) {
	shared := &Predicate{Or: true, Children: []Predicate{
		{Field: "status", Op: OpEq, Value: "open"},
		{Field: "dueDate", Op: OpGte, Value: "2026-10-01"},
		{Field: "active", Op: OpEq, Value: "true"},
	}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				resolved, err := ValidatePredicate(shared, vpFields())
				if err != nil || BuildPredicate(resolved).SQL == "" {
					t.Errorf("shared tree failed: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestValidatePredicateRefusesEmptyGroup(t *testing.T) {
	for _, p := range []*Predicate{{Or: true, Children: []Predicate{}}, {}} {
		if _, err := ValidatePredicate(p, vpFields()); err == nil {
			t.Fatalf("empty group %#v must be refused", p)
		}
	}
}

func TestValidatePredicateRefusesGroupWithField(t *testing.T) {
	p := &Predicate{Field: "status", Children: []Predicate{{Field: "status", Op: OpEq, Value: "x"}}}
	if _, err := ValidatePredicate(p, vpFields()); err == nil {
		t.Fatal("node that is both leaf and group must be refused")
	}
}

func TestValidatePredicateDepthBounded(t *testing.T) {
	p := &Predicate{Field: "status", Op: OpEq, Value: "x"}
	for range maxPredicateDepth {
		p = &Predicate{Children: []Predicate{*p}}
	}
	if _, err := ValidatePredicate(p, vpFields()); err == nil {
		t.Fatal("over-depth tree must be refused")
	}
}

func TestValidatePredicateNodeCountBounded(t *testing.T) {
	kids := make([]Predicate, maxPredicateNodes+1)
	for i := range kids {
		kids[i] = Predicate{Field: "status", Op: OpEq, Value: "x"}
	}
	if _, err := ValidatePredicate(&Predicate{Children: kids}, vpFields()); err == nil {
		t.Fatal("over-cap node count must be refused")
	}
}

// --- Request vs url.Values equivalence & WireName parity ---

func TestParseFilters_ValuesEquiv(t *testing.T) {
	fields := []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "score", Type: schema.Int},
		{Name: "tag", Type: schema.String},
	}
	for _, raw := range []string{
		"", "status=active", "status=active&score_gt=10&tag_in=a,b,c",
		"score_gte=5&score_lte=100", "unknownkey=value", "status=active&_internal=1", "q=hello",
	} {
		t.Run(raw, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/things?"+raw, nil)
			viaReq, reqErr := ParseFilters(r, fields)
			viaValues, valuesErr := ParseFiltersValues(r.URL.Query(), fields)
			requireSameOutcome(t, reqErr, valuesErr)
			if !filtersEqualAsSet(viaReq, viaValues) {
				t.Fatalf("filter divergence: req=%v values=%v", viaReq, viaValues)
			}
		})
	}
}

func TestParseSort_ValuesEquiv(t *testing.T) {
	fields := []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "score", Type: schema.Int},
	}
	for _, raw := range []string{"", "sort=score", "sort=-status", "sort=score&sort=-status", "sort=score,-status", "sort=unknown"} {
		t.Run(raw, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/things?"+raw, nil)
			viaReq, reqErr := ParseSort(r, fields)
			viaValues, valuesErr := ParseSortValues(r.URL.Query(), fields)
			requireSameOutcome(t, reqErr, valuesErr)
			if !sortsEqual(viaReq, viaValues) {
				t.Fatalf("sort divergence: req=%v values=%v", viaReq, viaValues)
			}
		})
	}
}

func requireSameOutcome(t *testing.T, reqErr, valuesErr error) {
	t.Helper()
	if (reqErr != nil) != (valuesErr != nil) {
		t.Fatalf("error divergence: req=%v values=%v", reqErr, valuesErr)
	}
	if reqErr != nil && reqErr.Error() != valuesErr.Error() {
		t.Fatalf("error message divergence: req=%q values=%q", reqErr, valuesErr)
	}
}

func sortsEqual(a, b []ParsedSort) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func filtersEqualAsSet(a, b []ParsedFilter) bool {
	if len(a) != len(b) {
		return false
	}
	counts := make(map[ParsedFilter]int, len(a))
	for _, f := range a {
		counts[f]++
	}
	for _, f := range b {
		counts[f]--
		if counts[f] < 0 {
			return false
		}
	}
	return true
}

func TestWireName_SortAcceptsAliasAndResolvesToColumn(t *testing.T) {
	sorts, err := ParseSortValues(url.Values{"sort": {"writer"}}, aliasedFields())
	if err != nil || len(sorts) != 1 || sorts[0].Field != "author_id" {
		t.Fatalf("sort=writer = %+v, %v", sorts, err)
	}
}

func TestWireName_SortStillAcceptsColumnName(t *testing.T) {
	sorts, err := ParseSortValues(url.Values{"sort": {"author_id"}}, aliasedFields())
	if err != nil || len(sorts) != 1 || sorts[0].Field != "author_id" {
		t.Fatalf("sort=author_id = %+v, %v", sorts, err)
	}
}

func TestWireName_WhereAcceptsAliasAndResolvesToColumn(t *testing.T) {
	p := mustParseWith(t, aliasedFields(), `{"field":"writer","op":"eq","value":"alice"}`)
	if p.Field != "author_id" || !strings.Contains(BuildPredicate(p).SQL, "author_id") {
		t.Fatalf("where alias = %+v / %q", p, BuildPredicate(p).SQL)
	}
}

func TestWireName_WhereResolvesAliasInNestedGroup(t *testing.T) {
	p := mustParseWith(t, aliasedFields(), `{"or":[{"field":"writer","op":"eq","value":"a"},{"field":"id","op":"gt","value":"1"}]}`)
	sql := BuildPredicate(p).SQL
	if !strings.Contains(sql, "author_id") || strings.Contains(sql, "writer") {
		t.Fatalf("nested alias SQL = %q", sql)
	}
}

func TestWireName_HiddenFieldUnreachableUnderAliasOnSortAndWhere(t *testing.T) {
	for _, name := range []string{"secret_col", "leaky"} {
		if _, err := ParseSortValues(url.Values{"sort": {name}}, aliasedFields()); err == nil {
			t.Errorf("?sort=%s on hidden field allowed", name)
		}
		if _, err := ParseWhere(`{"field":"`+name+`","op":"eq","value":"x"}`, aliasedFields()); err == nil {
			t.Errorf("?where on hidden field %q allowed", name)
		}
	}
}
