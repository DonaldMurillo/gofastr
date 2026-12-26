package migratecmd

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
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
