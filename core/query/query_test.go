package query

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func postsDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE posts (id TEXT, tenant_id TEXT, status TEXT, name TEXT);
INSERT INTO posts VALUES
  ('a1','A','draft','x'),
  ('b1','B','draft','y'),
  ('b2','B','pub','a%b');`); err != nil {
		t.Fatal(err)
	}
	return db
}

func queryIDs(t *testing.T, db *sql.DB, q string, args []any) []string {
	t.Helper()
	rows, err := db.Query(q, args...)
	if err != nil {
		t.Fatalf("query failed\n  sql:  %q\n  args: %v\n  err:  %v", q, args, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func first(sql string, _ []any) string { return sql }

func assertSQLContains(t *testing.T, sql string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(sql, w) {
			t.Errorf("SQL = %q, want to contain %q", sql, w)
		}
	}
}

func assertExactSQLArgs(t *testing.T, gotSQL string, gotArgs []any, wantSQL string, wantArgs []any) {
	t.Helper()
	if gotSQL != wantSQL {
		t.Errorf("SQL = %q, want %q", gotSQL, wantSQL)
	}
	if !reflect.DeepEqual(gotArgs, wantArgs) {
		t.Errorf("args = %#v, want %#v", gotArgs, wantArgs)
	}
}

func TestSelectWithWhere(t *testing.T) {
	sql, args := Select("id", "name").From("users").Where("age > $1", 21).Build()
	assertExactSQLArgs(t, sql, args, "SELECT id, name FROM users WHERE (age > $1)", []any{21})
}

func TestMultipleWhere(t *testing.T) {
	sql, args := Select("*").From("users").Where("age > $1", 21).Where("status = $1", "active").Build()
	assertSQLContains(t, sql, "WHERE", "AND", "$1", "$2")
	if !reflect.DeepEqual(args, []any{21, "active"}) {
		t.Errorf("args = %v, want [21 active]", args)
	}
}

func TestOrWhere(t *testing.T) {
	sql, args := Select("*").From("users").Where("role = $1", "admin").OrWhere("role = $1", "superadmin").Build()
	assertSQLContains(t, sql, "OR")
	if len(args) != 2 {
		t.Errorf("args = %v, want 2 args", args)
	}
}

func TestJoin(t *testing.T) {
	sql, args := Select("users.id", "orders.total").From("users").Join("orders", "orders.user_id = users.id").Where("users.active = $1", true).Build()
	assertSQLContains(t, sql, "JOIN orders ON orders.user_id = users.id")
	if !reflect.DeepEqual(args, []any{true}) {
		t.Errorf("args = %v, want [true]", args)
	}
}

func TestLeftJoin(t *testing.T) {
	sql, _ := Select("users.name", "profiles.bio").From("users").LeftJoin("profiles", "profiles.user_id = users.id").Build()
	assertSQLContains(t, sql, "LEFT JOIN profiles ON profiles.user_id = users.id")
}

func TestOrderLimitOffset(t *testing.T) {
	sql, args := Select("*").From("users").Order("name", "ASC").Limit(10).Offset(20).Build()
	assertSQLContains(t, sql, "ORDER BY name ASC", "LIMIT $1", "OFFSET $2")
	if !reflect.DeepEqual(args, []any{10, 20}) {
		t.Errorf("args = %v, want [10 20]", args)
	}
}

func TestCursorForward(t *testing.T) {
	sql, args := Select("*").From("users").Cursor("id", 42, "forward").Limit(10).Build()
	assertSQLContains(t, sql, "id > $1", "ORDER BY id")
	if len(args) != 2 {
		t.Errorf("args = %v, want 2 args", args)
	}
}

func TestCursorBackward(t *testing.T) {
	sql, args := Select("*").From("users").Cursor("id", 100, "backward").Limit(10).Build()
	assertSQLContains(t, sql, "id < $1")
	if args[0].(int) != 100 {
		t.Errorf("args[0] = %v, want 100", args[0])
	}
}

func TestInsertWithReturning(t *testing.T) {
	sql, args := Insert("users").Columns("name", "email", "age").Values("Alice", "alice@example.com", 30).Returning("id", "created_at").Build()
	assertExactSQLArgs(t, sql, args, "INSERT INTO users (name, email, age) VALUES ($1, $2, $3) RETURNING id, created_at", []any{"Alice", "alice@example.com", 30})
}

func TestUpdateWithSetAndWhere(t *testing.T) {
	sql, args := Update("users").Set("name", "Bob").Set("age", 25).Where("id = $1", 1).Returning("id", "updated_at").Build()
	assertSQLContains(t, sql, "UPDATE users", "SET name = $1, age = $2", "WHERE (id = $3)", "RETURNING id, updated_at")
	if !reflect.DeepEqual(args, []any{"Bob", 25, 1}) {
		t.Errorf("args = %v", args)
	}
}

func TestDeleteWithWhere(t *testing.T) {
	sql, args := Delete("users").Where("id = $1", 5).Build()
	assertExactSQLArgs(t, sql, args, "DELETE FROM users WHERE (id = $1)", []any{5})
}

func TestDeleteReturning(t *testing.T) {
	sql, _ := Delete("users").Where("id = $1", 5).Returning("id", "name").Build()
	if want := "DELETE FROM users WHERE (id = $1) RETURNING id, name"; sql != want {
		t.Errorf("SQL = %q, want %q", sql, want)
	}
}

func TestUpdateOwnsWhereArguments(t *testing.T) {
	binds := []any{5}
	update := Update("users").Where("id = $9", binds...).Set("name", "new")
	binds[0] = 7
	sql, args := update.Build()
	assertExactSQLArgs(t, sql, args, "UPDATE users SET name = $1 WHERE (id = $2)", []any{"new", 5})
	sql, args = update.Matching("id")
	assertExactSQLArgs(t, sql, args, "SELECT id FROM users WHERE (id = $1)", []any{5})
}

func TestWriteMatching(t *testing.T) {
	sql, args := Delete("users").Where("id = $1", 5).Where("deleted_at IS NULL").Matching("id", "name")
	assertExactSQLArgs(t, sql, args, "SELECT id, name FROM users WHERE (id = $1) AND (deleted_at IS NULL)", []any{5})
	sql, args = Update("users").Set("name", "x").Where("id = $1", 5).Where("org = $1", 7).Matching("id")
	assertExactSQLArgs(t, sql, args, "SELECT id FROM users WHERE (id = $1) AND (org = $2)", []any{5, 7})
}

func TestDeleteMultipleWhere(t *testing.T) {
	sql, args := Delete("users").Where("id = $1", 5).Where("status = $1", "inactive").Build()
	assertSQLContains(t, sql, "AND", "$1", "$2")
	if len(args) != 2 {
		t.Errorf("args = %v", args)
	}
}

func TestCount(t *testing.T) {
	sql, args := Count("users").Where("active = $1", true).Build()
	assertExactSQLArgs(t, sql, args, "SELECT COUNT(*) FROM users WHERE (active = $1)", []any{true})
}

func TestCountMultipleWhere(t *testing.T) {
	sql, args := Count("orders").Where("status = $1", "pending").Where("total > $1", 100.0).Build()
	assertSQLContains(t, sql, "SELECT COUNT(*) FROM orders", "AND")
	if len(args) != 2 {
		t.Errorf("args = %v", args)
	}
}

func TestSelectNoClauses(t *testing.T) {
	sql, args := Select("id", "name").From("users").Build()
	if sql != "SELECT id, name FROM users" || len(args) != 0 {
		t.Errorf("got %q %v", sql, args)
	}
}

func TestSelectAllColumns(t *testing.T) {
	sql, _ := Select("*").From("users").Build()
	assertSQLContains(t, sql, "SELECT *")
}

func TestComplexQuery(t *testing.T) {
	sql, args := Select("u.id", "u.name", "p.title").
		From("users u").LeftJoin("posts p", "p.author_id = u.id").
		Where("u.active = $1", true).Where("u.role = $1", "admin").
		Order("u.name", "ASC").Limit(10).Offset(0).Build()
	assertSQLContains(t, sql, "LEFT JOIN posts p ON p.author_id = u.id", "WHERE", "AND", "ORDER BY u.name ASC")
	if len(args) != 4 {
		t.Errorf("args = %v, want 4", args)
	}
}

func TestBuildIdempotent(t *testing.T) {
	qb := Select("id").From("users").Where("active = $1", true).Limit(10).Offset(5)
	sql1, args1 := qb.Build()
	sql2, args2 := qb.Build()
	if sql1 != sql2 || len(args1) != len(args2) {
		t.Errorf("Build not idempotent: %q %v vs %q %v", sql1, args1, sql2, args2)
	}
}

func TestCursorThenWherePlaceholderOrdering(t *testing.T) {
	sql, args := Select("id", "name").From("posts").Cursor("id", 100, "forward").Where("status = $1", "published").Build()
	if strings.Count(sql, "$1") != 1 || strings.Count(sql, "$2") != 1 || len(args) != 2 || args[0].(int) != 100 {
		t.Fatalf("got %q %v", sql, args)
	}
}

func TestMultipleCursorsPlaceholderOrdering(t *testing.T) {
	sql, args := Select("id").From("posts").Cursor("id", 50, "forward").Cursor("created_at", "2024-01-01", "forward").Build()
	if strings.Count(sql, "$1") != 1 || strings.Count(sql, "$2") != 1 || len(args) != 2 {
		t.Errorf("got %q %v", sql, args)
	}
}

func TestCursorAddsNoSecondOrderKeyForOrderedColumn(t *testing.T) {
	sql, args := Select("*").From("posts").Order("id", "ASC").Cursor("id", 7, "forward").Limit(5).Build()
	if strings.Count(sql, "id ASC") != 1 || !strings.Contains(sql, "id > $1") || len(args) != 2 {
		t.Fatalf("SQL = %q args = %v", sql, args)
	}
	other, _ := Select("*").From("posts").Order("seq", "ASC").Cursor("id", 7, "forward").Build()
	assertSQLContains(t, other, "ORDER BY seq ASC, id ASC")
}

func TestCursorReusesQualifiedKeywordOrder(t *testing.T) {
	db := postsDB(t)
	if _, err := db.Exec(`ALTER TABLE posts ADD COLUMN "order" TEXT; UPDATE posts SET "order" = id`); err != nil {
		t.Fatal(err)
	}
	for _, column := range []string{QuoteKeyword("posts.order"), "POSTS.order", `"posts"."order"`} {
		q, args := Select("id").From("posts").Order(column, "ASC").Cursor("posts.order", "b2", "backward").Limit(1).Build()
		if ids := queryIDs(t, db, q, args); !slices.Equal(ids, []string{"b1"}) {
			t.Errorf("got %v, want [b1] (%s)", ids, q)
		}
	}
	q, _ := Select("id").From("posts").Order(`"Posts"."order"`, "ASC").Cursor("posts.order", "b2", "backward").Build()
	assertSQLContains(t, q, `ORDER BY "Posts"."order" ASC, posts."order" DESC`)
}

func TestCursorReturnsAdjacentRowWithExistingOrder(t *testing.T) {
	db := postsDB(t)
	for _, tc := range []struct{ column, order, cursor, direction string }{
		{"id", "ASC", "b2", "backward"},
		{"id", "DESC", "a1", "forward"},
		{"ID", "ASC", "b2", "backward"},
	} {
		q, args := Select("id").From("posts").Order(tc.column, tc.order).Cursor("id", tc.cursor, tc.direction).Limit(1).Build()
		if ids := queryIDs(t, db, q, args); !slices.Equal(ids, []string{"b1"}) {
			t.Errorf("%s from %s = %v, want [b1] (%s)", tc.direction, tc.cursor, ids, q)
		}
	}
}

func TestEveryBuilderRendersColumnsAlike(t *testing.T) {
	cols := []string{"id", "Order", "t.user", "a b", "x;--y", "*"}
	const want = `id, "order", t."user", ab, xy, *`
	sel, _ := Select(cols...).From("t").Build()
	ins, _ := Insert("t").Columns(cols...).Values(1, 2, 3, 4, 5, 6).Returning(cols...).Build()
	upd, _ := Update("t").Set("n", 1).Returning(cols...).Build()
	updMatch, _ := Update("t").Matching(cols...)
	del, _ := Delete("t").Returning(cols...).Build()
	delMatch, _ := Delete("t").Matching(cols...)
	for _, c := range []struct{ site, sql, prefix, suffix string }{
		{"select", sel, "SELECT ", " FROM"},
		{"insert columns", ins, "(", ") VALUES"},
		{"insert returning", ins, " RETURNING ", ""},
		{"update returning", upd, " RETURNING ", ""},
		{"update matching", updMatch, "SELECT ", " FROM"},
		{"delete returning", del, " RETURNING ", ""},
		{"delete matching", delMatch, "SELECT ", " FROM"},
	} {
		if !strings.Contains(c.sql, c.prefix+want+c.suffix) {
			t.Errorf("%s: %q missing %q", c.site, c.sql, c.prefix+want+c.suffix)
		}
	}
}

func TestTransactionRollsBackOnPanic(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectBegin()
	mock.ExpectRollback()
	func() {
		defer func() {
			if recover() != "callback failed" {
				t.Error("callback panic was not preserved")
			}
		}()
		_ = Transaction(context.Background(), db, func(_ *sql.Tx) error { panic("callback failed") })
	}()
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestRenumberPreservesQuotedIdentifiers(t *testing.T) {
	if got, want := renumberPlaceholders(`"column$7" = $1 AND "escaped""$8" = $2`, 3), `"column$7" = $3 AND "escaped""$8" = $4`; got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestInsertDefaultValues(t *testing.T) {
	got, args := Insert("records").Returning("id").Build()
	if !strings.Contains(got, " DEFAULT VALUES RETURNING id") || len(args) != 0 {
		t.Fatalf("default insert = %s %v", got, args)
	}
}

func assertBuildPanics(t *testing.T, fn func(), want string) {
	t.Helper()
	defer func() {
		if got := recover(); got != want {
			t.Fatalf("Build panic = %#v, want %q", got, want)
		}
	}()
	fn()
}

func TestUpdateWithoutAssignmentsPanics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		builder *UpdateBuilder
		want    string
	}{
		{"bare", Update("records"), "query: UPDATE records has no Set assignments"},
		{"with clauses", Update("notes").Where("id = $1", 42).Returning("id"), "query: UPDATE notes has no Set assignments"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertBuildPanics(t, func() { tc.builder.Build() }, tc.want) })
	}
}

func TestInsertMismatchedCountsPanics(t *testing.T) {
	for _, tc := range []struct {
		name    string
		builder *InsertBuilder
		want    string
	}{
		{"columns only", Insert("users").Columns("a"), "query: INSERT users has mismatched Columns and Values counts (1 columns, 0 values)"},
		{"values only", Insert("users").Values(1), "query: INSERT users has mismatched Columns and Values counts (0 columns, 1 values)"},
		{"fewer values", Insert("users").Columns("a", "b").Values(1), "query: INSERT users has mismatched Columns and Values counts (2 columns, 1 values)"},
		{"more values", Insert("users").Columns("a").Values(1, 2).Returning("id"), "query: INSERT users has mismatched Columns and Values counts (1 columns, 2 values)"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertBuildPanics(t, func() { tc.builder.Build() }, tc.want) })
	}
}

func TestOffsetWithoutLimitRunsOnSQLite(t *testing.T) {
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY); INSERT INTO items (id) VALUES (1), (2), (3)`); err != nil {
		t.Fatal(err)
	}
	q, args := Select("id").From("items").Order("id", "ASC").Offset(1).Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"2", "3"}) {
		t.Fatalf("offset 1 = %v, want [2 3]", got)
	}
}

func TestOrderTermPinsPostgresNullPosition(t *testing.T) {
	for _, c := range []struct {
		column, dir string
		pin         bool
		want        string
	}{
		{"views", "ASC", false, "views ASC"},
		{"views", "DESC", false, "views DESC"},
		{"views", "", false, "views"},
		{"views", "ASC", true, "views ASC NULLS LAST"},
		{"views", "asc", true, "views ASC NULLS LAST"},
		{"views", "", true, "views NULLS LAST"},
		{"views", "DESC", true, "views DESC NULLS FIRST"},
		{"order", "DESC", true, `"order" DESC NULLS FIRST`},
		{`"views"`, "", true, `"views" NULLS LAST`},
		{"views", "DESC; DROP TABLE t", true, "views NULLS LAST"},
	} {
		if got := OrderTerm(c.column, c.dir, c.pin); got != c.want {
			t.Errorf("OrderTerm(%q, %q, %v) = %q, want %q", c.column, c.dir, c.pin, got, c.want)
		}
	}
	if sql, _ := Select("id").From("posts").OrderPinNulls("views", "DESC").Order("id", "ASC").Build(); sql != "SELECT id FROM posts ORDER BY views DESC NULLS FIRST, id ASC" {
		t.Errorf("Build = %q", sql)
	}
}

func TestScopeAfterOrWhereBindsToTheWholePredicate(t *testing.T) {
	db := postsDB(t)
	qb := Select("id").From("posts").Where("status = $1", "draft").OrWhere("status = $1", "pub")
	qb.Where("tenant_id = $1", "A")
	q, args := qb.Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("tenant-A scope = %v, want [a1] (%s)", got, q)
	}
	q, args = Select("id").From("posts").Where("status = $1", "draft").OrWhere("status = $1", "pub").Cursor("id", "b1", "forward").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b2"}) {
		t.Fatalf("cursor after OrWhere = %v, want [b2] (%s)", got, q)
	}
}

func TestWhereConnectorsFoldLeftToRight(t *testing.T) {
	build := func(conns ...string) string {
		qb := Select("*").From("t")
		for i, c := range conns {
			cond := fmt.Sprintf("c%d = $1", i)
			if c == "OR" {
				qb.OrWhere(cond, i)
			} else {
				qb.Where(cond, i)
			}
		}
		q, _ := qb.Build()
		return strings.TrimPrefix(q, "SELECT * FROM t WHERE ")
	}
	for _, tc := range []struct {
		conns []string
		want  string
	}{
		{[]string{"AND", "AND", "AND"}, "(c0 = $1) AND (c1 = $2) AND (c2 = $3)"},
		{[]string{"AND", "AND", "OR"}, "(c0 = $1) AND (c1 = $2) OR (c2 = $3)"},
		{[]string{"AND", "OR", "AND"}, "((c0 = $1) OR (c1 = $2)) AND (c2 = $3)"},
		{[]string{"AND", "OR", "OR", "AND", "AND"}, "((c0 = $1) OR (c1 = $2) OR (c2 = $3)) AND (c3 = $4) AND (c4 = $5)"},
		{[]string{"AND", "OR", "AND", "OR", "AND"}, "(((c0 = $1) OR (c1 = $2)) AND (c2 = $3) OR (c3 = $4)) AND (c4 = $5)"},
		{[]string{"OR", "AND"}, "(c0 = $1) AND (c1 = $2)"},
	} {
		if got := build(tc.conns...); got != tc.want {
			t.Errorf("%v = %s, want %s", tc.conns, got, tc.want)
		}
	}
}

func evalLeftFold(row, n int, conns []string) bool {
	acc := row&1 == 1
	for k := 1; k < n; k++ {
		bit := row>>k&1 == 1
		if conns[k-1] == "OR" {
			acc = acc || bit
		} else {
			acc = acc && bit
		}
	}
	return acc
}

func buildBitChain(n, mask int) (*QueryBuilder, []string) {
	qb := Select("id").From("bits").Where("b0 = $1", 1)
	conns := make([]string, 0, n-1)
	for k := 1; k < n; k++ {
		cond := fmt.Sprintf("b%d = $1", k)
		if mask>>(k-1)&1 == 1 {
			qb.OrWhere(cond, 1)
			conns = append(conns, "OR")
		} else {
			qb.Where(cond, 1)
			conns = append(conns, "AND")
		}
	}
	return qb, conns
}

func TestWhereChainsMatchALeftFoldOnSQLite(t *testing.T) {
	db := postsDB(t)
	if _, err := db.Exec(`CREATE TABLE bits (id TEXT, b0 INT, b1 INT, b2 INT, b3 INT, b4 INT)`); err != nil {
		t.Fatal(err)
	}
	const n = 5
	for row := range 1 << n {
		if _, err := db.Exec(`INSERT INTO bits VALUES (?, ?, ?, ?, ?, ?)`, fmt.Sprint(row), row&1, row>>1&1, row>>2&1, row>>3&1, row>>4&1); err != nil {
			t.Fatal(err)
		}
	}
	for mask := range 1 << (n - 1) {
		qb, conns := buildBitChain(n, mask)
		var want []string
		for row := range 1 << n {
			if evalLeftFold(row, n, conns) {
				want = append(want, fmt.Sprint(row))
			}
		}
		slices.Sort(want)
		q, args := qb.Build()
		if got := queryIDs(t, db, q, args); !slices.Equal(got, want) {
			t.Errorf("connectors %v sql=%s got=%v want=%v", conns, q, got, want)
		}
	}
}

func TestWhere_PlaceholdersAreRenumberedPositionally(t *testing.T) {
	q, args := Select("*").From("t").Where("a = $1 OR b = $1", "x", "y").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (a = $1 OR b = $2)", []any{"x", "y"})
}

func TestWhere_QuotedLiteralNotRenumbered(t *testing.T) {
	q, args := Select("*").From("t").Where("label = '$5 off' AND x = $1", "v").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (label = '$5 off' AND x = $1)", []any{"v"})
}

func TestWhere_EscapedQuoteInLiteral(t *testing.T) {
	q, args := Select("*").From("t").Where("m = 'it''s $9 here' AND y = $1", "v").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (m = 'it''s $9 here' AND y = $1)", []any{"v"})
}

func TestWhere_RenumberStartsFromBuilderOffset(t *testing.T) {
	q, args := Select("*").From("t").Where("a = $1", "x").Where("b = $1 OR c = $1", "y", "z").Build()
	assertExactSQLArgs(t, q, args, "SELECT * FROM t WHERE (a = $1) AND (b = $2 OR c = $3)", []any{"x", "y", "z"})
}

func TestRenumberLeavesLiteralsAlone(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"single-quoted literal", `note = '$5 off' AND id = $1`, `note = '$5 off' AND id = $1`},
		{"doubled quote inside a literal", `note = 'it''s $5 off' AND id = $1`, `note = 'it''s $5 off' AND id = $1`},
		{"E-string with an escaped quote", `note = E'it\'s $5 off' AND id = $1`, `note = E'it\'s $5 off' AND id = $1`},
		{"bare dollar-quoted body", `body = $$price $5$$ AND id = $1`, `body = $$price $5$$ AND id = $1`},
		{"tagged dollar-quoted body", `body = $tag$price $5$tag$ AND id = $1`, `body = $tag$price $5$tag$ AND id = $1`},
		{"real placeholders around a literal still renumber positionally", `a = $1 AND note = '$9' AND b = $1`, `a = $1 AND note = '$9' AND b = $2`},
		{"unterminated dollar quote runs to the end", `body = $$never closed $1`, `body = $$never closed $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renumberPlaceholders(tc.in, 1); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestRenumberSkipsComments(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"block comment", `active = TRUE /* keep $1 literal */ AND id = $1`, `active = TRUE /* keep $1 literal */ AND id = $1`},
		{"line comment", "active = TRUE -- keep $1 literal\n AND id = $1", "active = TRUE -- keep $1 literal\n AND id = $1"},
		{"nested block comment", `a = $1 /* outer /* inner $9 */ still comment */ AND b = $1`, `a = $1 /* outer /* inner $9 */ still comment */ AND b = $2`},
		{"unterminated line comment runs to the end", "id = $1 -- trailing $9", "id = $1 -- trailing $9"},
		{"arithmetic is untouched", `qty - $1 > total / $1`, `qty - $1 > total / $2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renumberPlaceholders(tc.in, 1); got != tc.want {
				t.Errorf("got %s, want %s", got, tc.want)
			}
		})
	}
}

func TestMatchingWithoutProjectionSelectsAll(t *testing.T) {
	for _, got := range []string{first(Update("records").Matching()), first(Delete("records").Matching())} {
		if got != "SELECT * FROM records" {
			t.Errorf("query = %q", got)
		}
	}
}

func TestCountAndDeleteResultsOwnArgs(t *testing.T) {
	for _, b := range []interface{ Build() (string, []any) }{Count("items").Where("id=$1", 1), Delete("items").Where("id=$1", 1)} {
		_, args := b.Build()
		args[0] = 9
		if _, again := b.Build(); !reflect.DeepEqual(again, []any{1}) {
			t.Fatalf("Build modified builder: %v", again)
		}
	}
}

func TestUpdateOwnsWhereArgs(t *testing.T) {
	a := []any{1}
	b := Update("items").Set("x", 2).Where("id=$1", a...)
	a[0] = 9
	if _, got := b.Build(); !reflect.DeepEqual(got, []any{2, 1}) {
		t.Fatal(got)
	}
}

func TestSafeQuoteQualifiedIdentifier(t *testing.T) {
	if q, err := SafeQuote("public.items"); err != nil || q != `"public"."items"` {
		t.Fatalf("%s %v", q, err)
	}
}

func TestDollarSignsInBareIdentifiers(t *testing.T) {
	if got, want := renumberPlaceholders("col$1 = $1 AND other$tag$ = $2", 3), "col$1 = $3 AND other$tag$ = $4"; got != want {
		t.Fatalf("%q want %q", got, want)
	}
}

func TestInsertOwnsSlices(t *testing.T) {
	cols, vals, ret := []string{"a"}, []any{1}, []string{"id"}
	b := Insert("t").Columns(cols...).Values(vals...).Returning(ret...)
	cols[0], vals[0], ret[0] = "b", 9, "secret"
	sql, args := b.Build()
	if !reflect.DeepEqual(args, []any{1}) || strings.Contains(sql, "b") || strings.Contains(sql, "secret") {
		t.Fatalf("caller mutation reached Build: %s %v", sql, args)
	}
	args[0] = 7
	if _, again := b.Build(); !reflect.DeepEqual(again, []any{1}) {
		t.Fatalf("mutating Build args changed builder: %v", again)
	}
}

func TestSelectAndReturningOwnColumns(t *testing.T) {
	cols, ret := []string{"name"}, []string{"id"}
	q := Select(cols...).From("t")
	u := Update("t").Set("x", 1).Returning(ret...)
	cols[0], ret[0] = "secret", "secret"
	if sql, _ := q.Build(); strings.Contains(sql, "secret") {
		t.Fatalf("Select kept caller slice: %s", sql)
	}
	if sql, _ := u.Build(); strings.Contains(sql, "secret") {
		t.Fatalf("Returning kept caller slice: %s", sql)
	}
}

func TestSweepQueryBuildArgsOutliveLaterWhere(t *testing.T) {
	qb := Select("id").From("t").Where("a = $1", 1).Limit(5)
	_, args := qb.Build()
	qb.Where("b = $1", 2)
	if len(args) != 2 || args[1] != 5 {
		t.Fatalf("later Where mutated returned args: %v", args)
	}
}

func TestSweepQueryObjectNameTrimsLongerColumn(t *testing.T) {
	col := "c" + strings.Repeat("y", 59)
	if got, want := ObjectName("t", col, "key"), "t_"+col[:57]+"_key"; got != want {
		t.Fatalf("ObjectName = %q, want %q", got, want)
	}
	a, b := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if got, want := ObjectName(a, b, "key"), a[:29]+"_"+b[:29]+"_key"; got != want {
		t.Fatalf("ObjectName = %q, want %q", got, want)
	}
	if got, want := ObjectName(a, b, "pkey"), a[:29]+"_"+b[:28]+"_pkey"; got != want {
		t.Fatalf("ObjectName = %q, want %q", got, want)
	}
}

func TestUpdateSetAfterWhereBindsInOrder(t *testing.T) {
	sql, args := Update("notes").Set("deleted_at", nil).Where("id = $1", "n1").Where("tenant_id = $1", "t1").Set("updated_at", "now").Build()
	assertExactSQLArgs(t, sql, args, "UPDATE notes SET deleted_at = $1, updated_at = $2 WHERE (id = $3) AND (tenant_id = $4)", []any{nil, "now", "n1", "t1"})
}

func TestSelect_WhereClausesAreParenthesised(t *testing.T) {
	qb := Select("id").From("posts").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Where("owner_id = $1", "u-1")
	sql, _ := qb.Build()
	assertSQLContains(t, sql, "(tenant_id = $1)", "(visibility = $2 OR author_id = $3)", "(owner_id = $4)")
}

func TestCount_WhereClausesAreParenthesised(t *testing.T) {
	sql, _ := Count("posts").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Build()
	assertSQLContains(t, sql, "(tenant_id = $1)", "(visibility = $2 OR author_id = $3)")
}

func TestUpdate_WhereClausesAreParenthesised(t *testing.T) {
	sql, _ := Update("posts").Set("title", "new").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Build()
	assertSQLContains(t, sql, "(tenant_id = $2)", "(visibility = $3 OR author_id = $4)")
}

func TestDelete_WhereClausesAreParenthesised(t *testing.T) {
	sql, _ := Delete("posts").Where("tenant_id = $1", "tenant-a").Where("visibility = $1 OR author_id = $2", "public", "u-1").Build()
	assertSQLContains(t, sql, "(tenant_id = $1)", "(visibility = $2 OR author_id = $3)")
}

func TestKeywordEndingInEDoesNotOpenAnEscapeString(t *testing.T) {
	db := postsDB(t)
	q, args := Select("id").From("posts").Where(`name LIKE $1 ESCAPE'\' AND tenant_id = $1`, `a\%b`, "B").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b2"}) {
		t.Fatalf("got %v, want [b2] (%s)", got, q)
	}
	for _, tc := range []struct{ in, want string }{
		{`n LIKE'x\' AND id = $1 AND k = $1`, `n LIKE'x\' AND id = $1 AND k = $2`},
		{`CASE WHEN a THEN 1 ELSE'\' END = $1 AND b = $1`, `CASE WHEN a THEN 1 ELSE'\' END = $1 AND b = $2`},
		{`E'it\'s $5' AND id = $1`, `E'it\'s $5' AND id = $1`},
		{`(e'it\'s $5') AND id = $1`, `(e'it\'s $5') AND id = $1`},
	} {
		if got := renumberPlaceholders(tc.in, 1); got != tc.want {
			t.Errorf("renumber %q = %s, want %s", tc.in, got, tc.want)
		}
	}
}

func TestTrailingLineCommentEndsBeforeTheCloseParen(t *testing.T) {
	db := postsDB(t)
	const comment = "status = $1 -- drafts only"
	q, args := Select("id").From("posts").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("select got %v (%q)", got, q)
	}
	q, args = Count("posts").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil || n != 1 {
		t.Fatalf("count = %d, %v (%q)", n, err, q)
	}
	for _, b := range []struct {
		name string
		sql  string
		args []any
	}{
		func() struct {
			name string
			sql  string
			args []any
		} {
			s, a := Update("posts").Set("name", "z").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
			return struct {
				name string
				sql  string
				args []any
			}{"update", s, a}
		}(),
		func() struct {
			name string
			sql  string
			args []any
		} {
			s, a := Delete("posts").Where(comment, "draft").Where("tenant_id = $1", "B").Build()
			return struct {
				name string
				sql  string
				args []any
			}{"delete", s, a}
		}(),
	} {
		res, err := db.Exec(b.sql, b.args...)
		if err != nil {
			t.Fatalf("%s: %v (%q)", b.name, err, b.sql)
		}
		if rows, _ := res.RowsAffected(); rows != 1 {
			t.Fatalf("%s touched %d rows, want 1", b.name, rows)
		}
	}
	if q, _ = Select("id").From("posts").Where("a = $1 -- c\n AND b = $1", 1, 2).Build(); q != "SELECT id FROM posts WHERE (a = $1 -- c\n AND b = $2)" {
		t.Errorf("closed comment = %q", q)
	}
}

func TestUnclosedNestedBlockCommentClosesAtFirstEnd(t *testing.T) {
	db := postsDB(t)
	q, args := Select("id").From("posts").Where("status = $1 /* see /api/* docs */ AND tenant_id = $1", "draft", "B").Build()
	if got := queryIDs(t, db, q, args); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("got %v, want [b1] (%s)", got, q)
	}
	for _, tc := range []struct{ in, want string }{
		{`a = $1 /* x /* $9 */ $9 */ AND b = $1`, `a = $1 /* x /* $9 */ $9 */ AND b = $2`},
		{`a = $1 /* never closed $1`, `a = $1 /* never closed $1`},
	} {
		if got := renumberPlaceholders(tc.in, 1); got != tc.want {
			t.Errorf("renumber %q = %s, want %s", tc.in, got, tc.want)
		}
	}
}
