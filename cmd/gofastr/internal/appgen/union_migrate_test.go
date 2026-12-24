package appgen

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
)

// unionMigrateApplies builds the generated union app and runs its migrate
// command, which framework.Main adds: the schema lands, nothing serves, and
// a migrate argument the binary does not own is refused with exit 2.
func unionMigrateApplies(t *testing.T, dir string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "migrate.db")
	run := unionBinary(t, dir, dbPath)
	for i := range 2 {
		out, code := run("migrate")
		if code != 0 || !strings.Contains(out, "migrate: schema is up to date") || strings.Contains(out, "Server running at") {
			t.Fatalf("the generated app's migrate exited %d:\n%s", code, out)
		}
		if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM currencies`); n != 1 {
			t.Fatalf("after migrate run %d the seeded currencies table holds %d rows, want 1", i+1, n)
		}
	}
	if out, code := run("migrate", "down"); code != 2 {
		t.Fatalf("migrate down exited %d, want 2:\n%s", code, out)
	}
	if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'authors'`); n != 1 {
		t.Fatalf("migrate did not create the authors table (count %d)", n)
	}
	unionSeedIsWholeOrAbsent(t, dbPath, run)
}

// unionBinary builds the union app and returns a run of it on dbPath,
// which gives its output and exit code.
func unionBinary(t *testing.T, dir, dbPath string) func(args ...string) (string, int) {
	t.Helper()
	bin := clitest.TestExecutablePath(filepath.Join(t.TempDir(), "union"))
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the union app: %v\n%s", err, out)
	}
	return func(args ...string) (string, int) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "DATABASE_URL=file:"+dbPath, "PORT=127.0.0.1:0")
		out, err := cmd.CombinedOutput()
		if ctx.Err() != nil {
			t.Fatalf("%v ran for a minute: the generated app served instead of exiting:\n%s", args, out)
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		if err != nil {
			t.Fatalf("run %v: %v", args, err)
		}
		return string(out), 0
	}
}

// unionSeedIsWholeOrAbsent stops the seed of the invoices table at its
// fourth row. A start after that skips a table that has rows, so the three
// before it must go too, with their audit entries, and the next start must
// write them all.
func unionSeedIsWholeOrAbsent(t *testing.T, dbPath string, run func(args ...string) (string, int)) {
	t.Helper()
	whole := unionMigrateCount(t, dbPath, `SELECT count(*) FROM invoices`)
	unionExec(t, dbPath, `DELETE FROM invoices`, `DELETE FROM audit_log`,
		`CREATE TRIGGER fourth_refused BEFORE INSERT ON invoices WHEN (SELECT count(*) FROM invoices) = 3
			BEGIN SELECT RAISE(ABORT, 'the disk is full'); END`)
	if out, code := run("migrate"); code != 1 || !strings.Contains(out, "seed invoices row 4") {
		t.Fatalf("a seed whose fourth row fails exited %d, want 1 and the row named:\n%s", code, out)
	}
	for _, table := range []string{"invoices", "audit_log"} {
		if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM `+table); n != 0 {
			t.Errorf("the failed seed left %d rows in %s", n, table)
		}
	}
	unionExec(t, dbPath, `DROP TRIGGER fourth_refused`)
	if out, code := run("migrate"); code != 0 {
		t.Fatalf("the start after the failed seed exited %d:\n%s", code, out)
	}
	if n := unionMigrateCount(t, dbPath, `SELECT count(*) FROM invoices`); n != whole || n < 4 {
		t.Errorf("the start after the failed seed left %d of %d invoices", n, whole)
	}
}

func unionExec(t *testing.T, dbPath string, statements ...string) {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func unionMigrateCount(t *testing.T, dbPath, query string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(query).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}
