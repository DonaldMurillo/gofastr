package migrate

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// ---- Shared schema/diff/constraint helpers ----

func sweepMemDB(t *testing.T, ddl ...string) *sql.DB {
	t.Helper()
	db := sqltest.OpenMemory(t)
	sweepExec(t, db, ddl...)
	return db
}

func sweepEnt(name string, cfg entity.EntityConfig) *entity.Entity {
	if cfg.Table == "" {
		cfg.Table = name
	}
	return entity.Define(name, cfg.WithTimestamps(false))
}

func sweepKeyEnts() (*entity.Entity, *entity.Entity, map[string]*entity.Entity) {
	parent := sweepEnt("kp", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "code", Type: schema.String}, {Name: "keep", Type: schema.String, Required: true}},
		PrimaryKey: []string{"code"},
	})
	child := sweepEnt("kc", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "p_code", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("kp", "kp", "p_code")},
	})
	return parent, child, map[string]*entity.Entity{"kp": parent, "kc": child}
}

func pivotDriftPlan(local, foreign string, keyType schema.FieldType) Plan {
	return Plan{Registry: testReg{
		"posts": entity.Define("posts", entity.EntityConfig{
			Fields:    []schema.Field{{Name: "id", Type: schema.String}},
			Relations: []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", local, foreign)},
		}.WithTimestamps(false)),
		"tags": entity.Define("tags", entity.EntityConfig{
			Fields: []schema.Field{{Name: "id", Type: keyType}},
		}.WithTimestamps(false)),
	}}
}

func pivotKeyChangePlanFor(table, key string) Plan {
	plan := pivotDriftPlan("post_id", "tag_id", schema.String)
	reg := plan.Registry.(testReg)
	posts := reg["posts"]
	if table != "posts" {
		cfg := posts.Config
		cfg.Table = table
		reg["posts"] = entity.Define("posts", cfg)
		posts = reg["posts"]
	}
	posts.Config.Fields = append(posts.Config.Fields, schema.Field{Name: "slug", Type: schema.String, Required: true})
	posts.Config.PrimaryKey = []string{key}
	return plan
}

type failExec struct {
	*sql.DB
	match     []string
	hits      int
	failQuery int
	queries   int
}

func (f *failExec) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	if f.queries++; f.queries == f.failQuery {
		return nil, errors.New("injected query failure")
	}
	return f.DB.QueryContext(ctx, q, args...)
}

func (f *failExec) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	for _, m := range f.match {
		if strings.Contains(q, m) {
			f.hits++
			return nil, errors.New("injected failure: " + m)
		}
	}
	return f.DB.ExecContext(ctx, q, args...)
}

type viewReplaceTestConn struct {
	exec func(context.Context, string) error
}

func (c *viewReplaceTestConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *viewReplaceTestConn) Driver() driver.Driver                        { return nil }
func (c *viewReplaceTestConn) Close() error                                 { return nil }
func (c *viewReplaceTestConn) Begin() (driver.Tx, error)                    { return c, nil }
func (c *viewReplaceTestConn) Commit() error                                { return nil }
func (c *viewReplaceTestConn) Rollback() error                              { return nil }
func (c *viewReplaceTestConn) Prepare(string) (driver.Stmt, error)          { return nil, errors.ErrUnsupported }
func (c *viewReplaceTestConn) ExecContext(ctx context.Context, stmt string, _ []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), c.exec(ctx, stmt)
}

func beginViewReplaceTestTx(t *testing.T, exec func(context.Context, string) error) *sql.Tx {
	t.Helper()
	db := sql.OpenDB(&viewReplaceTestConn{exec: exec})
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func sweepPending(t *testing.T) (Plan, string, string) {
	t.Helper()
	plan := Plan{Registry: testReg{"w": rawEnt("w", "w", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}}
	up, down, _, err := GeneratePlan(plan, SchemaSnapshot{}, DialectSQLite)
	if err != nil {
		t.Fatal(err)
	}
	return plan, up, down
}

// ---- Diff & migration sweep tests ----

func TestSweepDiffStaleRenameHintIgnored(t *testing.T) {
	ent := rawEnt("w", "w", []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}}, nil, "id")
	ent.Config.Renames = map[string]string{"title": "heading"}
	if ch, err := diffEntityFromLive(ent, nil, DialectSQLite, map[string]string{"id": "TEXT", "title": "TEXT"}); err != nil || len(ch) != 0 {
		t.Fatalf("stale rename hint produced %v, %v", ch, err)
	}
}

func TestSweepDiffPostgresRetypeIsDestructive(t *testing.T) {
	ent := rawEnt("w", "w", []schema.Field{{Name: "id", Type: schema.String}, {Name: "n", Type: schema.Int}}, nil, "id")
	if ch, err := diffEntityFromLive(ent, nil, DialectPostgres, map[string]string{"id": "text", "n": "text"}); err != nil || len(ch) != 1 || !ch[0].Destructive {
		t.Fatalf("PG retype = %+v, %v", ch, err)
	}
}

func TestSweepDiffDropDownKeepsType(t *testing.T) {
	ent := rawEnt("w", "w", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	if ch, err := diffEntityFromLive(ent, nil, DialectPostgres, map[string]string{"id": "text", "n": "bigint"}); err != nil || len(ch) != 1 || !strings.HasSuffix(ch[0].Down, "ADD COLUMN n bigint") {
		t.Fatalf("dropped col Down = %+v, %v", ch, err)
	}
}

func TestSweepDiffKeepsBothTenantColumns(t *testing.T) {
	ent := rawEnt("w", "w", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	ent.Config.Scope.MultiTenant = true
	ent.Config.Scope.TenantField = "org_id"
	if ch, err := diffEntityFromLive(ent, nil, DialectPostgres, map[string]string{"id": "text", "org_id": "text", "tenant_id": "text"}); err != nil || len(ch) != 0 {
		t.Fatalf("tenant columns dropped: %+v, %v", ch, err)
	}
}

func TestSweepDiffApplyRefusesDestructive(t *testing.T) {
	db := sweepDB(t)
	sweepExec(t, db, `CREATE TABLE w (id TEXT PRIMARY KEY, n TEXT)`)
	changes := []SchemaChange{{Summary: "add", SQL: "ALTER TABLE w ADD COLUMN m TEXT"}, {Summary: "drop", SQL: "ALTER TABLE w DROP COLUMN n", Destructive: true}}
	var refused *DestructiveChangeError
	if _, err := ApplySchemaDiff(context.Background(), db, changes); !errors.As(err, &refused) {
		t.Fatalf("ApplySchemaDiff = %v, want DestructiveChangeError", err)
	}
	if cols := sweepColumns(t, db, "w"); cols["n"] == "" || cols["m"] != "" {
		t.Fatalf("refused change set ran: %v", cols)
	}
}

func TestSweepDiffForeignKeyIndexNotDoubled(t *testing.T) {
	ent := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "user_id", Type: schema.String}},
		[]entity.Relation{{Type: entity.RelManyToOne, Name: "user", Entity: "users", ForeignKey: []string{"user_id"}}}, "id")
	ent.Config.Indices = []entity.Index{{Name: "posts_by_user", Columns: []string{"user_id"}}}
	if n := len(entityIndices(ent)); n != 1 {
		t.Fatalf("got %d indexes, want 1", n)
	}
}

func TestSweepDiffRebuildCopiesAddedKeyColumn(t *testing.T) {
	db := sweepDB(t)
	sweepExec(t, db, `CREATE TABLE w (id TEXT PRIMARY KEY)`, `INSERT INTO w VALUES ('a')`)
	ent := rawEnt("w", "w", []schema.Field{{Name: "code", Type: schema.String, Default: "k"}}, nil, "code")
	changes, err := DiffSchema(context.Background(), db, testReg{"w": ent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySchemaDiffWithOptions(context.Background(), db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	if n := countRow(t, db, `SELECT count(*) FROM w WHERE code = 'k'`); n != 1 {
		t.Fatalf("rows kept = %d, want 1", n)
	}
}

func TestSweepDiffColumnReadersAgree(t *testing.T) {
	db, name := sweepPG(t)
	other := name + "_app"
	t.Cleanup(func() { _, _ = db.Exec("DROP SCHEMA IF EXISTS " + other + " CASCADE") })
	sweepExec(t, db,
		`CREATE TABLE mixedaccount (id TEXT, "Title" TEXT, title VARCHAR(20))`,
		`CREATE TABLE "MixedAccount" (other TEXT)`,
		"CREATE SCHEMA "+other, "CREATE TABLE "+other+".widgets (id BIGINT)", `CREATE TABLE widgets (name TEXT)`)
	ctx := context.Background()
	tables := []string{"MixedAccount", other + ".widgets", "absent"}
	bulk, err := ReadLiveColumnsBulk(ctx, db, tables, DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		one, err := readEntityColumnsQ(ctx, db, table, DialectPostgres)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(one, bulk[table]) {
			t.Errorf("%s: bulk %v != single %v", table, bulk[table], one)
		}
	}
	if got := bulk["MixedAccount"]; len(got) != 2 || got["title"] != "character varying(20)" {
		t.Errorf("folded table read as %v", got)
	}
}

func TestSweepDiffSkipsOtherDialectRoutines(t *testing.T) {
	plan := Plan{Routines: []Routine{
		{Name: "pg_only", Up: "CREATE FUNCTION pg_only() RETURNS int AS 'SELECT 1' LANGUAGE sql", Down: "DROP FUNCTION pg_only()", Dialect: DialectPostgres},
		{Name: "a", Up: "CREATE VIEW a AS SELECT 1 AS x", Down: "DROP VIEW a"},
		{Name: "b", Up: "CREATE VIEW b AS SELECT 2 AS x", Down: "DROP VIEW b"},
		{Name: "a", Up: "CREATE VIEW a AS SELECT 1 AS x", Down: "DROP VIEW a"},
	}}
	up, _, next, err := GeneratePlan(plan, SchemaSnapshot{}, DialectSQLite)
	if err != nil || strings.Contains(up, "pg_only") || next.Routines["pg_only"].Up != "" || next.Routines["a"].Order != 1 || next.Routines["b"].Order != 2 {
		t.Fatalf("GeneratePlan = (%q, %+v, %v)", up, next.Routines, err)
	}
}

func TestSweepDiffRepeatedRoutineKeepsLastBody(t *testing.T) {
	plan := Plan{Routines: []Routine{
		{Name: "v", Up: "CREATE VIEW v AS SELECT 1 AS first_body", Down: "DROP VIEW v"},
		{Name: "v", Up: "CREATE VIEW v AS SELECT 2 AS last_body", Down: "DROP VIEW v"},
	}}
	if up, _, _, err := GeneratePlan(plan, SchemaSnapshot{}, DialectSQLite); err != nil || strings.Contains(up, "first_body") || !strings.Contains(up, "last_body") {
		t.Fatalf("repeated routine: %q, %v", up, err)
	}
}

func TestSweepDiffNextVersionIsPastTheHighest(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"10_b.sql", "9_a.sql"} {
		mustOK(t, os.WriteFile(filepath.Join(dir, name), []byte("-- +migrate Up\n"), 0o644))
	}
	if v := nextMigrationVersion(dir); v != 11 {
		t.Fatalf("next version = %d, want 11", v)
	}
}

func TestSweepDiffRemovedIndexIsDestructive(t *testing.T) {
	if ch := diffTableIndices("w", "w", nil, []string{"CREATE INDEX IF NOT EXISTS ix_w_a ON w (a)"}); len(ch) != 1 || !ch[0].Destructive {
		t.Fatalf("removed index = %+v", ch)
	}
}

func TestSweepDiffWidthComparedOnlyWhenBothNameOne(t *testing.T) {
	if !typesEquivalent("VARCHAR(50)", "character varying", DialectPostgres) {
		t.Fatal("widthless live VARCHAR diffed against declared width")
	}
}

func TestSweepDiffRebuildKeepsColumnsBeforeCompositeKey(t *testing.T) {
	db := sweepDB(t)
	sweepExec(t, db, `CREATE TABLE w (a TEXT, b TEXT, extra TEXT, PRIMARY KEY (a, b))`, `INSERT INTO w VALUES ('x', 'y', 'kept')`)
	ent := rawEnt("w", "w", []schema.Field{{Name: "a", Type: schema.String}, {Name: "b", Type: schema.String}}, nil, "")
	ent.Config.PrimaryKey = []string{"a", "b"}
	c, err := sqliteRebuildChange(ent, nil, DialectSQLite, map[string]string{"a": "TEXT", "b": "TEXT", "extra": "TEXT"}, nil, "rebuild", true)
	if err != nil {
		t.Fatal(err)
	}
	sweepExec(t, db, strings.Split(c.SQL, ";\n")...)
	var extra string
	if err := db.QueryRow(`SELECT extra FROM w`).Scan(&extra); err != nil || extra != "kept" {
		t.Fatalf("rebuild lost kept column: %q %v", extra, err)
	}
}

func TestSweepDiffSharedKeyChangeStaysIrreversible(t *testing.T) {
	keeps := rawEnt("a", "w", []schema.Field{{Name: "id", Type: schema.String}, {Name: "code", Type: schema.String}}, nil, "code")
	drops := rawEnt("b", "w", []schema.Field{{Name: "code", Type: schema.String}}, nil, "code")
	prev := SchemaSnapshot{Tables: map[string]map[string]string{"w": {"id": "TEXT", "code": "TEXT"}}, PrimaryKeys: map[string][]string{"w": {"id"}}}
	if up, down, _, err := GeneratePlan(Plan{Registry: testReg{"a": keeps, "b": drops}}, prev, DialectPostgres); err != nil || up == "" || down != "" {
		t.Fatalf("key change off dropped col: up=%q down=%q err=%v", up, down, err)
	}
}

func TestSweepDiffReconcileNeedsTheSameDown(t *testing.T) {
	dir := t.TempDir()
	plan, up, _ := sweepPending(t)
	mustOK(t, os.WriteFile(filepath.Join(dir, "0001_old.sql"), []byte(renderMigrationFile(1, "old", up, "SELECT 'another down'")), 0o644))
	if path, err := GenerateMigrationFile(plan, "next", MigrationFileOptions{MigrationsDir: dir, Dialect: DialectSQLite}); err != nil || path == "" {
		t.Fatalf("different Down taken as same delta: path=%q err=%v", path, err)
	}
}

func TestSweepDiffReconcileReadsTheHighestVersion(t *testing.T) {
	dir := t.TempDir()
	plan, up, down := sweepPending(t)
	mustOK(t, os.WriteFile(filepath.Join(dir, "9_same.sql"), []byte(renderMigrationFile(9, "same", up, down)), 0o644))
	mustOK(t, os.WriteFile(filepath.Join(dir, "10_other.sql"), []byte(renderMigrationFile(10, "other", "SELECT 1;", "")), 0o644))
	if path, err := GenerateMigrationFile(plan, "next", MigrationFileOptions{MigrationsDir: dir, Dialect: DialectSQLite}); err != nil || filepath.Base(path) != "0011_next.sql" {
		t.Fatalf("wrote %q (%v), want 0011_next.sql", path, err)
	}
}

func TestSweepDiffMigrationNameIsOneSlug(t *testing.T) {
	if got := sanitizeMigrationName("  Add  User--Email! "); got != "add_user_email" {
		t.Fatalf("slug = %q", got)
	}
	if got := sanitizeMigrationName("!!"); got != "migration" {
		t.Fatalf("empty slug = %q", got)
	}
}

// ---- Constraints sweep tests ----

func TestSweepConstraintsBootRefusesPopulatedKeyChange(t *testing.T) {
	db := sweepMemDB(t, `CREATE TABLE pk_rows (id TEXT NOT NULL PRIMARY KEY, code TEXT NOT NULL)`, `INSERT INTO pk_rows VALUES ('a', 'x')`)
	ent := sweepEnt("pk_rows", entity.EntityConfig{Fields: []schema.Field{{Name: "code", Type: schema.String, Required: true}}, PrimaryKey: []string{"code"}})
	if err := AutoMigrate(db, testReg{"pk_rows": ent}); err == nil || !strings.Contains(err.Error(), "has rows") {
		t.Fatalf("boot changed populated key: %v", err)
	}
}

func TestSweepConstraintsBootRefusesKeyingAPopulatedKeylessTable(t *testing.T) {
	ent := sweepEnt("nokey_rows", entity.EntityConfig{Fields: []schema.Field{{Name: "code", Type: schema.String, Required: true}}, PrimaryKey: []string{"code"}})
	db := sweepMemDB(t, `CREATE TABLE nokey_rows (code TEXT NOT NULL)`, `INSERT INTO nokey_rows VALUES ('x')`)
	if err := AutoMigrate(db, testReg{"nokey_rows": ent}); err == nil || !strings.Contains(err.Error(), "table nokey_rows has rows and no primary key, and the entity declares (code)") {
		t.Fatalf("boot keyed a populated table: %v", err)
	}
	empty := sweepMemDB(t, `CREATE TABLE nokey_rows (code TEXT NOT NULL)`)
	mustOK(t, AutoMigrate(empty, testReg{"nokey_rows": ent}))
	if key, err := readSQLiteKey(context.Background(), empty, "nokey_rows"); err != nil || !slices.Equal(key, []string{"code"}) {
		t.Fatalf("an empty table was not keyed: %v %v", key, err)
	}
}

func TestSweepConstraintsDefaultPKName(t *testing.T) {
	if got := defaultPKName("Aux." + strings.Repeat("t", 70)); got != strings.Repeat("t", 58)+"_pkey" {
		t.Errorf("defaultPKName = %q", got)
	}
	if got := defaultPKName("Widgets"); got != "widgets_pkey" {
		t.Errorf("defaultPKName = %q", got)
	}
}

func TestSweepConstraintsSameKeyFoldsCaseKeepsOrder(t *testing.T) {
	if !sameKey([]string{"ID", "Org"}, []string{"id", "org"}) || sameKey([]string{"id", "org"}, []string{"org", "id"}) {
		t.Error("sameKey folding or ordering broken")
	}
}

func TestSweepConstraintsPostgresKeyChangeSQL(t *testing.T) {
	parent, _, all := sweepKeyEnts()
	ch, err := postgresKeyChange(parent, all, "kp", liveKey{cols: []string{"id"}, constraint: "kp_pkey"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`DROP CONSTRAINT "kp_pkey"`, "ALTER COLUMN id DROP NOT NULL", "ADD PRIMARY KEY (code)"} {
		if !strings.Contains(ch.SQL, want) {
			t.Errorf("up lacks %q:\n%s", want, ch.SQL)
		}
	}
	if ch.Down != "" {
		t.Errorf("undeclared old key column kept Down:\n%s", ch.Down)
	}
	ch, err = postgresKeyChange(parent, all, "kp", liveKey{cols: []string{"keep"}, constraint: "kp_pkey"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ch.SQL, "keep DROP NOT NULL") {
		t.Errorf("Required col lost NOT NULL:\n%s", ch.SQL)
	}
	for _, want := range []string{"DROP CONSTRAINT kp_pkey", "ALTER COLUMN code DROP NOT NULL", "ADD PRIMARY KEY (keep)"} {
		if !strings.Contains(ch.Down, want) {
			t.Errorf("down lacks %q:\n%s", want, ch.Down)
		}
	}
}

func TestSweepConstraintsKeyChangeDetachIsIrreversible(t *testing.T) {
	parent, _, all := sweepKeyEnts()
	ch, err := postgresKeyChange(parent, all, "kp", liveKey{cols: []string{"keep"}, constraint: "kp_pkey"}, map[string]map[string]string{"kc": {"id": "TEXT", "p_code": "TEXT"}}, nil)
	if err != nil || !strings.Contains(ch.SQL, "DO $$") || !strings.Contains(ch.SQL, "ALTER TABLE kc ADD") || ch.Down != "" || !ch.irreversible {
		t.Fatalf("detach key change = %+v, %v", ch, err)
	}
}

func TestSweepConstraintsDetachRefusesUndeclaredKey(t *testing.T) {
	block := detachForeignKeysSQL("kp", []string{"kc"}, []string{"kc:p_code"})
	if !strings.Contains(block, "RAISE EXCEPTION") || !strings.Contains(block, "'kc:p_code'") || !strings.Contains(block, "pk.contype = 'p'") {
		t.Errorf("detach block missing guard:\n%s", block)
	}
}

func TestSweepConstraintsPostgresForeignKeySwapAndDrop(t *testing.T) {
	parent := sweepEnt("fp", entity.EntityConfig{Fields: []schema.Field{{Name: "n", Type: schema.String}}})
	child := sweepEnt("fc", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "p_id", Type: schema.String}, {Name: "q", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("fp", "fp", "p_id").OnDeleteAction(entity.OnDeleteCascade)},
	})
	env := &fkDiffEnv{fks: map[string][]liveFK{"fc": {
		{name: "fc_p_id_fkey", cols: []string{"p_id"}, refTable: "fp", refCols: []string{"id"}, onDelete: "NO ACTION"},
		{name: "fc_q_fkey", cols: []string{"q"}, refTable: "fp", refCols: []string{"id"}, onDelete: "NO ACTION"},
	}}}
	changes, differ, err := foreignKeyChanges(child, map[string]*entity.Entity{"fp": parent, "fc": child}, DialectPostgres, "fc", env, nil)
	if err != nil || !differ || len(changes) != 1 || len(env.dropped) != 1 {
		t.Fatalf("changes=%+v dropped=%+v differ=%v err=%v", changes, env.dropped, differ, err)
	}
	swap, drop := changes[0], env.dropped[0]
	if !strings.Contains(swap.SQL, `DROP CONSTRAINT IF EXISTS "fc_p_id_fkey"`) || !strings.Contains(swap.SQL, "ADD") || swap.Destructive || !swap.irreversible {
		t.Errorf("swap = %+v", swap)
	}
	if !strings.Contains(drop.SQL, `"fc_q_fkey"`) || !drop.Destructive {
		t.Errorf("drop = %+v", drop)
	}
}

func TestSweepConstraintsKeyChangedParentKeepsChildKeys(t *testing.T) {
	_, child, all := sweepKeyEnts()
	env := &fkDiffEnv{
		fks:        map[string][]liveFK{"kc": {{name: "kc_p_code_fkey", cols: []string{"p_code"}, refTable: "kp", refCols: []string{"id"}, onDelete: "NO ACTION"}}},
		keyChanged: map[string][]string{"kp": {"id"}},
	}
	if changes, _, err := foreignKeyChanges(child, all, DialectPostgres, "kc", env, nil); err != nil || len(changes) != 0 {
		t.Fatalf("child key diffed unexpectedly: %+v, %v", changes, err)
	}
}

func TestSweepConstraintsIncomingKeysReaddOrDefer(t *testing.T) {
	parent, _, all := sweepKeyEnts()
	if in, err := incomingForeignKeys(parent, all, map[string]map[string]string{"kc": {"id": "TEXT", "p_code": "TEXT"}}, nil); err != nil || len(in.readd) != 1 || len(in.deferred) != 0 || in.children[0] != "kc" {
		t.Fatalf("present child = %+v, %v", in, err)
	}
	if in, err := incomingForeignKeys(parent, all, map[string]map[string]string{"kc": {"id": "TEXT"}}, nil); err != nil || len(in.readd) != 0 || len(in.deferred) != 1 {
		t.Fatalf("missing col child = %+v, %v", in, err)
	}
}

func TestSweepConstraintsPivotKeyNeedsItsColumns(t *testing.T) {
	tag := sweepEnt("ptag", entity.EntityConfig{Fields: []schema.Field{{Name: "n", Type: schema.String}}})
	post := sweepEnt("ppost", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "n", Type: schema.String}},
		Relations: []entity.Relation{entity.ManyToMany("ptag", "ptag", "ppost_ptag", "ppost_id", "ptag_id")},
	})
	if in, err := incomingForeignKeys(tag, map[string]*entity.Entity{"ptag": tag, "ppost": post}, map[string]map[string]string{"ppost_ptag": {"other": "TEXT"}}, nil); err != nil || len(in.readd)+len(in.deferred) != 0 {
		t.Fatalf("pivot without col re-added: %+v, %v", in, err)
	}
}

func TestSweepConstraintsPostgresRefNamesItsSchema(t *testing.T) {
	other := liveFK{refTable: "other.parents", refSchema: "other", refCurrent: false}
	if refIsTable(other, "parents", DialectPostgres) || !refIsTable(other, "other.parents", DialectPostgres) || refIsTable(other, "aux.parents", DialectPostgres) || !refIsTable(liveFK{refTable: "parents", refSchema: "public", refCurrent: true}, "parents", DialectPostgres) {
		t.Error("refIsTable schema matching failed")
	}
}

func TestSweepConstraintsChildRenameKeepsKey(t *testing.T) {
	db := sweepMemDB(t, `PRAGMA foreign_keys=on`)
	parent := sweepEnt("rp", entity.EntityConfig{Fields: []schema.Field{{Name: "n", Type: schema.String}}})
	child := func(col string, renames map[string]string) *entity.Entity {
		return sweepEnt("rc", entity.EntityConfig{Fields: []schema.Field{{Name: col, Type: schema.String}}, Relations: []entity.Relation{entity.BelongsTo("rp", "rp", col)}, Renames: renames})
	}
	if err := AutoMigrate(db, testReg{"rp": parent, "rc": child("owner", nil)}); err != nil {
		t.Fatal(err)
	}
	changes, err := DiffSchema(context.Background(), db, testReg{"rp": parent, "rc": child("p_id", map[string]string{"owner": "p_id"})})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		if strings.Contains(c.Summary, "foreign key") {
			t.Errorf("rename reported FK change: %s", c.Summary)
		}
	}
}

func TestSweepConstraintsBareReferenceReadsParentKey(t *testing.T) {
	db := sweepMemDB(t, `CREATE TABLE bp (code TEXT NOT NULL PRIMARY KEY)`, `CREATE TABLE bc (id TEXT NOT NULL PRIMARY KEY, p TEXT REFERENCES bp)`)
	if fks, err := readLiveForeignKeysQ(context.Background(), db, []string{"bc"}, DialectSQLite); err != nil || len(fks["bc"]) != 1 || !slices.Equal(fks["bc"][0].refCols, []string{"code"}) {
		t.Fatalf("REFERENCES bp read as %+v, %v", fks["bc"], err)
	}
}

func TestSweepConstraintsUniqueIndexNameClashFails(t *testing.T) {
	db := sweepMemDB(t, `CREATE TABLE ut (id TEXT NOT NULL PRIMARY KEY, a_b TEXT)`, `CREATE TABLE ut_a (id TEXT NOT NULL PRIMARY KEY, b TEXT)`, `CREATE UNIQUE INDEX ut_a_b_key ON ut_a (b)`)
	ent := sweepEnt("ut", entity.EntityConfig{Fields: []schema.Field{{Name: "a_b", Type: schema.String, Unique: true}}})
	if err := ensureUniqueIndexes(context.Background(), db, ent, DialectSQLite); err == nil {
		t.Fatal("clashing unique index name accepted")
	}
}

func TestSweepConstraintsPartialOrExpressionUniqueCoversNothing(t *testing.T) {
	db := sweepMemDB(t, `CREATE TABLE pu (id INTEGER PRIMARY KEY, email TEXT, name TEXT)`, `CREATE UNIQUE INDEX pu_email ON pu (email) WHERE email <> ''`, `CREATE UNIQUE INDEX pu_name ON pu (lower(name))`)
	if got, err := liveUniqueColumns(context.Background(), db, "pu", DialectSQLite); err != nil || len(got) != 0 {
		t.Fatalf("partial/expr unique covered: %v, %v", got, err)
	}
}

func TestSweepConstraintsQuotedIndexNames(t *testing.T) {
	db := sweepMemDB(t,
		`ATTACH DATABASE ':memory:' AS aux`,
		`CREATE TABLE aux.ix (id INTEGER PRIMARY KEY, label TEXT, note TEXT)`,
		`CREATE INDEX aux."note's.index" ON ix (note)`,
		`CREATE UNIQUE INDEX aux."label-name" ON ix (label)`,
		`CREATE UNIQUE INDEX aux."label.expression" ON ix (lower(label))`,
	)
	ctx := context.Background()
	ent := rawEnt("ix", "aux.ix", []schema.Field{{Name: "id", Type: schema.Int}, {Name: "label", Type: schema.String}}, nil, "id")
	if ch, err := DiffSchema(ctx, db, testReg{"ix": ent}); err != nil || len(ch) != 1 || ch[0].sqliteRebuildOf != "ix" || !strings.Contains(ch[0].SQL, "DROP COLUMN aux.ix.note by table rebuild") {
		t.Fatalf("expected rebuild dropping indexed col: %+v, %v", ch, err)
	}
	if u, err := liveUniqueColumns(ctx, db, "aux.ix", DialectSQLite); err != nil || len(u) != 1 || !u["label"] {
		t.Fatalf("unique cols = %v, %v", u, err)
	}
}

func TestSweepConstraintsStaleUniqueSkipsDeclaredAlone(t *testing.T) {
	ent := sweepEnt("su", entity.EntityConfig{
		Fields:     []schema.Field{{Name: "code", Type: schema.String}, {Name: "email", Type: schema.String}, {Name: "org", Type: schema.String}, {Name: "user_id", Type: schema.String}},
		PrimaryKey: []string{"code"},
		Indices: []entity.Index{
			{Columns: []string{"email"}, Unique: true},
			{Columns: []string{"code", "org"}, Unique: true},
			{Columns: []string{"email", "org"}, Unique: true},
			{Columns: []string{"user_id", "org"}, Unique: true},
			{Columns: []string{"user_id", "email"}, Unique: true},
		},
	})
	if got := staleUniqueColumns(ent, map[string]bool{"code": true, "email": true, "user_id": true}, DialectSQLite); !slices.Equal(got, []string{"user_id"}) {
		t.Errorf("staleUniqueColumns = %v, want [user_id]", got)
	}
}

// ---- Snapshot index, drop order & case tests ----

func TestGeneratePlan_ExistingTable_NewColumnIndex(t *testing.T) {
	postEnt := sweepEnt("posts", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}, {Name: "author_id", Type: schema.String}},
		Indices:   []entity.Index{{Columns: []string{"title"}}},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	})
	userEnt := sweepEnt("users", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String}}})
	prev := SchemaSnapshot{
		Tables:   map[string]map[string]string{"posts": {"id": "TEXT", "title": "TEXT"}, "users": {"id": "TEXT"}},
		TableDDL: map[string]string{"posts": "CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT);", "users": "CREATE TABLE users (id TEXT PRIMARY KEY);"},
		Indices:  map[string][]string{"posts": {"CREATE INDEX IF NOT EXISTS idx_posts_title ON posts (title)"}},
	}
	up, down, _, err := GeneratePlan(Plan{Registry: testReg{"posts": postEnt, "users": userEnt}}, prev, DialectPostgres)
	if err != nil || !strings.Contains(up, "ADD COLUMN author_id") || !strings.Contains(up, "idx_posts_author_id") || !strings.Contains(down, "DROP INDEX IF EXISTS idx_posts_author_id") {
		t.Fatalf("GeneratePlan = (%q, %q, %v)", up, down, err)
	}
}

func TestGeneratePlan_ExistingTable_IndexDrift(t *testing.T) {
	postEnt := sweepEnt("posts", entity.EntityConfig{
		Fields:  []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}, {Name: "slug", Type: schema.String}},
		Indices: []entity.Index{{Columns: []string{"slug"}}},
	})
	prev := SchemaSnapshot{
		Tables:   map[string]map[string]string{"posts": {"id": "TEXT", "title": "TEXT", "slug": "TEXT"}},
		TableDDL: map[string]string{"posts": "CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT, slug TEXT);"},
		Indices:  map[string][]string{"posts": {"CREATE INDEX IF NOT EXISTS idx_posts_title ON posts (title)"}},
	}
	up, down, next, err := GeneratePlan(Plan{Registry: testReg{"posts": postEnt}}, prev, DialectPostgres)
	if err != nil || !strings.Contains(up, "idx_posts_slug") || !strings.Contains(up, "DROP INDEX IF EXISTS idx_posts_title") || !strings.Contains(down, "DROP INDEX IF EXISTS idx_posts_slug") || !strings.Contains(down, "CREATE INDEX IF NOT EXISTS idx_posts_title") || len(next.Indices["posts"]) != 1 || !strings.Contains(next.Indices["posts"][0], "idx_posts_slug") {
		t.Fatalf("index drift: up=%q down=%q next=%v err=%v", up, down, next.Indices, err)
	}
}

func TestGeneratePlan_LegacyNilIndices_EmitsIndices(t *testing.T) {
	postEnt := sweepEnt("posts", entity.EntityConfig{
		Fields:  []schema.Field{{Name: "id", Type: schema.String}, {Name: "slug", Type: schema.String}},
		Indices: []entity.Index{{Columns: []string{"slug"}}},
	})
	prev := SchemaSnapshot{
		Tables:   map[string]map[string]string{"posts": {"id": "TEXT", "slug": "TEXT"}},
		TableDDL: map[string]string{"posts": "CREATE TABLE posts (id TEXT PRIMARY KEY, slug TEXT);"},
	}
	up, down, next, err := GeneratePlan(Plan{Registry: testReg{"posts": postEnt}}, prev, DialectPostgres)
	if err != nil || !strings.Contains(up, "idx_posts_slug") || !strings.Contains(down, "DROP INDEX IF EXISTS idx_posts_slug") || len(next.Indices["posts"]) != 1 {
		t.Fatalf("legacy nil indices: up=%q down=%q next=%v err=%v", up, down, next.Indices, err)
	}
}

func TestGeneratePlan_NoDuplicateIndexDDL(t *testing.T) {
	postEnt := sweepEnt("posts", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "id", Type: schema.String}, {Name: "author_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("author", "users", "author_id")},
	})
	userEnt := sweepEnt("users", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String}}})
	prev := SchemaSnapshot{
		Tables:   map[string]map[string]string{"posts": {"id": "TEXT"}, "users": {"id": "TEXT"}},
		TableDDL: map[string]string{"posts": "CREATE TABLE posts (id TEXT PRIMARY KEY);", "users": "CREATE TABLE users (id TEXT PRIMARY KEY);"},
		Indices:  map[string][]string{"posts": {}},
	}
	up, down, _, err := GeneratePlan(Plan{Registry: testReg{"posts": postEnt, "users": userEnt}}, prev, DialectPostgres)
	if err != nil || strings.Count(up, "idx_posts_author_id") != 1 || strings.Count(down, "idx_posts_author_id") != 1 {
		t.Fatalf("duplicate index DDL: up=%q down=%q err=%v", up, down, err)
	}
}

func TestGeneratePlan_DroppedTable_RestoresIndicesInDown(t *testing.T) {
	prev := SchemaSnapshot{
		Tables:   map[string]map[string]string{"comments": {"id": "TEXT", "post_id": "TEXT"}},
		TableDDL: map[string]string{"comments": "CREATE TABLE comments (id TEXT PRIMARY KEY, post_id TEXT);"},
		Indices:  map[string][]string{"comments": {"CREATE INDEX IF NOT EXISTS idx_comments_post_id ON comments (post_id)"}},
	}
	up, down, _, err := GeneratePlan(Plan{Registry: testReg{}}, prev, DialectPostgres)
	if err != nil || !strings.Contains(up, "DROP TABLE IF EXISTS comments") || !strings.Contains(down, "CREATE TABLE comments") || !strings.Contains(down, "idx_comments_post_id") {
		t.Fatalf("dropped table down: up=%q down=%q err=%v", up, down, err)
	}
}

func TestGeneratePlan_IndexDefinitionDrift_SameName(t *testing.T) {
	userEnt := sweepEnt("users", entity.EntityConfig{
		Fields:  []schema.Field{{Name: "id", Type: schema.String}, {Name: "email", Type: schema.String}},
		Indices: []entity.Index{{Name: "idx_users_email", Columns: []string{"email"}, Unique: true}},
	})
	prev := SchemaSnapshot{
		Tables:   map[string]map[string]string{"users": {"id": "TEXT", "email": "TEXT"}},
		TableDDL: map[string]string{"users": "CREATE TABLE users (id TEXT PRIMARY KEY, email TEXT);"},
		Indices:  map[string][]string{"users": {"CREATE INDEX IF NOT EXISTS idx_users_email ON users (email)"}},
	}
	up, down, next, err := GeneratePlan(Plan{Registry: testReg{"users": userEnt}}, prev, DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	if d, c := strings.Index(up, "DROP INDEX IF EXISTS idx_users_email"), strings.Index(up, "CREATE UNIQUE INDEX IF NOT EXISTS idx_users_email"); d < 0 || c < 0 || d >= c {
		t.Fatalf("UP order wrong:\n%s", up)
	}
	if d, c := strings.Index(down, "DROP INDEX IF EXISTS idx_users_email"), strings.Index(down, "CREATE INDEX IF NOT EXISTS idx_users_email"); d < 0 || c < 0 || d >= c {
		t.Fatalf("DOWN order wrong:\n%s", down)
	}
	if len(next.Indices["users"]) != 1 || !strings.Contains(next.Indices["users"][0], "UNIQUE") {
		t.Fatalf("nextSnap indices = %v", next.Indices["users"])
	}
}

func TestParseIndexName(t *testing.T) {
	for _, tc := range []struct{ ddl, want string }{
		{"CREATE INDEX idx_simple ON users (email)", "idx_simple"},
		{"CREATE INDEX IF NOT EXISTS idx_standard ON users (email)", "idx_standard"},
		{"CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_concurrent ON users (email)", "idx_concurrent"},
		{"CREATE UNIQUE INDEX IF NOT EXISTS idx_unique ON users (email)", "idx_unique"},
		{"DROP INDEX IF EXISTS idx_drop_me", "idx_drop_me"},
		{"DROP INDEX CONCURRENTLY IF EXISTS idx_drop_concurrent", "idx_drop_concurrent"},
		{"DROP INDEX idx_plain", "idx_plain"},
	} {
		if got := parseIndexName(tc.ddl); got != tc.want {
			t.Errorf("parseIndexName(%q) = %q, want %q", tc.ddl, got, tc.want)
		}
	}
}

func TestSortDroppedTables_ForeignKeyDependency(t *testing.T) {
	tableDDL := map[string]string{
		"posts":      `CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT);`,
		"tags":       `CREATE TABLE tags (id TEXT PRIMARY KEY, name TEXT);`,
		"posts_tags": `CREATE TABLE posts_tags (post_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (post_id, tag_id), FOREIGN KEY (post_id) REFERENCES posts(id) ON DELETE CASCADE, FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE);`,
	}
	ordered := sortDroppedTables(DialectSQLite, []string{"posts", "posts_tags", "tags"}, tableDDL)
	pos := map[string]int{}
	for i, name := range ordered {
		pos[name] = i
	}
	if pos["posts_tags"] >= pos["posts"] || pos["posts_tags"] >= pos["tags"] {
		t.Fatalf("drop order wrong: %v", ordered)
	}
}

func TestDropOrderSkipsLiterals(t *testing.T) {
	tableDDL := map[string]string{
		"a": `CREATE TABLE a (id TEXT PRIMARY KEY, note TEXT DEFAULT 'REFERENCES b(id)')`,
		"b": `CREATE TABLE b (id TEXT PRIMARY KEY, a_id TEXT REFERENCES a(id))`,
	}
	if got := sortDroppedTables(DialectSQLite, []string{"a", "b"}, tableDDL); strings.Join(got, ",") != "b,a" {
		t.Fatalf("drop order = %v, want [b a]", got)
	}
}

func TestGeneratePlan_DropEntityAndPivot_PostgresOrdering(t *testing.T) {
	tagEnt := sweepEnt("tags", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}}})
	postEnt := sweepEnt("posts", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}},
		Relations: []entity.Relation{{Name: "tags", Type: entity.RelManyToMany, Entity: "tags", Through: "posts_tags", LocalKey: "post_id", ForeignKeyTarget: "tag_id"}},
	})
	prev := SnapshotFromPlan(Plan{Registry: testReg{"posts": postEnt, "tags": tagEnt}}, DialectPostgres)
	up, down, _, err := GeneratePlan(Plan{Registry: testReg{"tags": tagEnt}}, prev, DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	if p, m := strings.Index(up, "DROP TABLE IF EXISTS posts_tags;"), strings.Index(up, "DROP TABLE IF EXISTS posts;"); p < 0 || m < 0 || p >= m {
		t.Fatalf("UP order wrong:\n%s", up)
	}
	if m, p := strings.Index(down, "CREATE TABLE IF NOT EXISTS posts ("), strings.Index(down, "CREATE TABLE IF NOT EXISTS posts_tags ("); m < 0 || p < 0 || m >= p {
		t.Fatalf("DOWN order wrong:\n%s", down)
	}
}

func TestGeneratePlan_CaseInsensitiveTableIdentity(t *testing.T) {
	tagEnt := sweepEnt("tags", entity.EntityConfig{
		Table: "Tags", Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}},
		Relations: []entity.Relation{entity.ManyToMany("posts", "posts", "Posts_Tags", "tag_id", "post_id")},
	})
	postEnt := sweepEnt("posts", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}},
		Relations: []entity.Relation{entity.ManyToMany("tags", "tags", "Posts_Tags", "post_id", "tag_id")},
	})
	prev := SchemaSnapshot{
		Tables:   map[string]map[string]string{"posts": {"id": "TEXT", "title": "TEXT"}, "tags": {"id": "TEXT", "name": "TEXT"}, "posts_tags": {"post_id": "TEXT", "tag_id": "TEXT"}},
		TableDDL: map[string]string{"posts": "CREATE TABLE posts (id TEXT PRIMARY KEY, title TEXT);", "tags": "CREATE TABLE tags (id TEXT PRIMARY KEY, name TEXT);", "posts_tags": "CREATE TABLE posts_tags (post_id TEXT NOT NULL, tag_id TEXT NOT NULL, PRIMARY KEY (post_id, tag_id));"},
	}
	if up, _, _, err := GeneratePlan(Plan{Registry: testReg{"posts": postEnt, "tags": tagEnt}}, prev, DialectPostgres); err != nil || strings.Contains(up, "DROP TABLE") || strings.Contains(up, "CREATE TABLE") {
		t.Fatalf("case-only diff emitted table DDL: %q, %v", up, err)
	}
}

func TestDropOrderKeepsLookAlikeTables(t *testing.T) {
	tables := []string{"kiosk", "Kiosk"}
	got := sortDroppedTables(DialectSQLite, tables, map[string]string{})
	slices.Sort(got)
	want := slices.Clone(tables)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("drop plan = %q, want %q", got, want)
	}
}

// ---- Pivot drift & snapshot key tests ----

func TestDiffSchemaPostgresPivotKeyChange(t *testing.T) {
	for _, table := range []string{"posts", "Posts"} {
		t.Run(table, func(t *testing.T) { diffPivotKeyChange(t, table) })
	}
}

func diffPivotKeyChange(t *testing.T, table string) {
	t.Helper()
	db, m := mock(t)
	m.ExpectQuery("SELECT version").WillReturnRows(sqlmock.NewRows([]string{"version"}).AddRow("PostgreSQL 16"))
	m.ExpectQuery("information_schema.columns").WillReturnRows(sqlmock.NewRows([]string{"table", "column", "type"}).
		AddRow(0, "id", "text").AddRow(0, "slug", "text").AddRow(1, "id", "text").AddRow(2, "post_id", "text").AddRow(2, "tag_id", "text"))
	m.ExpectQuery("con.contype = 'p'").WillReturnRows(sqlmock.NewRows([]string{"table", "constraint", "column"}).AddRow(0, "posts_pkey", "id").AddRow(1, "tags_pkey", "id"))
	m.ExpectQuery("con.contype = 'f'").WillReturnRows(sqlmock.NewRows([]string{"table", "constraint", "schema", "current", "reference", "column", "key", "action"}))
	m.ExpectQuery("JOIN pg_index i").WillReturnRows(sqlmock.NewRows([]string{"table", "name", "unique", "partial", "constraint", "column"}).
		AddRow(0, "posts_pkey", true, false, false, "id").AddRow(1, "tags_pkey", true, false, false, "id"))
	m.ExpectQuery("con.contype = 'p'").WillReturnRows(sqlmock.NewRows([]string{"table", "constraint", "column"}).AddRow(0, "post_tags_pkey", "post_id").AddRow(0, "post_tags_pkey", "tag_id"))
	m.ExpectQuery("con.contype = 'f'").WillReturnRows(sqlmock.NewRows([]string{"table", "constraint", "schema", "current", "reference", "column", "key", "action"}).
		AddRow(0, "post_tags_post_id_fkey", "public", true, "posts", "post_id", "id", "c").
		AddRow(0, "post_tags_tag_id_fkey", "public", true, "tags", "tag_id", "id", "c"))
	changes, err := DiffSchema(context.Background(), db, pivotKeyChangePlanFor(table, "slug").Registry)
	if err != nil {
		t.Fatal(err)
	}
	var stmts []string
	for _, c := range changes {
		stmts = append(stmts, c.SQL)
	}
	joined := strings.Join(stmts, "\n")
	for _, want := range []string{"DROP CONSTRAINT", "ADD PRIMARY KEY (slug)", "ALTER TABLE post_tags ADD FOREIGN KEY (post_id) REFERENCES " + table + "(slug) ON DELETE CASCADE"} {
		if !strings.Contains(joined, want) {
			t.Errorf("omits %q: %s", want, joined)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestDiffSchemaPostgresPivotKeyChangeLive(t *testing.T) {
	db := pgtest.DB(t)
	ctx := context.Background()
	if err := AutoMigrate(db, pivotKeyChangePlanFor("posts", "id").Registry); err != nil {
		t.Fatal(err)
	}
	changed := pivotKeyChangePlanFor("posts", "slug")
	changes, err := DiffSchema(ctx, db, changed.Registry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	if ch, err := DiffSchema(ctx, db, changed.Registry); err != nil || len(ch) != 0 {
		t.Fatalf("post-plan not converged: %v, %v", ch, err)
	}
}

func TestPivotDriftRefused(t *testing.T) {
	base := pivotDriftPlan("post_id", "tag_id", schema.String)
	variants := map[string]Plan{
		"local":   pivotDriftPlan("article_id", "tag_id", schema.String),
		"foreign": pivotDriftPlan("post_id", "label_id", schema.String),
		"type":    pivotDriftPlan("post_id", "tag_id", schema.Int),
	}
	for _, dialect := range []Dialect{DialectSQLite, DialectPostgres} {
		for name, changed := range variants {
			t.Run(string(dialect)+"/"+name, func(t *testing.T) {
				checkPivotDriftCase(t, dialect, base, changed)
			})
		}
		if _, _, _, err := GeneratePlan(base, SnapshotFromPlan(base, dialect), dialect); err != nil {
			t.Fatalf("unchanged pivot: %v", err)
		}
	}
}

func checkPivotDriftCase(t *testing.T, dialect Dialect, base, changed Plan) {
	t.Helper()
	if _, _, _, err := GeneratePlan(changed, SnapshotFromPlan(base, dialect), dialect); err == nil || !strings.Contains(err.Error(), "post_tags") {
		t.Errorf("GeneratePlan = %v, want post_tags refusal", err)
	}
	if dialect != DialectSQLite {
		return
	}
	db := openMigrateSQLite(t)
	if err := AutoMigrate(db, base.Registry); err != nil {
		t.Fatal(err)
	}
	if _, err := DiffSchema(context.Background(), db, changed.Registry); err == nil || !strings.Contains(err.Error(), "post_tags") {
		t.Errorf("DiffSchema = %v, want post_tags refusal", err)
	}
	if err := AutoMigrate(db, changed.Registry); err == nil || !strings.Contains(err.Error(), "post_tags") {
		t.Errorf("AutoMigrate = %v, want post_tags refusal", err)
	}
}

func TestPivotConstraintDriftRefused(t *testing.T) {
	plan := pivotDriftPlan("post_id", "tag_id", schema.String)
	for name, constraints := range map[string]string{
		"missing primary key":  `FOREIGN KEY (post_id) REFERENCES posts(id) ON DELETE CASCADE, FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE`,
		"missing foreign keys": `PRIMARY KEY (post_id, tag_id)`,
		"missing cascade":      `PRIMARY KEY (post_id, tag_id), FOREIGN KEY (post_id) REFERENCES posts(id), FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE`,
		"wrong endpoint":       `PRIMARY KEY (post_id, tag_id), FOREIGN KEY (post_id) REFERENCES tags(id) ON DELETE CASCADE, FOREIGN KEY (tag_id) REFERENCES posts(id) ON DELETE CASCADE`,
	} {
		t.Run(name, func(t *testing.T) {
			db := openMigrateSQLite(t)
			if err := AutoMigrate(db, plan.Registry); err != nil {
				t.Fatal(err)
			}
			sweepExec(t, db, `DROP TABLE post_tags; CREATE TABLE post_tags (post_id TEXT NOT NULL, tag_id TEXT NOT NULL, `+constraints+`)`)
			if ch, err := DiffSchema(context.Background(), db, plan.Registry); err == nil || !strings.Contains(err.Error(), "post_tags") || len(ch) != 0 {
				t.Errorf("DiffSchema = %v, %v", ch, err)
			}
			if err := AutoMigrate(db, plan.Registry); err == nil || !strings.Contains(err.Error(), "post_tags") {
				t.Errorf("AutoMigrate = %v", err)
			}
		})
	}
}

func TestSharedPivotEndpointDriftRefused(t *testing.T) {
	plan := pivotDriftPlan("post_id", "tag_id", schema.String)
	reg := plan.Registry.(testReg)
	reg["articles"] = sweepEnt("articles", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "id", Type: schema.String}},
		Relations: []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")},
	})
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		if up, _, _, err := GeneratePlan(plan, SchemaSnapshot{}, d); err == nil || !strings.Contains(err.Error(), "post_tags") || up != "" {
			t.Errorf("GeneratePlan(%s) = %q, %v", d, up, err)
		}
	}
	db := openMigrateSQLite(t)
	if _, err := DiffSchema(context.Background(), db, reg); err == nil || !strings.Contains(err.Error(), "post_tags") {
		t.Errorf("DiffSchema = %v", err)
	}
	if err := AutoMigrate(db, reg); err == nil || !strings.Contains(err.Error(), "post_tags") {
		t.Errorf("AutoMigrate = %v", err)
	}
}

func reciprocalPivotDriftPlan(local, foreign string) Plan {
	return Plan{Registry: testReg{
		"posts": sweepEnt("posts", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String}}, Relations: []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")}}),
		"tags":  sweepEnt("tags", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int}}, Relations: []entity.Relation{entity.ManyToMany("posts", "posts", "post_tags", local, foreign)}}),
	}}
}

func TestReciprocalPivotDriftRefused(t *testing.T) {
	base := reciprocalPivotDriftPlan("tag_id", "post_id")
	for _, tc := range []struct{ name, local, foreign string }{
		{"local column", "label_id", "post_id"},
		{"target column", "tag_id", "article_id"},
		{"endpoint types", "post_id", "tag_id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkReciprocalPivotRefused(t, base, reciprocalPivotDriftPlan(tc.local, tc.foreign))
		})
	}
}

func checkReciprocalPivotRefused(t *testing.T, base, changed Plan) {
	t.Helper()
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		checkReciprocalPivotGenerateRefused(t, d, base, changed, false)
		checkReciprocalPivotGenerateRefused(t, d, base, changed, true)
	}
	checkReciprocalPivotLiveRefused(t, base, changed, false)
	checkReciprocalPivotLiveRefused(t, base, changed, true)
}

func checkReciprocalPivotGenerateRefused(t *testing.T, d Dialect, base, changed Plan, initial bool) {
	t.Helper()
	t.Run(string(d)+"/initial="+strconv.FormatBool(initial), func(t *testing.T) {
		prev := SchemaSnapshot{}
		if !initial {
			prev = SnapshotFromPlan(base, d)
		}
		if up, down, _, err := GeneratePlan(changed, prev, d); err == nil || !strings.Contains(err.Error(), "post_tags") || up != "" || down != "" {
			t.Errorf("GeneratePlan = (%q, %q, %v)", up, down, err)
		}
	})
}

func checkReciprocalPivotLiveRefused(t *testing.T, base, changed Plan, initial bool) {
	t.Helper()
	db := openMigrateSQLite(t)
	if !initial {
		if err := AutoMigrate(db, base.Registry); err != nil {
			t.Fatal(err)
		}
	}
	if ch, err := DiffSchema(context.Background(), db, changed.Registry); err == nil || !strings.Contains(err.Error(), "post_tags") || len(ch) != 0 {
		t.Errorf("DiffSchema initial=%v = (%v, %v)", initial, ch, err)
	}
	if err := AutoMigrate(db, changed.Registry); err == nil || !strings.Contains(err.Error(), "post_tags") {
		t.Errorf("AutoMigrate initial=%v = %v", initial, err)
	}
	if initial && countRow(t, db, "SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('posts', 'tags', 'post_tags')") != 0 {
		t.Error("refused initial boot created tables")
	}
}

func TestReciprocalPivotDeclarationsAgree(t *testing.T) {
	plan := reciprocalPivotDriftPlan("tag_id", "post_id")
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		up, _, next, err := GeneratePlan(plan, SchemaSnapshot{}, d)
		if err != nil || strings.Count(up, "CREATE TABLE IF NOT EXISTS post_tags (") != 1 {
			t.Fatalf("initial %s = (%q, %v)", d, up, err)
		}
		if up, down, _, err := GeneratePlan(plan, next, d); err != nil || up != "" || down != "" {
			t.Fatalf("unchanged %s = (%q, %q, %v)", d, up, down, err)
		}
	}
	db := openMigrateSQLite(t)
	if err := AutoMigrate(db, plan.Registry); err != nil {
		t.Fatal(err)
	}
	if ch, err := DiffSchema(context.Background(), db, plan.Registry); err != nil || len(ch) != 0 {
		t.Fatalf("live diff = %v, %v", ch, err)
	}
	if err := AutoMigrate(db, plan.Registry); err != nil {
		t.Fatal(err)
	}
	sweepExec(t, db, "INSERT INTO posts (id) VALUES ('post-1')", "INSERT INTO tags (id) VALUES (1)", "INSERT INTO post_tags (post_id, tag_id) VALUES ('post-1', 1)")
	if n := countRow(t, db, "SELECT COUNT(*) FROM tags JOIN post_tags ON tags.id = post_tags.tag_id JOIN posts ON posts.id = post_tags.post_id"); n != 1 {
		t.Fatalf("join count = %d, want 1", n)
	}
}

func TestPivotSnapshotRecordsCompositeKey(t *testing.T) {
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		t.Run(string(d), func(t *testing.T) {
			plan := pivotDriftPlan("post_id", "tag_id", schema.String)
			prev := SnapshotFromPlan(plan, d)
			if !slices.Equal(prev.PrimaryKeys["post_tags"], []string{"post_id", "tag_id"}) {
				t.Errorf("pivot key = %v", prev.PrimaryKeys["post_tags"])
			}
			plan.Registry.(testReg)["links"] = sweepEnt("links", entity.EntityConfig{
				Table: "post_tags", PrimaryKey: []string{"id"},
				Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "post_id", Type: schema.String, Required: true}, {Name: "tag_id", Type: schema.String, Required: true}},
			})
			if up, _, _, err := GeneratePlan(plan, prev, d); err != nil || (!strings.Contains(up, "PRIMARY KEY (id)") && !strings.Contains(up, "id TEXT PRIMARY KEY")) {
				t.Fatalf("pivot takeover: %s, %v", up, err)
			}
		})
	}
}

// ---- Primary key concurrency & restore tests ----

func TestConvergeKeyRereadsLiveKey(t *testing.T) {
	db := openMigrateSQLite(t)
	db.SetMaxOpenConns(1)
	sweepExec(t, db, "CREATE TABLE enrollments (student_id TEXT NOT NULL, course_id TEXT NOT NULL, PRIMARY KEY (student_id, course_id))", "INSERT INTO enrollments (student_id, course_id) VALUES ('s1', 'c1')")
	ent := sweepEnt("enrollment", entity.EntityConfig{
		Table: "enrollments", PrimaryKey: []string{"student_id", "course_id"},
		Fields: []schema.Field{{Name: "student_id", Type: schema.String, Required: true}, {Name: "course_id", Type: schema.String, Required: true}},
	})
	if err := convergeKey(context.Background(), db, ent, map[string]*entity.Entity{"enrollment": ent}, DialectSQLite, liveKey{cols: []string{"id"}}, nil); err != nil {
		t.Fatalf("convergeKey with stale key: %v", err)
	}
}

func TestMigrateEntityRereadsAbsentTable(t *testing.T) {
	db := openMigrateSQLite(t)
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	sweepExec(t, db, "CREATE TABLE widgets (id TEXT NOT NULL PRIMARY KEY, title TEXT)")
	ent := sweepEnt("widget", entity.EntityConfig{
		Table: "widgets", PrimaryKey: []string{"sku"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "title", Type: schema.String}, {Name: "sku", Type: schema.String, Required: true}},
	})
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	var deferred []SchemaChange
	if err := migrateEntity(ctx, tx, ent, map[string]*entity.Entity{"widget": ent}, DialectSQLite, nil, nil, &deferred); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	sweepExec(t, db, "INSERT INTO widgets (id, title, sku) VALUES ('a', 't', 's')")
	var pk string
	if err := db.QueryRowContext(ctx, "SELECT name FROM pragma_table_info('widgets') WHERE pk > 0").Scan(&pk); err != nil || pk != "sku" {
		t.Fatalf("key = %q (%v), want sku", pk, err)
	}
	for _, nth := range []int{1, 2} {
		if err := migrateEntity(ctx, &failExec{DB: db, failQuery: nth}, ent, map[string]*entity.Entity{"widget": ent}, DialectSQLite, nil, nil, &deferred); err == nil || !strings.Contains(err.Error(), "injected query failure") {
			t.Fatalf("query %d failing: %v", nth, err)
		}
	}
}

func TestConvergeKeyRestoresLegacyAlter(t *testing.T) {
	ent := sweepEnt("widget", entity.EntityConfig{
		Table: "widgets", PrimaryKey: []string{"code"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "code", Type: schema.String, Required: true}},
	})
	for _, tc := range []struct {
		name  string
		match []string
		want  string
	}{
		{"rebuild fails", []string{"DROP TABLE"}, "injected failure: DROP TABLE"},
		{"restore fails", []string{"legacy_alter_table=OFF"}, "restore legacy_alter_table"},
		{"both fail", []string{"DROP TABLE", "legacy_alter_table=OFF"}, "injected failure: DROP TABLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openMigrateSQLite(t)
			db.SetMaxOpenConns(1)
			sweepExec(t, db, "CREATE TABLE widgets (id TEXT NOT NULL PRIMARY KEY, code TEXT NOT NULL)")
			exec := &failExec{DB: db, match: tc.match}
			err := convergeKey(context.Background(), exec, ent, map[string]*entity.Entity{"widget": ent}, DialectSQLite, liveKey{cols: []string{"id"}}, nil)
			if exec.hits != len(tc.match) || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("hits=%d err=%v want %q", exec.hits, err, tc.want)
			}
			if tc.name == "rebuild fails" {
				assertSQLitePragma(t, db, "legacy_alter_table", 0)
			}
		})
	}
}

// ---- Type change, rename, default, FK, qualified refs, index & view tests ----

func TestDiffEntityFromLive_TypeChangeDetected(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "count", Type: schema.Int}}, nil, "id")
	ch, err := diffEntityFromLive(ent, nil, DialectSQLite, map[string]string{"id": "TEXT", "count": "TEXT"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(ch, func(c SchemaChange) bool {
		return strings.Contains(c.Summary, "count") && strings.Contains(strings.ToLower(c.Summary), "type") && c.Destructive
	}) {
		t.Fatalf("destructive type change not surfaced: %+v", ch)
	}
}

func TestDiffEntityFromLive_NoTypeChangeWhenMatching(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "count", Type: schema.Int}}, nil, "id")
	ch, err := diffEntityFromLive(ent, nil, DialectSQLite, map[string]string{"id": "TEXT", "count": "INTEGER"})
	if err != nil || slices.ContainsFunc(ch, func(c SchemaChange) bool { return strings.Contains(strings.ToLower(c.Summary), "type") }) {
		t.Fatalf("unexpected type change: %+v, %v", ch, err)
	}
}

func TestDiffEntityFromLive_RenameColumn(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "label", Type: schema.String}}, nil, "id")
	ent.Config.Renames = map[string]string{"name": "label"}
	ch, err := diffEntityFromLive(ent, nil, DialectSQLite, map[string]string{"id": "TEXT", "name": "TEXT"})
	if err != nil {
		t.Fatal(err)
	}
	sawRename := false
	for _, c := range ch {
		s := strings.ToUpper(c.SQL)
		if strings.Contains(s, "RENAME COLUMN") {
			sawRename = true
			if c.Destructive {
				t.Error("rename must not be destructive")
			}
		}
		if (strings.Contains(s, "DROP COLUMN") && strings.Contains(c.Summary, "name")) || (strings.Contains(s, "ADD COLUMN") && strings.Contains(c.Summary, "label")) {
			t.Errorf("rename emitted drop/add: %+v", c)
		}
	}
	if !sawRename {
		t.Fatalf("expected RENAME COLUMN: %+v", ch)
	}
}

func TestRenamesInSortedOrder(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "a2", Type: schema.String}, {Name: "b2", Type: schema.String}, {Name: "c2", Type: schema.String}, {Name: "d2", Type: schema.String}}, nil, "id")
	ent.Config.Renames = map[string]string{"d1": "d2", "b1": "b2", "a1": "a2", "c1": "c2"}
	live := map[string]string{"id": "TEXT", "a1": "TEXT", "b1": "TEXT", "c1": "TEXT", "d1": "TEXT"}
	for range 20 {
		ch, err := diffEntityFromLive(ent, nil, DialectSQLite, live)
		if err != nil {
			t.Fatal(err)
		}
		var olds []string
		for _, c := range ch {
			if _, rest, ok := strings.Cut(c.SQL, "RENAME COLUMN "); ok {
				olds = append(olds, strings.Fields(rest)[0])
			}
		}
		if strings.Join(olds, ",") != "a1,b1,c1,d1" {
			t.Fatalf("rename order = %v", olds)
		}
	}
}

func TestAdditiveChanges_ExcludesRename(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "label", Type: schema.String}}, nil, "id")
	ent.Config.Renames = map[string]string{"oldcol": "label"}
	adds, err := additiveChanges(ent, nil, DialectSQLite, map[string]string{"id": "TEXT", "oldcol": "TEXT"})
	if err != nil || slices.ContainsFunc(adds, func(c SchemaChange) bool { return strings.Contains(strings.ToUpper(c.SQL), "RENAME COLUMN") }) {
		t.Fatalf("additive path included rename: %+v, %v", adds, err)
	}
}

func TestAdditiveChanges_NotFooledByRenameInDefault(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "note", Type: schema.String, Default: "rename column"}}, nil, "id")
	if adds, err := additiveChanges(ent, nil, DialectSQLite, map[string]string{"id": "TEXT"}); err != nil || !hasChangeMatching(adds, "note", "", "") {
		t.Fatalf("ADD COLUMN note excluded: %+v, %v", adds, err)
	}
}

func TestDiffEntityFromLive_RenameAndTypeChange(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "label", Type: schema.Int}}, nil, "id")
	ent.Config.Renames = map[string]string{"name": "label"}
	ch, err := diffEntityFromLive(ent, nil, DialectSQLite, map[string]string{"id": "TEXT", "name": "TEXT"})
	if err != nil {
		t.Fatal(err)
	}
	sawRename := slices.ContainsFunc(ch, func(c SchemaChange) bool { return strings.Contains(strings.ToUpper(c.SQL), "RENAME COLUMN") })
	sawType := slices.ContainsFunc(ch, func(c SchemaChange) bool { return strings.Contains(strings.ToLower(c.Summary), "change column label") })
	if !sawRename || !sawType {
		t.Fatalf("sawRename=%v sawType=%v: %+v", sawRename, sawType, ch)
	}
}

func TestDiffEntityFromLive_RawTypeNotFlagged(t *testing.T) {
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "addr", RawType: "email_address"}}, nil, "id")
	if ch, err := diffEntityFromLive(ent, nil, DialectPostgres, map[string]string{"id": "text", "addr": "text"}); err != nil || slices.ContainsFunc(ch, func(c SchemaChange) bool { return strings.Contains(strings.ToLower(c.Summary), "change column addr") }) {
		t.Fatalf("RawType flagged as type change: %+v, %v", ch, err)
	}
}

func TestRetypeCastsTextToInteger(t *testing.T) {
	for _, tc := range []struct{ from, to, dflt, want string }{
		{"text", "INTEGER", "", `ALTER TABLE "t" ALTER COLUMN "c" DROP DEFAULT, ALTER COLUMN "c" TYPE INTEGER USING "c"::INTEGER`},
		{"character varying", "BIGINT", " DEFAULT 5", `ALTER TABLE "t" ALTER COLUMN "c" DROP DEFAULT, ALTER COLUMN "c" TYPE BIGINT USING "c"::BIGINT, ALTER COLUMN "c" SET DEFAULT 5`},
		{"text", "VARCHAR(10)", " DEFAULT 'x'", `ALTER TABLE "t" ALTER COLUMN "c" TYPE VARCHAR(10)`},
		{"integer", "TEXT", "", `ALTER TABLE "t" ALTER COLUMN "c" TYPE TEXT`},
		{"integer", "BIGINT", "", `ALTER TABLE "t" ALTER COLUMN "c" TYPE BIGINT`},
	} {
		if got := alterColumnTypeSQL(`"t"`, `"c"`, tc.from, tc.to, tc.dflt); got != tc.want {
			t.Errorf("%s -> %s: got %s, want %s", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestSQLDefaultRendersJSONForMapsAndSlices(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field schema.Field
		want  string
	}{
		{"map", schema.Field{Name: "flags", Type: schema.JSON, Default: map[string]any{"a": 1}}, `'{"a":1}'`},
		{"slice", schema.Field{Name: "tags", Type: schema.JSON, Default: []any{"x", "y"}}, `'["x","y"]'`},
		{"empty map", schema.Field{Name: "cfg", Type: schema.JSON, Default: map[string]any{}}, `'{}'`},
		{"empty slice", schema.Field{Name: "list", Type: schema.JSON, Default: []any{}}, `'[]'`},
		{"string passthrough", schema.Field{Name: "ok", Type: schema.JSON, Default: `{"a":1}`}, `'{"a":1}'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SQLDefault(tc.field, DialectPostgres); got != tc.want || strings.Contains(got, "map[") || strings.Contains(got, "[x y]") {
				t.Errorf("SQLDefault(%s) = %s, want %s", tc.name, got, tc.want)
			}
		})
	}
}

func TestSQLDefaultJSONCannotEscapeItsLiteral(t *testing.T) {
	got := SQLDefault(schema.Field{Name: "x", Type: schema.JSON, Default: map[string]any{"k": `'); DROP TABLE things; --`}}, DialectPostgres)
	if !strings.HasPrefix(got, "'") || !strings.HasSuffix(got, "'") || strings.Count(got, "'")%2 != 0 || (strings.Contains(got, "DROP TABLE things; --'") && !strings.Contains(got, "''")) {
		t.Fatalf("unsafe JSON default: %s", got)
	}
}

func TestSQLDefaultWritesNumbersBare(t *testing.T) {
	for _, tc := range []struct {
		name string
		def  any
		want string
	}{
		{"int64", int64(9007199254740993), "9007199254740993"},
		{"json.Number", json.Number("9007199254740993"), "9007199254740993"},
		{"json.Number exponent", json.Number("-1.5e300"), "-1.5e300"},
		{"json.Number not a number", json.Number("1); DROP TABLE t; --"), "'1); DROP TABLE t; --'"},
		{"json.Number hex", json.Number("0x10"), "'0x10'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SQLDefault(schema.Field{Name: "n", Type: schema.Int, Default: tc.def}, DialectPostgres); got != tc.want {
				t.Errorf("SQLDefault = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestFKTakesIntegerRawKeyType(t *testing.T) {
	for _, tc := range []struct{ raw, sqlite, pg string }{
		{"INT", "INTEGER", "INTEGER"}, {"integer", "INTEGER", "INTEGER"}, {"int4", "INTEGER", "INTEGER"},
		{"bigint", "INTEGER", "BIGINT"}, {"int8", "INTEGER", "BIGINT"}, {"SMALLINT", "INTEGER", "SMALLINT"},
		{"serial", "INTEGER", "INTEGER"}, {"BigSerial", "INTEGER", "BIGINT"}, {"SMALLSERIAL", "INTEGER", "SMALLINT"}, {"smallserial", "INTEGER", "SMALLINT"},
	} {
		parent := sweepEnt("counters", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.Int, RawType: tc.raw}}})
		child := sweepEnt("hits", entity.EntityConfig{Fields: []schema.Field{{Name: "counter_id", Type: schema.Relation}}, Relations: []entity.Relation{entity.BelongsTo("counter", "counters", "counter_id")}})
		all := map[string]*entity.Entity{"counters": parent, "hits": child}
		fk := child.GetFields()[slices.IndexFunc(child.GetFields(), func(f schema.Field) bool { return f.Name == "counter_id" })]
		if got := columnSQLType(child, fk, all, DialectSQLite); got != tc.sqlite {
			t.Errorf("%q sqlite = %s, want %s", tc.raw, got, tc.sqlite)
		}
		if got := columnSQLType(child, fk, all, DialectPostgres); got != tc.pg {
			t.Errorf("%q pg = %s, want %s", tc.raw, got, tc.pg)
		}
		if got := fkColumnSQLType(parent, "id", all, DialectPostgres); strings.Contains(strings.ToLower(tc.raw), "serial") && got != tc.pg {
			t.Errorf("%q pivot = %s, want %s", tc.raw, got, tc.pg)
		}
	}
}

func TestDeclaredForeignKeysErrorNamesColumn(t *testing.T) {
	src := rawEnt("child", "child", []schema.Field{{Name: "x", Type: schema.String}}, []entity.Relation{{Name: "parent", Type: entity.RelManyToOne, Entity: "parent", ForeignKey: []string{"p;id"}}}, "id")
	target := rawEnt("parent", "parent", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")
	if _, err := declaredForeignKeys(src, map[string]*entity.Entity{"child": src, "parent": target}); err == nil || !strings.Contains(err.Error(), `invalid column "p;id"`) {
		t.Fatalf("got %v, want invalid column error", err)
	}
}

func TestAutoMigrateSkipsOwnerFKIndex(t *testing.T) {
	db := openMigrateSQLite(t)
	reg := testReg{
		"users":    sweepEnt("users", entity.EntityConfig{}),
		"projects": sweepEnt("projects", entity.EntityConfig{}),
		"tasks": sweepEnt("tasks", entity.EntityConfig{
			Scope:     &entity.ScopeConfig{OwnerField: "user_id"},
			Fields:    []schema.Field{{Name: "user_id", Type: schema.String}, {Name: "project_id", Type: schema.String}},
			Relations: []entity.Relation{entity.BelongsTo("user", "users", "user_id"), entity.BelongsTo("project", "projects", "project_id")},
		}),
	}
	if err := AutoMigrateContext(context.Background(), db, reg); err != nil {
		t.Fatal(err)
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='tasks' AND name='idx_tasks_project_id'`) != 1 {
		t.Fatal("idx_tasks_project_id missing")
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='tasks' AND name='idx_tasks_user_id'`) != 0 {
		t.Error("idx_tasks_user_id should not exist")
	}
}

func TestAutoMigrateRejectsBadOnDelete(t *testing.T) {
	db := openMigrateSQLite(t)
	reg := testReg{
		"users": sweepEnt("users", entity.EntityConfig{}),
		"notes": sweepEnt("notes", entity.EntityConfig{
			Fields:    []schema.Field{{Name: "user_id", Type: schema.String}},
			Relations: []entity.Relation{entity.BelongsTo("user", "users", "user_id").OnDeleteAction("CASCADE; DROP TABLE users")},
		}),
	}
	if err := AutoMigrateContext(context.Background(), db, reg); err == nil || !strings.Contains(err.Error(), "invalid ON DELETE action") {
		t.Fatalf("AutoMigrate = %v, want invalid ON DELETE action", err)
	}
	if sqliteHasObject(t, db, "notes") {
		t.Error("notes created despite refused ON DELETE action")
	}
}

func TestQualifiedReferencesParse(t *testing.T) {
	ddl := map[string]string{
		"app.a": `CREATE TABLE app.a (id TEXT PRIMARY KEY)`,
		"app.b": `CREATE TABLE app.b (id TEXT PRIMARY KEY, a_id TEXT, FOREIGN KEY (a_id) REFERENCES app.a(id) ON DELETE CASCADE)`,
	}
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		if got := sortDroppedTables(d, []string{"app.a", "app.b"}, ddl); strings.Join(got, ",") != "app.b,app.a" {
			t.Errorf("%s: drop order = %v", d, got)
		}
		if got := snapshotMutatingReferrers(d, SchemaSnapshot{TableDDL: ddl}, "app.a"); !slices.Equal(got, []string{"app.b"}) {
			t.Errorf("%s: referrers = %v", d, got)
		}
		if got := recordedReferencesOnto(d, ddl, "app.a"); len(got["app.b"]) != 1 || !slices.Equal(got["app.b"][0], []string{"id"}) {
			t.Errorf("%s: recorded = %v", d, got)
		}
		if got := snapshotMutatingReferrers(d, SchemaSnapshot{TableDDL: ddl}, "a"); len(got) != 0 {
			t.Errorf("%s: bare a matched %v", d, got)
		}
	}
}

func TestSQLiteBareReferencesResolve(t *testing.T) {
	ddl := map[string]string{
		"aux.a":  `CREATE TABLE aux.a (id TEXT PRIMARY KEY)`,
		"aux.b":  `CREATE TABLE aux.b (id TEXT PRIMARY KEY, a_id TEXT, FOREIGN KEY (a_id) REFERENCES a(id) ON DELETE CASCADE)`,
		"a":      `CREATE TABLE a (id TEXT PRIMARY KEY)`,
		"main.c": `CREATE TABLE main.c (id TEXT PRIMARY KEY)`,
		"main.d": `CREATE TABLE main.d (id TEXT PRIMARY KEY, c_id TEXT, FOREIGN KEY (c_id) REFERENCES c(id) ON DELETE SET NULL)`,
	}
	snap := SchemaSnapshot{TableDDL: ddl}
	if got := sortDroppedTables(DialectSQLite, []string{"aux.a", "aux.b"}, ddl); strings.Join(got, ",") != "aux.b,aux.a" {
		t.Errorf("drop order = %v", got)
	}
	if got := snapshotMutatingReferrers(DialectSQLite, snap, "aux.a"); !slices.Equal(got, []string{"aux.b"}) {
		t.Errorf("aux.a referrers = %v", got)
	}
	if got := recordedReferencesOnto(DialectSQLite, ddl, "aux.a"); len(got["aux.b"]) != 1 || !slices.Equal(got["aux.b"][0], []string{"id"}) {
		t.Errorf("aux.a recorded = %v", got)
	}
	if got := snapshotMutatingReferrers(DialectSQLite, snap, "a"); len(got) != 0 {
		t.Errorf("bare a referrers = %v", got)
	}
	for _, table := range []string{"main.c", "c"} {
		if got := snapshotMutatingReferrers(DialectSQLite, snap, table); !slices.Equal(got, []string{"main.d"}) {
			t.Errorf("%s referrers = %v", table, got)
		}
	}
}

func TestPostgresBareReferencesResolve(t *testing.T) {
	snap := SchemaSnapshot{TableDDL: map[string]string{"s.kids": `CREATE TABLE s.kids (id TEXT PRIMARY KEY, parent_id TEXT, FOREIGN KEY (parent_id) REFERENCES parents (id) ON DELETE CASCADE)`}}
	for _, table := range []string{"parents", "public.parents"} {
		if got := snapshotMutatingReferrers(DialectPostgres, snap, table); !slices.Equal(got, []string{"s.kids"}) {
			t.Errorf("%s referrers = %v", table, got)
		}
	}
	if got := snapshotMutatingReferrers(DialectPostgres, snap, "s.parents"); len(got) != 0 {
		t.Errorf("s.parents referrers = %v", got)
	}
}

func TestCreateIndexSQLPerDialect(t *testing.T) {
	for _, tt := range []struct {
		dialect Dialect
		unique  bool
		table   string
		want    string
	}{
		{DialectPostgres, false, "widgets", "CREATE INDEX IF NOT EXISTS idx_w ON widgets (a)"},
		{DialectSQLite, false, "widgets", "CREATE INDEX IF NOT EXISTS idx_w ON widgets (a)"},
		{DialectPostgres, true, "widgets", "CREATE UNIQUE INDEX IF NOT EXISTS idx_w ON widgets (a)"},
		{DialectSQLite, true, "widgets", "CREATE UNIQUE INDEX IF NOT EXISTS idx_w ON widgets (a)"},
		{DialectPostgres, false, "app.widgets", "CREATE INDEX IF NOT EXISTS idx_w ON app.widgets (a)"},
		{DialectSQLite, false, "app.widgets", "CREATE INDEX IF NOT EXISTS app.idx_w ON widgets (a)"},
		{DialectPostgres, true, "app.widgets", "CREATE UNIQUE INDEX IF NOT EXISTS idx_w ON app.widgets (a)"},
		{DialectSQLite, true, "app.widgets", "CREATE UNIQUE INDEX IF NOT EXISTS app.idx_w ON widgets (a)"},
	} {
		if got := createIndexSQL(tt.dialect, tt.unique, "idx_w", tt.table, "a"); got != tt.want {
			t.Errorf("createIndexSQL(%v,%v,%q) = %q, want %q", tt.dialect, tt.unique, tt.table, got, tt.want)
		}
	}
}

func TestSQLType_AutoIncrementSerialOnPostgres(t *testing.T) {
	f := schema.Field{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}
	if got := SQLType(f, DialectPostgres); got != "BIGSERIAL" {
		t.Errorf("pg AutoIncrement = %q", got)
	}
	if got := SQLType(schema.Field{Name: "n", Type: schema.Int}, DialectPostgres); got != "BIGINT" {
		t.Errorf("pg Int = %q", got)
	}
	if got := SQLType(f, DialectSQLite); got != "INTEGER" {
		t.Errorf("sqlite AutoIncrement = %q", got)
	}
}

func TestViewRender_RejectsUnsafeName(t *testing.T) {
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("render with unsafe view name should panic")
		}
		if s, ok := r.(string); !ok || !strings.Contains(s, "valid SQL identifier") {
			if e, ok := r.(error); !ok || !strings.Contains(e.Error(), "valid SQL identifier") {
				t.Errorf("panic = %v, want identifier error", r)
			}
		}
	}()
	View{Name: "v; DROP TABLE users;--", Select: "SELECT 1"}.render(DialectSQLite)
}

func TestViewRender_AcceptsSafeName(t *testing.T) {
	if up, down := (View{Name: "active_users", Select: "SELECT id FROM users WHERE active"}).render(DialectSQLite); !strings.Contains(up, "active_users") || !strings.Contains(down, "active_users") {
		t.Errorf("render up=%q down=%q", up, down)
	}
}

func TestPGReplaceViewRollsBackDespiteACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var statements []string
	var name string
	tx := beginViewReplaceTestTx(t, func(ctx context.Context, stmt string) error {
		statements = append(statements, stmt)
		if sp, ok := strings.CutPrefix(stmt, "SAVEPOINT "); ok {
			name = sp
		}
		if strings.HasPrefix(stmt, "CREATE OR REPLACE VIEW ") {
			cancel()
		}
		if (strings.HasPrefix(stmt, "ROLLBACK TO SAVEPOINT ") || strings.HasPrefix(stmt, "RELEASE SAVEPOINT ")) && ctx.Err() != nil {
			t.Errorf("%q ran under %v", stmt, ctx.Err())
		}
		return ctx.Err()
	})
	if err := pgReplaceView(ctx, tx, View{Name: "rv", Select: "SELECT id FROM t"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want context.Canceled", err)
	}
	want := []string{"SAVEPOINT " + name, "CREATE OR REPLACE VIEW rv AS SELECT id FROM t", "ROLLBACK TO SAVEPOINT " + name, "RELEASE SAVEPOINT " + name}
	if name == "" || !slices.Equal(statements, want) {
		t.Fatalf("statements = %q, want %q", statements, want)
	}
}

func TestPGReplaceViewDoesNotRecreateAfterSavepointError(t *testing.T) {
	for _, tc := range []struct {
		name, failPrefix string
		replaceFails     bool
	}{
		{"setup", "SAVEPOINT ", false},
		{"release", "RELEASE SAVEPOINT ", false},
		{"rollback", "ROLLBACK TO SAVEPOINT ", true},
		{"release after rollback", "RELEASE SAVEPOINT ", true},
	} {
		t.Run(tc.name, func(t *testing.T) { runPGReplaceSavepointErrCase(t, tc.failPrefix, tc.replaceFails) })
	}
}

func runPGReplaceSavepointErrCase(t *testing.T, failPrefix string, replaceFails bool) {
	t.Helper()
	replaceErr, savepointErr := errors.New("cannot change name of view column"), errors.New("savepoint operation failed")
	var savepoints int
	var injected bool
	tx := beginViewReplaceTestTx(t, func(_ context.Context, stmt string) error {
		if strings.HasPrefix(stmt, "SAVEPOINT ") {
			savepoints++
		}
		if !injected && strings.HasPrefix(stmt, failPrefix) {
			injected = true
			return savepointErr
		}
		if replaceFails && strings.HasPrefix(stmt, "CREATE OR REPLACE VIEW ") {
			return replaceErr
		}
		return nil
	})
	err := pgReplaceView(context.Background(), tx, View{Name: "rv", Select: "SELECT id FROM t"}, nil)
	if savepoints != 1 || !errors.Is(err, savepointErr) || (replaceFails && !errors.Is(err, replaceErr)) {
		t.Fatalf("savepoints=%d err=%v", savepoints, err)
	}
}

func TestPGReplaceViewRecreatesAfterCleanRollback(t *testing.T) {
	var names, statements []string
	tx := beginViewReplaceTestTx(t, func(_ context.Context, stmt string) error {
		statements = append(statements, stmt)
		if name, ok := strings.CutPrefix(stmt, "SAVEPOINT "); ok {
			names = append(names, name)
		}
		if strings.HasPrefix(stmt, "CREATE OR REPLACE VIEW ") {
			return errors.New("cannot change name of view column")
		}
		return nil
	})
	if err := pgReplaceView(context.Background(), tx, View{Name: "rv", Select: "SELECT id FROM t"}, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"SAVEPOINT " + names[0], "CREATE OR REPLACE VIEW rv AS SELECT id FROM t",
		"ROLLBACK TO SAVEPOINT " + names[0], "RELEASE SAVEPOINT " + names[0],
		"SAVEPOINT " + names[1], "DROP VIEW IF EXISTS rv", "CREATE VIEW rv AS SELECT id FROM t", "RELEASE SAVEPOINT " + names[1],
	}
	if len(names) != 2 || names[0] == names[1] || !slices.Equal(statements, want) {
		t.Fatalf("names=%q statements=%q", names, statements)
	}
}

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
		{"an unbalanced column list", `CREATE TABLE tasks (id TEXT, user_id TEXT`, false, nil, nil, true},
		{"bracket-quoted column with deferral clauses", `CREATE TABLE tasks (id TEXT, [user_id] TEXT REFERENCES users(id) NOT DEFERRABLE INITIALLY IMMEDIATE MATCH SIMPLE DEFERRABLE ON UPDATE CASCADE, n INT DEFAULT 0)`, true, []string{"[user_id] TEXT", "n INT DEFAULT 0"}, []string{"REFERENCES", "DEFERRABLE", "INITIALLY", "MATCH", "CASCADE"}, false},
		{"bracket-quoted column in the key", `CREATE TABLE tasks (id TEXT, user_id TEXT, FOREIGN KEY ([user_id]) REFERENCES users(id))`, true, []string{"user_id TEXT"}, []string{"FOREIGN KEY"}, false},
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

func TestDestructiveDropsReadsOnlyLiveUpStatements(t *testing.T) {
	content := "DROP TABLE before_marker;\n-- +migrate Up\n" +
		"DROP TABLE IF EXISTS \"old one\", app.legacy;\n" +
		"ALTER TABLE \"app\".users DROP COLUMN IF EXISTS \"nick\";\n" +
		"-- DROP COLUMN tasks.owner by table rebuild\n" +
		"-- DROP TABLE commented;\n" +
		"/* DROP TABLE blocked; /* nested */ DROP TABLE still_blocked; */\n" +
		"INSERT INTO notes VALUES ('it''s; DROP TABLE quoted;', E'esc\\'; DROP TABLE escaped;');\n" +
		"CREATE FUNCTION f() RETURNS void AS $fn$ DROP TABLE in_body; $fn$ LANGUAGE sql;\n" +
		"SELECT 1 AS \"x; DROP TABLE ident;\" WHERE id = $1;\n" +
		"DROP TABLE last_one\n" +
		"-- +migrate Down\nDROP TABLE down_only;\n"
	want := []string{"DROP TABLE old one", "DROP TABLE app.legacy", "DROP COLUMN app.users.nick", "DROP COLUMN tasks.owner", "DROP TABLE last_one"}
	if got := DestructiveDrops(content); !slices.Equal(got, want) {
		t.Errorf("drops = %q\nwant    %q", got, want)
	}
	for name, quiet := range map[string]string{
		"no Up section":            "DROP TABLE loose;\n",
		"an unterminated string":   "-- +migrate Up\nSELECT 'open; DROP TABLE a;\n",
		"an unterminated body":     "-- +migrate Up\nDO $x$ DROP TABLE a;\n",
		"an unterminated comment":  "-- +migrate Up\n/* DROP TABLE a;\n",
		"only whitespace after Up": "-- +migrate Up\n  \n",
	} {
		if got := DestructiveDrops(quiet); got != nil {
			t.Errorf("%s: drops = %q, want none", name, got)
		}
	}
}

func TestDialectNamesAndProbes(t *testing.T) {
	for driver, want := range map[string]Dialect{" SQLite ": DialectSQLite, "sqlite3": DialectSQLite, "Postgres": DialectPostgres, "postgresql": DialectPostgres, "PGX": DialectPostgres, "mysql": "", "": ""} {
		if got, ok := ParseDialect(driver); got != want || ok != (want != "") {
			t.Errorf("ParseDialect(%q) = %q, %v; want %q", driver, got, ok, want)
		}
	}
	db := sweepMemDB(t)
	if d := DetectDialect(db); d != DialectSQLite {
		t.Errorf("DetectDialect on SQLite = %q", d)
	}
	ent := sweepEnt("probe_notes", entity.EntityConfig{Fields: []schema.Field{{Name: "title", Type: schema.String}}})
	mustOK(t, MigrateEntity(db, ent))
	if cols := sweepColumns(t, db, "probe_notes"); cols["title"] == "" || cols["id"] == "" {
		t.Errorf("MigrateEntity created columns %v", cols)
	}
	logs := captureMigrateSlog(t)
	mustOK(t, db.Close())
	if d := DetectDialect(db); d != DialectSQLite || !strings.Contains(logs.String(), "dialect probe failed") {
		t.Errorf("DetectDialect on a closed pool = %q, log %q", d, logs)
	}
	if err := MigrateEntity(db, ent); err == nil || !strings.HasPrefix(err.Error(), "migrate: ") {
		t.Errorf("MigrateEntity on a closed pool: %v", err)
	}
}

func TestGeneratedPivotsSkipOwnedTablesAndRefusalsReadPlainly(t *testing.T) {
	reg := pivotDriftPlan("post_id", "tag_id", schema.String).Registry
	want := []PivotTable{{Table: "post_tags", LocalKey: "post_id", SourceTable: "posts", SourceKey: "id", TargetFK: "tag_id", TargetTable: "tags", TargetKey: "id"}}
	if got := GeneratedPivotTables(reg); !slices.Equal(got, want) {
		t.Errorf("generated pivots = %+v, want %+v", got, want)
	}
	owned := maps.Clone(reg.(testReg))
	owned["post_tags"] = sweepEnt("post_tags", entity.EntityConfig{Fields: []schema.Field{{Name: "post_id", Type: schema.String}, {Name: "tag_id", Type: schema.String}}})
	if got := GeneratedPivotTables(owned); got != nil || GeneratedPivotTables(nil) != nil {
		t.Errorf("a pivot an entity owns was listed as generated: %+v", got)
	}

	refused := &DestructiveChangeError{Summaries: []string{"drop column a.b", "drop table c"}}
	stale := StaleOwnerFK{Entity: "tasks", Table: "tasks", Column: "user_id", References: "users(id)"}
	if refused.Error() != "refusing 2 destructive change(s) without explicit opt-in: drop column a.b; drop table c" ||
		stale.String() != `tasks.user_id → users(id) (entity "tasks", owner column)` {
		t.Errorf("texts: %q, %q", refused, stale)
	}
}

func TestRewrittenDDLIsValidSQLite(t *testing.T) {
	ddls := []string{
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT DEFAULT 'x', FOREIGN KEY (user_id) REFERENCES users(id))`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT REFERENCES users(id) ON UPDATE CASCADE ON DELETE NO ACTION, n INTEGER)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, kind TEXT CHECK (kind IN ('a,b','c')), user_id TEXT, CONSTRAINT fk FOREIGN KEY (user_id) REFERENCES users(id)) WITHOUT ROWID`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, [user_id] TEXT REFERENCES users(id) NOT DEFERRABLE INITIALLY IMMEDIATE MATCH SIMPLE DEFERRABLE ON UPDATE CASCADE, n INT DEFAULT 0)`,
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

func TestAutoMigrateScopeIndexes(t *testing.T) {
	db := openMigrateSQLite(t)
	reg := testReg{
		"tenant_only": entity.Define("tenant_only", entity.EntityConfig{
			Table: "tenant_only",
			Scope: &entity.ScopeConfig{MultiTenant: true},
		}),
		"owner_only": entity.Define("owner_only", entity.EntityConfig{
			Table: "owner_only",
			Scope: &entity.ScopeConfig{OwnerField: "user_id"},
		}),
		"both": entity.Define("both", entity.EntityConfig{
			Table: "both",
			Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "user_id"},
		}),
		"custom_tenant": entity.Define("custom_tenant", entity.EntityConfig{
			Table: "custom_tenant",
			Scope: &entity.ScopeConfig{MultiTenant: true, TenantField: "org_id"},
		}),
		"covered": entity.Define("covered", entity.EntityConfig{
			Table:   "covered",
			Scope:   &entity.ScopeConfig{MultiTenant: true, OwnerField: "user_id"},
			Indices: []entity.Index{{Name: "idx_covered_custom", Columns: []string{"tenant_id", "user_id", "created_at"}}},
		}),
	}
	if err := AutoMigrateContext(context.Background(), db, reg); err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ table, index string }{
		{"tenant_only", "idx_tenant_only_tenant_id"},
		{"owner_only", "idx_owner_only_user_id"},
		{"both", "idx_both_tenant_id_user_id"},
		{"custom_tenant", "idx_custom_tenant_org_id"},
		{"covered", "idx_covered_custom"},
	} {
		if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='`+want.table+`' AND name='`+want.index+`'`) != 1 {
			t.Errorf("missing expected index %s on %s", want.index, want.table)
		}
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='covered' AND name='idx_covered_tenant_id_user_id'`) != 0 {
		t.Error("redundant scope index created despite existing leading prefix index")
	}
}

func BenchmarkScopedTableQuery(b *testing.B) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	ent := entity.Define("notes", entity.EntityConfig{
		Table: "notes",
		Scope: &entity.ScopeConfig{MultiTenant: true, OwnerField: "user_id"},
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
		},
	})
	if err := AutoMigrate(db, testReg{"notes": ent}); err != nil {
		b.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO notes (id, tenant_id, user_id, title, created_at, updated_at) VALUES (?, ?, ?, ?, '2026-01-01 00:00:00', '2026-01-01 00:00:00')`)
	if err != nil {
		b.Fatal(err)
	}
	for i := range 10000 {
		if _, err := stmt.Exec("n"+strconv.Itoa(i), "t"+strconv.Itoa(i%50), "u"+strconv.Itoa(i%200), "note"); err != nil {
			b.Fatal(err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for range b.N {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM notes WHERE tenant_id = ? AND user_id = ?`, "t7", "u7").Scan(&n); err != nil {
			b.Fatal(err)
		}
	}
}
