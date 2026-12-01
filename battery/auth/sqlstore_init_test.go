package auth

import (
	"database/sql"
	"strings"
	"testing"
)

// Both SQL machine-identity stores open through initSQLStore: a nil db
// names the constructor, an unsafe table names the store kind, no option
// keeps the default table and a table option is the one created.
func TestSQLMachineStoresShareInit(t *testing.T) {
	for _, tc := range []struct {
		ctor, kind, def string
		open            func(db *sql.DB, table string) error
	}{
		{"NewSQLAPITokenStore", "api-token", "auth_api_tokens", func(db *sql.DB, table string) error {
			var err error
			if table == "" {
				_, err = NewSQLAPITokenStore(db)
			} else {
				_, err = NewSQLAPITokenStore(db, WithAPITokenTable(table))
			}
			return err
		}},
		{"NewSQLServiceAccountStore", "service-account", "auth_service_accounts", func(db *sql.DB, table string) error {
			var err error
			if table == "" {
				_, err = NewSQLServiceAccountStore(db)
			} else {
				_, err = NewSQLServiceAccountStore(db, WithServiceAccountTable(table))
			}
			return err
		}},
	} {
		t.Run(tc.ctor, func(t *testing.T) {
			if err := tc.open(nil, ""); err == nil || err.Error() != "auth: "+tc.ctor+": db is nil" {
				t.Fatalf("nil db: %v", err)
			}
			db, err := sql.Open("sqlite3", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := tc.open(db, "bad;table"); err == nil || !strings.HasPrefix(err.Error(), "auth: "+tc.kind+" table \"bad;table\":") {
				t.Fatalf("unsafe table: %v", err)
			}
			for _, table := range []string{"", "custom_" + strings.ReplaceAll(tc.kind, "-", "_")} {
				if err := tc.open(db, table); err != nil {
					t.Fatalf("open %q: %v", table, err)
				}
				want := table
				if want == "" {
					want = tc.def
				}
				var n int
				if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, want).Scan(&n); err != nil || n != 1 {
					t.Fatalf("table %q: count %d, %v", want, n, err)
				}
			}
		})
	}
}
