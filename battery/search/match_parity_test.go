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
	for name, open := range backends {
		t.Run(name, func(t *testing.T) {
			b := open(t)
			for _, d := range docs {
				if err := b.Index(context.Background(), d); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range cases {
				assertMatches(t, b, c)
			}
		})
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
