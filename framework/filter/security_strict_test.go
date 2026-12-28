package filter

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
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
