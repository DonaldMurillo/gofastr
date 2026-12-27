package search

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
)

// A schema-qualified search table whose GIN indexes and tsv_prefix trigger an
// earlier release named by cutting the whole schema.table+suffix string keeps
// one pair of indexes and one trigger after the upgrade.
func TestPostgresSchemaQualifiedUpgradeKeepsOneIndexPairAndTrigger(t *testing.T) {
	db := openSearchPG(t)
	ctx := context.Background()
	schema := fmt.Sprintf("lgy%09d", time.Now().UnixNano()%1_000_000_000)
	if _, err := db.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA " + schema + " CASCADE") })
	base := "t" + strings.Repeat("z", 44)
	table := schema + "." + base

	old, err := NewPostgres(db, PostgresConfig{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	if err := old.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	renameSearchObjectsToLegacy(t, db, old, schema)

	upgraded, err := NewPostgres(db, PostgresConfig{Table: table})
	if err != nil {
		t.Fatal(err)
	}
	if err := upgraded.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	var gin, triggers int
	if err := db.QueryRow(`SELECT count(*) FROM pg_indexes
		WHERE schemaname = $1 AND tablename = $2 AND indexdef LIKE '%USING gin%'`, schema, base).Scan(&gin); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pg_trigger
		WHERE tgrelid = to_regclass($1) AND NOT tgisinternal`, upgraded.quotedTable).Scan(&triggers); err != nil {
		t.Fatal(err)
	}
	if gin != 2 || triggers != 1 {
		t.Fatalf("after upgrade: %d GIN indexes and %d triggers, want 2 and 1", gin, triggers)
	}
}

// renameSearchObjectsToLegacy gives old's GIN indexes and tsv_prefix trigger
// the names a release before the schema-aware names created.
func renameSearchObjectsToLegacy(t *testing.T, db *sql.DB, old *PostgresSearch, schema string) {
	t.Helper()
	qs := query.QuoteFolded(schema)
	for cur, legacy := range map[string]string{
		old.quotedIndex: query.QuoteIndexName(legacyPgTsvIndexName(old.table)),
		old.prefixIndex: query.QuoteIndexName(legacyPgRelName(old.table, "_tsv_prefix_idx")),
	} {
		if cur == legacy {
			t.Fatalf("fixture does not reach a renamed index: %s", cur)
		}
		if _, err := db.Exec(fmt.Sprintf("ALTER INDEX %s.%s RENAME TO %s", qs, cur, legacy)); err != nil {
			t.Fatal(err)
		}
	}
	legacyTrg := storedTriggerName(legacyPgName(old.table + "_tsv_prefix"))
	if legacyTrg == old.prefixTrg {
		t.Fatal("fixture does not reach a renamed trigger")
	}
	if _, err := db.Exec(fmt.Sprintf("ALTER TRIGGER %s ON %s RENAME TO %s",
		query.QuoteIndexName(old.prefixTrg), old.quotedTable, query.QuoteIndexName(legacyTrg))); err != nil {
		t.Fatal(err)
	}
}

// Postgres stores a table under the first 63 bytes of its name, and CREATE
// INDEX IF NOT EXISTS skips an index whose name any relation already has.
func TestTsvIndexNameNeverEqualsTheStoredTableName(t *testing.T) {
	for n := 50; n <= 80; n++ {
		base := strings.Repeat("x", n)
		for _, table := range []string{base, "tenant." + base} {
			_, index := splitPGIdent(pgTsvIndexName(table))
			if index == base[:min(n, 63)] || len(index) > 63 {
				t.Errorf("%d-byte table %q: index name %q collides or is too long", n, table, index)
			}
		}
	}
}
