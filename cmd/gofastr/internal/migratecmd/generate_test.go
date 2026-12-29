package migratecmd

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework"
	fwmigrate "github.com/DonaldMurillo/gofastr/framework/migrate"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func destructiveDrops(content string) []string { return framework.DestructiveDrops(content) }

func genSpec(t *testing.T, entities string) string {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	spec := filepath.Join(dir, "gofastr.yml")
	clitest.WriteTestFile(t, spec, "app:\n  name: testapp\nentities:\n"+entities)
	return spec
}

func runGenerate(t *testing.T, args ...string) string {
	t.Helper()
	code, out := runMigrateOut(t, args...)
	if code != -1 {
		t.Fatalf("generate exited %d: %s\n%s", code, strings.Join(args, " "), out)
	}
	return out
}

func migrateUp(t *testing.T, dbURL string) (string, int) {
	t.Helper()
	code, out := runMigrateOut(t, "up", dbURL)
	return out, code
}

func documentedRebuild(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile("../../../../framework/docs/content/migrations.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, found := strings.Cut(string(doc), "   -- +migrate Version 7\n")
	text, _, closed := strings.Cut(text, "   ```")
	if !found || !closed {
		t.Fatal("migrations.md shows no version 7")
	}
	return "-- +migrate Version 2\n" + strings.ReplaceAll("\n"+text, "\n   ", "\n")
}

func openWithPosts(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		"INSERT INTO posts (id, title, views, created_at) VALUES ('p', 'a', '3', '2026-01-02')",
		"INSERT INTO replies (id, post_id) VALUES ('r', 'p')",
		"CREATE VIEW popular AS SELECT id FROM posts WHERE views > 2",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

//gofastr:test-reads /framework/docs/content/migrations.md
func TestGenerateGoesOnAfterAMigrationByHand(t *testing.T) {
	rebuild, dir := documentedRebuild(t), t.TempDir()
	clitest.CovT_chdir(t, dir)
	spec, path := filepath.Join(dir, "gofastr.yml"), filepath.Join(dir, "app.db")
	declare := func(views, more string) {
		clitest.WriteTestFile(t, spec, "app:\n  name: testapp\nentities:\n"+
			"  - name: posts\n    fields:\n      - name: title\n        type: string\n      - name: views\n        type: "+views+"\n"+more+
			"  - name: replies\n    fields:\n      - name: post_id\n        type: relation\n        to: posts\n")
	}
	up := func() {
		t.Helper()
		if out, code := migrateUp(t, "--db-url="+path); code != -1 {
			t.Fatalf("migrate up exited %d:\n%s", code, out)
		}
	}
	declare("string", "")
	runGenerate(t, "generate", "init", "--from="+spec)
	up()
	db := openWithPosts(t, path)

	declare("int", "")
	code, refusal := clitest.CovT_capUsage(t, func() { RunMigrate([]string{"generate", "views", "--from=" + spec}) })
	if code != 1 || !strings.Contains(refusal, "--by-hand=posts") {
		t.Fatalf("exit %d; want refusal naming --by-hand=posts:\n%s", code, refusal)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, "migrations", "0002_views.sql"), rebuild)
	if out := runGenerate(t, "generate", "views", "--from="+spec, "--by-hand=posts"); !strings.Contains(out, "made by hand: posts") {
		t.Fatalf("output missing recorded notice:\n%s", out)
	}
	declare("int", "      - name: slug\n        type: string\n")
	runGenerate(t, "generate", "slug", "--from="+spec)
	up()
	if body, err := os.ReadFile(filepath.Join(dir, "migrations", "0003_slug.sql")); err != nil || !strings.Contains(string(body), "ADD COLUMN slug") || strings.Contains(string(body), "__rebuild") {
		t.Errorf("unexpected 0003_slug.sql (%v):\n%s", err, body)
	}
	reg, _, ok := loadGeneratePlan(migrateGenOptions{from: spec}, framework.DialectSQLite)
	if !ok {
		t.Fatal("no plan")
	}
	if left, err := fwmigrate.DiffSchema(t.Context(), db, reg); err != nil || len(left) != 0 {
		t.Errorf("database differs: %v, %v", left, err)
	}
	var kept string
	if err := db.QueryRow("SELECT title || views || date(created_at) || (SELECT id FROM popular) || (SELECT post_id FROM replies) FROM posts").Scan(&kept); err != nil || kept != "a32026-01-02pp" {
		t.Errorf("rows after rebuild = %q, %v", kept, err)
	}
}

func TestGenerateWarnsOnDropTableAndDropColumn(t *testing.T) {
	spec := genSpec(t, "  - name: posts\n    fields:\n      - name: title\n        type: string\n      - name: count\n        type: int\n  - name: tags\n    fields:\n      - name: label\n        type: string\n")
	runGenerate(t, "generate", "init", "--from="+spec)

	clitest.WriteTestFile(t, spec, "app:\n  name: testapp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	out := runGenerate(t, "generate", "trim", "--from="+spec)
	if !strings.Contains(out, "Warning") && !strings.Contains(out, "⚠") {
		t.Fatalf("no warning for destructive output:\n%s", out)
	}
	for _, want := range []string{"tags", "count", "DROP TABLE", "DROP COLUMN"} {
		if !strings.Contains(out, want) {
			t.Fatalf("warning missing %q:\n%s", want, out)
		}
	}
}

func TestGenerateQuietWhenNothingDropped(t *testing.T) {
	spec := genSpec(t, "  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	runGenerate(t, "generate", "init", "--from="+spec)

	clitest.WriteTestFile(t, spec, "app:\n  name: testapp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n      - name: count\n        type: int\n        default: 0\n")
	out := runGenerate(t, "generate", "grow", "--from="+spec)
	if strings.Contains(out, "DROP TABLE") || strings.Contains(out, "DROP COLUMN") {
		t.Fatalf("additive change warned about drops:\n%s", out)
	}
	migs, err := filepath.Glob(filepath.Join(".", "migrations", "*.sql"))
	if err != nil || len(migs) == 0 {
		t.Fatalf("no migrations written: %v", err)
	}
	if body, err := os.ReadFile(migs[len(migs)-1]); err != nil || !strings.Contains(string(body), "-- +migrate Down") {
		t.Fatalf("additive migration missing Down (%v):\n%s", err, body)
	}
}

func TestDestructiveDropsIgnoresLiterals(t *testing.T) {
	file := "-- +migrate Version 1\n-- +migrate Name m\n-- +migrate Up\n" +
		"ALTER TABLE posts ADD COLUMN note TEXT DEFAULT 'DROP TABLE victims;';\n" +
		"-- +migrate Down\nALTER TABLE posts DROP COLUMN note;\n"
	if drops := destructiveDrops(file); len(drops) != 0 {
		t.Fatalf("string literal counted as drop: %v", drops)
	}
	destructive := "-- +migrate Up\nDROP TABLE IF EXISTS \"tags\";\nALTER TABLE \"posts\" DROP COLUMN \"count\";\n" +
		"DROP TABLE archive.posts;\nALTER TABLE archive.posts DROP COLUMN \"order\";\n"
	want := []string{"DROP TABLE tags", "DROP COLUMN posts.count", "DROP TABLE archive.posts", "DROP COLUMN archive.posts.order"}
	if got := destructiveDrops(destructive); !slices.Equal(got, want) {
		t.Fatalf("destructiveDrops = %v, want %v", got, want)
	}
	if drops := destructiveDrops("-- +migrate Up\nSELECT 1;\n-- +migrate Down\nDROP TABLE tags;\n"); len(drops) != 0 {
		t.Fatalf("Down drop counted as destructive: %v", drops)
	}
}

func TestDestructiveDropsAfterComments(t *testing.T) {
	for _, prefix := range []string{"-- review this change\n", "/* review */ ", "/* outer /* inner */ outer */\n"} {
		file := "-- +migrate Up\n" + prefix + "DROP TABLE tags;\nALTER /* change */ TABLE posts DROP /* loss */ COLUMN title;\n"
		if got := strings.Join(destructiveDrops(file), ","); got != "DROP TABLE tags,DROP COLUMN posts.title" {
			t.Errorf("prefix %q: drops = %s", prefix, got)
		}
	}
}

func TestDestructiveDropsIgnoresRoutineBodies(t *testing.T) {
	for _, quote := range []string{"$$", "$body$"} {
		file := "-- +migrate Up\nCREATE FUNCTION f() RETURNS void AS " + quote + "\nBEGIN\nPERFORM 1;\nDROP TABLE secret;\nEND;\n" + quote + " LANGUAGE plpgsql;\nDROP TABLE tags;\n"
		if got := strings.Join(destructiveDrops(file), ","); got != "DROP TABLE tags" {
			t.Errorf("quote %s: drops = %s", quote, got)
		}
	}
}

func TestDestructiveDropsReadsRebuildNote(t *testing.T) {
	file := "-- +migrate Up\n" +
		"-- DROP COLUMN posts.slug by table rebuild: SQLite cannot drop it in place\n" +
		"-- DROP COLUMN archive.posts.\"order\" by table rebuild: SQLite cannot drop it in place\n" +
		"CREATE TEMP TABLE gofastr_rebuild_guard (n INTEGER);\nDROP TABLE gofastr_rebuild_guard;\n" +
		"CREATE TABLE posts__rebuild (id TEXT);\nDROP TABLE posts;\n" +
		"ALTER TABLE posts ADD COLUMN note TEXT DEFAULT '\n-- DROP COLUMN posts.fake by table rebuild\n';\n" +
		"-- +migrate Down\n-- DROP COLUMN posts.down by table rebuild\n"
	if got, want := strings.Join(destructiveDrops(file), ","), "DROP COLUMN posts.slug,DROP COLUMN archive.posts.order,DROP TABLE posts"; got != want {
		t.Fatalf("destructiveDrops = %q, want %q", got, want)
	}
}

func TestMigrateGenerateRefusesUnknownDriver(t *testing.T) {
	spec := genSpec(t, "  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	dir := filepath.Dir(spec)
	for _, flag := range []string{"--db=mysql", "--driver=postgress", "--db=oracle"} {
		if code, _ := runMigrateOut(t, "generate", "init", "--from="+spec, flag); code != 2 {
			t.Errorf("migrate generate %s exited %d, want 2", flag, code)
		}
		if _, err := os.Stat(filepath.Join(dir, "migrations")); !os.IsNotExist(err) {
			t.Fatalf("migrate generate %s wrote migrations/", flag)
		}
	}
	for _, driver := range []string{"sqlite", "sqlite3", "postgres", "postgresql", "pgx"} {
		if _, err := generateDialect(driver); err != nil {
			t.Errorf("generateDialect(%q): %v", driver, err)
		}
	}
}

func TestMigrateRefusesDriverWithoutDialect(t *testing.T) {
	covT_migrationsDir(t)
	if _, _, err := resolveMigrateTarget([]string{"--db=mysql", "--db-url=mysql://x"}); err == nil || !strings.Contains(err.Error(), "SQLite and Postgres") {
		t.Fatalf("resolveMigrateTarget(--db=mysql) = %v", err)
	}
	for _, d := range []string{"--db=sqlite", "--db=postgres"} {
		if _, _, err := resolveMigrateTarget([]string{d, "--db-url=x"}); err != nil {
			t.Errorf("resolveMigrateTarget(%s) = %v", d, err)
		}
	}
}

func checkInvalidEntityDefault(t *testing.T, value string) {
	t.Helper()
	const valid = "app:\n  name: testapp\nentities:\n  - name: posts\n    fields:\n      - name: count\n        type: int\n        min: 0\n"
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	spec := filepath.Join(dir, "gofastr.yml")
	clitest.WriteTestFile(t, spec, valid)
	runGenerate(t, "generate", "init", "--from="+spec)
	snapshotPath := filepath.Join(dir, "migrations", "schema.snapshot.json")
	before, err := os.ReadFile(snapshotPath)
	if err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, spec, valid+"        default: "+value+"\n")
	if code, output := runMigrateOut(t, "generate", "bad", "--from="+spec); code != 1 || !strings.Contains(output, "posts") {
		t.Errorf("invalid default %q: exit=%d out=%s", value, code, output)
	}
	if after, err := os.ReadFile(snapshotPath); err != nil || !bytes.Equal(before, after) {
		t.Errorf("invalid schema changed snapshot: %v", err)
	}
	if files, err := filepath.Glob(filepath.Join(dir, "migrations", "*.sql")); err != nil || len(files) != 1 {
		t.Errorf("invalid schema wrote migration: %v, %v", files, err)
	}
}

func TestGenerateRejectsInvalidEntities(t *testing.T) {
	for _, value := range []string{"abc", "-5"} {
		t.Run(value, func(t *testing.T) { checkInvalidEntityDefault(t, value) })
	}
}

func TestMigrateGenerateFollowsTheSpecDriver(t *testing.T) {
	const entities = "entities:\n  - name: posts\n    fields:\n      - name: live\n        type: bool\n        default: true\n      - name: at\n        type: datetime\n"
	for name, tc := range map[string]struct {
		db       string
		flags    []string
		postgres bool
	}{
		"driver postgres":         {db: "  db:\n    driver: postgres\n    url: postgres://u@localhost/app\n", postgres: true},
		"driver postgresql":       {db: "  db:\n    driver: postgresql\n    url: postgres://u@localhost/app\n", postgres: true},
		"postgres url, no driver": {db: "  db:\n    url: postgresql://u@localhost/app\n", postgres: true},
		"driver sqlite":           {db: "  db:\n    driver: sqlite\n    url: file:app.db\n"},
		"no db section":           {},
		"flag wins over the spec": {db: "  db:\n    driver: postgres\n    url: postgres://u@localhost/app\n", flags: []string{"--db=sqlite"}},
		"flag wins, to postgres":  {db: "  db:\n    driver: sqlite\n    url: file:app.db\n", flags: []string{"--driver=postgres"}, postgres: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			clitest.CovT_chdir(t, dir)
			spec := filepath.Join(dir, "gofastr.yml")
			clitest.WriteTestFile(t, spec, "app:\n  name: testapp\n"+tc.db+entities)
			runGenerate(t, append([]string{"generate", "init", "--from=" + spec}, tc.flags...)...)
			body, err := os.ReadFile(filepath.Join(dir, "migrations", "0001_init.sql"))
			if err != nil {
				t.Fatal(err)
			}
			sqlite := strings.Contains(string(body), "DATETIME") || strings.Contains(string(body), "DEFAULT 1")
			if sqlite == tc.postgres {
				t.Fatalf("want postgres=%v, got:\n%s", tc.postgres, body)
			}
		})
	}
}

func TestMigrateGenerateRefusesSpecDriverWithoutDialect(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	spec := filepath.Join(dir, "gofastr.yml")
	clitest.WriteTestFile(t, spec, "app:\n  name: testapp\n  db:\n    driver: mysql\n    url: mysql://u@localhost/app\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	if code, out := runMigrateOut(t, "generate", "init", "--from="+spec); code != 1 {
		t.Fatalf("exit=%d, want 1:\n%s", code, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "migrations")); !os.IsNotExist(err) {
		t.Fatal("wrote migrations/ before refusing")
	}
}

func TestGenerateSQLiteColumnDropApplies(t *testing.T) {
	const base = "  - name: authors\n    fields:\n      - name: name\n        type: string\n" +
		"  - name: posts\n    fields:\n      - name: title\n        type: string\n"
	for name, tc := range map[string]struct{ column, field string }{
		"plain":    {"views", "      - name: views\n        type: int\n"},
		"unique":   {"slug", "      - name: slug\n        type: string\n        unique: true\n"},
		"relation": {"author_id", "      - name: author_id\n        type: relation\n        to: authors\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			clitest.CovT_chdir(t, dir)
			spec, dbURL := filepath.Join(dir, "gofastr.yml"), "--db-url="+filepath.Join(dir, "app.db")
			clitest.WriteTestFile(t, spec, "app:\n  name: testapp\nentities:\n"+base+tc.field)
			runGenerate(t, "generate", "init", "--from="+spec)
			if out, code := migrateUp(t, dbURL); code != -1 {
				t.Fatalf("first up exited %d:\n%s", code, out)
			}
			clitest.WriteTestFile(t, spec, "app:\n  name: testapp\nentities:\n"+base)
			warned := runGenerate(t, "generate", "trim", "--from="+spec)
			body, err := os.ReadFile(filepath.Join(dir, "migrations", "0002_trim.sql"))
			if err != nil {
				t.Fatal(err)
			}
			if want := "DROP COLUMN posts." + tc.column; !strings.Contains(warned, want) {
				t.Errorf("warning missing %q:\n%s\n%s", want, warned, body)
			}
			if out, code := migrateUp(t, dbURL); code != -1 {
				t.Fatalf("second up exited %d:\n%s\n%s", code, out, body)
			}
		})
	}
}

func TestRunMigrateGenerateNoDownNote(t *testing.T) {
	spec := genSpec(t, "  - name: posts\n    table: posts\n    fields:\n      - name: title\n        type: string\n")
	clitest.CovT_capStdout(t, func() { runMigrateGenerate([]string{"create", "--from=" + spec, "--driver=postgres"}) })
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(spec), "migrations", "0001_*.sql")); len(matches) == 0 {
		t.Fatal("no migration generated")
	}
}
