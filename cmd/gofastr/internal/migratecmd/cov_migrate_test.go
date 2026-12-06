package migratecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/migrate"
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

func TestRunMigrateDispatch(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbURL := "--db-url=" + filepath.Join(dir, "d.db")
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"up", dbURL}) })
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"status", dbURL}) })
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"down", "1", dbURL}) })
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"force", "1", dbURL}) })
}

func TestRunMigrateDefaultsToUp(t *testing.T) {
	dir := covT_migrationsDir(t)
	clitest.CovT_capStdout(t, func() { RunMigrate([]string{"up", "--db-url=" + filepath.Join(dir, "d.db")}) })
}

func TestRunMigrateUnknownSubcmdExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capOutput(t, func() { RunMigrate([]string{"bogus"}) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunMigrateUpMissingDirExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { runMigrateUp([]string{"--db-url=x.db"}) })
	})
	if code != 1 {
		t.Fatalf("want 1 got %d", code)
	}
}

func TestRunMigrateForceNoVersionExits(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { runMigrateForce([]string{"--not-applied"}) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunMigrateUpCreateDB(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbURL := "--db-url=" + filepath.Join(dir, "new.db")
	clitest.CovT_capStdout(t, func() { runMigrateUp([]string{"--create-db", dbURL}) })
}

func TestMigrateHelperFlags(t *testing.T) {
	if !hasFlag([]string{"--create-db"}, "--create-db") {
		t.Fatal("hasFlag true")
	}
	if hasFlag([]string{"x"}, "--create-db") {
		t.Fatal("hasFlag false")
	}
	if migrateDriverForURL([]string{"--driver=postgres"}, "") != "postgres" {
		t.Fatal("driver override")
	}
	if migrateDriverForURL(nil, "") != "sqlite3" {
		t.Fatal("driver default")
	}
	if got, err := getMigrateDBURL([]string{"--db-url=abc"}); err != nil || got != "abc" {
		t.Fatalf("dburl override: got=%q err=%v", got, err)
	}
}

// migrate --help documents --db=; it selects the driver like --driver=,
// through init's alias table, never falling back to SQLite.
func TestMigrateAcceptsDBFlag(t *testing.T) {
	for in, want := range map[string]string{
		"--db=postgres":       "postgres",
		"--db=postgresql":     "postgres",
		"--db=sqlite":         "sqlite3",
		"--db=sqlite3":        "sqlite3",
		"--db=mysql":          "mysql",
		"--driver=postgresql": "postgres",
	} {
		if got := migrateDriverForURL([]string{in}, ""); got != want {
			t.Errorf("migrateDriverForURL(%s) = %q, want %q", in, got, want)
		}
		if got := parseMigrateGenOptions([]string{"n", in}).driver; got != want {
			t.Errorf("migrate generate %s: driver = %q, want %q", in, got, want)
		}
	}
}

// TestDialectForDriverPureGoSQLite selects the SQLite dialect for BOTH the
// mattn/go-sqlite3 driver name ("sqlite3") and the pure-Go engine name
// ("sqlite"). Before the helper, only "sqlite3" matched and "sqlite" fell
// through to the Postgres default, so a CLI build linking the pure-Go
// driver ran Postgres-dialect SQL against a SQLite database.
func TestDialectForDriverPureGoSQLite(t *testing.T) {
	for _, d := range []string{"sqlite", "sqlite3"} {
		if got := dialectForDriver(d); got != migrate.DialectSQLite {
			t.Fatalf("driver %q → dialect %v, want DialectSQLite", d, got)
		}
	}
	if got := dialectForDriver("postgres"); got != migrate.DialectPostgres {
		t.Fatalf("driver postgres → dialect %v, want DialectPostgres", got)
	}
}

func TestGetGroupsRejectsEmpty(t *testing.T) {
	// --group= with empty value must exit 1.
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { getGroups([]string{"--group="}) })
	})
	if code != 1 {
		t.Fatalf("want exit 1 for empty --group=, got %d", code)
	}
}

func TestGetGroupsNormal(t *testing.T) {
	// No --group at all → nil (the no-args "all groups" default).
	if got := getGroups([]string{"--db-url=x"}); got != nil {
		t.Fatalf("want nil, got %v", got)
	}
	// Valid group names collected.
	if got := getGroups([]string{"--group=knowledge", "--group=search"}); len(got) != 2 || got[0] != "knowledge" || got[1] != "search" {
		t.Fatalf("got %v", got)
	}
}

// covT_isolateEnvResolution clears the ambient environment that
// getMigrateDBURL consults, so a test asserting file precedence measures the
// files it wrote rather than whatever the developer happens to have exported.
//
// A developer with `export DATABASE_URL=…` ran these against a different
// database than CI did: the process env outranks every file, so the assertion
// that .env.local beats .env never reached either file. The test failed for a
// reason that had nothing to do with the rule it names.
func covT_isolateEnvResolution(t *testing.T) {
	t.Helper()
	t.Setenv("DATABASE_URL", "")
	t.Setenv("APP_ENV", "")
}

func TestGetMigrateDBURLFromEnvFile(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	covT_isolateEnvResolution(t)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("DATABASE_URL=fromenv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := getMigrateDBURL(nil); err != nil || got != "fromenv" {
		t.Fatalf("got %q, err %v", got, err)
	}
}

func TestEnsureDriverRegistered(t *testing.T) {
	if err := ensureDriverRegistered("sqlite3"); err != nil {
		t.Fatalf("sqlite3 should be registered: %v", err)
	}
	if err := ensureDriverRegistered("nonexistent-driver"); err == nil {
		t.Fatal("expected error for unregistered driver")
	}
}

func TestRunMigrateGenerateInProcess(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	bp := filepath.Join(dir, "gofastr.yml")
	appSpec := `app:
  name: testapp
entities:
  - name: posts
    table: posts
    fields:
      - name: title
        type: string
`
	if err := os.WriteFile(bp, []byte(appSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_capStdout(t, func() { runMigrateGenerate([]string{"create_posts", "--from=" + bp}) })
	matches, _ := filepath.Glob(filepath.Join(dir, "migrations", "0001_*.sql"))
	if len(matches) == 0 {
		t.Fatal("no migration generated")
	}
	// Second run with no schema change → up to date.
	out := clitest.CovT_capStdout(t, func() { runMigrateGenerate([]string{"noop", "--from=" + bp}) })
	if !strings.Contains(out, "up to date") {
		t.Fatalf("expected up to date: %s", out)
	}
}

func TestRunMigrateGenerateBadGroupExits(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	bp := filepath.Join(dir, "gofastr.yml")
	appSpec := `app:
  name: testapp
entities:
  - name: posts
    table: posts
    fields:
      - name: title
        type: string
`
	if err := os.WriteFile(bp, []byte(appSpec), 0o644); err != nil {
		t.Fatal(err)
	}
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capOutput(t, func() {
			runMigrateGenerate([]string{"create_posts", "--from=" + bp, "--group=bad name!"})
		})
	})
	if code != 2 {
		t.Fatalf("want exit 2 for invalid --group, got %d", code)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "migrations", "*.sql"))
	if len(matches) != 0 {
		t.Fatalf("invalid --group should not write a migration file, got %v", matches)
	}
}

func TestRunMigrateGenerateNoNameExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capOutput(t, func() { runMigrateGenerate(nil) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestParseMigrateGenOptions(t *testing.T) {
	opts := parseMigrateGenOptions([]string{"myname", "--from=bp.yml", "--migrations=m", "--snapshot=s.json", "--driver=postgres", "--unknown"})
	if opts.name != "myname" || opts.from != "bp.yml" || opts.migrationsDir != "m" || opts.snapshotPath != "s.json" || opts.driver != "postgres" {
		t.Fatalf("opts = %#v", opts)
	}
	def := parseMigrateGenOptions([]string{"n"})
	if def.snapshotPath != filepath.Join("migrations", "schema.snapshot.json") {
		t.Fatalf("default snapshot = %q", def.snapshotPath)
	}
}

// The docs promise the 12-factor pattern: `export DATABASE_URL=…` must reach
// `gofastr migrate` without a .env file. Precedence follows the framework's
// dotenv rule: flag beats process env beats .env file.
func TestGetMigrateDBURLFromProcessEnv(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	t.Setenv("DATABASE_URL", "from-process-env")
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-process-env" {
		t.Fatalf("exported DATABASE_URL ignored, got %q err %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("DATABASE_URL=from-file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-process-env" {
		t.Fatalf("process env must beat the .env file, got %q err %v", got, err)
	}
	if got, err := getMigrateDBURL([]string{"--db-url=from-flag"}); err != nil || got != "from-flag" {
		t.Fatalf("flag must beat everything, got %q err %v", got, err)
	}
}

// `gofastr migrate` used to read ".env" alone, ignoring .env.local, the
// HIGHEST-precedence file and the documented place to point a checkout at a
// local database. The CLI then migrated one database while the app it was
// migrating for opened another, with both files sitting in the same directory
// saying different things.
func TestGetMigrateDBURLPrefersEnvLocal(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	covT_isolateEnvResolution(t)
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("DATABASE_URL=from-dot-env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.local"), []byte("DATABASE_URL=from-dot-env-local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-dot-env-local" {
		t.Fatalf("getMigrateDBURL() = %q (err=%v), want from-dot-env-local — .env.local outranks .env, "+
			"so the CLI would migrate a different database than the app opens", got, err)
	}
}

// APP_ENV selects a middle-precedence file that NewApp loads and the CLI did
// not, so `APP_ENV=staging gofastr migrate` migrated the dev database.
func TestGetMigrateDBURLHonoursAppEnvFile(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	covT_isolateEnvResolution(t)
	t.Setenv("APP_ENV", "staging")
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("DATABASE_URL=from-dot-env\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.staging"), []byte("DATABASE_URL=from-staging\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := getMigrateDBURL(nil); err != nil || got != "from-staging" {
		t.Fatalf("getMigrateDBURL() = %q (err=%v), want from-staging — .env.<APP_ENV> outranks .env", got, err)
	}
}
