package search

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func openSQLiteDB(t *testing.T) *sql.DB {
	t.Helper()
	return sqltest.OpenMemory(t)
}

func sqliteFTS5Available(db *sql.DB) error {
	if _, err := db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS fts5_probe USING fts5(x)`); err != nil {
		return err
	}
	_, _ = db.Exec(`DROP TABLE IF EXISTS fts5_probe`)
	return nil
}

func openSQLiteFTSDB(t *testing.T) *sql.DB {
	t.Helper()
	db := openSQLiteDB(t)
	if err := sqliteFTS5Available(db); err != nil {
		t.Skipf("FTS5 not available in this SQLite build: %v (rebuild with -tags sqlite_fts5)", err)
	}
	return db
}

func newSQLiteFTS(t *testing.T) *SQLiteFTS {
	t.Helper()
	return openSQLiteFTSTable(t, openSQLiteFTSDB(t), "")
}

func openSQLiteFTSTable(t *testing.T, db *sql.DB, table string) *SQLiteFTS {
	t.Helper()
	idx, err := NewSQLiteFTS(db, SQLiteFTSConfig{Table: table})
	if err != nil {
		t.Fatalf("NewSQLiteFTS(%q): %v", table, err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema(%q): %v", table, err)
	}
	return idx
}

func TestBuildFts5Query(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"whitespace only", "   \t\n ", ""},
		{"single term prefixes last", "pagination", `"pagination"*`},
		{"two terms space joined", "hello world", `"hello" "world"*`},
		{"prefix only on last term", "a b c", `"a" "b" "c"*`},
		{"drops operators and punctuation", "a & b | c", `"a" "b" "c"*`},
		{"strips fts5 metachars", ":* ! ( )", ""},
		{"sql injection attempt", "'; DROP TABLE x; --", `"drop" "table" "x"*`},
		{"fts5 AND operator neutralised", "a AND b", `"a" "and" "b"*`},
		{"fts5 OR operator neutralised", "a OR b", `"a" "or" "b"*`},
		{"fts5 NOT operator neutralised", "a NOT b", `"a" "not" "b"*`},
		{"fts5 NEAR operator neutralised", "a NEAR b", `"a" "near" "b"*`},
		{"parens payload", "(a) (b)", `"a" "b"*`},
		{"dedupes repeated", "go go go", `"go"*`},
		{"dedupes case-insensitive", "Go go GO", `"go"*`},
		{"hyphen term kept internal", "e-commerce", `"e-commerce"*`},
		{"column filter split", "col:value other", `"col" "value" "other"*`},
		{"apostrophe splits", "won't", `"won" "t"*`},
		{"other-number rune kept", "H₂O", `"h₂o"*`},
		{"pure punctuation dropped", "---", ""},
		{"underscore kept", "foo_bar baz", `"foo_bar" "baz"*`},
		{"unicode letters kept", "café résumé", `"café" "résumé"*`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildFts5Query(tc.in); got != tc.want {
				t.Fatalf("buildFts5Query(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildFts5QueryBounded(t *testing.T) {
	assertBoundedQueryBuilder(t, buildFts5Query, func(s string) int { return strings.Count(s, `"`) / 2 }, `"*`)
}

func TestSQLiteEnsureSchemaIdempotent(t *testing.T) {
	if err := newSQLiteFTS(t).EnsureSchema(context.Background()); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
}

func TestSQLiteIndexSearchRoundTrip(t *testing.T) { assertIndexSearchRoundTrip(t, newSQLiteFTS(t)) }

func TestSQLiteFindsOtherNumberText(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Type: "notes", Text: "H₂O"})
	assertSingleID(t, idx, Query{Text: "H₂O", Limit: 10}, "1")
}

func TestSQLiteDelete(t *testing.T) { assertDeleteRemoves(t, newSQLiteFTS(t)) }

func TestSQLiteRankOrder(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx,
		Document{ID: "frequent", Text: "pagination pagination pagination details overview"},
		Document{ID: "sparse", Text: "pagination overview and summary notes"},
	)
	res := mustSearch(t, idx, Query{Text: "pagination"})
	if len(res) != 2 || res[0].Document.ID != "frequent" || res[0].Score <= res[1].Score {
		t.Fatalf("unexpected rank order/scores: %+v", res)
	}
}

func TestSQLiteTypeFilter(t *testing.T)             { assertTypeFilter(t, newSQLiteFTS(t)) }
func TestSQLiteFieldEqualsTenantScope(t *testing.T) { assertTenantFieldEquals(t, newSQLiteFTS(t)) }
func TestSQLitePrefixMatch(t *testing.T)            { assertPrefixMatch(t, newSQLiteFTS(t)) }
func TestSQLiteEmptyQuery(t *testing.T)             { assertEmptyQueryBehavior(t, newSQLiteFTS(t)) }
func TestSQLiteLimitOffset(t *testing.T)            { assertLimitOffset(t, newSQLiteFTS(t)) }
func TestSQLitePaginationBoundsClamped(t *testing.T) {
	assertPaginationBoundsClamped(t, newSQLiteFTS(t))
}
func TestSQLiteFieldEqualsMultiPair(t *testing.T) {
	assertFieldEqualsMultiPair(t, newSQLiteFTS(t), "gofastr doc", "gofastr")
}
func TestSQLiteApostropheQueryMatches(t *testing.T) { assertApostropheQueryMatches(t, newSQLiteFTS(t)) }

func TestSQLiteFieldEqualsStringOnly(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Text: "hello world", Fields: map[string]any{"count": 42}})
	assertZeroHits(t, idx, Query{Text: "hello", FieldEquals: map[string]string{"count": "42"}})
	mustIndex(t, idx, Document{ID: "2", Text: "hello world", Fields: map[string]any{"count": "42"}})
	assertSingleID(t, idx, Query{Text: "hello", FieldEquals: map[string]string{"count": "42"}}, "2")
}

func TestSQLiteFieldEqualsSkipsJSONText(t *testing.T) {
	idx := newSQLiteFTS(t)
	for id, v := range map[string]any{"arr": []string{"acme"}, "obj": map[string]any{"a": 1}} {
		mustIndex(t, idx, Document{ID: id, Text: "hello", Fields: map[string]any{"tenant": v}})
	}
	for _, want := range []string{`["acme"]`, `{"a":1}`} {
		fe := map[string]string{"tenant": want}
		assertZeroHits(t, idx, Query{Text: "hello", FieldEquals: fe})
		assertZeroHits(t, idx, Query{FieldEquals: fe})
	}
}

func TestSQLiteAdversarialQuery(t *testing.T) {
	var docs []Document
	for i := range 3 {
		docs = append(docs, Document{ID: fmt.Sprintf("safe-%d", i), Text: fmt.Sprintf("benign document number %d about gofastr", i)})
	}
	hostile := []string{
		"'; DROP TABLE x; --", "a AND b OR c NOT d NEAR e", "); DROP SCHEMA public;--",
		"$$ || $$", "%' OR '1'='1", "col:value AND (secret)",
	}
	assertAdversarialQueries(t, newSQLiteFTS(t), docs, hostile)
}

func TestSQLiteStemming(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "the cats are running fast"})
	assertSingleID(t, idx, Query{Text: "cat"}, "1")
}

func TestSQLiteHyphenatedQueryTerm(t *testing.T) {
	idx := newSQLiteFTS(t)
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "the load-balancer restarted"})
	assertSingleID(t, idx, Query{Text: "load-balancer"}, "1")
}

func TestSQLiteHostileTableNameRejected(t *testing.T) {
	db := sqltest.OpenMemory(t)
	for _, name := range []string{`foo; DROP TABLE x; --`, `foo" OR 1=1`, `foo'`, `foo bar`, `foo--`, `1foo`} {
		if _, err := NewSQLiteFTS(db, SQLiteFTSConfig{Table: name}); err == nil {
			t.Fatalf("hostile table name %q was accepted", name)
		}
	}
}

func TestSQLiteNilDBRejected(t *testing.T) {
	if _, err := NewSQLiteFTS(nil, SQLiteFTSConfig{}); err == nil {
		t.Fatal("nil db should be rejected")
	}
}

func assertBoundFieldKey(t *testing.T, k string) {
	t.Helper()
	backends := []Backend{newSQLiteFTS(t), NewMemory()}
	docs := []Document{
		{ID: "keyed", Text: "hello world", Fields: map[string]any{k: "acme"}},
		{ID: "plain", Text: "hello world", Fields: map[string]any{"tenant": "acme"}},
	}
	for _, b := range backends {
		mustIndex(t, b, docs...)
		for _, text := range []string{"hello", ""} {
			assertSingleID(t, b, Query{Text: text, FieldEquals: map[string]string{k: "acme"}}, "keyed")
			assertZeroHits(t, b, Query{Text: text, FieldEquals: map[string]string{k: "other"}})
		}
	}
}

func TestSQLiteFieldEqualsKeyIsBound(t *testing.T) {
	keys := []string{
		"tenant-id", "tenant.x", `tenant" OR 1=1 --`, `tenant']; DROP TABLE x;--`,
		`tenant" --`, `tenant OR '1'='1`, "", "ten ant",
	}
	for _, k := range keys {
		assertBoundFieldKey(t, k)
	}
}

func TestSQLiteAttachedSchemaTableBoots(t *testing.T) {
	db := openSQLiteFTSDB(t)
	for _, stmt := range []string{
		`ATTACH DATABASE ':memory:' AS aux`,
		`CREATE VIRTUAL TABLE aux.docs USING fts5(id UNINDEXED, type UNINDEXED, fields UNINDEXED, text, tokenize='porter unicode61')`,
		`INSERT INTO aux.docs (id, type, fields, text) VALUES ('old', 't', NULL, 'gopher burrow')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	idx := openSQLiteFTSTable(t, db, "aux.docs")
	mustIndex(t, idx, Document{ID: "new", Type: "t", Owner: "u1", Text: "gopher den"})
	idx = openSQLiteFTSTable(t, db, "aux.docs")
	res := mustSearch(t, idx, Query{Text: "gopher"})
	if len(res) != 2 {
		t.Fatalf("search found %d docs, want 2: %+v", len(res), res)
	}
	for _, r := range res {
		if r.Document.ID == "new" && r.Document.Owner != "u1" {
			t.Fatalf("new owner = %q after reboot, want u1", r.Document.Owner)
		}
	}
	var mainTables int
	if err := db.QueryRow(`SELECT count(*) FROM main.sqlite_master WHERE name LIKE 'docs%'`).Scan(&mainTables); err != nil {
		t.Fatal(err)
	}
	if mainTables != 0 {
		t.Fatalf("%d docs tables landed in main, want 0", mainTables)
	}
}

func TestSQLiteCaseVariantKeepsPrefixIndex(t *testing.T) {
	db := openSQLiteFTSDB(t)
	first := openSQLiteFTSTable(t, db, "docs")
	mustIndex(t, first,
		Document{ID: "a", Type: "t", Text: "gopher burrow"},
		Document{ID: "b", Type: "t", Text: "cat nap"},
		Document{ID: "c", Type: "t", Text: "dog walk"},
	)
	totals := func() string {
		t.Helper()
		var b []byte
		if err := db.QueryRow(`SELECT block FROM docs_prefix_data WHERE id = 1`).Scan(&b); err != nil {
			t.Fatalf("read prefix totals: %v", err)
		}
		return fmt.Sprintf("%x", b)
	}
	before, want := assertSingleID(t, first, Query{Text: "goph"}, "a")[0].Score, totals()
	again := openSQLiteFTSTable(t, db, "Docs")
	if got := totals(); got != want {
		t.Errorf("prefix index totals = %s, want %s", got, want)
	}
	if got := assertSingleID(t, again, Query{Text: "goph"}, "a")[0].Score; got != before {
		t.Errorf("score after reopening as Docs = %v, want %v", got, before)
	}
}
