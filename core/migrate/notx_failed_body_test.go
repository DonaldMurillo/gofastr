package migrate

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

// failingRebuild is a SQLite rebuild written by hand, with a statement that
// fails inside its transaction.
const failingRebuild = "PRAGMA foreign_keys=OFF; PRAGMA legacy_alter_table=ON; BEGIN; CREATE TABLE half (id INTEGER); INSERT INTO nowhere VALUES (1); " +
	"COMMIT; PRAGMA legacy_alter_table=OFF; PRAGMA foreign_keys=ON"

// A statement that failed inside a transaction the migration opened itself
// sent the connection back to the pool with that transaction open and foreign
// keys off: the migration lock's release was part of it, so the next run
// waited out the lease, and every other connection was refused with "database
// is locked".
func TestFailedNoTxBodyLeavesTheConnectionClean(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		mig Migration
		run func(*Migrator) error
	}{
		"up":   {Migration{Up: failingRebuild}, func(m *Migrator) error { return m.Up(ctx) }},
		"down": {Migration{Up: "SELECT 1", Down: failingRebuild}, func(m *Migrator) error { return errors.Join(m.Up(ctx), m.Down(ctx, 1)) }},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "app.db")
			db, other := openSQLiteFile(t, path), openSQLiteFile(t, path)
			db.SetMaxOpenConns(1)
			mustExec(t, db, "PRAGMA foreign_keys=ON")
			c.mig.Version, c.mig.NoTransaction = 1, true
			m := New(db, WithDialect(DialectSQLite))
			if err := m.Register(c.mig); err != nil {
				t.Fatal(err)
			}
			if err := c.run(m); err == nil {
				t.Fatal("the failing migration applied")
			}
			mustExec(t, other, "CREATE TABLE free (id INTEGER)")
			if at, held := leaseExpiry(t, other, "_gofastr_migrate_lock"); held {
				t.Errorf("the migration lock is still held, until %d", at)
			}
			wantCleanConnection(t, db)
			if err := m.Up(ctx); !errors.Is(err, ErrDirty) {
				t.Errorf("second run = %v, want ErrDirty", err)
			}
		})
	}
}

// Without the settings, a failed body could not be undone.
func TestNoTxBodyNeedsTheSettingsItMayChange(t *testing.T) {
	for _, unreadable := range []string{"foreign_keys", "legacy_alter_table"} {
		m, mock := newTestMigratorWithDialect(t, DialectSQLite)
		fail := errors.New("disk I/O error")
		if unreadable == "legacy_alter_table" {
			mock.ExpectQuery("PRAGMA foreign_keys").WillReturnRows(sqlmock.NewRows([]string{"on"}).AddRow(1))
		}
		mock.ExpectQuery("PRAGMA " + unreadable).WillReturnError(fail)
		conn, err := m.db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if err := m.execNoTx(context.Background(), conn, failingRebuild); !errors.Is(err, fail) || !strings.Contains(err.Error(), unreadable) {
			t.Errorf("with %s unreadable = %v, want the read's error, naming it, before the body runs", unreadable, err)
		}
	}
}

func mustExec(t *testing.T, db *sql.DB, stmt string) {
	t.Helper()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

func wantCleanConnection(t *testing.T, db *sql.DB) {
	t.Helper()
	var enforced, legacy, half int
	if err := db.QueryRow("SELECT foreign_keys, legacy_alter_table, (SELECT COUNT(*) FROM sqlite_master WHERE name = 'half') "+
		"FROM pragma_foreign_keys, pragma_legacy_alter_table").Scan(&enforced, &legacy, &half); err != nil {
		t.Fatal(err)
	}
	if enforced != 1 || legacy != 0 || half != 0 {
		t.Errorf("after the failed run foreign_keys = %d, legacy_alter_table = %d, tables half = %d, want 1, 0 and 0", enforced, legacy, half)
	}
}
