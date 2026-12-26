package filter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func bracketFields() []schema.Field {
	return []schema.Field{
		{Name: "check", Type: schema.String},
		{Name: "check_in", Type: schema.String},
		{Name: "price", Type: schema.Int},
		{Name: "price_gte", Type: schema.Int},
		{Name: "opt_in", Type: schema.Bool},
		{Name: "title", Type: schema.String},
		{Name: "author_id", Type: schema.Int, WireName: "writer"},
		{Name: "secret", Type: schema.String, Hidden: true},
		{Name: "ssn", Type: schema.String, NoQuery: true},
	}
}

func predFields() []schema.Field {
	return []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "priority", Type: schema.String},
		{Name: "assignee", Type: schema.String},
		{Name: "score", Type: schema.Int},
		{Name: "secret", Type: schema.String, Hidden: true},
	}
}

func parseRaw(t *testing.T, raw string, fields []schema.Field, opts ...FilterOption) ([]ParsedFilter, error) {
	t.Helper()
	q, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatalf("ParseQuery(%q): %v", raw, err)
	}
	return ParseFiltersValues(q, fields, opts...)
}

func wantReason(t *testing.T, raw string, err error, reason i18n.Phrase) {
	t.Helper()
	var ie *i18n.Error
	if err == nil || !errors.As(err, &ie) || ie.Reason != reason {
		t.Fatalf("?%s: error %v, want %s", raw, err, reason.Key())
	}
}

func mustParseWith(t *testing.T, fields []schema.Field, raw string) *Predicate {
	t.Helper()
	p, err := ParseWhere(raw, fields)
	if err != nil {
		t.Fatalf("ParseWhere(%s): %v", raw, err)
	}
	return p
}

func mustParse(t *testing.T, raw string) *Predicate {
	t.Helper()
	return mustParseWith(t, predFields(), raw)
}

func tagListQuery(n int) string {
	var b strings.Builder
	b.WriteString("/?tag_in=")
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "v%d", i)
	}
	return b.String()
}

func selectSQL(filters []ParsedFilter, table string) (string, []any) {
	qb := query.Select("*").From(table)
	ApplyToQuery(qb, filters)
	return qb.Build()
}

func countSQL(filters []ParsedFilter, table string) (string, []any) {
	cb := query.Count(table)
	ApplyToCountQuery(cb, filters)
	return cb.Build()
}

// --- Bracket keys ---

func TestBracketFormEveryOperator(t *testing.T) {
	for _, tc := range []struct {
		raw, field, value string
		op                FilterOp
	}{
		{"check_in[eq]=2026-11-01", "check_in", "2026-11-01", OpEq},
		{"check[eq]=a", "check", "a", OpEq},
		{"title[ne]=x", "title", "x", OpNe},
		{"price[gt]=5", "price", "5", OpGt},
		{"price[gte]=5", "price", "5", OpGte},
		{"price_gte[gte]=5", "price_gte", "5", OpGte},
		{"price[lt]=5", "price", "5", OpLt},
		{"price[lte]=5", "price", "5", OpLte},
		{"title[like]=foo", "title", "foo", OpLike},
		{"check[in]=a", "check", "a", OpIn},
		{"opt_in[eq]=true", "opt_in", "true", OpEq},
		{"writer[gte]=3", "author_id", "3", OpGte},
	} {
		fs, err := parseRaw(t, tc.raw, bracketFields())
		if err != nil || len(fs) != 1 || fs[0].Field != tc.field || fs[0].Op != tc.op || fs[0].Value != tc.value {
			t.Fatalf("?%s: parsed %+v, err=%v; want %s %s %q", tc.raw, fs, err, tc.field, tc.op, tc.value)
		}
	}
	for _, op := range BracketOps {
		if op != OpEq && SuffixKey("x", op) != "x_"+string(op) {
			t.Errorf("bracket word %q != suffix %q", op, SuffixKey("x", op))
		}
	}
}

func TestBracketInReadsEveryOccurrence(t *testing.T) {
	fs, err := parseRaw(t, "check[in]=a,b&check[in]=c", bracketFields())
	if err != nil || len(fs) != 3 {
		t.Fatalf("check[in]: %+v, %v; want 3 values", fs, err)
	}
	sql, args := selectSQL(fs, "t")
	if !strings.Contains(sql, `"check" IN ($1,$2,$3)`) || len(args) != 3 {
		t.Fatalf("SQL %q args %v, want one 3-value IN", sql, args)
	}
}

func TestSuffixAndBracketInAreTwoKeys(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	fs, err := parseRaw(t, "status_in=a,b&status[in]=c", fields)
	if err != nil {
		t.Fatal(err)
	}
	sql, _ := selectSQL(fs, "t")
	if strings.Count(sql, " IN (") != 2 || fs[0].SameINList(fs[len(fs)-1]) {
		t.Fatalf("SQL %q: want two distinct IN lists ANDed", sql)
	}
}

func assertAmbiguousKey(t *testing.T, raw string, names []string) {
	t.Helper()
	for _, opts := range [][]FilterOption{nil, {Lenient()}} {
		fs, err := parseRaw(t, raw, bracketFields(), opts...)
		if len(fs) != 0 {
			t.Fatalf("?%s: built %+v from an ambiguous key", raw, fs)
		}
		wantReason(t, raw, err, reasonAmbiguousFilter)
		for _, n := range names {
			if !strings.Contains(err.Error(), n) {
				t.Errorf("?%s: error %q does not name %s", raw, err, n)
			}
		}
	}
}

func TestAmbiguousBareKeyRefused(t *testing.T) {
	assertAmbiguousKey(t, "check_in=x", []string{`"check_in"`, `"check"`, `"check_in[eq]"`, `"check[in]"`})
	assertAmbiguousKey(t, "price_gte=5", []string{`"price_gte"`, `"price"`, `"price_gte[eq]"`, `"price[gte]"`})

	fields := append(bracketFields(), schema.Field{Name: "writer_in", Type: schema.String})
	_, err := parseRaw(t, "writer_in=x", fields)
	wantReason(t, "writer_in=x", err, reasonAmbiguousFilter)

	fields = append(bracketFields(), schema.Field{Name: "ssn_in", Type: schema.String})
	_, err = parseRaw(t, "ssn_in=x", fields)
	wantReason(t, "ssn_in=x", err, reasonAmbiguousFilter)
	if fs, err := parseRaw(t, "ssn_in[eq]=x", fields); err != nil || len(fs) != 1 || fs[0].Field != "ssn_in" {
		t.Fatalf("ssn_in[eq]=x: %+v, %v", fs, err)
	}
}

func TestHiddenFieldMakesNoAmbiguity(t *testing.T) {
	fields := append(bracketFields(), schema.Field{Name: "secret_in", Type: schema.String})
	fs, err := parseRaw(t, "secret_in=x", fields)
	if err != nil || len(fs) != 1 || fs[0].Field != "secret_in" || fs[0].Op != OpEq {
		t.Fatalf("secret_in=x beside Hidden secret: %+v, %v", fs, err)
	}
}

func TestUnambiguousKeysUnchanged(t *testing.T) {
	for _, tc := range []struct {
		raw, field string
		op         FilterOp
	}{
		{"opt_in=true", "opt_in", OpEq},
		{"check=a", "check", OpEq},
		{"title_like=a", "title", OpLike},
		{"price_lt=3", "price", OpLt},
		{"writer=3", "author_id", OpEq},
		{"writer_in=3", "author_id", OpIn},
	} {
		fs, err := parseRaw(t, tc.raw, bracketFields())
		if err != nil || len(fs) != 1 || fs[0].Field != tc.field || fs[0].Op != tc.op {
			t.Fatalf("?%s: %+v, %v; want %s %s", tc.raw, fs, err, tc.field, tc.op)
		}
	}
}

func TestPercentEncodedBrackets(t *testing.T) {
	for _, raw := range []string{"check_in%5Beq%5D=x", "check_in%5beq%5d=x", "check_in[eq%5D=x"} {
		fs, err := parseRaw(t, raw, bracketFields())
		if err != nil || len(fs) != 1 || fs[0].Field != "check_in" || fs[0].Op != OpEq {
			t.Fatalf("?%s: %+v, %v; want check_in = x", raw, fs, err)
		}
	}
}

func TestUnknownBracketOpRefused(t *testing.T) {
	for _, raw := range []string{"title[foo]=x", "title[]=x", "title[EQ]=x", "title[eq][eq]=x", "title[_in]=x"} {
		for _, opts := range [][]FilterOption{nil, {Lenient()}} {
			_, err := parseRaw(t, raw, bracketFields(), opts...)
			wantReason(t, raw, err, reasonUnknownBracketOp)
		}
	}
}

func assertBracketHiddenPair(t *testing.T, op string) {
	t.Helper()
	hidden, absent := "secret["+op+"]=x", "nosuch["+op+"]=x"
	_, hErr := parseRaw(t, hidden, bracketFields())
	_, aErr := parseRaw(t, absent, bracketFields())
	wantReason(t, hidden, hErr, reasonUnknownFilter)
	wantReason(t, absent, aErr, reasonUnknownFilter)
	if !sameErrorShape(hErr.Error(), aErr.Error(), "secret", "nosuch") {
		t.Fatalf("hidden vs absent differ:\n hidden: %v\n absent: %v", hErr, aErr)
	}
	for _, raw := range []string{hidden, absent} {
		if fs, err := parseRaw(t, raw, bracketFields(), Lenient()); err != nil || len(fs) != 0 {
			t.Fatalf("lenient ?%s: %+v, %v; want dropped", raw, fs, err)
		}
	}
}

func TestBracketHiddenFieldParity(t *testing.T) {
	for _, op := range []string{"eq", "like", "in", "gte", "foo"} {
		assertBracketHiddenPair(t, op)
	}
	_, err := parseRaw(t, "ssn[like]=1", bracketFields())
	wantReason(t, "ssn[like]=1", err, reasonNotFilterable)
}

func TestRepeatedBracketKey(t *testing.T) {
	_, err := parseRaw(t, "price[lt]=100&price[lt]=5", bracketFields())
	wantReason(t, "price[lt]=100&price[lt]=5", err, reasonRepeatedFilter)
	if !strings.Contains(err.Error(), `"price[lt]"`) {
		t.Fatalf("error %q does not name the bracket key", err)
	}
	if fs, err := parseRaw(t, "title=a&title[eq]=b", bracketFields()); err != nil || len(fs) != 2 {
		t.Fatalf("title=a&title[eq]=b: %+v, %v; want two ANDed equalities", fs, err)
	}
}

func TestBracketOpTypeChecked(t *testing.T) {
	_, err := parseRaw(t, "price[like]=1", bracketFields())
	wantReason(t, "price[like]=1", err, reasonOpTypeMismatch)
	_, err = parseRaw(t, "price[gte]=abc", bracketFields())
	wantReason(t, "price[gte]=abc", err, reasonValueType)
}

func TestBracketTypoSuggests(t *testing.T) {
	_, err := parseRaw(t, "titel[eq]=x", bracketFields())
	wantReason(t, "titel[eq]=x", err, reasonUnknownFilterHint)
	if !strings.Contains(err.Error(), `"title"`) {
		t.Fatalf("error %q does not suggest title", err)
	}
}

func TestKeySpeller(t *testing.T) {
	sp := NewKeySpeller("check", "check_in", "price", "price_gte", "opt_in", "title")
	for _, tc := range []struct {
		name, want string
		op         FilterOp
	}{
		{"check", "check[in]", OpIn},
		{"check_in", "check_in[eq]", OpEq},
		{"check", "check", OpEq},
		{"check", "check_ne", OpNe},
		{"check_in", "check_in_in", OpIn},
		{"price", "price[gte]", OpGte},
		{"price_gte", "price_gte[eq]", OpEq},
		{"price", "price_gt", OpGt},
		{"opt_in", "opt_in", OpEq},
		{"title", "title_like", OpLike},
	} {
		got := sp.Key(tc.name, tc.op)
		if got != tc.want {
			t.Errorf("Key(%s, %s) = %q, want %q", tc.name, tc.op, got, tc.want)
		}
		if name, op, ok, err := ReadKey(got, sp.Named); !ok || err != nil || name != tc.name || op != tc.op {
			t.Errorf("ReadKey(%q) = %s %s %v %v", got, name, op, ok, err)
		}
	}
}

// --- IN lists, caps, and repeated keys ---

func TestINKeysOnOneColumnAreANDed(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE t (id INTEGER, author_id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO t VALUES (1,1),(2,2),(3,3)`); err != nil {
		t.Fatal(err)
	}
	fields := []schema.Field{{Name: "author_id", Type: schema.Int, WireName: "writer"}}
	count := func(q url.Values) (int, string) {
		t.Helper()
		fs, err := ParseFiltersValues(q, fields)
		if err != nil {
			t.Fatal(err)
		}
		s, args := countSQL(fs, "t")
		var n int
		if err := db.QueryRowContext(context.Background(), s, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n, s
	}
	for _, tc := range []struct {
		q    url.Values
		want int
	}{
		{url.Values{"author_id_in": {"1,2"}, "writer_in": {"3"}}, 0},
		{url.Values{"author_id_in": {"1,2"}, "writer_in": {"2,3"}}, 1},
		{url.Values{"writer_in": {"1", "3"}}, 2},
	} {
		if n, s := count(tc.q); n != tc.want {
			t.Fatalf("%v matched %d rows, want %d; sql=%s", tc.q, n, tc.want, s)
		}
	}
}

func TestTopLevelINListOverCapErrors(t *testing.T) {
	fields := []schema.Field{{Name: "tag", Type: schema.String}}
	req := httptest.NewRequest(http.MethodGet, tagListQuery(MaxINListEntries+1), nil)
	filters, err := ParseFilters(req, fields)
	if err == nil {
		t.Fatalf("ParseFilters silently truncated %d entries to %d", MaxINListEntries+1, len(filters))
	}
	msg := err.Error()
	for _, sub := range []string{"tag", fmt.Sprint(MaxINListEntries + 1), fmt.Sprint(MaxINListEntries)} {
		if !strings.Contains(msg, sub) {
			t.Errorf("error %q missing %q", msg, sub)
		}
	}
}

func TestTopLevelINListAtCapAccepted(t *testing.T) {
	fields := []schema.Field{{Name: "tag", Type: schema.String}}
	req := httptest.NewRequest(http.MethodGet, tagListQuery(MaxINListEntries), nil)
	filters, err := ParseFilters(req, fields)
	if err != nil || len(filters) != MaxINListEntries {
		t.Fatalf("at cap (%d): len=%d err=%v", MaxINListEntries, len(filters), err)
	}
}

func assertSetPredicateSQL(t *testing.T, sql string) {
	t.Helper()
	hasSet := strings.Contains(sql, "IN (") || strings.Contains(sql, "OR")
	if !hasSet {
		t.Errorf("multi-value IN did not render a set predicate: %q", sql)
	}
}

func TestIN_MultiValueMatchesSet(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?status_in=active,pending", nil), fields)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	sql, args := selectSQL(filters, "notes")
	if len(args) != 2 {
		t.Fatalf("expected 2 bound args, got %v", args)
	}
	gotVals := map[string]bool{}
	for _, a := range args {
		if s, ok := a.(string); ok {
			gotVals[s] = true
		}
	}
	if !gotVals["active"] || !gotVals["pending"] {
		t.Fatalf("expected active and pending, got %v", args)
	}
	assertSetPredicateSQL(t, sql)
}

func TestIN_MultiValueCountQuery(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?status_in=active,pending,archived", nil), fields)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	sql, args := countSQL(filters, "notes")
	if len(args) != 3 {
		t.Fatalf("expected 3 bound args, got %v", args)
	}
	assertSetPredicateSQL(t, sql)
}

func TestIN_SingleValueUnchanged(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?status_in=active", nil), fields)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	sql, args := selectSQL(filters, "notes")
	if len(args) != 1 || args[0] != "active" || !strings.Contains(sql, "status") {
		t.Fatalf("single IN = %q %v", sql, args)
	}
}

func TestRepeatedInKeysUnion(t *testing.T) {
	fields := []schema.Field{{Name: "tag", Type: schema.String}}
	filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?tag_in=a&tag_in=b,c", nil), fields)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got := map[string]bool{}
	for _, f := range filters {
		if f.Op == OpIn {
			got[f.Value] = true
		}
	}
	for _, want := range []string{"a", "b", "c"} {
		if !got[want] {
			t.Errorf("lost value %q in %v", want, filters)
		}
	}
}

func TestRepeatedInKeysOverCapErrors(t *testing.T) {
	fields := []schema.Field{{Name: "tag", Type: schema.String}}
	b1 := strings.TrimSuffix(strings.Repeat("v,", MaxINListEntries), ",")
	req := httptest.NewRequest(http.MethodGet, "/?tag_in="+b1+"&tag_in=extra1,extra2", nil)
	_, err := ParseFilters(req, fields)
	if err == nil || !strings.Contains(err.Error(), "max") || !strings.Contains(err.Error(), fmt.Sprint(MaxINListEntries)) {
		t.Fatalf("over-cap repeated IN: err = %v", err)
	}
}

func TestRepeatedScalarFilterKeyRefused(t *testing.T) {
	fields := []schema.Field{
		{Name: "price", Type: schema.Int},
		{Name: "status", Type: schema.String},
		{Name: "author_id", Type: schema.Int, WireName: "writer"},
	}
	for _, tc := range []struct{ raw, key string }{
		{"price_lt=100&price_lt=5", "price_lt"},
		{"status=a&status=b", "status"},
		{"writer=1&writer=2", "writer"},
		{"status_ne=a&status_ne=a", "status_ne"},
		{"status=&status=b", "status"},
	} {
		for _, opts := range [][]FilterOption{nil, {Lenient()}} {
			_, err := parseRaw(t, tc.raw, fields, opts...)
			wantReason(t, tc.raw, err, reasonRepeatedFilter)
			if !strings.Contains(err.Error(), `"`+tc.key+`"`) {
				t.Fatalf("?%s: error %q does not name %q", tc.raw, err, tc.key)
			}
		}
	}
	fs, err := parseRaw(t, "price_lt=100&price_gt=5&status_in=a&status_in=b", fields)
	if err != nil || len(fs) != 4 {
		t.Fatalf("single scalar + repeated _in: %+v, %v", fs, err)
	}
}

func TestSplitINValuesBoundedStopsAtCap(t *testing.T) {
	huge := strings.Repeat("v,", 100_000-1) + "v"
	parts, total := SplitINValuesBounded([]string{huge}, MaxINListEntries)
	if total != 100_000 || len(parts) != MaxINListEntries+1 {
		t.Fatalf("bounded = (%d, %d), want (100000, %d)", total, len(parts), MaxINListEntries+1)
	}
	in := []string{"a,b", "c"}
	parts, total = SplitINValuesBounded(in, MaxINListEntries)
	if total != 3 || strings.Join(parts, ",") != strings.Join(SplitINValues(in), ",") {
		t.Fatalf("under-cap = %v (%d)", parts, total)
	}
	parts, total = SplitINValuesBounded([]string{strings.Repeat("a,", MaxINListEntries-1) + "a", "b,c"}, MaxINListEntries)
	if total != MaxINListEntries+2 || len(parts) != MaxINListEntries+1 {
		t.Fatalf("repeated keys: total=%d len=%d", total, len(parts))
	}
}

// --- Where predicates & decode details ---

func TestWhereEmptyIsNil(t *testing.T) {
	if p, err := ParseWhere("", predFields()); err != nil || p != nil {
		t.Fatalf("empty where: (%v, %v)", p, err)
	}
}

func TestWhereFlatLeaf(t *testing.T) {
	c := BuildPredicate(mustParse(t, `{"field":"status","op":"eq","value":"open"}`))
	if c.SQL != `(status = $1)` || len(c.Args) != 1 || c.Args[0] != "open" {
		t.Fatalf("got %q %v", c.SQL, c.Args)
	}
}

func TestWhereNestedOrAnd(t *testing.T) {
	raw := `{"or":[{"field":"status","value":"A"},{"and":[{"field":"priority","value":"high"},{"field":"assignee","value":"me"}]}]}`
	c := BuildPredicate(mustParse(t, raw))
	want := `((status = $1) OR ((priority = $2) AND (assignee = $3)))`
	if c.SQL != want || len(c.Args) != 3 || c.Args[0] != "A" || c.Args[1] != "high" || c.Args[2] != "me" {
		t.Fatalf("got %q %v", c.SQL, c.Args)
	}
}

func TestWhereDefaultOpIsEq(t *testing.T) {
	if c := BuildPredicate(mustParse(t, `{"field":"status","value":"x"}`)); !strings.Contains(c.SQL, "status = $1") {
		t.Fatalf("default op should be eq: %q", c.SQL)
	}
}

func TestWhereLikeEscapes(t *testing.T) {
	c := BuildPredicate(mustParse(t, `{"field":"status","op":"like","value":"50%"}`))
	if !strings.Contains(c.SQL, `LIKE $1 ESCAPE '\'`) || !strings.Contains(c.Args[0].(string), `\%`) {
		t.Fatalf("like escape: %q %v", c.SQL, c.Args)
	}
}

func TestWhereInParameterized(t *testing.T) {
	c := BuildPredicate(mustParse(t, `{"field":"status","op":"in","values":["a","b","c"]}`))
	if c.SQL != `(status IN ($1,$2,$3))` || len(c.Args) != 3 {
		t.Fatalf("in predicate: %q %v", c.SQL, c.Args)
	}
}

func TestWhereUnknownFieldRejected(t *testing.T) {
	if _, err := ParseWhere(`{"field":"nope","value":"x"}`, predFields()); err == nil {
		t.Fatal("unknown field must be rejected")
	}
}

func TestWhereHiddenFieldRejected(t *testing.T) {
	if _, err := ParseWhere(`{"field":"secret","op":"like","value":"a"}`, predFields()); err == nil {
		t.Fatal("Hidden field must be rejected in a where tree")
	}
}

func TestWhereUnknownOperatorRejected(t *testing.T) {
	if _, err := ParseWhere(`{"field":"status","op":"regex","value":"x"}`, predFields()); err == nil {
		t.Fatal("unknown operator must be rejected")
	}
}

func TestWhereInjectionPayloadIsBound(t *testing.T) {
	payload := `x'; DROP TABLE users;--`
	c := BuildPredicate(mustParse(t, `{"field":"status","value":"`+payload+`"}`))
	if strings.Contains(c.SQL, "DROP") || strings.Contains(c.SQL, payload) || c.SQL != `(status = $1)` || c.Args[0] != payload {
		t.Fatalf("payload binding failed: %q %v", c.SQL, c.Args)
	}
}

func TestWhereFieldNameCannotInject(t *testing.T) {
	if _, err := ParseWhere(`{"field":"status; DROP TABLE t","value":"x"}`, predFields()); err == nil {
		t.Fatal("SECURITY: metachar field name must be rejected")
	}
}

func TestWhereDepthBounded(t *testing.T) {
	raw := `{"field":"status","value":"x"}`
	for range maxPredicateDepth + 2 {
		raw = `{"and":[` + raw + `]}`
	}
	if _, err := ParseWhere(raw, predFields()); err == nil {
		t.Fatal("SECURITY: over-deep tree must be rejected")
	}
}

func TestWhereNodeCountBounded(t *testing.T) {
	kids := make([]string, maxPredicateNodes+5)
	for i := range kids {
		kids[i] = `{"field":"status","value":"x"}`
	}
	if _, err := ParseWhere(`{"and":[`+strings.Join(kids, ",")+`]}`, predFields()); err == nil {
		t.Fatal("SECURITY: over-wide tree must be rejected")
	}
}

func TestWhereAmbiguousNodeRejected(t *testing.T) {
	if _, err := ParseWhere(`{"field":"status","value":"x","or":[{"field":"status","value":"y"}]}`, predFields()); err == nil {
		t.Fatal("ambiguous node must be rejected")
	}
}

func TestWhereMalformedJSONRejected(t *testing.T) {
	if _, err := ParseWhere(`{"field":`, predFields()); err == nil {
		t.Fatal("malformed JSON must be rejected")
	}
}

func TestWhereDecodeDetailIsPhrased(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	cat := i18n.NewMapCatalog()
	for k, v := range map[string]string{
		"filter.where_invalid_node":  "where: nodo no válido: {{detail}}",
		"filter.where_invalid_json":  "where: JSON no válido: {{detail}}",
		"error.invalid_json":         "JSON no válido: {{detail}}",
		"json.decode.wrong_type":     "{{path}}: se esperaba {{expected}}, se recibió {{got}}",
		"json.decode.unexpected_end": "el cuerpo termina antes de que el valor JSON esté completo",
		"json.type.string":           "una cadena",
		"json.type.number":           "un número",
	} {
		cat.Set("es", k, i18n.Message{Text: v})
	}
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))

	for _, tc := range []struct{ raw, reason, want string }{
		{`{"field":5}`, "filter.where_invalid_node", "where: nodo no válido: JSON no válido: field: se esperaba una cadena, se recibió un número"},
		{`{"field":"status"`, "filter.where_invalid_json", "where: JSON no válido: el cuerpo termina antes de que el valor JSON esté completo"},
	} {
		_, err := ParseWhere(tc.raw, fields)
		var ie *i18n.Error
		if !errors.As(err, &ie) || ie.Reason.Key() != tc.reason {
			t.Fatalf("%s: %v, want %s", tc.raw, err, tc.reason)
		}
		if _, ok := ie.Params["detail"].(i18n.Phrased); !ok {
			t.Fatalf("%s: detail %T not phrased", tc.raw, ie.Params["detail"])
		}
		if got, _ := i18n.ErrorText(ctx, err, i18n.Phrase{}); got != tc.want {
			t.Fatalf("%s: es text %q, want %q", tc.raw, got, tc.want)
		}
		if strings.Contains(err.Error(), "rawPred") || strings.Contains(err.Error(), "Go ") {
			t.Fatalf("%s: %q names a Go type", tc.raw, err)
		}
	}
}

// --- Search & comma-separated sort ---

func TestSearchConditions_ShapeAndParens(t *testing.T) {
	conds, _ := SearchConditions([]string{"title", "body"}, "hello")
	if len(conds) != 1 {
		t.Fatalf("got %d conditions, want 1", len(conds))
	}
	sql := conds[0].SQL
	if !strings.HasPrefix(sql, "(") || !strings.HasSuffix(sql, ")") {
		t.Fatalf("not parenthesized: %q", sql)
	}
	for _, want := range []string{"LOWER(title)", "LOWER(body)", `ESCAPE '\'`, " OR "} {
		if !strings.Contains(sql, want) {
			t.Fatalf("missing %q in %q", want, sql)
		}
	}
}

func TestSearchConditions_ArgAlignment(t *testing.T) {
	conds, _ := SearchConditions([]string{"title", "body", "tags"}, "hello")
	if len(conds[0].Args) != 3 {
		t.Fatalf("got %d args, want 3", len(conds[0].Args))
	}
	for _, a := range conds[0].Args {
		if s, ok := a.(string); !ok || !strings.Contains(s, "hello") {
			t.Fatalf("arg %#v missing hello", a)
		}
	}
}

func TestSearchConditions_PlaceholderNumbering(t *testing.T) {
	conds, _ := SearchConditions([]string{"a", "b", "c"}, "x")
	sql := conds[0].SQL
	if !strings.Contains(sql, "$1") || !strings.Contains(sql, "$2") || !strings.Contains(sql, "$3") || strings.Contains(sql, "$4") {
		t.Fatalf("bad placeholders: %q", sql)
	}
}

func TestSearchConditions_TokenizationDedupCap(t *testing.T) {
	if conds, _ := SearchConditions([]string{"f"}, "alpha beta alpha"); len(conds) != 2 {
		t.Fatalf("dedup: got %d, want 2", len(conds))
	}
	many := "one two three four five six seven eight nine ten"
	if conds, _ := SearchConditions([]string{"f"}, many); len(conds) != MaxSearchTerms {
		t.Fatalf("cap: got %d, want %d", len(conds), MaxSearchTerms)
	}
}

func TestSearchConditions_BlankReturnsNil(t *testing.T) {
	for _, tc := range []struct {
		fields []string
		term   string
	}{
		{[]string{"f"}, ""}, {[]string{"f"}, "   "}, {nil, "hello"},
	} {
		if conds, _ := SearchConditions(tc.fields, tc.term); conds != nil {
			t.Fatalf("(%v, %q) should return nil, got %d", tc.fields, tc.term, len(conds))
		}
	}
}

func TestSearchConditions_UnicodeLowering(t *testing.T) {
	conds, _ := SearchConditions([]string{"f"}, "Café")
	if len(conds) != 1 || !strings.Contains(conds[0].Args[0].(string), "café") {
		t.Fatalf("unicode lowering failed: %v", conds)
	}
}

func TestSearchConditions_EscapesWildcards(t *testing.T) {
	for _, tc := range []struct{ term, want string }{{"50%", `\%`}, {"a_b", `\_`}} {
		conds, _ := SearchConditions([]string{"f"}, tc.term)
		if pat := conds[0].Args[0].(string); !strings.Contains(pat, tc.want) {
			t.Fatalf("%q not escaped in %q", tc.term, pat)
		}
	}
}

func TestSearchConditions_MultiTokenANDComposition(t *testing.T) {
	conds, _ := SearchConditions([]string{"title"}, "foo bar")
	if len(conds) != 2 || len(conds[0].Args) != 1 || len(conds[1].Args) != 1 || conds[0].Args[0] == conds[1].Args[0] {
		t.Fatalf("multi-token composition: %#v", conds)
	}
}

func TestSearchConditionsRefusesUnstorableText(t *testing.T) {
	for _, term := range []string{"a\xffb", "a\x00b"} {
		if _, err := SearchConditions([]string{"title"}, term); err == nil || !strings.Contains(err.Error(), `"q"`) {
			t.Errorf("?q=%q: err=%v, want refusal naming q", term, err)
		}
	}
	if conds, err := SearchConditions([]string{"title"}, "ünïcode ok"); err != nil || len(conds) != 2 {
		t.Fatalf("valid Unicode term: %v %v", conds, err)
	}
}

func TestSearchDeduplicatesCaseVariantsBeforeLimit(t *testing.T) {
	conds, err := SearchConditions([]string{"name"}, "abc Abc aBc abC ABc aBC AbC ABC zebra")
	if err != nil || len(conds) != 2 || conds[1].Args[0] != "%zebra%" {
		t.Fatalf("conditions = %#v, err=%v", conds, err)
	}
}

func TestSortCommaListsFields(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "created_at", Type: schema.String},
	}
	sorts, err := ParseSortValues(url.Values{"sort": {"title,-created_at"}}, fields)
	if err != nil || !sortsEqual(sorts, []ParsedSort{{Field: "title"}, {Field: "created_at", Desc: true}}) {
		t.Fatalf("comma sort = %+v, %v", sorts, err)
	}
	if _, err := ParseSortValues(url.Values{"sort": {"title,nope"}}, fields); err == nil {
		t.Error("unknown field after comma accepted")
	}
	s16 := strings.TrimSuffix(strings.Repeat("title,", 16), ",")
	s17 := strings.TrimSuffix(strings.Repeat("title,", 17), ",")
	for _, v := range []url.Values{{"sort": {s17}}, {"sort": {s16, "created_at"}}} {
		if _, err := ParseSortValues(v, fields); err == nil || !strings.Contains(err.Error(), "17") {
			t.Errorf("sort %q: err = %v, want 17-field refusal", v["sort"], err)
		}
	}
	if _, err := ParseSortValues(url.Values{"sort": {s16}}, fields); err != nil {
		t.Errorf("16 comma-separated fields refused: %v", err)
	}
}
