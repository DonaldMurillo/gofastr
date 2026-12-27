package migrate

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/query"
)

func TestPGDropUniqueCutsLongColumnName(t *testing.T) {
	longCol := "Col_" + strings.Repeat("a", 70)
	cut := pgIdentCut(strings.ToLower(longCol))
	if len(cut) != query.MaxIdentBytes {
		t.Fatalf("cut len = %d, want %d", len(cut), query.MaxIdentBytes)
	}
	for name, sql := range map[string]string{
		"dropUniqueConstraintSQL":    dropUniqueConstraintSQL("items", longCol, longCol),
		"dropSingleColumnUniquesSQL": dropSingleColumnUniquesSQL("items", longCol),
	} {
		if !strings.Contains(sql, "'"+cut+"'") {
			t.Errorf("%s did not cut column name to 63 bytes:\n%s", name, sql)
		}
		if strings.Contains(sql, strings.ToLower(longCol)) {
			t.Errorf("%s kept uncut >63-byte column name:\n%s", name, sql)
		}
	}
}

func TestSQLiteQualifiedKeywordSchemaQuoted(t *testing.T) {
	if got, want := sqliteRebuildTable("order.items"), `"order".items__rebuild`; got != want {
		t.Errorf("sqliteRebuildTable = %q, want %q", got, want)
	}
	if got, want := sqliteMaster("order.items"), `"order".sqlite_master`; got != want {
		t.Errorf("sqliteMaster = %q, want %q", got, want)
	}
	if got, want := sqliteMaster("items"), "sqlite_master"; got != want {
		t.Errorf("sqliteMaster unqualified = %q, want %q", got, want)
	}
}
