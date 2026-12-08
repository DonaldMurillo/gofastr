package main

import (
	"context"
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

const seedOrderAppSpecYAML = `app:
  name: SeedOrder
  module: example.com/seedorder
  db:
    driver: sqlite
    url: file:seedorder.db
  auth:
    enabled: true
  admin:
    enabled: true
    seed_email: admin@example.com
    seed_password: seed-pw-123
entities:
  - name: posts
    crud: true
    owner_field: owner_id
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: home
    route: /
    title: Home
    body:
      - type: heading
        level: 1
        text: SeedOrder
seed:
  - entity: posts
    rows:
      - title: Owner-scoped seed post
`

func TestAppSpecSeed_OwnerScopedRowsOnFreshDB(t *testing.T) {
	if testing.Short() {
		t.Skip("boots a generated app against a fresh DB")
	}
	clitest.VariantBuild(t, "cmd/gofastr/internal/appgen/appspec_shell_register.go")
	dir, appBin := buildSeedOrderApp(t)
	a := &seedOrderApp{t: t, dir: dir, bin: appBin, dbFile: filepath.Join(dir, "seedorder.db")}
	stop := a.boot()

	// Query the DB file directly: the seed must have written owner-scoped rows
	// stamped with the bootstrap admin's id. With the bug the data-seed hook
	// runs before the admin exists, so the owner-context guard rejects every
	// CreateOne and the table stays empty.
	dbq, err := sql.Open("sqlite3", a.dbFile)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer dbq.Close()
	a.db = dbq
	a.checkOwnedRows()
	a.checkAdminVerified()
	if t.Failed() {
		t.FailNow()
	}
	stop()

	// An admin seeded before email_verified existed is marked on the next
	// boot.
	if !a.rebootVerified(`["admin","user"]`) {
		t.Errorf("an existing bootstrap admin stayed unverified after a boot")
	}
	// An account without the admin role at the seed address was not
	// seeded: someone else registered it, and it must stay unproven.
	if a.rebootVerified(`["user"]`) {
		t.Errorf("the seed marked a non-admin account at the seed address verified")
	}
}

// buildSeedOrderApp generates the seed-order app spec into a module that
// replaces gofastr with this checkout and builds it, returning the module
// directory and the binary.
func buildSeedOrderApp(t *testing.T) (dir, appBin string) {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	dir = t.TempDir()
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		t.Fatalf("repoGoVersion: %v", err)
	}
	goMod := "module example.com/seedorder\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), goMod)
	if err := clitest.CopyGoSum(repoRoot, dir); err != nil {
		t.Fatalf("copy go.sum: %v", err)
	}
	clitest.WriteTestFile(t, filepath.Join(dir, "gofastr.yml"), seedOrderAppSpecYAML)
	appBin = clitest.TestExecutablePath(filepath.Join(dir, "app"))
	for _, args := range [][]string{
		{"run", filepath.Join(repoRoot, "cmd", "gofastr"), "generate", "app", "gofastr.yml"},
		{"mod", "tidy"},
		{"build", "-o", appBin, "."},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", args[0], err, out)
		}
	}
	return dir, appBin
}

// seedOrderApp is the built seed-order app, its database file, and the
// output of every boot.
type seedOrderApp struct {
	t      *testing.T
	dir    string
	bin    string
	dbFile string
	db     *sql.DB
	out    clitest.SyncBuffer
}

// boot starts the app, waits for it to serve, and returns its stop.
func (a *seedOrderApp) boot() (stop func()) {
	t := a.t
	port := clitest.NextE2EPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	app := exec.CommandContext(ctx, a.bin)
	app.Dir = a.dir
	app.Env = append(os.Environ(),
		"PORT=localhost:"+port,
		"DATABASE_URL=file:"+a.dbFile,
		"DB_DRIVER=sqlite3",
		"ADMIN_SEED_PASSWORD=seed-pw-123",
		"JWT_SECRET=test-jwt-secret-for-seed-order",
		"GOFASTR_ISOLATION=off",
	)
	app.Stdout = &a.out
	app.Stderr = &a.out
	clitest.ConfigureTestProcessGroup(app)
	if err := app.Start(); err != nil {
		cancel()
		t.Fatalf("start app: %v", err)
	}
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			_ = clitest.KillTestProcessTree(app)
			_ = app.Wait()
		})
	}
	t.Cleanup(stop)
	waitForBody(t, "http://localhost:"+port+"/", 90*time.Second, &a.out)
	return stop
}

// checkOwnedRows checks that the seed wrote posts owned by the bootstrap
// admin.
func (a *seedOrderApp) checkOwnedRows() {
	t := a.t
	var n int
	if err := a.db.QueryRow("SELECT COUNT(*) FROM posts").Scan(&n); err != nil {
		t.Fatalf("count posts: %v", err)
	}
	if n < 1 {
		t.Errorf("owner-scoped seed rows missing on fresh DB: got %d rows, want >= 1. App output:\n%s", n, a.out.String())
	}
	var ownerID string
	if err := a.db.QueryRow("SELECT owner_id FROM posts LIMIT 1").Scan(&ownerID); err != nil {
		t.Errorf("read owner_id: %v", err)
		return
	}
	if ownerID == "" {
		t.Errorf("seeded post has empty owner_id (admin principal not on context): app output:\n%s", a.out.String())
		return
	}
	// Stronger: the owner must be the bootstrap admin, not some other user.
	var adminID string
	if err := a.db.QueryRow("SELECT id FROM auth_users WHERE email = 'admin@example.com'").Scan(&adminID); err != nil {
		t.Logf("could not read admin id for comparison: %v (non-fatal)", err)
		return
	}
	if adminID != ownerID {
		t.Errorf("seeded post owner_id %q != bootstrap admin id %q", ownerID, adminID)
	}
}

// checkAdminVerified checks that the seed marks the bootstrap admin's
// address verified. The address is the operator's choice; left
// unverified, the first magic link to it claims the account and clears
// the seeded password.
func (a *seedOrderApp) checkAdminVerified() {
	var verified bool
	if err := a.db.QueryRow("SELECT email_verified FROM auth_users WHERE email = 'admin@example.com'").Scan(&verified); err != nil {
		a.t.Errorf("read admin email_verified: %v", err)
	} else if !verified {
		a.t.Errorf("bootstrap admin seeded with email_verified = false; a magic link would claim it and clear its password")
	}
}

// rebootVerified resets the admin row with roles, boots again, and reads
// back email_verified.
func (a *seedOrderApp) rebootVerified(roles string) bool {
	t := a.t
	t.Helper()
	if _, err := a.db.Exec("UPDATE auth_users SET email_verified = 0, roles = ? WHERE email = 'admin@example.com'", roles); err != nil {
		t.Fatalf("reset admin row: %v", err)
	}
	a.boot()()
	var v bool
	if err := a.db.QueryRow("SELECT email_verified FROM auth_users WHERE email = 'admin@example.com'").Scan(&v); err != nil {
		t.Fatalf("read admin email_verified: %v", err)
	}
	return v
}
