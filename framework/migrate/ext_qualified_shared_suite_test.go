package migrate_test

import (
	"context"
	"database/sql"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/internal/testdb"
	"github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
)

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
