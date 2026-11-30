package dsl

import (
	"errors"
	"net/url"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/filter"
)

// ParseSort and filter.ParseSortValues accept the same sort names, resolve them to the same column,
// and refuse the rest with the same reason code under their own phrase keys.
func TestSortFieldRulesMatchFilter(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "created_at", WireName: "createdAt", Type: schema.Timestamp},
		{Name: "secret", WireName: "secretCode", Type: schema.String, NoQuery: true},
		{Name: "pass", Type: schema.String, Hidden: true},
	}
	code := func(err error) string {
		var e *i18n.Error
		if !errors.As(err, &e) {
			return ""
		}
		return e.Reason.Code()
	}
	for _, tc := range []struct{ name, col, code string }{
		{"title", "title", ""},
		{"createdAt", "created_at", ""},
		{"created_at", "created_at", ""},
		{"secret", "", "not_sortable"},
		{"secretCode", "", "not_sortable"},
		{"pass", "", "invalid_sort_field"},
		{"nope", "", "invalid_sort_field"},
	} {
		dslSorts, dslErr := ParseSort(tc.name, fields)
		qSorts, qErr := filter.ParseSortValues(url.Values{"sort": {tc.name}}, fields)
		if code(dslErr) != tc.code || code(qErr) != tc.code {
			t.Errorf("%s: dsl err %v, filter err %v; want reason %q from both", tc.name, dslErr, qErr, tc.code)
			continue
		}
		if tc.code == "" && (dslSorts[0].Field != tc.col || qSorts[0].Field != tc.col) {
			t.Errorf("%s: dsl column %q, filter column %q; want %q", tc.name, dslSorts[0].Field, qSorts[0].Field, tc.col)
		}
	}
}
