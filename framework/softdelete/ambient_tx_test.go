package softdelete

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	fwdb "github.com/DonaldMurillo/gofastr/framework/db"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// The helpers run on the transaction ctx carries, so a rollback undoes
// them. They ran on the pool: the write committed on its own past the
// caller's rollback, and on a one-connection pool waited on the
// transaction until the deadline.
func TestHelpersJoinAmbientTx(t *testing.T) {
	conn := sqltest.OpenMemory(t)
	if _, err := conn.Exec(`CREATE TABLE notes (id TEXT PRIMARY KEY, deleted_at TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO notes (id) VALUES ('live'), ('gone')`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`UPDATE notes SET deleted_at = CURRENT_TIMESTAMP WHERE id = 'gone'`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.Begin()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(fwdb.WithTx(context.Background(), tx), 2*time.Second)
	defer cancel()
	for name, run := range map[string]func() error{
		"SoftDelete":  func() error { return SoftDelete(ctx, conn, "notes", "live") },
		"Restore":     func() error { return Restore(ctx, conn, "notes", "gone") },
		"ForceDelete": func() error { return ForceDelete(ctx, conn, "notes", "gone") },
	} {
		if err := run(); err != nil {
			t.Errorf("%s in a transaction: %v", name, err)
		}
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var live, gone int
	if err := conn.QueryRow(`SELECT
		COUNT(CASE WHEN id = 'live' AND deleted_at IS NULL THEN 1 END),
		COUNT(CASE WHEN id = 'gone' AND deleted_at IS NOT NULL THEN 1 END) FROM notes`).Scan(&live, &gone); err != nil {
		t.Fatal(err)
	}
	if live != 1 || gone != 1 {
		t.Errorf("after rollback live=%d gone=%d, want both rows as before", live, gone)
	}
}

// AutoMigrate writes its DDL unquoted, so Postgres stores a declared table
// "Widgets" as widgets. SoftDelete and Restore name the declared table and
// must reach the folded one.
func TestMixedCaseSoftDeleteRestore(t *testing.T) {
	run := func(t *testing.T, db *sql.DB) {
		ent := entity.Define("Widgets", entity.EntityConfig{
			Table:  "Widgets",
			Fields: []schema.Field{{Name: "Title", Type: schema.String}},
			Scope:  &entity.ScopeConfig{SoftDelete: true},
		}.WithTimestamps(false))
		if err := migrate.MigrateEntity(db, ent); err != nil {
			t.Fatalf("MigrateEntity: %v", err)
		}
		if _, err := db.Exec(`INSERT INTO Widgets (id, Title) VALUES ('w1', 'a')`); err != nil {
			t.Fatalf("seed: %v", err)
		}
		deleted := func() bool {
			t.Helper()
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM Widgets WHERE deleted_at IS NOT NULL`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n == 1
		}
		ctx := context.Background()
		if err := SoftDelete(ctx, db, "Widgets", "w1"); err != nil || !deleted() {
			t.Fatalf("SoftDelete on a mixed-case table: err=%v deleted=%v", err, deleted())
		}
		if err := Restore(ctx, db, "Widgets", "w1"); err != nil || deleted() {
			t.Fatalf("Restore on a mixed-case table: err=%v deleted=%v", err, deleted())
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		db := sqltest.OpenMemory(t)
		run(t, db)
	})
	t.Run("postgres", func(t *testing.T) { run(t, pgtest.DB(t)) })
}

func notesDB(t *testing.T) *sql.DB {
	t.Helper()
	return seedNotes(t, sqltest.OpenMemory(t))
}

func seedNotes(t *testing.T, conn *sql.DB) *sql.DB {
	t.Helper()
	if _, err := conn.Exec(`CREATE TABLE notes (id TEXT PRIMARY KEY, deleted_at TIMESTAMP); INSERT INTO notes (id) VALUES ('a'), ('b')`); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestHelpersWriteOnlyTheNamedRow(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { checkNamedRow(t, notesDB(t)) })
	t.Run("positional", func(t *testing.T) { checkNamedRow(t, seedNotes(t, sqltest.OpenPositional(t))) })
}

func checkNamedRow(t *testing.T, conn *sql.DB) {
	t.Helper()
	ctx := context.Background()
	state := func() (deletedA, deletedB bool, rows int) {
		if err := conn.QueryRow(`SELECT COUNT(CASE WHEN id='a' AND deleted_at IS NOT NULL THEN 1 END), COUNT(CASE WHEN id='b' AND deleted_at IS NOT NULL THEN 1 END), COUNT(*) FROM notes`).Scan(&deletedA, &deletedB, &rows); err != nil {
			t.Fatal(err)
		}
		return
	}
	if err := SoftDelete(ctx, conn, "notes", "a"); err != nil {
		t.Fatal(err)
	}
	var rawDeletedAt string
	if err := conn.QueryRow(`SELECT deleted_at || '' FROM notes WHERE id='a'`).Scan(&rawDeletedAt); err != nil {
		t.Fatal(err)
	}
	parsed, err := time.Parse(schema.TimestampLayout, rawDeletedAt)
	if err != nil || schema.FormatTimestamp(parsed) != rawDeletedAt {
		t.Fatalf("SoftDelete wrote deleted_at=%q, want canonical UTC TimestampLayout (%s): %v", rawDeletedAt, schema.TimestampLayout, err)
	}
	if a, b, n := state(); !a || b || n != 2 {
		t.Fatalf("after SoftDelete(a): a=%v b=%v rows=%d, want only a stamped and both kept", a, b, n)
	}
	if err := Restore(ctx, conn, "notes", "a"); err != nil {
		t.Fatal(err)
	}
	if a, _, _ := state(); a {
		t.Fatal("Restore left deleted_at set")
	}
	if err := ForceDelete(ctx, conn, "notes", "a"); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := conn.QueryRow(`SELECT id FROM notes`).Scan(&left); err != nil || left != "b" {
		t.Fatalf("after ForceDelete(a): surviving row = %q, %v; want b alone", left, err)
	}
}

func TestHelpersRefuseAnUnsafeTable(t *testing.T) {
	conn := notesDB(t)
	if _, err := conn.Exec(`CREATE TABLE "odd name" (id TEXT PRIMARY KEY, deleted_at TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func() error{
		"SoftDelete":  func() error { return SoftDelete(context.Background(), conn, "odd name", "a") },
		"Restore":     func() error { return Restore(context.Background(), conn, "odd name", "a") },
		"ForceDelete": func() error { return ForceDelete(context.Background(), conn, "odd name", "a") },
	} {
		if err := run(); err == nil {
			t.Errorf("%s accepted an unsafe table name", name)
		}
	}
}

func TestTrashedFlagAndFilter(t *testing.T) {
	if !WithTrashed(httptest.NewRequest("GET", "/?trashed=true", nil)) || WithTrashed(httptest.NewRequest("GET", "/?trashed=1", nil)) {
		t.Fatal("WithTrashed must be true for trashed=true only")
	}
	for show, want := range map[bool]bool{false: true, true: false} {
		qb := query.Select("id").From("notes")
		ApplySoftDeleteFilter(qb, show)
		if sqlStr, _ := qb.Build(); strings.Contains(sqlStr, "deleted_at IS NULL") != want {
			t.Errorf("showTrashed=%v built %q", show, sqlStr)
		}
	}
	ent := &entity.Entity{Config: entity.EntityConfig{Scope: &entity.ScopeConfig{}}}
	if !WithSoftDelete(ent).Config.Scope.SoftDelete {
		t.Fatal("WithSoftDelete did not set Scope.SoftDelete")
	}
}

func TestWithSoftDeleteOnAnEntityWithoutScope(t *testing.T) {
	ent := WithSoftDelete(&entity.Entity{Config: entity.EntityConfig{Name: "notes"}})
	if ent.Config.Scope == nil || !ent.Config.Scope.SoftDelete {
		t.Fatal("WithSoftDelete did not create the scope it sets")
	}
	if fields := ent.GetFields(); len(fields) != 1 || fields[0].Name != "deleted_at" {
		t.Fatalf("WithSoftDelete added unexpected fields: %v", ent.Schema().Names())
	}
}

func TestWithSoftDeletePreservesDeclaredColumn(t *testing.T) {
	ent := entity.Define("notes", entity.EntityConfig{Fields: []schema.Field{
		{Name: "Deleted_At", Type: schema.Timestamp, ReadOnly: true, WireName: "removedAt"},
	}}.WithTimestamps(false))
	WithSoftDelete(ent)
	if f, ok := ent.Schema().FieldByName("Deleted_At"); !ok || f.WireName != "removedAt" || f.Hidden {
		t.Fatalf("WithSoftDelete changed the declared field: %+v", f)
	}
	if err := migrate.MigrateEntity(sqltest.OpenMemory(t), ent); err != nil {
		t.Fatal(err)
	}
}

func TestWithSoftDeleteMigratesDeletedAt(t *testing.T) {
	conn := sqltest.OpenMemory(t)
	ent := entity.Define("notes", entity.EntityConfig{}.WithTimestamps(false))
	WithSoftDelete(ent)
	if err := migrate.MigrateEntity(conn, ent); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO notes (id) VALUES ('a')`); err != nil {
		t.Fatal(err)
	}
	if err := SoftDelete(t.Context(), conn, ent.GetTable(), "a"); err != nil {
		t.Fatal(err)
	}
	var deleted bool
	if err := conn.QueryRow(`SELECT deleted_at IS NOT NULL FROM notes WHERE id='a'`).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("after SoftDelete, deleted=%v, err=%v", deleted, err)
	}
}
