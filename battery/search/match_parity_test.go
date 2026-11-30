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
	}
	cases := []struct {
		name string
		q    Query
		want []string
	}{
		{"empty matches all", Query{}, []string{"1", "2", "3"}},
		{"punctuation matches none", Query{Text: "!!! ..."}, nil},
		{"one term", Query{Text: "gofastr"}, []string{"1", "2"}},
		{"every term", Query{Text: "gofastr fast"}, []string{"1"}},
		{"type", Query{Text: "fast", Type: "page"}, []string{"3"}},
		{"empty with type", Query{Type: "page"}, []string{"3"}},
		{"field equals", Query{Text: "gofastr", FieldEquals: map[string]string{"tenant": "a"}}, []string{"1"}},
		{"type and field", Query{Text: "fast", Type: "post", FieldEquals: map[string]string{"tenant": "b"}}, nil},
		{"sanitized", Query{Text: "(gofastr) apps!"}, []string{"2"}},
	}
	for name, open := range backends {
		t.Run(name, func(t *testing.T) {
			b := open(t)
			ctx := context.Background()
			for _, d := range docs {
				if err := b.Index(ctx, d); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range cases {
				c.q.Limit = 10
				res, err := b.Search(ctx, c.q)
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
		})
	}
}
