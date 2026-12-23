package migratecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

func runMigrateOut(t *testing.T, args ...string) (code int, out string) {
	t.Helper()
	out = clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { RunMigrate(args) })
	})
	return code, out
}

func dirNames(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return strings.Join(names, "\n")
}

// `migrate up --db-url="host=... dbname=..."` made a SQLite file of that
// name, printed "Migrations applied" and exited 0; Postgres saw nothing.
func TestMigrateRefusesKeywordDSNWithoutDriver(t *testing.T) {
	const dsn = "host=127.0.0.1 port=1 user=u password=hunter2 dbname=app sslmode=disable"
	dir := covT_migrationsDir(t)
	before := dirNames(t, dir)
	refused := func(name string, args ...string) {
		t.Helper()
		code, out := runMigrateOut(t, args...)
		if code != 2 || !strings.Contains(out, "postgres://") || !strings.Contains(out, "--driver=postgres") {
			t.Errorf("%s: exit %d, want 2 and both ways out named:\n%s", name, code, out)
		}
		if strings.Contains(out, "hunter2") {
			t.Errorf("%s printed the password:\n%s", name, out)
		}
	}
	for _, args := range [][]string{{}, {"up"}, {"up", "--create-db"}, {"down"}, {"status"}, {"force", "1"}, {"repair", "--from=gofastr.yml"}} {
		refused(strings.Join(args, " "), append(args, "--db-url="+dsn)...)
	}
	for _, url := range []string{"dbname=app", "user=u", "host = db dbname = app", "host='db' port=5432", "host=/var/run/postgresql", " host=db"} {
		refused(url, "up", "--db-url="+url)
	}
	t.Setenv("DATABASE_URL", dsn)
	refused("DATABASE_URL", "up")
	if after := dirNames(t, dir); after != before {
		t.Errorf("a refused migrate left files behind:\n%s", after)
	}
	if code, out := runMigrateOut(t, "up", "--driver=postgres"); code != 1 || !strings.Contains(out, "connect") {
		t.Errorf("--driver=postgres: exit %d, want 1 from the refused connection:\n%s", code, out)
	}
}

// The quotes made it a SQLite path: "unable to open database file".
func TestMigrateRefusesAPostgresURLInQuotes(t *testing.T) {
	covT_migrationsDir(t)
	const dsn = "postgres://u:hunter2@127.0.0.1:1/app?sslmode=disable"
	for _, url := range []string{`"` + dsn + `"`, "'" + dsn + "'", " " + dsn, dsn + "\n"} {
		t.Setenv("DATABASE_URL", url)
		for _, args := range [][]string{{"status"}, {"up"}} {
			code, out := runMigrateOut(t, args...)
			if code != 2 || !strings.Contains(out, "quotes or spaces around it") || strings.Contains(out, "hunter2") {
				t.Errorf("DATABASE_URL=%q migrate %v: exit %d, want 2, the cause and no password:\n%s", url, args, code, out)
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
			t.Errorf("%s: exit %d:\n%s", path, code, out)
		}
		if _, err := os.Stat(file); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	if code, out := runMigrateOut(t, "up", "--driver=sqlite", "--db-url=dbname=solo"); code != -1 {
		t.Errorf("--driver=sqlite with a file named dbname=solo: exit %d:\n%s", code, out)
	}
}

// The same string as a spec's app.db.url got SQLite DDL.
func TestGenerateRefusesKeywordDSNWithoutDriver(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	generate := func(driver string) (int, string) {
		t.Helper()
		clitest.WriteTestFile(t, "gofastr.yml", "app:\n  name: testapp\n  db:\n"+driver+"    url: \"host=db dbname=app\"\nentities:\n  - name: posts\n    fields:\n      - name: at\n        type: datetime\n")
		return runMigrateOut(t, "generate", "init", "--from=gofastr.yml")
	}
	code, out := generate("")
	if _, err := os.Stat("migrations"); code != 1 || !strings.Contains(out, "app.db.driver") || !os.IsNotExist(err) {
		t.Fatalf("exit %d, want 1 naming app.db.driver, and no migrations directory (%v):\n%s", code, err, out)
	}
	if code, out := generate("    driver: postgres\n"); code != -1 {
		t.Fatalf("with app.db.driver set: exit %d:\n%s", code, out)
	}
}
