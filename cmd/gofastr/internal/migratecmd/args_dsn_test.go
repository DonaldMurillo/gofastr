package migratecmd

import (
	"bufio"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/migrate"
	fwmigrate "github.com/DonaldMurillo/gofastr/framework/migrate"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func covT_migrationsDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	md := filepath.Join(dir, "migrations")
	if err := os.Mkdir(md, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, md, "001_create_posts.sql", 1, "create_posts")
	clitest.CovT_chdir(t, dir)
	return dir
}

func writeMigration(t *testing.T, dir, name string, version int, migrationName string) {
	t.Helper()
	content := "-- +migrate Version " + strconv.Itoa(version) +
		"\n-- +migrate Name " + migrationName +
		"\n-- +migrate Up\nCREATE TABLE IF NOT EXISTS posts (id TEXT PRIMARY KEY, title TEXT);\n" +
		"-- +migrate Down\nDROP TABLE IF EXISTS posts;\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func covT_isolateEnvResolution(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "")
	t.Setenv("APP_ENV", "")
}

func runMigrateOut(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunMigrate(args) })
	})
	return code, out
}

func querySQLiteCount(t *testing.T, path, q string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, "\n")
}

// --- Positional, flag, count, and subcommand validation ---

func TestMigrateRefusesExtraPositionalArgs(t *testing.T) {
	dir := covT_migrationsDir(t)
	path := filepath.Join(dir, "x.db")
	dbURL := "--db-url=" + path
	for _, args := range [][]string{
		{"up", "3", dbURL}, {"up", dbURL, "3"}, {"status", "x", dbURL},
		{"generate", "a", "b", "--from=gofastr.yml"}, {"repair", "x", "--from=gofastr.yml", dbURL},
	} {
		code, out := runMigrateOut(t, args...)
		if code != 2 || !strings.Contains(out, "Usage") {
			t.Errorf("migrate %q: exit=%d, want 2 + Usage:\n%s", args, code, out)
		}
	}
	if n := querySQLiteCount(t, path, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'posts'`); n != 0 {
		t.Fatal("refused `migrate up 3` applied posts migration")
	}
}

func TestMigrateDriverFollowsPostgresURL(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	for _, u := range []string{"postgres://u@h/db", "postgresql://u@h/db", "POSTGRES://u@h/db"} {
		t.Setenv("DATABASE_URL", u)
		dbURL, err := getMigrateDBURL(nil)
		if err != nil || migrateDriverForURL(nil, dbURL) != "postgres" {
			t.Errorf("DATABASE_URL=%s: err=%v driver=%q", u, err, migrateDriverForURL(nil, dbURL))
		}
		flagArgs := []string{"--db-url=" + u}
		flagURL, err := getMigrateDBURL(flagArgs)
		if err != nil || migrateDriverForURL(flagArgs, flagURL) != "postgres" {
			t.Errorf("--db-url=%s: err=%v driver=%q", u, err, migrateDriverForURL(flagArgs, flagURL))
		}
	}
	t.Setenv("DATABASE_URL", "postgres://u@h/db")
	if dbURL, err := getMigrateDBURL([]string{"--db=sqlite"}); err != nil || migrateDriverForURL([]string{"--db=sqlite"}, dbURL) != "sqlite3" {
		t.Errorf("--db=sqlite override failed: err=%v", err)
	}
	t.Setenv("DATABASE_URL", "./app.db")
	if dbURL, err := getMigrateDBURL(nil); err != nil || migrateDriverForURL(nil, dbURL) != "sqlite3" {
		t.Errorf("file path default failed: err=%v", err)
	}
}

func TestMigrateForceRefusesBadVersion(t *testing.T) {
	dir := covT_migrationsDir(t)
	path := filepath.Join(dir, "x.db")
	dbURL := "--db-url=" + path
	for _, bad := range [][]string{{"1x"}, {"abc"}, {"-1"}, {"1.0"}, {"99999999999999999999"}, {"2", "1"}} {
		code := clitest.CovT_capExit(t, func() {
			clitest.CovT_capStdout(t, func() { runMigrateForce(append(bad, dbURL)) })
		})
		if code != 1 {
			t.Errorf("force %s exited %d, want 1", strings.Join(bad, " "), code)
		}
	}
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{dbURL}) })
	if n := querySQLiteCount(t, path, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'posts'`); n != 1 {
		t.Fatal("refused force marked migration 1 applied")
	}
}

func TestMigrateDownRefusesBadCount(t *testing.T) {
	dir := covT_migrationsDir(t)
	path := filepath.Join(dir, "x.db")
	dbURL := "--db-url=" + path
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{dbURL}) })
	for _, bad := range [][]string{{"all"}, {"3x"}, {"0"}, {"-1"}, {"99999999999999999999"}, {"1", "1"}, {"1", dbURL, "2"}} {
		code := clitest.CovT_capExit(t, func() {
			clitest.CovT_capStdout(t, func() { runMigrateDown(append(bad, dbURL)) })
		})
		if code != 1 {
			t.Errorf("down %q exited %d, want 1", bad, code)
		}
	}
	if n := querySQLiteCount(t, path, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'posts'`); n != 1 {
		t.Fatal("refused down rolled back posts migration")
	}
}

func TestMigrateRefusesStrayArguments(t *testing.T) {
	dir := covT_migrationsDir(t)
	writeMigration(t, filepath.Join(dir, "migrations"), "002_create_tags.sql", 2, "create_tags")
	path := filepath.Join(dir, "x.db")
	dbURL := "--db-url=" + path
	for _, args := range [][]string{
		{"up", "1", dbURL}, {"up", dbURL, "1"}, {"status", "extra", dbURL},
		{"repair", "extra", "--from=a.yml", dbURL}, {"generate", "add", "users", "--from=a.yml"},
	} {
		if code, _ := runMigrateOut(t, args...); code != 2 {
			t.Errorf("migrate %q exited %d, want 2", args, code)
		}
	}
	if n := querySQLiteCount(t, path, `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('posts', 'tags')`); n != 0 {
		t.Fatalf("refused `migrate up 1` applied %d migration(s)", n)
	}
	for sub, args := range map[string][]string{"down": {"2", dbURL}, "force": {"1", dbURL}, "generate": {"add_users", "--from=a.yml"}} {
		if err := migratePositionalError(sub, args); err != nil {
			t.Errorf("migrate %s refused valid args %q: %v", sub, args, err)
		}
	}
	for sub, args := range map[string][]string{"generate": {"add", "users", "--from=a.yml"}, "repair": {"extra", "--from=a.yml"}} {
		if err := migratePositionalError(sub, args); err == nil {
			t.Errorf("migrate %s accepted stray args %q", sub, args)
		}
	}
}

func TestCreateDBChecksArgsFirst(t *testing.T) {
	target, drop := pgtest.UnusedDSN(t)
	defer drop()
	clitest.CovT_chdir(t, t.TempDir())
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() {
			runMigrateUp([]string{"--create-db", "--db-url=" + target, "--driver=postgres"})
		})
	})
	if code != 1 {
		t.Fatalf("up --create-db without migrations/ exited %d, want 1", code)
	}
	db, err := sql.Open("postgres", target)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Ping(); err == nil {
		t.Fatal("up --create-db created DB before refusing")
	}
}

func TestMigrateRefusesUnknownFlag(t *testing.T) {
	dir := covT_migrationsDir(t)
	path := filepath.Join(dir, "x.db")
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{"--db-url=" + path}) })
	t.Setenv("DATABASE_URL", path)
	for _, args := range [][]string{
		{"down", "--db-ur=" + path}, {"down", "--db-url", path}, {"down", "--group"},
		{"up", "--create-db=yes"}, {"force", "1", "--not-aplied"}, {"generate", "x", "--db-url=" + path},
	} {
		if code, _ := runMigrateOut(t, args...); code != 2 {
			t.Errorf("migrate %q exited %d, want 2", args, code)
		}
	}
	if n := querySQLiteCount(t, path, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'posts'`); n != 1 {
		t.Fatal("refused flag rolled back posts migration")
	}
	for sub, args := range map[string][]string{
		"up":     {"--db-url=x", "--db=sqlite", "--group=a", "--create-db"},
		"down":   {"2", "--driver=sqlite3", "--group=a"},
		"repair": {"--from=a.yml", "--apply", "--db-url=x"},
	} {
		if err := migrateFlagsError(sub, args); err != nil {
			t.Errorf("%s refused its own flags: %v", sub, err)
		}
	}
	if err := migrateFlagsError("generate", []string{"x", "--from=a.yml", "--db-url=x"}); err == nil {
		t.Error("generate accepted --db-url")
	}
}

func TestBareMigrateDefaultsToUpNoPanic(t *testing.T) {
	covT_migrationsDir(t)
	var panicked any
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(clitest.CovT_exitSentinel); !ok {
					panicked = r
				}
			}
		}()
		clitest.CovT_capStdout(t, func() {
			clitest.CovT_capExit(t, func() { RunMigrate(nil) })
		})
	}()
	if panicked != nil {
		t.Fatalf("bare `gofastr migrate` panicked: %v", panicked)
	}
}

func TestMigrateFlagsWithoutSubcommandRunUp(t *testing.T) {
	dir := covT_migrationsDir(t)
	path := filepath.Join(dir, "x.db")
	if code, out := runMigrateOut(t, "--db-url="+path); code != -1 {
		t.Fatalf("migrate --db-url=<url> exited %d:\n%s", code, out)
	}
	if n := querySQLiteCount(t, path, `SELECT COUNT(*) FROM sqlite_master WHERE name = 'posts'`); n != 1 {
		t.Fatal("migrate --db-url=<url> did not apply pending migration")
	}
}

func TestRemovedMigrateDiffExitsNonZero(t *testing.T) {
	code, out := runMigrateOut(t, "diff")
	if code != 2 || !strings.Contains(out, "migrate generate") {
		t.Fatalf("`gofastr migrate diff`: exit=%d out=%q", code, out)
	}
}

// --- Keyword DSNs, quoted URLs, and unreadable DSN redaction ---

func TestMigrateRefusesKeywordDSNWithoutDriver(t *testing.T) {
	const dsn = "host=127.0.0.1 port=1 user=u password=hunter2 dbname=app sslmode=disable"
	dir := covT_migrationsDir(t)
	before := dirNames(t, dir)
	refused := func(name string, args ...string) {
		t.Helper()
		code, out := runMigrateOut(t, args...)
		if code != 2 || !strings.Contains(out, "postgres://") || !strings.Contains(out, "--driver=postgres") || strings.Contains(out, "hunter2") {
			t.Errorf("%s: exit=%d, want 2 naming postgres:// and --driver=postgres without password:\n%s", name, code, out)
		}
	}
	for _, args := range [][]string{{}, {"up"}, {"up", "--create-db"}, {"down"}, {"status"}, {"force", "1"}, {"repair", "--from=gofastr.yml"}} {
		refused(strings.Join(args, " "), append(args, "--db-url="+dsn)...)
	}
	for _, u := range []string{"dbname=app", "user=u", "host = db dbname = app", "host='db' port=5432", "host=/var/run/postgresql", " host=db"} {
		refused(u, "up", "--db-url="+u)
	}
	t.Setenv("DATABASE_URL", dsn)
	refused("DATABASE_URL", "up")
	if after := dirNames(t, dir); after != before {
		t.Errorf("refused migrate left files:\n%s", after)
	}
	if code, out := runMigrateOut(t, "up", "--driver=postgres"); code != 1 || !strings.Contains(out, "connect") {
		t.Errorf("--driver=postgres: exit=%d, want 1 connect error:\n%s", code, out)
	}
}

func TestMigrateRefusesAPostgresURLInQuotes(t *testing.T) {
	covT_migrationsDir(t)
	const dsn = "postgres://u:hunter2@127.0.0.1:1/app?sslmode=disable"
	for _, u := range []string{`"` + dsn + `"`, "'" + dsn + "'", " " + dsn, dsn + "\n"} {
		t.Setenv("DATABASE_URL", u)
		for _, sub := range []string{"status", "up"} {
			code, out := runMigrateOut(t, sub)
			if code != 2 || !strings.Contains(out, "quotes or spaces around it") || strings.Contains(out, "hunter2") {
				t.Errorf("DATABASE_URL=%q migrate %s: exit=%d:\n%s", u, sub, code, out)
			}
		}
	}
}

func TestMigrateOpensSQLitePathsHoldingEquals(t *testing.T) {
	dir := covT_migrationsDir(t)
	for _, path := range []string{"host=eu/app.db", "dbname=app/user=x.db", "k=v.db", "my host=eu.db", "file:host=eu.db", filepath.Join(dir, "host=eu", "b.db")} {
		file := strings.TrimPrefix(path, "file:")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if code, out := runMigrateOut(t, "up", "--db-url="+path); code != -1 {
			t.Errorf("%s: exit=%d:\n%s", path, code, out)
		}
		if _, err := os.Stat(file); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	if code, out := runMigrateOut(t, "up", "--driver=sqlite", "--db-url=dbname=solo"); code != -1 {
		t.Errorf("--driver=sqlite with dbname=solo: exit=%d:\n%s", code, out)
	}
}

func TestGenerateRefusesKeywordDSNWithoutDriver(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	generate := func(driver string) (int, string) {
		t.Helper()
		clitest.WriteTestFile(t, "gofastr.yml", "app:\n  name: testapp\n  db:\n"+driver+"    url: \"host=db dbname=app\"\nentities:\n  - name: posts\n    fields:\n      - name: at\n        type: datetime\n")
		return runMigrateOut(t, "generate", "init", "--from=gofastr.yml")
	}
	code, out := generate("")
	if _, err := os.Stat("migrations"); code != 1 || !strings.Contains(out, "app.db.driver") || !os.IsNotExist(err) {
		t.Fatalf("exit=%d err=%v:\n%s", code, err, out)
	}
	if code, out := generate("    driver: postgres\n"); code != -1 {
		t.Fatalf("with app.db.driver set: exit=%d:\n%s", code, out)
	}
}

func TestMigrateHidesAnUnreadableAddress(t *testing.T) {
	covT_migrationsDir(t)
	clitest.WriteTestFile(t, "gofastr.yml", "app:\n  name: testapp\nentities:\n  - name: posts\n    fields:\n      - name: title\n        type: string\n")
	for _, args := range [][]string{{"up"}, {"up", "--create-db"}, {"down"}, {"status"}, {"force", "1"}, {"repair", "--from=gofastr.yml"}} {
		for _, dsn := range pgtest.UnreadableDSNs {
			if args[len(args)-1] == "--create-db" && !strings.HasPrefix(dsn, "postgres://") {
				continue
			}
			t.Setenv("DATABASE_URL", dsn)
			code, out := runMigrateOut(t, append(args, "--driver=postgres")...)
			what := strings.Join(args, " ") + " with " + dsn
			if code != 1 {
				t.Errorf("%s: exit %d, want 1", what, code)
			}
			pgtest.HidesUnreadableDSN(t, what, out)
		}
	}
}

func covT_chdirAppSpec(t *testing.T, fields string) {
	t.Helper()
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "gofastr.yml"), "app:\n  name: testapp\nentities:\n  - name: posts\n    table: posts\n    fields:\n"+fields)
	clitest.CovT_chdir(t, dir)
}

func repairT_setup(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	bp := filepath.Join(dir, "gofastr.yml")
	clitest.WriteTestFile(t, bp, "app:\n  name: testapp\nentities:\n  - name: tasks\n    table: tasks\n    owner_field: user_id\n    fields:\n      - name: title\n        type: string\n")
	return bp, filepath.Join(dir, "app.db")
}

func repairT_legacyDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, stmt := range []string{
		"PRAGMA foreign_keys=off",
		`CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT)`,
		`CREATE TABLE tasks (id TEXT PRIMARY KEY, user_id TEXT NOT NULL, title TEXT, FOREIGN KEY (user_id) REFERENCES users(id))`,
		`INSERT INTO tasks (id, user_id, title) VALUES ('t1','auth-user-1','existing')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%v\nSQL: %s", err, stmt)
		}
	}
}

func assertSubcmdExit(t *testing.T, want int, fn func()) {
	t.Helper()
	code := clitest.CovT_capExit(t, func() { clitest.CovT_capOutput(t, fn) })
	if code != want {
		t.Fatalf("exit %d, want %d", code, want)
	}
}

// --- Dispatch, loader, helpers, and dotenv errors ---

func TestMigratorFromArgsErrors(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	if _, _, err := migratorFromArgs(nil); err == nil {
		t.Fatal("missing migrations dir should error")
	}
	t.Setenv("DATABASE_URL", "")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_chdir(t, dir)
	if _, _, err := migratorFromArgs(nil); err == nil {
		t.Fatal("missing db url should error")
	}
}

func TestRunMigrateDownConstructErrorExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	assertSubcmdExit(t, 1, func() { runMigrateDown([]string{"2", "--db-url=x.db"}) })
}

func TestRunMigrateStatusConstructErrorExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	assertSubcmdExit(t, 1, func() { runMigrateStatus([]string{"--db-url=x.db"}) })
}

func TestRunMigrateForceConstructErrorExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	assertSubcmdExit(t, 1, func() { runMigrateForce([]string{"1", "--db-url=x.db"}) })
}

func TestRunMigrateDownStatusForceSucceed(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbURL := "--db-url=" + filepath.Join(dir, "x.db")
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{dbURL}) })
	clitest.CovT_capStdout(t, func() { runMigrateStatus([]string{dbURL}) })
	clitest.CovT_capStdout(t, func() { runMigrateDown([]string{"1", dbURL}) })
	clitest.CovT_capStdout(t, func() { runMigrateForce([]string{"1", dbURL}) })
}

func TestRunMigrateGenerateNoAppSpecExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	assertSubcmdExit(t, 2, func() { runMigrateGenerate([]string{"name"}) })
}

func TestRunMigrateUpCreateDBBadDriverExits(t *testing.T) {
	dir := covT_migrationsDir(t)
	assertSubcmdExit(t, 1, func() {
		runMigrateUp([]string{"--create-db", "--driver=nonexistent", "--db-url=" + filepath.Join(dir, "x.db")})
	})
}

func TestLoadMigrationFilesMalformedErrors(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "migrations")
	if err := os.Mkdir(md, 0o755); err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, filepath.Join(md, "001_bad.sql"), "not a migration\n")
	m := migrate.New(nil, migrate.WithDialect(migrate.DialectSQLite))
	if err := loadMigrationFiles(m, md); err == nil {
		t.Fatal("malformed migration should error")
	}
	if err := loadMigrationFiles(m, filepath.Join(dir, "nope")); err == nil {
		t.Fatal("missing dir should error")
	}
}

func TestRunMigrateDispatch(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbURL := "--db-url=" + filepath.Join(dir, "d.db")
	for _, args := range [][]string{{"up", dbURL}, {"status", dbURL}, {"down", "1", dbURL}, {"force", "1", dbURL}} {
		clitest.CovT_capStdout(t, func() { RunMigrate(args) })
	}
}

func TestRunMigrateDefaultsToUp(t *testing.T) {
	dir := covT_migrationsDir(t)
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"up", "--db-url=" + filepath.Join(dir, "d.db")}) })
}

func TestRunMigrateUnknownSubcmdExits(t *testing.T) {
	assertSubcmdExit(t, 2, func() { RunMigrate([]string{"bogus"}) })
}

func TestRunMigrateUpMissingDirExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	assertSubcmdExit(t, 1, func() { runMigrateUp([]string{"--db-url=x.db"}) })
}

func TestRunMigrateForceNoVersionExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	assertSubcmdExit(t, 2, func() { runMigrateForce([]string{"--not-applied"}) })
}

func TestRunMigrateUpCreateDB(t *testing.T) {
	dir := covT_migrationsDir(t)
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{"--create-db", "--db-url=" + filepath.Join(dir, "new.db")}) })
}

func TestMigrateHelperFlags(t *testing.T) {
	if !hasFlag([]string{"--create-db"}, "--create-db") || hasFlag([]string{"x"}, "--create-db") {
		t.Fatal("hasFlag mismatch")
	}
	if migrateDriverForURL([]string{"--driver=postgres"}, "") != "postgres" || migrateDriverForURL(nil, "") != "sqlite3" {
		t.Fatal("migrateDriverForURL mismatch")
	}
	if got, err := getMigrateDBURL([]string{"--db-url=abc"}); err != nil || got != "abc" {
		t.Fatalf("dburl override: %q, %v", got, err)
	}
}

func TestMigrateAcceptsDBFlag(t *testing.T) {
	for in, want := range map[string]string{
		"--db=postgres": "postgres", "--db=postgresql": "postgres", "--db=sqlite": "sqlite3",
		"--db=sqlite3": "sqlite3", "--db=mysql": "mysql", "--driver=postgresql": "postgres",
	} {
		if got := migrateDriverForURL([]string{in}, ""); got != want {
			t.Errorf("migrateDriverForURL(%s) = %q, want %q", in, got, want)
		}
		if got := parseMigrateGenOptions([]string{"n", in}).driver; got != want {
			t.Errorf("parseMigrateGenOptions(%s).driver = %q, want %q", in, got, want)
		}
	}
}

func TestDialectForDriverPureGoSQLite(t *testing.T) {
	for _, d := range []string{"sqlite", "sqlite3"} {
		if got := dialectForDriver(d); got != migrate.DialectSQLite {
			t.Fatalf("%q -> %v, want DialectSQLite", d, got)
		}
	}
	if got := dialectForDriver("postgres"); got != migrate.DialectPostgres {
		t.Fatalf("postgres -> %v, want DialectPostgres", got)
	}
}

func TestGetGroupsRejectsEmpty(t *testing.T) {
	assertSubcmdExit(t, 1, func() { getGroups([]string{"--group="}) })
}

func TestGetGroupsNormal(t *testing.T) {
	if got := getGroups([]string{"--db-url=x"}); got != nil {
		t.Fatalf("want nil, got %v", got)
	}
	if got := getGroups([]string{"--group=knowledge", "--group=search"}); len(got) != 2 || got[0] != "knowledge" || got[1] != "search" {
		t.Fatalf("got %v", got)
	}
}

func TestGetMigrateDBURLFromEnvFile(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	covT_isolateEnvResolution(t)
	clitest.WriteTestFile(t, filepath.Join(dir, ".env"), "DATABASE_URL=fromenv\n")
	if got, err := getMigrateDBURL(nil); err != nil || got != "fromenv" {
		t.Fatalf("got %q, err %v", got, err)
	}
}

func TestEnsureDriverRegistered(t *testing.T) {
	if err := ensureDriverRegistered("sqlite3"); err != nil {
		t.Fatalf("sqlite3: %v", err)
	}
	if err := ensureDriverRegistered("nonexistent-driver"); err == nil {
		t.Fatal("expected error for unregistered driver")
	}
}

func TestRunMigrateGenerateInProcess(t *testing.T) {
	spec := genSpec(t, "  - name: posts\n    table: posts\n    fields:\n      - name: title\n        type: string\n")
	clitest.CovT_capStdout(t, func() { runMigrateGenerate([]string{"create_posts", "--from=" + spec}) })
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(spec), "migrations", "0001_*.sql")); len(matches) == 0 {
		t.Fatal("no migration generated")
	}
	if out := clitest.CovT_capStdout(t, func() { runMigrateGenerate([]string{"noop", "--from=" + spec}) }); !strings.Contains(out, "up to date") {
		t.Fatalf("expected up to date: %s", out)
	}
}

func TestRunMigrateGenerateBadGroupExits(t *testing.T) {
	spec := genSpec(t, "  - name: posts\n    table: posts\n    fields:\n      - name: title\n        type: string\n")
	assertSubcmdExit(t, 2, func() { runMigrateGenerate([]string{"create_posts", "--from=" + spec, "--group=bad name!"}) })
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(spec), "migrations", "*.sql")); len(matches) != 0 {
		t.Fatalf("invalid --group wrote %v", matches)
	}
}

func TestRunMigrateGenerateNoNameExits(t *testing.T) {
	assertSubcmdExit(t, 2, func() { runMigrateGenerate(nil) })
}

func TestParseMigrateGenOptions(t *testing.T) {
	opts := parseMigrateGenOptions([]string{"myname", "--from=bp.yml", "--migrations=m", "--snapshot=s.json", "--driver=postgres", "--unknown"})
	if opts.name != "myname" || opts.from != "bp.yml" || opts.migrationsDir != "m" || opts.snapshotPath != "s.json" || opts.driver != "postgres" {
		t.Fatalf("opts = %#v", opts)
	}
	if def := parseMigrateGenOptions([]string{"n"}); def.snapshotPath != filepath.Join("migrations", "schema.snapshot.json") {
		t.Fatalf("default snapshot = %q", def.snapshotPath)
	}
}

func TestGetMigrateDBURLFromProcessEnv(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	t.Setenv("DATABASE_URL", "from-process-env")
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-process-env" {
		t.Fatalf("process env = %q, %v", got, err)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, ".env"), "DATABASE_URL=from-file\n")
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-process-env" {
		t.Fatalf("process env vs .env = %q, %v", got, err)
	}
	if got, err := getMigrateDBURL([]string{"--db-url=from-flag"}); err != nil || got != "from-flag" {
		t.Fatalf("flag = %q, %v", got, err)
	}
}

func TestGetMigrateDBURLPrefersEnvLocal(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	covT_isolateEnvResolution(t)
	clitest.WriteTestFile(t, filepath.Join(dir, ".env"), "DATABASE_URL=from-dot-env\n")
	clitest.WriteTestFile(t, filepath.Join(dir, ".env.local"), "DATABASE_URL=from-dot-env-local\n")
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-dot-env-local" {
		t.Fatalf("got %q, err=%v", got, err)
	}
}

func TestGetMigrateDBURLHonoursAppEnvFile(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	covT_isolateEnvResolution(t)
	t.Setenv("APP_ENV", "staging")
	clitest.WriteTestFile(t, filepath.Join(dir, ".env"), "DATABASE_URL=from-dot-env\n")
	clitest.WriteTestFile(t, filepath.Join(dir, ".env.staging"), "DATABASE_URL=from-staging\n")
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-staging" {
		t.Fatalf("got %q, err=%v", got, err)
	}
}

func TestRunMigrateAppliesLongSQLLine(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbPath := filepath.Join(dir, "app.db")
	payload := strings.Repeat("x", bufio.MaxScanTokenSize+(6<<10))
	migration := "-- +migrate Version 2\r\n-- +migrate Name long_line\r\n-- +migrate Up\r\n" +
		"INSERT INTO posts (id, title) VALUES ('long', 'start\r\n" + payload + " end');"
	clitest.WriteFileAll(t, filepath.Join(dir, "migrations", "002_long_line.sql"), migration)

	if code, out := runMigrateOut(t, "--db-url="+dbPath); code != -1 || !strings.Contains(out, "Migrations applied") {
		t.Fatalf("exit=%d:\n%.500s", code, out)
	}
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var title string
	if err := db.QueryRow("SELECT title FROM posts WHERE id = 'long'").Scan(&title); err != nil {
		t.Fatal(err)
	}
	if want := "start\n" + payload + " end"; title != want {
		t.Errorf("title len=%d, want %d", len(title), len(want))
	}
}

func TestLoadMigrationFilesRegistersInOrder(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "migrations")
	if err := os.Mkdir(md, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, md, "002_second.sql", 2, "second")
	writeMigration(t, md, "001_first.sql", 1, "first")
	m := migrate.New(sqltest.OpenMemory(t), migrate.WithDialect(migrate.DialectSQLite))
	if err := loadMigrationFiles(m, md); err != nil {
		t.Fatalf("loadMigrationFiles: %v", err)
	}
	st, err := m.Status(context.Background())
	if err != nil || len(st.Pending) != 2 || st.Pending[0].Version != 1 || st.Pending[1].Version != 2 {
		t.Fatalf("pending = %#v, %v", st, err)
	}
}

func TestMigratorFromArgsRunsSQLiteMigration(t *testing.T) {
	dir := covT_migrationsDir(t)
	m, closeDB, err := migratorFromArgs([]string{"--db-url=" + filepath.Join(dir, "test.db")})
	if err != nil {
		t.Fatalf("migratorFromArgs: %v", err)
	}
	defer closeDB()
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if st, err := m.Status(context.Background()); err != nil || len(st.Applied) != 1 || len(st.Pending) != 0 {
		t.Fatalf("status = %#v, %v", st, err)
	}
}

func TestMigratorFromArgsForceBaseline(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbPath := filepath.Join(dir, "force.db")
	m, closeDB, err := migratorFromArgs([]string{"--db-url=" + dbPath})
	if err != nil {
		t.Fatalf("migratorFromArgs: %v", err)
	}
	defer closeDB()
	if err := m.Force(context.Background(), 1, true); err != nil {
		t.Fatalf("Force: %v", err)
	}
	if st, err := m.Status(context.Background()); err != nil || len(st.Applied) != 1 || len(st.Pending) != 0 {
		t.Fatalf("status = %#v, %v", st, err)
	}
	if n := querySQLiteCount(t, dbPath, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='posts'"); n != 0 {
		t.Fatal("Force baseline ran Up SQL")
	}
}

func TestMigratorFromArgsMissingDirExplainsBothSystems(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	_, _, err := migratorFromArgs(nil)
	if err == nil {
		t.Fatal("expected error when migrations/ absent")
	}
	for _, want := range []string{"inline", "RegisterMigrations", "boot", "migrations/*.sql", "migrate generate"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error omits %q:\n%s", want, err)
		}
	}
}

func TestMigrateSurfacesDotEnvParseError(t *testing.T) {
	dir := covT_migrationsDir(t)
	covT_isolateEnvResolution(t)
	bp := filepath.Join(dir, "gofastr.yml")
	clitest.WriteFileAll(t, bp, "app:\n  name: testapp\nentities:\n  - name: tasks\n    table: tasks\n    owner_field: user_id\n    fields:\n      - name: title\n        type: string\n")
	clitest.WriteFileAll(t, filepath.Join(dir, ".env"), "DATABASE_URL=file:app.db\nBAD_LINE\n")

	const wantErr = "dotenv: parse .env: dotenv: line 2: missing '='"
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"status", []string{"status"}}, {"up", []string{"up"}}, {"up-create-db", []string{"up", "--create-db"}},
		{"down", []string{"down"}}, {"force", []string{"force", "1"}}, {"repair", []string{"repair", "--from=" + bp}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := runMigrateOut(t, tc.args...)
			if code != 1 || !strings.Contains(out, wantErr) || strings.Contains(out, "database URL is required") {
				t.Fatalf("migrate %v: exit=%d out=%q", tc.args, code, out)
			}
		})
	}
	dbPath := filepath.Join(dir, "ok.db")
	t.Run("flag-precedence-unaffected", func(t *testing.T) {
		if code, out := runMigrateOut(t, "status", "--db-url="+dbPath); code != -1 || !strings.Contains(out, "Pending: 1") {
			t.Fatalf("exit=%d out=%q", code, out)
		}
	})
	t.Run("env-precedence-unaffected", func(t *testing.T) {
		t.Setenv("DATABASE_URL", dbPath)
		if code, out := runMigrateOut(t, "status"); code != -1 || !strings.Contains(out, "Pending: 1") {
			t.Fatalf("exit=%d out=%q", code, out)
		}
	})
}

func TestMigrateSurfacesDotEnvLayeredParseError(t *testing.T) {
	for _, tc := range []struct{ name, appEnv, badFile string }{
		{"env-local", "", ".env.local"},
		{"app-env", "staging", ".env.staging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := covT_migrationsDir(t)
			covT_isolateEnvResolution(t)
			if tc.appEnv != "" {
				t.Setenv("APP_ENV", tc.appEnv)
			}
			clitest.WriteFileAll(t, filepath.Join(dir, ".env"), "DATABASE_URL=file:app.db\n")
			clitest.WriteFileAll(t, filepath.Join(dir, tc.badFile), "DATABASE_URL=file:override.db\nBAD_LINE\n")
			code, out := runMigrateOut(t, "status")
			if wantErr := "dotenv: parse " + tc.badFile + ": dotenv: line 2: missing '='"; code != 1 || !strings.Contains(out, wantErr) {
				t.Fatalf("%s: exit=%d out=%q", tc.badFile, code, out)
			}
		})
	}
}

// --- Status drift & groups ---

func TestMigrateStatusShowsDrift(t *testing.T) {
	dir := covT_migrationsDir(t)
	md := filepath.Join(dir, "migrations")
	writeMigration(t, md, "002_create_more.sql", 2, "create_more")
	dbURL := "--db-url=" + filepath.Join(dir, "x.db")
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{dbURL}) })

	p := filepath.Join(md, "001_create_posts.sql")
	body, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	clitest.WriteTestFile(t, p, strings.Replace(string(body), "title TEXT", "title TEXT, extra TEXT", 1))
	if err := os.Remove(filepath.Join(md, "002_create_more.sql")); err != nil {
		t.Fatal(err)
	}
	out := clitest.CovT_capStdout(t, func() { runMigrateStatus([]string{dbURL}) })
	for _, want := range []string{"1 create_posts: MODIFIED", "2 create_more: applied, but no file in migrations/ registers it"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
}

const billingMigrationSQL = "-- +migrate Version 2\n-- +migrate Name billing\n-- +migrate Group billing\n-- +migrate Up\nCREATE TABLE IF NOT EXISTS invoices (id TEXT PRIMARY KEY);\n-- +migrate Down\nDROP TABLE IF EXISTS invoices;\n"

func TestMigrateStatusDirtyNamesARunnableGroup(t *testing.T) {
	dir := covT_migrationsDir(t)
	clitest.WriteTestFile(t, filepath.Join(dir, "migrations", "002_billing.sql"), billingMigrationSQL)
	dbPath := filepath.Join(dir, "x.db")
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{"--db-url=" + dbPath}) })
	db, err := sql.Open("sqlite3", "file:"+dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE _migrations SET dirty = TRUE WHERE version = 1 AND group_name = ''`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	out := clitest.CovT_capStdout(t, func() { runMigrateStatus([]string{"--db-url=" + dbPath}) })
	if !strings.Contains(out, "run `gofastr migrate force 1 --group=default`") {
		t.Fatalf("dirty default-group missing --group=default:\n%s", out)
	}
}

func TestMigrateStatusShowsTheGroupOfAPendingMigration(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbPath := filepath.Join(dir, "x.db")
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{"--db-url=" + dbPath}) })
	clitest.WriteTestFile(t, filepath.Join(dir, "migrations", "002_billing.sql"), billingMigrationSQL)
	if out := clitest.CovT_capStdout(t, func() { runMigrateStatus([]string{"--db-url=" + dbPath}) }); !strings.Contains(out, "2 billing [billing]") {
		t.Fatalf("pending named group missing:\n%s", out)
	}
}

// --- Repair subcommand ---

func TestMigrateRepairHelp(t *testing.T) {
	out := clitest.CovT_capStdout(t, func() { RunMigrate([]string{"repair", "--help"}) })
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "repair ") && strings.Contains(line, "--from=<yml>") && strings.Contains(line, "--apply") {
			return
		}
	}
	t.Fatalf("repair help missing entry:\n%s", out)
}

func TestMigrateRepairCleanDBExitsZero(t *testing.T) {
	bp, dbPath := repairT_setup(t)
	if code, out := runMigrateOut(t, "repair", "--from="+bp, "--db-url="+dbPath); code != -1 || !strings.Contains(out, "No stale owner-column foreign keys") {
		t.Fatalf("clean repair: exit=%d\n%s", code, out)
	}
}

func TestMigrateRepairReportsLegacyDB(t *testing.T) {
	bp, dbPath := repairT_setup(t)
	repairT_legacyDB(t, dbPath)
	code, out := runMigrateOut(t, "repair", "--from="+bp, "--db-url="+dbPath)
	if code != 1 || !strings.Contains(out, "tasks.user_id") || !strings.Contains(out, "--apply") {
		t.Fatalf("report-only repair: exit=%d\n%s", code, out)
	}
	if fks := querySQLiteCount(t, "file:"+dbPath, `SELECT COUNT(*) FROM pragma_foreign_key_list('tasks')`); fks != 1 {
		t.Fatalf("report-only rewrote schema: fks=%d", fks)
	}
}

func TestMigrateRepairAppliesAndIsClean(t *testing.T) {
	bp, dbPath := repairT_setup(t)
	repairT_legacyDB(t, dbPath)
	if code, out := runMigrateOut(t, "repair", "--from="+bp, "--db-url="+dbPath, "--apply"); code != -1 || !strings.Contains(out, "rewriting tasks") {
		t.Fatalf("--apply: exit=%d\n%s", code, out)
	}
	if fks := querySQLiteCount(t, "file:"+dbPath, `SELECT COUNT(*) FROM pragma_foreign_key_list('tasks')`); fks != 0 {
		t.Error("stale key survived")
	}
	if rows := querySQLiteCount(t, "file:"+dbPath, `SELECT COUNT(*) FROM tasks`); rows != 1 {
		t.Errorf("rows = %d, want 1", rows)
	}
	if code, out := runMigrateOut(t, "repair", "--from="+bp, "--db-url="+dbPath); code != -1 || !strings.Contains(out, "No stale owner-column foreign keys") {
		t.Fatalf("re-run: exit=%d\n%s", code, out)
	}
}

func TestMigrateRepairNeedsAppSpec(t *testing.T) {
	_, dbPath := repairT_setup(t)
	if code, out := runMigrateOut(t, "repair", "--db-url="+dbPath); code != 2 || !strings.Contains(out, "--from") {
		t.Fatalf("missing --from: exit=%d\n%s", code, out)
	}
}

func TestMigrateRepairFailsWhenTheRescanStillFinds(t *testing.T) {
	bp, dbPath := repairT_setup(t)
	repairT_legacyDB(t, dbPath)
	real := repairStaleOwnerKeys
	repairStaleOwnerKeys = func(context.Context, *sql.DB, []fwmigrate.StaleOwnerFK) error { return nil }
	t.Cleanup(func() { repairStaleOwnerKeys = real })
	if code, out := runMigrateOut(t, "repair", "--from="+bp, "--db-url="+dbPath, "--apply"); code != 1 || !strings.Contains(out, "re-scan still finds") {
		t.Fatalf("rescan failure: exit=%d\n%s", code, out)
	}
}

// --- Live Postgres CLI round-trips ---

func pgTableExists(t *testing.T, dsn, name string) bool {
	t.Helper()
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var reg sql.NullString
	if err := db.QueryRowContext(context.Background(), "SELECT to_regclass($1)", name).Scan(&reg); err != nil {
		t.Fatal(err)
	}
	return reg.Valid
}

func TestCLI_PG_CreateDBThenUp(t *testing.T) {
	target, drop := pgtest.UnusedDSN(t)
	defer drop()
	covT_migrationsDir(t)
	out := clitest.CovT_capStdout(t, func() { RunMigrate([]string{"up", "--create-db", "--db-url=" + target, "--driver=postgres"}) })
	if strings.Contains(strings.ToLower(out), "error") || !pgTableExists(t, target, "public.posts") {
		t.Fatalf("up --create-db failed: %s", out)
	}
}

func TestCLI_PG_Force(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	dbFlag, drv := "--db-url="+dsn, "--driver=postgres"
	covT_migrationsDir(t)
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"up", dbFlag, drv}) })
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"force", "1", "--not-applied", dbFlag, drv}) })
	if st := clitest.CovT_capStdout(t, func() { RunMigrate([]string{"status", dbFlag, drv}) }); !strings.Contains(st, "Applied: 0") || !strings.Contains(st, "create_posts") {
		t.Fatalf("status after force: %s", st)
	}
}

func TestCLI_PG_StatusShowsDirty(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	covT_migrationsDir(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	m := migrate.New(db, migrate.WithDialect(migrate.DialectPostgres))
	m.Register(migrate.Migration{Version: 1, Name: "wedged", Up: "SELECT definitely_not_a_function()", Down: "SELECT 1", NoTransaction: true})
	_ = m.Up(context.Background())
	db.Close()
	if st := clitest.CovT_capStdout(t, func() { RunMigrate([]string{"status", "--db-url=" + dsn, "--driver=postgres"}) }); !strings.Contains(st, "DIRTY") {
		t.Fatalf("status did not flag DIRTY:\n%s", st)
	}
}

func TestRunMigratePostgresRoundTrip(t *testing.T) {
	dsn := pgtest.FreshDatabaseDSN(t)
	dbFlag, drv := "--db-url="+dsn, "--driver=postgres"
	covT_migrationsDir(t)
	if out := clitest.CovT_capStdout(t, func() { RunMigrate([]string{"up", dbFlag, drv}) }); strings.Contains(strings.ToLower(out), "error") || !pgTableExists(t, dsn, "public.posts") {
		t.Fatalf("PG up failed: %s", out)
	}
	if st := clitest.CovT_capStdout(t, func() { RunMigrate([]string{"status", dbFlag, drv}) }); !strings.Contains(st, "Applied: 1") || !strings.Contains(st, "Pending: 0") {
		t.Fatalf("status after up:\n%s", st)
	}
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"down", "1", dbFlag, drv}) })
	if pgTableExists(t, dsn, "public.posts") {
		t.Fatal("PG down did not drop posts")
	}
	if st2 := clitest.CovT_capStdout(t, func() { RunMigrate([]string{"status", dbFlag, drv}) }); !strings.Contains(st2, "Applied: 0") || !strings.Contains(st2, "create_posts") {
		t.Fatalf("status after down:\n%s", st2)
	}
}
