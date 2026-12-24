package search

import (
	"context"
	"slices"
	"testing"
)

// TestSearchMatchParity runs one table of queries through Memory, SQLite
// FTS5 and Postgres over one corpus and requires the same matched ids
// from each: Type and FieldEquals filter, every term must match, the
// empty query matches all and a punctuation-only one none.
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
		{ID: "4", Type: "note", Text: "foo bar"},
		{ID: "5", Type: "note", Text: "foo barn"},
		{ID: "6", Type: "note", Text: "bar food"},
		{ID: "7", Type: "note", Text: "load-balancer"},
		{ID: "8", Type: "note", Text: "load_queue"},
	}
	cases := []matchCase{
		{"empty matches all", Query{}, []string{"1", "2", "3", "4", "5", "6", "7", "8"}},
		{"punctuation matches none", Query{Text: "!!! ..."}, nil},
		{"one term", Query{Text: "gofastr"}, []string{"1", "2"}},
		{"every term", Query{Text: "gofastr fast"}, []string{"1"}},
		{"type", Query{Text: "fast", Type: "page"}, []string{"3"}},
		{"empty with type", Query{Type: "page"}, []string{"3"}},
		{"field equals", Query{Text: "gofastr", FieldEquals: map[string]string{"tenant": "a"}}, []string{"1"}},
		{"type and field", Query{Text: "fast", Type: "post", FieldEquals: map[string]string{"tenant": "b"}}, nil},
		{"sanitized", Query{Text: "(gofastr) apps!"}, []string{"2"}},
		{"prefix of first component", Query{Text: "loa"}, []string{"7", "8"}},
		{"prefix across hyphen", Query{Text: "load-bal"}, []string{"7"}},
		{"prefix across underscore", Query{Text: "load_que"}, []string{"8"}},
		{"final term is a prefix", Query{Text: "foo bar"}, []string{"4", "5"}},
		{"repeated final term stays the prefix", Query{Text: "foo bar foo"}, []string{"4"}},
	}
	// Postgres kept each of these as one word, while the query is split at
	// the punctuation, so it found none of them.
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
			indexAll(t, b, docs)
			for _, c := range cases {
				assertMatches(t, b, c)
			}
			indexAll(t, b, punctuated)
			for _, c := range inPunctuated {
				assertMatches(t, b, c)
			}
		})
	}
}

// The three backends score in their own units but agree on the order: the
// document that holds a punctuated term more often comes first.
func TestSearchRankParityInPunctuatedText(t *testing.T) {
	docs := []Document{
		{ID: "a", Text: "ask other.test or acme.test or other.test"},
		{ID: "b", Text: "ask acme.test or acme.test or acme.test"},
		{ID: "c", Text: "ask acme.test or other.test or acme.test"},
	}
	for name, b := range map[string]Backend{"memory": NewMemory(), "sqlite": newSQLiteFTS(t), "postgres": newSearchIndex(t, nil)} {
		indexAll(t, b, docs)
		for _, q := range []string{"acme", "acm"} {
			res, err := b.Search(context.Background(), Query{Text: q, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range res {
				got = append(got, r.Document.ID)
			}
			if !slices.Equal(got, []string{"b", "c", "a"}) {
				t.Errorf("%s: %q ranks %v, want [b c a]", name, q, got)
			}
		}
	}
}

func indexAll(t *testing.T, b Backend, docs []Document) {
	t.Helper()
	for _, d := range docs {
		if err := b.Index(context.Background(), d); err != nil {
			t.Fatal(err)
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
	res, err := b.Search(context.Background(), c.q)
	if err != nil {
		t.Fatalf("%s: %v", c.name, err)
	}
	var got []string
	for _, r := range res {
		got = append(got, r.Document.ID)
	}
	slices.Sort(got)
	if !slices.Equal(got, c.want) {
		t.Errorf("%s: matched %v, want %v", c.name, got, c.want)
	}
}
