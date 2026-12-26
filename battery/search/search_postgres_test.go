package search

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	_ "github.com/lib/pq"
)

func openSearchPG(t *testing.T) *sql.DB {
	t.Helper()
	return pgtest.DB(t)
}

func openPostgresSearch(t *testing.T, db *sql.DB, cfg PostgresConfig) *PostgresSearch {
	t.Helper()
	idx, err := NewPostgres(db, cfg)
	if err != nil {
		t.Fatalf("NewPostgres: %v", err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	return idx
}

func newSearchIndex(t *testing.T, weightedFields map[string]byte) *PostgresSearch {
	t.Helper()
	return openPostgresSearch(t, openSearchPG(t), PostgresConfig{WeightedFields: weightedFields})
}

func newLazyPG(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("postgres", "host=127.0.0.1 port=1 dbname=unused connect_timeout=1 sslmode=disable")
	if err != nil {
		t.Fatalf("open lazy db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestBuildTsQuery(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"empty", "", ""},
		{"whitespace only", "   \t\n ", ""},
		{"single term prefixes last", "pagination", "pagination:*"},
		{"two terms and joined", "hello world", "hello & world:*"},
		{"prefix only on last term", "a b c", "a & b & c:*"},
		{"drops operators and punctuation", "a & b | c", "a & b & c:*"},
		{"strips tsquery metachars", ":* ! ( )", ""},
		{"sql injection attempt", "'; DROP TABLE x; --", "drop & table & x:*"},
		{"parens payload matches nothing-everything", "a & b | c :* ! (", "a & b & c:*"},
		{"dedupes repeated", "go go go", "go:*"},
		{"dedupes case-insensitive", "Go go GO", "go:*"},
		{"hyphen term kept internal", "e-commerce", "e-commerce:*"},
		{"leading trailing hyphens trimmed", "--foo--", "foo:*"},
		{"pure punctuation dropped", "---", ""},
		{"underscore kept", "foo_bar baz", "foo_bar & baz:*"},
		{"unicode letters kept", "café résumé", "café & résumé:*"},
		{"apostrophe splits", "won't", "won & t:*"},
		{"curly apostrophe splits", "won’t", "won & t:*"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := buildTsQuery(tc.in); got != tc.want {
				t.Fatalf("buildTsQuery(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestBuildTsQueryBounded(t *testing.T) {
	assertBoundedQueryBuilder(t, buildTsQuery, func(s string) int { return strings.Count(s, "&") + 1 }, ":*")
}

func TestPostgresFieldsKeepBigIntegers(t *testing.T) {
	idx := newSearchIndex(t, nil)
	mustIndex(t, idx, Document{
		ID: "1", Type: "orders", Text: "gofastr order",
		Fields: map[string]any{"external_id": int64(9007199254740993), "qty": 2},
	})
	res := assertSingleID(t, idx, Query{Text: "gofastr", Limit: 10}, "1")
	if got := fmt.Sprint(res[0].Document.Fields["external_id"]); got != "9007199254740993" {
		t.Errorf("external_id = %s, want 9007199254740993", got)
	}
	if q := res[0].Document.Fields["qty"]; q != float64(2) {
		t.Errorf("qty = %T %v, want float64 2", q, q)
	}
}

func TestPostgresEnsureSchemaIdempotent(t *testing.T) {
	if err := newSearchIndex(t, nil).EnsureSchema(context.Background()); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
}

func TestPostgresIndexSearchRoundTrip(t *testing.T) {
	assertIndexSearchRoundTrip(t, newSearchIndex(t, nil))
}
func TestPostgresDelete(t *testing.T)     { assertDeleteRemoves(t, newSearchIndex(t, nil)) }
func TestPostgresTypeFilter(t *testing.T) { assertTypeFilter(t, newSearchIndex(t, nil)) }
func TestPostgresFieldEqualsTenantScope(t *testing.T) {
	assertTenantFieldEquals(t, newSearchIndex(t, nil))
}
func TestPostgresPrefixMatch(t *testing.T) { assertPrefixMatch(t, newSearchIndex(t, nil)) }
func TestPostgresEmptyQuery(t *testing.T)  { assertEmptyQueryBehavior(t, newSearchIndex(t, nil)) }
func TestPostgresLimitOffset(t *testing.T) { assertLimitOffset(t, newSearchIndex(t, nil)) }
func TestPostgresApostropheQueryMatches(t *testing.T) {
	assertApostropheQueryMatches(t, newSearchIndex(t, nil))
}

func TestPostgresRankingWeightAOverC(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'C'})
	mustIndex(t, idx,
		Document{ID: "body", Text: "pagination pagination pagination details", Fields: map[string]any{"title": "general notes"}},
		Document{ID: "title", Text: "general overview and summary", Fields: map[string]any{"title": "pagination guide"}},
	)
	res := mustSearch(t, idx, Query{Text: "pagination"})
	if len(res) != 2 || res[0].Document.ID != "body" || res[0].Score <= res[1].Score {
		t.Fatalf("unexpected weight ranking: %+v", res)
	}
}

func TestPostgresWeightedFieldMatches(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'B'})
	mustIndex(t, idx, Document{ID: "1", Text: "completely different body text here", Fields: map[string]any{"title": "advanced pagination techniques"}})
	assertSingleID(t, idx, Query{Text: "pagination"}, "1")
}

func TestPostgresWeightedFieldNonStringFailsIndex(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'B'})
	err := idx.Index(context.Background(), Document{ID: "1", Text: "body", Fields: map[string]any{"title": 42}})
	if err == nil || !strings.Contains(err.Error(), "title") {
		t.Fatalf("err = %v, want refusal naming title", err)
	}
}

func TestPostgresWeightedNonStringRefused(t *testing.T) {
	idx := newSearchIndex(t, map[string]byte{"title": 'B'})
	if err := idx.Index(context.Background(), Document{ID: "1", Text: "body", Fields: map[string]any{"title": 42}}); err == nil {
		t.Fatal("Index accepted a non-string value for a weighted field")
	}
}

func TestPostgresAdversarialQuery(t *testing.T) {
	var docs []Document
	for i, n := range []string{"one", "two", "three"} {
		docs = append(docs, Document{ID: fmt.Sprintf("safe-%d", i), Text: fmt.Sprintf("benign document number %s about gofastr", n)})
	}
	hostile := []string{"'; DROP TABLE x; --", "a & b | c :* ! (", "); DROP SCHEMA public;--", "$$ || $$", "%' OR '1'='1"}
	assertAdversarialQueries(t, newSearchIndex(t, nil), docs, hostile)
}

func TestPostgresLanguageStemming(t *testing.T) {
	idx := openPostgresSearch(t, openSearchPG(t), PostgresConfig{Language: "spanish"})
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "el perro estaba corriendo"})
	assertSingleID(t, idx, Query{Text: "corría"}, "1")
}

func TestPostgresHyphenatedQueryTerm(t *testing.T) {
	idx := newSearchIndex(t, nil)
	mustIndex(t, idx, Document{ID: "1", Type: "posts", Text: "the load-balancer restarted"})
	assertSingleID(t, idx, Query{Text: "load-balancer"}, "1")
	assertSingleID(t, idx, Query{Text: "load-balancer restarted"}, "1")
}

func TestPostgresHostileConfigRejected(t *testing.T) {
	db := newLazyPG(t)
	hostileLangs := []string{
		"english'::regconfig; --", `english"; DROP TABLE search_documents; --`,
		"english; SELECT 1", "english --", "English", "еnglish",
		"e n g", "*simple", "simple*", "a.b",
	}
	for _, lang := range hostileLangs {
		if _, err := NewPostgres(db, PostgresConfig{Language: lang}); err == nil {
			t.Errorf("SECURITY: [search] accepted hostile Language %q", lang)
		}
	}
	for _, table := range []string{`docs; DROP TABLE users; --`, `"quoted"`, "doc tbl"} {
		if _, err := NewPostgres(db, PostgresConfig{Table: table}); err == nil {
			t.Errorf("SECURITY: [search] accepted hostile Table %q", table)
		}
	}
	for _, w := range []byte{'a', 'E'} {
		if _, err := NewPostgres(db, PostgresConfig{WeightedFields: map[string]byte{"title": w}}); err == nil {
			t.Errorf("SECURITY: [search] accepted weight %q", string(w))
		}
	}
	if _, err := NewPostgres(nil, PostgresConfig{}); err == nil {
		t.Errorf("SECURITY: [search] NewPostgres(nil) must be rejected")
	}
	for _, lang := range []string{"english", "simple", "german", "pg_catalog_english"} {
		if _, err := NewPostgres(db, PostgresConfig{Language: lang}); err != nil {
			t.Errorf("rejected legitimate language %q: %v", lang, err)
		}
	}
	if _, err := NewPostgres(db, PostgresConfig{WeightedFields: map[string]byte{"title": 'B'}}); err != nil {
		t.Errorf("rejected legitimate weight 'B': %v", err)
	}
}

func TestPostgresLongTableIndexes(t *testing.T) {
	db := openSearchPG(t)
	for _, n := range []int{16, 55, 58, 63} {
		table := "t" + strings.Repeat("x", n-1)
		openPostgresSearch(t, db, PostgresConfig{Table: table})
		var gin int
		if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%USING gin%'`, table).Scan(&gin); err != nil {
			t.Fatal(err)
		}
		if gin != 2 {
			t.Errorf("table len %d: %d GIN indexes, want 2", n, gin)
		}
	}
}

func TestPostgresKeepsReleasedTsvIndex(t *testing.T) {
	db := openSearchPG(t)
	table := "t" + strings.Repeat("y", 57)
	idx := openPostgresSearch(t, db, PostgresConfig{Table: table})
	rows, err := db.Query(`SELECT indexname FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%USING gin (tsv)'`, table)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for _, n := range names {
		if _, err := db.Exec(`DROP INDEX "` + n + `"`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`CREATE INDEX "` + table + `_tsv_idx" ON "` + table + `" USING GIN (tsv)`); err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM pg_indexes WHERE tablename = $1 AND schemaname = current_schema() AND indexdef LIKE '%USING gin (tsv)'`, table).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("%d GIN indexes on tsv, want 1", count)
	}
}

func TestPgRelNameFitsAndDiffers(t *testing.T) {
	if got := pgRelName("search_documents", "_tsv_idx"); got != "search_documents_tsv_idx" {
		t.Errorf("short name changed: %q", got)
	}
	long := strings.Repeat("x", 63)
	a, b := pgRelName(long, "_tsv_idx"), pgRelName(long, "_tsv_prefix_idx")
	if len(a) > 63 || len(b) > 63 || a == b || a == long || b == long {
		t.Errorf("long names %q, %q invalid", a, b)
	}
}

func TestPostgresCaseKeptTableRefused(t *testing.T) {
	db := openSearchPG(t)
	if _, err := db.Exec(`CREATE TABLE "Docs" (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	idx, err := NewPostgres(db, PostgresConfig{Table: "Docs"})
	if err != nil {
		t.Fatal(err)
	}
	if err := idx.EnsureSchema(context.Background()); err == nil || !strings.Contains(err.Error(), `ALTER TABLE "Docs" RENAME TO "docs"`) {
		t.Fatalf("EnsureSchema err = %v, want rename advice", err)
	}
}

func verifyPGConfiguredTable(t *testing.T, table string) {
	t.Helper()
	db, ctx := openSearchPG(t), context.Background()
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	configured, stored := table, table
	switch table {
	case "Docs":
		stored = "docs"
	case "qualified":
		configured, stored = schema+".Docs", "docs"
	}
	idx := openPostgresSearch(t, db, PostgresConfig{Table: configured})
	triggerOID := func() int64 {
		t.Helper()
		var oid int64
		if err := db.QueryRow(`SELECT t.oid FROM pg_trigger t JOIN pg_class c ON c.oid = t.tgrelid JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1 AND c.relname = $2 AND t.tgname = $3`,
			schema, stored, stored+"_tsv_prefix").Scan(&oid); err != nil {
			t.Fatalf("trigger %s_tsv_prefix on %s.%s: %v", stored, schema, stored, err)
		}
		return oid
	}
	before := triggerOID()
	if err := idx.EnsureSchema(ctx); err != nil {
		t.Fatalf("second EnsureSchema: %v", err)
	}
	if got := triggerOID(); got != before {
		t.Errorf("trigger rebuilt: %d -> %d", before, got)
	}
	var indexes int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pg_indexes WHERE schemaname = $1 AND tablename = $2 AND indexname LIKE '%tsv%'`, schema, stored).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 2 {
		t.Errorf("tsv indexes = %d, want 2", indexes)
	}
	mustIndex(t, idx, Document{ID: "a", Type: "t", Text: "gopher burrow"}, Document{ID: "a", Type: "t", Text: "gopher tunnel"})
	if res := assertSingleID(t, idx, Query{Text: "tunn"}, "a"); res[0].Document.Text != "gopher tunnel" {
		t.Errorf("search tunn = %+v", res)
	}
}

func TestPostgresConfiguredTableNames(t *testing.T) {
	for _, table := range []string{"Docs", "qualified", "excluded"} {
		t.Run(table, func(t *testing.T) { verifyPGConfiguredTable(t, table) })
	}
}
