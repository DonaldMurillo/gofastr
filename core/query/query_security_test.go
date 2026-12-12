package query

import (
	"strings"
	"testing"
)

func TestSelectFrom_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	payload := `users; DROP TABLE audit_logs; --`
	sql, _ := Select("*").From(payload).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] SELECT builder interpolated unsafe table name into SQL: %q", sql)
	}
}

func TestSelectColumns_DoesNotInterpolateUnsafeColumnExpression(t *testing.T) {
	payload := `name, (SELECT secret FROM api_keys LIMIT 1) AS leaked`
	sql, _ := Select(payload).From("users").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "SELECT secret FROM api_keys") {
		t.Fatalf("SECURITY: [query] SELECT builder interpolated unsafe column expression into SQL: %q", sql)
	}
}

func TestSelectOrder_DoesNotInterpolateUnsafeOrderColumn(t *testing.T) {
	payload := `name; DROP TABLE audit_logs; --`
	sql, _ := Select("*").From("users").Order(payload, "ASC").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] ORDER BY builder interpolated unsafe column into SQL: %q", sql)
	}
}

func TestSelectOrder_DoesNotInterpolateUnsafeDirection(t *testing.T) {
	payload := `ASC; DROP TABLE audit_logs; --`
	sql, _ := Select("*").From("users").Order("name", payload).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] ORDER BY builder interpolated unsafe direction into SQL: %q", sql)
	}
}

func TestSelectCursor_DoesNotInterpolateUnsafeCursorField(t *testing.T) {
	payload := `id) DESC; DROP TABLE audit_logs; --`
	sql, _ := Select("*").From("users").Cursor(payload, 42, "forward").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] cursor builder interpolated unsafe field into SQL: %q", sql)
	}
}

// Keyset pagination must order rows in the direction of the comparison so
// the returned page is the page adjacent to the cursor. A backward cursor
// (WHERE id < $1) that sorts ASC returns the LOWEST ids instead of the
// page immediately before the cursor, silently skipping records.
func TestCursorOrdersInComparisonDirection(t *testing.T) {
	fwd, _ := Select("*").From("users").Cursor("id", 42, "forward").Limit(10).Build()
	if !strings.Contains(fwd, "ORDER BY id ASC") {
		t.Fatalf("forward cursor: SQL = %q, want ORDER BY id ASC", fwd)
	}

	back, _ := Select("*").From("users").Cursor("id", 100, "backward").Limit(10).Build()
	if !strings.Contains(back, "ORDER BY id DESC") {
		t.Fatalf("backward cursor: SQL = %q, want ORDER BY id DESC (page adjacent to cursor, not lowest ids)", back)
	}

	// Default/unknown direction is treated as forward and must stay ASC.
	def, _ := Select("*").From("users").Cursor("id", 5, "").Limit(10).Build()
	if !strings.Contains(def, "ORDER BY id ASC") {
		t.Fatalf("default cursor: SQL = %q, want ORDER BY id ASC", def)
	}
}

func TestSelectJoin_DoesNotInterpolateUnsafeJoinTable(t *testing.T) {
	payload := `profiles; DROP TABLE users; --`
	sql, _ := Select("*").From("users").Join(payload, "profiles.user_id = users.id").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] JOIN builder interpolated unsafe table into SQL: %q", sql)
	}
}

func TestSelectJoin_DoesNotInterpolateUnsafeJoinPredicate(t *testing.T) {
	payload := `profiles.user_id = users.id; DROP TABLE audit_logs; --`
	sql, _ := Select("*").From("users").Join("profiles", payload).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] JOIN builder interpolated unsafe ON predicate into SQL: %q", sql)
	}
}

func TestSelectLeftJoin_DoesNotInterpolateUnsafeJoinTable(t *testing.T) {
	payload := `profiles; DROP TABLE users; --`
	sql, _ := Select("*").From("users").LeftJoin(payload, "profiles.user_id = users.id").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] LEFT JOIN builder interpolated unsafe table into SQL: %q", sql)
	}
}

func TestSelectLeftJoin_DoesNotInterpolateUnsafeJoinPredicate(t *testing.T) {
	payload := `profiles.user_id = users.id; DROP TABLE audit_logs; --`
	sql, _ := Select("*").From("users").LeftJoin("profiles", payload).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] LEFT JOIN builder interpolated unsafe ON predicate into SQL: %q", sql)
	}
}

func TestInsertColumns_DoesNotInterpolateUnsafeColumnName(t *testing.T) {
	payload := `name) VALUES ('attacker'); DELETE FROM users; --`
	sql, _ := Insert("users").Columns(payload).Values("x").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "DELETE FROM users") {
		t.Fatalf("SECURITY: [query] INSERT builder interpolated unsafe column into SQL: %q", sql)
	}
}

func TestUpdateSet_DoesNotInterpolateUnsafeColumnName(t *testing.T) {
	payload := `role = 'admin' --`
	sql, _ := Update("users").Set(payload, true).Where("id = $1", 1).Build()

	if strings.Contains(sql, payload) {
		t.Fatalf("SECURITY: [query] UPDATE builder interpolated unsafe column into SQL: %q", sql)
	}
}

func TestCount_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	payload := `users; DROP TABLE audit_logs; --`
	sql, _ := Count(payload).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] COUNT builder interpolated unsafe table name into SQL: %q", sql)
	}
}

func TestDelete_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	payload := `users; DROP TABLE audit_logs; --`
	sql, _ := Delete(payload).Where("id = $1", 1).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] DELETE builder interpolated unsafe table name into SQL: %q", sql)
	}
}

func TestInsert_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	payload := `users; DROP TABLE audit_logs; --`
	sql, _ := Insert(payload).Columns("name").Values("alice").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] INSERT builder interpolated unsafe table name into SQL: %q", sql)
	}
}

func TestUpdate_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	payload := `users; DROP TABLE audit_logs; --`
	sql, _ := Update(payload).Set("name", "alice").Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] UPDATE builder interpolated unsafe table name into SQL: %q", sql)
	}
}

func TestInsertReturning_DoesNotInterpolateUnsafeReturningColumn(t *testing.T) {
	payload := `id; DROP TABLE audit_logs; --`
	sql, _ := Insert("users").Columns("name").Values("alice").Returning(payload).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] INSERT RETURNING interpolated unsafe column into SQL: %q", sql)
	}
}

func TestUpdateReturning_DoesNotInterpolateUnsafeReturningColumn(t *testing.T) {
	payload := `id; DROP TABLE audit_logs; --`
	sql, _ := Update("users").Set("name", "alice").Returning(payload).Build()

	if strings.Contains(sql, payload) || strings.Contains(sql, "; DROP TABLE") {
		t.Fatalf("SECURITY: [query] UPDATE RETURNING interpolated unsafe column into SQL: %q", sql)
	}
}

// Column, SET and RETURNING slots must not synthesize SQL comment markers
// when space stripping removes spaces or replaced delimiters between comment chars.
func TestColumnScrubNoCommentSmuggle(t *testing.T) {
	payloads := []string{
		"name - - drop",
		"name -;- drop",
		"name -(- drop",
		"name / * x",
		"name * / x",
		"name -/*- drop",
	}
	surfaces := []struct {
		name  string
		build func(col string) string
	}{
		{"select", func(c string) string { s, _ := Select(c, "id").From("users").Build(); return s }},
		{"insert_col", func(c string) string { s, _ := Insert("users").Columns(c).Values("x").Build(); return s }},
		{"insert_ret", func(c string) string { s, _ := Insert("users").Columns("id").Values(1).Returning(c).Build(); return s }},
		{"update_set", func(c string) string { s, _ := Update("users").Set(c, "x").Where("id = $1", 1).Build(); return s }},
		{"update_ret", func(c string) string { s, _ := Update("users").Set("id", 1).Returning(c).Build(); return s }},
		{"update_match", func(c string) string { s, _ := Update("users").Where("id = $1", 1).Matching(c); return s }},
		{"delete_ret", func(c string) string { s, _ := Delete("users").Where("id = $1", 1).Returning(c).Build(); return s }},
		{"delete_match", func(c string) string { s, _ := Delete("users").Where("id = $1", 1).Matching(c); return s }},
	}
	for _, surf := range surfaces {
		for _, p := range payloads {
			sql := surf.build(p)
			for _, marker := range []string{"--", "/*", "*/"} {
				if strings.Contains(sql, marker) {
					t.Errorf("%s(%q) synthesized SQL comment marker %q in %q", surf.name, p, marker, sql)
				}
			}
		}
	}
}

// Order, OrderPinNulls, OrderTerm and Cursor must not execute raw SQL
// expressions, comma-separated second columns, positional terms or WHERE bypasses.
func TestOrderAndCursorBlockSQLInjection(t *testing.T) {
	db := postsDB(t)
	if _, err := db.Exec(`ALTER TABLE posts ADD COLUMN secret TEXT DEFAULT 'z'`); err != nil {
		t.Fatal(err)
	}

	q, _ := Select("id").From("posts").Order("posts.id", "ASC").Build()
	if got := queryIDs(t, db, q, nil); len(got) == 0 {
		t.Fatalf("happy path dotted order failed: %s", q)
	}

	caseExpr := "CASE WHEN secret LIKE 'z%' THEN 1 ELSE 2 END"
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"order_case", first(Select("id").From("posts").Order(caseExpr, "ASC").Build())},
		{"order_pin_case", first(Select("id").From("posts").OrderPinNulls(caseExpr, "ASC").Build())},
		{"order_comma_quote", first(Select("id").From("posts").Order(`"id", secret`, "ASC").Build())},
		{"order_dotted_comma", first(Select("id").From("posts").Order("posts.id, posts.secret", "ASC").Build())},
		{"order_positional", first(Select("id").From("posts").Order("1", "ASC").Build())},
	} {
		rows, err := db.Query(tc.sql)
		if err == nil {
			rows.Close()
			t.Errorf("%s executed injected ORDER BY on SQLite: %s", tc.name, tc.sql)
		}
	}

	curSQL, curArgs := Select("id").From("posts").Cursor("1=1 OR id", "zzz", "forward").Build()
	rows, err := db.Query(curSQL, curArgs...)
	if err == nil {
		rows.Close()
		t.Errorf("Cursor accepted injected expression and executed on SQLite: %s", curSQL)
	}
}

// OrderTerm, Order and Cursor must keyword-quote scrubbed keywords and
// mixed-quoted dotted keywords, while keeping valid quoted SQL identifiers verbatim.
func TestOrderIdentQuotingAndKeywords(t *testing.T) {
	sql, _ := Select("id").From("posts").Order("TRUE ", "ASC").Cursor("TRUE ", false, "forward").Build()
	if want := `SELECT id FROM posts WHERE ("true" > $1) ORDER BY "true" ASC`; sql != want {
		t.Errorf("TRUE cursor: got %q, want %q", sql, want)
	}
	sql, _ = Select("id").From("posts").Order("order ", "ASC").Build()
	if want := `SELECT id FROM posts ORDER BY "order" ASC`; sql != want {
		t.Errorf("trailing-space keyword: got %q, want %q", sql, want)
	}
	sql, _ = Select("id").From("posts").Order(`"posts".order`, "ASC").Build()
	if want := `SELECT id FROM posts ORDER BY "posts"."order" ASC`; sql != want {
		t.Errorf("mixed dotted keyword: got %q, want %q", sql, want)
	}
	if got, want := OrderTerm(`"my.schema".group`, "DESC", false), `"my.schema"."group" DESC`; got != want {
		t.Errorf("dotted-in-quote + keyword: got %q, want %q", got, want)
	}
	for _, ident := range []string{`"first name"`, `"a.b"`, `"weird""name"`, `"user-id"`, `"café"`} {
		if got, want := OrderTerm(ident, "ASC", false), ident+" ASC"; got != want {
			t.Errorf("OrderTerm(%s): got %q, want %q", ident, got, want)
		}
		curSQL, _ := Select("id").From("posts").Cursor(ident, "v", "forward").Build()
		wantCur := "SELECT id FROM posts WHERE (" + ident + " > $1) ORDER BY " + ident + " ASC"
		if curSQL != wantCur {
			t.Errorf("Cursor(%s): got %q, want %q", ident, curSQL, wantCur)
		}
	}
}

// Comment-marker stripping in column slots must preserve markers inside closed
// double-quoted identifiers while still stripping unquoted markers beside them.
func TestColumnScrubKeepsQuotedMarkers(t *testing.T) {
	sql, _ := Select(`"a--b"`, `"c/*d"`, `"e*/f"`).From("users").Build()
	if want := `SELECT "a--b", "c/*d", "e*/f" FROM users`; sql != want {
		t.Errorf("quoted comment markers: got %q, want %q", sql, want)
	}
	sql, _ = Select(`"a--b" - - drop`, `"unclosed - - drop`).From("users").Build()
	if want := `SELECT "a--b"drop, "uncloseddrop FROM users`; sql != want {
		t.Errorf("unquoted markers beside/unclosed quote: got %q, want %q", sql, want)
	}
}
