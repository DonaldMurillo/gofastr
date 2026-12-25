package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const (
	failLegacyPragmaDriver = "sqlite3-fail-legacy-pragma"
	sweepFailFKOnDriver    = "sqlite3-sweep-fail-fk-on"
	sweepFailRenameDriver  = "sqlite3-sweep-fail-rename"
)

var (
	errLegacyPragmaInjected = errors.New("injected: legacy_alter_table refused")
	errSweepInjected        = errors.New("injected by the sweep test driver")
)

type stopAfter string

type sqliteFaultDriver struct {
	driver.Driver
	fail func(string) error
}

type sqliteFaultConn struct {
	driver.Conn
	fail func(string) error
}

func init() {
	probe, err := sql.Open("sqlite3", "file::memory:")
	if err != nil {
		panic(err)
	}
	base := probe.Driver()
	_ = probe.Close()
	reg := func(name string, fail func(string) error) { sql.Register(name, sqliteFaultDriver{base, fail}) }
	reg(failLegacyPragmaDriver, func(q string) error {
		if strings.EqualFold(strings.TrimSpace(q), "PRAGMA legacy_alter_table=ON") {
			return errLegacyPragmaInjected
		}
		return nil
	})
	reg(sweepFailFKOnDriver, func(q string) error {
		if strings.EqualFold(strings.TrimSpace(q), "PRAGMA foreign_keys=on") {
			return errSweepInjected
		}
		return nil
	})
	reg(sweepFailRenameDriver, func(q string) error {
		if strings.HasPrefix(q, "ALTER TABLE") && strings.Contains(q, "__gofastr_repair") {
			return errSweepInjected
		}
		return nil
	})
}

func (d sqliteFaultDriver) Open(name string) (driver.Conn, error) {
	c, err := d.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return sqliteFaultConn{c, d.fail}, nil
}

func (c sqliteFaultConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if err := c.fail(q); err != nil {
		return nil, err
	}
	ec, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	res, err := ec.ExecContext(ctx, q, args)
	if stop, ok := ctx.Value(stopAfter(q)).(context.CancelFunc); ok && err == nil {
		stop()
		return nil, ctx.Err()
	}
	return res, err
}

func legacyDB(t *testing.T, ddl ...string) *sql.DB {
	t.Helper()
	return legacyDBOn(t, "sqlite3", ddl...)
}

func legacyDBOn(t *testing.T, driverName string, ddl ...string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driverName, "file:"+filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys=off"); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range ddl {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%v\nwhile running: %s", err, stmt)
		}
	}
	return db
}

func defineTaskEntity(t *testing.T, idType schema.FieldType) *entity.Entity {
	t.Helper()
	return entity.Define("tasks", entity.EntityConfig{
		Table:     "tasks",
		Scope:     &entity.ScopeConfig{OwnerField: "user_id"},
		Fields:    []schema.Field{{Name: "id", Type: idType}, {Name: "user_id", Type: schema.String}, {Name: "title", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("user", "users", "user_id")},
	}.WithTimestamps(false))
}

func taskEntity(t *testing.T) *entity.Entity        { return defineTaskEntity(t, schema.String) }
func autoIncTaskEntity(t *testing.T) *entity.Entity { return defineTaskEntity(t, schema.Int) }

func usersEntity(t *testing.T) *entity.Entity {
	t.Helper()
	return entity.Define("users", entity.EntityConfig{
		Table:  "users",
		Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}},
	}.WithTimestamps(false))
}

func qualifiedTaskEntity(t *testing.T, table string) testReg {
	ent := taskEntity(t)
	ent.Config.Table = table
	return testReg{"tasks": ent}
}

func countRow(t *testing.T, db *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func mustFindOneStale(t *testing.T, db *sql.DB, reg entity.Registry) []StaleOwnerFK {
	t.Helper()
	stale, err := FindStaleOwnerForeignKeys(context.Background(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 1 {
		t.Fatalf("found %d stale keys, want 1: %+v", len(stale), stale)
	}
	return stale
}

func findAndRepairTasks(t *testing.T, db *sql.DB, reg entity.Registry) []StaleOwnerFK {
	t.Helper()
	stale := mustFindOneStale(t, db, reg)
	if err := RepairStaleOwnerForeignKeys(context.Background(), db, stale); err != nil {
		t.Fatalf("repair: %v", err)
	}
	return stale
}

func repairedTasksDB(t *testing.T) *sql.DB {
	t.Helper()
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
	)
	findAndRepairTasks(t, db, testReg{"tasks": taskEntity(t)})
	return db
}

func assertSQLitePragma(t *testing.T, db *sql.DB, name string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow("PRAGMA " + name).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("PRAGMA %s = %d, want %d", name, got, want)
	}
}

func enforcing(t *testing.T, db *sql.DB) bool {
	t.Helper()
	var on bool
	if err := db.QueryRow("PRAGMA foreign_keys").Scan(&on); err != nil {
		t.Fatal(err)
	}
	return on
}

func repairAndAssertCreatable(t *testing.T, db *sql.DB) {
	t.Helper()
	findAndRepairTasks(t, db, testReg{"tasks": taskEntity(t)})
	var title string
	if err := db.QueryRow(`SELECT title FROM tasks WHERE id='t1'`).Scan(&title); err != nil || title != "kept" {
		t.Errorf("row lost in the rebuild: %q %v", title, err)
	}
	sweepExec(t, db, "PRAGMA foreign_keys=on", `INSERT INTO tasks (id, user_id, title) VALUES ('t2','auth-user-2','new')`)
}

func assertColumnType(t *testing.T, db *sql.DB, table, column, want string) {
	t.Helper()
	rows, err := db.Query(`SELECT name, type FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			t.Fatal(err)
		}
		if name == column {
			if typ != want {
				t.Errorf("column %q declared type %q, want %q", column, typ, want)
			}
			return
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate rows: %v", err)
	}
	t.Errorf("column %q not found after the rebuild", column)
}

func tableDDLSQL(t *testing.T, db *sql.DB, table string) string {
	t.Helper()
	var ddl string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&ddl); err != nil {
		t.Fatal(err)
	}
	return ddl
}

func TestRepairOwnerFKUnblocksCreates(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT DEFAULT 'untitled', FOREIGN KEY (user_id) REFERENCES users(id))`,
		`CREATE INDEX idx_tasks_title ON tasks(title)`,
		`INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','existing')`,
	)
	reg := testReg{"tasks": taskEntity(t)}
	stale := mustFindOneStale(t, db, reg)
	if stale[0].Column != "user_id" || stale[0].References != "users" {
		t.Errorf("finding = %+v, want user_id -> users", stale[0])
	}
	sweepExec(t, db, "PRAGMA foreign_keys=on")
	if _, err := db.Exec(`INSERT INTO tasks (id, user_id, title) VALUES ('t2','auth-user-2','new')`); err == nil {
		t.Fatal("stale constraint did not refuse create")
	}
	if err := RepairStaleOwnerForeignKeys(context.Background(), db, stale); err != nil {
		t.Fatalf("repair: %v", err)
	}
	sweepExec(t, db, `INSERT INTO tasks (id, user_id, title) VALUES ('t2','auth-user-2','new')`)
	if n := countRow(t, db, `SELECT COUNT(*) FROM tasks`); n != 2 {
		t.Errorf("row count = %d, want 2", n)
	}
	if n := countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_tasks_title'`); n != 1 {
		t.Error("idx_tasks_title did not survive the rebuild")
	}
	ddl := tableDDLSQL(t, db, "tasks")
	if !strings.Contains(ddl, "'untitled'") || !strings.Contains(strings.ToUpper(ddl), "NOT NULL") {
		t.Errorf("DEFAULT or NOT NULL lost in rebuild:\n%s", ddl)
	}
	if after, err := FindStaleOwnerForeignKeys(context.Background(), db, reg); err != nil || len(after) != 0 {
		t.Errorf("post-repair scan = %+v, %v", after, err)
	}
}

func TestRepairOwnerFKHandlesTheInlineSpelling(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE, title TEXT)`,
		`INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','x')`,
	)
	findAndRepairTasks(t, db, testReg{"tasks": taskEntity(t)})
	sweepExec(t, db, "PRAGMA foreign_keys=on", `INSERT INTO tasks (id, user_id, title) VALUES ('t2','auth-user-2','y')`)
	if ddl := tableDDLSQL(t, db, "tasks"); !strings.Contains(strings.ToUpper(ddl), "NOT NULL") {
		t.Errorf("NOT NULL stripped along with REFERENCES:\n%s", ddl)
	}
}

func TestRepairOwnerFKKeepsOtherForeignKeys(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE projects (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, project_id TEXT NOT NULL, title TEXT,
			FOREIGN KEY (user_id) REFERENCES users(id), FOREIGN KEY (project_id) REFERENCES projects(id))`,
		`INSERT INTO projects (id) VALUES ('p1')`,
		`INSERT INTO tasks (id, user_id, project_id) VALUES ('t1','auth-user-1','p1')`,
	)
	ent := entity.Define("tasks", entity.EntityConfig{
		Table:     "tasks",
		Scope:     &entity.ScopeConfig{OwnerField: "user_id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String}, {Name: "user_id", Type: schema.String}, {Name: "project_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("user", "users", "user_id"), entity.BelongsTo("project", "projects", "project_id")},
	}.WithTimestamps(false))
	findAndRepairTasks(t, db, testReg{"tasks": ent})
	sweepExec(t, db, "PRAGMA foreign_keys=on", `INSERT INTO tasks (id, user_id, project_id) VALUES ('t2','auth-user-2','p1')`)
	if _, err := db.Exec(`INSERT INTO tasks (id, user_id, project_id) VALUES ('t3','auth-user-3','nope')`); err == nil {
		t.Error("repair dropped the project_id foreign key too")
	}
}

func TestRepairRestoresForeignKeyEnforcement(t *testing.T) {
	assertSQLitePragma(t, repairedTasksDB(t), "foreign_keys", 1)
}

func TestRepairRestoresLegacyAlterTable(t *testing.T) {
	assertSQLitePragma(t, repairedTasksDB(t), "legacy_alter_table", 0)
}

func TestFindStaleOwnerFKIsQuietOnACleanSchema(t *testing.T) {
	db := legacyDB(t, `CREATE TABLE users (id TEXT PRIMARY KEY)`, `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	if stale, err := FindStaleOwnerForeignKeys(context.Background(), db, testReg{"tasks": taskEntity(t)}); err != nil || len(stale) != 0 {
		t.Fatalf("clean schema reported %+v, %v", stale, err)
	}
	if err := RepairStaleOwnerForeignKeys(context.Background(), db, nil); err != nil {
		t.Errorf("repairing nothing returned %v", err)
	}
}

func TestDDLWithoutForeignKeyOnEdgeCases(t *testing.T) {
	cases := []struct {
		name      string
		ddl       string
		want      bool
		mustKeep  []string
		mustDrop  []string
		wantError bool
	}{
		{"table-level key", `CREATE TABLE tasks (id TEXT, user_id TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`, true, []string{"user_id TEXT"}, []string{"FOREIGN KEY"}, false},
		{"named constraint", `CREATE TABLE tasks (id TEXT, user_id TEXT, CONSTRAINT fk_owner FOREIGN KEY (user_id) REFERENCES users(id))`, true, nil, []string{"fk_owner", "FOREIGN KEY"}, false},
		{"quoted column in the key", `CREATE TABLE tasks (id TEXT, "user_id" TEXT, FOREIGN KEY ("user_id") REFERENCES users(id))`, true, nil, []string{"FOREIGN KEY"}, false},
		{"composite key is left alone", `CREATE TABLE tasks (id TEXT, user_id TEXT, org TEXT, FOREIGN KEY (user_id, org) REFERENCES memberships(user_id, org))`, false, nil, nil, false},
		{"commas inside a CHECK and a string default", `CREATE TABLE tasks (id TEXT, kind TEXT DEFAULT 'a,b' CHECK (kind IN ('a,b','c')), user_id TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`, true, []string{"'a,b'", "CHECK (kind IN ('a,b','c'))"}, []string{"FOREIGN KEY"}, false},
		{"inline reference with an action", `CREATE TABLE tasks (id TEXT, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE SET NULL, title TEXT)`, true, []string{"user_id TEXT NOT NULL", "title TEXT"}, []string{"REFERENCES", "ON DELETE"}, false},
		{"a column named self_references", `CREATE TABLE tasks (id TEXT, self_references TEXT, user_id TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`, true, []string{"self_references TEXT"}, nil, false},
		{"no key on the owner column", `CREATE TABLE tasks (id TEXT, user_id TEXT, project_id TEXT, FOREIGN KEY (project_id) REFERENCES projects(id))`, false, nil, nil, false},
		{"not a column list at all", `CREATE TABLE tasks`, false, nil, nil, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkDDLRewriteCase(t, tc.ddl, tc.want, tc.wantError, tc.mustKeep, tc.mustDrop)
		})
	}
}

func checkDDLRewriteCase(t *testing.T, ddl string, want, wantErr bool, mustKeep, mustDrop []string) {
	t.Helper()
	got, removed, err := ddlWithoutForeignKeyOn(ddl, "user_id", "tasks__new")
	if wantErr {
		if err == nil {
			t.Fatal("want error for unparseable DDL")
		}
		return
	}
	if err != nil || removed != want {
		t.Fatalf("removed=%v want %v err=%v (result: %s)", removed, want, err, got)
	}
	if !removed {
		return
	}
	for _, keep := range mustKeep {
		if !strings.Contains(got, keep) {
			t.Errorf("rebuild lost %q:\n%s", keep, got)
		}
	}
	for _, drop := range mustDrop {
		if strings.Contains(strings.ToUpper(got), strings.ToUpper(drop)) {
			t.Errorf("%q survived rewrite:\n%s", drop, got)
		}
	}
	if !strings.Contains(got, "tasks__new") {
		t.Errorf("replacement not renamed:\n%s", got)
	}
}

func TestRewrittenDDLIsValidSQLite(t *testing.T) {
	ddls := []string{
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT DEFAULT 'x', FOREIGN KEY (user_id) REFERENCES users(id))`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES users(id) ON UPDATE CASCADE ON DELETE NO ACTION, n INTEGER)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, kind TEXT CHECK (kind IN ('a,b','c')), user_id TEXT, CONSTRAINT fk FOREIGN KEY (user_id) REFERENCES users(id)) WITHOUT ROWID`,
	}
	db := legacyDB(t, `CREATE TABLE users (id TEXT PRIMARY KEY)`)
	for i, ddl := range ddls {
		rewritten, removed, err := ddlWithoutForeignKeyOn(ddl, "user_id", "probe")
		if err != nil || !removed {
			t.Fatalf("case %d: removed=%v err=%v", i, removed, err)
		}
		sweepExec(t, db, rewritten)
		if n := countRow(t, db, `SELECT COUNT(*) FROM pragma_foreign_key_list('probe') WHERE "from"='user_id'`); n != 0 {
			t.Errorf("case %d: key survived rewrite", i)
		}
		sweepExec(t, db, `DROP TABLE probe`)
	}
}

func TestRepairSurvivesSQLCommentsInStoredDDL(t *testing.T) {
	cases := map[string]string{
		"line comment with a comma": `CREATE TABLE tasks (id TEXT PRIMARY KEY, -- the pk, obviously
			user_id TEXT NOT NULL, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
		"comment above the owner column": `CREATE TABLE tasks (id TEXT PRIMARY KEY,
			-- the owner, stamped from the session
			user_id TEXT NOT NULL REFERENCES users(id), title TEXT)`,
		"block comment holding a comma and a keyword": `CREATE TABLE tasks (id TEXT PRIMARY KEY,
			/* user_id, title: FOREIGN KEY (title) REFERENCES nope(id) */
			user_id TEXT NOT NULL, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
		"comment naming a column that does not exist": `CREATE TABLE tasks (id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL, -- references users(id), historically
			title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
	}
	for name, ddl := range cases {
		t.Run(name, func(t *testing.T) {
			db := legacyDB(t, `CREATE TABLE users (id TEXT PRIMARY KEY)`, ddl, `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`)
			repairAndAssertCreatable(t, db)
			cols := sweepColumns(t, db, "tasks")
			if len(cols) != 3 || cols["id"] == "" || cols["user_id"] == "" || cols["title"] == "" {
				t.Errorf("columns after rebuild = %v, want {id, user_id, title}", cols)
			}
		})
	}
}

func TestRepairPreservesLiteralsAfterAnInlineForeignKey(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES users(id) ON DELETE CASCADE DEFAULT 'guest  account', note TEXT DEFAULT 'two  spaces' CHECK (note <> 'a  b'))`,
	)
	findAndRepairTasks(t, db, testReg{"tasks": taskEntity(t)})
	ddl := tableDDLSQL(t, db, "tasks")
	for _, want := range []string{"'guest  account'", "'two  spaces'", "'a  b'"} {
		if !strings.Contains(ddl, want) {
			t.Errorf("rebuild altered literal %q:\n%s", want, ddl)
		}
	}
	sweepExec(t, db, `INSERT INTO tasks (id) VALUES ('t1')`)
	var got string
	if err := db.QueryRow(`SELECT user_id FROM tasks WHERE id='t1'`).Scan(&got); err != nil || got != "guest  account" {
		t.Errorf("default stored as %q (%v), want 'guest  account'", got, err)
	}
}

func TestFindStaleOwnerFKIgnoresACompositeKey(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE memberships (user_id TEXT, org TEXT, PRIMARY KEY (user_id, org))`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, org TEXT, FOREIGN KEY (user_id, org) REFERENCES memberships(user_id, org))`,
	)
	if stale, err := FindStaleOwnerForeignKeys(context.Background(), db, testReg{"tasks": taskEntity(t)}); err != nil || len(stale) != 0 {
		t.Errorf("composite key reported as stale: %+v, %v", stale, err)
	}
}

func TestFindStaleOwnerFKStillFindsTheSingleColumnKey(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE memberships (user_id TEXT, org TEXT, PRIMARY KEY (user_id, org))`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, org TEXT,
			FOREIGN KEY (user_id, org) REFERENCES memberships(user_id, org), FOREIGN KEY (user_id) REFERENCES users(id))`,
	)
	if stale := mustFindOneStale(t, db, testReg{"tasks": taskEntity(t)}); stale[0].References != "users" {
		t.Errorf("reported %q instead of users", stale[0].References)
	}
}

func TestRepairRestoresEnforcementOnTheFailurePath(t *testing.T) {
	db := legacyDB(t, `CREATE TABLE users (id TEXT PRIMARY KEY)`)
	if err := RepairStaleOwnerForeignKeys(context.Background(), db, []StaleOwnerFK{{Entity: "ghosts", Table: "ghosts", Column: "user_id", References: "users"}}); err == nil {
		t.Fatal("repairing a nonexistent table reported success")
	}
	assertSQLitePragma(t, db, "foreign_keys", 1)
}

func TestRepairSurvivesADependentView(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
		`CREATE VIEW open_tasks AS SELECT id, title FROM tasks`,
		`CREATE INDEX idx_tasks_title ON tasks(title)`,
		`INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`,
	)
	repairAndAssertCreatable(t, db)
	var title string
	if err := db.QueryRow(`SELECT title FROM open_tasks WHERE id='t1'`).Scan(&title); err != nil || title != "kept" {
		t.Fatalf("dependent view returned %q (%v), want kept", title, err)
	}
}

func TestRepairHandlesAwkwardButLegalDDL(t *testing.T) {
	cases := []struct {
		name       string
		parent     string
		ddl        string
		seed       string
		rejectNull bool
		wantType   string
	}{
		{"quoted owner column with an inline key", `CREATE TABLE users (id TEXT PRIMARY KEY)`, `CREATE TABLE tasks ("id" TEXT PRIMARY KEY, "user_id" TEXT NOT NULL REFERENCES users(id), "title" TEXT)`, `INSERT INTO tasks ("id", "user_id", "title") VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"modifier wrapped across lines", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT REFERENCES users(id)\n\t\tON DELETE\n\t\tCASCADE,\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a letter whose uppercase has another length, kullanıcı", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (id TEXT PRIMARY KEY, title TEXT, user_id TEXT NOT NULL /* kullanıcı */ REFERENCES users(id) ON DELETE CASCADE)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a letter whose uppercase has another length, ɐ", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (id TEXT PRIMARY KEY, title TEXT, user_id TEXT NOT NULL /* ɐ */ REFERENCES users(id) ON DELETE CASCADE)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a line comment before REFERENCES, owner column last", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\ttitle TEXT,\n\tuser_id TEXT -- stamped from the session\n\t\tREFERENCES users(id) NOT NULL\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, true, ""},
		{"a line comment before REFERENCES, owner column mid-list", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT -- stamped from the session\n\t\tREFERENCES users(id),\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"REFERENCES a quoted table name with a space", `CREATE TABLE "user table" (id TEXT PRIMARY KEY)`, `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES "user table"(id), title TEXT)`, `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a comment between the target and the key's modifiers", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT REFERENCES users(id) -- why\n\t\tON DELETE CASCADE,\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"table-level CONSTRAINT with a quoted name holding a space", `CREATE TABLE users (id TEXT PRIMARY KEY)`, `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, CONSTRAINT "fk owner" FOREIGN KEY (user_id) REFERENCES users(id))`, `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"table-level FOREIGN KEY wrapped across lines", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT,\n\ttitle TEXT,\n\tFOREIGN\n\t\tKEY (user_id) REFERENCES users(id)\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a comment between two of the key's modifiers", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT REFERENCES users(id) ON DELETE CASCADE -- why\n\t\tON UPDATE CASCADE,\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a comment INSIDE a modifier/before DELETE", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT REFERENCES users(id) ON /* n */ DELETE CASCADE,\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a comment INSIDE a modifier/before CASCADE", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT REFERENCES users(id) ON DELETE /* n */ CASCADE,\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
		{"a comment butted against a modifier with no space", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT REFERENCES users(id) ON DELETE CASCADE-- why\n\t,\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, "TEXT"},
		{"a trailing line comment before the list comma", `CREATE TABLE users (id TEXT PRIMARY KEY)`, "CREATE TABLE tasks (\n\tid TEXT PRIMARY KEY,\n\tuser_id TEXT REFERENCES users(id) NOT NULL -- why\n\t,\n\ttitle TEXT\n)", `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, true, ""},
		{"MATCH taking a quoted name with a space", `CREATE TABLE users (id TEXT PRIMARY KEY)`, `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES users(id) MATCH "legacy mode" ON DELETE CASCADE, title TEXT)`, `INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','kept')`, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := legacyDB(t, tc.parent, tc.ddl, tc.seed)
			repairAndAssertCreatable(t, db)
			if tc.rejectNull {
				if _, err := db.Exec(`INSERT INTO tasks (id, title) VALUES ('t-null','no owner')`); err == nil {
					t.Error("NOT NULL was dropped by the rebuild")
				}
			}
			if tc.wantType != "" {
				assertColumnType(t, db, "tasks", "user_id", tc.wantType)
			}
		})
	}
}

func TestRepairRestoresEnforcementWhenTheSecondPragmaFails(t *testing.T) {
	db := legacyDBOn(t, failLegacyPragmaDriver,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
	)
	stale := mustFindOneStale(t, db, testReg{"tasks": taskEntity(t)})
	err := RepairStaleOwnerForeignKeys(context.Background(), db, stale)
	if err == nil || !strings.Contains(err.Error(), errLegacyPragmaInjected.Error()) {
		t.Fatalf("got %v, want %v", err, errLegacyPragmaInjected)
	}
	assertSQLitePragma(t, db, "foreign_keys", 1)
	assertSQLitePragma(t, db, "legacy_alter_table", 0)
}

func TestForeignKeysComeBackWhenTheContextEndsAsTheyGoOff(t *testing.T) {
	const off = "PRAGMA foreign_keys=off"
	db := legacyDBOn(t, failLegacyPragmaDriver, "PRAGMA foreign_keys=on")
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, stop := context.WithCancel(t.Context())
	err = withoutForeignKeys(context.WithValue(ctx, stopAfter(off), stop), conn, func() error {
		t.Error("went on")
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
	if on, err := enforcesForeignKeys(t.Context(), conn); err != nil || !on {
		t.Errorf("foreign keys are on: %v, %v", on, err)
	}
}

func TestRepairRestoresEnforcementAfterASuccessfulRun(t *testing.T) {
	db := repairedTasksDB(t)
	assertSQLitePragma(t, db, "foreign_keys", 1)
	assertSQLitePragma(t, db, "legacy_alter_table", 0)
}

func TestRepairCopiesAColumnNameHoldingAQuote(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES users(id), "we""ird" TEXT)`,
		`INSERT INTO tasks (id, user_id, "we""ird") VALUES ('t1','auth-user-1','kept')`,
	)
	findAndRepairTasks(t, db, testReg{"tasks": taskEntity(t)})
	var got string
	if err := db.QueryRow(`SELECT "we""ird" FROM tasks WHERE id='t1'`).Scan(&got); err != nil || got != "kept" {
		t.Errorf("row lost in rebuild: %q %v", got, err)
	}
}

func TestRepairKeepsTheAutoincrementHighWaterMark(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT REFERENCES users(id), title TEXT)`,
		`INSERT INTO tasks (user_id, title) VALUES ('auth-user-1','one'), ('auth-user-1','two'), ('auth-user-1','three')`,
		`DELETE FROM tasks WHERE title='three'`,
	)
	findAndRepairTasks(t, db, testReg{"tasks": autoIncTaskEntity(t)})
	sweepExec(t, db, `INSERT INTO tasks (user_id, title) VALUES ('auth-user-2','four')`)
	if id := countRow(t, db, `SELECT id FROM tasks WHERE title='four'`); id != 4 {
		t.Errorf("new row got id %d, want 4", id)
	}
}

func TestRepairOwnerFKIgnoresTableCase(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
		`CREATE INDEX idx_tasks_title ON tasks(title)`,
	)
	findAndRepairTasks(t, db, qualifiedTaskEntity(t, "Tasks"))
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_tasks_title'`) != 1 {
		t.Fatal("index was not replayed")
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='tasks'`) != 1 {
		t.Fatal("table lost its stored spelling")
	}
}

func TestBootWarnsOnStaleOwnerFK(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
	)
	buf := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: testReg{"tasks": taskEntity(t), "users": usersEntity(t)}}); err != nil {
		t.Fatalf("boot failed: %v", err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "tasks") || !strings.Contains(logs, "migrate repair") {
		t.Errorf("warning missing table or fix hint:\n%s", logs)
	}
}

func TestBootCleanDBNoOwnerWarning(t *testing.T) {
	db := legacyDB(t, `CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`, `CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT)`)
	buf := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: testReg{"tasks": taskEntity(t), "users": usersEntity(t)}}); err != nil {
		t.Fatalf("boot failed: %v", err)
	}
	if strings.Contains(buf.String(), "owner column") {
		t.Errorf("clean DB produced owner-key warning:\n%s", buf.String())
	}
}

func TestBootScanErrorIsNotFatal(t *testing.T) {
	db := legacyDB(t, `CREATE TABLE users (id TEXT PRIMARY KEY)`)
	bad := &entity.Entity{Config: entity.EntityConfig{Name: "bad", Table: "tasks x", Scope: &entity.ScopeConfig{OwnerField: "user_id"}}}
	buf := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: testReg{"bad": bad}}); err != nil {
		t.Fatalf("scan error failed boot: %v", err)
	}
	if !strings.Contains(buf.String(), "could not scan") {
		t.Errorf("scan error swallowed silently:\n%s", buf.String())
	}
}

func TestRepairOwnerFKQualifiedTable(t *testing.T) {
	t.Run("main", func(t *testing.T) {
		db := legacyDB(t,
			`CREATE TABLE users (id TEXT PRIMARY KEY)`,
			`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
			`CREATE INDEX idx_tasks_title ON tasks(title)`,
			`INSERT INTO tasks VALUES ('t1', 'auth-user-1', 'x')`,
		)
		findAndRepairTasks(t, db, qualifiedTaskEntity(t, "main.tasks"))
		if n := countRow(t, db, `SELECT COUNT(*) FROM pragma_foreign_key_list('tasks')`); n != 0 {
			t.Fatalf("tasks still holds %d foreign key(s)", n)
		}
		if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_tasks_title'`) != 1 {
			t.Fatal("index not replayed")
		}
		if n := countRow(t, db, `SELECT COUNT(*) FROM tasks`); n != 1 {
			t.Fatalf("tasks rows = %d, want 1", n)
		}
	})
	t.Run("attached", testRepairOwnerFKAttached)
	t.Run("attached violation is reported", func(t *testing.T) {
		db := legacyDB(t,
			`ATTACH DATABASE ':memory:' AS aux`,
			`CREATE TABLE aux.users (id TEXT PRIMARY KEY)`,
			`CREATE TABLE aux.projects (id TEXT PRIMARY KEY)`,
			`CREATE TABLE aux.tasks (id TEXT PRIMARY KEY, user_id TEXT, project_id TEXT,
				FOREIGN KEY (user_id) REFERENCES users(id), FOREIGN KEY (project_id) REFERENCES projects(id))`,
			`INSERT INTO aux.tasks VALUES ('t1', 'auth-user-1', 'no-such-project')`,
		)
		stale := mustFindOneStale(t, db, qualifiedTaskEntity(t, "aux.tasks"))
		if err := RepairStaleOwnerForeignKeys(context.Background(), db, stale); err == nil || !strings.Contains(err.Error(), "violation") {
			t.Fatalf("repair = %v, want violation error", err)
		}
	})
}

func testRepairOwnerFKAttached(t *testing.T) {
	db := legacyDB(t,
		`ATTACH DATABASE ':memory:' AS aux`,
		`CREATE TABLE main.counter (id INTEGER PRIMARY KEY AUTOINCREMENT)`,
		`INSERT INTO main.counter DEFAULT VALUES`,
		`CREATE TABLE aux.users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE aux.tasks (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
		`CREATE INDEX aux.idx_tasks_title ON tasks(title)`,
		`CREATE TABLE aux.log (n INTEGER)`,
		`CREATE TRIGGER aux.trg_tasks AFTER INSERT ON tasks BEGIN INSERT INTO log VALUES (NEW.id); END`,
		`INSERT INTO aux.tasks (user_id, title) VALUES ('auth-user-1', 'a'), ('auth-user-1', 'b'), ('auth-user-1', 'c')`,
		`DELETE FROM aux.tasks WHERE id = 3`,
	)
	findAndRepairTasks(t, db, qualifiedTaskEntity(t, "aux.Tasks"))
	if n := countRow(t, db, `SELECT COUNT(*) FROM pragma_foreign_key_list('tasks', 'aux')`); n != 0 {
		t.Fatalf("aux.tasks still holds %d foreign key(s)", n)
	}
	for _, name := range []string{"idx_tasks_title", "trg_tasks"} {
		if countRow(t, db, `SELECT COUNT(*) FROM aux.sqlite_master WHERE name = ?`, name) != 1 {
			t.Errorf("%s not replayed into aux", name)
		}
	}
	if n := countRow(t, db, `SELECT COUNT(*) FROM main.sqlite_master WHERE type IN ('table', 'index', 'trigger') AND name NOT IN ('counter', 'sqlite_sequence')`); n != 0 {
		t.Errorf("rebuild left %d object(s) in main", n)
	}
	sweepExec(t, db, `INSERT INTO aux.tasks (user_id, title) VALUES ('auth-user-2', 'd')`)
	if n := countRow(t, db, `SELECT MAX(id) FROM aux.tasks`); n != 4 {
		t.Errorf("next AUTOINCREMENT id = %d, want 4", n)
	}
	if n := countRow(t, db, `SELECT COUNT(*) FROM aux.log`); n != 4 {
		t.Errorf("aux.log rows = %d, want 4", n)
	}
}

func TestOwnerRepairKeepsCaseTriggers(t *testing.T) {
	for _, table := range []string{"tasks", "Tasks", "TASKS"} {
		t.Run(table, func(t *testing.T) {
			db := legacyDB(t,
				`CREATE TABLE users (id TEXT PRIMARY KEY)`,
				`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES users(id), title TEXT)`,
				`CREATE TABLE audit (id TEXT)`,
				`CREATE TRIGGER task_audit AFTER INSERT ON `+table+` BEGIN INSERT INTO audit VALUES (NEW.id); END`,
			)
			findAndRepairTasks(t, db, testReg{"tasks": taskEntity(t)})
			sweepExec(t, db, `INSERT INTO tasks VALUES ('task-1', 'user-1', 'new')`)
			if n := countRow(t, db, `SELECT COUNT(*) FROM audit WHERE id = 'task-1'`); n != 1 {
				t.Fatalf("trigger wrote %d audit rows", n)
			}
		})
	}
}

func TestSweepSQLiteRepairRetiresConnWhenRestoreFails(t *testing.T) {
	db := legacyDBOn(t, sweepFailFKOnDriver,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
	)
	err := RepairStaleOwnerForeignKeys(context.Background(), db, mustFindOneStale(t, db, testReg{"tasks": taskEntity(t)}))
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("want retire error, got %v", err)
	}
	if !enforcing(t, db) {
		t.Error("SECURITY: conn with unrestored foreign_keys returned to pool")
	}
}

func TestSweepSQLiteRestoreSurvivesCancel(t *testing.T) {
	db := legacyDB(t, `CREATE TABLE users (id TEXT PRIMARY KEY)`)
	ctx, cancel := context.WithCancel(context.Background())
	fnErr := errors.New("fn failed")
	err := withSQLiteRebuildConn(ctx, db, func(*sql.Conn) error { cancel(); return fnErr })
	if !errors.Is(err, fnErr) || strings.Contains(err.Error(), "additionally") {
		t.Fatalf("cancelled rebuild did not restore pragmas: %v", err)
	}
}

func TestForeignKeysAreBackAfterAPanic(t *testing.T) {
	db := legacyDB(t)
	func() {
		defer func() { _ = recover() }()
		_ = withSQLiteRebuildConn(t.Context(), db, func(*sql.Conn) error { panic("fn") })
	}()
	if !enforcing(t, db) {
		t.Error("connection returned without foreign keys after panic")
	}
}

func TestConnectionStuckInATransactionIsRetired(t *testing.T) {
	db := legacyDB(t)
	err := withSQLiteRebuildConn(t.Context(), db, func(conn *sql.Conn) error {
		_, err := conn.ExecContext(t.Context(), "BEGIN")
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "retired") {
		t.Errorf("want retire error, got %v", err)
	}
	if !enforcing(t, db) {
		t.Error("connection returned without foreign keys")
	}
}

func TestBootSeesTheKeyAPeerCreatedBeforeTheLock(t *testing.T) {
	task := entity.Define("tasks", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "code", Type: schema.String, Required: true}, {Name: "up", Type: schema.String}},
		PrimaryKey: []string{"code"},
		Relations:  []entity.Relation{entity.BelongsTo("up", "tasks", "up")},
	})
	db := legacyDB(t, "PRAGMA foreign_keys=on")
	ordered, all, err := planEntities(testReg{"tasks": task})
	if err != nil {
		t.Fatal(err)
	}
	b := bootRun{dialect: DialectSQLite, ordered: ordered, all: all}
	if err := b.readTables(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	sweepExec(t, db, "CREATE TABLE tasks (id TEXT PRIMARY KEY, code TEXT NOT NULL, up TEXT REFERENCES tasks(id))")
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	err = b.apply(t.Context(), conn)
	_ = conn.Close()
	if err != nil {
		t.Error(err)
	}
	if !enforcing(t, db) {
		t.Error("connection returned without foreign keys")
	}
}

func TestSweepSQLiteRepairRefusesWhenKeyNotInDDL(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
	)
	err := RepairStaleOwnerForeignKeys(context.Background(), db, []StaleOwnerFK{{Entity: "tasks", Table: "tasks", Column: "title", References: "users"}})
	if err == nil || !strings.Contains(err.Error(), "could not locate it") {
		t.Fatalf("rebuild removing no key reported %v", err)
	}
}

func TestSweepSQLiteRepairKeepsMarkWhenAllRowsDeleted(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id TEXT REFERENCES users(id), title TEXT)`,
		`INSERT INTO tasks (user_id, title) VALUES ('u','one'), ('u','two')`,
		`DELETE FROM tasks`,
	)
	findAndRepairTasks(t, db, testReg{"tasks": autoIncTaskEntity(t)})
	if id := countRow(t, db, `INSERT INTO tasks (user_id, title) VALUES ('u','three') RETURNING id`); id != 3 {
		t.Errorf("new row got id %d, want 3", id)
	}
}

func TestSweepSQLiteRepairKeepsTableOptions(t *testing.T) {
	db := legacyDB(t,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES users(id), title TEXT) WITHOUT ROWID`,
	)
	findAndRepairTasks(t, db, testReg{"tasks": taskEntity(t)})
	if ddl := tableDDLSQL(t, db, "tasks"); !strings.Contains(ddl, "WITHOUT ROWID") {
		t.Errorf("rebuild dropped table options:\n%s", ddl)
	}
}

func TestSweepSQLiteFailedRebuildLeavesTableIntact(t *testing.T) {
	db := legacyDBOn(t, sweepFailRenameDriver,
		`CREATE TABLE users (id TEXT PRIMARY KEY)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
		`INSERT INTO tasks VALUES ('t1','u','kept')`,
	)
	if err := RepairStaleOwnerForeignKeys(context.Background(), db, mustFindOneStale(t, db, testReg{"tasks": taskEntity(t)})); !errors.Is(err, errSweepInjected) {
		t.Fatalf("want injected rename failure, got %v", err)
	}
	var title string
	if err := db.QueryRow(`SELECT title FROM tasks WHERE id='t1'`).Scan(&title); err != nil || title != "kept" {
		t.Fatalf("failed rebuild lost original table: %q %v", title, err)
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE name LIKE '%__gofastr_repair'`) != 0 {
		t.Error("failed rebuild left replacement table behind")
	}
}

func TestSweepSQLiteReferencesIsAWholeWord(t *testing.T) {
	for _, def := range []string{`user_id my_references REFERENCES users(id)`, `user_id references_t REFERENCES users(id)`} {
		want := strings.TrimSuffix(def, " REFERENCES users(id)")
		if got, ok := columnDefWithoutReferences(def, "user_id"); !ok || got != want {
			t.Errorf("%s: got %q (%v), want %q", def, got, ok, want)
		}
	}
}

func TestSweepSQLiteCommentBeforeReferencesTarget(t *testing.T) {
	if got, ok := columnDefWithoutReferences(`user_id TEXT REFERENCES /* auth */ users(id) NOT NULL`, "user_id"); !ok || got != "user_id TEXT NOT NULL" {
		t.Errorf("got %q (%v), want %q", got, ok, "user_id TEXT NOT NULL")
	}
}

func TestRetypeRebuildKeepsDependentRows(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	assertSQLitePragma(t, db, "foreign_keys", 1)
	sweepExec(t, db,
		`CREATE TABLE widgets (id TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE widget_tags (widget_id TEXT NOT NULL REFERENCES widgets(id) ON DELETE CASCADE, tag TEXT NOT NULL)`,
		`CREATE TABLE widget_notes (id TEXT PRIMARY KEY, widget_id TEXT REFERENCES widgets(id) ON DELETE SET NULL)`,
		`INSERT INTO widgets (id, count) VALUES ('w1', 7)`,
		`INSERT INTO widget_tags (widget_id, tag) VALUES ('w1', 'red')`,
		`INSERT INTO widget_notes (id, widget_id) VALUES ('n1', 'w1')`,
	)
	changes, err := DiffSchema(ctx, db, widgetsTypeReg(t))
	if err != nil {
		t.Fatalf("DiffSchema: %v", err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := liveTypeOf(t, db, "widgets", "count"); got != "TEXT" {
		t.Fatalf("widgets.count = %q, want TEXT", got)
	}
	if n := countRow(t, db, `SELECT COUNT(*) FROM widget_tags WHERE widget_id = 'w1'`); n != 1 {
		t.Errorf("widget_tags rows = %d, want 1", n)
	}
	var link *string
	if err := db.QueryRow(`SELECT widget_id FROM widget_notes WHERE id = 'n1'`).Scan(&link); err != nil || link == nil || *link != "w1" {
		t.Errorf("widget_notes.widget_id = %v (%v), want w1", link, err)
	}
	assertSQLitePragma(t, db, "foreign_keys", 1)
}

func TestRebuildRollsBackNewFKViolation(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	db.SetMaxOpenConns(1)
	sweepExec(t, db,
		`CREATE TABLE widgets (id TEXT PRIMARY KEY)`,
		`CREATE TABLE parts (id TEXT PRIMARY KEY, widget_id TEXT REFERENCES widgets(id))`,
		`INSERT INTO widgets (id) VALUES ('w1')`,
		`INSERT INTO parts (id, widget_id) VALUES ('p1', 'w1')`,
		`PRAGMA foreign_keys=OFF`,
		`INSERT INTO parts (id, widget_id) VALUES ('p0', 'gone')`,
		`PRAGMA foreign_keys=ON`,
	)
	if _, err := ApplySchemaDiffWithOptions(ctx, db, []SchemaChange{{Summary: "touch", SQL: `UPDATE widgets SET id = id`, sqliteRebuildOf: "widgets"}}, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatalf("pre-existing dangling row blocked benign change: %v", err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, []SchemaChange{{Summary: "orphan", SQL: `DELETE FROM widgets`, sqliteRebuildOf: "widgets"}}, ApplyOptions{AllowDestructive: true}); err == nil {
		t.Fatal("orphaning change set committed")
	}
	if n := countRow(t, db, `SELECT COUNT(*) FROM widgets`); n != 1 {
		t.Fatalf("widgets rows = %d, want 1", n)
	}
}

func TestGenerateRefusesCascadingRebuild(t *testing.T) {
	widgets := func(rels ...entity.Relation) *entity.Entity {
		e := entity.Define("widgets", entity.EntityConfig{Name: "widgets", Table: "widgets", Fields: []schema.Field{{Name: "count", Type: schema.Text}}, Relations: rels}.WithTimestamps(false))
		e.Config.PrimaryKey = []string{"id"}
		return e
	}
	tags := entity.Define("tags", entity.EntityConfig{Name: "tags", Table: "tags", Fields: []schema.Field{{Name: "name", Type: schema.String}}}.WithTimestamps(false))
	tags.Config.PrimaryKey = []string{"id"}
	prev := SchemaSnapshot{Tables: map[string]map[string]string{
		"widgets": {"id": "TEXT", "count": "INTEGER"}, "tags": {"id": "TEXT", "name": "TEXT"}, "widget_tags": {"widget_id": "TEXT", "tag_id": "TEXT"},
	}}
	pivot := entity.ManyToMany("tags", "tags", "widget_tags", "widget_id", "tag_id")
	if _, _, _, err := GeneratePlan(Plan{Registry: testReg{"widgets": widgets(pivot), "tags": tags}}, prev, DialectSQLite); err == nil || !strings.Contains(err.Error(), "widget_tags") {
		t.Fatalf("GeneratePlan = %v, want refusal naming widget_tags", err)
	}
	notes := entity.Define("notes", entity.EntityConfig{
		Name: "notes", Table: "notes", Fields: []schema.Field{{Name: "widget_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("widget", "widgets", "widget_id").OnDeleteAction(entity.OnDeleteSetNull)},
	}.WithTimestamps(false))
	notes.Config.PrimaryKey = []string{"id"}
	prev.Tables["notes"] = map[string]string{"id": "TEXT", "widget_id": "TEXT"}
	if _, _, _, err := GeneratePlan(Plan{Registry: testReg{"widgets": widgets(), "tags": tags, "notes": notes}}, prev, DialectSQLite); err == nil || !strings.Contains(err.Error(), "notes") {
		t.Fatalf("GeneratePlan = %v, want refusal naming notes", err)
	}
	delete(prev.Tables, "notes")
	if _, _, _, err := GeneratePlan(Plan{Registry: testReg{"widgets": widgets(), "tags": tags}}, prev, DialectSQLite); err != nil {
		t.Fatalf("rebuild with no mutating referrer refused: %v", err)
	}
}

func TestRetypeRebuildKeepsFKIndex(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	sweepExec(t, db,
		`CREATE TABLE owners (id TEXT PRIMARY KEY)`,
		`CREATE TABLE pets (id TEXT PRIMARY KEY, owner_id TEXT REFERENCES owners(id), count INTEGER)`,
		`CREATE INDEX idx_pets_owner_id ON pets(owner_id)`,
	)
	owners := entity.Define("owners", entity.EntityConfig{Name: "owners", Table: "owners"}.WithTimestamps(false))
	owners.Config.PrimaryKey = []string{"id"}
	pets := entity.Define("pets", entity.EntityConfig{
		Name: "pets", Table: "pets",
		Fields:    []schema.Field{{Name: "owner_id", Type: schema.String}, {Name: "count", Type: schema.Text}},
		Relations: []entity.Relation{entity.BelongsTo("owner", "owners", "owner_id")},
	}.WithTimestamps(false))
	pets.Config.PrimaryKey = []string{"id"}
	changes, err := DiffSchema(ctx, db, testReg{"owners": owners, "pets": pets})
	if err != nil {
		t.Fatalf("DiffSchema: %v", err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if got := liveTypeOf(t, db, "pets", "count"); got != "TEXT" {
		t.Fatalf("pets.count = %q, want TEXT", got)
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_pets_owner_id'`) != 1 {
		t.Fatal("idx_pets_owner_id gone after rebuild")
	}
}
