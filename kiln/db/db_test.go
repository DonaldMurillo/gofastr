package db_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestEphemeralSQLiteCreatesUsableDB(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-test")
	if err != nil {
		t.Fatalf("EphemeralSQLite: %v", err)
	}
	defer cleanup()
	if _, err := d.Exec(`CREATE TABLE t (id INTEGER PRIMARY KEY, x TEXT)`); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO t (x) VALUES (?)`, "hi"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	var got string
	if err := d.QueryRow(`SELECT x FROM t LIMIT 1`).Scan(&got); err != nil {
		t.Fatalf("select: %v", err)
	}
	if got != "hi" {
		t.Errorf("got %q", got)
	}
}

func TestEphemeralSQLiteCleanupRemovesFile(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-cleanup")
	if err != nil {
		t.Fatalf("EphemeralSQLite: %v", err)
	}
	path := db.PathFor(d)
	if path == "" {
		t.Fatal("PathFor returned empty string")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file should exist: %v", err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected file gone, stat = %v", err)
	}
}

// TestMigrateDefersDanglingBelongsTo pins the free-order authoring contract:
// a BelongsTo whose target entity isn't registered yet must NOT fail the live
// migrate (the framework's strict AutoMigrate would reject it). Once the target
// is added, a later migrate is still clean. Before C1 the first Migrate errored
// with "BelongsTo to unknown entity", bricking the kiln rebuild.
func TestMigrateDefersDanglingBelongsTo(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-defer")
	if err != nil {
		t.Fatalf("EphemeralSQLite: %v", err)
	}
	defer cleanup()

	app := framework.NewApp(framework.WithDB(d))
	app.Entity("posts", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "title", Type: schema.String},
			{Name: "author_id", Type: schema.String},
		},
		Relations: []framework.Relation{
			{Type: framework.RelManyToOne, Name: "author", Entity: "users", ForeignKey: []string{"author_id"}},
		},
	})

	// users is absent, the dangling BelongsTo must be deferred, not fatal.
	if err := db.Migrate(d, app.Registry); err != nil {
		t.Fatalf("Migrate with dangling BelongsTo should defer, got: %v", err)
	}

	// Add the target and migrate again, now resolvable, still clean.
	app.Entity("users", framework.EntityConfig{
		Fields: []schema.Field{{Name: "email", Type: schema.String}},
	})
	if err := db.Migrate(d, app.Registry); err != nil {
		t.Fatalf("Migrate after users added: %v", err)
	}
}

// Tables that point at each other drop with foreign keys on: no drop
// order works for a cycle (2026-10-27 K10).
func TestDropAllTablesDropsACycle(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-drop-cycle")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	for _, q := range []string{
		`CREATE TABLE a (id TEXT PRIMARY KEY, b_id TEXT REFERENCES b(id))`,
		`CREATE TABLE b (id TEXT PRIMARY KEY, a_id TEXT REFERENCES a(id))`,
		`INSERT INTO a (id) VALUES ('a1')`,
		`INSERT INTO b (id, a_id) VALUES ('b1', 'a1')`,
		`UPDATE a SET b_id = 'b1' WHERE id = 'a1'`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.DropAllTables(d); err != nil {
		t.Fatalf("DropAllTables: %v", err)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("%d tables left", n)
	}
}

// A drop that fails is the caller's error.
func TestDropAllTablesReportsFailure(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-drop-err")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d.SetMaxOpenConns(1) // query_only below holds for the drop's connection
	if _, err := d.Exec(`CREATE TABLE t (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`PRAGMA query_only = ON`); err != nil {
		t.Fatal(err)
	}
	if err := db.DropAllTables(d); err == nil {
		t.Fatal("a failed drop returned nil")
	}
}

func belongsTo(entity, key string) framework.Relation {
	return framework.Relation{Type: framework.RelManyToOne, Name: key + "_of", Entity: entity, ForeignKey: []string{key}}
}

func notesRegistry(countType schema.FieldType, parents []string, relations ...framework.Relation) *framework.Registry {
	app := framework.NewApp()
	for _, p := range parents {
		app.Entity(p, framework.EntityConfig{Fields: []schema.Field{{Name: "name", Type: schema.String}}})
	}
	app.Entity("notes", framework.EntityConfig{
		Fields: []schema.Field{
			{Name: "count", Type: countType}, {Name: "author_id", Type: schema.String}, {Name: "editor_id", Type: schema.String},
		},
		Relations: relations,
	})
	return app.Registry
}

func strs(t *testing.T, d *sql.DB, q string) []string {
	t.Helper()
	rows, err := d.Query(q)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

type orphanEdit struct{ before, after *framework.Registry }

// An edit used to give a table its foreign key over a row that names no
// parent. A save that sent the row back unchanged was then refused.
func TestOrphanRowsWaitForTheirForeignKey(t *testing.T) {
	both, authors := []string{"authors", "people"}, belongsTo("authors", "author_id")
	editor := belongsTo("authors", "editor_id")
	fits := notesRegistry(schema.Float, both, authors, editor)
	for name, edit := range map[string]orphanEdit{
		"relations added": {notesRegistry(schema.String, both), notesRegistry(schema.String, both, authors, editor)},
		"relations added and a field retyped": {
			notesRegistry(schema.String, both), notesRegistry(schema.Int, both, authors, editor),
		},
		"parent added": {
			notesRegistry(schema.String, both[1:], authors, editor), notesRegistry(schema.String, both, authors, editor),
		},
		"relation given another target": {
			notesRegistry(schema.String, both, belongsTo("people", "author_id")), notesRegistry(schema.String, both, authors, editor),
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := edit.database(t)
			converge(t, d, edit, "editor_id")
			if _, err := d.Exec(`UPDATE notes SET count = count, author_id = author_id`); err != nil {
				t.Errorf("the row cannot be saved as it is: %v", err)
			}
			if got := strs(t, d, `SELECT id || count || author_id FROM notes`); !slices.Equal(got, []string{"n17p1"}) {
				t.Errorf("notes = %q, want the row from before the edit", got)
			}

			// Once the parent is there, the next rebuild adds the key.
			mustExec(t, d, `INSERT INTO authors (id, name) VALUES ('p1', 'ada')`)
			converge(t, d, orphanEdit{edit.after, fits}, "author_id", "editor_id")
		})
	}
}

func (e orphanEdit) database(t *testing.T) *sql.DB {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite("kiln-orphans")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	if err := db.Migrate(d, e.before); err != nil {
		t.Fatal(err)
	}
	mustExec(t, d, `INSERT INTO people (id, name) VALUES ('p1', 'ada')`)
	mustExec(t, d, `INSERT INTO notes (id, count, author_id) VALUES ('n1', '7', 'p1')`)
	return d
}

func converge(t *testing.T, d *sql.DB, e orphanEdit, keys ...string) {
	t.Helper()
	if err := db.Converge(d, e.before, e.after); err != nil {
		t.Fatal(err)
	}
	if got := strs(t, d, `SELECT "from" FROM pragma_foreign_key_list('notes') ORDER BY 1`); !slices.Equal(got, keys) {
		t.Errorf("foreign keys on %q, want %q", got, keys)
	}
	if notes := e.after.All()["notes"]; len(notes.Config.Relations) != 2 {
		t.Errorf("the edit left notes the relations %v, want both", notes.Config.Relations)
	}
}

func mustExec(t *testing.T, d *sql.DB, stmt string) {
	t.Helper()
	if _, err := d.Exec(stmt); err != nil {
		t.Fatal(err)
	}
}

// A rebuild whose rows the declared table refuses puts the table back
// on its own, rows and indexes included, and says so with
// ErrTableRestored: a caller that does not migrate again still has the
// table it had.
func TestRebuildRefusalPutsTableBack(t *testing.T) {
	d, cleanup, err := db.EphemeralSQLite("kiln-rebuild")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	posts := func(fields ...schema.Field) *framework.App {
		app := framework.NewApp(framework.WithDB(d))
		app.Entity("posts", framework.EntityConfig{
			Fields:  append([]schema.Field{{Name: "title", Type: schema.String}}, fields...),
			Indices: []framework.Index{{Name: "posts_title_idx", Columns: []string{"title"}}},
		})
		return app
	}
	if err := db.Migrate(d, posts().Registry); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO posts (id, title) VALUES ('p1', 'kept')`); err != nil {
		t.Fatal(err)
	}
	// The declared table adds a required column the row has no value for.
	err = db.RebuildTable(d, posts(schema.Field{Name: "code", Type: schema.String, Required: true}).Registry, "posts")
	if !errors.Is(err, db.ErrTableRestored) {
		t.Fatalf("RebuildTable = %v, want an error wrapping ErrTableRestored", err)
	}
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM posts WHERE id = 'p1' AND title = 'kept'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the row after the put-back: %d (%v), want 1", n, err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM pragma_table_info('posts') WHERE name = 'code'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("the put-back table has the declared table's column: %d (%v)", n, err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'posts_title_idx' AND tbl_name = 'posts'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("posts_title_idx after the put-back: %d (%v), want 1", n, err)
	}
	if err := d.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name LIKE '_kiln_rebuild_%'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d set-aside tables left (%v)", n, err)
	}
}

// CONTRACT-QUESTION: the ephemeral session DB already sits inside a
// 0700 MkdirTemp dir, so no other local user can plant or read it —
// is owner-only still required? The kiln journal sibling says yes for
// the same world content: TestJournalRestrictsSecretFile pins 0600
// because journal lines "embed app-config verbatim (Auth.JWTSecret,
// Admin.SeedPassword)" — and the session DB holds that same world
// (kiln/chat red tests #27/#55 proved credentialed DSNs reach it),
// making this defense-in-depth against mode drift on the parent dir.
// Pins: kiln's ephemeral session DB is owner-only (0600) like its
// journal sibling (kiln journal 0600/0700 is pinned family grammar).
// Surfaces: kiln/db/db.go::EphemeralSQLite :29-34 — os.MkdirTemp
// (0700) then sql.Open on a driver-created session.db (0666&~umask;
// probe-verified 0644).
// Finding: the disposable DB that every build-mode chat session edits
// the full world in (entities, app config, possibly a credentialed
// DSN) is created group/world-readable whenever the process umask
// allows it.
// Fix direction: seed path 0600 with O_CREATE|O_RDWR before sql.Open
// (OpenCostLedger spelling in harness/session/sqlite/retention.go:163-
// 169; WAL sidecars inherit the db's mode).
func TestSessionDBOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}

	// Umask guard: the finding manifests as group/world bits surviving
	// the process umask on the driver's create.
	probe := filepath.Join(t.TempDir(), "umask-probe")
	if err := os.WriteFile(probe, nil, 0o666); err != nil {
		t.Fatalf("setup broken: umask probe: %v", err)
	}
	pi, err := os.Stat(probe)
	if err != nil {
		t.Fatalf("setup broken: stat umask probe: %v", err)
	}
	if pi.Mode().Perm()&0o077 == 0 {
		t.Skip("environment umask masks group/world bits; fresh-create mode cannot manifest")
	}

	d, cleanup, err := db.EphemeralSQLite("r5modesess")
	if err != nil {
		t.Fatalf("setup broken: EphemeralSQLite: %v", err)
	}
	defer cleanup()

	path := db.PathFor(d)
	if path == "" {
		t.Fatalf("setup broken: PathFor returned empty string")
	}

	// Non-vacuous: the DB is live and writable at that path.
	if _, err := d.Exec(`CREATE TABLE r5mode_canary (x TEXT)`); err != nil {
		t.Fatalf("setup broken: write canary table: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("setup broken: stat session db: %v", err)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		t.Errorf("SECURITY: [kiln-sessiondb-mode] ephemeral session DB %s is %v — EphemeralSQLite (db.go:29-34) MkdirTemp's a 0700 dir but hands the bare path to sql.Open, so the driver creates session.db 0666&~umask and the world snapshot (entities + app config, incl. a possibly credentialed DSN per the kiln/chat DSN findings) is group/world-readable inside it; the journal sibling pins 0600 for the same content (TestJournalRestrictsSecretFile)", path, fi.Mode().Perm())
	}
}
