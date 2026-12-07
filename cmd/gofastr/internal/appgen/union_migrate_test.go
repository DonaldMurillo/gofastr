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
)

// unionMigrateApplies builds the generated union app and runs its migrate
// command, which framework.Main adds: the schema lands, nothing serves, and
// a migrate argument the binary does not own is refused with exit 2.
func unionMigrateApplies(t *testing.T, dir string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "union")
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Dir = dir
	build.Env = append(os.Environ(), "GOFLAGS=-mod=mod")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the union app: %v\n%s", err, out)
	}
	dbPath := filepath.Join(t.TempDir(), "migrate.db")
	run := func(args ...string) (string, int) {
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
	for range 2 {
		out, code := run("migrate")
		if code != 0 || !strings.Contains(out, "migrate: schema is up to date") || strings.Contains(out, "Server running at") {
			t.Fatalf("the generated app's migrate exited %d:\n%s", code, out)
		}
	}
	if out, code := run("migrate", "down"); code != 2 {
		t.Fatalf("migrate down exited %d, want 2:\n%s", code, out)
	}
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'authors'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migrate did not create the authors table (count %d, err %v)", n, err)
	}
}
