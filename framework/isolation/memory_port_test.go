package isolation

import (
	"database/sql"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func activeWorktree(t *testing.T, yml string) *Runtime {
	t.Helper()
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), yml)
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestInMemorySQLiteStaysInMemory(t *testing.T) {
	rt := activeWorktree(t, "isolation:\n  enabled: true\n")
	for _, dsn := range []string{
		":memory:",
		":memory:?_pragma=foreign_keys(1)",
		"file::memory:",
		"file::memory:?cache=shared",
		"file:%3Amemory%3A?cache=shared",
		"file:scratch?mode=memory&cache=shared",
		"file:scratch.db?cache=shared&mode=memory#x",
	} {
		_, got, err := rt.Database("sqlite3", dsn)
		if err != nil || got != dsn {
			t.Errorf("Database(%q) = %q, %v; want it unchanged", dsn, got, err)
		}
		if env := envMap(rt.Env([]string{"DATABASE_URL=" + dsn})); env["DATABASE_URL"] != dsn {
			t.Errorf("Env DATABASE_URL %q became %q", dsn, env["DATABASE_URL"])
		}
	}
	if _, err := os.Stat(filepath.Join(rt.projectDir, ".gofastr")); !os.IsNotExist(err) {
		t.Errorf("an in-memory database created isolation state: %v", err)
	}
}

func TestInMemorySQLiteForgetsRowsBetweenRuns(t *testing.T) {
	rt := activeWorktree(t, "isolation:\n  enabled: true\n")
	for run := range 2 {
		driver, dsn, err := rt.Database("sqlite3", "file::memory:?cache=shared")
		if err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open(driver, dsn)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec("CREATE TABLE notes (id INTEGER)")
		_ = db.Close()
		if err != nil {
			t.Fatalf("run %d: %v; the previous run's in-memory table is on disk", run+1, err)
		}
	}
}

func TestSQLiteFilesKeepTheirIsolatedPath(t *testing.T) {
	rt := activeWorktree(t, "isolation:\n  enabled: true\n")
	dir := filepath.Join(rt.projectDir, ".gofastr", "isolation", rt.ID())
	for dsn, want := range map[string]string{
		"app.db":                                 filepath.Join(dir, "app.db"),
		"data/app.db":                            filepath.Join(dir, "app.db"),
		"app.db?_pragma=busy_timeout(5000)":      filepath.Join(dir, "app.db") + "?_pragma=busy_timeout(5000)",
		"app.db?_timezone=America/New_York":      filepath.Join(dir, "app.db") + "?_timezone=America/New_York",
		"app.db?mode=memory":                     filepath.Join(dir, "app.db") + "?mode=memory",
		"file:app.db?mode=rwc":                   "file:" + filepath.Join(dir, "app.db") + "?mode=rwc",
		"file:app.db?mode=memory&mode=rwc":       "file:" + filepath.Join(dir, "app.db") + "?mode=memory&mode=rwc",
		"file:data/app.db?cache=shared#fragment": "file:" + filepath.Join(dir, "app.db") + "?cache=shared#fragment",
	} {
		if _, got, err := rt.Database("sqlite3", dsn); err != nil || got != want {
			t.Errorf("Database(%q) = %q, %v; want %q", dsn, got, err, want)
		}
	}
}

// With this id, :8080 and :8081 have the same first choice of mapped port.
const clashingID = "wt_338"

func clashingWorktree(t *testing.T, yml string) *Runtime {
	t.Helper()
	clearIsolationEnv(t)
	t.Setenv(envPortPrefix+"8081", "")
	t.Setenv(envPortPrefix+"metrics", "")
	t.Setenv(envID, clashingID)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), yml)
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func mustAddr(t *testing.T, rt *Runtime, addr string) string {
	t.Helper()
	got, err := rt.Addr(addr)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestTwoPortsNeverShareAMapping(t *testing.T) {
	for _, scan := range []string{"20", "0"} {
		rt := clashingWorktree(t, "isolation:\n  enabled: true\n  port:\n    scan: "+scan+"\n")
		if a, b := portHash(rt, 8080), portHash(rt, 8081); a != b {
			t.Fatalf("setup: %s maps the two ports to %d and %d", clashingID, a, b)
		}
		app, metrics := mustAddr(t, rt, ":8080"), mustAddr(t, rt, ":8081")
		if app == metrics {
			t.Errorf("scan %s: :8080 and :8081 both became %s", scan, app)
		}
		if again := mustAddr(t, rt, ":8081"); again != metrics {
			t.Errorf("scan %s: :8081 moved from %s to %s", scan, metrics, again)
		}
	}
}

func TestServicePortsAvoidTheAppPort(t *testing.T) {
	const yml = "isolation:\n  enabled: true\n  services:\n    metrics: 8081\n  env:\n    METRICS_ADDR: \"localhost:{port:metrics}\"\n"
	rt := clashingWorktree(t, yml)
	env := envMap(rt.Env([]string{"PORT=8080"}))
	if env["METRICS_ADDR"] == "localhost:"+env["PORT"] {
		t.Fatalf("the app and its metrics service both got port %s", env["PORT"])
	}
	if want := "localhost:" + env[envPortPrefix+"metrics"]; env["METRICS_ADDR"] != want {
		t.Fatalf("METRICS_ADDR = %q, but the marker says %q", env["METRICS_ADDR"], want)
	}
}

func TestChildAvoidsItsParentsPorts(t *testing.T) {
	const yml = "isolation:\n  enabled: true\n  services:\n    metrics: 8081\n"
	rt := clashingWorktree(t, yml)
	t.Setenv(envApplied, "1")
	t.Setenv(envPortPrefix+"8080", "10044")
	if got := mustAddr(t, rt, ":8081"); got == ":10044" {
		t.Fatal(":8081 took the port the parent gave :8080")
	}

	portTables.Clear()
	rt = clashingWorktree(t, yml)
	t.Setenv(envApplied, "1")
	t.Setenv(envPortPrefix+"8080", "10044")
	t.Setenv(envPortPrefix+"metrics", "10050")
	if got := mustAddr(t, rt, ":8081"); got != ":10050" {
		t.Fatalf(":8081 = %s, want :10050, the port the parent gave the metrics service", got)
	}
}

func portHash(rt *Runtime, base int) int {
	return base + hashInt(rt.id+":"+strconv.Itoa(base), 1000)
}
