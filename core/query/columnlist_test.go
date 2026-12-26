package query

import (
	"strings"
	"testing"
)

func TestEveryBuilderRendersColumnsAlike(t *testing.T) {
	cols := []string{"id", "Order", "t.user", "a b", "x;--y", "*"}
	const want = `id, "order", t."user", ab, xy, *`
	sel, _ := Select(cols...).From("t").Build()
	ins, _ := Insert("t").Columns("id", "Order", "a b", "x;--y").Values(1, 2, 3, 4).Returning(cols...).Build()
	upd, _ := Update("t").Set("n", 1).Returning(cols...).Build()
	updMatch, _ := Update("t").Matching(cols...)
	del, _ := Delete("t").Returning(cols...).Build()
	delMatch, _ := Delete("t").Matching(cols...)
	cases := []struct{ site, sql, prefix, suffix string }{
		{"select", sel, "SELECT ", " FROM"},
		{"insert returning", ins, " RETURNING ", ""},
		{"update returning", upd, " RETURNING ", ""},
		{"update matching", updMatch, "SELECT ", " FROM"},
		{"delete returning", del, " RETURNING ", ""},
		{"delete matching", delMatch, "SELECT ", " FROM"},
	}
	for _, c := range cases {
		if !strings.Contains(c.sql, c.prefix+want+c.suffix) {
			t.Errorf("%s: %q does not hold the column list %q", c.site, c.sql, c.prefix+want+c.suffix)
		}
	}
	if !strings.Contains(ins, `(id, "order", ab, xy) VALUES`) {
		t.Errorf("insert columns: %q does not hold single-ident column list", ins)
	}
}
