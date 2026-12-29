package dsl

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/filter"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

type dslRegistry struct{ ents map[string]*entity.Entity }

func (r dslRegistry) All() map[string]*entity.Entity { return r.ents }
func (r dslRegistry) AllSorted() []*entity.Entity {
	out := make([]*entity.Entity, 0, len(r.ents))
	for _, e := range r.ents {
		out = append(out, e)
	}
	return out
}
func (r dslRegistry) Get(name string) (*entity.Entity, error) {
	if e, ok := r.ents[name]; ok {
		return e, nil
	}
	return nil, errors.New("no such entity")
}

func postsRegistry(t *testing.T, mut func(*entity.EntityConfig)) dslRegistry {
	t.Helper()
	cfg := entity.EntityConfig{
		Table: "posts",
		Fields: []schema.Field{
			{Name: "status", Type: schema.String},
			{Name: "seq", Type: schema.Int, Required: true},
		},
	}
	if mut != nil {
		mut(&cfg)
	}
	return dslRegistry{ents: map[string]*entity.Entity{"posts": entity.Define("posts", cfg)}}
}

func hiddenDSLRegistry() dslRegistry {
	ent := entity.Define("users", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "name", Type: schema.String},
			{Name: "pw_hash", Type: schema.String, Hidden: true},
		},
	})
	return dslRegistry{ents: map[string]*entity.Entity{"users": ent}}
}

func afterOrderDB(t *testing.T) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	if _, err := db.Exec(`CREATE TABLE posts (id TEXT PRIMARY KEY, status TEXT, seq INTEGER NOT NULL, created_at TEXT, updated_at TEXT)`); err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"a", "b", "c", "d", "e", "f"} {
		if _, err := db.Exec(`INSERT INTO posts (id, status, seq) VALUES (?, 'x', ?)`, id, 6-i); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func dslPageIDs(t *testing.T, reg dslRegistry, db *sql.DB, q string) []string {
	t.Helper()
	qb, err := BuildDSLQuery(reg, q)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	sqlStr, args := qb.Build()
	rows, err := db.QueryContext(context.Background(), "SELECT id FROM ("+sqlStr+")", args...)
	if err != nil {
		t.Fatalf("query %s: %v", sqlStr, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return ids
}

func TestBuildDSLAfterWiresCursor(t *testing.T) {
	qb, err := BuildDSLQuery(postsRegistry(t, nil), `posts.where(status="published").after("p100").limit(5)`)
	if err != nil {
		t.Fatalf("BuildDSLQuery: %v", err)
	}
	sqlStr, args := qb.Build()
	if !strings.Contains(sqlStr, "id >") || !slices.Contains(args, any("p100")) {
		t.Fatalf("after() missing keyset predicate or arg: sql=%s args=%#v", sqlStr, args)
	}
}

func TestBuildDSLAfterUsesCursorField(t *testing.T) {
	reg := postsRegistry(t, func(c *entity.EntityConfig) {
		c.Pagination = &entity.PaginationConfig{CursorField: "seq"}
		c.Fields[1].Unique = true
	})
	qb, err := BuildDSLQuery(reg, `posts.after("42")`)
	if err != nil {
		t.Fatalf("BuildDSLQuery: %v", err)
	}
	sqlStr, args := qb.Build()
	if !strings.Contains(sqlStr, "seq >") || len(args) != 1 || args[0] != int64(42) {
		t.Fatalf("after() sql=%s args=%#v", sqlStr, args)
	}
	if _, err := BuildDSLQuery(reg, `posts.after("abc")`); err == nil || !strings.Contains(err.Error(), "not a valid int") {
		t.Fatalf("after(\"abc\") = %v, want not-a-valid-int", err)
	}
}

func TestBuildDSLValueWrongTypeErrs(t *testing.T) {
	reg := postsRegistry(t, nil)
	for _, q := range []string{`posts.where(seq="abc")`, `posts.where(seq>"1.5")`, `posts.where(seq in [1, x])`, `posts.where(seq contains "4")`} {
		if _, err := BuildDSLQuery(reg, q); err == nil || !strings.Contains(err.Error(), `"seq"`) {
			t.Errorf("%s: err = %v, want refusal naming seq", q, err)
		}
	}
	qb, err := BuildDSLQuery(reg, `posts.where(seq>="7")`)
	if err != nil {
		t.Fatalf("well-typed where: %v", err)
	}
	if _, args := qb.Build(); len(args) != 1 || args[0] != int64(7) {
		t.Fatalf("seq>=7 bound %#v, want int64(7)", args)
	}
}

func TestBuildDSLAfterCompositeRejected(t *testing.T) {
	reg := postsRegistry(t, func(c *entity.EntityConfig) {
		c.Pagination = &entity.PaginationConfig{CursorFields: []string{"seq", "id"}}
	})
	if _, err := BuildDSLQuery(reg, `posts.after("x")`); err == nil {
		t.Fatal("after() on composite cursor should error")
	}
}

func TestDSLAfterRefusesNonUniqueCursor(t *testing.T) {
	reg := postsRegistry(t, func(c *entity.EntityConfig) {
		c.Pagination = &entity.PaginationConfig{CursorField: "seq"}
	})
	if _, err := BuildDSLQuery(reg, `posts.order(seq).after("42").limit(1)`); err == nil || !strings.Contains(err.Error(), "not unique") {
		t.Fatalf("err = %v, want not-unique refusal", err)
	}
}

func TestDSLAfterEmitsOneOrderBy(t *testing.T) {
	reg := postsRegistry(t, nil)
	for _, q := range []string{
		`posts.where(status="published").order(id).after("p1024").limit(20)`,
		`posts.where(status="published").after("p1024").limit(20)`,
		`posts.order(id ASC).order(id).after("p1024")`,
	} {
		qb, err := BuildDSLQuery(reg, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		sqlStr, _ := qb.Build()
		if strings.Count(sqlStr, "ORDER BY") != 1 || strings.Count(sqlStr, "id ASC") != 1 || !strings.Contains(sqlStr, "id > $") {
			t.Fatalf("%s: sql = %s", q, sqlStr)
		}
	}
}

func TestDSLAfterRefusesForeignOrder(t *testing.T) {
	reg := postsRegistry(t, nil)
	for _, q := range []string{`posts.order(seq ASC).after("c").limit(2)`, `posts.order(id DESC).after("c").limit(2)`, `posts.order(-id).after("c").limit(2)`, `posts.order(id).order(seq).after("c")`} {
		if _, err := BuildDSLQuery(reg, q); err == nil {
			t.Errorf("%s: accepted foreign order with after()", q)
		}
	}
	db, seen, after := afterOrderDB(t), map[string]int{}, ""
	for range 10 {
		q := `posts.order(id).limit(2)`
		if after != "" {
			q = `posts.order(id).after("` + after + `").limit(2)`
		}
		ids := dslPageIDs(t, reg, db, q)
		for _, id := range ids {
			seen[id]++
			after = id
		}
		if len(ids) < 2 {
			break
		}
	}
	for _, id := range []string{"a", "b", "c", "d", "e", "f"} {
		if seen[id] != 1 {
			t.Errorf("row %q served %d times (seen=%v)", id, seen[id], seen)
		}
	}
}

func TestDSLDescendingOrderShorthand(t *testing.T) {
	if got := dslPageIDs(t, postsRegistry(t, nil), afterOrderDB(t), `posts.where(status="x").order(-id).limit(2)`); strings.Join(got, ",") != "f,e" {
		t.Fatalf("order(-id).limit(2) = %v, want [f e]", got)
	}
	for _, q := range []string{"posts.order(--id)", "posts.order(-id ASC)", "posts.order(-)"} {
		if _, err := ParseDSL(q); err == nil {
			t.Errorf("accepted invalid order in %s", q)
		}
	}
}

func TestParseDSLReturnsCallerIsolated(t *testing.T) {
	const q = `posts.where(status="draft").limit(5)`
	first, err := ParseDSL(q)
	if err != nil || len(first.Filters) != 1 {
		t.Fatalf("parse: %+v, %v", first, err)
	}
	first.Filters[0].Value = "PWNED"
	if second, err := ParseDSL(q); err != nil || len(second.Filters) != 1 || second.Filters[0].Value != "draft" {
		t.Errorf("SECURITY: [dsl-cache] mutated cache entry: %+v, %v", second, err)
	}
}

func TestParseDSLCacheHitIsolated(t *testing.T) {
	const q = `posts.where(status="hit").limit(3)`
	if _, err := ParseDSL(q); err != nil {
		t.Fatal(err)
	}
	second, _ := ParseDSL(q)
	second.Filters[0].Value = "PWNED"
	if third, _ := ParseDSL(q); third.Filters[0].Value != "hit" {
		t.Fatalf("cache hit returned shared slice: %q", third.Filters[0].Value)
	}
}

func TestBuildDSLRefusesHiddenRelation(t *testing.T) {
	notes := entity.Define("notes", entity.EntityConfig{
		Fields: []schema.Field{
			{Name: "body", Type: schema.String},
			{Name: "owner_ref", Type: schema.String, Hidden: true},
			{Name: "author_id", Type: schema.String},
			{Name: "editor_id", Type: schema.String},
			{Name: "reviewer_id", Type: schema.Relation, Hidden: true},
		},
		Relations: []entity.Relation{
			entity.BelongsTo("owner", "users", "owner_ref"),
			entity.BelongsTo("author", "users", "author_id"),
			{Type: entity.RelManyToOne, Name: "editor", Entity: "users", ForeignKey: []string{"editor_id"}, Hidden: true},
		},
	})
	reg := dslRegistry{ents: map[string]*entity.Entity{"notes": notes}}
	for _, inc := range []string{"owner", "editor", "reviewer"} {
		t.Run(inc, func(t *testing.T) {
			if _, err := BuildDSLQuery(reg, "notes.include("+inc+")"); err == nil || !strings.Contains(err.Error(), "not found") {
				t.Fatalf("include(%s) = %v, want not found", inc, err)
			}
		})
	}
	if _, err := BuildDSLQuery(reg, "notes.include(author)"); err != nil {
		t.Fatalf("include(author) = %v", err)
	}
}

func TestBuildDSLRejectsNoQuerySurfaces(t *testing.T) {
	ent := entity.Define("cards", entity.EntityConfig{
		Fields: []schema.Field{{Name: "label", Type: schema.String}, {Name: "number", Type: schema.String, NoQuery: true}},
	})
	reg := dslRegistry{ents: map[string]*entity.Entity{"cards": ent}}
	for _, tc := range []struct{ name, input, want string }{
		{"filter", `cards.where(number="4111")`, "cannot be filtered"},
		{"sort", `cards.order(number ASC)`, "cannot be sorted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildDSLQuery(reg, tc.input); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("BuildDSLQuery(%q) = %v, want %q", tc.input, err, tc.want)
			}
		})
	}
	ent.Config.Pagination.CursorField = "number"
	if _, err := BuildDSLQuery(reg, `cards.after("4111")`); err == nil || !strings.Contains(err.Error(), "cannot be queried") {
		t.Fatalf("NoQuery after() = %v", err)
	}
}

func TestDSLOperatorsHonourOpSuitsType(t *testing.T) {
	reg := postsRegistry(t, func(c *entity.EntityConfig) {
		c.Fields = append(c.Fields, schema.Field{Name: "active", Type: schema.Bool}, schema.Field{Name: "meta", Type: schema.JSON})
	})
	for _, q := range []string{
		`posts.where(active > true)`, `posts.where(active <= false)`,
		`posts.where(meta = "{}")`, `posts.where(meta != "{}")`, `posts.where(meta in ["{}"])`,
		`posts.where(seq contains "1")`, "posts.where(status contains \"a\x00b\")",
	} {
		if _, err := BuildDSLQuery(reg, q); err == nil {
			t.Errorf("%s: accepted", q)
		}
	}
	for _, q := range []string{`posts.where(active = true)`, `posts.where(active != false)`, `posts.where(seq >= 3, status contains "pub")`, `posts.where(active in [true, false])`} {
		if _, err := BuildDSLQuery(reg, q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
}

func TestDSLQuotedIncludeStoredUnquoted(t *testing.T) {
	if q, err := ParseDSL(`posts.include("author", 'tags', comments)`); err != nil || strings.Join(q.Includes, ",") != "author,tags,comments" {
		t.Fatalf("Includes = %v, %v", q.Includes, err)
	}
}

func TestDSLInListAndOrderBounded(t *testing.T) {
	reg := postsRegistry(t, nil)
	in := func(n int) string {
		return `posts.where(seq in [` + strings.TrimSuffix(strings.Repeat("1,", n), ",") + `])`
	}
	if _, err := BuildDSLQuery(reg, in(1001)); err == nil {
		t.Error("in-list of 1001 accepted")
	}
	if _, err := BuildDSLQuery(reg, in(1000)); err != nil {
		t.Errorf("in-list of 1000: %v", err)
	}
	if _, err := ParseDSL(`posts` + strings.Repeat(".order(seq)", 17)); err == nil {
		t.Error("17 order() clauses accepted")
	}
	if _, err := ParseDSL(`posts` + strings.Repeat(".order(seq)", 16)); err != nil {
		t.Errorf("16 order() clauses: %v", err)
	}
}

func TestDSLUnbalancedBracketRefused(t *testing.T) {
	for _, in := range []string{`posts.where(title=a], seq=1)`, `posts.where(title=a[, seq=1)`, `posts.where(seq in [1,2]], status="x")`, `posts.include(author], tags)`} {
		if q, err := ParseDSL(in); err == nil {
			t.Errorf("%s accepted as %+v", in, q)
		}
	}
	for _, in := range []string{`posts.where(title="a]", seq=1)`, `posts.where(seq in [1,2], status="x")`} {
		if q, err := ParseDSL(in); err != nil || len(q.Filters) != 2 {
			t.Errorf("%s: %+v, %v", in, q.Filters, err)
		}
	}
}

func TestDSLDirectionFoldsASCIIOnly(t *testing.T) {
	fields := []schema.Field{{Name: "seq", Type: schema.Int}}
	if _, err := ParseDSL("posts.order(seq deſc)"); err == nil {
		t.Error("order(seq deſc) accepted")
	}
	if _, err := ParseSort("seq deſc", fields); err == nil {
		t.Error(`ParseSort("seq deſc") accepted`)
	}
	if q, err := ParseDSL("posts.order(seq desc).order(id Asc)"); err != nil || q.Orders[0].Direction != "DESC" || q.Orders[1].Direction != "ASC" {
		t.Fatalf("ASCII directions: %+v, %v", q.Orders, err)
	}
	if s, err := ParseSort("seq DeSc", fields); err != nil || len(s) != 1 || !s[0].Desc {
		t.Fatalf(`ParseSort("seq DeSc") = %+v, %v`, s, err)
	}
}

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
		{"title", "title", ""}, {"createdAt", "created_at", ""}, {"created_at", "created_at", ""},
		{"secret", "", "not_sortable"}, {"secretCode", "", "not_sortable"},
		{"pass", "", "invalid_sort_field"}, {"nope", "", "invalid_sort_field"},
	} {
		dslSorts, dslErr := ParseSort(tc.name, fields)
		qSorts, qErr := filter.ParseSortValues(url.Values{"sort": {tc.name}}, fields)
		if code(dslErr) != tc.code || code(qErr) != tc.code {
			t.Errorf("%s: dsl=%v filter=%v want=%q", tc.name, dslErr, qErr, tc.code)
			continue
		}
		if tc.code == "" && (dslSorts[0].Field != tc.col || qSorts[0].Field != tc.col) {
			t.Errorf("%s: dsl=%q filter=%q want=%q", tc.name, dslSorts[0].Field, qSorts[0].Field, tc.col)
		}
	}
}

func TestBuildDSLHiddenReadsAsAbsent(t *testing.T) {
	reg := hiddenDSLRegistry()
	for _, pair := range [][2]string{{`users.where(pw_hash="x")`, `users.where(nope="x")`}, {`users.order(pw_hash ASC)`, `users.order(nope ASC)`}} {
		_, hidden := BuildDSLQuery(reg, pair[0])
		_, absent := BuildDSLQuery(reg, pair[1])
		if hidden == nil || absent == nil || strings.ReplaceAll(hidden.Error(), "pw_hash", "F") != strings.ReplaceAll(absent.Error(), "nope", "F") {
			t.Errorf("%s: hidden=%v absent=%v", pair[0], hidden, absent)
		}
	}
}

func TestBuildDSLSelectsNoHiddenColumn(t *testing.T) {
	qb, err := BuildDSLQuery(hiddenDSLRegistry(), `users.limit(5)`)
	if err != nil {
		t.Fatal(err)
	}
	if sqlStr, _ := qb.Build(); !strings.HasPrefix(sqlStr, "SELECT id, name, created_at, updated_at FROM ") || strings.Contains(sqlStr, "pw_hash") {
		t.Fatalf("projection leaked Hidden column: %s", sqlStr)
	}
}

func TestKeywordIsAWholeWord(t *testing.T) {
	if _, err := ParsePredicate("a = 1 andy = 2", []schema.Field{{Name: "a", Type: schema.Int}, {Name: "y", Type: schema.Int}}); err == nil {
		t.Fatal("andy read as keyword and")
	}
}

func TestBracketClosedBeforeOpenedRefused(t *testing.T) {
	if _, err := ParseDSL(`posts.where(title=a], seq=b[)`); err == nil {
		t.Fatal("unopened closing bracket accepted")
	}
}

func TestParseSortRefusesNoQueryByName(t *testing.T) {
	if _, err := ParseSort("card", []schema.Field{{Name: "card", Type: schema.String, NoQuery: true}}); err == nil || !strings.Contains(err.Error(), "cannot be sorted") {
		t.Fatalf("NoQuery sort err = %v", err)
	}
}

func TestParseSortAgreesWithFilterSort(t *testing.T) {
	fields := []schema.Field{
		{Name: "title", Type: schema.String},
		{Name: "author_id", Type: schema.String, WireName: "writer"},
		{Name: "secret", Type: schema.String, Hidden: true},
		{Name: "card", Type: schema.String, NoQuery: true},
	}
	for _, name := range []string{"title", "writer", "author_id", "secret", "card", "nope"} {
		got, dslErr := ParseSort(name+" DESC", fields)
		want, filterErr := filter.ParseSortValues(url.Values{"sort": {"-" + name}}, fields)
		if (dslErr == nil) != (filterErr == nil) || (dslErr == nil && (got[0].Field != want[0].Field || got[0].Desc != want[0].Desc)) {
			t.Errorf("%s: dsl=(%+v, %v) filter=(%+v, %v)", name, got, dslErr, want, filterErr)
		}
	}
}

func TestParseSortRefusesWireNameOutsideIdentSyntax(t *testing.T) {
	fields := []schema.Field{{Name: "title", WireName: "display-name", Type: schema.String}}
	if got, err := filter.ParseSortValues(url.Values{"sort": {"-display-name"}}, fields); err != nil || len(got) != 1 || got[0].Field != "title" {
		t.Fatalf("filter.ParseSortValues = %+v, %v", got, err)
	}
	if _, err := ParseSort("display-name DESC", fields); err == nil {
		t.Fatal("ParseSort accepted non-ident wire name")
	}
}

func TestWhereSplitsAtLeftmostOp(t *testing.T) {
	for _, tc := range []struct{ in, field, op, value string }{
		{`title="Drive in Cinema"`, "title", "=", "Drive in Cinema"},
		{`title = 'a contains b'`, "title", "=", "a contains b"},
		{`title="a>=b"`, "title", "=", "a>=b"},
		{`title contains "x = y"`, "title", "contains", "x = y"},
		{`views>=10`, "views", ">=", "10"},
		{`views<=10`, "views", "<=", "10"},
		{`views<10`, "views", "<", "10"},
		{`status in ["a", "b"]`, "status", "in", `["a", "b"]`},
	} {
		q, err := ParseDSL("Post.where(" + tc.in + ")")
		if err != nil || len(q.Filters) != 1 {
			t.Errorf("%s: %+v, %v", tc.in, q, err)
			continue
		}
		if f := q.Filters[0]; f.Field != tc.field || f.Operator != tc.op || f.Value != tc.value {
			t.Errorf("%s: got %q %q %q", tc.in, f.Field, f.Operator, f.Value)
		}
	}
}

func FuzzParseDSL(f *testing.F) {
	for _, s := range []string{
		"", "   ", `Post.where(status="x")`,
		"Post.where(a=1).include(b).order(c DESC).limit(10)",
		"Post.where(", "((((((((((", strings.Repeat("a.b(", 200),
		"x.where(k=\x00\n\t)", "after(" + strings.Repeat("=", 100) + ")",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) { _, _ = ParseDSL(input) })
}

// TestParseDSL_AfterStripsControlBytes pins that ParseDSL never leaves
// raw CR/LF/NUL inside a cursor literal. The cursor is opaque, its
// internal validation happens in framework/crud, but the parse-time
// scrub makes sure a CR/LF in after() can't reach a log line or a
// re-emitted DSL string.
func TestParseDSL_AfterStripsControlBytes(t *testing.T) {
	for _, payload := range []string{"foo\rbar", "foo\nbar", "foo\x00bar", "foo\x1bbar"} {
		t.Run(payload, func(t *testing.T) {
			q, err := ParseDSL(`Post.after("` + payload + `")`)
			if err != nil {
				t.Fatalf("ParseDSL: %v", err)
			}
			if strings.ContainsAny(q.After, "\r\n\x00\x1b") {
				t.Fatalf("after() retained control bytes: %q", q.After)
			}
		})
	}
}

func TestParseDSL_RejectsExcessiveLimit(t *testing.T) {
	for _, expr := range []string{"Post.limit(9999999)", "Post.limit(0)", "Post.limit(abc)"} {
		if _, err := ParseDSL(expr); err == nil {
			t.Fatalf("SECURITY: [dsl] invalid limit %q accepted.", expr)
		}
	}
}

func TestParseDSL_RejectsUnsafeIncludeName(t *testing.T) {
	if _, err := ParseDSL("Post.include('; DROP TABLE posts; --')"); err == nil {
		t.Fatal("SECURITY: [dsl] unsafe include name accepted. Attack: metachar-bearing relation names survive parser.")
	}
	if _, err := ParseDSL("Post.order(bad-col)"); err == nil {
		t.Fatal("SECURITY: [dsl] unsafe order field accepted.")
	}
}

func TestParseDSL_RejectsUnsafeEntityName(t *testing.T) {
	if _, err := ParseDSL("Posts; DROP TABLE users --.limit(1)"); err == nil {
		t.Fatal("SECURITY: [dsl] unsafe entity name accepted. Attack: parser accepts metachar-bearing entity identifiers.")
	}
}

func TestParseDSL_RejectsUnsafeFilterFieldName(t *testing.T) {
	if _, err := ParseDSL(`Post.where(name;DROP="x")`); err == nil {
		t.Fatal("SECURITY: [dsl] unsafe filter field name accepted. Attack: parser accepts metachar-bearing field identifiers.")
	}
}

func TestParseDSLEntity(t *testing.T) {
	q, err := ParseDSL("Post")
	if err != nil {
		t.Fatalf("ParseDSL: %v", err)
	}
	if q.Entity != "Post" {
		t.Fatalf("Entity = %q, want %q", q.Entity, "Post")
	}
}

func TestParseDSLWithWhere(t *testing.T) {
	q, err := ParseDSL(`Post.where(status="published")`)
	if err != nil {
		t.Fatalf("ParseDSL: %v", err)
	}
	if q.Entity != "Post" {
		t.Fatalf("Entity = %q, want %q", q.Entity, "Post")
	}
	if len(q.Filters) != 1 {
		t.Fatalf("Filters = %d, want 1", len(q.Filters))
	}
	if q.Filters[0].Field != "status" {
		t.Fatalf("Filter field = %q, want %q", q.Filters[0].Field, "status")
	}
	if q.Filters[0].Operator != "=" {
		t.Fatalf("Filter operator = %q, want %q", q.Filters[0].Operator, "=")
	}
	if q.Filters[0].Value != "published" {
		t.Fatalf("Filter value = %q, want %q", q.Filters[0].Value, "published")
	}
}

func TestParseDSLWithInclude(t *testing.T) {
	q, err := ParseDSL("Post.include(author,tags)")
	if err != nil {
		t.Fatalf("ParseDSL: %v", err)
	}
	if len(q.Includes) != 2 {
		t.Fatalf("Includes = %d, want 2", len(q.Includes))
	}
	if q.Includes[0] != "author" || q.Includes[1] != "tags" {
		t.Fatalf("Includes = %v, want [author tags]", q.Includes)
	}
}

func TestParseDSLWithOrder(t *testing.T) {
	q, err := ParseDSL("Post.order(created_at DESC)")
	if err != nil {
		t.Fatalf("ParseDSL: %v", err)
	}
	if len(q.Orders) != 1 {
		t.Fatalf("Orders = %d, want 1", len(q.Orders))
	}
	if q.Orders[0].Field != "created_at" {
		t.Fatalf("Order field = %q, want %q", q.Orders[0].Field, "created_at")
	}
	if q.Orders[0].Direction != "DESC" {
		t.Fatalf("Order direction = %q, want %q", q.Orders[0].Direction, "DESC")
	}
}

func TestParseDSLWithLimit(t *testing.T) {
	q, err := ParseDSL("Post.limit(10)")
	if err != nil {
		t.Fatalf("ParseDSL: %v", err)
	}
	if q.Limit != 10 {
		t.Fatalf("Limit = %d, want 10", q.Limit)
	}
}

func TestParseDSLComplex(t *testing.T) {
	q, err := ParseDSL(`Post.where(status="published").include(author).order(created_at DESC).limit(10)`)
	if err != nil {
		t.Fatalf("ParseDSL: %v", err)
	}
	if q.Entity != "Post" {
		t.Fatalf("Entity = %q", q.Entity)
	}
	if len(q.Filters) != 1 {
		t.Fatalf("Filters = %d", len(q.Filters))
	}
	if len(q.Includes) != 1 {
		t.Fatalf("Includes = %d", len(q.Includes))
	}
	if len(q.Orders) != 1 {
		t.Fatalf("Orders = %d", len(q.Orders))
	}
	if q.Limit != 10 {
		t.Fatalf("Limit = %d", q.Limit)
	}
}

func TestParseDSLEmpty(t *testing.T) {
	_, err := ParseDSL("")
	if err == nil {
		t.Fatal("expected error for empty input")
	}
}

func TestParseDSLUnknownCall(t *testing.T) {
	_, err := ParseDSL("Post.foo(bar)")
	if err == nil {
		t.Fatal("expected error for unknown call")
	}
	if !strings.Contains(err.Error(), "unknown call") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParseDSLCacheHit(t *testing.T) {
	// Parse the same query twice, second should be a cache hit
	input := `Post.where(status="published").limit(10)`
	q1, err := ParseDSL(input)
	if err != nil {
		t.Fatalf("first ParseDSL: %v", err)
	}
	q2, err := ParseDSL(input)
	if err != nil {
		t.Fatalf("second ParseDSL (cached): %v", err)
	}
	if q1.Entity != q2.Entity {
		t.Fatalf("cached Entity mismatch: %q != %q", q1.Entity, q2.Entity)
	}
	if q1.Limit != q2.Limit {
		t.Fatalf("cached Limit mismatch: %d != %d", q1.Limit, q2.Limit)
	}
}

func TestParseDSLCacheBounded(t *testing.T) {
	// Fill cache beyond maxParseCacheSize and verify it doesn't grow unbounded
	for i := range maxParseCacheSize + 10 {
		input := strings.Repeat("x", i+1) + ".limit(1)"
		_, err := ParseDSL(input)
		if err != nil {
			// Some inputs may be too short for entity parsing, skip those
			continue
		}
	}
	parseCacheMu.RLock()
	size := len(parseCache)
	parseCacheMu.RUnlock()
	if size > maxParseCacheSize {
		t.Fatalf("cache size = %d, should be <= %d", size, maxParseCacheSize)
	}
}

func TestParseDSLWhitespace(t *testing.T) {
	q, err := ParseDSL("  Post.limit(5)  ")
	if err != nil {
		t.Fatalf("ParseDSL: %v", err)
	}
	if q.Entity != "Post" {
		t.Fatalf("Entity = %q", q.Entity)
	}
	if q.Limit != 5 {
		t.Fatalf("Limit = %d, want 5", q.Limit)
	}
}

func TestParseDSLRejectsHugeInput(t *testing.T) {
	huge := "Post.where(name=\"" + strings.Repeat("a", 2*1024*1024) + "\")"
	if _, err := ParseDSL(huge); err == nil {
		t.Fatal("expected ParseDSL to reject 2MB input")
	}
}

// TestContainsUsesCanonicalLikeEscape pins the `contains` operator onto
// the canonical framework/filter LIKE helpers (EscapeLikePattern +
// LikeEscapeSuffix): the caller's LIKE wildcards (%, _) and the escape
// char are escaped literally, the pattern is wrapped in %…%, and the
// fragment carries the ESCAPE clause. dsl used to re-implement the
// replacer privately; this test pins the exact emitted SQL + args so
// the dedup onto filter's exported helpers cannot drift behavior. The match
// ignores case (LOWER on the column, the value lowered in Go), the shape
// ?q= and ?field_like= use, so it answers the same on both dialects.
func TestContainsUsesCanonicalLikeEscape(t *testing.T) {
	cond, args, err := dslCondition(schema.Field{Name: "title", Type: schema.String}, "contains", `50%_OFF\x`)
	if err != nil {
		t.Fatalf("dslCondition: %v", err)
	}
	wantSQL := `LOWER(title) LIKE $1` + filter.LikeEscapeSuffix
	if cond != wantSQL {
		t.Errorf("contains SQL = %q, want %q", cond, wantSQL)
	}
	if len(args) != 1 {
		t.Fatalf("args = %v, want 1", args)
	}
	if got, ok := args[0].(string); !ok || got != `%50\%\_off\\x%` {
		t.Errorf("contains arg = %#v, want %%50\\%%\\_off\\\\x%% (wildcards + escape char escaped, wrapped)", args[0])
	}
}

func TestParseDSLRequiresCompleteCallSeparators(t *testing.T) {
	for _, input := range []string{"Post.", "Post.limit(2).", "Post.limit(2)order(id)"} {
		if _, err := ParseDSL(input); err == nil {
			t.Errorf("ParseDSL(%q) accepted an incomplete call chain", input)
		}
	}
}

func TestDSLRejectsDottedIdentifiers(t *testing.T) {
	if _, err := ParseDSL("Post.where(a.b = 1)"); err == nil {
		t.Fatal("ParseDSL accepted dotted column identifier a.b")
	}
	if _, err := ParseDSL("Post.order(a.b ASC)"); err == nil {
		t.Fatal("ParseDSL accepted dotted order identifier a.b")
	}
	if _, err := ParseSort("a.b ASC", []schema.Field{{Name: "a", Type: schema.String}}); err == nil {
		t.Fatal("ParseSort accepted dotted identifier a.b")
	}
}

// Quote is the parser's inverse: every value with a quote or a
// backslash parses back to itself.
func TestQuoteRoundTripsParser(t *testing.T) {
	for _, v := range []string{"", "open", `C:\reports`, `a"b`, `ends\`, `\"`, `x\\y`, `\\"\\`} {
		p, err := ParsePredicate("status = "+Quote(v), predTestFields())
		if err != nil {
			t.Errorf("%q: %s does not parse: %v", v, Quote(v), err)
			continue
		}
		if p.Value != v {
			t.Errorf("%q: parsed back as %q", v, p.Value)
		}
	}
}

func predTestFields() []schema.Field {
	return []schema.Field{
		{Name: "status", Type: schema.String},
		{Name: "kind", Type: schema.String},
		{Name: "vat_number", Type: schema.String},
		{Name: "amount", Type: schema.Int},
		{Name: "active", Type: schema.Bool},
		{Name: "due_on", Type: schema.Date},
		{Name: "secret", Type: schema.String, Hidden: true},
		{Name: "card", Type: schema.String, NoQuery: true},
	}
}

func TestParsePredicateEmptyIsNil(t *testing.T) {
	for _, in := range []string{"", "   ", "\t\n"} {
		p, err := ParsePredicate(in, predTestFields())
		if err != nil || p != nil {
			t.Fatalf("ParsePredicate(%q) = (%v, %v), want (nil, nil)", in, p, err)
		}
	}
}

func TestParsePredicateSimpleEqual(t *testing.T) {
	p, err := ParsePredicate(`status = "open"`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if p.Field != "status" || p.Op != filter.OpEq || p.Value != "open" {
		t.Fatalf("predicate = %+v", p)
	}
}

func TestParsePredicateAllSymbolOps(t *testing.T) {
	cases := []struct {
		text string
		op   filter.FilterOp
	}{
		{`status != "open"`, filter.OpNe},
		{`amount < 10`, filter.OpLt},
		{`amount > 10`, filter.OpGt},
		{`amount <= 10`, filter.OpLte},
		{`amount >= 10000`, filter.OpGte},
	}
	for _, c := range cases {
		p, err := ParsePredicate(c.text, predTestFields())
		if err != nil {
			t.Fatalf("%s: %v", c.text, err)
		}
		if p.Op != c.op {
			t.Fatalf("%s: op = %v, want %v", c.text, p.Op, c.op)
		}
	}
}

func TestParsePredicateContainsIsOpLike(t *testing.T) {
	p, err := ParsePredicate(`status contains "open"`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if p.Op != filter.OpLike || p.Value != "open" {
		t.Fatalf("predicate = %+v", p)
	}
}

// contains must match the user's text literally: BuildPredicate escapes
// the LIKE metacharacters in the bound arg and appends ESCAPE, so a 50%
// in the filter cannot act as a wildcard. The end-to-end row match is
// pinned in framework/crud's ListAll tests against SQLite.
func TestParsePredicateContainsEscapesWildcards(t *testing.T) {
	p, err := ParsePredicate(`vat_number contains "50%"`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	c := filter.BuildPredicate(p)
	arg, _ := c.Args[0].(string)
	if arg != `%50\%%` {
		t.Fatalf("bound pattern = %q, want %%50\\%%", arg)
	}
	if !strings.Contains(c.SQL, `ESCAPE '\'`) {
		t.Fatalf("LIKE clause missing ESCAPE: %q", c.SQL)
	}
}

func TestParsePredicateInList(t *testing.T) {
	p, err := ParsePredicate(`status in ["open", "past_due"]`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if p.Op != filter.OpIn || len(p.Values) != 2 || p.Values[0] != "open" || p.Values[1] != "past_due" {
		t.Fatalf("predicate = %+v", p)
	}
}

func TestParsePredicatePlanExamples(t *testing.T) {
	for _, text := range []string{
		`status = "open"`,
		`amount >= 10000`,
		`status in ["open", "past_due"] and due_on < "2026-10-01"`,
		`(kind = "company" or vat_number != "") and active = true`,
	} {
		if _, err := ParsePredicate(text, predTestFields()); err != nil {
			t.Fatalf("ParsePredicate(%q): %v", text, err)
		}
	}
}

// A chain of ands (or ors) is one flat group, so a long plain filter is
// never refused by the depth cap that guards real nesting.
func TestParsePredicateLongChainIsFlat(t *testing.T) {
	terms := make([]string, 12)
	for i := range terms {
		terms[i] = `amount > 1`
	}
	for _, kw := range []string{" and ", " or "} {
		p, err := ParsePredicate(strings.Join(terms, kw), predTestFields())
		if err != nil {
			t.Fatalf("12-term%schain refused: %v", kw, err)
		}
		if len(p.Children) != 12 {
			t.Fatalf("12-term%schain has %d children, want one flat group", kw, len(p.Children))
		}
	}
}

func TestParsePredicateAndOrPrecedence(t *testing.T) {
	// a or b and c parses as or(a, and(b, c)): and binds tighter.
	p, err := ParsePredicate(`status = "a" or kind = "b" and vat_number = "c"`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if !p.Or || len(p.Children) != 2 {
		t.Fatalf("root = %+v", p)
	}
	right := p.Children[1]
	if right.Or || len(right.Children) != 2 {
		t.Fatalf("right child must be the AND group: %+v", right)
	}
}

func TestParsePredicateParensGroup(t *testing.T) {
	p, err := ParsePredicate(`(status = "a" or kind = "b") and vat_number = "c"`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if p.Or || len(p.Children) != 2 {
		t.Fatalf("root must be the AND group: %+v", p)
	}
	left := p.Children[0]
	if !left.Or || len(left.Children) != 2 {
		t.Fatalf("left child must be the OR group: %+v", left)
	}
}

func TestParsePredicateKeywordsCaseInsensitive(t *testing.T) {
	if _, err := ParsePredicate(`status = "a" AND kind = "b" OR active = TRUE`, predTestFields()); err != nil {
		t.Fatalf("case-insensitive keywords rejected: %v", err)
	}
	p, err := ParsePredicate(`active = TRUE`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if p.Value != "true" {
		t.Fatalf("bool spelling not normalized: %q", p.Value)
	}
}

func TestParsePredicateStringEscapes(t *testing.T) {
	p, err := ParsePredicate(`vat_number = "a\"b\\c"`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if p.Value != `a"b\c` {
		t.Fatalf("value = %q, want %q", p.Value, `a"b\c`)
	}
}

func TestParsePredicateOverSizeRefused(t *testing.T) {
	// Valid shape past the cap: were the size check removed, the text
	// would parse (a very long quoted value), so the refusal observable
	// here is the cap itself.
	big := `status = "` + strings.Repeat("a", maxDSLInputSize) + `"`
	if len(big) <= maxDSLInputSize {
		t.Fatal("test input must exceed the cap")
	}
	if _, err := ParsePredicate(big, predTestFields()); err == nil {
		t.Fatal("input over maxDSLInputSize must be refused")
	}
	if _, err := ParseSort(big, predTestFields()); err == nil {
		t.Fatal("ParseSort must refuse the same size bound")
	}
}
func TestParsePredicateFieldGuards(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{"hidden", `secret = "x"`},
		{"noquery", `card = "4111"`},
		{"unknown", `nope = "x"`},
		{"sql metacharacters", `id; DROP TABLE x-- = "1"`},
		{"like on int", `amount contains "50"`},
	}
	for _, c := range cases {
		if _, err := ParsePredicate(c.text, predTestFields()); err == nil {
			t.Errorf("%s: ParsePredicate(%q) accepted", c.name, c.text)
		}
	}
}

func TestParsePredicateSyntaxErrors(t *testing.T) {
	cases := []string{
		`status =`,                               // missing value
		`status`,                                 // missing operator
		`= "x"`,                                  // missing field
		`status = bare_word`,                     // bare word must be quoted
		`status = "unterminated`,                 // unterminated string
		`status = "bad \n escape"`,               // invalid escape
		`status in "open"`,                       // in without a list
		`status in []`,                           // empty list
		`status in ["a" "b"]`,                    // missing comma
		`(status = "a"`,                          // unclosed paren
		`status = "a")`,                          // trailing paren
		`status = "a" and`,                       // dangling and
		`status = "a" or`,                        // dangling or
		`status = "a" status = "b"`,              // missing boolean connective
		`status = "a" amount >= 2 or kind = "b"`, // two ops
	}
	for _, text := range cases {
		if _, err := ParsePredicate(text, predTestFields()); err == nil {
			t.Errorf("ParsePredicate(%q) accepted", text)
		}
	}
}

// Errors name the offset and never echo control bytes or the whole payload.
func TestParsePredicateErrorsScrubbedAndPositioned(t *testing.T) {
	_, err := ParsePredicate("status = \"x\" and \x00 evil", predTestFields())
	if err == nil {
		t.Fatal("control byte input must fail somewhere")
	}
	if strings.ContainsRune(err.Error(), 0) {
		t.Fatalf("error echoes a NUL byte: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "offset") {
		t.Fatalf("error does not name a position: %v", err)
	}

	// A long payload is truncated to a short excerpt.
	long := "status = \"" + strings.Repeat("A", 4000) + "\" and ="
	_, err = ParsePredicate(long, predTestFields())
	if err == nil {
		t.Fatal("expected error")
	}
	if len(err.Error()) > 200 {
		t.Fatalf("error is a payload dump (%d bytes)", len(err.Error()))
	}
}

func TestParsePredicateBoolCoercesAtBind(t *testing.T) {
	p, err := ParsePredicate(`active != false`, predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	c := filter.BuildPredicate(p)
	if b, ok := c.Args[0].(bool); !ok || b != false {
		t.Fatalf("arg = %#v, want Go false", c.Args[0])
	}
}

func TestParsePredicateAliasedFieldResolves(t *testing.T) {
	fields := []schema.Field{{Name: "due_on", Type: schema.Date, WireName: "dueDate"}}
	p, err := ParsePredicate(`dueDate = "2026-10-01"`, fields)
	if err != nil {
		t.Fatal(err)
	}
	if p.Field != "due_on" {
		t.Fatalf("wire name not resolved to column: %q", p.Field)
	}
}

// --- ParseSort ---

func TestParseSortBasic(t *testing.T) {
	sorts, err := ParseSort("due_on ASC", predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if len(sorts) != 1 || sorts[0].Field != "due_on" || sorts[0].Desc {
		t.Fatalf("sorts = %+v", sorts)
	}
}

func TestParseSortMultipleKeys(t *testing.T) {
	sorts, err := ParseSort("amount DESC, number ASC", []schema.Field{
		{Name: "amount", Type: schema.Int},
		{Name: "number", Type: schema.String},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(sorts) != 2 || !sorts[0].Desc || sorts[1].Desc {
		t.Fatalf("sorts = %+v", sorts)
	}
}

func TestParseSortDirectionDefaultsAsc(t *testing.T) {
	sorts, err := ParseSort("status", predTestFields())
	if err != nil {
		t.Fatal(err)
	}
	if len(sorts) != 1 || sorts[0].Desc {
		t.Fatalf("sorts = %+v", sorts)
	}
}

func TestParseSortCaseInsensitiveDirection(t *testing.T) {
	if _, err := ParseSort("status desc", predTestFields()); err != nil {
		t.Fatalf("lowercase direction refused: %v", err)
	}
}

func TestParseSortEmptyIsNil(t *testing.T) {
	sorts, err := ParseSort("  ", predTestFields())
	if err != nil || sorts != nil {
		t.Fatalf("ParseSort(blank) = (%v, %v)", sorts, err)
	}
}

func TestParseSortRefuses(t *testing.T) {
	cases := []struct {
		name string
		text string
	}{
		{"unknown field", "nope ASC"},
		{"hidden field", "secret ASC"},
		{"noquery field", "card ASC"},
		{"bad direction", "status sideways"},
		{"too many tokens", "status ASC extra"},
		{"not an identifier", "status;-- ASC"},
		{"empty key", "status ASC, "},
		{"too many keys", strings.Repeat("status ASC, ", maxSortTerms) + "kind ASC"},
	}
	for _, c := range cases {
		if _, err := ParseSort(c.text, predTestFields()); err == nil {
			t.Errorf("%s: ParseSort(%q) accepted", c.name, c.text)
		}
	}
}

func TestPredicateNumbersKeepTheirSpellingAndBadOnesNameTheOffset(t *testing.T) {
	fields := append(predTestFields(), schema.Field{Name: "score", Type: schema.Float})
	for _, num := range []string{"-12", "+3", "1.5e-3", "2E+4", "7e2"} {
		if p, err := ParsePredicate("score = "+num, fields); err != nil || p.Value != num {
			t.Errorf("score = %s parsed as %+v, %v", num, p, err)
		}
	}
	for _, tc := range []struct{ in, want string }{
		{"score = -", "offset 8: expected a number"},
		{"score = 1.", "offset 8: expected digits after the decimal point"},
		{"score = 1e", "offset 9: expected digits in the exponent"},
		{"score = 1e+", "offset 9: expected digits in the exponent"},
		{"score = 1.5.2", "offset 11: unexpected input after expression"},
		{`status = "a\`, "offset 11: unterminated escape in string"},
		{`status = "abc`, "offset 13: unterminated string"},
		{"(status = )", "offset 10: expected a value"},
		{"status = @", "offset 9: expected a value"},
		{"status in [@]", "offset 11: expected a value"},
		{"\x01", `offset 0: expected field name (near "start of input")`},
	} {
		if p, err := ParsePredicate(tc.in, fields); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("ParsePredicate(%q) = %+v, %v; want %q", tc.in, p, err, tc.want)
		}
	}
}

func TestBuildDSLNamesWhatItRefusedAndFindsFieldRelations(t *testing.T) {
	reg := postsRegistry(t, func(c *entity.EntityConfig) {
		c.Fields = append(c.Fields, schema.Field{Name: "parent_post_id", Type: schema.Relation})
	})
	for _, tc := range []struct{ in, want string }{
		{"ghost", "no such entity"},
		{"posts.", `dsl: expected call in "posts."`},
		{".where(x=1)", "dsl: entity is required"},
		{"posts.(x)", `dsl: expected call in "(x)"`},
		{"posts.where(=x)", `dsl: invalid filter "=x"`},
		{"posts.where(status)", `dsl: invalid filter "status"`},
		{"posts.order(a b c)", `dsl: invalid order "a b c"`},
		{"posts.order()", `dsl: invalid order ""`},
		{"posts.order(nope ASC)", `dsl: field "nope" not found on posts`},
		{"posts.include(parent)", `dsl: relation "parent" not found on posts`},
		{"posts.where(seq in [1,x])", `filter value for "seq" is not a valid int`},
	} {
		if qb, err := BuildDSLQuery(reg, tc.in); err == nil || qb != nil || err.Error() != tc.want {
			t.Errorf("BuildDSLQuery(%q) = %v, %v; want %q", tc.in, qb, err, tc.want)
		}
	}
	if _, err := BuildDSLQuery(reg, "posts.include(parentPost)"); err != nil {
		t.Errorf("include of the relation field parent_post_id by its camel-case name: %v", err)
	}
	for in, want := range map[string]string{"author_id": "author", "parent-post_id": "parentPost", "owner": "owner"} {
		if got := relationNameFromField(in); got != want {
			t.Errorf("relationNameFromField(%q) = %q, want %q", in, got, want)
		}
	}
	status := schema.Field{Name: "status", Type: schema.String}
	if _, _, err := dslCondition(status, "~", "x"); err == nil || err.Error() != `dsl: unsupported operator "~"` {
		t.Errorf("dslCondition with an unknown operator = %v", err)
	}
	clause, args, err := dslCondition(status, "in", "[a,b]")
	if err != nil || clause != "status IN ($1, $2)" || len(args) != 2 || args[0] != "a" || args[1] != "b" {
		t.Errorf("dslCondition in = %q %v, %v", clause, args, err)
	}
}
