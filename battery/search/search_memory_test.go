package search

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/deploy/deploytest"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	_ "github.com/lib/pq"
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
	if _, err := m.scorePrefixCandidatesLocked(ctx, []memScoredSlot{{slot: 0}}, []string{"aa", "ab"}); !errors.Is(err, context.Canceled) {
		t.Errorf("scorePrefixCandidatesLocked: %v", err)
	}
	m.vocabDirty = true
	if _, err := m.Search(ctx, Query{Text: "alpha"}); !errors.Is(err, context.Canceled) {
		t.Errorf("Search vocab rebuild: %v", err)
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
		{ID: "invoice", Type: "note", Text: "Invoice INV-1234 is due"},
		{ID: "phone", Type: "note", Text: "call 555-9876 today"},
		{ID: "dated", Type: "note", Text: "the covid-19 test"},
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
		// Postgres read the digits after a hyphen as a signed number, "-1234".
		{"number after a hyphen", Query{Text: "1234"}, []string{"invoice"}},
		{"both sides of a hyphen", Query{Text: "inv 1234"}, []string{"invoice"}},
		{"hyphenated code", Query{Text: "INV-1234"}, []string{"invoice"}},
		{"second half of a phone number", Query{Text: "9876"}, []string{"phone"}},
		{"word and number", Query{Text: "covid 19"}, []string{"dated"}},
		{"word, hyphen, number", Query{Text: "covid-19"}, []string{"dated"}},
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

func BenchmarkSQLiteFTS_BulkIndex(b *testing.B) {
	ctx := context.Background()
	b.ReportAllocs()
	for range b.N {
		b.StopTimer()
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			b.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		s, err := NewSQLiteFTS(db, SQLiteFTSConfig{})
		if err != nil {
			b.Fatal(err)
		}
		if err := s.EnsureSchema(ctx); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		for i := range 1000 {
			if err := s.Index(ctx, Document{ID: fmt.Sprintf("doc-%d", i), Type: "posts", Text: synthText(i)}); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		_ = db.Close()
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

func openSearchPG(t *testing.T) *sql.DB {
	t.Helper()
	return pgtest.DB(t)
}

func openPostgresSearch(t *testing.T, db *sql.DB, cfg PostgresConfig) *PostgresSearch {
	t.Helper()
	idx, err := NewPostgres(db, cfg)
	if err != nil {
		t.Fatalf("NewPostgres: %v", err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return idx
}

func newSearchIndex(t *testing.T, weightedFields map[string]byte) *PostgresSearch {
	t.Helper()
	return openPostgresSearch(t, openSearchPG(t), PostgresConfig{WeightedFields: weightedFields})
}

func newLazyPG(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", "host=127.0.0.1 port=1 dbname=unused connect_timeout=1 sslmode=disable")
	if err != nil {
		t.Fatalf("open lazy db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestBuildTsQuery(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"whitespace only", "   \t\n ", ""},
		{"single term prefixes last", "pagination", "pagination:*"},
		{"two terms and joined", "hello world", "hello & world:*"},
		{"prefix only on last term", "a b c", "a & b & c:*"},
		{"drops operators and punctuation", "a & b | c", "a & b & c:*"},
		{"strips tsquery metachars", ":* ! ( )", ""},
		{"sql injection attempt", "'; DROP TABLE x; --", "drop & table & x:*"},
		{"parens payload matches nothing-everything", "a & b | c :* ! (", "a & b & c:*"},
		{"dedupes repeated", "go go go", "go:*"},
		{"dedupes case-insensitive", "Go go GO", "go:*"},
		{"hyphen splits a term", "e-commerce", "e & commerce:*"},
		{"leading trailing hyphens trimmed", "--foo--", "foo:*"},
		{"pure punctuation dropped", "---", ""},
		{"underscore kept", "foo_bar baz", "foo_bar & baz:*"},
		{"unicode letters kept", "café résumé", "café & résumé:*"},
		{"apostrophe splits", "won't", "won & t:*"},
		{"curly apostrophe splits", "won’t", "won & t:*"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildTsQuery(tc.in); got != tc.want {
				t.Fatalf("buildTsQuery(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildTsQueryBounded(t *testing.T) {
	assertBoundedQueryBuilder(t, buildTsQuery, func(s string) int { return strings.Count(s, "&") + 1 }, ":*")
}

func TestPostgresFieldsKeepBigIntegers(t *testing.T) {
	idx := newSearchIndex(t, nil)
	mustIndex(t, idx, Document{
		ID: "1", Type: "orders", Text: "gofastr order",
		Fields: map[string]any{"external_id": int64(9007199254740993), "qty": 2},
	})
	res := assertSingleID(t, idx, Query{Text: "gofastr", Limit: 10}, "1")
	if got := fmt.Sprint(res[0].Document.Fields["external_id"]); got != "9007199254740993" {
		t.Errorf("external_id = %s, want 9007199254740993", got)
	}
	if q := res[0].Document.Fields["qty"]; q != float64(2) {
		t.Errorf("qty = %T %v, want float64 2", q, q)
	}
}

func TestPostgresEnsureSchemaIdempotent(t *testing.T) {
	if err := newSearchIndex(t, nil).EnsureSchema(context.Background()); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
}

func TestPostgresIndexSearchRoundTrip(t *testing.T) {
	assertIndexSearchRoundTrip(t, newSearchIndex(t, nil))
}
func TestPostgresDelete(t *testing.T)     { assertDeleteRemoves(t, newSearchIndex(t, nil)) }
func TestPostgresTypeFilter(t *testing.T) { assertTypeFilter(t, newSearchIndex(t, nil)) }
func TestPostgresFieldEqualsTenantScope(t *testing.T) {
	assertTenantFieldEquals(t, newSearchIndex(t, nil))
}
func TestPostgresPrefixMatch(t *testing.T) { assertPrefixMatch(t, newSearchIndex(t, nil)) }
func TestPostgresEmptyQuery(t *testing.T)  { assertEmptyQueryBehavior(t, newSearchIndex(t, nil)) }
func TestPostgresLimitOffset(t *testing.T) { assertLimitOffset(t, newSearchIndex(t, nil)) }
func TestPostgresApostropheQueryMatches(t *testing.T) {
	assertApostropheQueryMatches(t, newSearchIndex(t, nil))
}

func TestPostgresRankingWeightAOverC(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'C'})
	mustIndex(t, idx,
		Document{ID: "body", Text: "pagination pagination pagination details", Fields: map[string]any{"title": "general notes"}},
		Document{ID: "title", Text: "general overview and summary", Fields: map[string]any{"title": "pagination guide"}},
	)
	res := mustSearch(t, idx, Query{Text: "pagination"})
	if len(res) != 2 || res[0].Document.ID != "body" || res[0].Score <= res[1].Score {
		t.Fatalf("unexpected weight ranking: %+v", res)
	}
}

func TestPostgresWeightedFieldMatches(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'B'})
	mustIndex(t, idx, Document{ID: "1", Text: "completely different body text here", Fields: map[string]any{"title": "advanced pagination techniques"}})
	assertSingleID(t, idx, Query{Text: "pagination"}, "1")
}

func TestPostgresWeightedFieldNonStringFailsIndex(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'B'})
	err := idx.Index(context.Background(), Document{ID: "1", Text: "body", Fields: map[string]any{"title": 42}})
	if err == nil || !strings.Contains(err.Error(), "title") {
		t.Fatalf("err = %v, want refusal naming title", err)
	}
}

func TestPostgresWeightedNonStringRefused(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'B'})
	if err := idx.Index(context.Background(), Document{ID: "1", Text: "body", Fields: map[string]any{"title": 42}}); err == nil {
		t.Fatal("Index accepted a non-string value for a weighted field")
	}
}

func TestPostgresAdversarialQuery(t *testing.T) {
	var docs []Document
	for i, n := range []string{"one", "two", "three"} {
		docs = append(docs, Document{ID: fmt.Sprintf("safe-%d", i), Text: fmt.Sprintf("benign document number %s about gofastr", n)})
	}
	hostile := []string{"'; DROP TABLE x; --", "a & b | c :* ! (", "); DROP SCHEMA public;--", "$$ || $$", "%' OR '1'='1"}
	assertAdversarialQueries(t, newSearchIndex(t, nil), docs, hostile)
}

func TestPostgresLanguageStemming(t *testing.T) {
	idx := openPostgresSearch(t, openSearchPG(t), PostgresConfig{Language: "spanish"})
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "el perro estaba corriendo"})
	assertSingleID(t, idx, Query{Text: "corría"}, "1")
}

func TestPostgresHyphenatedQueryTerm(t *testing.T) {
	idx := newSearchIndex(t, nil)
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "the load-balancer restarted"})
	assertSingleID(t, idx, Query{Text: "load-balancer"}, "1")
	assertSingleID(t, idx, Query{Text: "load-balancer restarted"}, "1")
}

func TestPostgresHostileConfigRejected(t *testing.T) {
	db := newLazyPG(t)
	hostileLangs := []string{
		"english'::regconfig; --", `english"; DROP TABLE search_documents; --`,
		"english; SELECT 1", "english --", "English", "еnglish",
		"e n g", "*simple", "simple*", "a.b",
	}
	for _, lang := range hostileLangs {
		if _, err := NewPostgres(db, PostgresConfig{Language: lang}); err == nil {
			t.Errorf("SECURITY: [search] accepted hostile Language %q", lang)
		}
	}
	for _, table := range []string{`docs; DROP TABLE users; --`, `"quoted"`, "doc tbl"} {
		if _, err := NewPostgres(db, PostgresConfig{Table: table}); err == nil {
			t.Errorf("SECURITY: [search] accepted hostile Table %q", table)
		}
	}
	for _, w := range []byte{'a', 'E'} {
		if _, err := NewPostgres(db, PostgresConfig{WeightedFields: map[string]byte{"title": w}}); err == nil {
			t.Errorf("SECURITY: [search] accepted weight %q", string(w))
		}
	}
	if _, err := NewPostgres(nil, PostgresConfig{}); err == nil {
		t.Errorf("SECURITY: [search] NewPostgres(nil) must be rejected")
	}
	for _, lang := range []string{"english", "simple", "german", "pg_catalog_english"} {
		if _, err := NewPostgres(db, PostgresConfig{Language: lang}); err != nil {
			t.Errorf("rejected legitimate language %q: %v", lang, err)
		}
	}
	if _, err := NewPostgres(db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}}); err != nil {
		t.Errorf("rejected legitimate weight 'B': %v", err)
	}
}

func TestPostgresLongTableIndexes(t *testing.T) {
	db := openSearchPG(t)
	for _, n := range []int{16, 55, 58, 63} {
		table := "t" + strings.Repeat("x", n-1)
		openPostgresSearch(t, db, PostgresConfig{Table: table})
		var gin int
		if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%USING gin%'`, table).Scan(&gin); err != nil {
			t.Fatal(err)
		}
		if gin != 2 {
			t.Errorf("table len %d: %d GIN indexes, want 2", n, gin)
		}
	}
}

func TestPostgresKeepsReleasedTsvIndex(t *testing.T) {
	db := openSearchPG(t)
	table := "t" + strings.Repeat("y", 57)
	idx := openPostgresSearch(t, db, PostgresConfig{Table: table})
	rows, err := db.Query(`SELECT indexname FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%USING gin (tsv)'`, table)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for _, n := range names {
		if _, err := db.Exec(`DROP INDEX "` + n + `"`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`CREATE INDEX "` + table + `_tsv_idx" ON "` + table + `" USING GIN (tsv)`); err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%USING gin (tsv)'`, table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("%d GIN indexes on tsv, want 1", count)
	}
}

func TestPgRelNameFitsAndDiffers(t *testing.T) {
	if got := pgRelName("search_documents", "_tsv_idx"); got != "search_documents_tsv_idx" {
		t.Errorf("short name changed: %q", got)
	}
	long := strings.Repeat("x", 63)
	a, b := pgRelName(long, "_tsv_idx"), pgRelName(long, "_tsv_prefix_idx")
	if len(a) > 63 || len(b) > 63 || a == b || a == long || b == long {
		t.Errorf("long names %q, %q invalid", a, b)
	}
}

func TestPgNamesPreserveTenantSchema(t *testing.T) {
	schema := "tenant_alpha_workspace"
	for _, baseLen := range []int{12, 55, 63} {
		qualified := schema + "." + strings.Repeat("d", baseLen)
		fn := pgName(qualified + "_tsv_prefix")
		tsv := pgTsvIndexName(qualified)
		pref := pgRelName(qualified, "_tsv_prefix_idx")
		for label, got := range map[string]string{"pgName": fn, "pgTsvIndexName": tsv, "pgRelName": pref} {
			if !strings.HasPrefix(got, schema+".") {
				t.Fatalf("len=%d %s=%q lost schema prefix %q", baseLen, label, got, schema)
			}
			if base := strings.TrimPrefix(got, schema+"."); len(base) > 63 {
				t.Errorf("len=%d %s base %q exceeds 63 bytes", baseLen, label, base)
			}
		}
		if tsv == pref || tsv == qualified || pref == qualified {
			t.Errorf("len=%d colliding names: tsv=%q pref=%q table=%q", baseLen, tsv, pref, qualified)
		}
	}
}

func TestPostgresCaseKeptTableRefused(t *testing.T) {
	db := openSearchPG(t)
	if _, err := db.Exec(`CREATE TABLE "Docs" (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	idx, err := NewPostgres(db, PostgresConfig{Table: "Docs"})
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err == nil || !strings.Contains(err.Error(), `ALTER TABLE "Docs" RENAME TO "docs"`) {
		t.Fatalf("EnsureSchema err = %v, want rename advice", err)
	}
}

func verifyPGConfiguredTable(t *testing.T, table string) {
	t.Helper()
	db, ctx := openSearchPG(t), context.Background()
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	configured, stored := table, table
	switch table {
	case "Docs":
		stored = "docs"
	case "qualified":
		configured, stored = schema+".Docs", "docs"
	}
	idx := openPostgresSearch(t, db, PostgresConfig{Table: configured})
	triggerOID := func() int64 {
		t.Helper()
		var oid int64
		if err := db.QueryRow(`SELECT t.oid FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2 AND t.tgname = $3`,
			schema, stored, stored+"_tsv_prefix").Scan(&oid); err != nil {
			t.Fatalf("trigger %s_tsv_prefix on %s.%s: %v", stored, schema, stored, err)
		}
		return oid
	}
	before := triggerOID()
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
	if got := triggerOID(); got != before {
		t.Errorf("trigger rebuilt: %d -> %d", before, got)
	}
	var indexes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = $1 AND tablename = $2 AND indexname LIKE '%tsv%'`, schema, stored).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 2 {
		t.Errorf("tsv indexes = %d, want 2", indexes)
	}
	mustIndex(t, idx, Document{ID: "a", Type: "t", Text: "gopher burrow"}, Document{ID: "a", Type: "t", Text: "gopher tunnel"})
	if res := assertSingleID(t, idx, Query{Text: "tunn"}, "a"); res[0].Document.Text != "gopher tunnel" {
		t.Errorf("search tunn = %+v", res)
	}
}

func TestPostgresConfiguredTableNames(t *testing.T) {
	for _, table := range []string{"Docs", "qualified", "excluded"} {
		t.Run(table, func(t *testing.T) { verifyPGConfiguredTable(t, table) })
	}
}

func indexOwned(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "v1", Type: "note", Text: "diary draft", Owner: "earlier"},
		Document{ID: "v1", Type: "note", Text: "diary entry", Owner: "victim"},
		Document{ID: "b1", Type: "note", Text: "diary entry", Owner: "bystander"},
		Document{ID: "n1", Type: "page", Text: "diary help page"},
	)
}

func searchOwners(t *testing.T, b Backend, text string) []string {
	t.Helper()
	res := mustSearch(t, b, Query{Text: text})
	got := make([]string, len(res))
	for i, r := range res {
		got[i] = r.Document.ID + ":" + r.Document.Owner
	}
	slices.Sort(got)
	return got
}

func eraseVictim(t *testing.T, db *sql.DB, b Backend) {
	t.Helper()
	want := []string{"b1:bystander", "n1:", "v1:victim"}
	if got := searchOwners(t, b, "diary"); !slices.Equal(got, want) {
		t.Fatalf("before erase: hits %v, want %v", got, want)
	}
	if _, err := framework.NewApp(framework.WithDB(db)).EraseUserData(context.Background(), "victim"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	want = []string{"b1:bystander", "n1:"}
	for _, q := range []string{"diary", "dia"} {
		if got := searchOwners(t, b, q); !slices.Equal(got, want) {
			t.Errorf("after erase, %q hits %v, want %v", q, got, want)
		}
	}
}

func TestEraseRemovesSQLiteDocuments(t *testing.T) {
	db := openSQLiteFTSDB(t)
	s := openSQLiteFTSTable(t, db, "notes_idx")
	indexOwned(t, s)
	eraseVictim(t, db, s)
	var main, prefix int
	if err := db.QueryRow(`SELECT count(*) FROM notes_idx`).Scan(&main); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM notes_idx_prefix`).Scan(&prefix); err != nil {
		t.Fatal(err)
	}
	if main != 2 || prefix != 2 {
		t.Errorf("rows after erase: main %d, prefix %d; want 2,2", main, prefix)
	}
}

func TestEraseRemovesPostgresDocuments(t *testing.T) {
	db := openSearchPG(t)
	p := openPostgresSearch(t, db, PostgresConfig{Table: "notes_idx"})
	indexOwned(t, p)
	eraseVictim(t, db, p)
}

func TestSQLiteIndexAddsOwnerColumn(t *testing.T) {
	db := openSQLiteFTSDB(t)
	for _, stmt := range []string{
		`CREATE VIRTUAL TABLE notes_idx USING fts5(id UNINDEXED, type UNINDEXED, fields UNINDEXED, text, tokenize='porter unicode61')`,
		`CREATE VIRTUAL TABLE notes_idx_prefix USING fts5(text, content='', contentless_delete=1, tokenize='unicode61 remove_diacritics 0')`,
		`INSERT INTO notes_idx (id, type, fields, text) VALUES ('old', 'note', '{}', 'diary from before')`,
		`INSERT INTO notes_idx_prefix (rowid, text) SELECT rowid, text FROM notes_idx`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	s := openSQLiteFTSTable(t, db, "notes_idx")
	if err := s.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustIndex(t, s, Document{ID: "new", Type: "note", Text: "diary today", Owner: "victim"})
	for _, q := range []string{"diary", "dia"} {
		if got, want := searchOwners(t, s, q), []string{"new:victim", "old:"}; !slices.Equal(got, want) {
			t.Errorf("%q hits %v, want %v", q, got, want)
		}
	}
}

func TestPostgresIndexAddsOwnerColumn(t *testing.T) {
	db := openSearchPG(t)
	if _, err := db.Exec(`CREATE TABLE notes_idx (id TEXT PRIMARY KEY, type TEXT NOT NULL, text TEXT NOT NULL, fields JSONB, tsv TSVECTOR NOT NULL, tsv_prefix TSVECTOR)`); err != nil {
		t.Fatal(err)
	}
	p := openPostgresSearch(t, db, PostgresConfig{Table: "notes_idx"})
	if err := p.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	mustIndex(t, p, Document{ID: "new", Type: "note", Text: "diary today", Owner: "victim"})
	if got, want := searchOwners(t, p, "diary"), []string{"new:victim"}; !slices.Equal(got, want) {
		t.Errorf("hits %v, want %v", got, want)
	}
}

func TestEraseRemovesMemoryDocuments(t *testing.T) {
	m := NewMemory()
	indexOwned(t, m)
	eraseVictim(t, openSQLiteDB(t), m)
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	mustIndex(t, m, Document{ID: "late", Type: "note", Text: "diary late", Owner: "victim"})
	if _, err := framework.NewApp(framework.WithDB(openSQLiteDB(t))).EraseUserData(context.Background(), "victim"); err != nil {
		t.Fatalf("EraseUserData after Close: %v", err)
	}
	if got := searchOwners(t, m, "late"); !slices.Equal(got, []string{"late:victim"}) {
		t.Errorf("erasure after Close reached closed index: %v", got)
	}
}

func TestBatteryStopClosesMemory(t *testing.T) {
	m := NewMemory()
	if err := NewBattery(m).OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	mustIndex(t, m, Document{ID: "d", Type: "note", Text: "diary", Owner: "victim"})
	if _, err := framework.NewApp(framework.WithDB(openSQLiteDB(t))).EraseUserData(context.Background(), "victim"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	if got := searchOwners(t, m, "diary"); !slices.Equal(got, []string{"d:victim"}) {
		t.Errorf("erasure after battery stop reached index: %v", got)
	}
}

var prefixCorpus = []Document{
	{ID: "1", Text: "pagination helpers"},
	{ID: "2", Text: "the cats are running"},
}

func assertEveryPrefixMatches(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b, prefixCorpus...)
	for _, tc := range []struct{ word, id string }{{"pagination", "1"}, {"running", "2"}} {
		for n := 3; n <= len(tc.word); n++ {
			assertSingleID(t, b, Query{Text: tc.word[:n]}, tc.id)
		}
	}
}

func TestSQLiteEveryPrefixMatches(t *testing.T) { assertEveryPrefixMatches(t, newSQLiteFTS(t)) }
func TestPostgresEveryPrefixMatches(t *testing.T) {
	assertEveryPrefixMatches(t, newSearchIndex(t, nil))
}

func assertPrefixWithOtherTerms(t *testing.T, b Backend) {
	t.Helper()
	mustIndex(t, b,
		Document{ID: "1", Text: "pagination helpers"},
		Document{ID: "2", Text: "pagination internals"},
		Document{ID: "3", Text: "the load-balancer restarted"},
	)
	for q, want := range map[string]string{"helpers paginat": "1", "load-balance": "3"} {
		assertSingleID(t, b, Query{Text: q}, want)
	}
}

func TestSQLitePrefixWithOtherTerms(t *testing.T) { assertPrefixWithOtherTerms(t, newSQLiteFTS(t)) }
func TestPostgresPrefixWithOtherTerms(t *testing.T) {
	assertPrefixWithOtherTerms(t, newSearchIndex(t, nil))
}

func assertPrefixPastTermCap(t *testing.T, b Backend) {
	t.Helper()
	for i := range maxQueryTerms {
		mustIndex(t, b, Document{ID: fmt.Sprintf("n%03d", i), Type: "noise", Text: fmt.Sprintf("runnin%03d", i)})
	}
	mustIndex(t, b, Document{ID: "hit", Type: "doc", Text: "the cats are running"})
	for _, q := range []Query{{Text: "runnin"}, {Text: "runnin", Type: "doc"}} {
		ids := resultIDs(mustSearch(t, b, q))
		if !slices.Contains(ids, "hit") {
			t.Errorf("q=%q type=%q: %d hits, missing hit", q.Text, q.Type, len(ids))
		}
		if q.Type != "" && len(ids) != 1 {
			t.Errorf("q=%q type=%q: %d hits, want 1", q.Text, q.Type, len(ids))
		}
	}
}

func TestSQLitePrefixPastTermCap(t *testing.T)   { assertPrefixPastTermCap(t, newSQLiteFTS(t)) }
func TestPostgresPrefixPastTermCap(t *testing.T) { assertPrefixPastTermCap(t, newSearchIndex(t, nil)) }

func TestSQLitePrefixIndexFollowsDeletes(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx,
		Document{ID: "1", Text: "pagination helpers"},
		Document{ID: "1", Text: "other words"},
		Document{ID: "2", Text: "paginated list"},
	)
	if err := idx.Delete(context.Background(), "2"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := idx.db.QueryRow(`SELECT count(*) FROM ` + idx.quotedPrefix + ` WHERE ` + idx.quotedPrefix + ` MATCH '"pag"*'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("companion index kept %d rows", n)
	}
}

func TestSQLiteDropsOldPrefixVocab(t *testing.T) {
	idx := newSQLiteFTS(t)
	if _, err := idx.db.Exec(`CREATE VIRTUAL TABLE ` + idx.quotedVocab + ` USING fts5vocab(` + idx.quotedPrefix + `, 'row')`); err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := idx.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name = 'search_documents_prefix_vocab'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("old vocabulary view survived EnsureSchema")
	}
}

func TestSQLitePrefixBackfillsOldTable(t *testing.T) {
	idx := newSQLiteFTS(t)
	if _, err := idx.db.Exec(`DROP TABLE ` + idx.quotedPrefix); err != nil {
		t.Fatal(err)
	}
	if _, err := idx.db.Exec(`INSERT INTO `+idx.quotedTable+` (id, type, fields, text) VALUES ('1', '', '{}', ?)`, "pagination helpers"); err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	assertSingleID(t, idx, Query{Text: "paginat"}, "1")
}

func seedOldPGTable(t *testing.T, db *sql.DB, withPrefixCol bool, ids ...string) {
	t.Helper()
	ddl := `CREATE TABLE search_documents (id TEXT PRIMARY KEY, type TEXT NOT NULL, text TEXT NOT NULL, fields JSONB, tsv TSVECTOR NOT NULL)`
	if withPrefixCol {
		ddl = `CREATE TABLE search_documents (id TEXT PRIMARY KEY, type TEXT NOT NULL, text TEXT NOT NULL, fields JSONB, tsv TSVECTOR NOT NULL, tsv_prefix TSVECTOR)`
	}
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := db.Exec(`INSERT INTO search_documents (id, type, text, fields, tsv) VALUES ($1, '', 'pagination helpers', '{}', to_tsvector('english', 'pagination helpers'))`, id); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostgresPrefixBackfillsOldTable(t *testing.T) {
	db := openSearchPG(t)
	seedOldPGTable(t, db, false)
	if _, err := db.Exec(`INSERT INTO search_documents (id, type, text, fields, tsv) VALUES ('1', '', 'helpers', '{"title":"pagination"}', to_tsvector('english', 'helpers pagination'))`); err != nil {
		t.Fatal(err)
	}
	idx := openPostgresSearch(t, db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}})
	assertSingleID(t, idx, Query{Text: "paginat"}, "1")
}

// A table the last release filled holds "INV-1234" as inv and the signed
// number -1234, which a query split at the hyphen does not match. The first
// start after the upgrade writes its vectors again.
func TestPostgresResplitsOldVectors(t *testing.T) {
	for name, c := range map[string]resplitCase{
		"filled by an older release": {comment: "'" + prefixFilledComment + "'"},
		"first fill cut short":       {comment: "NULL"},
		"a batch deleted under it":   {comment: "'" + prefixFilledComment + "'", deleteSecond: true},
	} {
		t.Run(name, c.run)
	}
}

type resplitCase struct {
	comment      string // the comment the older release left on tsv_prefix, as SQL
	deleteSecond bool   // another session deletes the second batch's row while it is written
}

func (c resplitCase) run(t *testing.T) {
	ctx, db := context.Background(), openSearchPG(t)
	idx := openPostgresSearch(t, db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}})
	for _, doc := range []Document{
		{ID: "1", Text: "invoice INV-1234", Fields: map[string]any{"title": "PO-77 widget"}},
		{ID: "2", Text: "invoice two"},
		{ID: "3", Text: "invoice INV-3333"},
	} {
		if err := idx.Index(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	c.splitTheOldWay(t, db, idx)
	// The rows are written again a batch at a time and none is emptied first:
	// a search in between finds all of them.
	defer func(n int) { prefixBackfillBatch = n }(prefixBackfillBatch)
	prefixBackfillBatch = 1
	batches := 0
	var commit sync.WaitGroup
	afterPrefixBatch = func(int64) {
		batches++
		if c.deleteSecond {
			if batches == 1 {
				deleteLater(t, pgtest.Replica(t, db), &commit, "2")
			}
			return
		}
		if res := mustSearch(t, idx, Query{Text: "invoi"}); len(res) != 3 {
			t.Errorf("batch %d: %d of 3 documents found while the vectors are written again", batches, len(res))
		}
	}
	defer func() { afterPrefixBatch = nil }()
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	commit.Wait()
	if batches < 3 {
		t.Errorf("the vectors were written again in %d batches, want >= 3", batches)
	}
	for _, q := range []string{"INV-1234", "1234", "PO-77", "77 widg"} {
		assertSingleID(t, idx, Query{Text: q}, "1")
	}
	assertSingleID(t, idx, Query{Text: "3333"}, "3")
	batches = 0
	if err := idx.EnsureSchema(ctx); err != nil || batches != 0 {
		t.Errorf("second start: %v, %d batches, want none", err, batches)
	}
}

// splitTheOldWay writes every row's vectors as a release before the hyphen
// split did, and leaves that release's comment.
func (c resplitCase) splitTheOldWay(t *testing.T, db *sql.DB, idx *PostgresSearch) {
	t.Helper()
	for _, stmt := range []string{
		`ALTER TABLE search_documents DISABLE TRIGGER USER`,
		`UPDATE search_documents SET tsv = to_tsvector('english', text || ' ' || coalesce(fields->>'title', '')), tsv_prefix = to_tsvector('simple', text || ' ' || coalesce(fields->>'title', ''))`,
		`ALTER TABLE search_documents ENABLE TRIGGER USER`,
		`COMMENT ON COLUMN search_documents.tsv_prefix IS ` + c.comment,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if res := mustSearch(t, idx, Query{Text: "1234"}); len(res) != 0 {
		t.Fatalf("the old vectors already answer 1234 (%d hits), so this proves nothing", len(res))
	}
}

// deleteLater deletes a document in another session and commits a moment
// later, so the statement that picked the row waits and then finds it gone.
func deleteLater(t *testing.T, replica *sql.DB, commit *sync.WaitGroup, id string) {
	other, err := replica.Begin()
	if err != nil {
		t.Error(err)
		return
	}
	if _, err := other.Exec(`DELETE FROM search_documents WHERE id = $1`, id); err != nil {
		_ = other.Rollback()
		t.Error(err)
		return
	}
	commit.Go(func() {
		time.Sleep(300 * time.Millisecond)
		_ = other.Commit()
	})
}

func TestPostgresBackfillLeavesTableOpen(t *testing.T) {
	ctx, db := context.Background(), openSearchPG(t)
	seedOldPGTable(t, db, false, "1", "2", "3")
	idx, err := NewPostgres(db, PostgresConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func(n int) { prefixBackfillBatch = n }(prefixBackfillBatch)
	prefixBackfillBatch = 1
	batches := 0
	afterPrefixBatch = func(int64) {
		batches++
		qctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := idx.Search(qctx, Query{Text: "pagination"}); err != nil {
			t.Errorf("search during backfill: %v", err)
		}
	}
	defer func() { afterPrefixBatch = nil }()
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if batches < 3 {
		t.Errorf("backfill ran %d batches, want >= 3", batches)
	}
	batches = 0
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if batches != 0 {
		t.Errorf("second boot ran %d backfill batches, want 0", batches)
	}
	if res := mustSearch(t, idx, Query{Text: "paginat"}); len(res) != 3 {
		t.Fatalf("prefix hits = %d, want 3", len(res))
	}
}

func stealNextPrefixRow(t *testing.T, db, replica *sql.DB, commit *sync.WaitGroup) {
	var next string
	if err := db.QueryRow(`SELECT id FROM search_documents WHERE tsv_prefix IS NULL LIMIT 1`).Scan(&next); err != nil {
		t.Error(err)
		return
	}
	other, err := replica.Begin()
	if err != nil {
		t.Error(err)
		return
	}
	if _, err := other.Exec(`UPDATE search_documents SET tsv_prefix = to_tsvector('simple', text) WHERE id = $1`, next); err != nil {
		_ = other.Rollback()
		t.Error(err)
		return
	}
	commit.Go(func() {
		time.Sleep(300 * time.Millisecond)
		_ = other.Commit()
	})
}

func TestPostgresBackfillOutlastsLostBatch(t *testing.T) {
	ctx, db := context.Background(), openSearchPG(t)
	replica := pgtest.Replica(t, db)
	seedOldPGTable(t, db, true, "1", "2", "3")
	idx, err := NewPostgres(db, PostgresConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer func(n int) { prefixBackfillBatch = n }(prefixBackfillBatch)
	prefixBackfillBatch = 1
	var filled []int64
	var commit sync.WaitGroup
	afterPrefixBatch = func(n int64) {
		filled = append(filled, n)
		if len(filled) == 1 {
			stealNextPrefixRow(t, db, replica, &commit)
		}
	}
	defer func() { afterPrefixBatch = nil }()
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	commit.Wait()
	var unfilled int
	if err := db.QueryRow(`SELECT COUNT(*) FROM search_documents WHERE tsv_prefix IS NULL`).Scan(&unfilled); err != nil {
		t.Fatal(err)
	}
	if unfilled != 0 {
		t.Errorf("%d rows left unfilled (batches %v)", unfilled, filled)
	}
	if lost := slices.Index(filled, 0); lost < 0 || !slices.ContainsFunc(filled[lost:], func(n int64) bool { return n > 0 }) {
		t.Errorf("batches %v: no lost batch with rows left", filled)
	}
}

const oldReleaseUpsert = `INSERT INTO search_documents (id, type, text, fields, tsv)
VALUES ($1, '', $2, '{}', to_tsvector('english', $2))
ON CONFLICT (id) DO UPDATE SET type = EXCLUDED.type, text = EXCLUDED.text, fields = EXCLUDED.fields, tsv = EXCLUDED.tsv`

func TestPostgresPrefixTracksWeightedFields(t *testing.T) {
	first := newSearchIndex(t, nil)
	idx := openPostgresSearch(t, first.db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}})
	mustIndex(t, idx, Document{ID: "1", Text: "helpers", Fields: map[string]any{"title": "pagination"}})
	assertSingleID(t, idx, Query{Text: "paginat"}, "1")
}

func TestPostgresConcurrentTriggerSwap(t *testing.T) {
	ctx, first := context.Background(), newSearchIndex(t, nil)
	if _, err := first.db.Exec(`DROP FUNCTION search_documents_tsv_prefix() CASCADE`); err != nil {
		t.Fatal(err)
	}
	first.db.SetMaxOpenConns(8)
	first.db.SetMaxIdleConns(8)
	var warm sync.WaitGroup
	for range 6 {
		warm.Go(func() { _, _ = first.db.Exec(`SELECT pg_sleep(0.05)`) })
	}
	warm.Wait()
	start, errs := make(chan struct{}), make(chan error, 6)
	for range cap(errs) {
		go func() {
			<-start
			idx, err := NewPostgres(first.db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}})
			if err == nil {
				err = idx.ensurePrefixTrigger(ctx)
			}
			errs <- err
		}()
	}
	close(start)
	for range cap(errs) {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
}

func TestPostgresPrefixFollowsOldWriters(t *testing.T) {
	ctx, idx := context.Background(), newSearchIndex(t, nil)
	mustIndex(t, idx, Document{ID: "1", Text: "helpers"})
	for _, row := range []struct{ id, text string }{{"2", "pagination helpers"}, {"1", "the cats are running"}} {
		if _, err := idx.db.Exec(oldReleaseUpsert, row.id, row.text); err != nil {
			t.Fatal(err)
		}
	}
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ q, want string }{{"paginat", "2"}, {"helpe", "2"}, {"runnin", "1"}} {
		assertSingleID(t, idx, Query{Text: tc.q}, tc.want)
	}
}

func TestPostgresKeepsWordsOfOlderRows(t *testing.T) {
	ctx, idx := context.Background(), newSearchIndex(t, map[string]byte{"file": 'B'})
	doc := Document{ID: "1", Text: "mail admin@acme.test about load-balancer", Fields: map[string]any{"file": "src/app/pagination.tsx"}}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := idx.db.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE OR REPLACE FUNCTION search_documents_tsv_prefix() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	NEW.tsv_prefix := setweight(to_tsvector('simple'::regconfig, NEW.text), 'A')
		|| setweight(to_tsvector('simple'::regconfig, NEW.fields->>'file'), 'B');
	RETURN NEW;
END $$`)
	exec(`INSERT INTO search_documents (id, type, text, fields, tsv) VALUES ($1, '', $2, '{"file": "src/app/pagination.tsx"}',
		setweight(to_tsvector('english', $2), 'A') || setweight(to_tsvector('english', 'src/app/pagination.tsx'), 'B'))`, doc.ID, doc.Text)
	check := func(when string, want []string, queries ...string) {
		t.Helper()
		for _, q := range queries {
			assertMatches(t, idx, matchCase{when + " " + q, Query{Text: q}, want})
		}
	}
	found := []string{"mail", "admin", "adm", "src", "load-balancer", "load-bal", "balancer", "about mai"}
	missed := []string{"admin@acme.test", "acme", "pagination.tsx", "app paginat"}
	check("older build", []string{"1"}, found...)
	check("older build", []string{}, missed...)
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	check("after boot", []string{"1"}, found...)
	check("after boot", []string{}, missed...)
	mustIndex(t, idx, doc)
	check("indexed again", []string{"1"}, append(found, missed...)...)
}

func openSQLiteDB(t *testing.T) *sql.DB {
	t.Helper()
	return sqltest.OpenMemory(t)
}

func sqliteFTS5Available(db *sql.DB) error {
	if _, err := db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS fts5_probe USING fts5(x)`); err != nil {
		return err
	}
	_, _ = db.Exec(`DROP TABLE IF EXISTS fts5_probe`)
	return nil
}

func openSQLiteFTSDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openSQLiteDB(t)
	if err := sqliteFTS5Available(db); err != nil {
		t.Skipf("FTS5 not available in this SQLite build: %v (rebuild with -tags sqlite_fts5)", err)
	}
	return db
}

func newSQLiteFTS(t *testing.T) *SQLiteFTS {
	t.Helper()
	return openSQLiteFTSTable(t, openSQLiteFTSDB(t), "")
}

func openSQLiteFTSTable(t *testing.T, db *sql.DB, table string) *SQLiteFTS {
	t.Helper()
	idx, err := NewSQLiteFTS(db, SQLiteFTSConfig{Table: table})
	if err != nil {
		t.Fatalf("NewSQLiteFTS(%q): %v", table, err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema(%q): %v", table, err)
	}
	return idx
}

func TestBuildFts5Query(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"whitespace only", "   \t\n ", ""},
		{"single term prefixes last", "pagination", `"pagination"*`},
		{"two terms space joined", "hello world", `"hello" "world"*`},
		{"prefix only on last term", "a b c", `"a" "b" "c"*`},
		{"drops operators and punctuation", "a & b | c", `"a" "b" "c"*`},
		{"strips fts5 metachars", ":* ! ( )", ""},
		{"sql injection attempt", "'; DROP TABLE x; --", `"drop" "table" "x"*`},
		{"fts5 AND operator neutralised", "a AND b", `"a" "and" "b"*`},
		{"fts5 OR operator neutralised", "a OR b", `"a" "or" "b"*`},
		{"fts5 NOT operator neutralised", "a NOT b", `"a" "not" "b"*`},
		{"fts5 NEAR operator neutralised", "a NEAR b", `"a" "near" "b"*`},
		{"parens payload", "(a) (b)", `"a" "b"*`},
		{"dedupes repeated", "go go go", `"go"*`},
		{"dedupes case-insensitive", "Go go GO", `"go"*`},
		{"hyphen splits a term", "e-commerce", `"e" "commerce"*`},
		{"column filter split", "col:value other", `"col" "value" "other"*`},
		{"apostrophe splits", "won't", `"won" "t"*`},
		{"other-number rune kept", "H₂O", `"h₂o"*`},
		{"pure punctuation dropped", "---", ""},
		{"underscore kept", "foo_bar baz", `"foo_bar" "baz"*`},
		{"unicode letters kept", "café résumé", `"café" "résumé"*`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildFts5Query(tc.in); got != tc.want {
				t.Fatalf("buildFts5Query(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildFts5QueryBounded(t *testing.T) {
	assertBoundedQueryBuilder(t, buildFts5Query, func(s string) int { return strings.Count(s, `"`) / 2 }, `"*`)
}

func TestSQLiteEnsureSchemaIdempotent(t *testing.T) {
	if err := newSQLiteFTS(t).EnsureSchema(context.Background()); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
}

func TestSQLiteIndexSearchRoundTrip(t *testing.T) { assertIndexSearchRoundTrip(t, newSQLiteFTS(t)) }

func TestSQLiteFindsOtherNumberText(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Type: "notes", Text: "H₂O"})
	assertSingleID(t, idx, Query{Text: "H₂O", Limit: 10}, "1")
}

func TestSQLiteDelete(t *testing.T) { assertDeleteRemoves(t, newSQLiteFTS(t)) }

func TestSQLiteRankOrder(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx,
		Document{ID: "frequent", Text: "pagination pagination pagination details overview"},
		Document{ID: "sparse", Text: "pagination overview and summary notes"},
	)
	res := mustSearch(t, idx, Query{Text: "pagination"})
	if len(res) != 2 || res[0].Document.ID != "frequent" || res[0].Score <= res[1].Score {
		t.Fatalf("unexpected rank order/scores: %+v", res)
	}
}

func TestSQLiteTypeFilter(t *testing.T)             { assertTypeFilter(t, newSQLiteFTS(t)) }
func TestSQLiteFieldEqualsTenantScope(t *testing.T) { assertTenantFieldEquals(t, newSQLiteFTS(t)) }
func TestSQLitePrefixMatch(t *testing.T)            { assertPrefixMatch(t, newSQLiteFTS(t)) }
func TestSQLiteEmptyQuery(t *testing.T)             { assertEmptyQueryBehavior(t, newSQLiteFTS(t)) }
func TestSQLiteLimitOffset(t *testing.T)            { assertLimitOffset(t, newSQLiteFTS(t)) }
func TestSQLitePaginationBoundsClamped(t *testing.T) {
	assertPaginationBoundsClamped(t, newSQLiteFTS(t))
}
func TestSQLiteFieldEqualsMultiPair(t *testing.T) {
	assertFieldEqualsMultiPair(t, newSQLiteFTS(t), "gofastr doc", "gofastr")
}
func TestSQLiteApostropheQueryMatches(t *testing.T) { assertApostropheQueryMatches(t, newSQLiteFTS(t)) }

func TestSQLiteFieldEqualsStringOnly(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Text: "hello world", Fields: map[string]any{"count": 42}})
	assertZeroHits(t, idx, Query{Text: "hello", FieldEquals: map[string]string{"count": "42"}})
	mustIndex(t, idx, Document{ID: "2", Text: "hello world", Fields: map[string]any{"count": "42"}})
	assertSingleID(t, idx, Query{Text: "hello", FieldEquals: map[string]string{"count": "42"}}, "2")
}

func TestSQLiteFieldEqualsSkipsJSONText(t *testing.T) {
	idx := newSQLiteFTS(t)
	for id, v := range map[string]any{"arr": []string{"acme"}, "obj": map[string]any{"a": 1}} {
		mustIndex(t, idx, Document{ID: id, Text: "hello", Fields: map[string]any{"tenant": v}})
	}
	for _, want := range []string{`["acme"]`, `{"a":1}`} {
		fe := map[string]string{"tenant": want}
		assertZeroHits(t, idx, Query{Text: "hello", FieldEquals: fe})
		assertZeroHits(t, idx, Query{FieldEquals: fe})
	}
}

func TestSQLiteAdversarialQuery(t *testing.T) {
	var docs []Document
	for i := range 3 {
		docs = append(docs, Document{ID: fmt.Sprintf("safe-%d", i), Text: fmt.Sprintf("benign document number %d about gofastr", i)})
	}
	hostile := []string{
		"'; DROP TABLE x; --", "a AND b OR c NOT d NEAR e", "); DROP SCHEMA public;--",
		"$$ || $$", "%' OR '1'='1", "col:value AND (secret)",
	}
	assertAdversarialQueries(t, newSQLiteFTS(t), docs, hostile)
}

func TestSQLiteStemming(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "the cats are running fast"})
	assertSingleID(t, idx, Query{Text: "cat"}, "1")
}

func TestSQLiteHyphenatedQueryTerm(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "the load-balancer restarted"})
	assertSingleID(t, idx, Query{Text: "load-balancer"}, "1")
}

func TestSQLiteHostileTableNameRejected(t *testing.T) {
	db := sqltest.OpenMemory(t)
	for _, name := range []string{`foo; DROP TABLE x; --`, `foo" OR 1=1`, `foo'`, `foo bar`, `foo--`, `1foo`} {
		if _, err := NewSQLiteFTS(db, SQLiteFTSConfig{Table: name}); err == nil {
			t.Fatalf("hostile table name %q was accepted", name)
		}
	}
}

func TestSQLiteNilDBRejected(t *testing.T) {
	if _, err := NewSQLiteFTS(nil, SQLiteFTSConfig{}); err == nil {
		t.Fatal("nil db should be rejected")
	}
}

func assertBoundFieldKey(t *testing.T, k string) {
	t.Helper()
	backends := []Backend{newSQLiteFTS(t), NewMemory()}
	docs := []Document{
		{ID: "keyed", Text: "hello world", Fields: map[string]any{k: "acme"}},
		{ID: "plain", Text: "hello world", Fields: map[string]any{"tenant": "acme"}},
	}
	for _, b := range backends {
		mustIndex(t, b, docs...)
		for _, text := range []string{"hello", ""} {
			assertSingleID(t, b, Query{Text: text, FieldEquals: map[string]string{k: "acme"}}, "keyed")
			assertZeroHits(t, b, Query{Text: text, FieldEquals: map[string]string{k: "other"}})
		}
	}
}

func TestSQLiteFieldEqualsKeyIsBound(t *testing.T) {
	keys := []string{
		"tenant-id", "tenant.x", `tenant" OR 1=1 --`, `tenant']; DROP TABLE x;--`,
		`tenant" --`, `tenant OR '1'='1`, "", "ten ant",
	}
	for _, k := range keys {
		assertBoundFieldKey(t, k)
	}
}

func TestSQLiteAttachedSchemaTableBoots(t *testing.T) {
	db := openSQLiteFTSDB(t)
	for _, stmt := range []string{
		`ATTACH DATABASE ':memory:' AS aux`,
		`CREATE VIRTUAL TABLE aux.docs USING fts5(id UNINDEXED, type UNINDEXED, fields UNINDEXED, text, tokenize='porter unicode61')`,
		`INSERT INTO aux.docs (id, type, fields, text) VALUES ('old', 't', NULL, 'gopher burrow')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	idx := openSQLiteFTSTable(t, db, "aux.docs")
	mustIndex(t, idx, Document{ID: "new", Type: "t", Owner: "u1", Text: "gopher den"})
	idx = openSQLiteFTSTable(t, db, "aux.docs")
	res := mustSearch(t, idx, Query{Text: "gopher"})
	if len(res) != 2 {
		t.Fatalf("search found %d docs, want 2: %+v", len(res), res)
	}
	for _, r := range res {
		if r.Document.ID == "new" && r.Document.Owner != "u1" {
			t.Fatalf("new owner = %q after reboot, want u1", r.Document.Owner)
		}
	}
	var mainTables int
	if err := db.QueryRow(`SELECT count(*) FROM main.sqlite_master WHERE name LIKE 'docs%'`).Scan(&mainTables); err != nil {
		t.Fatal(err)
	}
	if mainTables != 0 {
		t.Fatalf("%d docs tables landed in main, want 0", mainTables)
	}
}

func TestSQLiteCaseVariantKeepsPrefixIndex(t *testing.T) {
	db := openSQLiteFTSDB(t)
	first := openSQLiteFTSTable(t, db, "docs")
	mustIndex(t, first,
		Document{ID: "a", Type: "t", Text: "gopher burrow"},
		Document{ID: "b", Type: "t", Text: "cat nap"},
		Document{ID: "c", Type: "t", Text: "dog walk"},
	)
	totals := func() string {
		t.Helper()
		var b []byte
		if err := db.QueryRow(`SELECT block FROM docs_prefix_data WHERE id = 1`).Scan(&b); err != nil {
			t.Fatalf("read prefix totals: %v", err)
		}
		return fmt.Sprintf("%x", b)
	}
	before, want := assertSingleID(t, first, Query{Text: "goph"}, "a")[0].Score, totals()
	again := openSQLiteFTSTable(t, db, "Docs")
	if got := totals(); got != want {
		t.Errorf("prefix index totals = %s, want %s", got, want)
	}
	if got := assertSingleID(t, again, Query{Text: "goph"}, "a")[0].Score; got != before {
		t.Errorf("score after reopening as Docs = %v, want %v", got, before)
	}
}

var sqlBackends = map[string]func(*testing.T) Backend{
	"sqlite":   func(t *testing.T) Backend { return newSQLiteFTS(t) },
	"postgres": func(t *testing.T) Backend { return newSearchIndex(t, nil) },
}

func TestListingPagesWithoutAQuery(t *testing.T) {
	for name, open := range sqlBackends {
		t.Run(name, func(t *testing.T) {
			b := open(t)
			for _, id := range []string{"1", "2", "3", "4"} {
				mustIndex(t, b, Document{ID: id, Type: "note", Text: "entry " + id})
			}
			mustIndex(t, b, Document{ID: "0", Type: "other", Text: "entry 0"})
			for _, c := range []struct {
				limit, offset int
				want          []string
			}{
				{0, 1, []string{"2", "3", "4"}}, {2, 1, []string{"2", "3"}}, {0, 9, nil}, {1, -5, []string{"1"}},
			} {
				got := resultIDs(mustSearch(t, b, Query{Type: "note", Limit: c.limit, Offset: c.offset}))
				if !slices.Equal(got, c.want) {
					t.Errorf("limit %d offset %d: got %v, want %v", c.limit, c.offset, got, c.want)
				}
			}
		})
	}
}

func TestSQLBackendsWrapACancelledStatement(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for name, open := range sqlBackends {
		t.Run(name, func(t *testing.T) {
			b := open(t)
			mustIndex(t, b, Document{ID: "kept", Text: "hello world"})
			_, searchErr := b.Search(gone, Query{Text: "hello"})
			_, listErr := b.Search(gone, Query{})
			for op, err := range map[string]error{
				"index": b.Index(gone, Document{ID: "new", Text: "hello again"}), "delete": b.Delete(gone, "kept"), "search": searchErr, "list": listErr,
			} {
				if err == nil || !strings.HasPrefix(err.Error(), "search: ") || !errors.Is(err, context.Canceled) {
					t.Errorf("%s under a cancelled context = %v", op, err)
				}
			}
			assertSingleID(t, b, Query{Text: "hello"}, "kept")
		})
	}
}

func TestMemoryIndexCompactionAndTopK(t *testing.T) {
	m := NewMemory()
	for i := range 90 {
		id := fmt.Sprintf("d%03d", i)
		term := fmt.Sprintf("pref%02d", i%15)
		mustIndex(t, m, Document{ID: id, Type: "doc", Text: term + " common " + strings.Repeat("common ", i%4)})
	}
	// Multi-prefix single-term query hitting accumulatePostingScoresLocked + top-K heap siftDown/tie-break.
	got := mustSearch(t, m, Query{Text: "pref", Type: "doc", Limit: 5, Offset: 2})
	if len(got) != 5 {
		t.Fatalf("multi-prefix top-K got %d, want 5", len(got))
	}
	if empty := mustSearch(t, m, Query{Text: "pref", Type: "missing", Limit: 5}); len(empty) != 0 {
		t.Fatalf("filtered multi-prefix got %d, want 0", len(empty))
	}
	// Delete > 64 docs to trigger tombstone compaction, then query remaining docs.
	for i := range 70 {
		if err := m.Delete(context.Background(), fmt.Sprintf("d%03d", i)); err != nil {
			t.Fatalf("delete %d: %v", i, err)
		}
	}
	rem := mustSearch(t, m, Query{Text: "common", Limit: 50})
	if len(rem) != 20 {
		t.Fatalf("after compaction got %d docs, want 20", len(rem))
	}
	if len(m.slots) > 26 {
		t.Fatalf("after compaction len(m.slots) = %d, want <= 26", len(m.slots))
	}
	// Repeatedly re-indexing one document must reclaim dead slots on compaction.
	mReclaim := NewMemory()
	defer mReclaim.Close()
	for i := range 200 {
		mustIndex(t, mReclaim, Document{ID: "only", Type: "doc", Text: fmt.Sprintf("alpha rev%d", i)})
	}
	if len(mReclaim.slots) > 65 {
		t.Fatalf("Memory slots not reclaimed after 200 replacements: len=%d", len(mReclaim.slots))
	}
	assertSingleID(t, mReclaim, Query{Text: "alpha"}, "only")
	// Multi-term query where second term is rarer + missing term + equal-score tie-break.
	if rare := mustSearch(t, m, Query{Text: "common pref10", Limit: 2}); len(rare) == 0 {
		t.Fatalf("expected hits for common pref10")
	}
	if three := mustSearch(t, m, Query{Text: "common pref10 pref", Limit: 2}); len(three) == 0 {
		t.Fatalf("expected hits for 3-term query")
	}
	assertZeroHits(t, m, Query{Text: "common nonexistent"})
	assertZeroHits(t, m, Query{Text: "nonexistent common"})
	assertZeroHits(t, m, Query{Text: "common missing1 pref"})
	assertZeroHits(t, m, Query{Text: "zzz"})
	assertZeroHits(t, m, Query{Text: "common", Limit: 5, Offset: 100})
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for _, q := range []Query{{}, {Text: "common"}, {Text: "pref"}, {Text: "common pref10"}} {
		if _, err := m.Search(gone, q); !errors.Is(err, context.Canceled) {
			t.Fatalf("Search(%+v) with cancelled ctx = %v, want Canceled", q, err)
		}
	}
}

func TestSQLiteFTSIDsBackfill(t *testing.T) {
	db := openSQLiteFTSDB(t)
	first := openSQLiteFTSTable(t, db, "backfill_docs")
	mustIndex(t, first, Document{ID: "a", Text: "alpha"}, Document{ID: "b", Text: "beta"})
	if _, err := db.Exec(`DROP TABLE backfill_docs_ids`); err != nil {
		t.Fatalf("drop _ids: %v", err)
	}
	reopened := openSQLiteFTSTable(t, db, "backfill_docs")
	if err := reopened.Delete(context.Background(), "missing"); err != nil {
		t.Fatalf("delete missing id: %v", err)
	}
	if err := reopened.Delete(context.Background(), "a"); err != nil {
		t.Fatalf("delete after backfill: %v", err)
	}
	assertSingleID(t, reopened, Query{Text: "beta"}, "b")
	assertZeroHits(t, reopened, Query{Text: "alpha"})

	// Simulate an older binary deleting "b" and inserting "c" directly in the
	// main FTS table while leaving backfill_docs_ids untouched (same row count!).
	if _, err := db.Exec(`DELETE FROM backfill_docs WHERE id = 'b'`); err != nil {
		t.Fatalf("stale delete: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO backfill_docs (id, type, fields, owner, text) VALUES ('c', '', '{}', '', 'gamma')`); err != nil {
		t.Fatalf("stale insert: %v", err)
	}
	resynced := openSQLiteFTSTable(t, db, "backfill_docs")
	mustIndex(t, resynced, Document{ID: "c", Text: "gamma updated"})
	assertSingleID(t, resynced, Query{Text: "gamma"}, "c")
	if err := resynced.Delete(context.Background(), "c"); err != nil {
		t.Fatalf("delete after stale resync: %v", err)
	}
	assertZeroHits(t, resynced, Query{Text: "gamma"})

	// Simulate a stale _ids row pointing at another document's rowid: deleting
	// the stale ID must not remove the unrelated document occupying that rowid.
	stale := openSQLiteFTSTable(t, db, "stale_rowid_docs")
	mustIndex(t, stale, Document{ID: "victim", Text: "protected"}, Document{ID: "target", Text: "removable"})
	var victimRowID int64
	if err := db.QueryRow(`SELECT rowid FROM stale_rowid_docs WHERE id = 'victim'`).Scan(&victimRowID); err != nil {
		t.Fatalf("lookup victim rowid: %v", err)
	}
	if _, err := db.Exec(`UPDATE stale_rowid_docs_ids SET doc_rowid = ? WHERE id = 'target'`, victimRowID); err != nil {
		t.Fatalf("poison _ids rowid: %v", err)
	}
	if err := stale.Delete(context.Background(), "target"); err != nil {
		t.Fatalf("delete with stale _ids rowid: %v", err)
	}
	assertSingleID(t, stale, Query{Text: "protected"}, "victim")
	assertZeroHits(t, stale, Query{Text: "removable"})

	// Mixed-version overlap: an older binary indexes after EnsureSchema, so it
	// writes no _ids row. Nothing runs EnsureSchema again before Delete or Index.
	mixed := openSQLiteFTSTable(t, db, "mixed_version_docs")
	if _, err := db.Exec(`INSERT INTO mixed_version_docs (id, type, fields, owner, text) VALUES ('d1', '', '{}', '', 'secret alpha')`); err != nil {
		t.Fatalf("legacy index d1: %v", err)
	}
	if err := mixed.Delete(context.Background(), "d1"); err != nil {
		t.Fatalf("delete with no _ids row: %v", err)
	}
	assertZeroHits(t, mixed, Query{Text: "secret"})
	if _, err := db.Exec(`INSERT INTO mixed_version_docs (id, type, fields, owner, text) VALUES ('d2', '', '{}', '', 'beta one')`); err != nil {
		t.Fatalf("legacy index d2: %v", err)
	}
	mustIndex(t, mixed, Document{ID: "d2", Text: "beta two"})
	assertSingleID(t, mixed, Query{Text: "beta"}, "d2")
	assertZeroHits(t, mixed, Query{Text: "one"})

	dup := openSQLiteFTSTable(t, db, "dup_id_docs")
	mustIndex(t, dup, Document{ID: "same", Text: "keep"})
	if _, err := db.Exec(`INSERT INTO dup_id_docs (id, type, fields, owner, text) VALUES ('same', '', '{}', '', 'ghost duplicate')`); err != nil {
		t.Fatalf("duplicate fts row: %v", err)
	}
	collapsed := openSQLiteFTSTable(t, db, "dup_id_docs")
	assertSingleID(t, collapsed, Query{Text: "ghost"}, "same")
	assertZeroHits(t, collapsed, Query{Text: "keep"})
	if err := collapsed.Delete(context.Background(), "same"); err != nil {
		t.Fatalf("delete after duplicate collapse: %v", err)
	}
	assertZeroHits(t, collapsed, Query{Text: "ghost"})
}

// legacySQLiteWriter writes to mixed_writers as builds without _ids do.
type legacySQLiteWriter struct{ db *sql.DB }

func (w legacySQLiteWriter) Delete(ctx context.Context, id string) error {
	_, err := w.db.ExecContext(ctx, `DELETE FROM mixed_writers_prefix WHERE rowid IN (SELECT rowid FROM mixed_writers WHERE id = ?)`, id)
	if err != nil {
		return err
	}
	_, err = w.db.ExecContext(ctx, `DELETE FROM mixed_writers WHERE id = ?`, id)
	return err
}

func (w legacySQLiteWriter) Index(ctx context.Context, doc Document) error {
	if err := w.Delete(ctx, doc.ID); err != nil {
		return err
	}
	res, err := w.db.ExecContext(ctx, `INSERT INTO mixed_writers (id, type, fields, owner, text) VALUES (?, '', '{}', '', ?)`, doc.ID, doc.Text)
	if err != nil {
		return err
	}
	rowid, err := res.LastInsertId()
	if err != nil {
		return err
	}
	_, err = w.db.ExecContext(ctx, `INSERT INTO mixed_writers_prefix (rowid, owner, text) VALUES (?, '', ?)`, rowid, doc.Text)
	return err
}

func TestSQLiteFTSMixedVersionWriters(t *testing.T) {
	type writer interface {
		Index(context.Context, Document) error
		Delete(context.Context, string) error
	}
	db := openSQLiteFTSDB(t)
	idx := openSQLiteFTSTable(t, db, "mixed_writers")
	writers := []writer{legacySQLiteWriter{db}, idx}
	words := []string{"amber", "cobalt", "indigo", "ochre", "umber", "violet"}
	rng := rand.New(rand.NewPCG(1408, 1))
	want := map[string]string{}
	for step := range 300 {
		w, id := writers[rng.IntN(2)], fmt.Sprintf("d%d", rng.IntN(12))
		word, text := words[rng.IntN(len(words))], words[rng.IntN(len(words))]+" "+words[rng.IntN(len(words))]
		var err error
		if rng.IntN(3) == 0 {
			err = w.Delete(context.Background(), id)
			delete(want, id)
		} else {
			err = w.Index(context.Background(), Document{ID: id, Text: text})
			want[id] = text
		}
		if err != nil {
			t.Fatalf("step %d: %T on %s: %v", step, w, id, err)
		}
		assertDocTexts(t, idx, "", want)
		assertDocTexts(t, idx, word, want)
	}
}

// TestSQLiteFTSConcurrentWritersWait uses a driver whose transactions start
// deferred: one that reads before it writes fails with SQLITE_BUSY_SNAPSHOT
// when another commits in between, whatever the busy timeout.
func TestSQLiteFTSConcurrentWritersWait(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "docs.db") + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(60000)"
	want, errs := map[string]string{}, make(chan error, 2)
	var idx *SQLiteFTS
	for w := range 2 {
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		own := openSQLiteFTSTable(t, db, "docs")
		idx, want[fmt.Sprint("kept", w)] = own, "amber"
		go func() { errs <- writeAndDelete(own, fmt.Sprint("kept", w), fmt.Sprint("gone", w)) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	assertDocTexts(t, idx, "amber", want)
}

func writeAndDelete(idx *SQLiteFTS, kept, gone string) error {
	ctx := context.Background()
	for range 200 {
		err := errors.Join(
			idx.Index(ctx, Document{ID: kept, Text: "amber"}),
			idx.Index(ctx, Document{ID: gone, Text: "amber"}),
			idx.Delete(ctx, gone))
		if err != nil {
			return err
		}
	}
	return nil
}

func assertDocTexts(t *testing.T, b Backend, word string, docs map[string]string) {
	t.Helper()
	var want, got []string
	for id, text := range docs {
		if strings.Contains(text, word) {
			want = append(want, id+": "+text)
		}
	}
	for _, r := range mustSearch(t, b, Query{Text: word, Limit: 100}) {
		got = append(got, r.Document.ID+": "+r.Document.Text)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("Search %q = %v, want %v", word, got, want)
	}
}

// TestSQLiteFTSFailedWriteChangesNothing breaks one companion table at a time:
// the write must fail and roll back, so the old text stays in the main table.
func TestSQLiteFTSFailedWriteChangesNothing(t *testing.T) {
	ctx := context.Background()
	replace := func(s *SQLiteFTS) error { return s.Index(ctx, Document{ID: "a", Text: "new"}) }
	insert := func(s *SQLiteFTS) error { return s.Index(ctx, Document{ID: "b", Text: "new"}) }
	remove := func(s *SQLiteFTS) error { return s.Delete(ctx, "a") }
	for name, tc := range map[string]struct {
		fault string
		write func(*SQLiteFTS) error
	}{
		"replace, no _ids table":    {`DROP TABLE docs_ids`, replace},
		"delete, no _ids table":     {`DROP TABLE docs_ids`, remove},
		"delete, no prefix table":   {`DROP TABLE docs_prefix`, remove},
		"insert, no prefix table":   {`DROP TABLE docs_prefix`, insert},
		"insert, _ids refuses rows": {`CREATE TRIGGER no_ids BEFORE INSERT ON docs_ids BEGIN SELECT RAISE(ABORT, 'refused'); END`, insert},
		"delete, _ids keeps rows":   {`CREATE TRIGGER no_ids BEFORE DELETE ON docs_ids BEGIN SELECT RAISE(ABORT, 'refused'); END`, remove},
		"reopen, _ids keeps rows":   {`CREATE TRIGGER no_ids BEFORE DELETE ON docs_ids BEGIN SELECT RAISE(ABORT, 'refused'); END`, func(s *SQLiteFTS) error { return s.EnsureSchema(ctx) }},
		"reopen, _ids refuses rows": {`CREATE TRIGGER no_ids BEFORE INSERT ON docs_ids BEGIN SELECT RAISE(ABORT, 'refused'); END`, func(s *SQLiteFTS) error { return s.EnsureSchema(ctx) }},
	} {
		t.Run(name, func(t *testing.T) {
			db := openSQLiteFTSDB(t)
			idx := openSQLiteFTSTable(t, db, "docs")
			mustIndex(t, idx, Document{ID: "a", Text: "old"})
			if _, err := db.Exec(tc.fault); err != nil {
				t.Fatal(err)
			}
			if err := tc.write(idx); err == nil {
				t.Fatal("the write reported success")
			}
			if got := sqltest.Column(t, db, `SELECT id || ':' || text FROM docs`); !slices.Equal(got, []string{"a:old"}) {
				t.Fatalf("rows after the failed write = %v, want [a:old]", got)
			}
		})
	}
}

// cancelAfter is a context cancelled once Err has been read left times.
type cancelAfter struct {
	context.Context
	left int
}

func (c *cancelAfter) Err() error {
	if c.left--; c.left < 0 {
		return context.Canceled
	}
	return nil
}

func TestMemorySearchStopsWhereverItIsCancelled(t *testing.T) {
	for _, text := range []string{"", "alpha", "al", "beta alpha", "beta al"} {
		for checks := 0; ; checks++ {
			m := NewMemory()
			t.Cleanup(func() { _ = m.Close() })
			mustIndex(t, m, Document{ID: "1", Text: "alpha beta"}, Document{ID: "2", Text: "alpine beta"})
			res, err := m.Search(&cancelAfter{context.Background(), checks}, Query{Text: text})
			mustIndex(t, m, Document{ID: "3", Text: "unlocked"})
			if err == nil {
				if checks == 0 || len(res) == 0 {
					t.Fatalf("%q: %d hits after %d checks", text, len(res), checks)
				}
				break
			}
			if !errors.Is(err, context.Canceled) || res != nil {
				t.Fatalf("%q cancelled at check %d = %v, %v", text, checks, res, err)
			}
		}
	}
}

func TestMemoryPagesEqualScoresInIDOrder(t *testing.T) {
	m := NewMemory()
	t.Cleanup(func() { _ = m.Close() })
	for _, id := range []string{"d", "b", "e", "a", "c"} {
		mustIndex(t, m, Document{ID: id, Text: "same"})
	}
	var got []string
	for offset := 0; offset < 6; offset += 2 {
		for _, r := range mustSearch(t, m, Query{Text: "same", Limit: 2, Offset: offset}) {
			got = append(got, r.Document.ID)
		}
	}
	if !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Fatalf("pages = %v", got)
	}
}
