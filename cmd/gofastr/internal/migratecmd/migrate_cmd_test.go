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
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func TestRunMigrateAppliesLongSQLLine(t *testing.T) {
	dir := covT_migrationsDir(t)
	dbPath := filepath.Join(dir, "app.db")
	const payloadSize = bufio.MaxScanTokenSize + (6 << 10)
	payload := strings.Repeat("x", payloadSize)
	migration := "-- +migrate Version 2\r\n-- +migrate Name long_line\r\n-- +migrate Up\r\n" +
		"INSERT INTO posts (id, title) VALUES ('long', 'start\r\n" + payload + " end');"
	clitest.WriteFileAll(t, filepath.Join(dir, "migrations", "002_long_line.sql"), migration)

	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunMigrate([]string{"--db-url=" + dbPath}) })
	})
	if code != -1 || !strings.Contains(out, "Migrations applied") {
		t.Fatalf("migrate exit = %d, want success:\n%.500s", code, out)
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
		t.Errorf("migrated title differs from expected payload (got %d bytes, want %d)", len(title), len(want))
	}
}

func TestLoadMigrationFilesRegistersInOrder(t *testing.T) {
	dir := t.TempDir()
	migrationsDir := filepath.Join(dir, "migrations")
	if err := os.Mkdir(migrationsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, migrationsDir, "002_second.sql", 2, "second")
	writeMigration(t, migrationsDir, "001_first.sql", 1, "first")

	db := sqltest.OpenMemory(t)
	m := migrate.New(db, migrate.WithDialect(migrate.DialectSQLite))
	if err := loadMigrationFiles(m, migrationsDir); err != nil {
		t.Fatalf("loadMigrationFiles: %v", err)
	}
	status, err := m.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Pending) != 2 || status.Pending[0].Version != 1 || status.Pending[1].Version != 2 {
		t.Fatalf("pending order = %#v", status.Pending)
	}
}

func TestMigratorFromArgsRunsSQLiteMigration(t *testing.T) {
	dir := t.TempDir()
	migrationsDir := filepath.Join(dir, "migrations")
	if err := os.Mkdir(migrationsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, migrationsDir, "001_create_posts.sql", 1, "create_posts")

	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldWD)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "test.db")
	m, closeDB, err := migratorFromArgs([]string{"--db-url=" + dbPath})
	if err != nil {
		t.Fatalf("migratorFromArgs: %v", err)
	}
	defer closeDB()
	if err := m.Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	status, err := m.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Applied) != 1 || len(status.Pending) != 0 {
		t.Fatalf("status = %#v", status)
	}
}

// TestMigratorFromArgsForceBaseline covers the `migrate force <V>` code path
// (migrator construction + Force) without needing the binary on PATH: a force
// with applied=true must mark the version applied WITHOUT running its Up SQL.
func TestMigratorFromArgsForceBaseline(t *testing.T) {
	dir := t.TempDir()
	migrationsDir := filepath.Join(dir, "migrations")
	if err := os.Mkdir(migrationsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, migrationsDir, "001_create_posts.sql", 1, "create_posts")

	oldWD, _ := os.Getwd()
	defer os.Chdir(oldWD)
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(dir, "force.db")
	m, closeDB, err := migratorFromArgs([]string{"--db-url=" + dbPath})
	if err != nil {
		t.Fatalf("migratorFromArgs: %v", err)
	}
	defer closeDB()

	// Baseline version 1 as applied without running it.
	if err := m.Force(context.Background(), 1, true); err != nil {
		t.Fatalf("Force: %v", err)
	}
	status, err := m.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(status.Applied) != 1 || len(status.Pending) != 0 {
		t.Fatalf("after baseline, status = %#v", status)
	}
	// The Up SQL (CREATE TABLE posts) must NOT have run.
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='posts'").Scan(&n); err != nil {
		t.Fatalf("check posts table: %v", err)
	}
	if n != 0 {
		t.Fatal("Force baseline ran the Up SQL — it must only record state")
	}
}

// TestMigratorFromArgsMissingDirExplainsBothSystems pins the error a
// freshly scaffolded app sees: `gofastr init` registers migrations inline
// in Go (entities.RegisterMigrations, applied at boot by main.go), so the
// app has no migrations/ directory, and `gofastr migrate status` used to
// answer "directory 'migrations/' not found", which reads as "wrong place"
// for the exact app this CLI just generated. The error must name both
// migration systems and a way forward.
func TestMigratorFromArgsMissingDirExplainsBothSystems(t *testing.T) {
	clitest.CovT_chdir(t, t.TempDir())
	_, _, err := migratorFromArgs(nil)
	if err == nil {
		t.Fatal("expected an error when the migrations/ directory is absent")
	}
	msg := err.Error()
	for _, want := range []string{
		"inline",             // the system the scaffold actually uses
		"RegisterMigrations", // where the scaffold's migrations live
		"boot",               // when they run
		"migrations/*.sql",   // the system this subcommand reads
		"migrate generate",   // the way to adopt file-based migrations
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("missing-directory error omits %q:\n%s", want, msg)
		}
	}
}

func assertMigrateDotEnvError(t *testing.T, args []string, wantErr string) {
	t.Helper()
	out, code := repairT_run(t, args...)
	if code != 1 {
		t.Fatalf("migrate %v exited %d, want 1:\n%s", args, code, out)
	}
	if !strings.Contains(out, wantErr) {
		t.Fatalf("migrate %v output = %q, want %q", args, out, wantErr)
	}
	if strings.Contains(out, "database URL is required") {
		t.Fatalf("migrate %v blamed missing database URL instead of parse error:\n%s", args, out)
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
		{"status", []string{"status"}},
		{"up", []string{"up"}},
		{"up-create-db", []string{"up", "--create-db"}},
		{"down", []string{"down"}},
		{"force", []string{"force", "1"}},
		{"repair", []string{"repair", "--from=" + bp}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertMigrateDotEnvError(t, tc.args, wantErr)
		})
	}

	dbPath := filepath.Join(dir, "ok.db")
	t.Run("flag-precedence-unaffected", func(t *testing.T) {
		out, code := repairT_run(t, "status", "--db-url="+dbPath)
		if code != -1 || !strings.Contains(out, "Pending: 1") {
			t.Fatalf("--db-url should bypass malformed .env; exit=%d out=%q", code, out)
		}
	})
	t.Run("env-precedence-unaffected", func(t *testing.T) {
		t.Setenv("DATABASE_URL", dbPath)
		out, code := repairT_run(t, "status")
		if code != -1 || !strings.Contains(out, "Pending: 1") {
			t.Fatalf("DATABASE_URL should bypass malformed .env; exit=%d out=%q", code, out)
		}
	})
}

func TestMigrateSurfacesDotEnvLayeredParseError(t *testing.T) {
	for _, tc := range []struct {
		name    string
		appEnv  string
		badFile string
	}{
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

			out, code := repairT_run(t, "status")
			wantErr := "dotenv: parse " + tc.badFile + ": dotenv: line 2: missing '='"
			if code != 1 || !strings.Contains(out, wantErr) {
				t.Fatalf("migrate status with malformed %s: exit=%d out=%q, want %q", tc.badFile, code, out, wantErr)
			}
		})
	}
}

func writeMigration(t *testing.T, dir, name string, version int, migrationName string) {
	t.Helper()
	content := `-- +migrate Version ` + strconv.Itoa(version) + `
-- +migrate Name ` + migrationName + `
-- +migrate Up
CREATE TABLE IF NOT EXISTS posts (id TEXT PRIMARY KEY, title TEXT);
-- +migrate Down
DROP TABLE IF EXISTS posts;
`
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
