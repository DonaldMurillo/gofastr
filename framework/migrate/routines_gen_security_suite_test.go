package migrate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/DATA-DOG/go-sqlmock"
	coremig "github.com/DonaldMurillo/gofastr/core/migrate"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// ---- Shared helpers for routines, file generation & security tests ----

func blogReg(extraField *schema.Field) testReg {
	fields := []schema.Field{{Name: "id", Type: schema.String}, {Name: "title", Type: schema.String}}
	if extraField != nil {
		fields = append(fields, *extraField)
	}
	return testReg{
		"posts":   rawEnt("posts", "posts", fields, nil, "id"),
		"authors": rawEnt("authors", "authors", []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}}, nil, "id"),
	}
}

func widgetsTypeReg(t *testing.T) testReg {
	t.Helper()
	var decl entity.EntityDeclaration
	if err := json.Unmarshal([]byte(`{"name":"widgets","table":"widgets","fields":[{"name":"id","type":"string"},{"name":"count","type":"text"}]}`), &decl); err != nil {
		t.Fatal(err)
	}
	cfg, err := decl.Config()
	if err != nil {
		t.Fatal(err)
	}
	e := &entity.Entity{Config: cfg}
	e.Config.PrimaryKey = []string{"id"}
	return testReg{"widgets": e}
}

func liveTypeOf(t *testing.T, db *sql.DB, table, col string) string {
	t.Helper()
	live, err := ReadLiveColumnsSQLite(context.Background(), db, table)
	if err != nil {
		t.Fatalf("read live columns: %v", err)
	}
	typ, ok := live[col]
	if !ok {
		t.Fatalf("column %s vanished from %s", col, table)
	}
	return typ
}

func defaultTestReg(def string) testReg {
	return testReg{"notes": rawEnt("notes", "notes", []schema.Field{{Name: "id", Type: schema.String}, {Name: "note", Type: schema.String, Default: def}}, nil, "id")}
}

func readGeneratedFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func generateFileWithDefault(t *testing.T, def string) string {
	t.Helper()
	path, err := GenerateMigrationFile(Plan{Registry: defaultTestReg(def)}, "multiline_default", MigrationFileOptions{MigrationsDir: t.TempDir(), Dialect: DialectSQLite})
	if err != nil || path == "" {
		t.Fatalf("generate = (%q, %v)", path, err)
	}
	return readGeneratedFile(t, path)
}

type stringerDefault string

func (s stringerDefault) String() string { return string(s) }

func isSingleQuotedLiteral(s string) bool {
	if len(s) < 2 || s[0] != '\'' || s[len(s)-1] != '\'' {
		return false
	}
	inner := s[1 : len(s)-1]
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\'' {
			continue
		}
		if i+1 >= len(inner) || inner[i+1] != '\'' {
			return false
		}
		i++
	}
	return true
}

func splitMigrationSections(content string) (up, down string, err error) {
	i := strings.Index(content, "-- +migrate Up\n")
	if i < 0 {
		return "", "", errors.New("no Up directive")
	}
	rest := content[i+len("-- +migrate Up\n"):]
	if j := strings.Index(rest, "-- +migrate Down\n"); j >= 0 {
		return rest[:j], rest[j+len("-- +migrate Down\n"):], nil
	}
	return rest, "", nil
}

func makeFS(files map[string]string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for k, v := range files {
		fsys[k] = &fstest.MapFile{Data: []byte(v)}
	}
	return fsys
}

// ---- RoutinesFS, dialect scoping & ledger tests ----

func TestRoutinesFS_PlainFileIsUpWhenDialectUnset(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"db/routines/foo.sql": "CREATE VIEW foo AS SELECT 1"}), "db/routines")
	if err != nil || len(got) != 1 || got[0].Name != "foo" || got[0].Up != "CREATE VIEW foo AS SELECT 1" || got[0].Down != "" || got[0].Dialect != "" {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_DownFilePopulatesDown(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "CREATE VIEW foo AS SELECT 1", "r/foo.down.sql": "DROP VIEW foo"}), "r")
	if err != nil || got[0].Down != "DROP VIEW foo" {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_PgSuffixSetsDialect(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.pg.sql": "CREATE OR REPLACE FUNCTION foo() RETURNS int AS $$ SELECT 1 $$ LANGUAGE sql"}), "r")
	if err != nil || got[0].Dialect != DialectPostgres || !strings.Contains(got[0].Up, "CREATE OR REPLACE FUNCTION foo") {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_SqliteSuffixSetsDialect(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.sqlite.sql": "CREATE TRIGGER foo AFTER INSERT ON t BEGIN SELECT 1; END"}), "r")
	if err != nil || got[0].Dialect != DialectSQLite {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestRoutinesFS_RejectsPlainAndDialectCollision(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "CREATE VIEW foo AS SELECT 1", "r/foo.pg.sql": "SELECT 1"}), "r"); err == nil || !strings.Contains(err.Error(), "foo") {
		t.Fatalf("got %v, want collision error naming foo", err)
	}
}

func TestRoutinesFS_RejectsTwoDialectsForSameName(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.pg.sql": "SELECT 1", "r/foo.sqlite.sql": "SELECT 2"}), "r"); err == nil {
		t.Fatal("expected error for two-dialect Up")
	}
}

func TestRoutinesFS_RejectsEmptyFile(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "   \n\t  "}), "r"); err == nil {
		t.Fatal("expected error for whitespace-only Up")
	}
}

func TestRoutinesFS_RejectsEmptyDir(t *testing.T) {
	if _, err := RoutinesFS(fstest.MapFS{}, "r"); err == nil {
		t.Fatal("expected error for empty dir")
	}
}

func TestRoutinesFS_RejectsMissingDir(t *testing.T) {
	if _, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "SELECT 1"}), "nope"); err == nil {
		t.Fatal("expected error for missing dir")
	}
}

func TestRoutinesFS_DeterministicSortedOrder(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/zeta.sql": "CREATE VIEW zeta AS SELECT 1", "r/alpha.sql": "CREATE VIEW alpha AS SELECT 1", "r/mid.sql": "CREATE VIEW mid AS SELECT 1"}), "r")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{got[0].Name, got[1].Name, got[2].Name}
	if !slices.Equal(names, []string{"alpha", "mid", "zeta"}) {
		t.Fatalf("got %v, want [alpha mid zeta]", names)
	}
}

func TestRoutinesFS_TrimsSurroundingWhitespace(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{"r/foo.sql": "\n\nCREATE VIEW foo AS SELECT 1;\n\n"}), "r")
	if err != nil || got[0].Up != "CREATE VIEW foo AS SELECT 1;" {
		t.Fatalf("Up=%q err=%v", got[0].Up, err)
	}
}

func TestRoutinesFS_IgnoresUnrelatedFiles(t *testing.T) {
	got, err := RoutinesFS(makeFS(map[string]string{
		"r/foo.sql": "CREATE VIEW foo AS SELECT 1", "r/README.md": "notes",
		"r/.hidden": "nope", "r/sub/bar.sql": "CREATE VIEW bar AS SELECT 1", "r/foo.down.sql": "DROP VIEW foo",
	}), "r")
	if err != nil || len(got) != 1 || got[0].Name != "foo" {
		t.Fatalf("RoutinesFS = %+v, %v", got, err)
	}
}

func TestAutoMigratePlan_SkipsRoutinesForOtherDialect(t *testing.T) {
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{
		{Name: "should_skip", Up: "CREATE VIEW should_skip AS SELECT 1", Dialect: DialectPostgres},
		{Name: "should_run", Up: "CREATE VIEW should_run AS SELECT 1"},
	}}
	if err := AutoMigratePlanContext(context.Background(), db, plan); err != nil {
		t.Fatal(err)
	}
	if !sqliteHasObject(t, db, "should_run") || sqliteHasObject(t, db, "should_skip") {
		t.Fatal("routine dialect filtering failed")
	}
}

func TestAutoMigratePlan_SkipsAndLogsDialect(t *testing.T) {
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{
		{Name: "pg_only", Up: "CREATE VIEW pg_only AS SELECT 1", Dialect: DialectPostgres},
		{Name: "any_db", Up: "CREATE VIEW any_db AS SELECT 1"},
	}}
	logs := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(context.Background(), db, plan); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	for _, want := range []string{"pg_only", "postgres", "sqlite"} {
		if !strings.Contains(out, want) {
			t.Fatalf("skip log missing %q:\n%s", want, out)
		}
	}
}

func TestLedger_TableCreatedOnSQLite(t *testing.T) {
	db := openMigrateSQLite(t)
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Routines: []Routine{{Name: "f", Up: "CREATE VIEW f AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	if !sqliteHasObject(t, db, "gofastr_routines") {
		t.Fatal("ledger table not created")
	}
}

func TestLedger_UpsertsRowAndReportsMatching(t *testing.T) {
	db := openMigrateSQLite(t)
	ctx := context.Background()
	plan := Plan{Routines: []Routine{{Name: "f", Up: "DROP VIEW IF EXISTS f;\nCREATE VIEW f AS SELECT 1"}}}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil {
		t.Fatal(err)
	}
	var name, checksum, checksum2 string
	var appliedAt sql.NullTime
	if err := db.QueryRow(`SELECT name, checksum, applied_at FROM gofastr_routines WHERE name = 'f'`).Scan(&name, &checksum, &appliedAt); err != nil || checksum == "" || !appliedAt.Valid {
		t.Fatalf("ledger row: name=%q checksum=%q valid=%v err=%v", name, checksum, appliedAt.Valid, err)
	}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT checksum FROM gofastr_routines WHERE name = 'f'`).Scan(&checksum2); err != nil || checksum2 != checksum {
		t.Fatalf("checksum drifted: %q -> %q (%v)", checksum, checksum2, err)
	}
}

func TestLedger_WarnsWhenRowHasNoRegisteredRoutine(t *testing.T) {
	db := openMigrateSQLite(t)
	ctx := context.Background()
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "ghost", Up: "CREATE VIEW ghost AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	logs := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "real", Up: "CREATE VIEW real AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "ghost") || !strings.Contains(strings.ToLower(out), "warn") {
		t.Fatalf("expected WARN naming ghost:\n%s", out)
	}
	if countRow(t, db, `SELECT COUNT(*) FROM gofastr_routines WHERE name = 'ghost'`) != 1 {
		t.Fatal("orphaned ledger row was dropped")
	}
}

func TestLedger_WritesNewChecksumOnUpChange(t *testing.T) {
	db := openMigrateSQLite(t)
	ctx := context.Background()
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "f", Up: "CREATE VIEW f AS SELECT 1"}}}); err != nil {
		t.Fatal(err)
	}
	sweepExec(t, db, "DROP VIEW f")
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: []Routine{{Name: "f", Up: "CREATE VIEW f AS SELECT 1, 2"}}}); err != nil {
		t.Fatal(err)
	}
	var checksum string
	if err := db.QueryRow(`SELECT checksum FROM gofastr_routines WHERE name = 'f'`).Scan(&checksum); err != nil || checksum != RoutineChecksum(Routine{Up: "CREATE VIEW f AS SELECT 1, 2"}) {
		t.Fatalf("checksum = %q (%v)", checksum, err)
	}
}

func TestLedger_SummaryLogLine(t *testing.T) {
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{
		{Name: "r1", Up: "CREATE VIEW r1 AS SELECT 1"},
		{Name: "r2", Up: "CREATE VIEW r2 AS SELECT 1"},
		{Name: "pg_only", Up: "CREATE VIEW pg_only AS SELECT 1", Dialect: DialectPostgres},
	}}
	logs := captureMigrateSlog(t)
	if err := AutoMigratePlanContext(context.Background(), db, plan); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	for _, want := range []string{"applied=2", "first_time=2", "skipped=1"} {
		if !strings.Contains(out, want) {
			t.Errorf("summary missing %s:\n%s", want, out)
		}
	}
}

func TestRoutineChecksum_StableAndDifferent(t *testing.T) {
	a, b, c := RoutineChecksum(Routine{Up: "SELECT 1"}), RoutineChecksum(Routine{Up: "SELECT 1"}), RoutineChecksum(Routine{Up: "SELECT 2"})
	if a != b || a == c || len(a) != 64 || a != strings.ToLower(a) {
		t.Fatalf("checksums a=%q b=%q c=%q", a, b, c)
	}
}

func TestRoutineRemovalWithoutDownRefused(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: dir, Dialect: DialectSQLite}
	fn := Routine{Name: "touch", Up: "CREATE VIEW IF NOT EXISTS touch AS SELECT 1"}
	if _, err := GenerateMigrationFile(Plan{Routines: []Routine{fn}}, "add", opts); err != nil {
		t.Fatal(err)
	}
	snapPath := filepath.Join(dir, "schema.snapshot.json")
	before := readGeneratedFile(t, snapPath)
	if path, err := GenerateMigrationFile(Plan{}, "remove", opts); err == nil || !strings.Contains(err.Error(), `routine "touch"`) || !strings.Contains(err.Error(), "Down") || path != "" {
		t.Fatalf("remove without Down = (%q, %v)", path, err)
	}
	if readGeneratedFile(t, snapPath) != before {
		t.Fatal("snapshot advanced past undropped routine")
	}
	fn.Down = "DROP VIEW IF EXISTS touch"
	if _, err := GenerateMigrationFile(Plan{Routines: []Routine{fn}}, "record_down", opts); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readGeneratedFile(t, snapPath), "DROP VIEW IF EXISTS touch") {
		t.Fatal("Down was not recorded")
	}
	path, err := GenerateMigrationFile(Plan{}, "remove", opts)
	if err != nil || path == "" {
		t.Fatalf("remove with Down = (%q, %v)", path, err)
	}
	if up, _, _ := strings.Cut(readGeneratedFile(t, path), "-- +migrate Down"); !strings.Contains(up, "DROP VIEW IF EXISTS touch") {
		t.Fatalf("removal migration has no drop:\n%s", up)
	}
}

func TestRoutineDownOnlyMattersWhenNew(t *testing.T) {
	keep := Routine{Name: "r", Up: "CREATE VIEW IF NOT EXISTS r AS SELECT 1", Down: "DROP VIEW IF EXISTS r"}
	prev := SchemaSnapshot{Routines: map[string]RoutineDef{"r": {Up: keep.Up, Down: keep.Down}}}
	if up, _, _, err := GeneratePlan(Plan{Routines: []Routine{keep}}, prev, DialectSQLite); err != nil || up != "" {
		t.Fatalf("unchanged: %q, %v", up, err)
	}
	prev.Routines["r"] = RoutineDef{Up: keep.Up}
	if up, _, _, err := GeneratePlan(Plan{Routines: []Routine{{Name: "r", Up: keep.Up}}}, prev, DialectSQLite); err != nil || up != "" {
		t.Fatalf("unchanged without Down: %q, %v", up, err)
	}
	if _, _, _, err := GeneratePlan(Plan{}, SchemaSnapshot{Views: map[string]RoutineDef{"v": {Up: "CREATE VIEW v AS SELECT 1"}}}, DialectSQLite); err == nil || !strings.Contains(err.Error(), `"v"`) {
		t.Fatalf("view removal without Down: %v", err)
	}
}

func TestRoutinesAtFSRoot(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "totals.sql"), []byte("SELECT 1"), 0o600)
	for name, fsys := range map[string]fs.FS{"map": makeFS(map[string]string{"totals.sql": "SELECT 1"}), "disk": os.DirFS(dir)} {
		t.Run(name, func(t *testing.T) {
			if got, err := RoutinesFS(fsys, "."); err != nil || len(got) != 1 || got[0].Name != "totals" || got[0].Up != "SELECT 1" {
				t.Fatalf("RoutinesFS = %+v, %v", got, err)
			}
		})
	}
}

func TestRoutineSuffixOrder(t *testing.T) {
	for _, name := range []string{"metrics.down.pg.sql", "refresh.down.sqlite.sql", "audit.log_fn.down.pg.sql", "refresh.down.sqlite.down.sql"} {
		t.Run(name, func(t *testing.T) {
			if got, err := RoutinesFS(makeFS(map[string]string{"r/base.sql": "SELECT 1", "r/" + name: "DROP VIEW metrics"}), "r"); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("misordered marker accepted: %v, %v", got, err)
			}
		})
	}
	for _, name := range []string{"down.pg.sql", "countdown.sqlite.sql", "audit.log_fn.pg.sql"} {
		t.Run(name, func(t *testing.T) {
			if _, err := RoutinesFS(makeFS(map[string]string{"r/" + name: "SELECT 1"}), "r"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDottedPlainNameRefused(t *testing.T) {
	for _, name := range []string{"audit.log_fn.sql", "audit.log_fn.down.sql", "a.b.c.sql"} {
		t.Run(name, func(t *testing.T) {
			if _, err := RoutinesFS(makeFS(map[string]string{"r/" + name: "SELECT 1"}), "r"); err == nil || !strings.Contains(err.Error(), "unknown dialect suffix") {
				t.Fatalf("got %v, want unknown dialect suffix", err)
			}
		})
	}
	if got, err := RoutinesFS(makeFS(map[string]string{"r/audit.log_fn.sqlite.sql": "SELECT 1", "r/audit.log_fn.sqlite.down.sql": "SELECT 2"}), "r"); err != nil || len(got) != 1 || got[0].Name != "audit.log_fn" || got[0].Down != "SELECT 2" {
		t.Fatalf("tagged dotted name: %+v, %v", got, err)
	}
}

func TestRoutineDownDialect(t *testing.T) {
	for _, tc := range []struct {
		up, down string
		refused  bool
	}{
		{".pg", ".sqlite", true}, {".sqlite", ".pg", true}, {"", ".pg", true}, {"", ".sqlite", true},
		{".pg", ".pg", false}, {".sqlite", ".sqlite", false}, {".pg", "", false}, {".sqlite", "", false}, {"", "", false},
	} {
		t.Run(tc.up+"/"+tc.down, func(t *testing.T) {
			got, err := RoutinesFS(makeFS(map[string]string{"r/metrics" + tc.up + ".sql": "SELECT 1", "r/metrics" + tc.down + ".down.sql": "SELECT 2"}), "r")
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "dialect") {
					t.Fatalf("mismatched Down accepted: %v, %v", got, err)
				}
				return
			}
			if err != nil || len(got) != 1 || got[0].Down != "SELECT 2" {
				t.Fatalf("compatible Down: %v, %v", got, err)
			}
		})
	}
}

// ---- Migration file generation & crash/symlink security tests ----

func TestGenerateMigrationFileFirstRun(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	reg := blogReg(nil)
	path, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts)
	if err != nil || path != filepath.Join(opts.MigrationsDir, "0001_initial.sql") {
		t.Fatalf("path=%q err=%v", path, err)
	}
	up, down, _, err := GenerateMigration(reg, SchemaSnapshot{Tables: map[string]map[string]string{}}, DialectSQLite)
	if err != nil || up == "" || readGeneratedFile(t, path) != renderMigrationFile(1, "initial", up, down) {
		t.Fatalf("generated file parity mismatch: err=%v", err)
	}
	snap, err := LoadSnapshot(opts.SnapshotPath)
	if err != nil || snap.Tables["posts"] == nil || snap.Tables["authors"] == nil {
		t.Fatalf("snapshot missing tables: %+v, %v", snap.Tables, err)
	}
}

func TestGenerateMigrationFileIncremental(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	if _, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts); err != nil {
		t.Fatal(err)
	}
	body := schema.Field{Name: "body", Type: schema.String}
	path, err := GenerateMigrationFile(Plan{Registry: blogReg(&body)}, "add_body", opts)
	if err != nil || path != filepath.Join(opts.MigrationsDir, "0002_add_body.sql") {
		t.Fatalf("path=%q err=%v", path, err)
	}
	got := readGeneratedFile(t, path)
	if !strings.Contains(got, "ADD COLUMN") || !strings.Contains(got, "DROP COLUMN") || !strings.Contains(got, "body") {
		t.Errorf("incremental migration wrong:\n%s", got)
	}
}

func TestGenerateMigrationFileCountsBareNumbers(t *testing.T) {
	for _, hand := range []string{"0007.sql", "0007-backfill.sql", "7.backfill.sql"} {
		t.Run(hand, func(t *testing.T) {
			opts := MigrationFileOptions{MigrationsDir: t.TempDir(), Dialect: DialectSQLite}
			_ = os.WriteFile(filepath.Join(opts.MigrationsDir, hand), []byte("-- +migrate Version 7\n-- +migrate Up\nCREATE TABLE hand_written (n INTEGER);\n"), 0o644)
			if path, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts); err != nil || filepath.Base(path) != "0008_initial.sql" {
				t.Fatalf("generated %q (%v) beside %s", path, err, hand)
			}
		})
	}
}

func TestGenerateMigrationFileRename(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	first := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "name", Type: schema.String}}, nil, "id")
	if _, err := GenerateMigrationFile(Plan{Registry: testReg{"posts": first}}, "create_posts", opts); err != nil {
		t.Fatal(err)
	}
	renamed := rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}, {Name: "label", Type: schema.String}}, nil, "id")
	renamed.Config.Renames = map[string]string{"name": "label"}
	path, err := GenerateMigrationFile(Plan{Registry: testReg{"posts": renamed}}, "rename_name", opts)
	if err != nil || path == "" {
		t.Fatalf("rename generate = (%q, %v)", path, err)
	}
	got := readGeneratedFile(t, path)
	if !strings.Contains(got, "RENAME COLUMN") || strings.Contains(got, "DROP COLUMN") {
		t.Errorf("rename SQL:\n%s", got)
	}
}

func TestGenerateMigrationFileDeterministic(t *testing.T) {
	gen := func() (string, string) {
		dir := t.TempDir()
		opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectPostgres}
		path, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts)
		if err != nil {
			t.Fatal(err)
		}
		return readGeneratedFile(t, path), readGeneratedFile(t, opts.SnapshotPath)
	}
	sql1, snap1 := gen()
	sql2, snap2 := gen()
	if sql1 != sql2 || snap1 != snap2 {
		t.Fatal("non-deterministic migration or snapshot output")
	}
}

func TestGenerateMigrationFileUpToDate(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite}
	reg := testReg{"posts": rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	if _, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts); err != nil {
		t.Fatal(err)
	}
	if path, err := GenerateMigrationFile(Plan{Registry: reg}, "noop", opts); err != nil || path != "" {
		t.Fatalf("up-to-date = (%q, %v)", path, err)
	}
	if _, err := os.Stat(filepath.Join(opts.MigrationsDir, "0002_noop.sql")); !os.IsNotExist(err) {
		t.Fatal("no-op generate wrote file")
	}
}

func TestGenerateMigrationFileGroup(t *testing.T) {
	dir := t.TempDir()
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(dir, "migrations"), SnapshotPath: filepath.Join(dir, "migrations", "schema.snapshot.json"), Dialect: DialectSQLite, Group: "knowledge"}
	reg := testReg{"posts": rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	path, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts)
	if err != nil {
		t.Fatal(err)
	}
	s := readGeneratedFile(t, path)
	if gi := strings.Index(s, "-- +migrate Group knowledge\n"); gi < 0 || strings.Index(s, "-- +migrate Up") < gi {
		t.Errorf("Group directive missing or out of order:\n%s", s)
	}
}

func TestNextMigrationVersion(t *testing.T) {
	dir := t.TempDir()
	if v := nextMigrationVersion(dir); v != 1 {
		t.Fatalf("empty dir = %d, want 1", v)
	}
	for _, name := range []string{"0001_a.sql", "0002_b.sql", "notes.txt", "0007_c.sql"} {
		_ = os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
	}
	if v := nextMigrationVersion(dir); v != 8 {
		t.Fatalf("after 0007 = %d, want 8", v)
	}
}

func TestSanitizeMigrationName(t *testing.T) {
	for in, want := range map[string]string{"Add Views Column": "add_views_column", "  add-email!!  ": "add_email", "____": "migration", "CamelCase": "camelcase"} {
		if got := sanitizeMigrationName(in); got != want {
			t.Errorf("sanitizeMigrationName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGenerateMigrationFileRejectsBadGroup(t *testing.T) {
	opts := MigrationFileOptions{MigrationsDir: filepath.Join(t.TempDir(), "migrations"), Dialect: DialectSQLite, Group: "not a valid group!"}
	reg := testReg{"posts": rawEnt("posts", "posts", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	if _, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts); err == nil {
		t.Fatal("invalid group accepted")
	}
	if entries, err := os.ReadDir(opts.MigrationsDir); err == nil && len(entries) > 0 {
		t.Errorf("rejected generation wrote %d file(s)", len(entries))
	}
}

func TestGenerateMigrationFileRefusesPlantedNextFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.Symlink needs developer mode on windows")
	}
	migrations := filepath.Join(t.TempDir(), "migrations")
	_ = os.MkdirAll(migrations, 0o755)
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	_ = os.WriteFile(sentinel, []byte("SENTINEL"), 0o644)
	afterVersionScan = func(d, filename string) {
		if d == migrations && filename == "0001_initial.sql" {
			if err := os.Symlink(sentinel, filepath.Join(d, filename)); err != nil {
				t.Errorf("plant: %v", err)
			}
		}
	}
	t.Cleanup(func() { afterVersionScan = nil })
	opts := MigrationFileOptions{MigrationsDir: migrations, SnapshotPath: filepath.Join(migrations, "schema.snapshot.json"), Dialect: DialectSQLite}
	if path, err := GenerateMigrationFile(Plan{Registry: blogReg(nil)}, "initial", opts); err == nil {
		t.Errorf("SECURITY: succeeded through planted symlink (%q)", path)
	}
	if readGeneratedFile(t, sentinel) != "SENTINEL" {
		t.Error("SECURITY: outside sentinel overwritten")
	}
}

func TestGenFileRerunAfterSnapshotFail(t *testing.T) {
	dir := t.TempDir()
	migrations, snapDir := filepath.Join(dir, "migrations"), filepath.Join(dir, "snap")
	_ = os.MkdirAll(migrations, 0o755)
	opts := MigrationFileOptions{MigrationsDir: migrations, SnapshotPath: filepath.Join(snapDir, "schema.snapshot.json"), Dialect: DialectSQLite}
	reg := blogReg(nil)
	if path1, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts); err == nil || !strings.Contains(err.Error(), "snapshot update failed") {
		t.Fatalf("call 1 = (%q, %v)", path1, err)
	}
	first := readGeneratedFile(t, filepath.Join(migrations, "0001_initial.sql"))
	_ = os.MkdirAll(snapDir, 0o755)
	path2, err := GenerateMigrationFile(Plan{Registry: reg}, "initial", opts)
	if err != nil {
		t.Fatalf("call 2: %v", err)
	}
	if path2 != "" {
		up1, _, err1 := splitMigrationSections(first)
		up2, _, err2 := splitMigrationSections(readGeneratedFile(t, path2))
		if err1 != nil || err2 != nil || (strings.TrimSpace(up1) != "" && up1 == up2) {
			t.Errorf("SECURITY: re-run duplicated migration as %s (%v / %v)", filepath.Base(path2), err1, err2)
		}
	}
}

// ---- Security guards: drops, typechange apply, defaults, directives & routines ----

func TestDropRefusesKeptForeignKeys(t *testing.T) {
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		for _, action := range []string{"CASCADE", "SET NULL", "NO ACTION", "RESTRICT"} {
			t.Run(string(d)+"/"+action, func(t *testing.T) {
				child := sweepEnt("children", entity.EntityConfig{Fields: []schema.Field{{Name: "id", Type: schema.String}, {Name: "parent_id", Type: schema.String}}})
				plan := Plan{Registry: testReg{"children": child}}
				prev := SnapshotFromPlan(plan, d)
				prev.Tables["parents"] = map[string]string{"id": "TEXT"}
				prev.TableDDL["parents"] = `CREATE TABLE parents (id TEXT PRIMARY KEY)`
				prev.TableDDL["children"] = `CREATE TABLE children (id TEXT PRIMARY KEY, parent_id TEXT REFERENCES Parents(id) ON DELETE ` + action + `)`
				if up, down, _, err := GeneratePlan(plan, prev, d); err == nil || !strings.Contains(err.Error(), "children") || !strings.Contains(err.Error(), "parents") || up != "" || down != "" {
					t.Fatalf("drop with kept FK = (%q, %q, %v)", up, down, err)
				}
				if _, _, _, err := GeneratePlan(Plan{}, prev, d); err != nil {
					t.Fatalf("dropping both sides failed: %v", err)
				}
			})
		}
	}
}

func TestTypeChangeApplyChangesSchema(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	sweepExec(t, db, `CREATE TABLE widgets (id TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 0)`, `INSERT INTO widgets (id, count) VALUES ('w1', 7)`)
	changes, err := DiffSchema(ctx, db, widgetsTypeReg(t))
	if err != nil || !slices.ContainsFunc(changes, func(c SchemaChange) bool { return strings.Contains(c.Summary, "change column") && c.Destructive }) {
		t.Fatalf("diff = %+v, %v", changes, err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	if got := liveTypeOf(t, db, "widgets", "count"); got != "TEXT" {
		t.Fatalf("widgets.count = %q, want TEXT", got)
	}
	var val string
	if err := db.QueryRow(`SELECT count FROM widgets WHERE id = 'w1'`).Scan(&val); err != nil || val != "7" {
		t.Fatalf("row value = %q (%v), want 7", val, err)
	}
}

func TestTypeChangeGeneratedUpIsExecutable(t *testing.T) {
	prev := SchemaSnapshot{Tables: map[string]map[string]string{"widgets": {"id": "TEXT", "count": "INTEGER"}}}
	up, _, _, err := GeneratePlan(Plan{Registry: widgetsTypeReg(t)}, prev, DialectSQLite)
	if err != nil || strings.TrimSpace(up) == "" {
		t.Fatalf("GeneratePlan = (%q, %v)", up, err)
	}
	for _, line := range strings.Split(up, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" && !strings.HasPrefix(trimmed, "--") {
			return
		}
	}
	t.Fatalf("SECURITY: generated Up was comment-only: %q", up)
}

func TestSQLiteRebuildKeepsRowsManagedColsIndex(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	sweepExec(t, db,
		`CREATE TABLE widgets (id TEXT PRIMARY KEY, count INTEGER NOT NULL DEFAULT 0, title TEXT, created_at TIMESTAMP)`,
		`INSERT INTO widgets (id, count, title, created_at) VALUES ('w1', 7, 'kept', '2026-01-01 00:00:00')`,
		`CREATE INDEX idx_widgets_title ON widgets(title)`,
	)
	ent := rawEnt("widgets", "widgets", []schema.Field{{Name: "id", Type: schema.String}, {Name: "count", Type: schema.Text}, {Name: "title", Type: schema.String}}, nil, "id")
	ts := true
	ent.Config.Timestamps = &ts
	ent.Config.Indices = []entity.Index{{Name: "idx_widgets_title", Columns: []string{"title"}}}
	changes, err := DiffSchema(ctx, db, testReg{"widgets": ent})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplySchemaDiffWithOptions(ctx, db, changes, ApplyOptions{AllowDestructive: true}); err != nil {
		t.Fatal(err)
	}
	live := sweepColumns(t, db, "widgets")
	if live["count"] != "TEXT" || live["id"] == "" || live["title"] == "" || live["created_at"] == "" {
		t.Fatalf("live columns = %+v", live)
	}
	var title, createdAt string
	if err := db.QueryRow(`SELECT title, CAST(created_at AS TEXT) FROM widgets WHERE id = 'w1'`).Scan(&title, &createdAt); err != nil || title != "kept" || !strings.HasPrefix(createdAt, "2026-01-01") {
		t.Fatalf("row = (%q, %q, %v)", title, createdAt, err)
	}
	if countRow(t, db, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_widgets_title'`) != 1 {
		t.Fatal("declared index not recreated")
	}
}

func TestSQLDefaultEscapesEveryType(t *testing.T) {
	type named string
	const payload = `x', shadow TEXT DEFAULT 'y`
	cases := []struct {
		name string
		val  any
	}{
		{"plain string", payload}, {"named string type", named(payload)},
		{"json array", []any{payload}}, {"json object", map[string]any{"a": payload}}, {"stringer", stringerDefault(payload)},
	}
	for _, d := range []Dialect{DialectSQLite, DialectPostgres} {
		for _, tc := range cases {
			if got := SQLDefault(schema.Field{Default: tc.val}, d); !isSingleQuotedLiteral(got) {
				t.Errorf("SECURITY: SQLDefault(%s, %s) = %s is closable", tc.name, d, got)
			}
		}
	}
	if SQLDefault(schema.Field{Default: 42}, DialectSQLite) != "42" || SQLDefault(schema.Field{Default: true}, DialectPostgres) != "TRUE" || SQLDefault(schema.Field{Default: "o'brien"}, DialectSQLite) != "'o''brien'" {
		t.Error("scalar default rendering regressed")
	}
}

func TestReadLiveColumnsRejectsBadTable(t *testing.T) {
	for _, bad := range []string{`foo); DROP TABLE victim; --`, `foo" ; DROP TABLE victim; --`, "foo\nbar"} {
		if _, err := ReadLiveColumnsSQLite(context.Background(), nil, bad); err == nil || (!strings.Contains(err.Error(), "unsafe") && !strings.Contains(err.Error(), "invalid")) {
			t.Errorf("bad table %q: err=%v", bad, err)
		}
	}
}

func TestSQLDefaultCannotSynthesizeDirective(t *testing.T) {
	t.Run("benign multiline default applies", func(t *testing.T) {
		content := generateFileWithDefault(t, "first\nsecond")
		m := coremig.New(openMigrateSQLite(t), coremig.WithDialect(coremig.DialectSQLite))
		if err := m.RegisterFromReader(strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		if err := m.Up(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("directive line in default cannot flip sections", func(t *testing.T) {
		path, err := GenerateMigrationFile(Plan{Registry: defaultTestReg("x\n-- +migrate Down\nDROP TABLE victims;-- ")}, "poison_default", MigrationFileOptions{MigrationsDir: t.TempDir(), Dialect: DialectSQLite})
		if err != nil {
			return
		}
		content := readGeneratedFile(t, path)
		db := openMigrateSQLite(t)
		sweepExec(t, db, `CREATE TABLE victims (id TEXT PRIMARY KEY)`, `INSERT INTO victims (id) VALUES ('v1')`)
		m := coremig.New(db, coremig.WithDialect(coremig.DialectSQLite))
		if err := m.RegisterFromReader(strings.NewReader(content)); err != nil {
			t.Fatal(err)
		}
		if err := m.Up(context.Background()); err != nil {
			t.Fatalf("SECURITY: Up failed: %v", err)
		}
		if err := m.Down(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		if countRow(t, db, `SELECT COUNT(*) FROM victims`) != 1 {
			t.Fatal("SECURITY: rollback destroyed victims")
		}
	})
}

func TestRoutineLedgerBindsHostileNames(t *testing.T) {
	ctx := context.Background()
	names := []string{`x'); DROP TABLE gofastr_routines;--`, `x"); DROP TABLE victims;--`, `r; TRUNCATE gofastr_routines`, `рутины--комментарий`, "tab\tname"}
	pgDB, m := mock(t)
	for _, n := range names {
		m.ExpectExec("INSERT INTO .gofastr_routines.*ON CONFLICT").WithArgs(n, sqlmock.AnyArg()).WillReturnResult(sqlmock.NewResult(0, 1))
	}
	for _, n := range names {
		if err := upsertRoutineLedger(ctx, pgDB, DialectPostgres, n, "deadbeef"); err != nil {
			t.Fatalf("pg upsert %q: %v", n, err)
		}
	}
	if err := m.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
	db := openMigrateSQLite(t)
	routines := make([]Routine, len(names))
	for i, n := range names {
		routines[i] = Routine{Name: n, Up: fmt.Sprintf("DROP VIEW IF EXISTS hv%d; CREATE VIEW hv%d AS SELECT %d", i, i, i)}
	}
	if err := AutoMigratePlanContext(ctx, db, Plan{Routines: routines}); err != nil {
		t.Fatal(err)
	}
	ledger, err := readRoutineLedger(ctx, db)
	if err != nil || len(ledger) != len(names) {
		t.Fatalf("ledger = %v, %v", ledger, err)
	}
	for _, n := range names {
		if _, ok := ledger[n]; !ok {
			t.Errorf("name %q did not round-trip", n)
		}
	}
	if sqliteHasObject(t, db, "victims") {
		t.Error("smuggled SQL executed")
	}
}

func TestRoutineSetRollsBackAtomically(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	plan := Plan{
		Registry: testReg{"acct": rawEnt("acct", "acct", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")},
		Views:    []View{{Name: "v_bal", Select: "SELECT id FROM acct"}},
		Routines: []Routine{{Name: "r_ok", Up: "CREATE VIEW rv_ok AS SELECT 1"}, {Name: "r_bad", Up: "NOT VALID SQL"}},
	}
	if err := AutoMigratePlanContext(ctx, db, plan); err == nil || !strings.Contains(err.Error(), "r_bad") {
		t.Fatalf("boot = %v, want error naming r_bad", err)
	}
	for _, obj := range []string{"acct", "v_bal", "rv_ok", "gofastr_routines"} {
		if sqliteHasObject(t, db, obj) {
			t.Errorf("%q survived failed boot", obj)
		}
	}
	plan.Routines[1] = Routine{Name: "r_bad", Up: "CREATE VIEW rv_fixed AS SELECT 1"}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil {
		t.Fatalf("recovery boot: %v", err)
	}
	for _, obj := range []string{"acct", "v_bal", "rv_ok", "rv_fixed", "gofastr_routines"} {
		if !sqliteHasObject(t, db, obj) {
			t.Errorf("%q missing after recovery", obj)
		}
	}
}

func TestGenerateRefusesDirectiveInRoutines(t *testing.T) {
	const poison = "\n-- +migrate Down\nDROP TABLE victims;-- "
	for _, sh := range []struct {
		name    string
		routine Routine
	}{
		{"hostile routine Up", Routine{Name: "evil_up", Up: "CREATE VIEW ev AS SELECT 1" + poison, Down: "DROP VIEW ev"}},
		{"hostile routine Down", Routine{Name: "evil_down", Up: "CREATE VIEW ev2 AS SELECT 1", Down: "DROP VIEW ev2" + poison}},
	} {
		t.Run(sh.name, func(t *testing.T) {
			dir := t.TempDir()
			if path, err := GenerateMigrationFile(Plan{Routines: []Routine{sh.routine}}, "add_routine", MigrationFileOptions{MigrationsDir: dir, Dialect: DialectSQLite}); !errors.Is(err, ErrDirectiveInSQL) || path != "" {
				t.Fatalf("got (%q, %v), want ErrDirectiveInSQL", path, err)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Fatalf("dir entries = %v, %v", entries, err)
			}
		})
	}
}

func TestDirectiveGuardMatchesParserTrim(t *testing.T) {
	for _, line := range []string{"-- +migrate Down", "   -- +migrate Down", "\t-- +migrate Down", "-- +migrate\tDown"} {
		up := "SELECT 1\n" + line + "\nCREATE TABLE pwnd (id INTEGER);-- "
		if _, err := RenderMigrationFileChecked(1, "n", up, ""); !errors.Is(err, ErrDirectiveInSQL) {
			t.Errorf("guard accepted %q", line)
		}
		db := openMigrateSQLite(t)
		m := coremig.New(db, coremig.WithDialect(coremig.DialectSQLite))
		if err := m.RegisterFromReader(strings.NewReader(renderMigrationFile(1, "n", up, ""))); err != nil {
			t.Fatal(err)
		}
		if err := m.Up(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := m.Down(context.Background(), 1); err != nil {
			t.Fatal(err)
		}
		if !sqliteHasObject(t, db, "pwnd") {
			t.Errorf("parser did not flip on %q", line)
		}
	}
}

func TestRoutineUpRunsDespiteLedgerMatch(t *testing.T) {
	ctx := context.Background()
	db := openMigrateSQLite(t)
	plan := Plan{Routines: []Routine{{Name: "heal", Up: "DROP VIEW IF EXISTS heal_v; CREATE VIEW heal_v AS SELECT 1"}}}
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil || !sqliteHasObject(t, db, "heal_v") {
		t.Fatalf("first boot: %v", err)
	}
	sweepExec(t, db, "DROP VIEW heal_v")
	if err := AutoMigratePlanContext(ctx, db, plan); err != nil || !sqliteHasObject(t, db, "heal_v") {
		t.Fatalf("second boot did not self-heal: %v", err)
	}
	if ledger, err := readRoutineLedger(ctx, db); err != nil || len(ledger) != 1 {
		t.Fatalf("ledger = %v, %v", ledger, err)
	}
}

func TestNoLedgerTableWithoutRoutines(t *testing.T) {
	db := openMigrateSQLite(t)
	reg := testReg{"solo": rawEnt("solo", "solo", []schema.Field{{Name: "id", Type: schema.String}}, nil, "id")}
	if err := AutoMigratePlanContext(context.Background(), db, Plan{Registry: reg}); err != nil {
		t.Fatal(err)
	}
	if !sqliteHasObject(t, db, "solo") || sqliteHasObject(t, db, "gofastr_routines") {
		t.Fatal("unexpected solo or gofastr_routines presence")
	}
}

func TestSnapshotValidatesNameLine(t *testing.T) {
	for _, name := range []string{"fine\n-- +migrate Down\nDROP TABLE victims;-- ", "x\n-- +migrate Up\nSELECT 1;-- "} {
		if _, err := RenderMigrationFileChecked(7, name, "CREATE TABLE t (id TEXT);", "DROP TABLE t;"); !errors.Is(err, ErrDirectiveInSQL) {
			t.Errorf("Name %q: err=%v, want ErrDirectiveInSQL", name, err)
		}
	}
	if content, err := RenderMigrationFileChecked(7, "add_email", "SELECT 1;", ""); err != nil || !strings.Contains(content, "-- +migrate Name add_email\n") {
		t.Fatalf("benign name failed: %q, %v", content, err)
	}
}
