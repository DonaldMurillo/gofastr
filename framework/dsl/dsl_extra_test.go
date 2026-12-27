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
