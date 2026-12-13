package framework

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/datexport"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

// newEraseTestApp builds an App with two owner-scoped entities (documents,
// notes) and one plain entity (tags, no owner, must be untouched by erasure),
// then AutoMigrates. The caller creates the raw battery tables and seeds rows.
func newEraseTestApp(t *testing.T) (*App, *sql.DB) {
	t.Helper()
	db := openSQLiteMem(t)
	app := NewApp(WithDB(db))

	// documents: owner-scoped + soft-delete + multi-tenant. Erasure must reach
	// the soft-deleted row too.
	app.Registry.Register(entity.Define("documents", entity.EntityConfig{
		Table: "documents",
		Scope: &entity.ScopeConfig{OwnerField: "owner_id", SoftDelete: true, MultiTenant: true},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String},
			{Name: "owner_id", Type: schema.String},
		},
	}))
	// notes: owner-scoped, plain.
	app.Registry.Register(entity.Define("notes", entity.EntityConfig{
		Table: "notes",
		Scope: &entity.ScopeConfig{OwnerField: "owner_id"},
		Fields: []schema.Field{
			{Name: "body", Type: schema.String},
			{Name: "owner_id", Type: schema.String},
		},
	}))
	// tags: NOT owner-scoped. Erasure must leave every row alone.
	app.Registry.Register(entity.Define("tags", entity.EntityConfig{
		Table:  "tags",
		Fields: []schema.Field{{Name: "name", Type: schema.String}},
	}))

	if err := AutoMigrate(db, app.Registry); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	return app, db
}

// createEraseRawTables makes the battery tables the entity registry does not
// know: auth_users, auth_sessions (canonical auth shapes), a custom
// user_prefs table (exercises the anonymize plane), and the framework audit
// table.
func createEraseRawTables(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	for _, ddl := range []string{
		`CREATE TABLE auth_users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL)`,
		`CREATE TABLE auth_sessions (id TEXT PRIMARY KEY, token TEXT NOT NULL, user_id TEXT NOT NULL, expires_at TEXT)`,
		`CREATE TABLE user_prefs (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, pref_value TEXT NOT NULL)`,
	} {
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("create raw table: %v", err)
		}
	}
	if err := EnsureAuditTable(db, ""); err != nil {
		t.Fatalf("EnsureAuditTable: %v", err)
	}
}

// seedEraseRows plants two users (u1, u2) across every surface so an erasure of
// u1 can be checked for completeness and for u2 being left intact.
func seedEraseRows(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\nquery: %s", err, q)
		}
	}
	// documents: u1 owns two (one soft-deleted), u2 owns one.
	exec(`INSERT INTO documents (id, title, owner_id, tenant_id, created_at, updated_at, deleted_at) VALUES
		('d1','Doc One','u1','t1','2024-01-01T00:00:00Z','2024-01-02T00:00:00Z',NULL),
		('d1b','Doc One softdel','u1','t1','2024-01-01T00:00:00Z','2024-01-02T00:00:00Z','2024-01-05T00:00:00Z'),
		('d2','Doc Two','u2','t2','2024-01-03T00:00:00Z','2024-01-04T00:00:00Z',NULL)`)
	// notes: u1 one, u2 one.
	exec(`INSERT INTO notes (id, body, owner_id, created_at, updated_at) VALUES
		('n1','hello','u1','2024-01-01T00:00:00Z','2024-01-02T00:00:00Z'),
		('n2','world','u2','2024-01-03T00:00:00Z','2024-01-04T00:00:00Z')`)
	// tags: one row, no owner, must survive erasure untouched.
	exec(`INSERT INTO tags (id, name, created_at, updated_at) VALUES
		('g1','go','2024-02-01T00:00:00Z','2024-02-02T00:00:00Z')`)
	// auth_users: u1, u2.
	exec(`INSERT INTO auth_users (id, email) VALUES ('u1','u1@example.com'),('u2','u2@example.com')`)
	// auth_sessions: u1 two, u2 one.
	exec(`INSERT INTO auth_sessions (id, token, user_id, expires_at) VALUES
		('s1','tok1','u1','2024-01-01T00:00:00Z'),
		('s1b','tok1b','u1','2024-01-01T00:00:00Z'),
		('s2','tok2','u2','2024-01-01T00:00:00Z')`)
	// user_prefs: u1 one, u2 one (anonymize plane).
	exec(`INSERT INTO user_prefs (id, user_id, pref_value) VALUES
		('p1','u1','secret-pref-1'),('p2','u2','secret-pref-2')`)
	// audit_log: u1 actor twice, u2 actor once, one system (NULL actor) row.
	// record_id carries heterogeneous values (a user id, a resource id), it
	// must be left intact (only actor_id is anonymized).
	exec(`INSERT INTO audit_log (id, entity, op, record_id, actor_id, created_at) VALUES
		('a1','auth','login.succeeded','u1','u1','2024-01-01T00:00:00Z'),
		('a2','auth','logout','u1','u1','2024-01-01T00:00:00Z'),
		('a3','documents','create','d2','u2','2024-01-03T00:00:00Z'),
		('a4','system','startup','-','','2024-01-01T00:00:00Z')`)
}

// registerEraseTestErasers wires the battery-plane erasers this scenario
// exercises: auth_sessions + auth_users (delete) and a custom user_prefs
// (anonymize). Mirrors what battery/auth/erase.go registers in production.
func registerEraseTestErasers(t *testing.T) {
	t.Helper()
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "auth_sessions", Source: "auth", Table: "auth_sessions",
		Column: "user_id", Mode: datexport.EraseDelete,
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "auth_users", Source: "auth", Table: "auth_users",
		Column: "id", Mode: datexport.EraseDelete,
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "user_prefs", Source: "test", Table: "user_prefs",
		Column: "user_id", Mode: datexport.EraseAnonymize,
		ScrubColumns: []string{"pref_value"}, Tombstone: "[scrubbed]",
	})
}

// countWhere returns the number of rows in table where col equals val.
func countWhere(t *testing.T, db *sql.DB, table, col, val string) int {
	t.Helper()
	var n int
	q := "SELECT COUNT(*) FROM " + quoteForCount(table) + " WHERE " + quoteForCount(col) + " = ?"
	if err := db.QueryRow(q, val).Scan(&n); err != nil {
		t.Fatalf("count %s.%s=%q: %v", table, col, val, err)
	}
	return n
}

func quoteForCount(s string) string { return "\"" + s + "\"" }

func countAll(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM \"" + table + "\"").Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// actorIDs returns the actor_id of every audit row ordered by id, so the test
// can assert which actors were anonymized and which were preserved.
func actorIDs(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query("SELECT actor_id FROM audit_log ORDER BY id")
	if err != nil {
		t.Fatalf("query audit actor_id: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v sql.NullString
		if err := rows.Scan(&v); err != nil {
			t.Fatalf("scan audit actor_id: %v", err)
		}
		if v.Valid {
			out = append(out, v.String)
		} else {
			out = append(out, "")
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows: %v", err)
	}
	return out
}

// TestEraseUserData is the red-first scenario: erase one user across all owned
// entities + battery tables, leave the other user and the audit trail intact,
// stay idempotent, and report dry-run counts that match a real run.
func TestEraseUserData(t *testing.T) {
	app, db := newEraseTestApp(t)
	defer db.Close()
	createEraseRawTables(t, db)
	seedEraseRows(t, db)
	registerEraseTestErasers(t)

	report, err := app.EraseUserData(context.Background(), "u1")
	if err != nil {
		t.Fatalf("EraseUserData u1: %v", err)
	}

	// ---- Entity plane: owner-scoped rows for u1 are gone (soft-deleted too),
	// u2 is intact, and the unscoped tags table is untouched.
	if got := countWhere(t, db, "documents", "owner_id", "u1"); got != 0 {
		t.Errorf("documents owner=u1 after erase = %d, want 0 (soft-deleted must go too)", got)
	}
	if got := countWhere(t, db, "notes", "owner_id", "u1"); got != 0 {
		t.Errorf("notes owner=u1 after erase = %d, want 0", got)
	}
	if got := countWhere(t, db, "documents", "owner_id", "u2"); got != 1 {
		t.Errorf("documents owner=u2 after erase = %d, want 1 (other user intact)", got)
	}
	if got := countWhere(t, db, "notes", "owner_id", "u2"); got != 1 {
		t.Errorf("notes owner=u2 after erase = %d, want 1 (other user intact)", got)
	}
	if got := countAll(t, db, "tags"); got != 1 {
		t.Errorf("tags rows after erase = %d, want 1 (unscoped table untouched)", got)
	}

	// ---- Battery plane (delete): auth_sessions + auth_users for u1 gone.
	if got := countWhere(t, db, "auth_sessions", "user_id", "u1"); got != 0 {
		t.Errorf("auth_sessions user=u1 after erase = %d, want 0", got)
	}
	if got := countWhere(t, db, "auth_users", "id", "u1"); got != 0 {
		t.Errorf("auth_users id=u1 after erase = %d, want 0", got)
	}
	if got := countWhere(t, db, "auth_sessions", "user_id", "u2"); got != 1 {
		t.Errorf("auth_sessions user=u2 after erase = %d, want 1", got)
	}
	if got := countWhere(t, db, "auth_users", "id", "u2"); got != 1 {
		t.Errorf("auth_users id=u2 after erase = %d, want 1", got)
	}

	// ---- Battery plane (anonymize): user_prefs rows are RETAINED but u1's
	// scrub column is the tombstone.
	if got := countAll(t, db, "user_prefs"); got != 2 {
		t.Errorf("user_prefs rows after erase = %d, want 2 (anonymize keeps rows)", got)
	}
	if got := countWhere(t, db, "user_prefs", "pref_value", "[scrubbed]"); got != 1 {
		t.Errorf("user_prefs scrubbed rows = %d, want 1 (only u1)", got)
	}
	if got := countWhere(t, db, "user_prefs", "pref_value", "secret-pref-2"); got != 1 {
		t.Errorf("user_prefs u2 value = %d, want 1 intact", got)
	}

	// ---- Audit plane: rows RETAINED (count unchanged), only u1's actor_id is
	// the tombstone. record_id and other actors are untouched.
	if got := countAll(t, db, "audit_log"); got != 4 {
		t.Errorf("audit_log rows after erase = %d, want 4 (audit is retained)", got)
	}
	gotActors := actorIDs(t, db)
	wantActors := []string{"[erased]", "[erased]", "u2", ""}
	if !equalStringSlices(gotActors, wantActors) {
		t.Errorf("audit actor_ids after erase = %v, want %v (u1 anonymized, u2 + system intact)", gotActors, wantActors)
	}
	var rec string
	if err := db.QueryRow("SELECT record_id FROM audit_log WHERE id = 'a1'").Scan(&rec); err != nil || rec != "u1" {
		t.Errorf("audit record_id for a1 = %q, want 'u1' (record_id is retained)", rec)
	}

	// ---- Report: the summary is faithful and non-dry-run.
	if report.DryRun {
		t.Errorf("report.DryRun = true, want false")
	}
	// deletes: 2 documents + 1 note + 2 sessions + 1 user = 6
	// anonymize: 2 audit + 1 prefs = 3
	// total = 9
	if got := report.TotalErased(); got != 9 {
		t.Errorf("report.TotalErased = %d, want 9", got)
	}
	if len(report.Entities) != 2 {
		t.Errorf("report.Entities = %d entries, want 2 (documents, notes)", len(report.Entities))
	}
	if len(report.Batteries) != 3 {
		t.Errorf("report.Batteries = %d entries, want 3 (auth_sessions, auth_users, user_prefs)", len(report.Batteries))
	}
	if report.Audit == nil || report.Audit.RowsAffected != 2 {
		t.Errorf("report.Audit = %+v, want RowsAffected=2", report.Audit)
	}

	// ---- Idempotent: a second erase of u1 affects nothing and errors nothing.
	report2, err := app.EraseUserData(context.Background(), "u1")
	if err != nil {
		t.Fatalf("EraseUserData u1 (2nd): %v", err)
	}
	if got := report2.TotalErased(); got != 0 {
		t.Errorf("idempotent re-erase TotalErased = %d, want 0", got)
	}

	// ---- Dry-run of u2: counts match a real erase but the DB is unchanged.
	beforeDocs := countWhere(t, db, "documents", "owner_id", "u2")
	beforeAudit := countWhere(t, db, "audit_log", "actor_id", "u2")
	dry, err := app.EraseUserData(context.Background(), "u2", WithEraseDryRun())
	if err != nil {
		t.Fatalf("EraseUserData u2 dry-run: %v", err)
	}
	if !dry.DryRun {
		t.Errorf("dry report.DryRun = false, want true")
	}
	// deletes: 1 doc + 1 note + 1 session + 1 user = 4; anonymize: 1 audit + 1 prefs = 2 → 6
	if got := dry.TotalErased(); got != 6 {
		t.Errorf("dry report.TotalErased = %d, want 6", got)
	}
	// DB untouched: u2's rows still there, actor_id still u2.
	if got := countWhere(t, db, "documents", "owner_id", "u2"); got != beforeDocs {
		t.Errorf("dry-run changed documents owner=u2: %d → %d (must be unchanged)", beforeDocs, got)
	}
	if got := countWhere(t, db, "audit_log", "actor_id", "u2"); got != beforeAudit {
		t.Errorf("dry-run changed audit actor=u2: %d → %d (must be unchanged)", beforeAudit, got)
	}
	if got := countWhere(t, db, "user_prefs", "pref_value", "secret-pref-2"); got != 1 {
		t.Errorf("dry-run scrubbed u2 prefs: want 1 intact, got %d", got)
	}
}

// TestEraseUserData_NilSafe guards the nil-App / nil-DB entry guards.
func TestEraseUserData_NilSafe(t *testing.T) {
	var app *App
	if _, err := app.EraseUserData(context.Background(), "u1"); err == nil {
		t.Fatal("nil App EraseUserData should error")
	}
	app2 := &App{}
	if _, err := app2.EraseUserData(context.Background(), "u1"); err == nil {
		t.Fatal("nil DB EraseUserData should error")
	}
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// An empty user id must be refused before any statement runs: WHERE
// owner = ” matches every unowned row, so a host that calls this after
// failing to resolve the caller would wipe them.
func TestEraseUserData_RejectsEmptyUserID(t *testing.T) {
	app, _ := newEraseTestApp(t)
	for _, id := range []string{"", "   "} {
		if _, err := app.EraseUserData(context.Background(), id); err == nil {
			t.Fatalf("empty user id %q was accepted", id)
		}
		if _, err := app.EraseUserData(context.Background(), id, WithEraseDryRun()); err == nil {
			t.Fatalf("empty user id %q was accepted in dry-run", id)
		}
	}
}

// Erasure must delete children before parents: the generated foreign keys
// carry no ON DELETE CASCADE, so a lexical order that hits the parent first
// makes the whole transaction roll back and erases nothing.
func TestEraseUserData_ChildBeforeParentFKOrder(t *testing.T) {
	db := openSQLiteMem(t)
	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	app := NewApp(WithDB(db))
	// "accounts" sorts before "posts": lexical order would delete the parent
	// first and trip the constraint.
	app.Registry.Register(entity.Define("accounts", entity.EntityConfig{
		Table:  "accounts",
		Scope:  &entity.ScopeConfig{OwnerField: "owner_id"},
		Fields: []schema.Field{{Name: "owner_id", Type: schema.String}},
	}))
	app.Registry.Register(entity.Define("posts", entity.EntityConfig{
		Table:     "posts",
		Scope:     &entity.ScopeConfig{OwnerField: "owner_id"},
		Fields:    []schema.Field{{Name: "owner_id", Type: schema.String}, {Name: "account_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("account", "accounts", "account_id")},
	}))

	if _, err := db.Exec(`CREATE TABLE accounts (id TEXT PRIMARY KEY, owner_id TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE posts (id TEXT PRIMARY KEY, owner_id TEXT, account_id TEXT REFERENCES accounts(id))`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO accounts VALUES ('a1','u1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO posts VALUES ('p1','u1','a1')`); err != nil {
		t.Fatal(err)
	}

	if _, err := app.EraseUserData(context.Background(), "u1"); err != nil {
		t.Fatalf("erase failed on a parent/child graph: %v", err)
	}
	for _, table := range []string{"accounts", "posts"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s still has %d row(s) after erasure", table, n)
		}
	}
}

// The audit-plane options are part of the public erasure surface: a host
// that renamed audit_log via AuditConfig.Table must be able to point the
// erasure at it, and to choose the tombstone written into actor_id.
func TestEraseUserData_AuditTableAndTombstoneOptions(t *testing.T) {
	app, db := newEraseTestApp(t)
	if _, err := db.Exec(`CREATE TABLE compliance_trail (actor_id TEXT, record_id TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO compliance_trail VALUES ('u1','r1'), ('u2','r2')`); err != nil {
		t.Fatal(err)
	}

	rep, err := app.EraseUserData(context.Background(), "u1",
		WithEraseAuditTable("compliance_trail"),
		WithEraseAuditTombstone("<gone>"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Audit == nil || rep.Audit.RowsAffected != 1 {
		t.Fatalf("audit plane did not anonymize the renamed table: %+v", rep.Audit)
	}

	var actor string
	if err := db.QueryRow(`SELECT actor_id FROM compliance_trail WHERE record_id = 'r1'`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if actor != "<gone>" {
		t.Errorf("actor_id = %q, want the configured tombstone", actor)
	}
	// The other user's row is untouched.
	if err := db.QueryRow(`SELECT actor_id FROM compliance_trail WHERE record_id = 'r2'`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if actor != "u2" {
		t.Errorf("unrelated actor_id = %q, want u2", actor)
	}
}

// Erasure failures must surface, not silently report zero: a missing owner
// column (a schema/registry mismatch) has to abort the transaction so a
// compliance caller never records a "successful" erasure that erased nothing.
func TestEraseUserData_ErrorsOnMissingOwnerColumn(t *testing.T) {
	app, db := newEraseTestApp(t)
	if _, err := db.Exec(`DROP TABLE documents`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE documents (id TEXT PRIMARY KEY, title TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := app.EraseUserData(context.Background(), "u1"); err == nil {
		t.Fatal("erasure reported success against a table with no owner column")
	}
	// Dry-run takes the same read path and must fail the same way.
	if _, err := app.EraseUserData(context.Background(), "u1", WithEraseDryRun()); err == nil {
		t.Fatal("dry-run reported success against a table with no owner column")
	}
}

// A registered eraser pointing at a column the table does not have must
// fail loudly for the same reason the entity plane does: on SQLite the
// quoted unknown identifier degrades to a string literal, so the erasure
// would report success having matched nothing.
func TestEraseUserData_ErrorsOnMissingEraserColumn(t *testing.T) {
	app, db := newEraseTestApp(t)
	if _, err := db.Exec(`CREATE TABLE plugin_rows (id TEXT PRIMARY KEY, note TEXT)`); err != nil {
		t.Fatal(err)
	}
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "plugin_rows", Source: "test", Table: "plugin_rows",
		Column: "user_id", Mode: datexport.EraseDelete,
	})
	t.Cleanup(func() { datexport.UnregisterEraser("plugin_rows") })

	if _, err := app.EraseUserData(context.Background(), "u1"); err == nil {
		t.Fatal("erasure succeeded against an eraser whose column is absent")
	}
	if _, err := app.EraseUserData(context.Background(), "u1", WithEraseDryRun()); err == nil {
		t.Fatal("dry-run succeeded against an eraser whose column is absent")
	}
}

// An anonymizing eraser with no ScrubColumns is a misconfiguration, not a
// no-op: it would report rows "erased" while leaving them intact.
func TestEraseUserData_AnonymizeRequiresScrubColumns(t *testing.T) {
	app, db := newEraseTestApp(t)
	if _, err := db.Exec(`CREATE TABLE trace_rows (user_id TEXT, detail TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO trace_rows VALUES ('u1','d')`); err != nil {
		t.Fatal(err)
	}
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "trace_rows", Source: "test", Table: "trace_rows",
		Column: "user_id", Mode: datexport.EraseAnonymize,
	})
	t.Cleanup(func() { datexport.UnregisterEraser("trace_rows") })

	if _, err := app.EraseUserData(context.Background(), "u1"); err == nil {
		t.Fatal("anonymize with no ScrubColumns silently succeeded")
	}
	// The row survives, the transaction rolled back.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM trace_rows`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("row count = %d after a failed erasure, want 1 (rollback)", n)
	}
}

// A relation cycle must not hang the ordering pass, it degrades to the
// input (lexical) order, which is the best available answer.
func TestOrderChildrenFirst_CycleDegradesToInputOrder(t *testing.T) {
	a := entity.Define("a", entity.EntityConfig{
		Table:     "a",
		Scope:     &entity.ScopeConfig{OwnerField: "owner_id"},
		Relations: []entity.Relation{entity.BelongsTo("b", "b", "b_id")},
	})
	b := entity.Define("b", entity.EntityConfig{
		Table:     "b",
		Scope:     &entity.ScopeConfig{OwnerField: "owner_id"},
		Relations: []entity.Relation{entity.BelongsTo("a", "a", "a_id")},
	})
	app := NewApp()
	app.Registry.Register(a)
	app.Registry.Register(b)
	g, err := app.buildDataGraph()
	if err != nil {
		t.Fatal(err)
	}

	got := orderTables([]string{"a", "b"}, g.edges, false)
	if len(got) != 2 {
		t.Fatalf("cycle lost a table: got %v", got)
	}
	seen := map[string]bool{}
	for _, tbl := range got {
		if seen[tbl] {
			t.Fatalf("table %q emitted twice: %v", tbl, got)
		}
		seen[tbl] = true
	}
}

// The battery plane's anonymize path, end to end: scrub columns are set to
// the tombstone AND the match column is cut, which is what makes a re-run
// idempotent by count.
func TestEraseUserData_AnonymizeEraserScrubsAndIsIdempotent(t *testing.T) {
	app, db := newEraseTestApp(t)
	if _, err := db.Exec(`CREATE TABLE tickets (user_id TEXT, email TEXT, body TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tickets VALUES ('u1','a@x.test','hello'), ('u2','b@x.test','hi')`); err != nil {
		t.Fatal(err)
	}
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "tickets", Source: "test", Table: "tickets",
		Column: "user_id", ScrubColumns: []string{"email"}, Mode: datexport.EraseAnonymize,
	})
	t.Cleanup(func() { datexport.UnregisterEraser("tickets") })

	rep, err := app.EraseUserData(context.Background(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range rep.Batteries {
		if r.Table == "tickets" {
			found = true
			if r.Mode != "anonymize" || r.RowsAffected != 1 {
				t.Errorf("tickets result = %+v, want anonymize/1", r)
			}
		}
	}
	if !found {
		t.Fatal("tickets missing from the battery plane of the report")
	}

	var email, user string
	if err := db.QueryRow(`SELECT user_id, email FROM tickets WHERE body = 'hello'`).Scan(&user, &email); err != nil {
		t.Fatal(err)
	}
	if email == "a@x.test" {
		t.Error("scrub column was not anonymized")
	}
	if user == "u1" {
		t.Error("match column still links the row to the erased user")
	}

	// Idempotent by count: the link is cut, so a re-run matches nothing.
	rep2, err := app.EraseUserData(context.Background(), "u1")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep2.Batteries {
		if r.Table == "tickets" && r.RowsAffected != 0 {
			t.Errorf("re-run matched %d row(s), want 0", r.RowsAffected)
		}
	}

	// The other user is untouched.
	if err := db.QueryRow(`SELECT email FROM tickets WHERE body = 'hi'`).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if email != "b@x.test" {
		t.Errorf("unrelated row was scrubbed: %q", email)
	}
}

// A registered eraser whose table does not exist is skipped, not fatal: a
// battery may be imported without its schema ever being created. The
// entity plane and audit plane still run.
func TestEraseUserData_AbsentEraserTableIsSkipped(t *testing.T) {
	app, _ := newEraseTestApp(t)
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "never_created", Source: "test", Table: "never_created",
		Column: "user_id", Mode: datexport.EraseDelete,
	})
	t.Cleanup(func() { datexport.UnregisterEraser("never_created") })

	rep, err := app.EraseUserData(context.Background(), "u1")
	if err != nil {
		t.Fatalf("an absent battery table made the erasure fail: %v", err)
	}
	for _, r := range rep.Batteries {
		if r.Table == "never_created" {
			t.Error("an absent table appeared in the report")
		}
	}
	if len(rep.Entities) == 0 {
		t.Error("entity plane did not run alongside the skipped table")
	}

	// Dry-run takes the same skip path.
	if _, err := app.EraseUserData(context.Background(), "u2", WithEraseDryRun()); err != nil {
		t.Fatalf("dry-run failed on an absent battery table: %v", err)
	}
}

// The report's TotalErased sums every plane, the number a compliance log
// records.
func TestEraseReport_TotalErasedSumsAllPlanes(t *testing.T) {
	r := EraseReport{
		Entities:  []EraseTableResult{{RowsAffected: 2}, {RowsAffected: 3}},
		Batteries: []EraseTableResult{{RowsAffected: 4}},
		Audit:     &EraseTableResult{RowsAffected: 5},
	}
	if got := r.TotalErased(); got != 14 {
		t.Errorf("TotalErased = %d, want 14", got)
	}
	if got := (EraseReport{}).TotalErased(); got != 0 {
		t.Errorf("empty report TotalErased = %d, want 0", got)
	}
}

// requireColumn's contract, exercised directly: present column passes,
// missing column errors naming both table and column, and an absent table
// defers to the caller's existence probe rather than erroring here.
func TestRequireColumn(t *testing.T) {
	db := openSQLiteMem(t)
	if _, err := db.Exec(`CREATE TABLE t (id TEXT PRIMARY KEY, owner_id TEXT)`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if err := requireColumn(ctx, db, "t", "owner_id", migrate.DialectSQLite); err != nil {
		t.Errorf("present column errored: %v", err)
	}
	// Column matching is case-insensitive: Postgres folds unquoted names.
	if err := requireColumn(ctx, db, "t", "OWNER_ID", migrate.DialectSQLite); err != nil {
		t.Errorf("case-different column errored: %v", err)
	}
	err := requireColumn(ctx, db, "t", "nope", migrate.DialectSQLite)
	if err == nil {
		t.Fatal("missing column did not error")
	}
	for _, want := range []string{`"t"`, `"nope"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	if err := requireColumn(ctx, db, "absent_table", "any", migrate.DialectSQLite); err != nil {
		t.Errorf("absent table should defer to the existence probe, got: %v", err)
	}
}

// A failure partway through the erasure must roll the whole thing back:
// a partially-erased user is neither erased nor intact, and the report must
// not claim rows that no longer exist.
func TestEraseUserData_RollsBackOnMidFlightFailure(t *testing.T) {
	app, db := newEraseTestApp(t)
	createEraseRawTables(t, db)
	seedEraseRows(t, db)
	// A battery table whose column exists at probe time but whose DELETE
	// fails: a trigger that raises is the portable way to force it.
	if _, err := db.Exec(`CREATE TABLE locked_rows (user_id TEXT, note TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO locked_rows VALUES ('u1','keep')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER no_delete BEFORE DELETE ON locked_rows
		BEGIN SELECT RAISE(ABORT, 'deletion refused'); END`); err != nil {
		t.Fatal(err)
	}
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "locked_rows", Source: "test", Table: "locked_rows",
		Column: "user_id", Mode: datexport.EraseDelete,
	})
	t.Cleanup(func() { datexport.UnregisterEraser("locked_rows") })

	before := countRows(t, db, "documents")
	if before == 0 {
		t.Fatal("fixture has no owned documents to roll back")
	}

	if _, err := app.EraseUserData(context.Background(), "u1"); err == nil {
		t.Fatal("erasure succeeded despite a refused delete")
	}
	if got := countRows(t, db, "documents"); got != before {
		t.Errorf("documents = %d after a failed erasure, want %d (rollback)", got, before)
	}
	if got := countRows(t, db, "locked_rows"); got != 1 {
		t.Errorf("locked_rows = %d, want 1", got)
	}
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ---- Identity resolution (email-keyed tables) ------------------------------
//
// App.EraseUserData matches by USER id, but some tables are keyed by another
// identity, battery/auth's magic_link_tokens is keyed by EMAIL. The
// IdentityKind seam lets an eraser declare a non-user-id identity that the
// framework resolves ONCE at erase time (before the tx) and binds for the
// match column. These scenarios prove the seam end to end using the magic-link
// schema shape: a token table (token PK, email, expires_at) plus an auth_users
// table the email resolver reads (id → email).

// newIdentityEraseApp builds a minimal App (no entities) over an in-memory
// SQLite DB. The caller creates the raw tables, seeds rows, and registers the
// erasers/resolvers under test.
func newIdentityEraseApp(t *testing.T) (*App, *sql.DB) {
	t.Helper()
	db := openSQLiteMem(t)
	return NewApp(WithDB(db)), db
}

// createMagicLinkTables makes the auth_users + magic_link_tokens tables in the
// exact schema the auth battery ships (email-keyed tokens).
func createMagicLinkTables(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	for _, ddl := range []string{
		`CREATE TABLE auth_users (id TEXT PRIMARY KEY, email TEXT UNIQUE NOT NULL)`,
		`CREATE TABLE magic_link_tokens (token TEXT PRIMARY KEY, email TEXT NOT NULL, expires_at BIGINT NOT NULL)`,
	} {
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("create magic-link tables: %v", err)
		}
	}
}

// registerMagicLinkEraseScenario wires an ISOLATED registry: the email
// identity resolver (auth_users.id → email), the auth_users eraser (so erasing
// the user drops the user row, making the idempotency check meaningful), and
// the magic_link_tokens eraser keyed by email (the gap this closes).
func registerMagicLinkEraseScenario(t *testing.T) {
	t.Helper()
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "auth_users", IDColumn: "id", ValueColumn: "email",
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "auth_users", Source: "auth", Table: "auth_users",
		Column: "id", Mode: datexport.EraseDelete,
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "magic_link_tokens", Source: "auth", Table: "magic_link_tokens",
		Column: "email", Mode: datexport.EraseDelete,
		Identity: datexport.IdentityEmail,
	})
}

// A user's magic-link tokens are erased via the email identity, while another
// user's tokens survive. This is the gap the seam exists to close: pre-seam the
// token table was unreachable (keyed by email; the eraser receives only the
// user id) and the tokens silently survived, letting a pre-erasure magic link
// re-create the account after erasure.
func TestEraseUserData_EmailIdentityErasesMagicLinkTokens(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\nquery: %s", err, q)
		}
	}
	exec(`INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`)
	exec(`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES
		('t1','u1@x.test',0),('t1b','u1@x.test',0),('t2','u2@x.test',0)`)
	registerMagicLinkEraseScenario(t)

	rep, err := app.EraseUserData(ctx, "u1")
	if err != nil {
		t.Fatalf("EraseUserData u1: %v", err)
	}

	// u1's tokens are gone; u2's survive.
	if got := countWhere(t, db, "magic_link_tokens", "email", "u1@x.test"); got != 0 {
		t.Errorf("u1 magic-link tokens after erase = %d, want 0", got)
	}
	if got := countWhere(t, db, "magic_link_tokens", "email", "u2@x.test"); got != 1 {
		t.Errorf("u2 magic-link tokens after erase = %d, want 1 (other user intact)", got)
	}
	// The user row is erased too (auth_users eraser, IdentityUserID).
	if got := countWhere(t, db, "auth_users", "id", "u1"); got != 0 {
		t.Errorf("auth_users u1 after erase = %d, want 0", got)
	}
	if got := countWhere(t, db, "auth_users", "id", "u2"); got != 1 {
		t.Errorf("auth_users u2 after erase = %d, want 1", got)
	}
	// The magic-link plane reports the two erased rows.
	var ml int
	for _, b := range rep.Batteries {
		if b.Name == "magic_link_tokens" {
			ml = b.RowsAffected
		}
	}
	if ml != 2 {
		t.Errorf("report magic_link_tokens RowsAffected = %d, want 2", ml)
	}
}

// ValuePrefix is prepended to the bound value on both bind paths: the
// resolved identity and the plain user id.
func TestEraseValuePrefixBindsTaggedRows(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`,
		`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES
			('a','magiclink:u1@x.test',0),('b','pwreset:u1',0),('c','u1@x.test',0),
			('d','magiclink:u2@x.test',0),('e','pwreset:u2',0)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "auth_users", IDColumn: "id", ValueColumn: "email",
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "ml", Source: "auth", Table: "magic_link_tokens", Column: "email",
		Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail, ValuePrefix: "magiclink:",
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "reset", Source: "auth", Table: "magic_link_tokens", Column: "email",
		Mode: datexport.EraseDelete, ValuePrefix: "pwreset:",
	})
	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	for val, want := range map[string]int{
		"magiclink:u1@x.test": 0, "pwreset:u1": 0,
		"u1@x.test":           1, // untagged: no eraser declares it
		"magiclink:u2@x.test": 1, "pwreset:u2": 1,
	} {
		if got := countWhere(t, db, "magic_link_tokens", "email", val); got != want {
			t.Errorf("rows for %q = %d, want %d", val, got, want)
		}
	}
}

// A table that stores a transformed key names the transformation with
// Spell: the eraser binds what Spell returns for the identity, not the
// identity itself, so a row stored under a digest is erased too.
func TestEraseSpellBindsTransformedRows(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`,
		`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('a','sha-u1@x.test',0),('b','sha-u2@x.test',0),('c','u1@x.test',0)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "auth_users", IDColumn: "id", ValueColumn: "email",
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "digested", Source: "auth", Table: "magic_link_tokens", Column: "email",
		Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail,
		Spell: func(email string) string { return "sha-" + email },
	})
	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	for val, want := range map[string]int{
		"sha-u1@x.test": 0, "sha-u2@x.test": 1,
		"u1@x.test": 1, // stored as written: the Spell eraser does not declare it
	} {
		if got := countWhere(t, db, "magic_link_tokens", "email", val); got != want {
			t.Errorf("rows for %q = %d, want %d", val, got, want)
		}
	}
}

// Spell applies to the user id as it does to any other identity: an
// eraser keyed on a transformed user id binds what Spell returns for it.
func TestEraseSpellAppliesToUserID(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test'),('u2','u2@x.test')`,
		`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('a','sha-u1',0),('b','sha-u2',0),('c','u1',0)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	datexport.Reset(t)
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "digested", Source: "auth", Table: "magic_link_tokens", Column: "email",
		Mode:  datexport.EraseDelete,
		Spell: func(id string) string { return "sha-" + id },
	})
	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatalf("EraseUserData: %v", err)
	}
	for val, want := range map[string]int{"sha-u1": 0, "sha-u2": 1, "u1": 1} {
		if got := countWhere(t, db, "magic_link_tokens", "email", val); got != want {
			t.Errorf("rows for %q = %d, want %d", val, got, want)
		}
	}
}

// A second erasure is idempotent. After the first erase the user row is gone,
// so the email identity CANNOT be resolved, the magic-link eraser is SKIPPED
// (not failed), the user-id erasers match zero rows, and the report carries
// zero with no error. An unresolvable identity is "nothing left to match", not
// a failure.
func TestEraseUserData_EmailIdentityIdempotentSecondRun(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\nquery: %s", err, q)
		}
	}
	exec(`INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	exec(`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ('t1','u1@x.test',0)`)
	registerMagicLinkEraseScenario(t)

	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatalf("first erase u1: %v", err)
	}

	rep, err := app.EraseUserData(ctx, "u1")
	if err != nil {
		t.Fatalf("second erase u1 (idempotent): %v", err)
	}
	if got := rep.TotalErased(); got != 0 {
		t.Errorf("idempotent re-erase TotalErased = %d, want 0", got)
	}
	// The magic-link eraser was skipped because its email identity could not
	// be resolved (the user row is gone).
	skipped := false
	for _, s := range rep.Skipped {
		if s == "magic_link_tokens" {
			skipped = true
		}
	}
	if !skipped {
		t.Errorf("report.Skipped = %v, want it to contain magic_link_tokens", rep.Skipped)
	}
}

// Dry-run takes the SAME resolution path as a real erase, it resolves the
// email, counts the token rows that would be deleted, and leaves the DB
// untouched.
func TestEraseUserData_EmailIdentityDryRunCounts(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\nquery: %s", err, q)
		}
	}
	exec(`INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`)
	exec(`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES
		('t1','u1@x.test',0),('t1b','u1@x.test',0)`)
	registerMagicLinkEraseScenario(t)

	rep, err := app.EraseUserData(ctx, "u1", WithEraseDryRun())
	if err != nil {
		t.Fatalf("dry-run u1: %v", err)
	}
	if !rep.DryRun {
		t.Errorf("rep.DryRun = false, want true")
	}
	var ml int
	for _, b := range rep.Batteries {
		if b.Name == "magic_link_tokens" {
			ml = b.RowsAffected
		}
	}
	if ml != 2 {
		t.Errorf("dry-run magic_link_tokens RowsAffected = %d, want 2", ml)
	}
	// DB untouched: both tokens and the user row still present.
	if got := countWhere(t, db, "magic_link_tokens", "email", "u1@x.test"); got != 2 {
		t.Errorf("dry-run deleted tokens: %d remain, want 2 (DB unchanged)", got)
	}
	if got := countWhere(t, db, "auth_users", "id", "u1"); got != 1 {
		t.Errorf("dry-run deleted user row: %d remain, want 1 (DB unchanged)", got)
	}
}

// An eraser that declares a non-user-id identity with NO registered resolver
// must FAIL LOUD, an unresolvable declared identity means the erasure is
// incomplete, and silently-incomplete is the failure mode this primitive
// exists to prevent. Both real and dry-run paths must fail.
func TestEraseUserData_IdentityWithoutResolverFailsLoud(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`); err != nil {
		t.Fatal(err)
	}
	datexport.Reset(t)
	// NO IdentityEmail resolver registered, the eraser declares an identity
	// the framework cannot resolve at all.
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "magic_link_tokens", Source: "auth", Table: "magic_link_tokens",
		Column: "email", Mode: datexport.EraseDelete,
		Identity: datexport.IdentityEmail,
	})

	if _, err := app.EraseUserData(ctx, "u1"); err == nil {
		t.Fatal("erasure with a declared identity but no resolver succeeded (must fail loud)")
	}
	if _, err := app.EraseUserData(ctx, "u1", WithEraseDryRun()); err == nil {
		t.Fatal("dry-run with a declared identity but no resolver succeeded (must fail loud)")
	}
}

// The resolved value is BOUND, not interpolated into SQL. An email containing
// a single quote (o'brien@x.test) must erase correctly, neither breaking the
// statement nor injecting past the match. Interpolating it would syntax-error
// the DELETE or delete more than intended.
func TestEraseUserData_EmailIdentityBindsQuotedValue(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("seed: %v\nquery: %s", err, q)
		}
	}
	exec(`INSERT INTO auth_users (id, email) VALUES ('u1',$1),('u2',$2)`, "o'brien@x.test", "u2@x.test")
	exec(`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES ($1,$3,0),($2,$4,0)`,
		"tok-u1", "tok-u2", "o'brien@x.test", "u2@x.test")
	registerMagicLinkEraseScenario(t)

	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatalf("EraseUserData u1 (quoted email): %v", err)
	}
	// The quoted-email token is gone; the other user's token survives (no
	// injection widened the delete).
	if got := countWhere(t, db, "magic_link_tokens", "email", "o'brien@x.test"); got != 0 {
		t.Errorf("o'brien token after erase = %d, want 0 (quote must not break the bind)", got)
	}
	if got := countWhere(t, db, "magic_link_tokens", "email", "u2@x.test"); got != 1 {
		t.Errorf("u2 token after erase = %d, want 1 (quote must not inject past the match)", got)
	}
}

// A user row stored before canonicalization still reaches its tokens,
// which hold the canonical address: the resolver's Canonicalize rewrites
// the bound value. One returning "" binds the raw value.
func TestEraseUserData_EmailIdentityCanonicalizes(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO auth_users (id, email) VALUES ('u1','Mixed@X.test'),('u2','Raw@X.test'),('u3','other@x.test')`,
		`INSERT INTO magic_link_tokens (token, email, expires_at) VALUES
			('a','magiclink:mixed@x.test',0),('b','magiclink:Raw@X.test',0),('c','magiclink:other@x.test',0)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	datexport.Reset(t)
	datexport.RegisterIdentityResolver(datexport.IdentityEmail, datexport.DataIdentityResolver{
		Table: "auth_users", IDColumn: "id", ValueColumn: "email",
		Canonicalize: func(s string) string {
			if strings.HasPrefix(s, "Raw") {
				return ""
			}
			return strings.ToLower(s)
		},
	})
	datexport.RegisterEraser(datexport.DataEraser{
		Name: "ml", Source: "auth", Table: "magic_link_tokens", Column: "email",
		Mode: datexport.EraseDelete, Identity: datexport.IdentityEmail, ValuePrefix: "magiclink:",
	})
	for _, id := range []string{"u1", "u2"} {
		if _, err := app.EraseUserData(ctx, id); err != nil {
			t.Fatalf("EraseUserData %s: %v", id, err)
		}
	}
	for val, want := range map[string]int{
		"magiclink:mixed@x.test": 0, "magiclink:Raw@X.test": 0, "magiclink:other@x.test": 1,
	} {
		if got := countWhere(t, db, "magic_link_tokens", "email", val); got != want {
			t.Errorf("rows for %q = %d, want %d", val, got, want)
		}
	}
}

// A store eraser with EraseResolved gets the identities the erasure
// resolved before its SQL part deleted the user row they come from.
func TestEraseUserData_StoreEraserGetsResolvedIdentities(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`); err != nil {
		t.Fatal(err)
	}
	registerMagicLinkEraseScenario(t)
	var got []datexport.ErasedUser
	_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: "mem", Source: "test",
		EraseResolved: func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
			got = append(got, u)
			return 0, nil
		}})
	for _, dry := range []bool{true, false} {
		var opts []EraseOption
		if dry {
			opts = append(opts, WithEraseDryRun())
		}
		if _, err := app.EraseUserData(ctx, "u1", opts...); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 2 {
		t.Fatalf("store eraser ran %d times, want 2 (dry run, erase)", len(got))
	}
	for i, u := range got {
		if email, ok := u.Identity(datexport.IdentityEmail); u.ID != "u1" || !ok || email != "u1@x.test" {
			t.Errorf("run %d got %+v", i, u)
		}
	}
	if n := countWhere(t, db, "auth_users", "id", "u1"); n != 0 {
		t.Fatalf("the user row should be gone by the store eraser's run: %d", n)
	}
}

// A store eraser that fails gets the same identities on the retry, though
// the first run's SQL part deleted the user row they were read from; once
// every store erased, nothing of them is kept.
func TestEraseUserData_RetryKeepsResolvedIdentities(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`); err != nil {
		t.Fatal(err)
	}
	registerMagicLinkEraseScenario(t)
	var got []datexport.ErasedUser
	fail := true
	_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: "flaky", Source: "test",
		EraseResolved: func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
			got = append(got, u)
			if fail {
				return 0, errors.New("store down")
			}
			return 1, nil
		}})
	if _, err := app.EraseUserData(ctx, "u1"); err == nil {
		t.Fatal("a failed store eraser did not fail the erasure")
	}
	if n := countWhere(t, db, "auth_users", "id", "u1"); n != 0 {
		t.Fatalf("the first run should have deleted the user row: %d", n)
	}
	fail = false
	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("store eraser ran %d times, want 2", len(got))
	}
	if email, ok := got[1].Identity(datexport.IdentityEmail); !ok || email != "u1@x.test" {
		t.Fatalf("the retry got %+v, want the email the first run resolved", got[1])
	}
	if n := countWhere(t, db, eraseIdentitiesTable, "user_id", "u1"); n != 0 {
		t.Fatalf("identities still kept after every store erased: %d", n)
	}
}

// The identities a failed erasure keeps belong to its tenant: another
// tenant's erasure of the same user id never reads them.
func TestEraseUserData_KeptIdentitiesArePerTenant(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@a.test')`); err != nil {
		t.Fatal(err)
	}
	registerMagicLinkEraseScenario(t)
	var got []datexport.ErasedUser
	fail := true
	_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: "flaky", Source: "test",
		EraseResolved: func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
			got = append(got, u)
			if fail {
				return 0, errors.New("store down")
			}
			return 0, nil
		}})
	if _, err := app.EraseUserData(ctx, "u1", WithEraseTenant("a")); err == nil {
		t.Fatal("a failed store eraser did not fail the erasure")
	}
	fail = false
	if _, err := app.EraseUserData(ctx, "u1", WithEraseTenant("b")); err != nil {
		t.Fatal(err)
	}
	if _, ok := got[1].Identity(datexport.IdentityEmail); ok {
		t.Fatalf("tenant b's erasure got tenant a's kept identity: %+v", got[1])
	}
	if _, err := app.EraseUserData(ctx, "u1", WithEraseTenant("a")); err != nil {
		t.Fatal(err)
	}
	if email, _ := got[2].Identity(datexport.IdentityEmail); email != "u1@a.test" {
		t.Fatalf("tenant a's retry got %+v", got[2])
	}
}

// An erasure whose store erasers all succeed writes nothing for a retry
// and needs no DDL: the kept-identities table is not created.
func TestEraseUserData_SuccessKeepsNoIdentities(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO auth_users (id, email) VALUES ('u1','u1@x.test')`); err != nil {
		t.Fatal(err)
	}
	registerMagicLinkEraseScenario(t)
	_, _ = datexport.RegisterStoreEraser(datexport.StoreEraser{Name: "ok", Source: "test",
		EraseResolved: func(context.Context, datexport.ErasedUser, bool) (int, error) { return 0, nil }})
	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, eraseIdentitiesTable).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%s created by an erasure that did not fail: %d %v", eraseIdentitiesTable, n, err)
	}
}

// A kept identity past its expiry is not handed to a retry.
func TestEraseUserData_KeptIdentitiesExpire(t *testing.T) {
	app, db := newIdentityEraseApp(t)
	defer db.Close()
	createMagicLinkTables(t, db)
	ctx := context.Background()
	registerMagicLinkEraseScenario(t)
	var got []datexport.ErasedUser
	regStore(t, datexport.StoreEraser{Name: "late", Source: "test",
		EraseResolved: func(_ context.Context, u datexport.ErasedUser, _ bool) (int, error) {
			got = append(got, u)
			return 0, nil
		}})
	seedRetention(t, db, "", "u1", "late", "u1@x.test", time.Now().Add(-time.Hour))
	if _, err := app.EraseUserData(ctx, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := got[0].Identity(datexport.IdentityEmail); ok {
		t.Fatalf("an expired kept identity reached the store: %+v", got[0])
	}
}

// seedRetention writes one kept identity as a failed erasure would, for
// the store registered with Source "test" and Name store.
func seedRetention(t *testing.T, db *sql.DB, tenant, user, store, email string, expires time.Time) {
	t.Helper()
	seedRetentionKind(t, db, tenant, user, store, datexport.IdentityEmail, email, expires)
}

func seedRetentionKind(t *testing.T, db *sql.DB, tenant, user, store string, kind datexport.IdentityKind, value string, expires time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, eraseIdentitiesDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO `+eraseIdentitiesTable+` (tenant, user_id, store, kind, value, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		tenant, user, "4:test/"+store, int64(kind), value, expires.Unix()); err != nil {
		t.Fatal(err)
	}
}
