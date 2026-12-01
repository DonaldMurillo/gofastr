package crud

import (
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// One table of nested filters through ?rel.field= and through NestedFilter:
// both accept the same filters with the same column, op and values, and refuse the rest with the same reason.
func TestNestedFilterSurfacesAgree(t *testing.T) {
	users := entity.Define("users", entity.EntityConfig{
		Name: "users", Table: "users", Fields: []schema.Field{
			{Name: "age", Type: schema.Int},
			{Name: "nick_name", Type: schema.String},
			{Name: "secret", Type: schema.String, NoQuery: true},
			{Name: "pass", Type: schema.String, Hidden: true},
			{Name: "manager_id", Type: schema.String},
		},
		Relations: []entity.Relation{entity.BelongsTo("manager", "users", "manager_id")},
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
	maxHops := "author" + strings.Repeat(".manager", maxIncludeDepth-1)
	for _, tc := range []struct {
		name   string
		spec   NestedFilter
		reason i18n.Phrase // zero when both surfaces accept the filter
	}{
		{"eq", NestedFilter{Relation: "author", Field: "age", Op: filter.OpEq, Value: "5"}, i18n.Phrase{}},
		{"gte", NestedFilter{Relation: "author", Field: "age", Op: filter.OpGte, Value: "5"}, i18n.Phrase{}},
		{"camel field", NestedFilter{Relation: "author", Field: "nickName", Op: filter.OpLike, Value: "al"}, i18n.Phrase{}},
		{"in", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: []string{"1", "2"}}, i18n.Phrase{}},
		{"self relation", NestedFilter{Relation: "author.manager", Field: "age", Op: filter.OpEq, Value: "1"}, i18n.Phrase{}},
		{"max hops", NestedFilter{Relation: maxHops, Field: "age", Op: filter.OpEq, Value: "1"}, i18n.Phrase{}},
		{"bad value", NestedFilter{Relation: "author", Field: "age", Op: filter.OpEq, Value: "abc"}, reasonNestedFilter},
		{"bad in value", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: []string{"1", "x"}}, reasonNestedFilter},
		{"in over cap", NestedFilter{Relation: "author", Field: "age", Op: filter.OpIn, Values: many}, reasonNestedInListOverCap},
		{"like on int", NestedFilter{Relation: "author", Field: "age", Op: filter.OpLike, Value: "1"}, reasonNestedFilter},
		{"no_query", NestedFilter{Relation: "author", Field: "secret", Op: filter.OpEq, Value: "x"}, reasonNestedNotFilterable},
		{"hidden", NestedFilter{Relation: "author", Field: "pass", Op: filter.OpEq, Value: "x"}, reasonNestedUnknownField},
		{"unknown field", NestedFilter{Relation: "author", Field: "nope", Op: filter.OpEq, Value: "x"}, reasonNestedUnknownField},
		{"unknown relation", NestedFilter{Relation: "editor", Field: "age", Op: filter.OpEq, Value: "1"}, reasonNestedUnknownRel},
		{"too many hops", NestedFilter{Relation: maxHops + ".manager", Field: "age", Op: filter.OpEq, Value: "1"}, reasonNestedTooManyHops},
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
			if got, want := nestedReason(httpErr), tc.reason.Key(); got != want {
				t.Errorf("HTTP refusal %q (%v), want %q", got, httpErr, want)
			}
			if got, want := nestedReason(goErr), tc.reason.Key(); got != want {
				t.Errorf("in-process refusal %q (%v), want %q", got, goErr, want)
			}
			if t.Failed() || !tc.reason.IsZero() {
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

// nestedReason is err's outermost reason key, "" for nil and "unphrased" for an error without one.
func nestedReason(err error) string {
	if err == nil {
		return ""
	}
	var p i18n.Phrased
	if !errors.As(err, &p) {
		return "unphrased"
	}
	reason, _ := p.Phrased()
	return reason.Key()
}
