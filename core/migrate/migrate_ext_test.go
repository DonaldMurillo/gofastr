package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	migrate "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func typoFile(downDirective string) string {
	return "-- +migrate Version 2\n-- +migrate Name seed_admin\n-- +migrate Up\n" +
		"INSERT INTO settings (k, v) VALUES ('admin', 'on');\n" +
		downDirective + "\nDELETE FROM settings;\n"
}

func settingsMigrator(t *testing.T, db *sql.DB, d migrate.Dialect) *migrate.Migrator {
	t.Helper()
	m := migrate.New(db, migrate.WithDialect(d))
	if err := m.Register(migrate.Migration{Version: 1, Name: "settings",
		Up:   "CREATE TABLE settings (k TEXT PRIMARY KEY, v TEXT); INSERT INTO settings (k, v) VALUES ('site', 'up')",
		Down: "DROP TABLE settings"}); err != nil {
		t.Fatal(err)
	}
	return m
}

func assertTypoRefused(t *testing.T, db *sql.DB, d migrate.Dialect, typo string) {
	t.Helper()
	m := settingsMigrator(t, db, d)
	if regErr := m.RegisterFromReader(strings.NewReader(typoFile(typo))); regErr != nil {
		if !strings.Contains(regErr.Error(), "directive") {
			t.Fatalf("refusal does not name directive: %v", regErr)
		}
		return
	}
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	var n int
	_ = db.QueryRow("SELECT COUNT(*) FROM settings").Scan(&n)
	t.Fatalf("%q was not refused; settings rows=%d", typo, n)
}

func TestMisspelledDirectiveRefused(t *testing.T) {
	dbs := map[string]func(t *testing.T) (*sql.DB, migrate.Dialect){
		"sqlite":   func(t *testing.T) (*sql.DB, migrate.Dialect) { return sqltest.OpenMemory(t), migrate.DialectSQLite },
		"postgres": func(t *testing.T) (*sql.DB, migrate.Dialect) { return pgtest.DB(t), migrate.DialectPostgres },
	}
	for _, typo := range []string{"-- +migrate down", "-- +migrate DOWN", "--+migrate Down", "-- +Migrate Down", "--  +migrate Down", "-- +migrate Rollback"} {
		for engine, open := range dbs {
			t.Run(engine+"/"+typo, func(t *testing.T) {
				db, d := open(t)
				assertTypoRefused(t, db, d, typo)
			})
		}
	}
}

func TestKnownDirectivesStillParse(t *testing.T) {
	file := "-- +migrate Version 3\n-- +migrate Name   ok\n-- +migrate NoTransaction\n  -- +migrate Up  \nCREATE INDEX x ON t (a);\n-- +migrate   Down\nDROP INDEX x;\n"
	if err := migrate.New(nil, migrate.WithDialect(migrate.DialectSQLite)).RegisterFromReader(strings.NewReader(file)); err != nil {
		t.Fatalf("valid directives refused: %v", err)
	}
}

func TestPG_LockReleasedAfterAbortedNoTxMigration(t *testing.T) {
	db := pgtest.DB(t)
	m := pgMigrator(t, db)
	if err := m.Register(migrate.Migration{Version: 1, Name: "aborts", NoTransaction: true,
		Up: "BEGIN; SELECT 1/0; COMMIT", Down: "SELECT 1"}); err != nil {
		t.Fatal(err)
	}
	if m.Up(context.Background()) == nil {
		t.Fatal("failing migration applied")
	}
	other := pgtest.DB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := migrate.WithAdvisoryLock(ctx, other, migrate.DialectPostgres, func(*sql.Conn) error { return nil }); err != nil {
		t.Fatalf("another replica could not take lock: %v", err)
	}
	if err := m.Up(context.Background()); !errors.Is(err, migrate.ErrDirty) {
		t.Fatalf("second run = %v, want ErrDirty", err)
	}
}
