package filter

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/schema"
)

func replaceField(query, from, to string) string {
	return strings.Replace(query, from, to, 1)
}

func sameErrorShape(hiddenMsg, absentMsg, hiddenName, absentName string) bool {
	norm := func(s, name string) string { return strings.ReplaceAll(s, name, "FIELD") }
	return norm(hiddenMsg, hiddenName) == norm(absentMsg, absentName)
}

func noQueryFields() []schema.Field {
	return []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "card", Type: schema.String, NoQuery: true},
		{Name: "password_hash", Type: schema.String, Hidden: true},
	}
}

func strictFields() []schema.Field {
	return []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "priority", Type: schema.String},
		{Name: "score", Type: schema.Int},
		{Name: "secret", Type: schema.String, Hidden: true},
	}
}

func sweepFields() []schema.Field {
	return []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "status", Type: schema.String},
		{Name: "meta", Type: schema.JSON},
		{Name: "card_number", Type: schema.String, WireName: "pan", NoQuery: true},
		{Name: "check", Type: schema.String, Hidden: true},
		{Name: "check_in", Type: schema.String},
	}
}

func parseQuery(t *testing.T, rawQuery string, opts ...FilterOption) ([]ParsedFilter, error) {
	t.Helper()
	return ParseFilters(httptest.NewRequest("GET", "/things?"+rawQuery, nil), strictFields(), opts...)
}

// --- Fuzz targets ---

func FuzzParseFilters(f *testing.F) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "status", Type: schema.String},
		{Name: "count", Type: schema.Int},
		{Name: "secret", Type: schema.String, Hidden: true},
		{Name: "title_in", Type: schema.String},
	}
	for _, s := range []string{
		"", "title=foo", "title_like=Fir%", "count_gte=3&count_lte=9",
		"status_in=a,b,c", "title=foo'--", "secret=x",
		"sort=title&sort=-status", "title=\x00\n", "bad%ZZ=1",
		"count_gte=notanumber", "title_in=a,b,",
		"title[eq]=x", "title[in]=a,b&title[in]=c", "title_in[eq]=x",
		"count[gte]=3&count_gte=4", "title[foo]=x", "title%5Blike%5D=a",
		"secret[eq]=x", "[eq]=x", "title[=x", "title]=x", "title[eq][in]=x",
		"title[]=", "count[lte]=1&count[lte]=2",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, rawQuery string) {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.RawQuery = rawQuery
		fs, _ := ParseFilters(req, fields)
		for _, pf := range fs {
			if pf.Field == "secret" {
				t.Fatalf("?%s built a filter on Hidden field: %+v", rawQuery, pf)
			}
		}
	})
}

func FuzzParseWhere(f *testing.F) {
	fields := []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "count", Type: schema.Int},
	}
	for _, s := range []string{
		`{"field":"status","value":"a"}`,
		`{"or":[{"field":"count","op":"gte","value":"3"},{"and":[{"field":"status","op":"in","values":["a","b"]}]}]}`,
		`{"field":"status","value":"a","VALUE":"b"}`,
		`{"and":[],"field":"status"}`,
		`{"field":null,"op":null,"values":null}`,
		`{"or":null}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if p, err := ParseWhere(raw, fields); err == nil && p != nil {
			_ = BuildPredicate(p)
		}
	})
}

// --- Hidden, injection, wildcard, and NoQuery security ---

func TestFilter_HiddenFieldNoPredicate(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "password_hash", Type: schema.String, Hidden: true},
	}
	for _, tc := range []struct{ name, query string }{
		{"hidden_eq", "password_hash=$2a$10$abc"},
		{"hidden_like", "password_hash_like=$2a$10$"},
		{"hidden_gte", "password_hash_gte=a"},
		{"hidden_in", "password_hash_in=a,b,c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?"+tc.query, nil), fields)
			if err == nil || len(filters) != 0 {
				t.Fatalf("SECURITY: %q must fail closed (filters=%+v)", tc.query, filters)
			}
			_, absentErr := ParseFilters(httptest.NewRequest(http.MethodGet, "/?"+replaceField(tc.query, "password_hash", "nonexistent"), nil), fields)
			if absentErr == nil || !sameErrorShape(err.Error(), absentErr.Error(), "password_hash", "nonexistent") {
				t.Errorf("SECURITY: hidden vs absent diverge:\n hidden: %v\n absent: %v", err, absentErr)
			}
		})
	}
	t.Run("visible_field_ok", func(t *testing.T) {
		filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?title=hello", nil), fields)
		if err != nil || len(filters) != 1 || filters[0].Field != "title" {
			t.Fatalf("visible field filter: %+v, %v", filters, err)
		}
	})
}

func TestInjection_SQLCommentPayload(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "status", Type: schema.String},
	}
	for _, tc := range []struct{ name, param, value string }{
		{"sql_comment_in_eq", "title", "foo'--"},
		{"sql_union_in_value", "title", "x UNION SELECT * FROM users"},
		{"semicolon_injection", "status", "active'; DROP TABLE notes;--"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/?"+tc.param+"="+url.QueryEscape(tc.value), nil)
			filters, err := ParseFilters(req, fields)
			if err != nil || len(filters) != 1 || filters[0].Field != tc.param || filters[0].Value != tc.value {
				t.Fatalf("parsed %+v, %v; want %s=%q", filters, err, tc.param, tc.value)
			}
		})
	}
}

func TestInjection_OperatorInjection(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "priority", Type: schema.Int},
	}
	for _, tc := range []struct {
		name, query, wantValue string
		wantErr                bool
	}{
		{"or_injection_in_gte", "priority_gte=1 OR 1=1", "", true},
		{"union_injection_in_value", "title=hello' UNION SELECT * FROM users--", "hello' UNION SELECT * FROM users--", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.URL.RawQuery = tc.query
			filters, err := ParseFilters(req, fields)
			if tc.wantErr {
				if err == nil {
					t.Errorf("SECURITY: %q accepted", tc.query)
				}
				return
			}
			if err != nil || len(filters) != 1 || filters[0].Field != "title" || filters[0].Value != tc.wantValue {
				t.Fatalf("%q: %+v, %v", tc.query, filters, err)
			}
		})
	}
}

func TestSort_RepeatedFieldBounded(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "status", Type: schema.String},
	}
	t.Run("single_sort_ok", func(t *testing.T) {
		if sorts, err := ParseSort(httptest.NewRequest(http.MethodGet, "/?sort=title", nil), fields); err != nil || len(sorts) != 1 {
			t.Fatalf("single sort = %+v, %v", sorts, err)
		}
	})
	t.Run("repeated_allowed_field", func(t *testing.T) {
		q := strings.TrimSuffix(strings.Repeat("sort=title&", 10000), "&")
		if sorts, err := ParseSort(httptest.NewRequest(http.MethodGet, "/?"+q, nil), fields); err == nil && len(sorts) > 16 {
			t.Errorf("SECURITY: produced %d sort clauses", len(sorts))
		}
	})
	t.Run("many_distinct_combos", func(t *testing.T) {
		q := strings.TrimSuffix(strings.Repeat("sort=title&sort=-title&sort=status&sort=-status&", 5000), "&")
		if sorts, err := ParseSort(httptest.NewRequest(http.MethodGet, "/?"+q, nil), fields); err == nil && len(sorts) > 16 {
			t.Errorf("SECURITY: %d sort clauses accepted", len(sorts))
		}
	})
}

var wildcardCases = []struct{ name, in, want string }{
	{"plain_substring", "hello", `%hello%`},
	{"percent_wildcard", "%", `%\%%`},
	{"underscore_wildcard", "_", `%\_%`},
	{"escape_char", `\`, `%\\%`},
}

func TestLike_WildcardEscaped(t *testing.T) {
	fields := []schema.Field{{Name: "title", Type: schema.String}}
	for _, tc := range wildcardCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/?title_like="+url.QueryEscape(tc.in), nil)
			filters, err := ParseFilters(req, fields)
			if err != nil || len(filters) != 1 || filters[0].Op != OpLike {
				t.Fatalf("expected LIKE filter, got %+v, %v", filters, err)
			}
			sql, args := selectSQL(filters, "notes")
			if strings.Contains(sql, "LIKE") && !strings.Contains(sql, "ESCAPE") {
				t.Errorf("SECURITY: LIKE without ESCAPE: %q", sql)
			}
			if len(args) != 1 || args[0] != tc.want {
				t.Errorf("%q escaped as %v, want %q", tc.in, args, tc.want)
			}
		})
	}
}

func TestSearchWildcardEscaped(t *testing.T) {
	for _, tc := range wildcardCases {
		t.Run(tc.name, func(t *testing.T) {
			conds, _ := SearchConditions([]string{"title"}, tc.in)
			if len(conds) != 1 || conds[0].Args[0] != tc.want {
				t.Fatalf("%q: %#v, want %q", tc.in, conds, tc.want)
			}
		})
	}
}

func TestSearchSQLPayloadParameterized(t *testing.T) {
	for _, p := range []string{
		"'; DROP TABLE notes--", "' OR '1'='1",
		"'; INSERT INTO admin VALUES('pwned'); --", "UNION SELECT password FROM users",
	} {
		conds, _ := SearchConditions([]string{"title", "body"}, p)
		if len(conds) == 0 {
			t.Fatalf("expected conditions for %q", p)
		}
		for _, c := range conds {
			for _, bad := range []string{"DROP", "INSERT", "UNION", "OR '1'='1"} {
				if strings.Contains(c.SQL, bad) {
					t.Errorf("SECURITY: %q leaked into SQL %q", p, c.SQL)
				}
			}
		}
	}
}

func TestUnknownFilterKeyIsBounded(t *testing.T) {
	fields := make([]schema.Field, 30)
	for i := range fields {
		fields[i] = schema.Field{Name: fmt.Sprintf("field_%02d", i), Type: schema.String}
	}
	q := url.Values{strings.Repeat("x", 8<<20): {"1"}}
	done := make(chan error, 1)
	go func() {
		_, err := ParseFiltersValues(q, fields)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || strings.Contains(err.Error(), "did you mean") {
			t.Fatalf("oversized key err = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("unknown-filter parse did not return promptly")
	}
}

func TestNoQueryFieldNoPredicate(t *testing.T) {
	for _, q := range []string{"card=4111", "card_like=4111", "card_gt=4000", "card_gte=4000", "card_lt=5000", "card_lte=5000", "card_in=4111,4112"} {
		t.Run(q, func(t *testing.T) {
			if filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?"+q, nil), noQueryFields()); err == nil || len(filters) != 0 {
				t.Fatalf("SECURITY: %q must fail closed, got %+v", q, filters)
			}
		})
	}
}

func TestNoQuerySortRejected(t *testing.T) {
	for _, q := range []string{"sort=card", "sort=-card"} {
		t.Run(q, func(t *testing.T) {
			if sorts, err := ParseSort(httptest.NewRequest(http.MethodGet, "/?"+q, nil), noQueryFields()); err == nil || len(sorts) != 0 {
				t.Fatalf("SECURITY: %q must fail closed, got %+v", q, sorts)
			}
		})
	}
}

func TestNoQueryWhereRejected(t *testing.T) {
	for _, raw := range []string{
		`{"field":"card","op":"like","value":"4111"}`,
		`{"and":[{"field":"title","value":"x"},{"field":"card","value":"4111"}]}`,
	} {
		if _, err := ParseWhere(raw, noQueryFields()); err == nil || !strings.Contains(err.Error(), "card") {
			t.Fatalf("where %s: err = %v, want refusal naming card", raw, err)
		}
	}
}

func TestNoQueryErrorNamesFieldHiddenDoesNot(t *testing.T) {
	fields := noQueryFields()
	_, noQueryErr := ParseFilters(httptest.NewRequest(http.MethodGet, "/?card=4111", nil), fields)
	if noQueryErr == nil || !strings.Contains(noQueryErr.Error(), "card") || !strings.Contains(noQueryErr.Error(), "cannot be") {
		t.Fatalf("NoQuery err = %v", noQueryErr)
	}
	_, hiddenErr := ParseFilters(httptest.NewRequest(http.MethodGet, "/?password_hash=x", nil), fields)
	_, absentErr := ParseFilters(httptest.NewRequest(http.MethodGet, "/?nosuchfield=x", nil), fields)
	if hiddenErr == nil || absentErr == nil || !sameErrorShape(hiddenErr.Error(), absentErr.Error(), "password_hash", "nosuchfield") {
		t.Fatalf("SECURITY: hidden=%v vs absent=%v", hiddenErr, absentErr)
	}
}

func TestNoQueryLenientDropsSilently(t *testing.T) {
	filters, err := ParseFilters(httptest.NewRequest(http.MethodGet, "/?card_like=4111&title=x", nil), noQueryFields(), Lenient())
	if err != nil || len(filters) != 1 || filters[0].Field != "title" {
		t.Fatalf("lenient NoQuery = %+v, %v", filters, err)
	}
}

func TestNoQueryRefusedUnderItsWireName(t *testing.T) {
	fields := []schema.Field{
		{Name: "id", Type: schema.String},
		{Name: "author_id", Type: schema.String, WireName: "writer"},
		{Name: "card_number", Type: schema.String, WireName: "pan", NoQuery: true},
	}
	if got, err := ParseFiltersValues(url.Values{"writer": {"u1"}}, fields); err != nil || len(got) != 1 || got[0].Field != "author_id" {
		t.Fatalf("ordinary wire alias = %#v, %v", got, err)
	}
	for _, key := range []string{"card_number", "pan", "card_number_like", "pan_like", "pan_in"} {
		if _, err := ParseFiltersValues(url.Values{key: {"4111"}}, fields); err == nil {
			t.Errorf("SECURITY: ?%s= accepted on NoQuery", key)
		}
	}
	for _, s := range []string{"pan", "-pan", "card_number"} {
		if _, err := ParseSortValues(url.Values{"sort": {s}}, fields); err == nil {
			t.Errorf("SECURITY: ?sort=%s accepted on NoQuery", s)
		}
	}
	if _, err := ParseSortValues(url.Values{"sort": {"writer"}}, fields); err != nil {
		t.Errorf("ordinary wire alias sort refused: %v", err)
	}
}

func TestSortRejectsJSONColumn(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "meta", Type: schema.JSON, WireName: "details"},
	}
	for _, raw := range []string{"meta", "-meta", "details", "-details", "title,meta"} {
		if sorts, err := ParseSort(httptest.NewRequest(http.MethodGet, "/?sort="+url.QueryEscape(raw), nil), fields); err == nil {
			t.Errorf("ParseSort(%q) accepted JSON column: %+v", raw, sorts)
		}
	}
	idx := NewSortIndex(fields)
	for _, name := range []string{"meta", "details"} {
		if col, err := idx.Column(name, reasonInvalidSortField, reasonNotSortable); err == nil {
			t.Errorf("SortIndex.Column(%q) accepted JSON as %q", name, col)
		}
	}
	if sorts, err := ParseSortValues(url.Values{"sort": {"-title"}}, fields); err != nil || len(sorts) != 1 || sorts[0].Field != "title" {
		t.Fatalf("happy sort = %+v, %v", sorts, err)
	}
}

// --- Strict parsing & controls ---

func TestFlatFilterRefusesMistypedOp(t *testing.T) {
	if _, err := parseQuery(t, "score_like=5"); err == nil || !strings.Contains(err.Error(), `operator "like" cannot filter "score" (type int)`) {
		t.Fatalf("score_like: err = %v", err)
	}
	if _, err := parseQuery(t, "score_gt=5&status_like=a"); err != nil {
		t.Fatalf("suited operators: %v", err)
	}
	if fs, err := parseQuery(t, "score_like=5", Lenient()); err != nil || len(fs) != 0 {
		t.Fatalf("lenient = %v, %v", fs, err)
	}
}

func TestStrictRejectsUnknownFilter(t *testing.T) {
	if _, err := parseQuery(t, "stauts=active"); err == nil || !strings.Contains(err.Error(), "stauts") {
		t.Fatalf("unknown filter err = %v", err)
	}
}

func TestStrictRejectsUnknownSuffixedFilter(t *testing.T) {
	if _, err := parseQuery(t, "scor_gt=5"); err == nil {
		t.Fatal("unknown suffixed filter must error")
	}
}

func TestStrictRejectsHiddenFilter(t *testing.T) {
	if _, err := parseQuery(t, "secret=x"); err == nil {
		t.Fatal("hidden field filter must error")
	}
}

func TestStrictAllowsReservedControls(t *testing.T) {
	reserved := url.Values{}
	for _, key := range []string{"sort", "page", "limit", "per_page", "offset", "cursor", "direction", "where", "fields", "include", "trashed", "stream", "q"} {
		reserved.Set(key, "value")
	}
	if _, err := parseQuery(t, reserved.Encode()); err != nil {
		t.Fatalf("reserved controls rejected: %v", err)
	}
}

func TestStrictSkipsNestedDottedKeys(t *testing.T) {
	if _, err := parseQuery(t, "author.name=alice"); err != nil {
		t.Fatalf("dotted key rejected: %v", err)
	}
}

func TestStrictAllowsKnownFields(t *testing.T) {
	if filters, err := parseQuery(t, "status=open&score_gte=3"); err != nil || len(filters) != 2 {
		t.Fatalf("known fields = %v, %v", filters, err)
	}
}

func TestStrictSuggestsNearestField(t *testing.T) {
	if _, err := parseQuery(t, "statuss=open"); err == nil || !strings.Contains(err.Error(), "status") {
		t.Fatalf("suggestion err = %v", err)
	}
}

func TestLenientDropsUnknown(t *testing.T) {
	if filters, err := parseQuery(t, "stauts=active&status=open", Lenient()); err != nil || len(filters) != 1 || filters[0].Field != "status" {
		t.Fatalf("lenient = %v, %v", filters, err)
	}
}

func TestControlWordBeatsSameNamedField(t *testing.T) {
	fields := []schema.Field{{Name: "stream", Type: schema.String}, {Name: "q", Type: schema.String}}
	filters, err := ParseFilters(httptest.NewRequest("GET", "/x?stream=live&q=hi", nil), fields)
	if err != nil {
		t.Fatalf("bare control next to field: %v", err)
	}
	got := map[string]string{}
	for _, f := range filters {
		got[f.Field] = f.Value
	}
	if _, ok := got["stream"]; ok || got["q"] != "hi" {
		t.Fatalf("got %v", filters)
	}
	if filters, err = ParseFilters(httptest.NewRequest("GET", "/x?stream%5Beq%5D=live", nil), fields); err != nil || len(filters) != 1 || filters[0].Value != "live" {
		t.Fatalf("stream[eq] = %v, %v", filters, err)
	}
}

func TestSpellerBracketsControlWords(t *testing.T) {
	spell := NewKeySpeller("page", "direction", "title")
	if spell.Key("page", OpEq) != "page[eq]" || spell.Key("page", OpGte) != "page_gte" || spell.Key("title", OpEq) != "title" {
		t.Fatalf("unexpected speller keys")
	}
	if got := spell.ControlNamedKeys(); !slices.Equal(got, []string{"direction", "page"}) {
		t.Errorf("ControlNamedKeys = %v", got)
	}
}

func TestStrictConsumedFieldNotUnknown(t *testing.T) {
	for range 50 {
		filters, err := parseQuery(t, "priority=high&priority_gte=2")
		if err != nil {
			t.Fatalf("plain+suffixed error: %v", err)
		}
		if !slices.ContainsFunc(filters, func(f ParsedFilter) bool { return f.Field == "priority" && f.Op == OpGte }) {
			t.Fatalf("missing priority_gte in %v", filters)
		}
	}
}

func TestStrictAllowsDeclaredExtraParams(t *testing.T) {
	if filters, err := parseQuery(t, "region=eu&status=open", Allow("region")); err != nil || len(filters) != 1 || filters[0].Field != "status" {
		t.Fatalf("Allow(region) = %v, %v", filters, err)
	}
	if _, err := parseQuery(t, "regionn=eu", Allow("region")); err == nil {
		t.Fatal("undeclared typo must error")
	}
}

func TestParseQueryStrictRefusesDrops(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	for _, raw := range []string{"status=paid%ZZ", "status=a%", "st%ZZatus=a", "status=a;b", "sort=status%"} {
		if _, err := ParseQueryStrict(raw); err == nil {
			t.Errorf("ParseQueryStrict(%q) accepted", raw)
		}
		r := httptest.NewRequest(http.MethodGet, "/x?"+raw, nil)
		if _, err := ParseFilters(r, fields); err == nil {
			t.Errorf("ParseFilters(?%s) accepted", raw)
		}
		if _, err := ParseSort(r, fields); err == nil {
			t.Errorf("ParseSort(?%s) accepted", raw)
		}
	}
	if q, err := ParseQueryStrict("status=a%3Bb&sort=-status"); err != nil || q.Get("status") != "a;b" {
		t.Errorf("ParseQueryStrict(decodable) = %v, %v", q, err)
	}
}

func TestListControlParamsSortedCopy(t *testing.T) {
	keys := ListControlParams()
	if len(keys) != len(reservedListParams) || !slices.IsSorted(keys) {
		t.Fatalf("control keys: %v", keys)
	}
	for _, key := range keys {
		if !reservedListParams[key] {
			t.Fatalf("unreserved control %q", key)
		}
	}
	first := keys[0]
	keys[0] = "changed"
	if ListControlParams()[0] != first {
		t.Fatalf("returned slice aliases reserved set")
	}
}

// --- Sweep & strict where decoding ---

func TestINListRendersOneClausePerKey(t *testing.T) {
	filters, err := parseRaw(t, "status_in=a,b,c", sweepFields())
	if err != nil {
		t.Fatal(err)
	}
	if sql, args := selectSQL(filters, "t"); strings.Count(sql, " IN (") != 1 || len(args) != 3 {
		t.Fatalf("IN clause = %s %v", sql, args)
	}
}

func TestNoQueryWireNameRefusedByName(t *testing.T) {
	_, err := parseRaw(t, "pan_like=4111", sweepFields())
	wantReason(t, "pan_like=4111", err, reasonNotFilterable)
	_, err = ParseSortValues(map[string][]string{"sort": {"-pan"}}, sweepFields())
	wantReason(t, "sort=-pan", err, reasonNotSortable)
}

func TestSortRefusesControlBytesByReason(t *testing.T) {
	_, err := ParseSortValues(map[string][]string{"sort": {"ti\x01tle"}}, sweepFields())
	wantReason(t, "sort=ti%01tle", err, reasonSortControlBytes)
}

func TestSuggestionNeedsOneCloseMatch(t *testing.T) {
	if nearestField("cax", []string{"cat", "car"}) != "" || nearestField("zzzzzz", []string{"status"}) != "" || nearestField("stauts", []string{"status", "title"}) != "status" {
		t.Fatalf("nearestField behavior changed")
	}
}

func TestPlainEqualityOnJSONRefused(t *testing.T) {
	_, err := parseRaw(t, "meta=x", sweepFields())
	wantReason(t, "meta=x", err, reasonOpTypeMismatch)
}

func TestCoerceValueRefusesNonJSON(t *testing.T) {
	if _, err := CoerceValue("meta", schema.JSON, "{not json"); err == nil {
		t.Fatal("non-JSON must not coerce")
	}
	if _, err := CoerceValue("meta", schema.JSON, `{"a":1}`); err != nil {
		t.Fatalf("JSON text must coerce: %v", err)
	}
}

func TestSpellerForSkipsHidden(t *testing.T) {
	if got := SpellerFor(sweepFields()).AmbiguousKeys(); len(got) != 0 {
		t.Fatalf("Hidden field created ambiguity: %v", got)
	}
}

func TestWhereScalarOpRefusesValues(t *testing.T) {
	_, err := ParseWhere(`{"field":"title","op":"eq","value":"a","values":["b"]}`, sweepFields())
	wantReason(t, "where", err, reasonWhereStrayMember)
}

func TestValidatePredicateRefusesOverCapIn(t *testing.T) {
	_, err := ValidatePredicate(&Predicate{Field: "title", Op: OpIn, Values: make([]string, MaxINListEntries+1)}, sweepFields())
	wantReason(t, "where", err, reasonWhereInOverCap)
}

func TestValidatePredicateRefusesUnknownOp(t *testing.T) {
	_, err := ValidatePredicate(&Predicate{Field: "title", Op: "zz", Value: "a"}, sweepFields())
	wantReason(t, "where", err, reasonWhereUnknownOp)
}

func TestSearchConditionsUseLikeClause(t *testing.T) {
	conds, err := SearchConditions([]string{"title", "status"}, "Ab%")
	if err != nil || len(conds) != 1 {
		t.Fatalf("conds %v, err %v", conds, err)
	}
	a, argA := LikeClause("title", 1, "Ab%")
	b, argB := LikeClause("status", 2, "Ab%")
	if conds[0].SQL != "("+a+" OR "+b+")" || conds[0].Args[0] != argA || conds[0].Args[1] != argB {
		t.Fatalf("search != LikeClause: %s %v", conds[0].SQL, conds[0].Args)
	}
}

func TestParseWhereDecodesStrictly(t *testing.T) {
	fields := []schema.Field{{Name: "status", Type: schema.String}}
	for _, raw := range []string{
		`{"field":"status","value":"a","value":"b"}`,
		`{"field":"status","value":"a","VALUE":"b"}`,
		`{"field":"status","value":"a","ſtatus":"b","Status":"c"}`,
		`{"field":"status","vaule":"x"}`,
		`{"field":"status","op":"eq","values":["a","b"]}`,
		`{"field":"status","op":"in","value":"a","values":["b"]}`,
		`{"Field":"status","Value":"a"}`,
		`{"or":[{"field":"status","value":"a","value":"b"}]}`,
		`{"and":[{"field":"status","value":"a"}],"op":"eq"}`,
		`{"and":[{"field":"status","value":"a"}],"field":"status"}`,
		`{"and":[],"field":"status","value":"a"}`,
		`{"or":[]}`,
		`{"field":"status","value":"a"} {"field":"status","value":"b"}`,
	} {
		if p, err := ParseWhere(raw, fields); err == nil {
			t.Errorf("ParseWhere(%s) accepted: %+v", raw, *p)
		}
	}
	for _, raw := range []string{
		`{"field":"status","value":"a"}`,
		`{"field":"status","op":"ne","value":"a"}`,
		`{"field":"status","op":"in","values":["a","b"]}`,
		`{"field":"status","op":"in","value":"a,b"}`,
		`{"or":[{"field":"status","value":"a"},{"and":[{"field":"status","op":"like","value":"b"}]}]}`,
	} {
		if _, err := ParseWhere(raw, fields); err != nil {
			t.Errorf("ParseWhere(%s): %v", raw, err)
		}
	}
}

func TestWhereRefusesNullValue(t *testing.T) {
	fields := []schema.Field{{Name: "title", Type: schema.String}, {Name: "score", Type: schema.Int}}
	for _, f := range []string{"title", "score"} {
		for _, tmpl := range []string{
			`{"field":"%s","value":null}`, `{"field":"%s"}`, `{"field":"%s","op":"ne"}`,
			`{"field":"%s","op":"lt","value":null}`, `{"field":"%s","op":"in","values":null}`,
			`{"field":"%s","op":"in","values":[null]}`, `{"field":"%s","op":"in","values":["1",null]}`,
		} {
			raw := fmt.Sprintf(tmpl, f)
			if p, err := ParseWhere(raw, fields); err == nil {
				t.Errorf("ParseWhere(%s) accepted: %+v", raw, *p)
			}
		}
	}
	if _, err := ParseWhere(`{"field":"title","op":"like","value":null}`, fields); err == nil {
		t.Error("like with null accepted")
	}
	if _, err := ParseWhere(`{"field":"title","value":""}`, fields); err != nil {
		t.Errorf("explicit empty value refused: %v", err)
	}
}
