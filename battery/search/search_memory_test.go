package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
)

func mustIndex(t *testing.T, b Backend, docs ...Document) {
	t.Helper()
	ctx := context.Background()
	for _, d := range docs {
		if err := b.Index(ctx, d); err != nil {
			t.Fatalf("Index %s: %v", d.ID, err)
		}
	}
}

func mustSearch(t *testing.T, b Backend, q Query) []Result {
	t.Helper()
	res, err := b.Search(context.Background(), q)
	if err != nil {
		t.Fatalf("Search %+v: %v", q, err)
	}
	return res
}

func resultIDs(res []Result) []string {
	ids := make([]string, len(res))
	for i, r := range res {
		ids[i] = r.Document.ID
	}
	return ids
}

func assertSingleID(t *testing.T, b Backend, q Query, wantID string) []Result {
	t.Helper()
	res := mustSearch(t, b, q)
	if len(res) != 1 || res[0].Document.ID != wantID {
		t.Fatalf("Search %+v = %#v, want only doc %s", q, res, wantID)
	}
	return res
}

func assertZeroHits(t *testing.T, b Backend, q Query) {
	t.Helper()
	if res := mustSearch(t, b, q); len(res) != 0 {
		t.Fatalf("Search %+v = %#v, want 0 hits", q, res)
	}
}

func assertIndexSearchRoundTrip(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "1", Type: "posts", Text: "GoFastr framework release notes"},
		Document{ID: "2", Type: "posts", Text: "Unrelated draft"},
	)
	assertSingleID(t, b, Query{Text: "gofastr", Limit: 10}, "1")
	mustIndex(t, b, Document{ID: "1", Type: "posts", Text: "GoFastr framework release notes v2"})
	assertSingleID(t, b, Query{Text: "gofastr", Limit: 10}, "1")
	assertSingleID(t, b, Query{Text: "v2"}, "1")
}

func assertDeleteRemoves(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b, Document{ID: "1", Text: "hello world"})
	if err := b.Delete(context.Background(), "1"); err != nil {
		t.Fatal(err)
	}
	assertZeroHits(t, b, Query{Text: "hello"})
}

func assertTypeFilter(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "1", Type: "posts", Text: "gofastr release"},
		Document{ID: "2", Type: "users", Text: "gofastr maintainer"},
	)
	assertSingleID(t, b, Query{Text: "gofastr", Type: "posts"}, "1")
}

func assertTenantFieldEquals(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "a", Type: "posts", Text: "GoFastr release notes", Fields: map[string]any{"tenant": "acme"}},
		Document{ID: "b", Type: "posts", Text: "GoFastr release notes", Fields: map[string]any{"tenant": "globex"}},
	)
	res := assertSingleID(t, b, Query{Text: "gofastr", FieldEquals: map[string]string{"tenant": "acme"}}, "a")
	if res[0].Document.Fields["tenant"] != "acme" {
		t.Fatalf("fields did not round-trip: %#v", res[0].Document.Fields)
	}
}

func assertFieldEqualsMultiPair(t *testing.T, b Backend, text, q string) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "1", Text: text, Fields: map[string]any{"tenant": "acme", "status": "published"}},
		Document{ID: "2", Text: text, Fields: map[string]any{"tenant": "acme", "status": "draft"}},
	)
	assertSingleID(t, b, Query{Text: q, FieldEquals: map[string]string{"tenant": "acme", "status": "published"}}, "1")
}

func assertPrefixMatch(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "1", Text: "pagination helpers and utilities"},
		Document{ID: "2", Text: "panel discussion"},
	)
	assertSingleID(t, b, Query{Text: "pagin"}, "1")
}

func assertAdversarialQueries(t *testing.T, b Backend, docs []Document, hostile []string) {
	t.Helper()
	mustIndex(t, b, docs...)
	for _, h := range hostile {
		if res := mustSearch(t, b, Query{Text: h}); len(res) > 0 {
			t.Fatalf("adversarial query %q matched %d docs: %#v", h, len(res), res)
		}
	}
	if res := mustSearch(t, b, Query{Text: "gofastr"}); len(res) != len(docs) {
		t.Fatalf("expected %d recoverable hits, got %d", len(docs), len(res))
	}
}

func assertEmptyQueryBehavior(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "1", Text: "hello world", Fields: map[string]any{"tenant": "a"}},
		Document{ID: "2", Text: "goodbye moon", Fields: map[string]any{"tenant": "b"}},
	)
	for _, text := range []string{"", "   "} {
		res := mustSearch(t, b, Query{Text: text})
		if len(res) != 2 || res[0].Document.ID != "1" || res[0].Score != 0 {
			t.Fatalf("query %q: got %#v, want both docs at score 0", text, res)
		}
	}
	assertSingleID(t, b, Query{Text: "", FieldEquals: map[string]string{"tenant": "b"}}, "2")
	assertZeroHits(t, b, Query{Text: "!!! ???"})
}

func assertLimitOffset(t *testing.T, b Backend) {
	t.Helper()
	for _, id := range []string{"1", "2", "3", "4", "5"} {
		mustIndex(t, b, Document{ID: id, Text: "gofastr release"})
	}
	for _, tc := range []struct {
		offset int
		want   []string
	}{
		{0, []string{"1", "2"}},
		{2, []string{"3", "4"}},
		{4, []string{"5"}},
		{100, []string{}},
	} {
		got := resultIDs(mustSearch(t, b, Query{Text: "gofastr", Limit: 2, Offset: tc.offset}))
		if !slices.Equal(got, tc.want) {
			t.Fatalf("offset=%d: got %v, want %v", tc.offset, got, tc.want)
		}
	}
}

func assertPaginationBoundsClamped(t *testing.T, b Backend) {
	t.Helper()
	for _, id := range []string{"1", "2", "3"} {
		mustIndex(t, b, Document{ID: id, Text: "alpha"})
	}
	cases := []struct {
		name  string
		query Query
		want  int
	}{
		{"happy path", Query{Text: "alpha", Limit: 2}, 2},
		{"negative offset", Query{Text: "alpha", Offset: -1}, 3},
		{"overflow limit", Query{Text: "alpha", Offset: 1, Limit: math.MaxInt}, 2},
		{"negative limit returns all", Query{Text: "alpha", Limit: -5}, 3},
		{"offset past end", Query{Text: "alpha", Offset: 100}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if res := mustSearch(t, b, tc.query); len(res) != tc.want {
				t.Fatalf("got %d results, want %d", len(res), tc.want)
			}
		})
	}
}

func assertBoundedQueryBuilder(t *testing.T, build func(string) string, countTerms func(string) int, suffix string) {
	t.Helper()
	var b []byte
	for i := range maxQueryTerms * 4 {
		b = append(b, 't', byte('a'+i%26), byte('0'+i%10), ' ')
	}
	out := build(string(b))
	if out == "" {
		t.Fatal("expected non-empty query")
	}
	if terms := countTerms(out); terms > maxQueryTerms {
		t.Fatalf("emitted %d terms, cap is %d", terms, maxQueryTerms)
	}
	if !strings.HasSuffix(out, suffix) {
		t.Fatalf("query %q missing trailing %s", out, suffix)
	}
}

func assertApostropheQueryMatches(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b, Document{ID: "1", Text: "it won't stop"})
	for _, q := range []string{"won't", "won't stop", "won’t"} {
		if res := mustSearch(t, b, Query{Text: q}); len(res) != 1 {
			t.Errorf("q=%q: got %d hits, want 1", q, len(res))
		}
	}
}

type matchCase struct {
	name string
	q    Query
	want []string
}

func assertMatches(t *testing.T, b Backend, c matchCase) {
	t.Helper()
	c.q.Limit = 10
	got := resultIDs(mustSearch(t, b, c.q))
	slices.Sort(got)
	if !slices.Equal(got, c.want) {
		t.Errorf("%s: matched %v, want %v", c.name, got, c.want)
	}
}

func TestMemorySearchIndexesAndSearches(t *testing.T) {
	idx := NewMemory()
	mustIndex(t, idx,
		Document{ID: "1", Type: "posts", Text: "GoFastr framework release", Fields: map[string]any{"status": "published"}},
		Document{ID: "2", Type: "posts", Text: "Draft notes", Fields: map[string]any{"title": "Private"}},
		Document{ID: "3", Type: "users", Text: "GoFastr maintainer"},
	)
	assertSingleID(t, idx, Query{Text: "gofastr", Type: "posts", Limit: 10}, "1")
}

func TestMemorySearchRequiresAllTerms(t *testing.T) {
	idx := NewMemory()
	mustIndex(t, idx, Document{ID: "1", Text: "alpha beta gamma"}, Document{ID: "2", Text: "alpha"})
	assertSingleID(t, idx, Query{Text: "alpha beta"}, "1")
}

func TestMemorySearchDelete(t *testing.T) { assertDeleteRemoves(t, NewMemory()) }

func TestMemoryFieldEqualsScopesByTenant(t *testing.T) {
	idx := NewMemory()
	assertTenantFieldEquals(t, idx)
	if res := mustSearch(t, idx, Query{Text: "gofastr"}); len(res) != 2 {
		t.Fatalf("no FieldEquals: got %d results, want 2", len(res))
	}
	assertZeroHits(t, idx, Query{Text: "gofastr", FieldEquals: map[string]string{"tenant": "nope"}})
}

func TestMemoryFieldEqualsRequiresMultiplePairs(t *testing.T) {
	assertFieldEqualsMultiPair(t, NewMemory(), "shared body", "shared")
}

func TestMemoryFieldEqualsStringOnly(t *testing.T) {
	idx := NewMemory()
	mustIndex(t, idx, Document{ID: "1", Text: "body", Fields: map[string]any{"count": 42}})
	assertZeroHits(t, idx, Query{Text: "body", FieldEquals: map[string]string{"count": "42"}})
}

func TestMemoryOwnsNestedFieldContainers(t *testing.T) {
	m := NewMemory()
	t.Cleanup(func() { m.Close() })
	nested := map[string]string{"name": "before"}
	mustIndex(t, m, Document{ID: "one", Fields: map[string]any{"nested": nested}})
	nested["name"] = "after"
	results := assertSingleID(t, m, Query{}, "one")
	fields := results[0].Document.Fields["nested"].(map[string]string)
	if fields["name"] != "before" {
		t.Errorf("Index retained caller nested map: %v", fields)
	}
	fields["name"] = "changed"
	again := assertSingleID(t, m, Query{}, "one")
	if again[0].Document.Fields["nested"].(map[string]string)["name"] != "before" {
		t.Fatalf("result mutation reached index: %#v", again)
	}
}

func TestMemoryOwnsDocumentFields(t *testing.T) {
	m := NewMemory()
	f := map[string]any{"tenant": "a"}
	mustIndex(t, m, Document{ID: "1", Fields: f})
	f["tenant"] = "b"
	q := Query{FieldEquals: map[string]string{"tenant": "a"}}
	r := assertSingleID(t, m, q, "1")
	r[0].Document.Fields["tenant"] = "c"
	assertSingleID(t, m, q, "1")
}

func TestMemoryHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	m := NewMemory()
	if err := m.Index(ctx, Document{ID: "1"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Index: %v", err)
	}
	if err := m.Delete(ctx, "1"); !errors.Is(err, context.Canceled) {
		t.Errorf("Delete: %v", err)
	}
	if _, err := m.Search(ctx, Query{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Search: %v", err)
	}
}

func TestMemoryMatchesWholeWords(t *testing.T) {
	docs := []Document{
		{ID: "d1", Text: "xerror alpha"}, {ID: "d2", Text: "error beta"},
		{ID: "d3", Text: "foo bar gamma"}, {ID: "d4", Text: "pagination delta"},
		{ID: "d5", Text: "well-known epsilon"},
	}
	backends := []Backend{newSQLiteFTS(t), NewMemory()}
	for _, b := range backends {
		mustIndex(t, b, docs...)
	}
	cases := []matchCase{
		{"error", Query{Text: "error"}, []string{"d2"}},
		{"rror", Query{Text: "rror"}, []string{}},
		{"foo,bar", Query{Text: "foo,bar"}, []string{"d3"}},
		{"pag", Query{Text: "pag"}, []string{"d4"}},
		{"delta pag", Query{Text: "delta pag"}, []string{"d4"}},
		{"pag delta", Query{Text: "pag delta"}, []string{}},
		{"err beta", Query{Text: "err beta"}, []string{}},
		{"known epsilon", Query{Text: "known epsilon"}, []string{"d5"}},
		{"well-known", Query{Text: "well-known"}, []string{"d5"}},
		{"!!!", Query{Text: "!!!"}, []string{}},
		{"empty", Query{Text: ""}, []string{"d1", "d2", "d3", "d4", "d5"}},
	}
	for _, b := range backends {
		for _, tc := range cases {
			assertMatches(t, b, tc)
		}
	}
}

func TestMemoryCountsEachPrefixOccurrenceOnce(t *testing.T) {
	idx := NewMemory()
	defer idx.Close()
	mustIndex(t, idx,
		Document{ID: "a", Text: "load-balancer"},
		Document{ID: "b", Text: "load_queue"},
		Document{ID: "c", Text: "load load"},
	)
	res := mustSearch(t, idx, Query{Text: "loa"})
	if len(res) != 3 || res[0].Document.ID != "c" || res[0].Score != 2 || res[1].Score != 1 || res[2].Score != 1 {
		t.Fatalf("results = %+v, want c first with 2 hits and 1 each for a,b", res)
	}
}

func TestSearchPaginationBoundsClamped(t *testing.T) {
	assertPaginationBoundsClamped(t, NewMemory())
}

func TestSearchQueryTermsBounded(t *testing.T) {
	idx := NewMemory()
	mustIndex(t, idx, Document{ID: "1", Text: "alpha"})
	single := assertSingleID(t, idx, Query{Text: "alpha"}, "1")
	repeated := assertSingleID(t, idx, Query{Text: strings.TrimSpace(strings.Repeat("alpha ", 50_000))}, "1")
	if repeated[0].Score != single[0].Score {
		t.Fatalf("repeated term inflated score: got %v, want %v", repeated[0].Score, single[0].Score)
	}
	var sb strings.Builder
	for range 200_000 {
		sb.WriteString("alpha ")
	}
	assertSingleID(t, idx, Query{Text: sb.String()}, "1")
}

func TestSearchCopiesOnlyReturnedFields(t *testing.T) {
	const n = 300
	m := NewMemory()
	fields := map[string]any{}
	for i := range 64 {
		fields[fmt.Sprintf("f%02d", i)] = i
	}
	for i := range n {
		mustIndex(t, m, Document{ID: fmt.Sprintf("d%03d", i), Type: "t", Text: "needle", Fields: fields})
	}
	measure := func(limit int) float64 {
		return testing.AllocsPerRun(3, func() { mustSearch(t, m, Query{Text: "needle", Limit: limit}) })
	}
	one, all := measure(1), measure(n)
	if all-one < n {
		t.Fatalf("Limit 1 made %.0f allocs, Limit %d made %.0f", one, n, all)
	}
}

func TestMemoryDeployShape(t *testing.T) {
	m := NewMemory()
	t.Cleanup(func() { _ = m.Close() })
	deploytest.Run(t, NewBattery(m), deploytest.Grid(
		[]string{deploytest.Warn},
		[]string{deploytest.Warn},
		[]string{deploytest.Warn, deploytest.Warn},
	))
}

func TestMemoryEraseSkipsEmptyOwnerAndDryRun(t *testing.T) {
	m := NewMemory()
	t.Cleanup(func() { _ = m.Close() })
	mustIndex(t, m, Document{ID: "1", Text: "x", Owner: "u1"}, Document{ID: "2", Text: "y"})
	if n, _ := m.eraseOwner(context.Background(), "", false); n != 0 {
		t.Fatalf("empty owner erased %d", n)
	}
	if n, _ := m.eraseOwner(context.Background(), "u1", true); n != 1 {
		t.Fatalf("dry run counted %d, want 1", n)
	}
	if got := mustSearch(t, m, Query{}); len(got) != 2 {
		t.Fatalf("expected 2 docs left, got %d", len(got))
	}
}

func TestSearchMatchParity(t *testing.T) {
	backends := map[string]func(*testing.T) Backend{
		"memory":   func(*testing.T) Backend { return NewMemory() },
		"sqlite":   func(t *testing.T) Backend { return newSQLiteFTS(t) },
		"postgres": func(t *testing.T) Backend { return newSearchIndex(t, nil) },
	}
	docs := []Document{
		{ID: "1", Type: "post", Text: "gofastr ships fast", Fields: map[string]any{"tenant": "a"}},
		{ID: "2", Type: "post", Text: "gofastr builds apps", Fields: map[string]any{"tenant": "b"}},
		{ID: "3", Type: "page", Text: "fast pages", Fields: map[string]any{"tenant": "a"}},
		{ID: "4", Type: "note", Text: "foo bar"}, {ID: "5", Type: "note", Text: "foo barn"},
		{ID: "6", Type: "note", Text: "bar food"}, {ID: "7", Type: "note", Text: "load-balancer"},
		{ID: "8", Type: "note", Text: "load_queue"},
	}
	cases := []matchCase{
		{"empty matches all", Query{}, []string{"1", "2", "3", "4", "5", "6", "7", "8"}},
		{"punctuation matches none", Query{Text: "!!! ..."}, []string{}},
		{"one term", Query{Text: "gofastr"}, []string{"1", "2"}},
		{"every term", Query{Text: "gofastr fast"}, []string{"1"}},
		{"type", Query{Text: "fast", Type: "page"}, []string{"3"}},
		{"empty with type", Query{Type: "page"}, []string{"3"}},
		{"field equals", Query{Text: "gofastr", FieldEquals: map[string]string{"tenant": "a"}}, []string{"1"}},
		{"type and field", Query{Text: "fast", Type: "post", FieldEquals: map[string]string{"tenant": "b"}}, []string{}},
		{"sanitized", Query{Text: "(gofastr) apps!"}, []string{"2"}},
		{"prefix of first component", Query{Text: "loa"}, []string{"7", "8"}},
		{"prefix across hyphen", Query{Text: "load-bal"}, []string{"7"}},
		{"prefix across underscore", Query{Text: "load_que"}, []string{"8"}},
		{"final term is a prefix", Query{Text: "foo bar"}, []string{"4", "5"}},
		{"repeated final term stays the prefix", Query{Text: "foo bar foo"}, []string{"4"}},
	}
	punctuated := []Document{
		{ID: "mail", Type: "note", Text: "write to admin@acme.test for access"},
		{ID: "host", Type: "note", Text: "docs are at https://example.com/start?lang=en"},
		{ID: "file", Type: "note", Text: "the crash is in main.go:12"},
		{ID: "version", Type: "note", Text: "upgrade to v1.2.3 first"},
		{ID: "decimal", Type: "note", Text: "costs 3.14 euros"},
		{ID: "path", Type: "note", Text: "see src/app/page.tsx+layout.tsx in ~/work"},
		{ID: "markup", Type: "note", Text: "returns List<String>&error"},
		{ID: "stemmed", Type: "note", Text: "open docs/running.md"},
	}
	inPunctuated := []matchCase{
		{"email", Query{Text: "admin@acme.test"}, []string{"mail"}},
		{"host", Query{Text: "example.com"}, []string{"host"}},
		{"file before a line number", Query{Text: "main.go"}, []string{"file"}},
		{"version", Query{Text: "v1.2.3"}, []string{"version"}},
		{"decimal", Query{Text: "3.14"}, []string{"decimal"}},
		{"path", Query{Text: "src/app/page.tsx"}, []string{"path"}},
		{"part of an email", Query{Text: "acme"}, []string{"mail"}},
		{"parts of a URL", Query{Text: "start lang"}, []string{"host"}},
		{"file in a path", Query{Text: "page.tsx"}, []string{"path"}},
		{"after a tilde", Query{Text: "~/work"}, []string{"path"}},
		{"between angle brackets", Query{Text: "string error"}, []string{"markup"}},
		{"prefix of a later part", Query{Text: "tsx layo"}, []string{"path"}},
		{"prefix past the stem of a later part", Query{Text: "docs/runnin"}, []string{"stemmed"}},
		{"prefix ending in punctuation", Query{Text: "admin@ac"}, []string{"mail"}},
	}
	for name, open := range backends {
		t.Run(name, func(t *testing.T) {
			b := open(t)
			mustIndex(t, b, docs...)
			for _, c := range cases {
				assertMatches(t, b, c)
			}
			mustIndex(t, b, punctuated...)
			for _, c := range inPunctuated {
				assertMatches(t, b, c)
			}
		})
	}
}

func TestSearchRankParityInPunctuatedText(t *testing.T) {
	docs := []Document{
		{ID: "a", Text: "ask other.test or acme.test or other.test"},
		{ID: "b", Text: "ask acme.test or acme.test or acme.test"},
		{ID: "c", Text: "ask acme.test or other.test or acme.test"},
	}
	for name, b := range map[string]Backend{"memory": NewMemory(), "sqlite": newSQLiteFTS(t), "postgres": newSearchIndex(t, nil)} {
		mustIndex(t, b, docs...)
		for _, q := range []string{"acme", "acm"} {
			if got := resultIDs(mustSearch(t, b, Query{Text: q, Limit: 10})); !slices.Equal(got, []string{"b", "c", "a"}) {
				t.Errorf("%s: %q ranks %v, want [b c a]", name, q, got)
			}
		}
	}
}

func assertFieldNULRejected(t *testing.T, idx Backend) {
	t.Helper()
	ctx := context.Background()
	valid := Document{ID: "valid", Text: "gofastr search", Fields: map[string]any{"tenant": `literal\x00`}}
	mustIndex(t, idx, valid)
	badFields := []map[string]any{
		{"bad\x00key": "value"}, {"tenant": "bad\x00value"},
		{"nested": []any{map[string]any{"value": "\x00"}}},
		{"raw": json.RawMessage(`{"value":"\u0000"}`)},
	}
	for _, fields := range badFields {
		rep := valid
		rep.Fields = fields
		if err := idx.Index(ctx, rep); err == nil {
			t.Errorf("Index accepted NUL in %#v", fields)
		}
	}
	for _, text := range []string{"", "gofastr", "!!!"} {
		for _, filter := range []map[string]string{{"bad\x00key": "value"}, {"tenant": "bad\x00value"}} {
			if _, err := idx.Search(ctx, Query{Text: text, FieldEquals: filter}); err == nil {
				t.Errorf("Search(%q) accepted NUL in %#v", text, filter)
			}
		}
	}
	assertSingleID(t, idx, Query{FieldEquals: map[string]string{"tenant": `literal\x00`}}, valid.ID)
}

func TestSearchFieldNULParity(t *testing.T) {
	backends := []struct {
		name string
		open func(*testing.T) Backend
	}{
		{"sqlite", func(t *testing.T) Backend { return newSQLiteFTS(t) }},
		{"postgres", func(t *testing.T) Backend { return newSearchIndex(t, nil) }},
		{"memory", func(t *testing.T) Backend { m := NewMemory(); t.Cleanup(func() { _ = m.Close() }); return m }},
	}
	for _, b := range backends {
		t.Run(b.name, func(t *testing.T) { assertFieldNULRejected(t, b.open(t)) })
	}
}

func seedBenchMemory(n int) *Memory {
	idx := NewMemory()
	ctx := context.Background()
	for i := range n {
		_ = idx.Index(ctx, Document{ID: fmt.Sprintf("doc-%d", i), Type: "posts", Text: synthText(i)})
	}
	return idx
}

func BenchmarkMemory_Index(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("corpus=%d", n), func(b *testing.B) {
			idx, ctx := seedBenchMemory(n), context.Background()
			b.ResetTimer()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = idx.Index(ctx, Document{ID: fmt.Sprintf("bench-%d", i), Type: "posts", Text: synthText(i + n)})
			}
		})
	}
}

func BenchmarkMemory_Search(b *testing.B) {
	for _, n := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("corpus=%d", n), func(b *testing.B) {
			idx, ctx := seedBenchMemory(n), context.Background()
			q := Query{Text: "framework release", Type: "posts", Limit: 10}
			b.ResetTimer()
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := idx.Search(ctx, q); err != nil {
					b.Fatalf("search: %v", err)
				}
			}
		})
	}
}

func synthText(i int) string {
	parts := []string{
		"go", "framework", "release", "notes", "performance", "indexing",
		"search", "query", "result", "documentation",
	}
	var b strings.Builder
	b.WriteString(parts[i%len(parts)])
	for j := 1; j < 8; j++ {
		b.WriteByte(' ')
		b.WriteString(parts[(i+j*7)%len(parts)])
	}
	b.WriteString(fmt.Sprintf(" id=%d", i))
	return b.String()
}
