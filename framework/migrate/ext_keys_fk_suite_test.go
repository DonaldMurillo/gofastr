package migrate_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/query"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

type fkReg []*entity.Entity

func (r fkReg) All() map[string]*entity.Entity {
	out := make(map[string]*entity.Entity, len(r))
	for _, e := range r {
		out[e.GetName()] = e
	}
	return out
}

func (r fkReg) AllSorted() []*entity.Entity {
	out := slices.Clone([]*entity.Entity(r))
	slices.SortFunc(out, func(a, b *entity.Entity) int { return strings.Compare(a.GetName(), b.GetName()) })
	return out
}

func (r fkReg) Get(name string) (*entity.Entity, error) {
	for _, e := range r {
		if e.GetName() == name {
			return e, nil
		}
	}
	return nil, errors.New("not found")
}

func fkExec(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, q := range stmts {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func fkApply(t *testing.T, db *sql.DB, changes []migrate.SchemaChange) {
	t.Helper()
	if _, err := migrate.ApplySchemaDiffWithOptions(context.Background(), db, changes, migrate.ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatalf("apply: %v", err)
	}
}

func fkRunUp(t *testing.T, db *sql.DB, d migrate.Dialect, up string) {
	t.Helper()
	m := coremig.New(db, coremig.WithDialect(d))
	mustOK(t, m.Register(coremig.Migration{Version: 1, Name: "m", Up: up}))
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("runner Up:\n%s\n: %v", up, err)
	}
}

func mustDiff(t *testing.T, db *sql.DB, reg fkReg) []migrate.SchemaChange {
	t.Helper()
	changes, err := migrate.DiffSchema(t.Context(), db, reg)
	mustOK(t, err)
	return changes
}

func noDifference(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	if left := mustDiff(t, db, reg); len(left) != 0 {
		t.Errorf("drift left: %+v", left)
	}
}

func pgConstraints(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	return sqltest.Column(t, db, `SELECT conname FROM pg_constraint WHERE contype = 'f' AND conrelid = $1::regclass ORDER BY conname`, table)
}

func rkParent(key ...string) *entity.Entity {
	return entity.Define("rkp", entity.EntityConfig{
		Table: "rkp", PrimaryKey: key,
		Fields: []schema.Field{{Name: "a", Type: schema.String, Required: true}, {Name: "b", Type: schema.String, Required: true}, {Name: "code", Type: schema.String, Unique: true}},
	}.WithTimestamps(false))
}

func qtyEntity(f schema.Field) *entity.Entity {
	return entity.Define("qty", entity.EntityConfig{
		Table: "qty", PrimaryKey: []string{"id"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, f},
	}.WithTimestamps(false))
}

// ---- Foreign key & primary key change tests ----

func TestKeyChangeReaddsAfterChildRename(t *testing.T) {
	child := func(renamed bool) *entity.Entity {
		cfg := entity.EntityConfig{
			Table: "rkc", Fields: []schema.Field{{Name: "x", Type: schema.String}, {Name: "y", Type: schema.String}},
			Relations: []entity.Relation{entity.BelongsTo("rkp", "rkp", "x", "y")},
		}.WithTimestamps(false)
		if renamed {
			cfg.Fields[0].Name = "u"
			cfg.Renames = map[string]string{"x": "u"}
			cfg.Relations = []entity.Relation{entity.BelongsTo("rkp", "rkp", "y", "u")}
		}
		return entity.Define("rkc", cfg)
	}
	oldReg, newReg := fkReg{rkParent("a", "b"), child(false)}, fkReg{rkParent("b", "a"), child(true)}
	seed := func(t *testing.T, db *sql.DB) {
		t.Helper()
		mustAuto(t, db, oldReg)
		fkExec(t, db, "INSERT INTO rkp (a, b) VALUES ('1', '2')", "INSERT INTO rkc (id, x, y) VALUES ('c1', '1', '2')")
	}
	check := func(t *testing.T, db *sql.DB) {
		t.Helper()
		if _, err := db.Exec("INSERT INTO rkc (id, u, y) VALUES ('c2', '9', '9')"); err == nil {
			t.Fatal("orphan accepted")
		}
		noDifference(t, db, newReg)
	}
	t.Run("generate", func(t *testing.T) {
		d := migrate.DialectPostgres
		db := testdb.Open(t, d)
		seed(t, db)
		up, _, _ := mustGenPlan(t, migrate.Plan{Registry: newReg}, migrate.SnapshotFromRegistry(oldReg, d), d)
		fkRunUp(t, db, d, up)
		check(t, db)
	})
	t.Run("boot", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		bare := child(false)
		bare.Config.Relations = nil
		mustAuto(t, db, fkReg{rkParent("a", "b"), bare})
		added := child(true)
		added.Config.Renames = nil
		mustAuto(t, db, fkReg{rkParent("b", "a"), added})
		if _, err := db.Exec("INSERT INTO rkc (id, u, y) VALUES ('c2', '9', '9')"); err == nil {
			t.Fatal("orphan accepted")
		}
	})
	t.Run("diff", func(t *testing.T) {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
			seed(t, db)
			applyDiff(t, db, newReg)
			check(t, db)
		})
	})
}

func TestKeyChangeKeepsKeyOntoUniqueColumn(t *testing.T) {
	child := func(fk1, fk2 string) *entity.Entity {
		return entity.Define("rkc", entity.EntityConfig{
			Table:     "rkc",
			Fields:    []schema.Field{{Name: "x", Type: schema.String}, {Name: "y", Type: schema.String}, {Name: "pcode", Type: schema.String}},
			Relations: []entity.Relation{entity.BelongsTo("rkp", "rkp", fk1, fk2)},
		}.WithTimestamps(false))
	}
	oldReg, newReg := fkReg{rkParent("a", "b"), child("x", "y")}, fkReg{rkParent("b", "a"), child("y", "x")}
	seed := func(t *testing.T, db *sql.DB) {
		t.Helper()
		mustAuto(t, db, oldReg)
		fkExec(t, db, "ALTER TABLE rkc ADD CONSTRAINT rkc_pcode_fk FOREIGN KEY (pcode) REFERENCES rkp(code)")
	}
	kept := func(t *testing.T, db *sql.DB) {
		t.Helper()
		if !slices.Contains(pgConstraints(t, db, "rkc"), "rkc_pcode_fk") {
			t.Fatal("rkc_pcode_fk lost")
		}
	}
	d := migrate.DialectPostgres
	t.Run("boot", func(t *testing.T) { db := testdb.Open(t, d); seed(t, db); mustAuto(t, db, newReg); kept(t, db) })
	t.Run("generate", func(t *testing.T) {
		db := testdb.Open(t, d)
		seed(t, db)
		up, _, _ := mustGenPlan(t, migrate.Plan{Registry: newReg}, migrate.SnapshotFromRegistry(oldReg, d), d)
		fkRunUp(t, db, d, up)
		kept(t, db)
	})
	t.Run("diff", func(t *testing.T) {
		db := testdb.Open(t, d)
		seed(t, db)
		changes := mustDiff(t, db, newReg)
		if !slices.ContainsFunc(changes, func(c migrate.SchemaChange) bool {
			return strings.Contains(c.Summary, "drop foreign key (pcode)") && c.Destructive
		}) {
			t.Fatalf("missing destructive drop: %+v", changes)
		}
	})
}

func TestParentKeyRenameKeepsChildKey(t *testing.T) {
	parent := func(renamed bool) *entity.Entity {
		cfg := entity.EntityConfig{Table: "rnp", Fields: []schema.Field{{Name: "n", Type: schema.String}}}.WithTimestamps(false)
		if renamed {
			cfg.Fields = append(cfg.Fields, schema.Field{Name: "code", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true})
			cfg.PrimaryKey, cfg.Renames = []string{"code"}, map[string]string{"id": "code"}
		}
		return entity.Define("rnp", cfg)
	}
	child := entity.Define("rnc", entity.EntityConfig{
		Table: "rnc", Fields: []schema.Field{{Name: "p_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("rnp", "rnp", "p_id")},
	}.WithTimestamps(false))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		mustAuto(t, db, fkReg{parent(false), child})
		reg := fkReg{parent(true), child}
		changes := mustDiff(t, db, reg)
		for _, c := range changes {
			if strings.Contains(c.Summary, "foreign key") {
				t.Errorf("unexpected fk change: %s", c.Summary)
			}
		}
		_, err := migrate.ApplySchemaDiff(context.Background(), db, changes)
		mustOK(t, err)
		if _, err := db.Exec("INSERT INTO rnc (id, p_id) VALUES ('c1', 'nowhere')"); err == nil {
			t.Fatal("orphan accepted")
		}
		noDifference(t, db, reg)
	})
}

func TestKeyChangeDetachesPivotKey(t *testing.T) {
	tag := entity.Define("pvt", entity.EntityConfig{Table: "pvt", Fields: []schema.Field{{Name: "n", Type: schema.String}}}.WithTimestamps(false))
	post := func(byCode bool) *entity.Entity {
		cfg := entity.EntityConfig{
			Table:     "pvp",
			Fields:    []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true}, {Name: "code", Type: schema.UUID}},
			Relations: []entity.Relation{entity.ManyToMany("tags", "pvt", "pvp_tags", "post_id", "tag_id")},
		}.WithTimestamps(false)
		if byCode {
			cfg.PrimaryKey = []string{"code"}
		}
		return entity.Define("pvp", cfg)
	}
	oldReg, newReg := fkReg{tag, post(false)}, fkReg{tag, post(true)}
	const code = "00000000-0000-0000-0000-000000000001"
	check := func(t *testing.T, db *sql.DB) {
		t.Helper()
		fkExec(t, db,
			"INSERT INTO pvt (id, n) VALUES ('00000000-0000-0000-0000-0000000000aa', 't')",
			"INSERT INTO pvp (id, code) VALUES ('00000000-0000-0000-0000-0000000000bb', '"+code+"')",
			"INSERT INTO pvp_tags (post_id, tag_id) VALUES ('"+code+"', '00000000-0000-0000-0000-0000000000aa')",
		)
		if _, err := db.Exec("INSERT INTO pvp_tags (post_id, tag_id) VALUES ('00000000-0000-0000-0000-0000000000bb', '00000000-0000-0000-0000-0000000000aa')"); err == nil {
			t.Fatal("orphan pivot accepted")
		}
	}
	d := migrate.DialectPostgres
	t.Run("boot", func(t *testing.T) {
		db := testdb.Open(t, d)
		mustAuto(t, db, oldReg)
		mustAuto(t, db, newReg)
		check(t, db)
	})
	t.Run("diff", func(t *testing.T) {
		db := testdb.Open(t, d)
		mustAuto(t, db, oldReg)
		applyDiff(t, db, newReg)
		check(t, db)
	})
	t.Run("generate", func(t *testing.T) {
		db := testdb.Open(t, d)
		mustAuto(t, db, oldReg)
		up, _, _ := mustGenPlan(t, migrate.Plan{Registry: newReg}, migrate.SnapshotFromRegistry(oldReg, d), d)
		fkRunUp(t, db, d, up)
		check(t, db)
	})
}

func TestCascadeGuardSkipsLiterals(t *testing.T) {
	parent := func(typ schema.FieldType) *entity.Entity {
		return entity.Define("lgp", entity.EntityConfig{Table: "lgp", Fields: []schema.Field{{Name: "n", Type: typ}}}.WithTimestamps(false))
	}
	child := entity.Define("lgc", entity.EntityConfig{
		Table: "lgc", Fields: []schema.Field{{Name: "note", Type: schema.String, Default: "REFERENCES lgp(id) ON DELETE CASCADE"}},
	}.WithTimestamps(false))
	d := migrate.DialectSQLite
	prev := migrate.SnapshotFromRegistry(fkReg{parent(schema.Int), child}, d)
	if !strings.Contains(prev.TableDDL["lgc"], "ON DELETE CASCADE") {
		t.Fatalf("missing literal in DDL: %s", prev.TableDDL["lgc"])
	}
	mustGenPlan(t, migrate.Plan{Registry: fkReg{parent(schema.Text), child}}, prev, d)
}

func TestKeyChangeRefusesUndeclaredKey(t *testing.T) {
	child := func(fk1, fk2 string) *entity.Entity {
		return entity.Define("rkc", entity.EntityConfig{
			Table:     "rkc",
			Fields:    []schema.Field{{Name: "x", Type: schema.String}, {Name: "y", Type: schema.String}, {Name: "z", Type: schema.String}, {Name: "w", Type: schema.String}},
			Relations: []entity.Relation{entity.BelongsTo("rkp", "rkp", fk1, fk2)},
		}.WithTimestamps(false))
	}
	oldReg, newReg := fkReg{rkParent("a", "b"), child("x", "y")}, fkReg{rkParent("b", "a"), child("y", "x")}
	seed := func(t *testing.T, db *sql.DB) {
		t.Helper()
		mustAuto(t, db, oldReg)
		fkExec(t, db, "ALTER TABLE rkc ADD CONSTRAINT rkc_hand_fk FOREIGN KEY (z, w) REFERENCES rkp(a, b)")
	}
	kept := func(t *testing.T, db *sql.DB, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "rkc_hand_fk") || !slices.Contains(pgConstraints(t, db, "rkc"), "rkc_hand_fk") {
			t.Fatalf("err=%v constraints=%v", err, pgConstraints(t, db, "rkc"))
		}
	}
	d := migrate.DialectPostgres
	t.Run("boot", func(t *testing.T) { db := testdb.Open(t, d); seed(t, db); kept(t, db, migrate.AutoMigrate(db, newReg)) })
	t.Run("generate", func(t *testing.T) {
		db := testdb.Open(t, d)
		seed(t, db)
		up, _, _ := mustGenPlan(t, migrate.Plan{Registry: newReg}, migrate.SnapshotFromRegistry(oldReg, d), d)
		m := coremig.New(db, coremig.WithDialect(d))
		mustOK(t, m.Register(coremig.Migration{Version: 1, Name: "m", Up: up}))
		kept(t, db, m.Up(context.Background()))
	})
	t.Run("diff", func(t *testing.T) {
		db := testdb.Open(t, d)
		seed(t, db)
		changes := mustDiff(t, db, newReg)
		if !slices.ContainsFunc(changes, func(c migrate.SchemaChange) bool {
			return c.Destructive && strings.Contains(c.Summary, "drop foreign key (z, w)")
		}) {
			t.Fatalf("missing destructive drop: %+v", changes)
		}
		fkApply(t, db, changes)
		if slices.Contains(pgConstraints(t, db, "rkc"), "rkc_hand_fk") {
			t.Fatal("rkc_hand_fk remained")
		}
		noDifference(t, db, newReg)
	})
}

func skParent(byCode, pivot bool) *entity.Entity {
	cfg := entity.EntityConfig{
		Table:  "skp",
		Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true}, {Name: "code", Type: schema.UUID}},
	}.WithTimestamps(false)
	if byCode {
		cfg.PrimaryKey = []string{"code"}
	}
	if pivot {
		cfg.Relations = []entity.Relation{entity.ManyToMany("tags", "skt", "sk_tags", "post_id", "tag_id")}
	}
	return entity.Define("skp", cfg)
}

type strandedCase struct {
	name, referrer, writeAfter string
	old, new                   fkReg
}

func runStrandedCase(t *testing.T, tc strandedCase, tag *entity.Entity) {
	d := migrate.DialectSQLite
	refused := func(t *testing.T, db *sql.DB, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), tc.referrer) {
			t.Fatalf("err = %v, want %s", err, tc.referrer)
		}
		fkExec(t, db, "INSERT INTO skt (id, n) VALUES ('t1', 't')", "INSERT INTO skp (id, code) VALUES ('i1', 'k1')", tc.writeAfter)
	}
	t.Run(tc.name+"/boot", func(t *testing.T) {
		db := testdb.Open(t, d)
		mustAuto(t, db, append(tc.old, tag))
		refused(t, db, migrate.AutoMigrate(db, append(tc.new, tag)))
	})
	t.Run(tc.name+"/generate", func(t *testing.T) {
		db := testdb.Open(t, d)
		mustAuto(t, db, append(tc.old, tag))
		_, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: append(tc.new, tag)}, migrate.SnapshotFromRegistry(append(tc.old, tag), d), d)
		refused(t, db, err)
	})
	t.Run(tc.name+"/diff", func(t *testing.T) {
		if tc.name == "pivot" {
			t.Skip("DiffSchema does not rebuild SQLite pivot")
		}
		db := testdb.Open(t, d)
		mustAuto(t, db, append(tc.old, tag))
		applyDiff(t, db, append(tc.new, tag))
		fkExec(t, db, "INSERT INTO skt (id, n) VALUES ('t1', 't')", "INSERT INTO skp (id, code) VALUES ('i1', 'i1')", tc.writeAfter)
	})
}

func TestSQLiteKeyChangeRefusesStrandedKeys(t *testing.T) {
	tag := entity.Define("skt", entity.EntityConfig{Table: "skt", Fields: []schema.Field{{Name: "n", Type: schema.String}}}.WithTimestamps(false))
	child := entity.Define("skc", entity.EntityConfig{
		Table: "skc", Fields: []schema.Field{{Name: "p_id", Type: schema.UUID}},
		Relations: []entity.Relation{entity.BelongsTo("skp", "skp", "p_id")},
	}.WithTimestamps(false))
	for _, tc := range []strandedCase{
		{"child", "skc", "INSERT INTO skc (id, p_id) VALUES ('c1', 'i1')", fkReg{skParent(false, false), child}, fkReg{skParent(true, false), child}},
		{"pivot", "sk_tags", "INSERT INTO sk_tags (post_id, tag_id) VALUES ('i1', 't1')", fkReg{skParent(false, true)}, fkReg{skParent(true, true)}},
	} {
		runStrandedCase(t, tc, tag)
	}
}

func TestSQLiteKeyChangeKeepsUniqueReference(t *testing.T) {
	parent := func(key string) *entity.Entity {
		return entity.Define("skq", entity.EntityConfig{
			Table: "skq", PrimaryKey: []string{key},
			Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "code", Type: schema.String}, {Name: "slug", Type: schema.String, Unique: true}},
		}.WithTimestamps(false))
	}
	db := testdb.Open(t, migrate.DialectSQLite)
	mustAuto(t, db, fkReg{parent("id")})
	fkExec(t, db, "CREATE TABLE skh (s TEXT REFERENCES skq(slug))")
	mustAuto(t, db, fkReg{parent("code")})
	fkExec(t, db, "INSERT INTO skq (id, code, slug) VALUES ('i1', 'k1', 's1')", "INSERT INTO skh (s) VALUES ('s1')")
}

func TestSQLiteBareReferenceFollowsKey(t *testing.T) {
	parent := func(key ...string) *entity.Entity {
		return entity.Define("skw", entity.EntityConfig{
			Table: "skw", PrimaryKey: key,
			Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "code", Type: schema.String}},
		}.WithTimestamps(false))
	}
	db := testdb.Open(t, migrate.DialectSQLite)
	mustAuto(t, db, fkReg{parent("id")})
	fkExec(t, db, "CREATE TABLE skb (p TEXT REFERENCES skw)")
	if err := migrate.AutoMigrate(db, fkReg{parent("id", "code")}); err == nil || !strings.Contains(err.Error(), "skb") {
		t.Fatalf("widened key err = %v", err)
	}
	mustAuto(t, db, fkReg{parent("code")})
	fkExec(t, db, "INSERT INTO skw (id, code) VALUES ('i1', 'k1')", "INSERT INTO skb (p) VALUES ('k1')")
}

// ---- FK cycle & boot key enforcement tests ----

func pointsAt(name string, targets ...string) *entity.Entity {
	cfg := entity.EntityConfig{
		Fields:  []schema.Field{{Name: "note", Type: schema.String, Default: "it's a, b"}},
		Indices: []entity.Index{{Columns: []string{"note"}}},
	}
	for _, to := range targets {
		col := to + "_id"
		if to == "order" || to == "user" {
			col = to
		}
		cfg.Fields = append(cfg.Fields, schema.Field{Name: col, Type: schema.String})
		cfg.Relations = append(cfg.Relations, entity.BelongsTo(to, to, col).OnDeleteAction(entity.OnDeleteSetNull))
	}
	return entity.Define(name, cfg)
}

var cycles = map[string]fkReg{
	"two":      {pointsAt("ca", "cb"), pointsAt("cb", "ca")},
	"itself":   {pointsAt("ca", "ca")},
	"three":    {pointsAt("ca", "cb"), pointsAt("cb", "cc"), pointsAt("cc", "ca", "cc")},
	"crossed":  {pointsAt("ca", "cb", "cc"), pointsAt("cb", "ca", "cc"), pointsAt("cc", "ca", "cb")},
	"beside":   {pointsAt("ca", "cb", "cd"), pointsAt("cb", "ca"), pointsAt("cc", "ca"), pointsAt("cd")},
	"keywords": {pointsAt("order", "user"), pointsAt("user", "order")},
	"long": {
		pointsAt("a_table_with_a_name_that_leaves_no_room_for_a_column", "b_table_with_a_name_that_leaves_no_room_for_a_column", "b_table_with_a_name_that_leaves_no_room_for_a_colony"),
		pointsAt("b_table_with_a_name_that_leaves_no_room_for_a_column", "a_table_with_a_name_that_leaves_no_room_for_a_column"),
		pointsAt("b_table_with_a_name_that_leaves_no_room_for_a_colony", "a_table_with_a_name_that_leaves_no_room_for_a_column"),
	},
	"one-way": {pointsAt("ca", "cb"), pointsAt("cb")},
}

func forEachCycle(t *testing.T, fn func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg)) {
	for name, reg := range cycles {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) { fn(t, db, d, reg) })
		})
	}
}

func foreignKeys(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) []string {
	t.Helper()
	q := `SELECT sql || ' ' FROM sqlite_master WHERE type = 'table' AND name = $1`
	if d == migrate.DialectPostgres {
		q = `SELECT conrelid::regclass || '.' || conname || ' ' || pg_get_constraintdef(oid) || oid FROM pg_constraint WHERE contype = 'f' AND conrelid = to_regclass(quote_ident($1)) ORDER BY conname`
	}
	var out []string
	for _, e := range reg {
		out = append(out, sqltest.Column(t, db, q, e.GetTable())...)
	}
	return out
}

func checkForeignKeys(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
	t.Helper()
	for _, e := range reg {
		fkExec(t, db, fmt.Sprintf(`INSERT INTO "%s" (id) VALUES ('1')`, e.GetTable()))
	}
	for _, e := range reg {
		for _, rel := range e.Config.Relations {
			set := fmt.Sprintf(`UPDATE "%s" SET "%s" = `, e.GetTable(), rel.ForeignKey[0])
			fkExec(t, db, set+"'1'")
			if _, err := db.Exec(set + "'nobody'"); err == nil && d == migrate.DialectPostgres {
				t.Errorf("%s.%s accepted orphan", e.GetTable(), rel.ForeignKey[0])
			}
		}
	}
	noDifference(t, db, reg)
}

func rekeyed(key string, e *entity.Entity) *entity.Entity {
	e.Config.Fields = append(e.Config.Fields, schema.Field{Name: "code", Type: schema.String, Required: true})
	e.Config.PrimaryKey = []string{key}
	return e
}

const (
	longA      = "a_table_with_a_name_that_leaves_no_room_for_a_column"
	longB      = "b_table_with_a_name_that_leaves_no_room_for_a_column"
	renameKeys = `DO $$ DECLARE c record; BEGIN
	FOR c IN SELECT conrelid::regclass AS t, conname, oid FROM pg_constraint WHERE contype = 'f' AND connamespace = current_schema()::regnamespace LOOP
		EXECUTE format('ALTER TABLE %s RENAME CONSTRAINT %I TO by_hand_%s', c.t, c.conname, c.oid);
	END LOOP;
END $$`
)

func oneKeyOntoCode(t *testing.T, db *sql.DB, d migrate.Dialect, table *entity.Entity) {
	t.Helper()
	if held := foreignKeys(t, db, d, fkReg{table}); len(held) != 1 || !strings.Contains(held[0], "(code)") {
		t.Errorf("%s holds %v", table.GetTable(), held)
	}
}

func TestAutoMigrateCreatesTablesThatPointAtEachOther(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		mustAuto(t, db, reg)
		before := foreignKeys(t, db, d, reg)
		mustAuto(t, db, reg)
		if after := foreignKeys(t, db, d, reg); !slices.Equal(before, after) {
			t.Errorf("second boot changed fks: %v -> %v", before, after)
		}
		checkForeignKeys(t, db, d, reg)
	})
}

func TestAutoMigrateClosesACircleOntoAChangedKey(t *testing.T) {
	for _, pair := range [][2]string{{"ca", "cb"}, {longA, longB}} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			mustAuto(t, db, fkReg{rekeyed("id", pointsAt(pair[0]))})
			reg := fkReg{rekeyed("code", pointsAt(pair[0], pair[1])), pointsAt(pair[1], pair[0])}
			mustAuto(t, db, reg)
			oneKeyOntoCode(t, db, d, reg[1])
		})
	}
}

func TestAKeyChangeAddsNoSecondKeyToACircle(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	taken := entity.Define("cb_ca", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}},
		Relations: []entity.Relation{entity.BelongsTo("p", "cp", "id")},
		Indices:   []entity.Index{{Name: "own", Columns: []string{"id"}}},
	})
	mustAuto(t, db, fkReg{rekeyed("id", pointsAt("ca")), pointsAt("cp"), taken})
	reg := fkReg{rekeyed("code", pointsAt("ca", "cb")), pointsAt("cb", "ca"), pointsAt("cp"), taken}
	mustAuto(t, db, reg)
	if held := foreignKeys(t, db, migrate.DialectPostgres, reg[1:2]); len(held) != 1 {
		t.Errorf("cb holds %q, want 1", held)
	}
}

func TestAKeyChangeKeepsTheKeyOfALongTable(t *testing.T) {
	child := pointsAt("cb", "ca")
	child.Config.Table, child.Config.Indices = "cb_"+strings.Repeat("c", 70), nil
	reg := fkReg{rekeyed("code", pointsAt("ca")), child}
	for name, change := range map[string]func(*testing.T, *sql.DB){
		"boot": func(t *testing.T, db *sql.DB) { mustAuto(t, db, reg) },
		"diff": func(t *testing.T, db *sql.DB) { applyDiff(t, db, reg) },
	} {
		t.Run(name, func(t *testing.T) {
			db := testdb.Open(t, migrate.DialectPostgres)
			mustAuto(t, db, fkReg{rekeyed("id", pointsAt("ca")), child})
			change(t, db)
			noDifference(t, db, reg)
		})
	}
}

func closeOntoCode(t *testing.T, db *sql.DB, d migrate.Dialect, before, reg fkReg) {
	t.Helper()
	mustAuto(t, db, before)
	if d == migrate.DialectPostgres {
		fkExec(t, db, renameKeys)
	}
	applyDiff(t, db, reg)
	oneKeyOntoCode(t, db, d, reg[1])
	noDifference(t, db, reg)
}

func TestDiffClosesACircleOntoAChangedKey(t *testing.T) {
	for _, pair := range [][2]string{{"ca", "cb"}, {"cb", "ca"}, {longA, longB}, {longB, longA}} {
		a, b := pair[0], pair[1]
		for name, before := range map[string]fkReg{
			"the relation is new": {rekeyed("id", pointsAt(a)), pointsAt(b)},
			"the relation is old": {rekeyed("id", pointsAt(a)), pointsAt(b, a)},
			"there was no key":    {pointsAt(b)},
		} {
			t.Run(a+" "+name, func(t *testing.T) {
				testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
					if len(before) == 1 {
						fkExec(t, db, "CREATE TABLE "+a+" (id TEXT, note TEXT, code TEXT)")
					}
					closeOntoCode(t, db, d, before, fkReg{rekeyed("code", pointsAt(a, b)), pointsAt(b, a)})
				})
			})
		}
	}
}

func checkDiffCircleNewName(t *testing.T, pair [2]string, key string) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectPostgres)
	parent := pointsAt(pair[0])
	parent.Config.Fields = append(parent.Config.Fields, schema.Field{Name: key, Type: schema.String, Required: true})
	parent.Config.PrimaryKey = []string{key}
	mustAuto(t, db, fkReg{parent, pointsAt(pair[1], pair[0])})
	moved := rekeyed("code", pointsAt(pair[0], pair[1]))
	moved.Config.Fields = append(moved.Config.Fields, schema.Field{Name: strings.Replace(key, "was", "now", 1), Type: schema.String, Required: true})
	moved.Config.Renames = map[string]string{"was": "now"}
	reg := fkReg{moved, pointsAt(pair[1], pair[0])}
	changes := mustDiff(t, db, reg)
	if slices.ContainsFunc(changes, func(c migrate.SchemaChange) bool { return strings.Contains(c.Summary, "drop foreign key") }) {
		t.Errorf("drops declared fk: %+v", changes)
	}
	fkApply(t, db, changes)
	oneKeyOntoCode(t, db, migrate.DialectPostgres, reg[1])
}

func TestDiffOfACircleOntoAKeyWithANewName(t *testing.T) {
	long := strings.Repeat("k", 70)
	for _, pair := range [][2]string{{"ca", "cb"}, {"cb", "ca"}} {
		for _, key := range []string{"was", long} {
			checkDiffCircleNewName(t, pair, key)
		}
	}
}

func TestChangedKeyOfACircleHasNoWayBack(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	mustAuto(t, db, cycles["two"])
	reg := fkReg{pointsAt("ca", "cb"), pointsAt("cb", "ca")}
	reg[0].Config.Relations[0].OnDelete = entity.OnDeleteCascade
	if changes := mustDiff(t, db, reg); len(changes) != 1 || changes[0].Down != "" {
		t.Errorf("changes = %+v", changes)
	}
}

func TestCircleKeepsTheKeyOfARenamedColumn(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		mustAuto(t, db, cycles["two"])
		ca := pointsAt("ca", "cb")
		ca.Config.Fields = append(ca.Config.Fields, schema.Field{Name: "was_cb_id", Type: schema.String})
		ca.Config.Relations = append(ca.Config.Relations, entity.BelongsTo("was", "cb", "was_cb_id").OnDeleteAction(entity.OnDeleteSetNull))
		fkExec(t, db, "ALTER TABLE ca RENAME COLUMN cb_id TO was_cb_id")
		reg := fkReg{ca, pointsAt("cb", "ca")}
		applyDiff(t, db, reg)
		checkForeignKeys(t, db, d, reg)
	})
}

func sharedName(person *entity.Entity) fkReg {
	x := entity.Define("x", entity.EntityConfig{
		Fields:    []schema.Field{{Name: "team", Type: schema.String}, {Name: "lead", Type: schema.String}, {Name: "team_lead", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("o", "org", "team", "lead"), entity.BelongsTo("p", "person", "team_lead")},
		Indices:   []entity.Index{{Name: "x_by_org", Columns: []string{"team", "lead"}}},
	})
	org := pointsAt("org", "x")
	org.Config.Fields = append(org.Config.Fields, schema.Field{Name: "region", Type: schema.String, Required: true}, schema.Field{Name: "num", Type: schema.String, Required: true})
	org.Config.PrimaryKey = []string{"region", "num"}
	return fkReg{x, org, person}
}

func runSharedNameCase(t *testing.T, name, how string, reg fkReg, makeFn func(*testing.T, *sql.DB, migrate.Dialect, fkReg)) {
	t.Run(name+" "+how, func(t *testing.T) {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			makeFn(t, db, d, reg)
			if held := foreignKeys(t, db, d, reg[:1]); d == migrate.DialectPostgres && len(held) != 2 {
				t.Errorf("x holds %v", held)
			}
			noDifference(t, db, reg)
		})
	})
}

func TestCircleKeysThatShareAName(t *testing.T) {
	boot := func(t *testing.T, db *sql.DB, _ migrate.Dialect, reg fkReg) { mustAuto(t, db, reg) }
	diff := func(t *testing.T, db *sql.DB, _ migrate.Dialect, reg fkReg) { applyDiff(t, db, reg) }
	for how, makeFn := range map[string]func(*testing.T, *sql.DB, migrate.Dialect, fkReg){
		"boot": boot, "diff": diff,
		"boot that changes a key": func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
			if d == migrate.DialectPostgres {
				fkExec(t, db, "CREATE TABLE org (id TEXT PRIMARY KEY, note TEXT, region TEXT NOT NULL, num TEXT NOT NULL, x_id TEXT)")
			}
			boot(t, db, d, reg)
			diff(t, db, d, reg)
		},
		"generated": func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
			genDown(t, db, d, genChain(t, db, d, migrate.Plan{Registry: reg}, migrate.Plan{Registry: fkReg{}}))
		},
	} {
		for name, reg := range map[string]fkReg{"both wait": sharedName(pointsAt("person", "x")), "one waits": sharedName(pointsAt("person"))} {
			runSharedNameCase(t, name, how, reg, makeFn)
		}
	}
}

func TestGeneratedMigrationOverTablesFromBoot(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		mustAuto(t, db, reg)
		before := foreignKeys(t, db, d, reg)
		genChain(t, db, d, migrate.Plan{Registry: reg})
		if after := foreignKeys(t, db, d, reg); len(after) != len(before) {
			t.Errorf("fks %v -> %v", before, after)
		}
		checkForeignKeys(t, db, d, reg)
	})
}

func TestCircleThroughAnUnmanagedTable(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		fkExec(t, db, "CREATE TABLE cb (id TEXT PRIMARY KEY, ca_id TEXT)")
		theirs := pointsAt("cb", "ca")
		theirs.Config.Unmanaged = true
		reg := fkReg{pointsAt("ca", "cb"), theirs}
		if up, _, _ := mustGenPlan(t, migrate.Plan{Registry: reg}, migrate.SchemaSnapshot{}, d); strings.Contains(up, "ALTER TABLE cb") {
			t.Errorf("generated for unmanaged:\n%s", up)
		}
		applyDiff(t, db, reg)
		noDifference(t, db, reg)
	})
}

func TestSnapshotKeepsACircleThroughANewRequiredColumn(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		more := pointsAt("ca", "cb")
		more.Config.Fields = append(more.Config.Fields, schema.Field{Name: "rank", Type: schema.Int, Required: true})
		genChain(t, db, d, migrate.Plan{Registry: cycles["two"]}, migrate.Plan{Registry: fkReg{more, pointsAt("cb", "ca")}}, migrate.Plan{Registry: fkReg{}})
	})
}

func TestOtherForeignKeysStayInTheirTable(t *testing.T) {
	waiting := map[string][2]int{"two": {2, 2}, "three": {3, 3}, "crossed": {6, 6}, "beside": {2, 3}, "keywords": {2, 2}, "long": {4, 4}}
	for name, reg := range cycles {
		for _, d := range bothDialects {
			up, _, made := mustGenPlan(t, migrate.Plan{Registry: reg}, migrate.SchemaSnapshot{}, d)
			_, down, _ := mustGenPlan(t, migrate.Plan{Registry: fkReg{}}, made, d)
			want := [2]int{}
			if d == migrate.DialectPostgres {
				want = waiting[name]
			}
			if got := [2]int{strings.Count(up, "ADD CONSTRAINT"), strings.Count(down, "ADD CONSTRAINT")}; got != want {
				t.Errorf("%s %s: %v != %v", name, d, got, want)
			}
		}
	}
}

func TestCircleInAnotherSchema(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	side := pgtest.SideSchema(t, db, "_side")
	reg := fkReg{pointsAt("ca", "cb"), pointsAt("cb", "ca")}
	for _, e := range reg {
		e.Config.Table = side + "." + e.Config.Name
	}
	genDown(t, db, migrate.DialectPostgres, genChain(t, db, migrate.DialectPostgres, migrate.Plan{Registry: reg}, migrate.Plan{Registry: fkReg{}}))
	noDifference(t, db, reg)
}

func TestDiffClosesACircleOntoTablesThatAreThere(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		for _, there := range reg {
			t.Run(there.GetName(), func(t *testing.T) { checkCircleOnExistingTable(t, db, d, reg, there.GetName()) })
		}
	})
}

func checkCircleOnExistingTable(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg, existing string) {
	t.Helper()
	cascade := map[migrate.Dialect]string{migrate.DialectPostgres: " CASCADE"}[d]
	for _, e := range reg {
		fkExec(t, db, fmt.Sprintf(`DROP TABLE IF EXISTS "%s"%s`, e.GetTable(), cascade))
	}
	mustAuto(t, db, fkReg{pointsAt(existing)})
	changes := applyDiff(t, db, reg)
	checkForeignKeys(t, db, d, reg)
	if d != migrate.DialectPostgres {
		return
	}
	for _, c := range slices.Backward(changes) {
		if c.Down != "" {
			fkExec(t, db, c.Down)
		}
	}
	if left := foreignKeys(t, db, migrate.DialectPostgres, reg); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
}

func TestGeneratedMigrationOfTablesThatPointAtEachOther(t *testing.T) {
	forEachCycle(t, func(t *testing.T, db *sql.DB, d migrate.Dialect, reg fkReg) {
		none := func() {
			t.Helper()
			if left := foreignKeys(t, db, d, reg); len(left) != 0 {
				t.Errorf("left: %v", left)
			}
		}
		indexes := func() (names []string) {
			for _, e := range reg {
				names = append(names, indexNames(t, db, d, e.GetTable())...)
			}
			return names
		}
		made := genChain(t, db, d, migrate.Plan{Registry: reg})
		checkForeignKeys(t, db, d, reg)
		indexed := indexes()
		genDown(t, db, d, made)
		none()
		dropped := genChain(t, db, d, migrate.Plan{Registry: reg}, migrate.Plan{Registry: fkReg{}})
		none()
		if drops := migrate.DestructiveDrops("-- +migrate Up\n" + dropped[1].Up); len(drops) != len(reg) {
			t.Errorf("warning names %v", drops)
		}
		genDown(t, db, d, dropped)
		checkForeignKeys(t, db, d, reg)
		if held := indexes(); !slices.Equal(held, indexed) {
			t.Errorf("indexes %v -> %v", indexed, held)
		}
	})
}

func enforcingDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/x.db?_pragma=foreign_keys(1)")
	mustOK(t, err)
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

func stillEnforces(t *testing.T, db *sql.DB) {
	t.Helper()
	var enforced, legacy bool
	mustOK(t, db.QueryRow(`SELECT f.foreign_keys, l.legacy_alter_table FROM pragma_foreign_keys f, pragma_legacy_alter_table l`).Scan(&enforced, &legacy))
	if !enforced || legacy {
		t.Errorf("foreign_keys=%v legacy_alter_table=%v", enforced, legacy)
	}
}

func bootEnforcing(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	mustAuto(t, db, reg)
	stillEnforces(t, db)
}

func refusesNobody(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	key := map[string]string{}
	for _, e := range reg {
		key[e.GetTable()] = "1"
		cols, vals := "id", "'1'"
		if e.KeyColumns()[0] == "code" {
			cols, vals, key[e.GetTable()] = "id, code", "'1', 'c'", "c"
		}
		fkExec(t, db, "INSERT INTO "+query.MustIdent(e.GetTable())+" ("+cols+") VALUES ("+vals+")")
	}
	for _, e := range reg {
		for _, rel := range e.Config.Relations {
			set := fmt.Sprintf("UPDATE %s SET %s = ", e.GetTable(), rel.ForeignKey[0])
			fkExec(t, db, set+"'"+key[rel.Entity]+"'")
			if _, err := db.Exec(set + "'nobody'"); err == nil {
				t.Errorf("%s.%s took orphan", e.GetTable(), rel.ForeignKey[0])
			}
		}
	}
}

func bootWith(t *testing.T, db *sql.DB, reg fkReg, routines ...string) error {
	t.Helper()
	plan := migrate.Plan{Registry: reg}
	for i, up := range routines {
		plan.Routines = append(plan.Routines, migrate.Routine{Name: fmt.Sprint("rows", i), Up: up})
	}
	return migrate.AutoMigratePlanContext(t.Context(), db, plan)
}

func TestBootChangesTheKeyOfATableInACircle(t *testing.T) {
	for name, c := range map[string]struct{ before, after fkReg }{
		"itself":                {fkReg{rekeyed("id", pointsAt("ca", "ca"))}, fkReg{rekeyed("code", pointsAt("ca", "ca"))}},
		"itself, then a circle": {fkReg{rekeyed("id", pointsAt("ca", "ca"))}, fkReg{rekeyed("code", pointsAt("ca", "cb")), pointsAt("cb", "ca")}},
		"itself and a circle":   {fkReg{rekeyed("id", pointsAt("ca", "ca"))}, fkReg{rekeyed("code", pointsAt("ca", "ca", "cb")), pointsAt("cb", "ca")}},
		"a table that is new":   {fkReg{rekeyed("id", pointsAt("cz"))}, fkReg{rekeyed("code", pointsAt("cz", "cb")), pointsAt("cb", "cz")}},
		"tables that are there": {fkReg{rekeyed("id", pointsAt("ca")), rekeyed("id", pointsAt("cb"))}, fkReg{rekeyed("code", pointsAt("ca", "cb")), rekeyed("code", pointsAt("cb", "ca"))}},
		"nothing":               {fkReg{rekeyed("id", pointsAt("ca"))}, fkReg{rekeyed("code", pointsAt("ca"))}},
	} {
		t.Run(name, func(t *testing.T) {
			db := enforcingDB(t)
			bootEnforcing(t, db, c.before)
			bootEnforcing(t, db, c.after)
			made := foreignKeys(t, db, migrate.DialectSQLite, c.after)
			bootEnforcing(t, db, c.after)
			if again := foreignKeys(t, db, migrate.DialectSQLite, c.after); !slices.Equal(made, again) {
				t.Errorf("changed: %v -> %v", made, again)
			}
			refusesNobody(t, db, c.after)
			left := slices.DeleteFunc(mustDiff(t, db, c.after), func(c migrate.SchemaChange) bool { return c.Summary == "ca: drop column ca_id" })
			if len(left) > 0 {
				t.Errorf("left: %+v", left)
			}
		})
	}
}

func TestBootThatChangesAKeyRefusesOrphans(t *testing.T) {
	db := enforcingDB(t)
	reg := fkReg{rekeyed("id", pointsAt("own", "own")), pointsAt("ca"), pointsAt("cb", "ca")}
	mustAuto(t, db, reg)
	fkExec(t, db, "PRAGMA foreign_keys=off", "INSERT INTO cb (id, ca_id) VALUES ('old', 'nobody')", "PRAGMA foreign_keys=on")
	reg[0] = rekeyed("code", pointsAt("own", "own"))
	const orphan = "INSERT INTO cb (id, ca_id) VALUES ('new', 'nobody')"
	for name, up := range map[string][]string{
		"one more":                   {orphan},
		"one in place of an old one": {"DELETE FROM cb WHERE id = 'old'; INSERT INTO cb (id) VALUES ('other')", orphan},
	} {
		if err := bootWith(t, db, reg, up...); err == nil || !strings.Contains(err.Error(), "cb → ca (row 2)") {
			t.Errorf("%s: %v", name, err)
		}
		stillEnforces(t, db)
	}
	if d := mustDiff(t, db, reg); len(d) != 1 || !strings.Contains(d[0].Summary, "change primary key") {
		t.Errorf("diff = %+v", d)
	}
	mustOK(t, bootWith(t, db, reg, "INSERT INTO ca (id) VALUES ('1')"))
	stillEnforces(t, db)
}

func TestBootKeepsForeignKeysOnWhereItCan(t *testing.T) {
	for name, key := range map[string]string{"no key change": "id", "a key change": "code"} {
		t.Run(name, func(t *testing.T) {
			db := enforcingDB(t)
			children := pointsAt("cb", "ca")
			children.Config.Relations[0].OnDelete = entity.OnDeleteCascade
			bootEnforcing(t, db, fkReg{rekeyed("id", pointsAt("own", "ca")), pointsAt("ca"), children})
			fkExec(t, db, "INSERT INTO ca (id) VALUES ('1')", "INSERT INTO cb (id, ca_id) VALUES ('1', '1')",
				"CREATE TABLE p (id TEXT PRIMARY KEY, other TEXT)", "CREATE TABLE c (id TEXT PRIMARY KEY, p TEXT REFERENCES p(other))")
			reg := fkReg{rekeyed(key, pointsAt("own", "ca")), pointsAt("ca"), children}
			if err := bootWith(t, db, reg, "INSERT INTO cb (id, ca_id) VALUES ('2', 'nobody')"); err == nil || !strings.Contains(err.Error(), "migrate routine rows0: ") {
				t.Errorf("orphan routine err = %v", err)
			}
			mustOK(t, bootWith(t, db, reg, "DELETE FROM ca"))
			if left := countRows(t, db, "SELECT COUNT(*) FROM cb"); left != 0 {
				t.Errorf("%d children left", left)
			}
		})
	}
}

func TestBootChangesTheKeyUnderAnUnmanagedParent(t *testing.T) {
	parent, elsewhere := pointsAt("ca"), entity.Define("events", keyedOn("analytics.events", "id"))
	parent.Config.Unmanaged, elsewhere.Config.Unmanaged = true, true
	for name, made := range map[string]string{
		"absent": "SELECT 1", "there": "CREATE TABLE ca (id TEXT PRIMARY KEY)",
		"there without the key": "CREATE TABLE ca (id TEXT)",
		"a broken view":         "CREATE TABLE cb (id TEXT); CREATE VIEW ca AS SELECT id FROM cb; DROP TABLE cb",
	} {
		t.Run(name, func(t *testing.T) {
			db := enforcingDB(t)
			fkExec(t, db, made)
			bootEnforcing(t, db, fkReg{rekeyed("id", pointsAt("own", "ca")), parent, elsewhere})
			reg := fkReg{rekeyed("code", pointsAt("own", "ca")), parent, elsewhere}
			bootEnforcing(t, db, reg)
			noDifference(t, db, reg)
		})
	}
}

func TestBootThatChangesAKeyTurnsNoForeignKeysOn(t *testing.T) {
	db := enforcingDB(t)
	fkExec(t, db, "PRAGMA foreign_keys=off")
	for _, key := range []string{"id", "code"} {
		mustAuto(t, db, fkReg{rekeyed(key, pointsAt("ca", "ca"))})
	}
	if countRows(t, db, "PRAGMA foreign_keys") != 0 {
		t.Error("foreign_keys turned on")
	}
}

// ---- Kept/dropped/retyped/missing/renamed/unmanaged key tests ----

func checkLeftAlone(t *testing.T, before []fkReg, after fkReg) {
	t.Helper()
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	var plans []migrate.Plan
	for _, reg := range before {
		plans = append(plans, migrate.Plan{Registry: reg})
	}
	genChain(t, db, d, plans...)
	keys := keyDefs(t, db, d)
	up, _, _ := mustGenPlan(t, migrate.Plan{Registry: after}, migrate.SnapshotFromRegistry(before[len(before)-1], d), d)
	if strings.Contains(up, "replies") {
		t.Errorf("alters replies:\n%s", up)
	}
	if _, err := db.Exec(up); err == nil || !strings.Contains(err.Error(), "2BP01") {
		t.Errorf("Up = %v, want 2BP01", err)
	}
	if got := keyDefs(t, db, d); got != keys {
		t.Errorf("fks:\n%s\nwant:\n%s", got, keys)
	}
}

func TestKeptKeysLeaveUnmanagedTablesAlone(t *testing.T) {
	replies := linkEntity("replies", "post_id", true)
	unmanaged, bare := linkEntity("replies", "post_id", true), linkEntity("replies", "post_id", false)
	unmanaged.Config.Unmanaged, bare.Config.Fields = true, nil
	for kind, child := range map[string]*entity.Entity{"unmanaged": unmanaged, "no fields": bare} {
		after := fkReg{codeEntity("posts", "code"), child}
		t.Run("key changes, "+kind, func(t *testing.T) { checkLeftAlone(t, []fkReg{{codeEntity("posts", "id"), replies}}, after) })
		t.Run("index goes, "+kind, func(t *testing.T) {
			checkLeftAlone(t, []fkReg{{codeEntity("posts", "id", uxCode)}, {codeEntity("posts", "code", uxCode), replies}}, after)
		})
	}
}

func TestBootKeyChangeWithFinishedRenameToLongName(t *testing.T) {
	replies := linkEntity("replies", longLink, true)
	replies.Config.Fields = append(replies.Config.Fields, schema.Field{Name: "old_ref", Type: schema.String})
	replies.Config.Renames = map[string]string{"old_ref": longLink}
	const d = migrate.DialectPostgres
	db := testdb.Open(t, d)
	for _, key := range []string{"id", "code", "code"} {
		mustAuto(t, db, fkReg{codeEntity("posts", key), replies})
		want := "replies FOREIGN KEY (" + longLink[:63] + ") REFERENCES posts(" + key + ")"
		if got := keyDefs(t, db, d); got != want {
			t.Fatalf("%s: got %s want %s", key, got, want)
		}
	}
}

func TestDroppedUniqueIndexKeepsForeignKeys(t *testing.T) {
	const onCode = "replies FOREIGN KEY (post_id) REFERENCES posts(code)"
	replies, renamed := linkEntity("replies", "post_id", true), linkEntity("replies", "link", true)
	renamed.Config.Renames = map[string]string{"post_id": "link"}
	unique := func(key string) *entity.Entity {
		e := codeEntity("posts", key)
		e.Config.Fields[1].Unique = true
		return e
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(idx ...entity.Index) *entity.Entity {
		e := codeEntity("posts", "code", idx...)
		e.Config.Relations = []entity.Relation{entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")}
		return e
	}
	posts := func(key string, idx ...entity.Index) *entity.Entity { return codeEntity("posts", key, idx...) }
	byCode := entity.Index{Columns: []string{"code"}, Unique: true}
	slug := keyedOn("posts", "id", schema.Field{Name: "slug", Type: schema.String, Required: true})
	slug.PrimaryKey, slug.Renames, slug.Indices = []string{"slug"}, map[string]string{"code": "slug"}, []entity.Index{{Columns: []string{"slug"}, Unique: true}}
	articles := codeEntity("articles", "id", uxCode)
	for name, c := range map[string]struct {
		want  string
		steps []fkReg
	}{
		"name moves": {onCode, []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("code"), replies, articles}}},
		"removed":    {onCode, []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("code"), replies}}},
		"redefined": {onCode, []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies},
			{posts("code", entity.Index{Name: "ux_code", Columns: []string{"id"}, Unique: true}), replies}}},
		"no longer Unique":       {onCode, []fkReg{{unique("id")}, {unique("code"), replies}, {posts("code"), replies}}},
		"child column renamed":   {"replies FOREIGN KEY (link) REFERENCES posts(code)", []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("code"), renamed}}},
		"indexed column renamed": {"replies FOREIGN KEY (post_id) REFERENCES posts(slug)", []fkReg{{posts("id", byCode)}, {posts("code", byCode), replies}, {entity.Define("posts", slug), replies}}},
		"pivot":                  {"post_tags FOREIGN KEY (post_id) REFERENCES posts(code) ON DELETE CASCADE\npost_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE", []fkReg{{posts("id", uxCode), tags}, {tagged(uxCode), tags}, {tagged(), tags, articles}}},
		"key changes":            {"replies FOREIGN KEY (post_id) REFERENCES posts(id)", []fkReg{{posts("id", uxCode)}, {posts("code", uxCode), replies}, {posts("id", uxCode), replies}}},
	} {
		t.Run(name, func(t *testing.T) { checkKeptKeys(t, migrate.DialectPostgres, c.want, c.steps) })
	}
}

func keyTyped(tp schema.FieldType, action entity.OnDeleteAction) fkReg {
	id := func(table string, more ...schema.Field) entity.EntityConfig {
		cfg := keyedOn(table, "id", more...)
		cfg.Fields[0].Type = tp
		return cfg
	}
	posts := id("posts", schema.Field{Name: "up_id", Type: tp})
	posts.Relations = []entity.Relation{entity.BelongsTo("up", "posts", "up_id")}
	replies := keyedOn("replies", "id", schema.Field{Name: "post_id", Type: tp})
	replies.Relations = []entity.Relation{onDelete(entity.BelongsTo("post", "posts", "post_id"), action)}
	return fkReg{entity.Define("posts", posts), entity.Define("replies", replies)}
}

func TestRetypedKeyTakesItsRelationsAlong(t *testing.T) {
	const own, onPosts = "posts FOREIGN KEY (up_id) REFERENCES posts(id)\n", "replies FOREIGN KEY (post_id) REFERENCES posts("
	const onTags = "post_tags FOREIGN KEY (post_id) REFERENCES posts(code) ON DELETE CASCADE\npost_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE"
	text, number := schema.String, schema.Int
	numbered := func(key string) *entity.Entity {
		cfg := keyedOn("posts", "id", schema.Field{Name: "num", Type: schema.Int, Required: true})
		cfg.PrimaryKey = []string{key}
		return entity.Define("posts", cfg)
	}
	reply := func(tp schema.FieldType) *entity.Entity {
		return relatedTo(entity.Define("replies", keyedOn("replies", "id", schema.Field{Name: "post_id", Type: tp})), entity.BelongsTo("post", "posts", "post_id"))
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(key string, tp schema.FieldType) *entity.Entity {
		posts := codeEntity("posts", key)
		posts.Config.Fields[0].Type = tp
		return relatedTo(entity.Define("posts", posts.Config), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
	}
	cases := map[string]relationCase{
		"both sides":            {own + onPosts + "id)", []fkReg{keyTyped(text, ""), keyTyped(number, "")}},
		"and a new rule":        {own + onPosts + "id) ON DELETE CASCADE", []fkReg{keyTyped(text, ""), keyTyped(number, entity.OnDeleteCascade)}},
		"and removed":           {own[:len(own)-1], []fkReg{keyTyped(text, ""), {keyTyped(number, "")[0], relatedTo(keyTyped(number, "")[1])}}},
		"key moves to a number": {onPosts + "num)", []fkReg{{numbered("id"), reply(text)}, {numbered("num"), reply(number)}}},
		"under a join table":    {onTags, []fkReg{{tagged("id", text), tags}, {tagged("code", number), tags}}},
	}
	checkRelations(t, migrate.DialectPostgres, cases)
	checkRelations(t, migrate.DialectPostgres, map[string]relationCase{"with its table": {own[:len(own)-1], []fkReg{keyTyped(text, ""), keyTyped(number, "")[:1]}}})
	for name, c := range cases {
		t.Run("live "+name, func(t *testing.T) {
			db := testdb.Open(t, migrate.DialectPostgres)
			for _, reg := range c.steps {
				applyDiff(t, db, reg)
			}
			if got := keyDefs(t, db, migrate.DialectPostgres); got != c.want {
				t.Errorf("fks:\n%s\nwant:\n%s", got, c.want)
			}
			noDifference(t, db, c.steps[1])
		})
	}
}

func TestRetypedKeyInPlaceIsRefusedUnderAJoinTable(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	reg := func(tp schema.FieldType) fkReg {
		posts := keyedOn("posts", "id")
		posts.Fields[0].Type = tp
		return fkReg{relatedTo(entity.Define("posts", posts), entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id")), entity.Define("tags", keyedOn("tags", "id"))}
	}
	bootPlan(t, db, "1", reg(schema.String)...)
	if changes, err := migrate.DiffSchema(context.Background(), db, reg(schema.Int)); err == nil || !strings.Contains(err.Error(), "migrate the pivot explicitly") || len(changes) != 0 {
		t.Fatalf("diff = %v, %v", changes, err)
	}
}

const foreignKeyWarning = "a declared foreign key is not in the database"

func wantKeyWarnings(t *testing.T, db *sql.DB, step string, reg fkReg, want ...string) {
	t.Helper()
	got := bootLogged(t, db, step, foreignKeyWarning, reg...)
	if len(got) != len(want) {
		t.Fatalf("boot %q warns %d: %q, want %d", step, len(got), got, len(want))
	}
	for i, words := range want {
		for word := range strings.FieldsSeq(words) {
			if !strings.Contains(got[i], word) {
				t.Errorf("boot %q warns %q, missing %q", step, got[i], word)
			}
		}
	}
}

func TestBootWarnsOfAMissingForeignKey(t *testing.T) {
	posts := codeEntity("posts", "id")
	plain := fkReg{posts, linkEntity("notes", "post_id", false), linkEntity("stars", "post_id", false)}
	linked := fkReg{posts, linkEntity("notes", "post_id", true), linkEntity("stars", "post_id", true)}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		wantKeyWarnings(t, db, "no relation", plain)
		for _, step := range []string{"relation added", "and again"} {
			wantKeyWarnings(t, db, step, linked, "notes post_id posts(id) DiffSchema", "stars post_id posts(id) DiffSchema")
		}
		applyDiff(t, db, linked)
		wantKeyWarnings(t, db, "after diff", linked)
	})
}

func TestBootWarnsOfAForeignKeyWithAnotherAction(t *testing.T) {
	posts, notes := codeEntity("posts", "id"), linkEntity("notes", "post_id", true)
	cascading := relatedTo(notes, onDelete(notes.Config.Relations[0], entity.OnDeleteCascade))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		wantKeyWarnings(t, db, "created", fkReg{posts, notes})
		wantKeyWarnings(t, db, "cascade", fkReg{posts, cascading}, "notes post_id posts(id) CASCADE")
	})
}

func TestBootAcceptsTheForeignKeysThereAre(t *testing.T) {
	circle := func(table, other string) *entity.Entity {
		ent := relatedTo(codeEntity(table, "id"), entity.BelongsTo("other", other, "other_id"))
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: "other_id", Type: schema.String})
		return ent
	}
	posts, notes := codeEntity("posts", "id"), linkEntity("notes", "post_id", true)
	owned, own := linkEntity("notes", "post_id", true), linkEntity("notes", "post_id", true)
	owned.Config.Scope.OwnerField, own.Config.Unmanaged = "post_id", true
	const tbl = "CREATE TABLE notes (id TEXT PRIMARY KEY NOT NULL, post_id TEXT%s)"
	for name, c := range map[string]struct {
		reg fkReg
		key string
	}{
		"another name":      {fkReg{posts, notes}, ", CONSTRAINT mine FOREIGN KEY (post_id) REFERENCES posts(id)"},
		"owner column":      {fkReg{posts, owned}, ""},
		"unmanaged table":   {fkReg{posts, own}, ""},
		"no key of its own": {fkReg{relatedTo(posts, entity.HasMany("notes", "notes", "post_id")), relatedTo(notes)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				bootPlan(t, db, "parent", posts)
				fkExec(t, db, strings.Replace(tbl, "%s", c.key, 1))
				wantKeyWarnings(t, db, "second", c.reg)
			})
		})
	}
	for name, reg := range map[string]fkReg{
		"new tables": {posts, notes},
		"a circle":   {circle("alphas", "betas"), circle("betas", "alphas")},
		"itself":     {circle("alphas", "alphas")},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
				wantKeyWarnings(t, db, "first", reg)
				wantKeyWarnings(t, db, "second", reg)
			})
		})
	}
}

func TestDroppedTableLetsGoOfItsParents(t *testing.T) {
	const d = migrate.DialectPostgres
	code := schema.Field{Name: "code", Type: schema.String, Required: true}
	ux := entity.Index{Name: "ux_code", Columns: []string{"code"}, Unique: true}
	table := func(name, key string, idx ...entity.Index) *entity.Entity {
		cfg := keyedOn(name, "id", code)
		cfg.PrimaryKey, cfg.Indices = []string{key}, idx
		return entity.Define(name, cfg)
	}
	comments := keyedOn("comments", "id", schema.Field{Name: "post_id", Type: schema.String})
	comments.Relations = []entity.Relation{entity.BelongsTo("post", "posts", "post_id")}
	child := entity.Define("comments", comments)
	for name, steps := range map[string][]fkReg{
		"parent's key changes":                   {{table("posts", "id"), child}, {table("posts", "code")}},
		"index name moves from a dropped parent": {{table("posts", "id", ux)}, {table("posts", "code", ux), child}, {table("articles", "id", ux)}},
		"index name moves from a kept parent":    {{table("posts", "id", ux)}, {table("posts", "code", ux), child}, {table("posts", "code"), table("articles", "id", ux)}},
	} {
		t.Run(name, func(t *testing.T) {
			db := testdb.Open(t, d)
			plans := make([]migrate.Plan, len(steps))
			for i, reg := range steps {
				plans[i] = migrate.Plan{Registry: reg}
			}
			genDown(t, db, d, genChain(t, db, d, plans...))
			fkExec(t, db, "INSERT INTO posts (id, code) VALUES ('p', 'p')", "INSERT INTO comments (id, post_id) VALUES ('c', 'p')")
			if _, err := db.Exec("INSERT INTO comments (id, post_id) VALUES ('c2', 'nowhere')"); err == nil {
				t.Error("orphan accepted after Down")
			}
		})
	}
}

func TestKeyChangeAwaitsRenameChain(t *testing.T) {
	const d = migrate.DialectPostgres
	chain := map[string]string{"b": "c", "d": "b"}
	child := func(plain, link string, renames map[string]string) *entity.Entity {
		ent := linkEntity("replies", link, true)
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: plain, Type: schema.String})
		ent.Config.Renames = renames
		return ent
	}
	self := func(key, plain, link string, renames map[string]string) *entity.Entity {
		ent := relatedTo(codeEntity("posts", key), entity.BelongsTo("up", "posts", link))
		ent.Config.Fields = append(ent.Config.Fields, schema.Field{Name: plain, Type: schema.String}, schema.Field{Name: link, Type: schema.String})
		ent.Config.Renames = renames
		return ent
	}
	cases := map[string]relationCase{
		"child":    {"replies FOREIGN KEY (b) REFERENCES posts(code)", []fkReg{{codeEntity("posts", "id"), child("b", "d", nil)}, {codeEntity("posts", "code"), child("c", "b", chain)}}},
		"own rows": {"posts FOREIGN KEY (b) REFERENCES posts(code)", []fkReg{{self("id", "b", "d", nil)}, {self("code", "c", "b", chain)}}},
	}
	checkRelations(t, d, cases)
	for name, c := range cases {
		t.Run("diff "+name, func(t *testing.T) {
			db := testdb.Open(t, d)
			for _, reg := range c.steps {
				applyDiff(t, db, reg)
			}
			if got := keyDefs(t, db, d); got != c.want {
				t.Errorf("fks = %q, want %q", got, c.want)
			}
			wantConverged(t, db, c.steps[1]...)
		})
	}
}

func TestForeignKeyOntoAnUnmanagedTableConverges(t *testing.T) {
	refsTo := func(table string, parents ...string) *entity.Entity {
		cfg := keyedOn(table, "id")
		for _, p := range parents {
			cfg.Fields = append(cfg.Fields, schema.Field{Name: p + "_id", Type: schema.Relation, To: p})
			cfg.Relations = append(cfg.Relations, entity.BelongsTo(p, p, p+"_id"))
		}
		return entity.Define(table, cfg)
	}
	long := "parent_" + strings.Repeat("p", 70)
	external := func(name, table string) *entity.Entity {
		e := entity.Define(name, keyedOn(table, "id"))
		e.Config.Unmanaged = true
		return e
	}
	managed := func(table string) *entity.Entity { return entity.Define("parents", keyedOn(table, "id")) }
	kid, ward := refsTo("kids", "parents"), refsTo("wards", "mirror")
	tied := relatedTo(refsTo("kids"), entity.ManyToMany("linked", "parents", "links", "left_id", "right_id"))
	for name, c := range map[string]func(string) (string, fkReg){
		"schema named":        func(s string) (string, fkReg) { return "parents", fkReg{external("parents", s+".parents"), kid} },
		"past 63 bytes":       func(string) (string, fkReg) { return long, fkReg{external("parents", long), kid} },
		"both":                func(s string) (string, fkReg) { return long, fkReg{external("parents", s+"."+long), kid} },
		"pivot, schema named": func(s string) (string, fkReg) { return "parents", fkReg{external("parents", s+".parents"), tied} },
		"pivot, past 63":      func(string) (string, fkReg) { return long, fkReg{external("parents", long), tied} },
		"beside its managed twin": func(s string) (string, fkReg) {
			return "", fkReg{external("mirror", s+".parents"), managed("parents"), kid}
		},
		"the managed one names the schema": func(s string) (string, fkReg) {
			return "", fkReg{external("mirror", "parents"), managed(s + ".parents"), kid}
		},
		"beside another external name": func(s string) (string, fkReg) {
			return "parents", fkReg{external("mirror", s+".parents"), external("parents", "parents"), kid, ward}
		},
		"onto the managed one's twin": func(s string) (string, fkReg) {
			return "", fkReg{external("mirror", s+".parents"), managed("parents"), kid, ward}
		},
	} {
		t.Run(name, func(t *testing.T) {
			testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
				s, _ := schemas(t, db, d)
				table, reg := c(s)
				if table != "" {
					fkExec(t, db, "CREATE TABLE "+table+" (id TEXT PRIMARY KEY NOT NULL)")
				}
				checkConverges(t, db, reg)
				wantKeyWarnings(t, db, "again", reg)
			})
		})
	}
}

// ---- Int width, varchar width, defaults & NOT NULL tests ----

func counters() *entity.Entity {
	return entity.Define("counters", entity.EntityConfig{
		Table: "counters", PrimaryKey: []string{"id"},
		Fields: []schema.Field{{Name: "id", Type: schema.Int, AutoGenerate: schema.AutoIncrement}, {Name: "hits", Type: schema.Int}},
	}.WithTimestamps(false))
}

func pgColumnType(t *testing.T, db *sql.DB, table, col string) string {
	t.Helper()
	var typ string
	mustOK(t, db.QueryRow(`SELECT data_type FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = $1 AND column_name = $2`, table, col).Scan(&typ))
	return typ
}

func TestPGIntHoldsInt64(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	bootPlan(t, db, "1", counters())
	fkExec(t, db, "INSERT INTO counters (id, hits) VALUES (2147483648, 9223372036854775807)", "INSERT INTO counters (hits) VALUES (1)")
	for _, col := range []string{"id", "hits"} {
		if got := pgColumnType(t, db, "counters", col); got != "bigint" {
			t.Errorf("%s = %s, want bigint", col, got)
		}
	}
	var seq string
	mustOK(t, db.QueryRow(`SELECT data_type FROM information_schema.sequences WHERE sequence_schema = current_schema() AND sequence_name = 'counters_id_seq'`).Scan(&seq))
	if seq != "bigint" {
		t.Errorf("seq = %s", seq)
	}
}

func TestPGLegacyIntegerNoDrift(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	fkExec(t, db, "CREATE TABLE counters (id SERIAL PRIMARY KEY, hits INTEGER)")
	assertNoDrift(t, db, fkReg{counters()})
}

func TestFKTakesIntegerKeyType(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		child := entity.Define("hits", entity.EntityConfig{
			Table: "hits", Fields: []schema.Field{{Name: "counter_id", Type: schema.Relation}},
			Relations: []entity.Relation{entity.BelongsTo("counter", "counters", "counter_id")},
		}.WithTimestamps(false))
		bootPlan(t, db, "1", counters(), child)
		fkExec(t, db, "INSERT INTO counters (id, hits) VALUES (2, 0), (10, 0)", "INSERT INTO hits (id, counter_id) VALUES ('a', 2), ('b', 10)")
		if got := sqltest.Column(t, db, "SELECT id FROM hits WHERE counter_id > $1 ORDER BY counter_id", 1); !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("ordered = %v", got)
		}
		assertNoDrift(t, db, fkReg{counters(), child})
	})
}

func TestSQLiteLegacyTextFKRetypes(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	child := entity.Define("hits", entity.EntityConfig{
		Table: "hits", Fields: []schema.Field{{Name: "counter_id", Type: schema.Relation}},
		Relations: []entity.Relation{entity.BelongsTo("counter", "counters", "counter_id")},
	}.WithTimestamps(false))
	fkExec(t, db,
		"CREATE TABLE counters (id INTEGER PRIMARY KEY, hits INTEGER)",
		"CREATE TABLE hits (id TEXT PRIMARY KEY, counter_id TEXT REFERENCES counters(id))",
		"INSERT INTO counters (id, hits) VALUES (2, 0), (10, 0)",
		"INSERT INTO hits (id, counter_id) VALUES ('a', 2), ('b', 10)")
	changes := mustDiff(t, db, fkReg{counters(), child})
	if len(changes) != 1 || !changes[0].Destructive {
		t.Fatalf("changes = %+v", changes)
	}
	fkApply(t, db, changes)
	if n := countRows(t, db, "SELECT COUNT(*) FROM hits WHERE counter_id > 2"); n != 1 {
		t.Errorf("n = %d, want 1", n)
	}
}

func widthEntity(max float64) *entity.Entity {
	return entity.Define("vw", entity.EntityConfig{
		Table: "vw", PrimaryKey: []string{"id"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "s", Type: schema.String, Max: &max}},
	}.WithTimestamps(false))
}

func takesLength(t *testing.T, db *sql.DB, id string, n int) bool {
	t.Helper()
	_, err := db.Exec("INSERT INTO vw (id, s) VALUES ('" + id + "', '" + strings.Repeat("x", n) + "')")
	return err == nil
}

func TestVarcharWidthChangeGenerates(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		migs := genChain(t, db, d, migrate.Plan{Registry: fkReg{widthEntity(50)}}, migrate.Plan{Registry: fkReg{widthEntity(200)}})
		if !takesLength(t, db, "a", 150) {
			t.Fatal("refused 150 chars")
		}
		if d == migrate.DialectPostgres {
			if len(migs) != 2 {
				t.Fatalf("got %d migrations", len(migs))
			}
			fkExec(t, db, "DELETE FROM vw")
			genDown(t, db, d, migs)
			if takesLength(t, db, "b", 150) {
				t.Fatal("rollback left wider column")
			}
		}
	})
}

func TestVarcharWidthChangeDiffs(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		mustAuto(t, db, fkReg{widthEntity(50)})
		if !takesLength(t, db, "keep", 40) {
			t.Fatal("seed refused")
		}
		changes := mustDiff(t, db, fkReg{widthEntity(200)})
		if d == migrate.DialectSQLite {
			if len(changes) != 0 {
				t.Fatalf("SQLite proposed %v", changes)
			}
			return
		}
		fkApply(t, db, changes)
		if !takesLength(t, db, "a", 150) || countRows(t, db, "SELECT count(*) FROM vw WHERE id = 'keep' AND length(s) = 40") != 1 {
			t.Fatal("widening failed")
		}
		noDifference(t, db, fkReg{widthEntity(200)})
	})
}

func TestHugeMaxStringIsText(t *testing.T) {
	for _, m := range []float64{1e30, 10485761} {
		v := m
		if got := migrate.SQLType(schema.Field{Name: "s", Type: schema.String, Max: &v}, migrate.DialectPostgres); got != "TEXT" {
			t.Errorf("Max %v = %q", m, got)
		}
	}
	ok := 255.0
	if got := migrate.SQLType(schema.Field{Name: "s", Type: schema.String, Max: &ok}, migrate.DialectPostgres); got != "VARCHAR(255)" {
		t.Errorf("Max 255 = %q", got)
	}
}

func dfltEntity() *entity.Entity {
	return entity.Define("dflt", entity.EntityConfig{
		Table: "dflt", PrimaryKey: []string{"id"},
		Fields: []schema.Field{
			{Name: "id", Type: schema.String, Required: true},
			{Name: "flag", Type: schema.JSON, Default: true},
			{Name: "num", Type: schema.JSON, Default: 3},
			{Name: "ratio", Type: schema.JSON, Default: 0.5},
			{Name: "tiny", Type: schema.Float, Default: 1e-7},
		},
	}.WithTimestamps(false))
}

func TestScalarDefaultsKeepTheirValue(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		up, _, _ := mustGenPlan(t, migrate.Plan{Registry: fkReg{dfltEntity()}}, migrate.SchemaSnapshot{}, d)
		fkRunUp(t, db, d, up)
		fkExec(t, db, `INSERT INTO dflt (id) VALUES ('r')`)
		textOf := "CAST(%s AS TEXT)"
		if d == migrate.DialectPostgres {
			textOf = "%s::text"
		}
		var flag, num, ratio string
		var tiny float64
		q := "SELECT " + fmt.Sprintf(textOf, "flag") + ", " + fmt.Sprintf(textOf, "num") + ", " + fmt.Sprintf(textOf, "ratio") + ", tiny FROM dflt"
		mustOK(t, db.QueryRowContext(context.Background(), q).Scan(&flag, &num, &ratio, &tiny))
		if flag != "true" || num != "3" || ratio != "0.5" || tiny != 1e-7 {
			t.Errorf("got (%q, %q, %q, %v)", flag, num, ratio, tiny)
		}
	})
}

func TestOldFloatDefaultSnapshotConverges(t *testing.T) {
	plan := migrate.Plan{Registry: fkReg{dfltEntity()}}
	_, _, snap := mustGenPlan(t, plan, migrate.SchemaSnapshot{}, migrate.DialectSQLite)
	ddl := snap.TableDDL["dflt"]
	if !strings.Contains(ddl, "DEFAULT 1e-07") {
		t.Fatalf("missing 1e-07:\n%s", ddl)
	}
	snap.TableDDL["dflt"] = strings.Replace(ddl, "DEFAULT 1e-07", "DEFAULT 0.000000", 1)
	if up, _, _ := mustGenPlan(t, plan, snap, migrate.DialectSQLite); !strings.Contains(up, "CREATE TABLE dflt__rebuild") || !strings.Contains(up, "tiny REAL DEFAULT 1e-07") {
		t.Fatalf("did not converge:\n%s", up)
	}
}

func TestBootAddsColumnWithRenameInDefault(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		bootPlan(t, db, "initial", ixEntity([]schema.Field{{Name: "title", Type: schema.String}}))
		fkExec(t, db, "INSERT INTO ixt (id, title) VALUES ('a', 'Original')")
		const hint = "Select Rename Column from the menu"
		next := ixEntity([]schema.Field{{Name: "label", Type: schema.String}, {Name: "hint", Type: schema.String, Default: hint}})
		next.Config.Renames = map[string]string{"title": "label"}
		bootPlan(t, db, "add hint", next)
		var title, got string
		mustOK(t, db.QueryRow("SELECT title, hint FROM ixt WHERE id = 'a'").Scan(&title, &got))
		if title != "Original" || got != hint {
			t.Fatalf("got (%q, %q)", title, got)
		}
	})
}

func TestRetypeDownRestoresOldDefault(t *testing.T) {
	for _, value := range []int{5, 37, -12} {
		for _, renamed := range []bool{false, true} {
			_, _, snap := mustGenPlan(t, migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int, Default: value})}}, migrate.SchemaSnapshot{}, migrate.DialectPostgres)
			name := "n"
			if renamed {
				name = "count"
			}
			next := qtyEntity(schema.Field{Name: name, Type: schema.String})
			if renamed {
				next.Config.Renames = map[string]string{"n": name}
			}
			_, down, _ := mustGenPlan(t, migrate.Plan{Registry: fkReg{next}}, snap, migrate.DialectPostgres)
			if want := fmt.Sprintf(`USING %s::BIGINT, ALTER COLUMN %s SET DEFAULT %d`, name, name, value); !strings.Contains(down, want) {
				t.Errorf("missing %q:\n%s", want, down)
			}
		}
	}
}

func TestPGRetypeDownKeepsDefault(t *testing.T) {
	d := migrate.DialectPostgres
	db := testdb.Open(t, d)
	genDown(t, db, d, genChain(t, db, d,
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int, Default: 37})}},
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String})}},
	))
	fkExec(t, db, "INSERT INTO qty (id) VALUES ('restored')")
	if v := countRows(t, db, "SELECT n FROM qty WHERE id = 'restored'"); v != 37 {
		t.Fatalf("default = %d", v)
	}
}

func TestPGRetypeTextToIntWithDefault(t *testing.T) {
	d := migrate.DialectPostgres
	db := testdb.Open(t, d)
	migs := genChain(t, db, d,
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.String, Default: "0"})}},
		migrate.Plan{Registry: fkReg{qtyEntity(schema.Field{Name: "n", Type: schema.Int, Default: 5})}},
	)
	fkExec(t, db, `INSERT INTO qty (id) VALUES ('r')`)
	if n := countRows(t, db, `SELECT n FROM qty WHERE id = 'r'`); n != 5 {
		t.Fatalf("default = %d", n)
	}
	genDown(t, db, d, migs)
	if typ := pgColumnType(t, db, "qty", "n"); typ != "text" {
		t.Fatalf("type = %s", typ)
	}
	fkExec(t, db, `INSERT INTO qty (id) VALUES ('after-down')`)
	var restored string
	if err := db.QueryRow(`SELECT n FROM qty WHERE id = 'after-down'`).Scan(&restored); err != nil {
		t.Fatal(err)
	}
	if restored != "0" {
		t.Fatalf("default after rollback = %q, want original %q", restored, "0")
	}
}

func TestPGRetypeCastAndDownDefaultGeneration(t *testing.T) {
	cases := []retypeCastCase{
		{
			name:     "text with default to int with default restores original default on down",
			from:     schema.Field{Name: "n", Type: schema.String, Default: "0"},
			to:       schema.Field{Name: "n", Type: schema.Int, Default: 5},
			wantUp:   []string{"DROP DEFAULT", "USING n::BIGINT", "SET DEFAULT 5"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT", "SET DEFAULT '0'"},
		},
		{
			name:     "text without default to int with default drops default on down",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Int, Default: 5},
			wantUp:   []string{"DROP DEFAULT", "USING n::BIGINT", "SET DEFAULT 5"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT"},
			noDown:   []string{"SET DEFAULT"},
		},
		{
			name:     "text to bool",
			from:     schema.Field{Name: "n", Type: schema.String, Default: "true"},
			to:       schema.Field{Name: "n", Type: schema.Bool, Default: false},
			wantUp:   []string{"DROP DEFAULT", "USING n::BOOLEAN", "SET DEFAULT FALSE"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT", "SET DEFAULT 'true'"},
		},
		{
			name:     "text to float",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Float, Default: 1.5},
			wantUp:   []string{"DROP DEFAULT", "USING n::DOUBLE PRECISION", "SET DEFAULT 1.5"},
			wantDown: []string{"DROP DEFAULT", "TYPE TEXT"},
		},
		{
			name:     "text to decimal",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Decimal},
			wantUp:   []string{"DROP DEFAULT", "USING n::DECIMAL(19,4)"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "text to timestamp",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Timestamp},
			wantUp:   []string{"DROP DEFAULT", "USING n::TIMESTAMPTZ"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "text to date",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.Date},
			wantUp:   []string{"DROP DEFAULT", "USING n::DATE"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "text to jsonb",
			from:     schema.Field{Name: "n", Type: schema.String},
			to:       schema.Field{Name: "n", Type: schema.JSON},
			wantUp:   []string{"DROP DEFAULT", "USING n::JSONB"},
			wantDown: []string{"TYPE TEXT"},
		},
		{
			name:     "int to bool and back",
			from:     schema.Field{Name: "n", Type: schema.Int, Default: 1},
			to:       schema.Field{Name: "n", Type: schema.Bool, Default: true},
			wantUp:   []string{"DROP DEFAULT", "USING (n <> 0)", "SET DEFAULT TRUE"},
			wantDown: []string{"DROP DEFAULT", "USING n::int::BIGINT", "SET DEFAULT 1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assertRetypeCastCase(t, tc)
		})
	}
}

type retypeCastCase struct {
	name     string
	from     schema.Field
	to       schema.Field
	wantUp   []string
	wantDown []string
	noDown   []string
}

func assertRetypeCastCase(t *testing.T, tc retypeCastCase) {
	t.Helper()
	_, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{qtyEntity(tc.from)}}, migrate.SchemaSnapshot{}, migrate.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	up, down, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{qtyEntity(tc.to)}}, snap, migrate.DialectPostgres)
	if err != nil {
		t.Fatal(err)
	}
	assertSQLParts(t, "up", up, tc.wantUp, nil)
	assertSQLParts(t, "down", down, tc.wantDown, tc.noDown)
}

func assertSQLParts(t *testing.T, label, sql string, want, forbid []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(sql, w) {
			t.Errorf("%s SQL missing %q:\n%s", label, w, sql)
		}
	}
	for _, bad := range forbid {
		if strings.Contains(sql, bad) {
			t.Errorf("%s SQL unexpectedly contains %q:\n%s", label, bad, sql)
		}
	}
}

func notePlan(required bool, def any) migrate.Plan {
	return migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{{Name: "note", Type: schema.String, Required: required, Default: def}})}}
}

func acceptsNull(t *testing.T, db *sql.DB) bool {
	t.Helper()
	_, err := db.Exec("INSERT INTO ixt (id, note) VALUES ('n1', NULL)")
	fkExec(t, db, "DELETE FROM ixt")
	return err == nil
}

func noteDefault(t *testing.T, db *sql.DB) sql.NullString {
	t.Helper()
	fkExec(t, db, "INSERT INTO ixt (id) VALUES ('d1')")
	var got sql.NullString
	mustOK(t, db.QueryRow("SELECT note FROM ixt WHERE id = 'd1'").Scan(&got))
	fkExec(t, db, "DELETE FROM ixt")
	return got
}

func TestGenerateConvergesRequiredFlip(t *testing.T) {
	for _, tc := range []struct{ start, next bool }{{false, true}, {true, false}} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			migs := genChain(t, db, d, notePlan(tc.start, nil), notePlan(tc.next, nil))
			if acceptsNull(t, db) == tc.next {
				t.Fatalf("start=%v next=%v wrong nullability", tc.start, tc.next)
			}
			if d == migrate.DialectPostgres {
				genDown(t, db, d, migs)
				if acceptsNull(t, db) == tc.start {
					t.Fatalf("rollback start=%v failed", tc.start)
				}
			}
		})
	}
}

func TestGenerateConvergesDefaultChange(t *testing.T) {
	for _, tc := range []struct {
		from, to any
		wantTo   string
		wantVal  bool
		checkRev bool
	}{
		{"draft", "open", "open", true, true},
		{"draft", nil, "", false, true},
		{nil, "open", "open", true, false},
	} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			migs := genChain(t, db, d, notePlan(false, tc.from), notePlan(false, tc.to))
			if got := noteDefault(t, db); got.Valid != tc.wantVal || got.String != tc.wantTo {
				t.Fatalf("%v→%v got %v", tc.from, tc.to, got)
			}
			if tc.checkRev && d == migrate.DialectPostgres {
				genDown(t, db, d, migs)
				if got := noteDefault(t, db); got.String != tc.from {
					t.Fatalf("down got %v", got)
				}
			}
		})
	}
}

func TestGenerateDefaultAcrossRename(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		renamed := ixEntity([]schema.Field{{Name: "note", Type: schema.String, Default: "open"}})
		renamed.Config.Renames = map[string]string{"old": "note"}
		genChain(t, db, d, migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{{Name: "old", Type: schema.String, Default: "draft"}})}}, migrate.Plan{Registry: fkReg{renamed}})
		if got := noteDefault(t, db); got.String != "open" {
			t.Fatalf("got %v", got)
		}
	})
}

func TestGenerateUnchangedDefaultIsQuiet(t *testing.T) {
	for _, d := range bothDialects {
		plan := notePlan(false, "it's,\n\tz NOT NULL DEFAULT 'x'")
		_, _, snap := mustGenPlan(t, plan, migrate.SchemaSnapshot{}, d)
		if up, _, _ := mustGenPlan(t, plan, snap, d); up != "" {
			t.Fatalf("%s generated:\n%s", d, up)
		}
	}
}

func TestUnrecordedColumnIsNotCompared(t *testing.T) {
	plan := notePlan(true, nil)
	_, _, snap := mustGenPlan(t, plan, migrate.SchemaSnapshot{}, migrate.DialectPostgres)
	ddl := snap.TableDDL["ixt"]
	trimmed := strings.Replace(ddl, ",\n\tnote TEXT NOT NULL", "", 1)
	if trimmed == ddl {
		t.Fatalf("fixture missing note in\n%s", ddl)
	}
	snap.TableDDL["ixt"] = trimmed
	if up, _, _ := mustGenPlan(t, plan, snap, migrate.DialectPostgres); up != "" {
		t.Fatalf("compared unrecorded:\n%s", up)
	}
}

func TestKeyChangeOwnsKeyNotNull(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if d != migrate.DialectPostgres {
			t.Skip("Postgres only")
		}
		keyed := func(key ...string) migrate.Plan {
			ent := ixEntity([]schema.Field{{Name: "note", Type: schema.String}})
			ent.Config.PrimaryKey = key
			return migrate.Plan{Registry: fkReg{ent}}
		}
		genDown(t, db, d, genChain(t, db, d, keyed("id"), keyed("id", "note")))
		if !acceptsNull(t, db) {
			t.Fatal("rollback left NOT NULL")
		}
	})
}

func TestRetypeOwnsItsDefault(t *testing.T) {
	_, _, snap := mustGenPlan(t, notePlan(false, "7"), migrate.SchemaSnapshot{}, migrate.DialectPostgres)
	up, _, _ := mustGenPlan(t, migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{{Name: "note", Type: schema.Int, Default: 5}})}}, snap, migrate.DialectPostgres)
	if n := strings.Count(up, "SET DEFAULT"); n != 1 {
		t.Fatalf("SET DEFAULT count = %d:\n%s", n, up)
	}
}

func deferredMustPlan(extra ...schema.Field) migrate.Plan {
	if len(extra) == 0 {
		extra = []schema.Field{{Name: "extra", Type: schema.String}}
	}
	return migrate.Plan{Registry: fkReg{ixEntity(append([]schema.Field{{Name: "must", Type: schema.String, Required: true}}, extra...))}}
}

func genStep(t *testing.T, db *sql.DB, d migrate.Dialect, version uint64, plan migrate.Plan, prev migrate.SchemaSnapshot) (string, string, migrate.SchemaSnapshot, error) {
	t.Helper()
	up, down, next := mustGenPlan(t, plan, prev, d)
	if up == "" {
		return "", down, next, nil
	}
	m := coremig.New(db, coremig.WithDialect(d))
	mustOK(t, m.Register(coremig.Migration{Version: version, Name: "gen", Up: up, Down: down}))
	return up, down, next, m.Up(context.Background())
}

func ddlLine(t *testing.T, ddl, col string) string {
	t.Helper()
	for _, line := range strings.Split(ddl, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, col+" ") || strings.HasPrefix(trimmed, `"`+col+`"`) {
			return line
		}
	}
	t.Fatalf("column %s not found in:\n%s", col, ddl)
	return ""
}

func deferredMustState(t *testing.T, db *sql.DB, d migrate.Dialect) (string, migrate.SchemaSnapshot) {
	t.Helper()
	_, _, s1, err := genStep(t, db, d, 1, migrate.Plan{Registry: fkReg{ixEntity([]schema.Field{{Name: "extra", Type: schema.String}})}}, migrate.SchemaSnapshot{})
	mustOK(t, err)
	plan := deferredMustPlan(schema.Field{Name: "extra", Type: schema.String})
	up2, _, s2, err := genStep(t, db, d, 2, plan, s1)
	mustOK(t, err)
	if !strings.Contains(up2, "ADD COLUMN") || strings.Contains(strings.ToUpper(ddlLine(t, s2.TableDDL["ixt"], "must")), "NOT NULL") {
		t.Fatalf("unexpected step 2:\n%s", up2)
	}
	tighten, _, _ := mustGenPlan(t, plan, s2, d)
	return tighten, s2
}

func TestGenerateDeferredNotNullIsTightenedLater(t *testing.T) {
	testdb.ForEachDialect(t, checkDeferredNotNullTightened)
}

func checkDeferredNotNullTightened(t *testing.T, db *sql.DB, d migrate.Dialect) {
	tighten, s2 := deferredMustState(t, db, d)
	if tighten == "" || (d == migrate.DialectPostgres && !strings.Contains(tighten, "SET NOT NULL")) {
		t.Fatalf("tighten = %q", tighten)
	}
	fkExec(t, db, "INSERT INTO ixt (id) VALUES ('n1')")
	if _, _, _, err := genStep(t, db, d, 3, deferredMustPlan(), s2); err == nil {
		t.Fatalf("tightened over NULL:\n%s", tighten)
	}
	fkExec(t, db, "UPDATE ixt SET must = 'x' WHERE must IS NULL")
	up3, _, s3, err := genStep(t, db, d, 4, deferredMustPlan(), s2)
	mustOK(t, err)
	if up3 == "" || !strings.Contains(strings.ToUpper(ddlLine(t, s3.TableDDL["ixt"], "must")), "NOT NULL") {
		t.Fatalf("post-backfill failed: %q", up3)
	}
	if _, err := db.Exec("INSERT INTO ixt (id, must) VALUES ('n2', NULL)"); err == nil {
		t.Fatal("still accepts NULL")
	}
	fkExec(t, db, "DELETE FROM ixt")
}

func unrelatedRebuildChange(t *testing.T, db *sql.DB, d migrate.Dialect) (string, string, migrate.SchemaSnapshot) {
	t.Helper()
	_, s2 := deferredMustState(t, db, d)
	up, down, next := mustGenPlan(t, deferredMustPlan(schema.Field{Name: "extra", Type: schema.Int}), s2, d)
	if up == "" || !strings.Contains(up, "ixt__rebuild") {
		t.Fatalf("unexpected rebuild:\n%s", up)
	}
	return up, down, next
}

func TestGenerateDeferredNotNullSurvivesUnrelatedRebuild(t *testing.T) {
	for _, backfill := range []bool{false, true} {
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
			checkDeferredRebuildCase(t, db, d, backfill)
		})
	}
}

func checkDeferredRebuildCase(t *testing.T, db *sql.DB, d migrate.Dialect, backfill bool) {
	if d != migrate.DialectSQLite {
		t.Skip("SQLite rebuild only")
	}
	up, down, next := unrelatedRebuildChange(t, db, d)
	fkExec(t, db, "INSERT INTO ixt (id) VALUES ('n1')")
	if backfill {
		fkExec(t, db, "UPDATE ixt SET must = 'x' WHERE must IS NULL")
	}
	m := coremig.New(db, coremig.WithDialect(d))
	mustOK(t, m.Register(coremig.Migration{Version: 3, Name: "m3", Up: up, Down: down}))
	err := m.Up(context.Background())
	if !backfill {
		if err == nil {
			t.Fatalf("rebuild tightened over NULL:\n%s", up)
		}
		return
	}
	mustOK(t, err)
	if !strings.Contains(strings.ToUpper(ddlLine(t, next.TableDDL["ixt"], "must")), "NOT NULL") {
		t.Fatal("snapshot still nullable")
	}
	if _, err := db.Exec("INSERT INTO ixt (id, must) VALUES ('n2', NULL)"); err == nil {
		t.Fatal("still accepts NULL")
	}
	fkExec(t, db, "DELETE FROM ixt")
}

// ---- PG constraint sweep tests ----

func TestSweepPGPivotKeyNeedsItsColumns(t *testing.T) {
	tag := func(byCode bool) *entity.Entity {
		cfg := entity.EntityConfig{
			Table:  "spt",
			Fields: []schema.Field{{Name: "id", Type: schema.UUID, AutoGenerate: schema.AutoUUID, ReadOnly: true}, {Name: "code", Type: schema.UUID}},
		}.WithTimestamps(false)
		if byCode {
			cfg.PrimaryKey = []string{"code"}
		}
		return entity.Define("spt", cfg)
	}
	post := entity.Define("spp", entity.EntityConfig{
		Table: "spp", Fields: []schema.Field{{Name: "n", Type: schema.String}},
		Relations: []entity.Relation{entity.ManyToMany("tags", "spt", "spp_tags", "post_id", "tag_id")},
	}.WithTimestamps(false))
	db := testdb.Open(t, migrate.DialectPostgres)
	mustAuto(t, db, fkReg{tag(false), post})
	fkExec(t, db, "ALTER TABLE spp_tags DROP COLUMN tag_id")
	if err := migrate.AutoMigrate(db, fkReg{tag(true), post}); err == nil || !strings.Contains(err.Error(), "migrate the pivot explicitly") {
		t.Fatalf("err = %v", err)
	}
}

func TestSweepPGForeignKeySwapAndDrop(t *testing.T) {
	parent := entity.Define("sfp", entity.EntityConfig{Table: "sfp", Fields: []schema.Field{{Name: "n", Type: schema.String}}}.WithTimestamps(false))
	child := func(onDel entity.OnDeleteAction) *entity.Entity {
		return entity.Define("sfc", entity.EntityConfig{
			Table:     "sfc",
			Fields:    []schema.Field{{Name: "p_id", Type: schema.UUID}, {Name: "q", Type: schema.UUID}},
			Relations: []entity.Relation{entity.BelongsTo("sfp", "sfp", "p_id").OnDeleteAction(onDel)},
		}.WithTimestamps(false))
	}
	db := testdb.Open(t, migrate.DialectPostgres)
	mustAuto(t, db, fkReg{parent, child(entity.OnDeleteRestrict)})
	fkExec(t, db, "ALTER TABLE sfc ADD CONSTRAINT sfc_q_fkey FOREIGN KEY (q) REFERENCES sfp (id)")
	changes := mustDiff(t, db, fkReg{parent, child(entity.OnDeleteCascade)})
	var safe []migrate.SchemaChange
	for _, c := range changes {
		if !c.Destructive {
			safe = append(safe, c)
		}
	}
	_, err := migrate.ApplySchemaDiff(context.Background(), db, safe)
	mustOK(t, err)
	if got := pgConstraints(t, db, "sfc"); len(got) != 2 {
		t.Fatalf("constraints = %v, want 2", got)
	}
	const pid = "00000000-0000-0000-0000-0000000000aa"
	fkExec(t, db, "INSERT INTO sfp (id, n) VALUES ('"+pid+"', 'p')", "INSERT INTO sfc (id, p_id) VALUES ('00000000-0000-0000-0000-0000000000bb', '"+pid+"')", "DELETE FROM sfp WHERE id = '"+pid+"'")
	if left := countRows(t, db, "SELECT count(*) FROM sfc"); left != 0 {
		t.Fatalf("left = %d", left)
	}
	fkApply(t, db, changes)
	if got := pgConstraints(t, db, "sfc"); len(got) != 1 {
		t.Fatalf("constraints = %v, want 1", got)
	}
}

func TestSweepPGPartialUniqueCoversNothing(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	mustAuto(t, db, fkReg{ixEntity(codeField(false))})
	fkExec(t, db, "CREATE UNIQUE INDEX ixt_code_partial ON ixt (code) WHERE id = 'none'")
	mustAuto(t, db, fkReg{ixEntity(codeField(true))})
	if !rejectsDuplicate(t, db, "code") {
		t.Fatal("partial unique accepted duplicate")
	}
}

func otherSchema(t *testing.T, db *sql.DB) string { t.Helper(); return pgtest.SideSchema(t, db, "_x") }

func bootPlan(t *testing.T, db *sql.DB, step string, ents ...*entity.Entity) {
	t.Helper()
	if err := migrate.AutoMigratePlanContext(context.Background(), db, migrate.Plan{Registry: fkReg(ents)}); err != nil {
		t.Fatalf("boot %s: %v", step, err)
	}
}

func widgetsIn(table string, key []string, idx []entity.Index, extra ...schema.Field) *entity.Entity {
	return entity.Define("widgets", entity.EntityConfig{
		Table: table, PrimaryKey: key, Indices: idx,
		Fields: append([]schema.Field{
			{Name: "id", Type: schema.String, Required: true},
			{Name: "title", Type: schema.String},
			{Name: "code", Type: schema.String},
		}, extra...),
	}.WithTimestamps(false))
}

func pgIndexDef(t *testing.T, db *sql.DB, s, name string) string {
	t.Helper()
	var def string
	err := db.QueryRow(`SELECT indexdef FROM pg_indexes WHERE schemaname = $1 AND indexname = $2`, s, name).Scan(&def)
	if err == sql.ErrNoRows {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return def
}

func pgKeyCols(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	return sqltest.Column(t, db, `SELECT a.attname FROM pg_constraint con
		CROSS JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS k(n, ord)
		JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.n
		WHERE con.contype = 'p' AND con.conrelid = $1::regclass ORDER BY k.ord`, table)
}

func sqliteKeyCols(t *testing.T, db *sql.DB, schemaName, table string) []string {
	t.Helper()
	return sqltest.Column(t, db, `SELECT name FROM pragma_table_info(?, ?) WHERE pk > 0 ORDER BY pk`, table, schemaName)
}

func countRows(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

func fkParents(table string) *entity.Entity {
	return entity.Define("parents", entity.EntityConfig{
		Table: table, PrimaryKey: []string{"id"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}},
	}.WithTimestamps(false))
}

func fkKids(table string) *entity.Entity {
	return entity.Define("kids", entity.EntityConfig{
		Table: table, PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "parent_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("parent", "parents", "parent_id")},
	}.WithTimestamps(false))
}

func assertNoDrift(t *testing.T, db *sql.DB, reg fkReg) {
	t.Helper()
	changes, err := migrate.DiffSchema(context.Background(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		t.Errorf("drift: %s: %s", c.Summary, c.SQL)
	}
}

func TestPGQualifiedTableAddsColumn(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	s := otherSchema(t, db)
	bootPlan(t, db, "1", widgetsIn(s+".widgets", []string{"id"}, nil))
	bootPlan(t, db, "2", widgetsIn(s+".widgets", []string{"id"}, nil,
		schema.Field{Name: "note", Type: schema.String}, schema.Field{Name: "sku", Type: schema.String, Unique: true}))
	fkExec(t, db, `INSERT INTO `+s+`.widgets (id, title, note, sku) VALUES ('w', 't', 'n', 'k')`)
	if _, err := db.Exec(`INSERT INTO ` + s + `.widgets (id, sku) VALUES ('v', 'k')`); err == nil {
		t.Fatal("duplicate sku accepted")
	}
	if pgIndexDef(t, db, s, "widgets_sku_key") == "" {
		t.Fatal("missing widgets_sku_key")
	}
}

func TestSQLiteMainQualifiedTable(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	idx := []entity.Index{{Columns: []string{"title"}}}
	note := schema.Field{Name: "note", Type: schema.String}
	bootPlan(t, db, "1", widgetsIn("main.widgets", []string{"id"}, idx))
	bootPlan(t, db, "2", widgetsIn("main.widgets", []string{"id"}, idx, note))
	fkExec(t, db, `INSERT INTO widgets (id, title, note) VALUES ('w', 't', 'n')`)
	if got := indexNames(t, db, migrate.DialectSQLite, "widgets"); !slices.Equal(got, []string{"idx_widgets_title"}) {
		t.Fatalf("indexes = %v, want [idx_widgets_title]", got)
	}
	assertNoDrift(t, db, fkReg{widgetsIn("main.widgets", []string{"id"}, idx, note)})
}

func TestPGQuotedLegacyColumnNotOurs(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	fkExec(t, db, `CREATE TABLE lw (id TEXT PRIMARY KEY, "Title" TEXT)`)
	ent := entity.Define("lw", entity.EntityConfig{
		Table: "lw", PrimaryKey: []string{"id"},
		Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "Title", Type: schema.String}},
	}.WithTimestamps(false))
	bootPlan(t, db, "1", ent)
	fkExec(t, db, `INSERT INTO lw (id, Title) VALUES ('a', 'x')`)
	var legacy sql.NullString
	if err := db.QueryRow(`SELECT "Title" FROM lw WHERE id = 'a'`).Scan(&legacy); err != nil || legacy.Valid {
		t.Fatalf(`legacy "Title" took write: %v %v`, legacy, err)
	}
}

func TestPGQualifiedTableDefaultIndex(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	s := otherSchema(t, db)
	bootPlan(t, db, "1", widgetsIn(s+".widgets", []string{"id"}, []entity.Index{{Columns: []string{"title"}}}))
	if pgIndexDef(t, db, s, "idx_widgets_title") == "" {
		t.Fatal("missing idx_widgets_title")
	}
}

func TestPGQualifiedIndexReplaced(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	s := otherSchema(t, db)
	note := schema.Field{Name: "note", Type: schema.String}
	migs := genChain(t, db, migrate.DialectPostgres,
		migrate.Plan{Registry: fkReg{widgetsIn(s+".widgets", []string{"id"}, []entity.Index{{Name: "ix", Columns: []string{"title"}}}, note)}},
		migrate.Plan{Registry: fkReg{widgetsIn(s+".widgets", []string{"id"}, []entity.Index{{Name: "ix", Columns: []string{"title", "note"}}, {Columns: []string{"code"}}}, note)}},
	)
	if def := pgIndexDef(t, db, s, "ix"); !strings.Contains(def, "note") {
		t.Fatalf("ix = %q", def)
	}
	if pgIndexDef(t, db, s, "idx_widgets_code") == "" {
		t.Fatal("missing idx_widgets_code")
	}
	genDown(t, db, migrate.DialectPostgres, migs)
	if def := pgIndexDef(t, db, s, "ix"); def == "" || strings.Contains(def, "note") {
		t.Fatalf("ix after down = %q", def)
	}
	if pgIndexDef(t, db, s, "idx_widgets_code") != "" {
		t.Fatal("idx_widgets_code survived rollback")
	}
}

func TestPGQualifiedKeyChange(t *testing.T) {
	t.Run("generate", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		s := otherSchema(t, db)
		migs := genChain(t, db, migrate.DialectPostgres,
			migrate.Plan{Registry: fkReg{widgetsIn(s+".widgets", []string{"id"}, nil)}},
			migrate.Plan{Registry: fkReg{widgetsIn(s+".widgets", []string{"code"}, nil)}},
		)
		if got := pgKeyCols(t, db, s+".widgets"); !slices.Equal(got, []string{"code"}) {
			t.Fatalf("key = %v", got)
		}
		genDown(t, db, migrate.DialectPostgres, migs)
		if got := pgKeyCols(t, db, s+".widgets"); !slices.Equal(got, []string{"id"}) {
			t.Fatalf("key after down = %v", got)
		}
	})
	t.Run("boot", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		s := otherSchema(t, db)
		bootPlan(t, db, "1", widgetsIn(s+".widgets", []string{"id"}, nil))
		bootPlan(t, db, "2", widgetsIn(s+".widgets", []string{"code"}, nil))
		if got := pgKeyCols(t, db, s+".widgets"); !slices.Equal(got, []string{"code"}) {
			t.Fatalf("key after boot = %v", got)
		}
	})
}

func checkPGFKReplaced(t *testing.T, db *sql.DB, reg fkReg, setupSQL ...string) []migrate.SchemaChange {
	t.Helper()
	bootPlan(t, db, "1", reg...)
	fkExec(t, db, setupSQL...)
	changes, err := migrate.DiffSchema(context.Background(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(changes, func(c migrate.SchemaChange) bool { return strings.Contains(c.Summary, "foreign key") }) {
		t.Fatalf("DiffSchema = %+v, want foreign key replaced", changes)
	}
	return changes
}

func TestPGForeignKeyComparesSchema(t *testing.T) {
	t.Run("live key onto another schema", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		s := otherSchema(t, db)
		changes := checkPGFKReplaced(t, db, fkReg{fkParents("parents"), fkKids("kids")},
			`CREATE TABLE `+s+`.parents (id TEXT PRIMARY KEY)`,
			`ALTER TABLE kids DROP CONSTRAINT IF EXISTS kids_parent_id_fkey`,
			`ALTER TABLE kids ADD CONSTRAINT kids_parent_id_fkey FOREIGN KEY (parent_id) REFERENCES `+s+`.parents (id)`)
		fkApply(t, db, changes)
		fkExec(t, db, `INSERT INTO parents (id) VALUES ('p')`, `INSERT INTO kids (id, parent_id) VALUES ('k', 'p')`)
	})
	t.Run("live key onto the search path", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		s := otherSchema(t, db)
		checkPGFKReplaced(t, db, fkReg{fkParents(s + ".parents"), fkKids("kids")},
			`CREATE TABLE parents (id TEXT PRIMARY KEY)`,
			`ALTER TABLE kids DROP CONSTRAINT IF EXISTS kids_parent_id_fkey`,
			`ALTER TABLE kids ADD CONSTRAINT kids_parent_id_fkey FOREIGN KEY (parent_id) REFERENCES parents (id)`)
	})
	t.Run("declared key qualified with the search path", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		var cur string
		if err := db.QueryRow(`SELECT current_schema()`).Scan(&cur); err != nil {
			t.Fatal(err)
		}
		reg := fkReg{fkParents(cur + ".parents"), fkKids("kids")}
		bootPlan(t, db, "1", reg...)
		assertNoDrift(t, db, reg)
	})
	t.Run("qualified child", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		reg := fkReg{fkParents("parents"), fkKids(otherSchema(t, db) + ".kids")}
		bootPlan(t, db, "1", reg...)
		assertNoDrift(t, db, reg)
	})
	t.Run("declared key onto another schema", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectPostgres)
		reg := fkReg{fkParents(otherSchema(t, db) + ".parents"), fkKids("kids")}
		bootPlan(t, db, "1", reg...)
		assertNoDrift(t, db, reg)
	})
}

func TestPGKeyChangeQualifiedChild(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	s := otherSchema(t, db)
	child := entity.Define("rkc", entity.EntityConfig{
		Table: s + ".rkc", Relations: []entity.Relation{entity.BelongsTo("rkp", "rkp", "x", "y")},
		Fields: []schema.Field{{Name: "x", Type: schema.String}, {Name: "y", Type: schema.String}},
	}.WithTimestamps(false))
	bootPlan(t, db, "1", rkParent("a", "b"), child)
	bootPlan(t, db, "2", rkParent("b", "a"), child)
	if _, err := db.Exec(`INSERT INTO ` + s + `.rkc (x, y) VALUES ('9', '9')`); err == nil {
		t.Fatal("child accepted orphan row")
	}
}

func TestSQLiteTableExistsIgnoresCase(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	fkExec(t, db, `CREATE TABLE tasks (id TEXT PRIMARY KEY)`)
	got, err := migrate.TableExistsBulk(context.Background(), db, []string{"Tasks", "main.tasks", "nope"}, migrate.DialectSQLite)
	if err != nil || !got["Tasks"] || !got["main.tasks"] || got["nope"] {
		t.Fatalf("TableExistsBulk = %v, %v", got, err)
	}
	fkExec(t, db, `ATTACH DATABASE ':memory:' AS aux`, `CREATE TABLE aux.gadgets (id TEXT)`)
	got, err = migrate.TableExistsBulk(context.Background(), db, []string{"aux.Gadgets", "gadgets"}, migrate.DialectSQLite)
	if err != nil || !got["aux.Gadgets"] || got["gadgets"] {
		t.Fatalf("TableExistsBulk aux = %v, %v", got, err)
	}
}

func TestPGTableExistsQualified(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	s := otherSchema(t, db)
	fkExec(t, db, `CREATE TABLE `+s+`.tasks (id TEXT PRIMARY KEY)`, `CREATE TABLE here (id TEXT)`)
	got, err := migrate.TableExistsBulk(context.Background(), db, []string{s + ".Tasks", "Here", "tasks"}, migrate.DialectPostgres)
	if err != nil || !got[s+".Tasks"] || !got["Here"] || got["tasks"] {
		t.Fatalf("TableExistsBulk = %v, %v", got, err)
	}
}

func TestSQLiteQualifiedIndexReplaced(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	migs := genChain(t, db, migrate.DialectSQLite,
		migrate.Plan{Registry: fkReg{widgetsIn("main.widgets", []string{"id"}, []entity.Index{{Name: "ix", Columns: []string{"title"}}})}},
		migrate.Plan{Registry: fkReg{widgetsIn("main.widgets", []string{"id"}, []entity.Index{{Name: "ix", Columns: []string{"title", "code"}}})}},
	)
	ixSQL := func() string {
		var ddl string
		if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'index' AND name = 'ix'`).Scan(&ddl); err != nil {
			t.Fatal(err)
		}
		return ddl
	}
	if ddl := ixSQL(); !strings.Contains(ddl, "code") {
		t.Fatalf("ix = %q", ddl)
	}
	genDown(t, db, migrate.DialectSQLite, migs)
	if ddl := ixSQL(); strings.Contains(ddl, "code") {
		t.Fatalf("ix after down = %q", ddl)
	}
}

func TestPGQualifiedPivotIndex(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	s := otherSchema(t, db)
	tags := entity.Define("pgt", keyedOn("pgt", "id"))
	post := func(pivot bool) *entity.Entity {
		cfg := keyedOn("pgp", "id")
		if pivot {
			cfg.Relations = []entity.Relation{entity.ManyToMany("tags", "pgt", s+".pgp_tags", "post_id", "tag_id")}
		}
		return entity.Define("pgp", cfg)
	}
	migs := genChain(t, db, migrate.DialectPostgres, migrate.Plan{Registry: fkReg{tags, post(false)}}, migrate.Plan{Registry: fkReg{tags, post(true)}})
	if pgIndexDef(t, db, s, "idx_pgp_tags_tag_id") == "" {
		t.Fatal("missing idx_pgp_tags_tag_id")
	}
	genDown(t, db, migrate.DialectPostgres, migs)
	if pgIndexDef(t, db, s, "idx_pgp_tags_tag_id") != "" {
		t.Fatal("pivot index survived rollback")
	}
}

func checkSQLiteRebuildQualifiedDiff(t *testing.T, schemaName string, idx []entity.Index) {
	t.Helper()
	db := testdb.Open(t, migrate.DialectSQLite)
	if schemaName != "main" {
		fkExec(t, db, `ATTACH DATABASE ':memory:' AS `+schemaName)
	}
	table := schemaName + ".widgets"
	bootPlan(t, db, "1", widgetsIn(table, []string{"id"}, idx))
	fkExec(t, db, `INSERT INTO `+table+` (id, title, code) VALUES ('w', 't', 'c')`)
	reg := fkReg{widgetsIn(table, []string{"code"}, idx)}
	changes, err := migrate.DiffSchema(context.Background(), db, reg)
	if err != nil {
		t.Fatal(err)
	}
	fkApply(t, db, changes)
	if got := sqliteKeyCols(t, db, schemaName, "widgets"); !slices.Equal(got, []string{"code"}) {
		t.Fatalf("key = %v", got)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM `+table); n != 1 {
		t.Fatalf("rows = %d", n)
	}
	if n := countRows(t, db, `SELECT COUNT(*) FROM `+schemaName+`.sqlite_master WHERE type = 'index' AND name = 'idx_widgets_title'`); n != 1 {
		t.Fatal("index missing after rebuild")
	}
	assertNoDrift(t, db, reg)
}

func TestSQLiteRebuildQualifiedTable(t *testing.T) {
	idx := []entity.Index{{Columns: []string{"title"}}}
	for _, schemaName := range []string{"main", "aux"} {
		t.Run(schemaName+" diff", func(t *testing.T) { checkSQLiteRebuildQualifiedDiff(t, schemaName, idx) })
	}
	t.Run("aux foreign key", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectSQLite)
		fkExec(t, db, `ATTACH DATABASE ':memory:' AS aux`)
		kids := func(key string) *entity.Entity {
			return entity.Define("kids", entity.EntityConfig{
				Table: "aux.kids", PrimaryKey: []string{key},
				Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "parent_id", Type: schema.String, Required: true}},
				Relations: []entity.Relation{entity.BelongsTo("parent", "parents", "parent_id")},
			}.WithTimestamps(false))
		}
		bootPlan(t, db, "1", fkParents("aux.parents"), kids("id"))
		fkExec(t, db, `INSERT INTO aux.parents (id) VALUES ('p')`, `INSERT INTO aux.kids (id, parent_id) VALUES ('k', 'p')`)
		changes, err := migrate.DiffSchema(context.Background(), db, fkReg{fkParents("aux.parents"), kids("parent_id")})
		if err != nil {
			t.Fatal(err)
		}
		fkApply(t, db, changes)
		if n := countRows(t, db, `SELECT COUNT(*) FROM pragma_foreign_key_list('kids', 'aux') WHERE "table" = 'parents'`); n != 1 {
			t.Fatalf("fk count = %d", n)
		}
		if _, err := db.Exec(`INSERT INTO aux.kids (id, parent_id) VALUES ('k2', 'nobody')`); err == nil {
			t.Fatal("orphan row accepted")
		}
	})
	t.Run("main generate", func(t *testing.T) {
		db := testdb.Open(t, migrate.DialectSQLite)
		genChain(t, db, migrate.DialectSQLite,
			migrate.Plan{Registry: fkReg{widgetsIn("main.widgets", []string{"id"}, idx)}},
			migrate.Plan{Registry: fkReg{widgetsIn("main.widgets", []string{"code"}, idx)}},
		)
		if got := sqliteKeyCols(t, db, "main", "widgets"); !slices.Equal(got, []string{"code"}) {
			t.Fatalf("key = %v", got)
		}
	})
}

func TestSQLiteQualifiedPivot(t *testing.T) {
	db := testdb.Open(t, migrate.DialectSQLite)
	fkExec(t, db, `ATTACH DATABASE ':memory:' AS aux`)
	tags := entity.Define("sqt", keyedOn("aux.sqt", "id"))
	postsCfg := keyedOn("aux.sqp", "id")
	postsCfg.Relations = []entity.Relation{entity.ManyToMany("tags", "sqt", "aux.sqp_tags", "post_id", "tag_id")}
	bootPlan(t, db, "1", tags, entity.Define("sqp", postsCfg))
	fkExec(t, db, `INSERT INTO aux.sqt (id) VALUES ('t')`, `INSERT INTO aux.sqp (id) VALUES ('p')`, `INSERT INTO aux.sqp_tags (post_id, tag_id) VALUES ('p', 't')`)
	if _, err := db.Exec(`INSERT INTO aux.sqp_tags (post_id, tag_id) VALUES ('p', 'nobody')`); err == nil {
		t.Fatal("orphan pivot row accepted")
	}
	fkExec(t, db, `DELETE FROM aux.sqp WHERE id = 'p'`)
	if n := countRows(t, db, `SELECT COUNT(*) FROM aux.sqp_tags`); n != 0 {
		t.Fatalf("pivot rows = %d", n)
	}
}

func TestPGQualifiedDropOrder(t *testing.T) {
	db := testdb.Open(t, migrate.DialectPostgres)
	s := otherSchema(t, db)
	child := entity.Define("zc", entity.EntityConfig{
		Table: s + ".zc", PrimaryKey: []string{"id"},
		Fields:    []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "ap_id", Type: schema.String}},
		Relations: []entity.Relation{entity.BelongsTo("ap", "parents", "ap_id")},
	}.WithTimestamps(false))
	migs := genChain(t, db, migrate.DialectPostgres, migrate.Plan{Registry: fkReg{fkParents(s + ".ap"), child}}, migrate.Plan{Registry: fkReg{}})
	genDown(t, db, migrate.DialectPostgres, migs)
	fkExec(t, db, `INSERT INTO `+s+`.ap (id) VALUES ('p')`, `INSERT INTO `+s+`.zc (id, ap_id) VALUES ('c', 'p')`)
}

// ---- Shared table tests ----

var linkFeed = entity.Define("z_feed", linkEntity("replies", "post_id", false).Config)

func checkSharedTable(t *testing.T, d migrate.Dialect, want string, before, after fkReg) {
	t.Helper()
	checkKeptKeys(t, d, want, []fkReg{before, after})
	if up := generated(t, d, after, after); up != "" {
		t.Errorf("same plan generated:\n%s", up)
	}
	diffed, booted := testdb.Open(t, d), testdb.Open(t, d)
	if err := migrate.AutoMigrate(diffed, before); err != nil {
		t.Fatal(err)
	}
	fkApply(t, diffed, mustDiff(t, diffed, after))
	if err := migrate.AutoMigrate(booted, after); err != nil {
		t.Fatal(err)
	}
	for how, db := range map[string]*sql.DB{"DiffSchema": diffed, "boot": booted} {
		if got := keyDefs(t, db, d); got != want {
			t.Errorf("fks after %s:\n%s\nwant:\n%s", how, got, want)
		}
		noDifference(t, db, after)
	}
}

func TestEntitiesOnOneTableShareItsRelations(t *testing.T) {
	const onPosts = "replies FOREIGN KEY (post_id) REFERENCES posts(id)"
	posts, linked := codeEntity("posts", "id"), linkEntity("replies", "post_id", true)
	bare := func(name string) *entity.Entity {
		return entity.Define(name, linkEntity("replies", "post_id", false).Config)
	}
	for name, c := range map[string]struct {
		want  string
		other *entity.Entity
	}{
		"the second's":     {onPosts, bare("a_feed")},
		"the first's":      {onPosts, bare("z_feed")},
		"another action":   {onPosts + " ON DELETE CASCADE", relatedTo(bare("a_feed"), onDelete(entity.BelongsTo("post", "posts", "POST_ID"), entity.OnDeleteCascade))},
		"an owner's":       {"", ownedBy(bare("a_feed"), "Post_ID")},
		"another spelling": {onPosts, onTable(bare("z_feed"), "REPLIES")},
	} {
		one, other := *linked, *c.other
		one.Config.Indices = []entity.Index{{Columns: []string{"post_id"}}}
		other.Config.Indices = one.Config.Indices
		for _, d := range bothDialects {
			t.Run(string(d)+" "+name, func(t *testing.T) {
				checkSharedTable(t, d, c.want, fkReg{posts, relatedTo(&one), relatedTo(&other)}, fkReg{posts, &one, &other})
			})
		}
	}
}

func TestEntitiesOnOneTableShareItsIndexes(t *testing.T) {
	on := func(name string, idx ...entity.Index) *entity.Entity {
		ent := entity.Define(name, linkEntity("replies", "post_id", name == "b").Config)
		ent.Config.Indices = idx
		return ent
	}
	posts := codeEntity("posts", "id")
	named, lower := entity.Index{Name: "by_post", Columns: []string{"post_id"}}, entity.Index{Name: "by_lower", Expression: "lower(id)"}
	for name, after := range map[string]fkReg{
		"the first's":                {on("a", lower), on("b")},
		"the second's":               {on("a"), on("b", lower)},
		"both's":                     {on("a", lower), on("b", lower)},
		"two of one name":            {on("a", named), on("b", entity.Index{Name: "by_post", Columns: []string{"id"}})},
		"one for the relation":       {on("a", named), on("b")},
		"one for the relation, last": {on("a"), on("b", named)},
	} {
		for _, d := range bothDialects {
			t.Run(string(d)+" "+name, func(t *testing.T) {
				checkSharedTable(t, d, "replies FOREIGN KEY (post_id) REFERENCES posts(id)", fkReg{posts, on("a"), on("b")}, append(after, posts))
			})
		}
	}
}

func TestEntityLacksWhatItsTableHas(t *testing.T) {
	linked := linkEntity("replies", "post_id", true)
	linked.Config.Indices = []entity.Index{{Name: "by_post", Columns: []string{"post_id"}}, {Name: "by_lower", Expression: "lower(Post_ID)"}}
	reg := fkReg{codeEntity("posts", "id"), linked, entity.Define("a_feed", keyedOn("replies", "id"))}
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, d migrate.Dialect) {
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Error(err)
		}
		want := migrate.SnapshotFromRegistry(reg, d)
		for range 20 {
			if got := migrate.SnapshotFromRegistry(reg, d); !reflect.DeepEqual(got, want) {
				t.Fatalf("unstable snapshot: %+v vs %+v", got, want)
			}
		}
	})
}

func TestSharedRelationTakesTheEntitysSpelling(t *testing.T) {
	cols := func(names ...string) (out []schema.Field) {
		for _, name := range names {
			out = append(out, schema.Field{Name: name, Type: schema.String, Required: name == "code"})
		}
		return out
	}
	pairs := entity.Define("pairs", entity.EntityConfig{Table: "pairs", PrimaryKey: []string{"id", "code"}, Fields: cols("id", "code")}.WithTimestamps(false))
	links := relatedTo(entity.Define("links", keyedOn("links", "id", cols("x", "y")...)), entity.Relation{Type: entity.RelManyToOne, Name: "pair", Entity: "pairs", ForeignKey: []string{"x", "y"}})
	for _, name := range []string{"a_feed", "z_feed"} {
		reg := fkReg{pairs, links, entity.Define(name, keyedOn("links", "id", cols("X", "Y")...))}
		testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
			if err := migrate.AutoMigrate(db, reg); err != nil {
				t.Fatal(err)
			}
			noDifference(t, db, reg)
		})
	}
}

func TestUnmanagedEntityAddsNothingToItsTable(t *testing.T) {
	view := entity.Define("a_view", linkEntity("replies", "post_id", true).Config)
	view.Config.Unmanaged = true
	view.Config.Indices = []entity.Index{{Name: "by_post", Columns: []string{"post_id"}}}
	reg := fkReg{codeEntity("posts", "id"), linkEntity("replies", "post_id", false)}
	for _, d := range bothDialects {
		if up := generated(t, d, reg, append(reg, view)); up != "" {
			t.Errorf("%s: unmanaged generated:\n%s", d, up)
		}
	}
}

func TestSharedOwnerColumnKeepsItsType(t *testing.T) {
	people := entity.Define("people", entity.EntityConfig{Table: "people", PrimaryKey: []string{"id"}, Fields: []schema.Field{{Name: "id", Type: schema.Int, Required: true}}}.WithTimestamps(false))
	kids := entity.Define("kids", keyedOn("kids", "id", schema.Field{Name: "u_id", Type: schema.Relation}))
	kids.Config.Relations = []entity.Relation{entity.BelongsTo("person", "people", "u_id")}
	feed := entity.Define("feed", relatedTo(kids).Config)
	for _, d := range bothDialects {
		if up := generated(t, d, fkReg{people, ownedBy(kids, "u_id")}, fkReg{people, ownedBy(kids, "u_id"), feed}); up != "" {
			t.Errorf("%s: generated:\n%s", d, up)
		}
	}
}

func TestSharedTableMeetsAKeyChange(t *testing.T) {
	const onCode = "replies FOREIGN KEY (post_id) REFERENCES posts(code)"
	const pivot = "post_tags FOREIGN KEY (post_id) REFERENCES posts(code) ON DELETE CASCADE\npost_tags FOREIGN KEY (tag_id) REFERENCES tags(id) ON DELETE CASCADE"
	named := func(name string, ent *entity.Entity) *entity.Entity { return entity.Define(name, ent.Config) }
	posts := func(key string) fkReg {
		return fkReg{codeEntity("posts", key), named("a_view", codeEntity("posts", key)), named("z_view", codeEntity("posts", key))}
	}
	tags := entity.Define("tags", keyedOn("tags", "id"))
	tagged := func(key string) fkReg {
		reg := append(posts(key), tags)
		reg[2] = relatedTo(reg[2], entity.ManyToMany("tags", "tags", "post_tags", "post_id", "tag_id"))
		return reg
	}
	onto := func(target string) *entity.Entity {
		return relatedTo(linkEntity("replies", "post_id", false), entity.BelongsTo("post", target, "post_id"))
	}
	circle := func(key string) fkReg {
		up := func(name string) *entity.Entity {
			return relatedTo(named(name, withFields(codeEntity("posts", key), schema.Field{Name: "best_id", Type: schema.String})), entity.BelongsTo("best", "replies", "best_id"))
		}
		return fkReg{up("posts"), relatedTo(up("a_view")), onto("a_view"), linkFeed}
	}
	for name, c := range map[string]struct {
		want          string
		before, after fkReg
	}{
		"two referrers on one table": {onCode, append(posts("id"), onto("posts"), linkFeed), append(posts("code"), onto("posts"), linkFeed)},
		"another entity's referrer":  {onCode, append(posts("id"), onto("z_view")), append(posts("code"), onto("z_view"))},
		"a circle":                   {"posts FOREIGN KEY (best_id) REFERENCES replies(id)\n" + onCode, circle("id"), circle("code")},
		"another entity's pivot":     {pivot, tagged("id"), tagged("code")},
	} {
		t.Run(name, func(t *testing.T) { checkSharedTableKeyChange(t, c.want, c.before, c.after) })
	}
}

func checkSharedTableKeyChange(t *testing.T, want string, before, after fkReg) {
	t.Helper()
	checkSharedTable(t, migrate.DialectPostgres, want, before, after)
	db := testdb.Open(t, migrate.DialectPostgres)
	for _, reg := range []fkReg{before, after} {
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
	}
	if got := keyDefs(t, db, migrate.DialectPostgres); got != want {
		t.Errorf("fks after boot:\n%s\nwant:\n%s", got, want)
	}
}

func TestRebuildOfASharedTableIsRefused(t *testing.T) {
	const d = migrate.DialectSQLite
	views := func(ft schema.FieldType, rels ...entity.Relation) fkReg {
		up := schema.Field{Name: "up_id", Type: schema.String}
		return fkReg{entity.Define("a_view", keyedOn("posts", "id", up)), relatedTo(entity.Define("z_view", keyedOn("posts", "id", up, schema.Field{Name: "n", Type: ft})), rels...)}
	}
	kids := linkEntity("kids", "post_id", false)
	tagged := relatedTo(entity.Define("tags", keyedOn("tags", "id")), entity.ManyToMany("posts", "a_view", "post_tags", "tag_id", "post_id"))
	cascades := onDelete(entity.BelongsTo("post", "a_view", "post_id"), entity.OnDeleteCascade)
	for want, after := range map[string]fkReg{
		"CASCADE / SET NULL foreign keys in kids":      append(views(schema.Int), relatedTo(kids, cascades)),
		"CASCADE / SET NULL foreign keys in post_tags": append(views(schema.Int), tagged),
		"foreign keys in posts that reference it":      append(views(schema.Int, entity.BelongsTo("up", "a_view", "up_id")), kids),
	} {
		before := migrate.SnapshotFromRegistry(append(views(schema.String), after[2]), d)
		before.TableDDL = nil
		if up, _, _, err := migrate.GenerateMigration(after, before, d); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("up = %q, %v; want %s", up, err, want)
		}
	}
}

func seedWith(stmt string) func(context.Context, *sql.DB) error {
	return func(ctx context.Context, db *sql.DB) error { _, err := db.ExecContext(ctx, stmt); return err }
}

func TestSeedsRunAfterASharedParent(t *testing.T) {
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		seeding := func(ent *entity.Entity, stmt string) *entity.Entity {
			out := *ent
			out.Config.Seed = seedWith(stmt)
			return &out
		}
		reg := fkReg{
			seeding(entity.Define("a_feed", linkFeed.Config), "INSERT INTO replies (id, post_id) VALUES ('1', 'p')"),
			seeding(codeEntity("posts", "id"), "INSERT INTO posts (id, code) VALUES ('p', 'p')"),
			linkEntity("replies", "post_id", true),
		}
		if err := migrate.AutoMigrate(db, reg); err != nil {
			t.Fatal(err)
		}
		if err := migrate.RunSeeds(t.Context(), db, reg); err != nil {
			t.Error(err)
		}
	})
}

func TestEntitiesSharingATableDiffClean(t *testing.T) {
	shared := func(name string) *entity.Entity {
		cfg := keyedOn("shr", "id", schema.Field{Name: "up_id", Type: schema.String})
		cfg.Relations = []entity.Relation{entity.BelongsTo("up", "shu", "up_id")}
		return entity.Define(name, cfg)
	}
	parent := entity.Define("shu", keyedOn("shu", "id"))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		checkConverges(t, db, fkReg{parent, shared("active_rows"), shared("old_rows")})
	})
}

func TestEntitiesSharingATableChangeItOnce(t *testing.T) {
	sharing := func(name string, columns ...string) *entity.Entity {
		cfg := keyedOn("shb", "id")
		for _, col := range columns {
			cfg.Fields = append(cfg.Fields, schema.Field{Name: col, Type: schema.String})
			if col == "up_id" {
				cfg.Relations = []entity.Relation{entity.BelongsTo("up", "shu", col)}
			}
			if col == "state" {
				cfg.Indices = []entity.Index{{Columns: []string{col}, Unique: true}}
			}
		}
		return entity.Define(name, cfg)
	}
	parent := entity.Define("shu", keyedOn("shu", "id"))
	testdb.ForEachDialect(t, func(t *testing.T, db *sql.DB, _ migrate.Dialect) {
		was := fkReg{parent, sharing("open_rows", "note"), sharing("shut_rows", "note")}
		for _, cols := range [][]string{{"note", "state"}, {"note", "state", "up_id"}, {"state", "up_id"}} {
			checkConverges(t, db, was)
			was = fkReg{parent, sharing("open_rows", cols...), sharing("shut_rows", cols...)}
			applyDiff(t, db, was)
			checkConverges(t, db, was)
		}
	})
}

// ---- Default-schema spelling & folded table tests ----

func defaultSchemaOf(d migrate.Dialect) string {
	if d == migrate.DialectPostgres {
		return "public"
	}
	return "main"
}

func spelledEntity(table string) *entity.Entity { return spelledWith(table, nil) }

func spelledWith(table string, edit func(*entity.EntityConfig)) *entity.Entity {
	cfg := entity.EntityConfig{
		Table: table, PrimaryKey: []string{"id"},
		Fields:  []schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "code", Type: schema.String, Unique: true}},
		Indices: []entity.Index{{Columns: []string{"code", "id"}}},
	}
	if edit != nil {
		edit(&cfg)
	}
	return entity.Define("ixt", cfg.WithTimestamps(false))
}

func snapAfter(t *testing.T, d migrate.Dialect, table string) migrate.SchemaSnapshot {
	t.Helper()
	_, _, snap, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{spelledEntity(table)}}, migrate.SchemaSnapshot{}, d)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func TestQualifyingTableIsNoChange(t *testing.T) {
	for _, d := range bothDialects {
		q := defaultSchemaOf(d) + ".ixt"
		for _, steps := range [][2]string{{"ixt", q}, {q, "ixt"}} {
			up, _, next, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{spelledEntity(steps[1])}}, snapAfter(t, d, steps[0]), d)
			if err != nil || up != "" {
				t.Fatalf("%s %s→%s: %v\n%s", d, steps[0], steps[1], err, up)
			}
			if _, ok := next.Tables[steps[1]]; !ok {
				t.Fatalf("%s %s→%s: next tables = %v", d, steps[0], steps[1], next.Tables)
			}
		}
	}
}

func checkQualifyingTableDiffs(t *testing.T, d migrate.Dialect) {
	t.Helper()
	q := defaultSchemaOf(d) + ".ixt"
	ent := spelledWith(q, func(c *entity.EntityConfig) {
		c.Fields = append(c.Fields, schema.Field{Name: "note", Type: schema.String})
	})
	up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{ent}}, snapAfter(t, d, "ixt"), d)
	if err != nil || !strings.Contains(up, "ADD COLUMN note") || strings.Contains(up, "INDEX") || strings.Contains(up, "DROP") {
		t.Fatalf("%s add col with respell: %v\n%s", d, err, up)
	}
	rekeyed := spelledWith(q, func(c *entity.EntityConfig) { c.PrimaryKey = []string{"id", "code"} })
	cleared := spelledWith(q, func(c *entity.EntityConfig) { c.Fields[1].Unique = false })
	legacy := snapAfter(t, d, "ixt")
	legacy.UniqueColumns = nil
	noDDL := snapAfter(t, d, "ixt")
	noDDL.TableDDL = nil
	for _, step := range []struct {
		name string
		ent  *entity.Entity
		prev migrate.SchemaSnapshot
	}{
		{"key change", rekeyed, snapAfter(t, d, "ixt")},
		{"unique cleared", cleared, snapAfter(t, d, "ixt")},
		{"unique cleared, legacy snapshot", cleared, legacy},
		{"unique cleared, no CREATE TABLE text", cleared, noDDL},
	} {
		if up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{step.ent}}, step.prev, d); err != nil || up == "" {
			t.Fatalf("%s %s: %v, up=%q", d, step.name, err, up)
		}
	}
}

func TestQualifyingTableKeepsDiffing(t *testing.T) {
	for _, d := range bothDialects {
		checkQualifyingTableDiffs(t, d)
	}
}

func TestOtherSchemaIsAnotherTable(t *testing.T) {
	for _, d := range bothDialects {
		up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{spelledEntity("archive.ixt")}}, snapAfter(t, d, "ixt"), d)
		if err != nil || !strings.Contains(up, "DROP TABLE IF EXISTS ixt") || !strings.Contains(up, "CREATE TABLE IF NOT EXISTS archive.ixt") {
			t.Fatalf("%s move schema: %v\n%s", d, err, up)
		}
	}
}

func TestQualifyingThroughIsNoChange(t *testing.T) {
	plan := func(through string) migrate.Plan {
		tags := entity.Define("tags", entity.EntityConfig{Table: "tags", Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}}}.WithTimestamps(false))
		posts := entity.Define("posts", entity.EntityConfig{
			Table:     "posts",
			Fields:    []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}},
			Relations: []entity.Relation{{Name: "tags", Type: entity.RelManyToMany, Entity: "tags", Through: through, LocalKey: "post_id", ForeignKeyTarget: "tag_id"}},
		}.WithTimestamps(false))
		return migrate.Plan{Registry: fkReg{posts, tags}}
	}
	for _, d := range bothDialects {
		_, _, prev, err := migrate.GeneratePlan(plan("posts_tags"), migrate.SchemaSnapshot{}, d)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := prev.Tables["posts_tags"]; !ok {
			t.Fatalf("%s pivot missing: %v", d, prev.Tables)
		}
		if up, _, _, err := migrate.GeneratePlan(plan(defaultSchemaOf(d)+".posts_tags"), prev, d); err != nil || up != "" {
			t.Fatalf("%s respell through: %v\n%s", d, err, up)
		}
	}
}

func TestNamedSpellingKeepsItsRecords(t *testing.T) {
	for _, d := range bothDialects {
		reader := entity.Define("ixtreader", entity.EntityConfig{
			Table: defaultSchemaOf(d) + ".ixt", Unmanaged: true, PrimaryKey: []string{"id"},
			Fields: []schema.Field{{Name: "id", Type: schema.String, Required: true}},
		}.WithTimestamps(false))
		if up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{spelledEntity("ixt"), reader}}, snapAfter(t, d, "ixt"), d); err != nil || up != "" {
			t.Fatalf("%s unmanaged reader: %v\n%s", d, err, up)
		}
	}
}

func TestExactSpellingRecordWins(t *testing.T) {
	for _, d := range bothDialects {
		q := defaultSchemaOf(d) + ".ixt"
		for _, pair := range [][2]string{{q, "ixt"}, {"ixt", q}} {
			checkExactSpellingRecord(t, d, pair[0], pair[1])
		}
	}
}

func checkExactSpellingRecord(t *testing.T, d migrate.Dialect, exact, other string) {
	t.Helper()
	prev := snapAfter(t, d, exact)
	prev.Tables[other] = snapAfter(t, d, other).Tables[other]
	prev.Tables[other]["old"] = "TEXT"
	for range 20 {
		if up, _, _, err := migrate.GeneratePlan(migrate.Plan{Registry: fkReg{spelledEntity(exact)}}, prev, d); err != nil || up != "" {
			t.Fatalf("%s %s beside %s: %v\n%s", d, exact, other, err, up)
		}
	}
}

func TestPGQuotedMixedCaseTableNotOurs(t *testing.T) {
	mixed := func(extra ...schema.Field) *entity.Entity {
		return entity.Define("mixed", entity.EntityConfig{
			Table: "MixedAccount", PrimaryKey: []string{"id"},
			Fields: append([]schema.Field{{Name: "id", Type: schema.String, Required: true}, {Name: "name", Type: schema.String}}, extra...),
		}.WithTimestamps(false))
	}
	db := testdb.Open(t, migrate.DialectPostgres)
	fkExec(t, db,
		`CREATE TABLE hand_ref (id TEXT PRIMARY KEY)`,
		`CREATE TABLE "MixedAccount" (code TEXT PRIMARY KEY, ref TEXT REFERENCES hand_ref (id), extra TEXT)`,
		`CREATE TABLE "OnlyQuoted" (id TEXT)`,
	)
	bootPlan(t, db, "1", mixed())
	bootPlan(t, db, "2", mixed())
	fkExec(t, db, `INSERT INTO mixedaccount (id, name) VALUES ('a', 'x')`)
	if n := countRows(t, db, `SELECT count(*) FROM "MixedAccount"`); n != 0 {
		t.Fatalf("hand-made table rows = %d", n)
	}
	assertNoDrift(t, db, fkReg{mixed()})
	bootPlan(t, db, "3", mixed(schema.Field{Name: "extra", Type: schema.String}))
	fkExec(t, db, `UPDATE mixedaccount SET extra = 'y'`)
	exists, err := migrate.TableExistsBulk(context.Background(), db, []string{"OnlyQuoted"}, migrate.DialectPostgres)
	if err != nil || exists["OnlyQuoted"] {
		t.Fatalf("TableExistsBulk OnlyQuoted = %v, %v", exists, err)
	}
}
