package query

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func assertNoInterpolation(t *testing.T, label, sql string, forbidden ...string) {
	t.Helper()
	for _, f := range forbidden {
		if strings.Contains(sql, f) {
			t.Fatalf("SECURITY: [query] %s interpolated unsafe %q into SQL: %q", label, f, sql)
		}
	}
}

func TestSelectFrom_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "SELECT FROM", first(Select("*").From(p).Build()), p, "; DROP TABLE")
}

func TestSelectColumns_DoesNotInterpolateUnsafeColumnExpression(t *testing.T) {
	p := `name, (SELECT secret FROM api_keys LIMIT 1) AS leaked`
	assertNoInterpolation(t, "SELECT cols", first(Select(p).From("users").Build()), p, "SELECT secret FROM api_keys")
}

func TestSelectOrder_DoesNotInterpolateUnsafeOrderColumn(t *testing.T) {
	p := `name; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "ORDER col", first(Select("*").From("users").Order(p, "ASC").Build()), p, "; DROP TABLE")
}

func TestSelectOrder_DoesNotInterpolateUnsafeDirection(t *testing.T) {
	p := `ASC; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "ORDER dir", first(Select("*").From("users").Order("name", p).Build()), p, "; DROP TABLE")
}

func TestSelectCursor_DoesNotInterpolateUnsafeCursorField(t *testing.T) {
	p := `id) DESC; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "CURSOR", first(Select("*").From("users").Cursor(p, 42, "forward").Build()), p, "; DROP TABLE")
}

func TestCursorOrdersInComparisonDirection(t *testing.T) {
	for _, tc := range []struct {
		dir, want string
		val       int
	}{
		{"forward", "ORDER BY id ASC", 42},
		{"backward", "ORDER BY id DESC", 100},
		{"", "ORDER BY id ASC", 5},
	} {
		sql, _ := Select("*").From("users").Cursor("id", tc.val, tc.dir).Limit(10).Build()
		if !strings.Contains(sql, tc.want) {
			t.Fatalf("cursor %q: SQL = %q, want %s", tc.dir, sql, tc.want)
		}
	}
}

func TestSelectJoin_DoesNotInterpolateUnsafeJoinTable(t *testing.T) {
	p := `profiles; DROP TABLE users; --`
	assertNoInterpolation(t, "JOIN table", first(Select("*").From("users").Join(p, "profiles.user_id = users.id").Build()), p, "; DROP TABLE")
}

func TestSelectJoin_DoesNotInterpolateUnsafeJoinPredicate(t *testing.T) {
	p := `profiles.user_id = users.id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "JOIN ON", first(Select("*").From("users").Join("profiles", p).Build()), p, "; DROP TABLE")
}

func TestSelectLeftJoin_DoesNotInterpolateUnsafeJoinTable(t *testing.T) {
	p := `profiles; DROP TABLE users; --`
	assertNoInterpolation(t, "LEFT JOIN table", first(Select("*").From("users").LeftJoin(p, "profiles.user_id = users.id").Build()), p, "; DROP TABLE")
}

func TestSelectLeftJoin_DoesNotInterpolateUnsafeJoinPredicate(t *testing.T) {
	p := `profiles.user_id = users.id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "LEFT JOIN ON", first(Select("*").From("users").LeftJoin("profiles", p).Build()), p, "; DROP TABLE")
}

func TestInsertColumns_DoesNotInterpolateUnsafeColumnName(t *testing.T) {
	p := `name) VALUES ('attacker'); DELETE FROM users; --`
	assertNoInterpolation(t, "INSERT cols", first(Insert("users").Columns(p).Values("x").Build()), p, "DELETE FROM users")
}

func TestUpdateSet_DoesNotInterpolateUnsafeColumnName(t *testing.T) {
	p := `role = 'admin' --`
	assertNoInterpolation(t, "UPDATE SET", first(Update("users").Set(p, true).Where("id = $1", 1).Build()), p)
}

func TestCount_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "COUNT", first(Count(p).Build()), p, "; DROP TABLE")
}

func TestDelete_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "DELETE", first(Delete(p).Where("id = $1", 1).Build()), p, "; DROP TABLE")
}

func TestInsert_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "INSERT table", first(Insert(p).Columns("name").Values("alice").Build()), p, "; DROP TABLE")
}

func TestUpdate_DoesNotInterpolateUnsafeTableName(t *testing.T) {
	p := `users; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "UPDATE table", first(Update(p).Set("name", "alice").Build()), p, "; DROP TABLE")
}

func TestInsertReturning_DoesNotInterpolateUnsafeReturningColumn(t *testing.T) {
	p := `id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "INSERT RETURNING", first(Insert("users").Columns("name").Values("alice").Returning(p).Build()), p, "; DROP TABLE")
}

func TestUpdateReturning_DoesNotInterpolateUnsafeReturningColumn(t *testing.T) {
	p := `id; DROP TABLE audit_logs; --`
	assertNoInterpolation(t, "UPDATE RETURNING", first(Update("users").Set("name", "alice").Returning(p).Build()), p, "; DROP TABLE")
}

func checkNoCommentMarkers(t *testing.T, name, payload, sql string) {
	t.Helper()
	for _, marker := range []string{"--", "/*", "*/"} {
		if strings.Contains(sql, marker) {
			t.Errorf("%s(%q) synthesized SQL comment marker %q in %q", name, payload, marker, sql)
		}
	}
}

func TestColumnScrubNoCommentSmuggle(t *testing.T) {
	payloads := []string{"name - - drop", "name -;- drop", "name -(- drop", "name / * x", "name * / x", "name -/*- drop"}
	surfaces := []struct {
		name  string
		build func(string) string
	}{
		{"select", func(c string) string { return first(Select(c, "id").From("users").Build()) }},
		{"insert_col", func(c string) string { return first(Insert("users").Columns(c).Values("x").Build()) }},
		{"insert_ret", func(c string) string { return first(Insert("users").Columns("id").Values(1).Returning(c).Build()) }},
		{"update_set", func(c string) string { return first(Update("users").Set(c, "x").Where("id = $1", 1).Build()) }},
		{"update_ret", func(c string) string { return first(Update("users").Set("id", 1).Returning(c).Build()) }},
		{"update_match", func(c string) string { return first(Update("users").Where("id = $1", 1).Matching(c)) }},
		{"delete_ret", func(c string) string { return first(Delete("users").Where("id = $1", 1).Returning(c).Build()) }},
		{"delete_match", func(c string) string { return first(Delete("users").Where("id = $1", 1).Matching(c)) }},
	}
	for _, surf := range surfaces {
		for _, p := range payloads {
			checkNoCommentMarkers(t, surf.name, p, surf.build(p))
		}
	}
}

func TestOrderAndCursorBlockSQLInjection(t *testing.T) {
	db := postsDB(t)
	if _, err := db.Exec(`ALTER TABLE posts ADD COLUMN secret TEXT DEFAULT 'z'`); err != nil {
		t.Fatal(err)
	}
	if q, _ := Select("id").From("posts").Order("posts.id", "ASC").Build(); len(queryIDs(t, db, q, nil)) == 0 {
		t.Fatalf("happy path dotted order failed: %s", q)
	}
	caseExpr := "CASE WHEN secret LIKE 'z%' THEN 1 ELSE 2 END"
	for _, tc := range []struct{ name, sql string }{
		{"order_case", first(Select("id").From("posts").Order(caseExpr, "ASC").Build())},
		{"order_pin_case", first(Select("id").From("posts").OrderPinNulls(caseExpr, "ASC").Build())},
		{"order_comma_quote", first(Select("id").From("posts").Order(`"id", secret`, "ASC").Build())},
		{"order_dotted_comma", first(Select("id").From("posts").Order("posts.id, posts.secret", "ASC").Build())},
		{"order_positional", first(Select("id").From("posts").Order("1", "ASC").Build())},
	} {
		if rows, err := db.Query(tc.sql); err == nil {
			rows.Close()
			t.Errorf("%s executed injected ORDER BY: %s", tc.name, tc.sql)
		}
	}
	if curSQL, curArgs := Select("id").From("posts").Cursor("1=1 OR id", "zzz", "forward").Build(); func() bool {
		rows, err := db.Query(curSQL, curArgs...)
		if err == nil {
			rows.Close()
			return true
		}
		return false
	}() {
		t.Errorf("Cursor executed injected expression: %s", curSQL)
	}
}

func TestOrderIdentQuotingAndKeywords(t *testing.T) {
	if sql, _ := Select("id").From("posts").Order("TRUE ", "ASC").Cursor("TRUE ", false, "forward").Build(); sql != `SELECT id FROM posts WHERE ("true" > $1) ORDER BY "true" ASC` {
		t.Errorf("TRUE cursor = %q", sql)
	}
	if sql, _ := Select("id").From("posts").Order("order ", "ASC").Build(); sql != `SELECT id FROM posts ORDER BY "order" ASC` {
		t.Errorf("trailing-space keyword = %q", sql)
	}
	if sql, _ := Select("id").From("posts").Order(`"posts".order`, "ASC").Build(); sql != `SELECT id FROM posts ORDER BY "posts"."order" ASC` {
		t.Errorf("mixed dotted keyword = %q", sql)
	}
	if got := OrderTerm(`"my.schema".group`, "DESC", false); got != `"my.schema"."group" DESC` {
		t.Errorf("dotted-in-quote = %q", got)
	}
	for _, ident := range []string{`"first name"`, `"a.b"`, `"weird""name"`, `"user-id"`, `"café"`} {
		if got := OrderTerm(ident, "ASC", false); got != ident+" ASC" {
			t.Errorf("OrderTerm(%s) = %q", ident, got)
		}
		if curSQL, _ := Select("id").From("posts").Cursor(ident, "v", "forward").Build(); curSQL != "SELECT id FROM posts WHERE ("+ident+" > $1) ORDER BY "+ident+" ASC" {
			t.Errorf("Cursor(%s) = %q", ident, curSQL)
		}
	}
}

func TestColumnScrubKeepsQuotedMarkers(t *testing.T) {
	if sql, _ := Select(`"a--b"`, `"c/*d"`, `"e*/f"`).From("users").Build(); sql != `SELECT "a--b", "c/*d", "e*/f" FROM users` {
		t.Errorf("quoted markers = %q", sql)
	}
	if sql, _ := Select(`"a--b" - - drop`, `"unclosed - - drop`).From("users").Build(); sql != `SELECT "a--b"drop, "uncloseddrop FROM users` {
		t.Errorf("unquoted markers = %q", sql)
	}
}

func TestSafeIdent_Valid(t *testing.T) {
	for _, in := range []string{"users", "auth_users", "_private", "schema1.table2", "a", "A1"} {
		if got, err := SafeIdent(in); err != nil || got != in {
			t.Errorf("SafeIdent(%q) = %q, %v", in, got, err)
		}
	}
}

func TestSafeIdent_Invalid(t *testing.T) {
	for _, in := range []string{
		"", "users; DROP TABLE users", "users;--", "1table", "user name", "user'name",
		`user"name`, "user`name", "user\tname", "user\nname", "DROP TABLE users",
		"users WHERE 1=1", ".dotstart", "users.", "schema..table", "schema.1bad",
	} {
		if _, err := SafeIdent(in); err == nil {
			t.Errorf("SafeIdent(%q) accepted", in)
		}
	}
}

func TestIsSafeSingleIdent(t *testing.T) {
	for _, valid := range []string{"users", "auth_users", "_private", "a", "A1"} {
		if !IsSafeSingleIdent(valid) {
			t.Errorf("IsSafeSingleIdent(%q) = false", valid)
		}
	}
	for _, bad := range []string{"", "schema.table", "1bad", "a-b", "a b", "users;drop"} {
		if IsSafeSingleIdent(bad) {
			t.Errorf("IsSafeSingleIdent(%q) = true", bad)
		}
	}
}

func TestQuoteIdent(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"users", `"users"`}, {`weird"name`, `"weird""name"`}, {"_private", `"_private"`},
	} {
		if got := QuoteIdent(tt.input); got != tt.want {
			t.Errorf("QuoteIdent(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestQuoteFolded(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"users", `"users"`}, {"Widgets", `"widgets"`}, {"app.UserEvents", `"app"."userevents"`}, {"order", `"order"`},
	} {
		if got := QuoteFolded(tt.input); got != tt.want {
			t.Errorf("QuoteFolded(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestQuoteIndexName(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"users_idx", `"users_idx"`}, {"Widgets_idx", `"widgets_idx"`}, {"app.UserEvents_idx", `"userevents_idx"`},
	} {
		if got := QuoteIndexName(tt.input); got != tt.want {
			t.Errorf("QuoteIndexName(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestSafeQuote(t *testing.T) {
	if got, err := SafeQuote("users"); err != nil || got != `"users"` {
		t.Fatalf("SafeQuote(users) = %q, %v", got, err)
	}
	if _, err := SafeQuote("users; DROP TABLE users"); err == nil {
		t.Error("SafeQuote(injection): expected error")
	}
}

func TestMustIdent(t *testing.T) {
	if got := MustIdent("users"); got != "users" {
		t.Errorf("MustIdent = %q", got)
	}
	defer func() {
		if recover() == nil {
			t.Error("MustIdent(injection): expected panic")
		}
	}()
	MustIdent("users; DROP TABLE users")
}

func FuzzFragmentFastPathMatchesScrub(f *testing.F) {
	for _, s := range []string{
		"", "posts", "posts.title", "a-b", "a/b", "a*b", "a - - b",
		"users; DROP TABLE x", "a--b", "a/*b", "a*/b", "f(x)", "a\x00b",
		"-\x00-", "a\x7fb", "x;", "-", "/", "*",
	} {
		f.Add(s)
	}
	for _, seq := range dangerousSeqs {
		f.Add("a" + seq + "b")
	}
	f.Fuzz(func(t *testing.T, s string) {
		if clean, unchanged := fragmentIsClean(s), scrubFragment(s) == s; clean != unchanged {
			t.Fatalf("fragmentIsClean(%q) = %v, unchanged = %v", s, clean, unchanged)
		}
	})
}

func TestSanitizeCleanIdentNoAlloc(t *testing.T) {
	if allocs := testing.AllocsPerRun(100, func() { _ = sanitizeFragment("posts.title"); _ = sanitizeColumn("posts.title") }); allocs != 0 {
		t.Fatalf("clean identifier allocated %v times", allocs)
	}
}

func TestSafeColumns(t *testing.T) {
	got, err := SafeColumns([]string{"id", "posts.title", "created_at"}, "column")
	if err != nil || !slices.Equal(got, []string{"id", "posts.title", "created_at"}) {
		t.Fatalf("SafeColumns valid = %v, %v", got, err)
	}
	if _, err = SafeColumns([]string{"id", "bad; DROP TABLE users"}, "select column"); err == nil || !strings.Contains(err.Error(), `invalid select column "bad; DROP TABLE users"`) {
		t.Fatalf("SafeColumns invalid = %v", err)
	}
}

func TestRefuseCaseKeptTables_FastPaths(t *testing.T) {
	if err := RefuseCaseKeptTables(context.Background(), nil, "users", "posts"); err != nil {
		t.Fatalf("lowercase tables: %v", err)
	}
	if err := RefuseCaseKeptTables(context.Background(), nil, "users; DROP TABLE users"); err == nil {
		t.Fatal("invalid table: expected error")
	}
}

func TestIdentFoldingIsASCIIOnly(t *testing.T) {
	if got, want := QuoteFolded("KEY.İD"), "\"Key\".\"İd\""; got != want {
		t.Errorf("QuoteFolded = %q, want %q", got, want)
	}
	long := strings.Repeat("x", MaxIdentBytes)
	if FitIdent(long+"K") == FitIdent(long+"k") || FitIdent(long+"K") != FitIdent(long+"k") {
		t.Error("FitIdent ASCII folding mismatch")
	}
}

func TestFitIdentKeepsShortNames(t *testing.T) {
	for _, n := range []string{"idx_widgets_title", strings.Repeat("a", MaxIdentBytes)} {
		if got := FitIdent(n); got != n {
			t.Errorf("FitIdent(%q) = %q", n, got)
		}
	}
}

func TestFitIdentHashesLongNames(t *testing.T) {
	base := "idx_inventory_bins_warehouse_identifier_code_bin_location_identifier_"
	a, b := FitIdent(base+"a"), FitIdent(base+"b")
	if a == b {
		t.Fatalf("collision: %q", a)
	}
	for _, n := range []string{a, b} {
		if len(n) > MaxIdentBytes || !strings.HasPrefix(n, base[:MaxIdentBytes-9]+"_") {
			t.Errorf("bad FitIdent %q (%d)", n, len(n))
		}
	}
	if got := FitIdent(strings.ToUpper(base) + "A"); !strings.EqualFold(got, a) {
		t.Errorf("case variant = %q, want %q folded", got, a)
	}
}

func TestQuoteIndexNameFitsBarePart(t *testing.T) {
	long := strings.Repeat("t", 60)
	a, b := QuoteIndexName(long+"_status_idx"), QuoteIndexName(long+"_claim_idx")
	if a == b || len(a) > MaxIdentBytes+2 || len(b) > MaxIdentBytes+2 {
		t.Fatalf("bad quoted index names: %s, %s", a, b)
	}
	short := strings.Repeat("s", 40) + "." + strings.Repeat("t", 40) + "_idx"
	if got, want := QuoteIndexName(short), `"`+strings.Repeat("t", 40)+`_idx"`; got != want {
		t.Errorf("QuoteIndexName = %s, want %s", got, want)
	}
}

func TestObjectNameTrimsLongerPart(t *testing.T) {
	table := "t" + strings.Repeat("x", 57)
	for _, tc := range []struct{ col, want string }{
		{"email", table[:53] + "_email_key"}, {"email_alt", table[:49] + "_email_alt_key"},
	} {
		if got := ObjectName(table, tc.col, "key"); got != tc.want {
			t.Errorf("ObjectName = %q, want %q", got, tc.want)
		}
	}
	if got := ObjectName("widgets", "sku", "key"); got != "widgets_sku_key" {
		t.Errorf("short name = %q", got)
	}
}

func TestFitObjectNameKeepsLongNames(t *testing.T) {
	a, b := strings.Repeat("x", 60)+"a", strings.Repeat("x", 60)+"b"
	if ObjectName("t", a, "key") != ObjectName("t", b, "key") {
		t.Fatal("expected ObjectName collision")
	}
	na, nb := FitObjectName("t", a, "key"), FitObjectName("t", b, "key")
	if na == nb || len(na) > MaxIdentBytes || len(nb) > MaxIdentBytes || !strings.HasSuffix(na, "_key") || !strings.HasPrefix(na, "t_xxx") {
		t.Errorf("FitObjectName = %q, %q", na, nb)
	}
	if FitObjectName("widgets", "sku", "key") != "widgets_sku_key" {
		t.Error("short name changed")
	}
}

func TestFitObjectNameHashesParts(t *testing.T) {
	x := strings.Repeat("x", 60)
	if a, b := FitObjectName("t_a", x+"b", "key"), FitObjectName("t", "a_"+x+"b", "key"); a == b {
		t.Errorf("collision: %q", a)
	}
}

func TestQuoteKeyword(t *testing.T) {
	for in, want := range map[string]string{
		"title": "title", "order": `"order"`, "ORDER": `"order"`, "Group": `"group"`,
		"user": `"user"`, "posts.order": `posts."order"`, "order.posts": `"order".posts`,
		"main.user.desc": `main."user"."desc"`, "order_id": "order_id", "key": "key",
		"status": "status", `"order"`: `"order"`, "*": "*",
	} {
		if got := QuoteKeyword(in); got != want {
			t.Errorf("QuoteKeyword(%q) = %s, want %s", in, got, want)
		}
	}
	if got := QuoteKeyword(QuoteKeyword("posts.limit")); got != `posts."limit"` {
		t.Errorf("not idempotent: %s", got)
	}
}

func TestQuoteKeywords(t *testing.T) {
	in := []string{"title", "order", "posts.Group", "id"}
	got := QuoteKeywords(in)
	if !slices.Equal(got, []string{"title", `"order"`, `posts."group"`, "id"}) || in[1] != "order" {
		t.Fatalf("QuoteKeywords = %v (in=%v)", got, in)
	}
}

func TestBuildersQuoteKeywordNames(t *testing.T) {
	for _, c := range []struct{ name, sql, want string }{
		{"insert", first(Insert("order").Columns("order", "group", "title").Values(1, "g", "t").Returning("id", "user").Build()), `INSERT INTO "order" ("order", "group", title) VALUES ($1, $2, $3) RETURNING id, "user"`},
		{"select", first(Select("id", "desc", "posts.limit").From("group").Order("order", "DESC").Order("title", "").Limit(5).Build()), `SELECT id, "desc", posts."limit" FROM "group" ORDER BY "order" DESC, title LIMIT $1`},
		{"join", first(Select("*").From("posts").Join("user", QuoteKeyword("user.id")+" = posts.author_id").Build()), `SELECT * FROM posts JOIN "user" ON "user".id = posts.author_id`},
		{"cursor", first(Select("*").From("posts").Cursor("end", 3, "forward").Build()), `SELECT * FROM posts WHERE ("end" > $1) ORDER BY "end" ASC`},
		{"cursor after order", first(Select("*").From("posts").Order("end", "ASC").Cursor("end", 3, "forward").Build()), `SELECT * FROM posts WHERE ("end" > $1) ORDER BY "end" ASC`},
		{"update", first(Update("order").Set("group", "g").Set("title", "t").Where("id = $1", 1).Returning("limit").Build()), `UPDATE "order" SET "group" = $1, title = $2 WHERE (id = $3) RETURNING "limit"`},
		{"update matching", first(Update("order").Where("id = $1", 1).Matching("user", "id")), `SELECT "user", id FROM "order" WHERE (id = $1)`},
		{"delete", first(Delete("table").Where("id = $1", 1).Returning("default").Build()), `DELETE FROM "table" WHERE (id = $1) RETURNING "default"`},
		{"count", first(Count("select").Build()), `SELECT COUNT(*) FROM "select"`},
	} {
		if c.sql != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, c.sql, c.want)
		}
	}
}

func TestBuildersLeaveOtherNamesBare(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{first(Insert("posts").Columns("title", "author_id", "Status").Values(1, 2, 3).Returning("id", "created_at").Build()), `INSERT INTO posts (title, author_id, Status) VALUES ($1, $2, $3) RETURNING id, created_at`},
		{first(Select("id", "title", "posts.author_id").From("app.posts").LeftJoin("authors", "authors.id = posts.author_id").Where("title = $1", "x").OrWhere("status IN ($1, $2)", "a", "b").Order("created_at", "DESC").Limit(10).Offset(20).Build()), `SELECT id, title, posts.author_id FROM app.posts LEFT JOIN authors ON authors.id = posts.author_id WHERE (title = $1) OR (status IN ($2, $3)) ORDER BY created_at DESC LIMIT $4 OFFSET $5`},
		{first(Select("*").From("posts").Cursor("id", "p1", "backward").Build()), `SELECT * FROM posts WHERE (id < $1) ORDER BY id DESC`},
		{first(Update("posts").Set("title", "t").Set("updated_at", 1).Where("id = $1", 2).Returning("id").Build()), `UPDATE posts SET title = $1, updated_at = $2 WHERE (id = $3) RETURNING id`},
		{first(Delete("posts").Where("id = $1", 1).Build()), `DELETE FROM posts WHERE (id = $1)`},
		{first(Count("posts").Where("deleted_at IS NULL").Build()), `SELECT COUNT(*) FROM posts WHERE (deleted_at IS NULL)`},
	} {
		if c.sql != c.want {
			t.Errorf("\n got %s\nwant %s", c.sql, c.want)
		}
	}
}
