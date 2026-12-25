package migrate_test

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
)

func assertSQLiteKey(t *testing.T, db *sql.DB, schemaName, table, want string) {
	t.Helper()
	if got := sqliteKeyCols(t, db, schemaName, table); len(got) != 1 || got[0] != want {
		t.Fatalf("key = %v, want [%s]", got, want)
	}
}

func assertLegacyAlterOff(t *testing.T, db *sql.DB) {
	t.Helper()
	if n := countRows(t, db, `PRAGMA legacy_alter_table`); n != 0 {
		t.Fatalf("legacy_alter_table = %d, want 0", n)
	}
}

func TestLiveSQLiteRebuildKeepsTriggers(t *testing.T) {
	for _, schemaName := range []string{"main", "aux"} {
		t.Run(schemaName, func(t *testing.T) { checkLiveRebuildTriggers(t, schemaName) })
	}
}

func checkLiveRebuildTriggers(t *testing.T, schemaName string) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectSQLite)
	if schemaName != "main" {
		fkExec(t, db, `ATTACH DATABASE ':memory:' AS `+schemaName)
	}
	table := schemaName + ".widgets"
	bootPlan(t, db, "1", widgetsIn(table, []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE `+schemaName+`.widget_log (id TEXT, op TEXT)`,
		`CREATE TRIGGER `+schemaName+`.widgets_ins AFTER INSERT ON widgets BEGIN INSERT INTO widget_log VALUES (NEW.id, 'ins'); END`,
		`CREATE TRIGGER `+schemaName+`.widgets_del AFTER DELETE ON Widgets BEGIN INSERT INTO widget_log VALUES (OLD.id, 'del'); END`,
		`CREATE TRIGGER `+schemaName+`.log_touch AFTER INSERT ON widget_log BEGIN SELECT 1; END`,
		`INSERT INTO `+table+` (id, title, code) VALUES ('a', 't', 'ca')`,
	)
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{widgetsIn(table, []string{"code"}, nil)})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	assertSQLiteKey(t, db, schemaName, "widgets", "code")
	for _, name := range []string{"widgets_ins", "widgets_del", "log_touch"} {
		if n := countRows(t, db, `SELECT COUNT(*) FROM `+schemaName+`.sqlite_master WHERE type = 'trigger' AND name = '`+name+`'`); n != 1 {
			t.Errorf("trigger %s: %d, want 1", name, n)
		}
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM `+schemaName+`.widget_log`); n != 1 {
		t.Fatalf("widget_log holds %d rows, want 1", n)
	}
	fkExec(t, db, `INSERT INTO `+table+` (id, title, code) VALUES ('b', 't', 'cb')`, `DELETE FROM `+table+` WHERE id = 'a'`)
	if n := countRows(t, db, `SELECT COUNT(*) FROM `+schemaName+`.widget_log WHERE (id, op) IN (VALUES ('b', 'ins'), ('a', 'del'))`); n != 2 {
		t.Fatalf("triggers fired %d/2 times", n)
	}
}

func TestLiveSQLiteRebuildKeepsRenamedTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE widget_log (v TEXT)`,
		`CREATE TRIGGER widgets_ins AFTER INSERT ON widgets BEGIN INSERT INTO widget_log VALUES (NEW.title); END`,
	)
	renamed := entity.Define("widgets", entity.EntityConfig{
		Table: "widgets", PrimaryKey: []string{"code"}, Renames: map[string]string{"title": "heading"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "heading", Type: schema.String}, {Name: "code", Type: schema.String}},
	}.WithTimestamps(false))
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{renamed})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	assertSQLiteKey(t, db, "main", "widgets", "code")
	fkExec(t, db, `INSERT INTO widgets (id, heading, code) VALUES ('b', 'hb', 'cb')`)
	if n := countRows(t, db, `SELECT COUNT(*) FROM widget_log WHERE v = 'hb'`); n != 1 {
		t.Fatalf("logged %d rows, want 1", n)
	}
}

func drainWidgetLog(t *testing.T, db *sql.DB) string {
	t.Helper()
	rows, err := db.Query(`SELECT v FROM widget_log ORDER BY n`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, `DELETE FROM widget_log`)
	return strings.Join(got, ",")
}

func TestLiveSQLiteRebuildKeepsTriggerOrder(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE widget_log (n INTEGER PRIMARY KEY, v TEXT)`,
		`CREATE TRIGGER b_first AFTER INSERT ON widgets BEGIN INSERT INTO widget_log (v) VALUES ('b_first'); END`,
		`CREATE TRIGGER a_second AFTER INSERT ON widgets BEGIN INSERT INTO widget_log (v) VALUES ('a_second'); END`,
		`INSERT INTO widgets (id, title, code) VALUES ('a', 't', 'ca')`,
	)
	before := drainWidgetLog(t, db)
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{widgetsIn("widgets", []string{"code"}, nil)})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	fkExec(t, db, `INSERT INTO widgets (id, title, code) VALUES ('b', 't', 'cb')`)
	if after := drainWidgetLog(t, db); after != before {
		t.Fatalf("triggers fired %s after, %s before", after, before)
	}
}

func TestBootKeyRebuildWithView(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	db.SetMaxOpenConns(1)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db, `CREATE VIEW widget_titles AS SELECT id, title FROM widgets`)
	bootPlan(t, db, "2", widgetsIn("widgets", []string{"code"}, nil))
	fkExec(t, db, `INSERT INTO widgets (id, title, code) VALUES ('a', 't', 'ca')`)
	assertSQLiteKey(t, db, "main", "widgets", "code")
	if n := countRows(t, db, `SELECT COUNT(*) FROM widget_titles WHERE id = 'a'`); n != 1 {
		t.Fatalf("view rows = %d, want 1", n)
	}
	assertLegacyAlterOff(t, db)
}

func TestBootKeyRebuildKeepsTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	bootPlan(t, db, "1", widgetsIn("widgets", []string{"id"}, nil))
	fkExec(t, db,
		`CREATE TABLE widget_log (v TEXT)`,
		`CREATE TRIGGER widgets_ins AFTER INSERT ON widgets BEGIN INSERT INTO widget_log VALUES (NEW.id); END`,
	)
	bootPlan(t, db, "2", widgetsIn("widgets", []string{"code"}, nil))
	assertSQLiteKey(t, db, "main", "widgets", "code")
	fkExec(t, db, `INSERT INTO widgets (id, title, code) VALUES ('b', 't', 'cb')`)
	if n := countRows(t, db, `SELECT COUNT(*) FROM widget_log WHERE v = 'b'`); n != 1 {
		t.Fatalf("logged %d rows, want 1", n)
	}
}

// ---- SQLite column drop, rebuild & bare ref tests ----

func dcParent(extra ...schema.Field) *entity.Entity {
	return entity.Define("dcp", entity.EntityConfig{
		Table: "dcp", PrimaryKey: []string{"id"},
		Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}}, extra...),
	}.WithTimestamps(false))
}

func dcChild(extra []schema.Field, rels []entity.Relation, idx ...entity.Index) *entity.Entity {
	return entity.Define("dcc", entity.EntityConfig{
		Table: "dcc", PrimaryKey: []string{"id"}, Relations: rels, Indices: idx,
		Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "title", Type: schema.String}}, extra...),
	}.WithTimestamps(false))
}

type dcShape struct {
	name  string
	col   string
	steps []*entity.Entity
}

var dcShapes = []dcShape{
	{"plain", "views", []*entity.Entity{dcChild([]schema.Field{{Name: "views", Type: schema.Int}}, nil)}},
	{"unique", "slug", []*entity.Entity{dcChild([]schema.Field{{Name: "slug", Type: schema.String, Unique: true}}, nil)}},
	{"addedunique", "slug", []*entity.Entity{dcChild(nil, nil), dcChild([]schema.Field{{Name: "slug", Type: schema.String, Unique: true}}, nil)}},
	{"relation", "p_id", []*entity.Entity{dcChild([]schema.Field{{Name: "p_id", Type: schema.String}}, []entity.Relation{entity.BelongsTo("dcp", "dcp", "p_id")})}},
	{"indexed", "views", []*entity.Entity{dcChild([]schema.Field{{Name: "views", Type: schema.Int}}, nil, entity.Index{Columns: []string{"views"}})}},
	{"uniqueindex", "views", []*entity.Entity{dcChild([]schema.Field{{Name: "views", Type: schema.Int}}, nil, entity.Index{Columns: []string{"views"}, Unique: true})}},
}

func dcAssertDropped(t *testing.T, db *sql.DB, col string) {
	t.Helper()
	live, err := migrate.ReadLiveColumnsSQLite(context.Background(), db, "dcc")
	if err != nil {
		t.Fatal(err)
	}
	if _, still := live[col]; still {
		t.Fatalf("column %s survived: %v", col, live)
	}
	var title string
	if err := db.QueryRow("SELECT title FROM dcc WHERE id = 'c1'").Scan(&title); err != nil || title != "kept" {
		t.Fatalf("row lost: title=%q err=%v", title, err)
	}
}

func TestGeneratedSQLiteColumnDropApplies(t *testing.T) {
	for _, shape := range dcShapes {
		t.Run(shape.name, func(t *testing.T) { checkGeneratedSQLiteDrop(t, shape) })
	}
}

func checkGeneratedSQLiteDrop(t *testing.T, shape dcShape) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectSQLite)
	var plans []migrate.Plan
	for _, child := range shape.steps {
		plans = append(plans, migrate.Plan{Registry: fkReg{dcParent(), child}})
	}
	genChain(t, db, migrate.DialectSQLite, plans...)
	fkExec(t, db, "INSERT INTO dcp (id) VALUES ('p1')", "INSERT INTO dcc (id, title) VALUES ('c1', 'kept')")
	var prev migrate.SchemaSnapshot
	for _, p := range plans {
		var err error
		if _, _, prev, err = migrate.GeneratePlan(p, prev, migrate.DialectSQLite); err != nil {
			t.Fatal(err)
		}
	}
	up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{dcParent(), dcChild(nil, nil)}}, prev, migrate.DialectSQLite)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(up); err != nil {
		t.Fatalf("drop failed: %v\n%s", err, up)
	}
	dcAssertDropped(t, db, shape.col)
	if !strings.Contains(up, "DROP COLUMN dcc."+shape.col) && !strings.Contains(up, "ALTER TABLE dcc DROP COLUMN "+shape.col) {
		t.Fatalf("Up omits dropped column %s:\n%s", shape.col, up)
	}
}

func TestLiveSQLiteColumnDropApplies(t *testing.T) {
	for _, shape := range dcShapes {
		t.Run(shape.name, func(t *testing.T) { checkLiveSQLiteDrop(t, shape) })
	}
}

func checkLiveSQLiteDrop(t *testing.T, shape dcShape) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectSQLite)
	for _, child := range shape.steps {
		if err := migrate.AutoMigrate(db, fkReg{dcParent(), child}); err != nil {
			t.Fatal(err)
		}
	}
	fkExec(t, db, "INSERT INTO dcp (id) VALUES ('p1')", "INSERT INTO dcc (id, title) VALUES ('c1', 'kept')")
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{dcParent(), dcChild(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	named := false
	for _, c := range changes {
		named = named || strings.Contains(c.Summary, "drop column "+shape.col)
		if !c.Destructive {
			t.Fatalf("%q not destructive", c.Summary)
		}
	}
	if !named {
		t.Fatalf("no change names dropped column %s: %+v", shape.col, changes)
	}
	fkApply(t, db, changes)
	dcAssertDropped(t, db, shape.col)
	if again, err := migrate.DiffSchema(context.Background(), db, fkReg{dcParent(), dcChild(nil, nil)}); err != nil || len(again) != 0 {
		t.Fatalf("drop did not converge: %+v, %v", again, err)
	}
}

func TestLiveSQLiteUnindexedForeignKeyColumnDropApplies(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	if err := migrate.AutoMigrate(db, fkReg{dcParent()}); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db,
		"CREATE TABLE dcc (id TEXT PRIMARY KEY NOT NULL, title TEXT, p_id TEXT, FOREIGN KEY (p_id) REFERENCES dcp(id))",
		"INSERT INTO dcp (id) VALUES ('p1')", "INSERT INTO dcc (id, title, p_id) VALUES ('c1', 'kept', 'p1')")
	changes, err := migrate.DiffSchema(context.Background(), db, fkReg{dcParent(), dcChild(nil, nil)})
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	dcAssertDropped(t, db, "p_id")
}

func TestGeneratedSQLiteHeldColumnDropOnReferencedTableRefused(t *testing.T) {
	child := dcChild([]schema.Field{{Name: "p_id", Type: schema.String}}, []entity.Relation{entity.BelongsTo("dcp", "dcp", "p_id")})
	_, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{dcParent(schema.Field{Name: "code", Type: schema.String, Unique: true}), child}}, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = migrate.GeneratePlan(migrate.Plan{Registry: fkReg{dcParent(), child}}, snap, migrate.DialectSQLite)
	if err == nil || !strings.Contains(err.Error(), "dcc") || !strings.Contains(err.Error(), "foreign_keys=OFF") {
		t.Fatalf("want refusal naming dcc and foreign_keys=OFF, got %v", err)
	}
}

func TestSQLiteRebuildKeepsTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	trig := migrate.Routine{
		Name: "qty_touch",
		Up:   "CREATE TRIGGER IF NOT EXISTS qty_touch AFTER INSERT ON qty BEGIN SELECT 1; END",
		Down: "DROP TRIGGER IF EXISTS qty_touch",
	}
	genChain(t, db, migrate.DialectSQLite,
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Routines: []migrate.Routine{trig}},
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Routines: []migrate.Routine{trig}},
	)
	if n := countRows(t, db, `SELECT count(*) FROM sqlite_master WHERE type = 'trigger' AND name = 'qty_touch'`); n != 1 {
		t.Fatal("trigger qty_touch gone after rebuild")
	}
}

func TestSQLiteRebuildUnderView(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	v := []migrate.View{{Name: "qty_v", Select: "SELECT id, n FROM qty"}}
	genChain(t, db, migrate.DialectSQLite,
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Views: v},
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Views: v},
	)
	fkExec(t, db, `INSERT INTO qty (id, n) VALUES ('r', 7)`)
	if n := countRows(t, db, `SELECT n FROM qty_v WHERE id = 'r'`); n != 7 {
		t.Fatalf("view read n = %d, want 7", n)
	}
	assertLegacyAlterOff(t, db)
}

func TestSQLiteRebuildUnderCrossTrigger(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	other := ixEntity(nil)
	trig := migrate.Routine{
		Name: "ixt_clears_qty",
		Up:   "CREATE TRIGGER IF NOT EXISTS ixt_clears_qty AFTER INSERT ON ixt BEGIN DELETE FROM qty WHERE id = NEW.id; END",
		Down: "DROP TRIGGER IF EXISTS ixt_clears_qty",
	}
	genChain(t, db, migrate.DialectSQLite,
		migrate.Plan{Registry: fkReg{other, qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Routines: []migrate.Routine{trig}},
		migrate.Plan{Registry: fkReg{other, qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Routines: []migrate.Routine{trig}},
	)
	fkExec(t, db, `INSERT INTO qty (id, n) VALUES ('r', 1)`, `INSERT INTO ixt (id) VALUES ('r')`)
	if n := countRows(t, db, `SELECT count(*) FROM qty`); n != 0 {
		t.Fatal("trigger ixt_clears_qty did not fire")
	}
	assertLegacyAlterOff(t, db)
}

func TestRebuildDefersNewRequiredFields(t *testing.T) {
	for _, change := range []string{"retype", "unique", "default", "key"} {
		t.Run(change, func(t *testing.T) { checkRebuildDefersRequired(t, change) })
	}
}

func checkRebuildDefersRequired(t *testing.T, change string) {
	t.Helper()
	dialect := migrate.DialectSQLite
	db := testdb.Open(t, dialect)
	field := schema.Field{Name: "n", Type: schema.Int, Required: true, Unique: change == "unique"}
	old := qtyEntity(field)
	if err := migrate.AutoMigrate(db, fkReg{old}); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, "INSERT INTO qty (id, n) VALUES ('kept', 31)")
	next := mutatedRequiredQty(field, change)
	_, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{old}}, migrate.SchemaSnapshot{}, dialect)
	if err != nil {
		t.Fatal(err)
	}
	up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{next}}, snap, dialect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), up); err != nil {
		t.Fatalf("combined required add and %s rebuild: %v", change, err)
	}
	if countRows(t, db, "SELECT count(*) FROM qty WHERE id = 'kept' AND required_code IS NULL AND required_count IS NULL AND fallback = 17") != 1 {
		t.Fatal("kept row missing or corrupted")
	}
	for _, f := range next.Config.Fields {
		if !f.Required {
			t.Fatalf("generation mutated Required on %s", f.Name)
		}
	}
	for _, col := range []struct {
		name    string
		notNull int
	}{{"n", 1}, {"required_code", 0}, {"required_count", 0}, {"fallback", 1}} {
		var got int
		if err := db.QueryRow(`SELECT "notnull" FROM pragma_table_info('qty') WHERE name = ?`, col.name).Scan(&got); err != nil || got != col.notNull {
			t.Errorf("%s NOT NULL = %d, want %d: %v", col.name, got, col.notNull, err)
		}
	}
}

func mutatedRequiredQty(field schema.Field, change string) *entity.Entity {
	field.Unique = false
	if change == "retype" {
		field.Type = schema.String
	}
	if change == "default" {
		field.Default = 29
	}
	next := qtyEntity(field)
	if change == "key" {
		next.Config.PrimaryKey = []string{"id", "n"}
	}
	next.Config.Fields = append(next.Config.Fields,
		schema.Field{Name: "required_code", Type: schema.String, Required: true},
		schema.Field{Name: "required_count", Type: schema.Int, Required: true},
		schema.Field{Name: "fallback", Type: schema.Int, Required: true, Default: 17})
	return next
}

func TestGeneratedRebuildOfReferencedTableRefused(t *testing.T) {
	testdb.ForEachDialect(t, checkGeneratedRebuildOfReferencedTableRefused)
}

func checkGeneratedRebuildOfReferencedTableRefused(t *testing.T, db *sql.DB, d migrate.Dialect) {
	if d != migrate.DialectSQLite {
		t.Skip("Postgres retypes in place; nothing is dropped")
	}
	parent := func(tp schema.FieldType) *entity.Entity {
		return entity.Define("rp", entity.EntityConfig{
			Table: "rp", PrimaryKey: []string{"id"},
			Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "n", Type: tp}},
		}.WithTimestamps(false))
	}
	child := entity.Define("rc", entity.EntityConfig{
		Table: "rc", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "p_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("rp", "rp", "p_id")},
	}.WithTimestamps(false))
	up1, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{parent(schema.Int), child}}, migrate.SchemaSnapshot{}, d)
	if err != nil {
		t.Fatal(err)
	}
	m := coremig.New(db, coremig.WithDialect(d))
	if err := m.Register(coremig.Migration{Version: 1, Name: "create", Up: up1}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(context.Background()); err != nil {
		t.Fatal(err)
	}
	fkExec(t, db, "INSERT INTO rp (id, n) VALUES ('p1', 5)", "INSERT INTO rc (id, p_id) VALUES ('c1', 'p1')")
	up2, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{parent(schema.String), child}}, snap, d)
	if err != nil {
		if !strings.Contains(err.Error(), "rc") || !strings.Contains(err.Error(), "foreign_keys=OFF") {
			t.Fatalf("refusal missing rc/foreign_keys=OFF: %v", err)
		}
		return
	}
	if err := m.Register(coremig.Migration{Version: 2, Name: "retype", Up: up2}); err != nil {
		t.Fatal(err)
	}
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("generated rebuild failed while child holds row: %v", err)
	}
}

func TestSQLiteQualifiedDropOrder(t *testing.T) {
	d := migrate.DialectSQLite
	db := testdb.Open(t, d)
	child := entity.Define("zc", entity.EntityConfig{
		Table: "main.zc", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "ap_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("ap", "parents", "ap_id")},
	}.WithTimestamps(false))
	up1, down1, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{fkParents("main.ap"), child}}, migrate.SchemaSnapshot{}, d)
	if err != nil {
		t.Fatal(err)
	}
	up2, down2, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{}}, snap, d)
	if err != nil {
		t.Fatal(err)
	}
	migs := []coremig.Migration{{Version: 1, Name: "m1", Up: up1, Down: down1}, {Version: 2, Name: "m2", Up: up2, Down: down2}}
	apply := func(n int) error {
		m := coremig.New(db, coremig.WithDialect(d))
		for _, mg := range migs[:n] {
			if err := m.Register(mg); err != nil {
				t.Fatal(err)
			}
		}
		return m.Up(context.Background())
	}
	if err := apply(1); err != nil {
		t.Fatalf("create: %v\n%s", err, up1)
	}
	fkExec(t, db, `INSERT INTO ap (id) VALUES ('p')`, `INSERT INTO zc (id, ap_id) VALUES ('c', 'p')`)
	if err := apply(2); err != nil {
		t.Fatalf("drop: %v\n%s", err, up2)
	}
}

// ---- Routine down & moved trigger tests ----

func postsLogged(d migrate.Dialect, renames map[string]string, cols ...string) migrate.Plan {
	fields := make([]schema.Field, len(cols))
	for i, c := range cols {
		fields[i] = schema.Field{Name: c, Type: schema.String}
	}
	posts := keyedOn("posts", "id", fields...)
	posts.Renames = renames
	reg := fkReg{entity.Define("posts", posts), entity.Define("log", keyedOn("log", "v"))}
	value, of := strings.Join(cols, " || "), strings.Join(cols, ", ")
	if d == migrate.DialectSQLite {
		return migrate.Plan{Registry: reg, Routines: []migrate.Routine{{
			Name: "post_trg",
			Up:   fmt.Sprintf("DROP TRIGGER IF EXISTS post_trg; CREATE TRIGGER post_trg AFTER UPDATE OF %s ON posts BEGIN INSERT INTO log (v) SELECT %s FROM posts; END", of, value),
			Down: "DROP TRIGGER IF EXISTS post_trg",
		}}}
	}
	return migrate.Plan{Registry: reg, Routines: []migrate.Routine{
		{Name: "a_names", Up: fmt.Sprintf("CREATE OR REPLACE FUNCTION post_names() RETURNS text LANGUAGE sql AS $$ SELECT %s FROM posts $$", value), Down: "DROP FUNCTION IF EXISTS post_names()"},
		{Name: "b_log", Up: fmt.Sprintf("CREATE OR REPLACE FUNCTION log_post() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO log (v) SELECT post_names(); RETURN NULL; END $$; DROP TRIGGER IF EXISTS post_trg ON posts; CREATE TRIGGER post_trg AFTER UPDATE OF %s ON posts FOR EACH ROW EXECUTE FUNCTION log_post()", of), Down: "DROP TRIGGER IF EXISTS post_trg ON posts; DROP FUNCTION IF EXISTS log_post()"},
	}}
}

func wantLogged(t *testing.T, db *sql.DB, value string, cols []string) {
	t.Helper()
	fkExec(t, db, "DELETE FROM posts", "INSERT INTO posts (id) VALUES ('p')",
		fmt.Sprintf("UPDATE posts SET %s = '%s'", strings.Join(cols, " = '"+value+"', "), value))
	want := strings.Repeat(value, len(cols))
	if n := countRows(t, db, "SELECT count(*) FROM log WHERE v = '"+want+"'"); n != 1 {
		t.Fatalf("log rows holding %q = %d, want 1", want, n)
	}
}

func TestChangedRoutineFollowsItsColumns(t *testing.T) {
	cases := map[string]struct {
		renames       map[string]string
		before, after []string
	}{
		"renamed":           {map[string]string{"name": "label"}, []string{"name"}, []string{"label"}},
		"renamed and added": {map[string]string{"name": "label"}, []string{"name"}, []string{"label", "slug"}},
		"replaced":          {nil, []string{"name", "old"}, []string{"name", "slug"}},
		"added":             {nil, []string{"name"}, []string{"name", "slug"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				migs := genChain(t, db, d, postsLogged(d, nil, c.before...), postsLogged(d, c.renames, c.after...))
				wantLogged(t, db, "up", c.after)
				genDown(t, db, d, migs)
				wantLogged(t, db, "down", c.before)
			})
		})
	}
}

func movedTriggerPlan(d migrate.Dialect, on string, tables ...string) migrate.Plan {
	reg := fkReg{entity.Define("log", keyedOn("log", "v"))}
	for _, name := range tables {
		reg = append(reg, entity.Define(name, keyedOn(name, "id")))
	}
	r := migrate.Routine{
		Name: "trg",
		Up:   "DROP TRIGGER IF EXISTS trg; CREATE TRIGGER trg AFTER INSERT ON " + on + " BEGIN INSERT INTO log (v) VALUES ('" + on + "'); END",
		Down: "DROP TRIGGER IF EXISTS trg",
	}
	if d == migrate.DialectPostgres {
		r.Up = "CREATE OR REPLACE FUNCTION put_log() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO log (v) VALUES (TG_TABLE_NAME); RETURN NULL; END $$; CREATE TRIGGER trg AFTER INSERT ON " + on + " FOR EACH ROW EXECUTE FUNCTION put_log()"
		r.Down = "DROP TRIGGER IF EXISTS trg ON " + on + "; DROP FUNCTION IF EXISTS put_log()"
	}
	return migrate.Plan{Registry: reg, Routines: []migrate.Routine{r}}
}

func TestMovedTriggerOutlivesItsOldTable(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		logged := func(table string) {
			t.Helper()
			fkExec(t, db, "DELETE FROM log", "INSERT INTO "+table+" (id) VALUES ('1')")
			var got string
			if err := db.QueryRow("SELECT v FROM log").Scan(&got); err != nil || got != table {
				t.Errorf("trigger on %s logged %q, %v", table, got, err)
			}
		}
		migs := genChain(t, db, d, movedTriggerPlan(d, "posts", "posts", "notes"), movedTriggerPlan(d, "notes", "notes"))
		logged("notes")
		genDown(t, db, d, migs)
		logged("posts")
	})
}

// ---- View names, kinds, columns, removal & retype parity tests ----

func viewPlan(views ...migrate.View) migrate.Plan {
	return migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Views: views}
}

func readsView(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	if _, err := db.Exec("SELECT * FROM " + name); err != nil {
		t.Fatalf("view %s: %v", name, err)
	}
}

func relkind(t *testing.T, db *sql.DB, name string) string {
	t.Helper()
	var k string
	if err := db.QueryRow(`SELECT relkind::text FROM pg_class WHERE relname = $1 AND relnamespace = current_schema()::regnamespace`, name).Scan(&k); err != nil {
		t.Fatalf("relkind %s: %v", name, err)
	}
	return k
}

func inOrder(t *testing.T, d migrate.Dialect, p migrate.Plan, prev migrate.SchemaSnapshot, first, then string) migrate.SchemaSnapshot {
	t.Helper()
	up, _, next, err := migrate.GeneratePlan(p, prev, d)
	if err != nil {
		t.Fatal(err)
	}
	if i, j := strings.Index(up, first), strings.Index(up, then); i < 0 || j < i {
		t.Errorf("want %q before %q in:\n%s", first, then, up)
	}
	return next
}

func TestViewDependsOnTheDefaultSchema(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		prefix := map[migrate.Dialect]string{migrate.DialectPostgres: "public.", migrate.DialectSQLite: "main."}[d]
		plan := func(dep, name string) migrate.Plan {
			return migrate.Plan{Views: []migrate.View{
				{Name: "a_reader", Select: "SELECT n FROM m_src", DependsOn: []string{dep}},
				{Name: "z_reader", Select: "SELECT n FROM m_src", DependsOn: []string{dep}},
				{Name: name, Select: "SELECT 1 AS n", Materialized: true},
			}}
		}
		for range 2 {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, plan(prefix+"m_src", "m_src")); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "a_reader")
		}
		for _, p := range []migrate.Plan{plan(prefix+"m_src", "m_src"), plan("m_src", prefix+"m_src")} {
			next := inOrder(t, d, p, migrate.SchemaSnapshot{}, "1 AS n", "VIEW a_reader AS")
			inOrder(t, d, migrate.Plan{}, next, "EXISTS z_reader", "m_src")
		}
	})
}

func TestTwoViewsWithOneNameAreRefused(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		p := migrate.Plan{Views: []migrate.View{{Name: "open_orders", Select: "SELECT 1 AS n"}, {Name: "Open_Orders", Select: "SELECT 2 AS n"}}}
		_, _, _, generated := migrate.GeneratePlan(p, migrate.SchemaSnapshot{}, d)
		for path, err := range map[string]error{"boot": migrate.AutoMigratePlanContext(context.Background(), db, p), "generate": generated} {
			if err == nil || !strings.Contains(err.Error(), `view "Open_Orders"`) {
				t.Errorf("%s = %v, want refusal naming view", path, err)
			}
		}
	})
}

func repeatedView() migrate.Plan {
	const read = "SELECT x.n FROM y_src x, z_src"
	return migrate.Plan{Views: []migrate.View{
		{Name: "open_orders", Select: read, DependsOn: []string{"y_src"}},
		{Name: "Open_Orders", Select: read, DependsOn: []string{"z_src"}},
		{Name: "y_src", Select: "SELECT 1 AS n"},
		{Name: "z_src", Select: "SELECT 2 AS n"},
	}}
}

func TestOneViewDeclaredTwiceIsKept(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		for range 2 {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, repeatedView()); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "open_orders")
		}
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, repeatedView(), repeatedView())
		readsView(t, db, "open_orders")
		if len(migs) != 1 || strings.Contains(migs[0].Up, "Open_Orders") {
			t.Errorf("want one migration creating open_orders, got:\n%+v", migs)
		}
		up, _, _, err := migrate.GeneratePlan(repeatedView(), migrate.SnapshotFromPlan(repeatedView(), d), d)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(up); err != nil {
			t.Fatalf("%v in:\n%s", err, up)
		}
		readsView(t, db, "open_orders")
	})
}

func TestPGChangedMatViewWithDependent(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	dep := migrate.View{Name: "qv", Select: "SELECT id FROM qmv", DependsOn: []string{"qmv"}}
	migs := genChain(t, db, migrate.DialectPostgres,
		viewPlan(migrate.View{Name: "qmv", Select: "SELECT id, n FROM qty", DependsOn: []string{"qty"}, Materialized: true}, dep),
		viewPlan(migrate.View{Name: "qmv", Select: "SELECT id, n, n + 1 AS m FROM qty", DependsOn: []string{"qty"}, Materialized: true}, dep),
	)
	readsView(t, db, "qv")
	genDown(t, db, migrate.DialectPostgres, migs)
	readsView(t, db, "qv")
}

func checkPGViewKindTransition(t *testing.T, from, to migrate.View, wantUp, wantDown string) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectPostgres)
	migs := genChain(t, db, migrate.DialectPostgres, viewPlan(from), viewPlan(to))
	if k := relkind(t, db, from.Name); k != wantUp {
		t.Fatalf("after transition relkind = %s, want %s", k, wantUp)
	}
	genDown(t, db, migrate.DialectPostgres, migs)
	if k := relkind(t, db, from.Name); k != wantDown {
		t.Fatalf("after rollback relkind = %s, want %s", k, wantDown)
	}
}

func TestPGViewKindChangeGenerated(t *testing.T) {
	plain := migrate.View{Name: "qk", Select: "SELECT id FROM qty", DependsOn: []string{"qty"}}
	mat := plain
	mat.Materialized = true
	checkPGViewKindTransition(t, plain, mat, "m", "v")
	checkPGViewKindTransition(t, mat, plain, "v", "m")
}

func TestPGViewKindChangeAtBoot(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	plain := migrate.View{Name: "qb", Select: "SELECT id FROM qty", DependsOn: []string{"qty"}}
	mat := plain
	mat.Materialized = true
	dep := migrate.View{Name: "qbd", Select: "SELECT id FROM qb", DependsOn: []string{"qb"}}
	matDep := dep
	matDep.Materialized = true
	for i, p := range []migrate.Plan{viewPlan(plain, dep), viewPlan(mat, dep), viewPlan(plain, dep), viewPlan(mat, matDep)} {
		if err := migrate.AutoMigratePlanContext(context.Background(), db, p); err != nil {
			t.Fatalf("boot %d: %v", i+1, err)
		}
		want := "v"
		if i%2 == 1 {
			want = "m"
		}
		if k := relkind(t, db, "qb"); k != want {
			t.Fatalf("boot %d relkind = %s, want %s", i+1, k, want)
		}
		readsView(t, db, "qbd")
	}
}

func TestBootReplacesViewWhoseColumnsChanged(t *testing.T) {
	plan := func(sel string) migrate.Plan {
		return migrate.Plan{Views: []migrate.View{{Name: "rv1", Select: sel}, {Name: "rv2", Select: "SELECT id FROM rv1", DependsOn: []string{"rv1"}}}}
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		fkExec(t, db, "CREATE TABLE rvt (id TEXT PRIMARY KEY, a TEXT, b TEXT)", "INSERT INTO rvt VALUES ('1', 'x', 'yy')")
		for _, sel := range []string{
			"SELECT id, a, b FROM rvt",
			"SELECT id, b FROM rvt",
			"SELECT id, b AS bee FROM rvt",
			"SELECT id, length(b) AS bee FROM rvt",
			"SELECT id, length(b) AS bee, a FROM rvt",
			"SELECT id, length(b) AS bee, a FROM rvt  ",
		} {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, plan(sel)); err != nil {
				t.Fatalf("boot %q: %v", sel, err)
			}
		}
		if bee := countRows(t, db, "SELECT bee FROM rv1"); bee != 2 {
			t.Fatalf("rv1.bee = %d, want 2", bee)
		}
		if n := countRows(t, db, "SELECT count(*) FROM rv2"); n != 1 {
			t.Fatalf("rv2 rows = %d, want 1", n)
		}
	})
}

func TestBootKeepsViewReadOutsideThePlan(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if d != migrate.DialectPostgres {
			t.Skip("SQLite drops and creates every boot")
		}
		fkExec(t, db, "CREATE TABLE rvt (id TEXT PRIMARY KEY, a TEXT, b TEXT)")
		if err := migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Views: []migrate.View{{Name: "rv1", Select: "SELECT id, a FROM rvt"}}}); err != nil {
			t.Fatal(err)
		}
		fkExec(t, db, "CREATE VIEW hand AS SELECT a FROM rv1")
		if err := migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Views: []migrate.View{{Name: "rv1", Select: "SELECT id, b FROM rvt"}}}); err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Fatalf("boot = %v, want Postgres refusal", err)
		}
		if n := countRows(t, db, "SELECT count(*) FROM hand"); n != 0 {
			t.Fatalf("hand rows = %d", n)
		}
	})
}

func removalViewPlans() (migrate.Plan, migrate.Plan) {
	old := migrate.Plan{Views: []migrate.View{
		{Name: "source_view", Select: "SELECT 17 AS n"},
		{Name: "consumer_view", Select: "SELECT n FROM source_view", DependsOn: []string{"source_view"}},
		{Name: "outer_view", Select: "SELECT n FROM consumer_view", DependsOn: []string{"consumer_view"}},
	}}
	next := migrate.Plan{Views: []migrate.View{
		{Name: "consumer_view", Select: "SELECT 23 AS n"},
		{Name: "outer_view", Select: "SELECT n FROM consumer_view", DependsOn: []string{"consumer_view"}},
	}}
	return old, next
}

func TestViewRemovalDropsDependentsFirst(t *testing.T) {
	old, next := removalViewPlans()
	for _, dialect := range []migrate.Dialect{migrate.DialectPostgres, migrate.DialectSQLite} {
		_, _, snapshot, err := migrate.GeneratePlan(old, migrate.SchemaSnapshot{}, dialect)
		if err != nil {
			t.Fatal(err)
		}
		up, down, _, err := migrate.GeneratePlan(next, snapshot, dialect)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range []string{"consumer_view", "outer_view"} {
			if dd, ds := strings.Index(up, "DROP VIEW IF EXISTS "+dep), strings.Index(up, "DROP VIEW IF EXISTS source_view"); dd < 0 || ds < 0 || dd > ds {
				t.Errorf("%s drops source before %s:\n%s", dialect, dep, up)
			}
			if rd, rs := strings.Index(down, "VIEW "+dep+" AS"), strings.Index(down, "VIEW source_view AS"); rd < 0 || rs < 0 || rd < rs {
				t.Errorf("%s restores %s before source:\n%s", dialect, dep, down)
			}
		}
	}
}

func TestPGViewRemovalRollback(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	old, next := removalViewPlans()
	genDown(t, db, migrate.DialectPostgres, genChain(t, db, migrate.DialectPostgres, old, next))
	readsView(t, db, "outer_view")
}

func TestChangedViewDropsBeforeColumn(t *testing.T) {
	plan := func(view string, fields ...schema.Field) migrate.Plan {
		ent := entity.Define("qty", entity.EntityConfig{
			Table: "qty", PrimaryKey: []string{"id"},
			Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}}, fields...),
		}.WithTimestamps(false))
		return migrate.Plan{Registry: fkReg{ent}, Views: []migrate.View{
			{Name: "qv", Select: view, DependsOn: []string{"qty"}},
			{Name: "qvv", Select: "SELECT id FROM qv", DependsOn: []string{"qv"}},
		}}
	}
	n, m, k := schema.Field{Name: "n", Type: schema.Int}, schema.Field{Name: "m", Type: schema.Int}, schema.Field{Name: "k", Type: schema.Int}
	for _, d := range []migrate.Dialect{migrate.DialectPostgres, migrate.DialectSQLite} {
		t.Run(string(d), func(t *testing.T) {
			db := testdb.Open(t, d)
			migs := genChain(t, db, d, plan("SELECT id, n, m FROM qty", n, m), plan("SELECT id, n, k FROM qty", n, k))
			readsView(t, db, "qv")
			readsView(t, db, "qvv")
			genDown(t, db, d, migs)
			readsView(t, db, "qv")
			readsView(t, db, "qvv")
		})
	}
}

func spelledViews(n string, materialized bool) migrate.Plan {
	return migrate.Plan{Views: []migrate.View{
		{Name: "active_orders", Select: "SELECT count(*) AS c FROM orders_enriched", DependsOn: []string{"Orders_Enriched"}},
		{Name: "orders_enriched", Select: "SELECT 1 AS " + n, Materialized: materialized},
	}}
}

func TestViewDependsOnIgnoresCase(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genDown(t, db, d, genChain(t, db, d, spelledViews("a", false)))
		for _, p := range []migrate.Plan{spelledViews("a", true), spelledViews("a", true), spelledViews("b", false)} {
			if err := migrate.AutoMigratePlanContext(context.Background(), db, p); err != nil {
				t.Fatalf("boot: %v", err)
			}
			readsView(t, db, "active_orders")
		}
	})
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genDown(t, db, d, genChain(t, db, d, spelledViews("a", false), spelledViews("b", false)))
		readsView(t, db, "active_orders")
	})
}

func TestRetypeKeepsDependentViewsParity(t *testing.T) {
	views := []migrate.View{
		{Name: "qty_v", Select: "SELECT id, n FROM qty", DependsOn: []string{"qty"}},
		{Name: "qty_vv", Select: "SELECT id, n FROM qty_v", DependsOn: []string{"qty_v"}},
	}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		genChain(t, db, d,
			migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}, Views: views},
			migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int})}, Views: views},
		)
		fkExec(t, db, `INSERT INTO qty (id, n) VALUES ('r', 7)`)
		for _, v := range []string{"qty_v", "qty_vv"} {
			if n := countRows(t, db, `SELECT n FROM `+v+` WHERE id = 'r'`); n != 7 {
				t.Fatalf("%s n = %d, want 7", v, n)
			}
		}
	})
}
