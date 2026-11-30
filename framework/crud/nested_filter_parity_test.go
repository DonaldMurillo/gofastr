package crud

import (
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// One table of nested filters through ?rel.field= and through NestedFilter:
// both accept the same filters with the same column, op and values, and refuse the rest alike.
func TestNestedFilterSurfacesAgree(t *testing.T) {
	users := entity.Define("users", entity.EntityConfig{
		Name: "users", Table: "users", Fields: []schema.Field{
			{Name: "age", Type: schema.Int},
			{Name: "nick_name", Type: schema.String},
			{Name: "secret", Type: schema.String, NoQuery: true},
			{Name: "pass", Type: schema.String, Hidden: true},
		},
	}.WithTimestamps(false))
	posts := entity.Define("posts", entity.EntityConfig{
		Name: "posts", Table: "posts",
		Fields:    []schema.Field{{Name: "author_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	}.WithTimestamps(false))
	reg := stubRegistry{byName: map[string]*entity.Entity{"users": users, "posts": posts}}
	many := make([]string, filter.MaxINListEntries+1)
	for i := range many {
		many[i] = fmt.Sprint(i)
	}
	for _, tc := range []struct {
		name   string
		spec   NestedFilter
		wantOK bool
	}{
		{"eq", NestedFilter{Relation: "author", Field: "age", Op: filter.OpEq, Value: "5"}, true},
		{"gte", NestedFilter{Relation: "author", Field: "age", Op: filter.OpGte, Value: "5"}, true},
		{"camel field", NestedFilter{Relation: "author", Field: "nickName", Op: filter.OpLike, Value: "al"}, true},
		{"in", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: []string{"1", "2"}}, true},
		{"bad value", NestedFilter{Relation: "author", Field: "age", Op: filter.OpEq, Value: "abc"}, false},
		{"bad in value", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: []string{"1", "x"}}, false},
		{"in over cap", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: many}, false},
		{"like on int", NestedFilter{Relation: "author", Field: "age", Op: filter.OpLike, Value: "1"}, false},
		{"no_query", NestedFilter{Relation: "author", Field: "secret", Op: filter.OpEq, Value: "x"}, false},
		{"hidden", NestedFilter{Relation: "author", Field: "pass", Op: filter.OpEq, Value: "x"}, false},
		{"unknown field", NestedFilter{Relation: "author", Field: "nope", Op: filter.OpEq, Value: "x"}, false},
		{"unknown relation", NestedFilter{Relation: "editor", Field: "age", Op: filter.OpEq, Value: "1"}, false},
		{"too many hops", NestedFilter{Relation: strings.Repeat("author.", maxIncludeDepth+1) + "author", Field: "age", Op: filter.OpEq, Value: "1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := tc.spec.Relation + "." + tc.spec.Field
			if tc.spec.Op != filter.OpEq {
				key += "_" + string(tc.spec.Op)
			}
			values := []string{tc.spec.Value}
			if tc.spec.Op == filter.OpIn {
				values = []string{strings.Join(tc.spec.Values, ",")}
			}
			viaHTTP, httpErr := parseNestedFiltersValues(url.Values{key: values}, posts, reg)
			viaGo, goErr := resolveNestedFilters(posts, reg, []NestedFilter{tc.spec})
			if (httpErr == nil) != tc.wantOK || (goErr == nil) != tc.wantOK {
				t.Fatalf("HTTP err %v, in-process err %v; want ok=%v from both", httpErr, goErr, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			h, g := viaHTTP[0], viaGo[0]
			if h.Field != g.Field || h.Op != g.Op || h.Value != g.Value || !reflect.DeepEqual(h.Values, g.Values) ||
				h.colType != g.colType || len(h.Hops) != len(g.Hops) || h.table != g.table {
				t.Fatalf("HTTP %+v, in-process %+v", h, g)
			}
		})
	}
}
