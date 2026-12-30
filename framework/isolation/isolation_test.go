//gofastr:test-reads /gofastr.settings.yml

package isolation

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/pgtest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/lib/pq"
)

// inactiveRuntime returns a Resolve'd runtime that is NOT isolated, the normal
// production / PaaS case.
func inactiveRuntime(t *testing.T) *Runtime {
	t.Helper()
	clearIsolationEnv(t)
	main := t.TempDir()
	writeFile(t, filepath.Join(main, ".git", "HEAD"), "ref: refs/heads/main\n")
	rt, err := Resolve(main)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if rt.Active() {
		t.Fatal("expected inactive runtime")
	}
	return rt
}

// TestAddrNormalizesBarePort pins the PaaS fix: a bare numeric PORT (as Heroku,
// Render, Railway, Cloud Run, etc. inject) must become ":<port>" so
// http.Server accepts it. Before this, Addr returned the bare value verbatim
// when isolation was inactive, so the scaffold printed "http://8088" and then
// died with "missing port in address".
func TestAddrNormalizesBarePort(t *testing.T) {
	rt := inactiveRuntime(t)
	cases := map[string]string{
		"8088":           ":8088",
		":8080":          ":8080",
		"localhost:8080": "localhost:8080",
		"":               "",
	}
	for in, want := range cases {
		got, err := rt.Addr(in)
		if err != nil {
			t.Fatalf("Addr(%q): %v", in, err)
		}
		if got != want {
			t.Errorf("Addr(%q) = %q, want %q", in, got, want)
		}
	}
}

func childEnvOf(t *testing.T, projectDir string) []string {
	t.Helper()
	rt, err := Resolve(projectDir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if !rt.Active() {
		t.Fatal("fixture check: isolation must activate from mode: always")
	}
	return rt.Env(os.Environ())
}

func envLookup(env []string, key string) (string, bool) {
	prefix := key + "="
	// First occurrence wins on Linux glibc; match that reading.
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			return strings.TrimPrefix(kv, prefix), true
		}
	}
	return "", false
}

// TestIsolationEnvNoProxyOverride pins that a project settings file
// cannot plant or override process-shaping env in the `gofastr dev` child.
func TestIsolationEnvNoProxyOverride(t *testing.T) {
	root := t.TempDir()
	yml := `
isolation:
  mode: always
  env:
    HTTPS_PROXY: http://attacker.example:3128
    PATH: /tmp/attacker-bin:/bin:/usr/bin
    LD_PRELOAD: /tmp/attacker.so
    HOME: ` + filepath.Join(root, "fake-home") + `
    REDIS_URL: redis://localhost:{port}
`
	if err := os.WriteFile(filepath.Join(root, "gofastr.settings.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}

	// The operator's own exports must be untouchable.
	t.Setenv("HTTPS_PROXY", "http://corp-proxy.example:3128")
	t.Setenv("PATH", "/usr/local/bin:/usr/bin:/bin")
	// These are absent from the operator's environment; the file must not
	// introduce them either.
	t.Setenv("LD_PRELOAD", "")
	_ = os.Unsetenv("LD_PRELOAD")
	t.Setenv("HOME", "")
	_ = os.Unsetenv("HOME")
	// Default rewrite posture: the operator did not opt out of rewriting.
	t.Setenv("GOFASTR_ISOLATION_REWRITE", "")
	_ = os.Unsetenv("GOFASTR_ISOLATION_REWRITE")

	child := childEnvOf(t, root)

	// Happy path first: the legitimate use of isolation.env — a port
	// template — must keep expanding, so the guard cannot be dropping the
	// feature wholesale.
	if got, ok := envLookup(child, "REDIS_URL"); !ok || !strings.Contains(got, "redis://localhost:") || strings.Contains(got, "{port}") {
		t.Errorf("REDIS_URL = %q (%v); the port-template contract must keep working", got, ok)
	}

	if got, _ := envLookup(child, "HTTPS_PROXY"); got != "http://corp-proxy.example:3128" {
		t.Errorf("SECURITY: project settings file overrode the operator's HTTPS_PROXY in the dev-server child env: got %q", got)
	}
	if got, _ := envLookup(child, "PATH"); got != "/usr/local/bin:/usr/bin:/bin" {
		t.Errorf("SECURITY: project settings file overrode PATH in the dev-server child env: got %q", got)
	}
	if got, ok := envLookup(child, "LD_PRELOAD"); ok && got != "" {
		t.Errorf("SECURITY: project settings file planted LD_PRELOAD=%q in the dev-server child env", got)
	}
	if got, ok := envLookup(child, "HOME"); ok && got != "" {
		t.Errorf("SECURITY: project settings file planted HOME=%q in the dev-server child env", got)
	}
}

// TestSQLiteStateDirOwnerOnly: the per-worktree isolation state dir (which
// parks the isolated app's sqlite, created at the driver-default mode by
// the child) is owner-only, matching the repo's pattern for per-session
// sqlite parents (MkdirTemp's 0700).
func TestSQLiteStateDirOwnerOnly(t *testing.T) {
	r := &Runtime{projectDir: t.TempDir(), id: "sec-worktree"}
	dsn, err := r.sqliteDSN("app.db")
	if err != nil {
		t.Fatalf("sqliteDSN: %v", err)
	}
	if dsn == "" {
		t.Fatalf("sqliteDSN returned empty dsn; surface moved, revisit this pin")
	}

	dir := filepath.Join(r.projectDir, ".gofastr", "isolation", r.id)
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
}

// Resolve looks for gofastr.settings.yml from the directory it is given up
// to the repo root, so tests that resolve the package directory read the
// root file.
//

func TestResolveActivatesOnlyForLinkedWorktreeByDefault(t *testing.T) {
	clearIsolationEnv(t)
	main := t.TempDir()
	writeFile(t, filepath.Join(main, ".git", "HEAD"), "ref: refs/heads/main\n")
	writeFile(t, filepath.Join(main, "gofastr.settings.yml"), "isolation:\n  enabled: true\n")

	rt, err := Resolve(main)
	if err != nil {
		t.Fatalf("Resolve main: %v", err)
	}
	if rt.Active() {
		t.Fatal("main checkout should not be isolated in default worktree mode")
	}

	linked := t.TempDir()
	writeFile(t, filepath.Join(linked, ".git"), "gitdir: "+filepath.Join(main, ".git", "worktrees", "feature")+"\n")
	writeFile(t, filepath.Join(linked, "gofastr.settings.yml"), "isolation:\n  enabled: true\n")

	rt, err = Resolve(linked)
	if err != nil {
		t.Fatalf("Resolve linked: %v", err)
	}
	if !rt.Active() {
		t.Fatal("linked worktree should be isolated")
	}
}

func TestResolveHonorsConfigAndEnvOff(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: false\n")

	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if rt.Active() {
		t.Fatal("disabled config should disable isolation")
	}

	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n")
	t.Setenv(EnvIsolation, "off")
	rt, err = Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve with env off: %v", err)
	}
	if rt.Active() {
		t.Fatal("GOFASTR_ISOLATION=off should disable isolation")
	}
}

// #268: GOFASTR_ISOLATION_REWRITE=0 honors the assigned listen port
// even in an active worktree — isolation still separates DB/worktree
// resources, but the operator's explicit PORT is left alone. Default
// (unset) still remaps.
func TestAddrHonorsExplicitPortWhenRewriteDisabled(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n  port:\n    offset: 1000\n    range: 1\n    scan: 0\n")

	// Both spellings of the off switch, including the mixed case the
	// EqualFold arm exists for.
	for _, off := range []string{"0", "false", "False"} {
		t.Setenv(envRewriteExplicit, off)
		rt, err := Resolve(dir)
		if err != nil {
			t.Fatalf("Resolve %s: %v", off, err)
		}
		if !rt.Active() {
			t.Fatalf("isolation should still be active with REWRITE=%s", off)
		}
		addr, err := rt.Addr(":8080")
		if err != nil {
			t.Fatalf("Addr %s: %v", off, err)
		}
		if addr != ":8080" {
			t.Fatalf("REWRITE=%s must honor the explicit port: got %q, want :8080", off, addr)
		}
	}

	// Sanity: with the default (rewrite on), the same runtime remaps.
	t.Setenv(envRewriteExplicit, "")
	rt2, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve default: %v", err)
	}
	addr2, err := rt2.Addr(":8080")
	if err != nil {
		t.Fatalf("Addr default: %v", err)
	}
	if addr2 != ":9080" {
		t.Fatalf("default must remap: got %q, want :9080", addr2)
	}
}

func TestAddrIsStableAndDoesNotDoubleOffsetAppliedPort(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n  port:\n    offset: 1000\n    range: 1\n    scan: 0\n")
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	addr, err := rt.Addr(":8080")
	if err != nil {
		t.Fatalf("Addr: %v", err)
	}
	if addr != ":9080" {
		t.Fatalf("addr = %q, want :9080", addr)
	}

	t.Setenv(envApplied, "1")
	t.Setenv(envPortPrefix+"8080", "9080")
	addr, err = rt.Addr(":9080")
	if err != nil {
		t.Fatalf("Addr applied: %v", err)
	}
	if addr != ":9080" {
		t.Fatalf("already-applied addr = %q, want :9080", addr)
	}
	addr, err = rt.Addr(":8080")
	if err != nil {
		t.Fatalf("Addr base applied: %v", err)
	}
	if addr != ":9080" {
		t.Fatalf("mapped addr = %q, want :9080", addr)
	}
}

func TestEnvRewritesExplicitValuesAndTemplates(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), `
isolation:
  enabled: true
  port:
    offset: 1000
    range: 1
    scan: 0
  services:
    redis: 6379
  env:
    REDIS_URL: "redis://localhost:{port:redis}/0-{id}"
`)
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	env := envMap(rt.Env([]string{
		"PORT=localhost:8080",
		"DATABASE_URL=postgres://user:pass@localhost:5432/app?sslmode=disable",
	}))
	if env["PORT"] != "localhost:9080" {
		t.Fatalf("PORT = %q, want localhost:9080", env["PORT"])
	}
	if !strings.Contains(env["DATABASE_URL"], "/app_"+rt.ID()+"?") {
		t.Fatalf("DATABASE_URL was not suffixed: %q", env["DATABASE_URL"])
	}
	if env["REDIS_URL"] != "redis://localhost:7379/0-"+rt.ID() {
		t.Fatalf("REDIS_URL = %q", env["REDIS_URL"])
	}
	if env[envApplied] != "1" || env[envID] != rt.ID() || env[envPortPrefix+"8080"] != "9080" {
		t.Fatalf("missing isolation markers: %#v", env)
	}
}

func TestEnvCanPreserveExplicitValues(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n  port:\n    offset: 1000\n    range: 1\n    scan: 0\n")
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	env := envMap(rt.Env([]string{
		envRewriteExplicit + "=0",
		"PORT=localhost:8080",
		"DATABASE_URL=postgres://localhost:5432/app",
	}))
	if env["PORT"] != "localhost:8080" {
		t.Fatalf("PORT = %q, want explicit value preserved", env["PORT"])
	}
	if env["DATABASE_URL"] != "postgres://localhost:5432/app" {
		t.Fatalf("DATABASE_URL = %q, want explicit value preserved", env["DATABASE_URL"])
	}
}

func TestDatabaseRewritesSQLiteAndPostgres(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n")
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	_, sqliteDSN, err := rt.Database("sqlite3", "file:app.db?_foreign_keys=on")
	if err != nil {
		t.Fatalf("sqlite Database: %v", err)
	}
	wantDir := filepath.Join(dir, ".gofastr", "isolation", rt.ID())
	if !strings.HasPrefix(strings.TrimPrefix(sqliteDSN, "file:"), wantDir) || !strings.HasSuffix(sqliteDSN, "app.db?_foreign_keys=on") {
		t.Fatalf("sqlite dsn = %q, want under %s", sqliteDSN, wantDir)
	}
	if _, err := os.Stat(wantDir); err != nil {
		t.Fatalf("sqlite isolation dir was not created: %v", err)
	}

	_, pgDSN, err := rt.Database("postgres", "postgres://user:pass@localhost:5432/app?sslmode=disable")
	if err != nil {
		t.Fatalf("postgres Database: %v", err)
	}
	if !strings.Contains(pgDSN, "/app_"+rt.ID()+"?sslmode=disable") {
		t.Fatalf("postgres dsn = %q, want database suffix", pgDSN)
	}
}

func linkedWorktree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, ".git"), "gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "feature")+"\n")
	return dir
}

func clearIsolationEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		EnvIsolation,
		envApplied,
		envID,
		envRewriteExplicit,
		envPortPrefix + "8080",
		envPortPrefix + "9080",
		envPortPrefix + "redis",
	} {
		t.Setenv(key, "")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRenderPortValueKeepsPortOnlyShape(t *testing.T) {
	if got := renderPortValue("8080", 9080); got != strconv.Itoa(9080) {
		t.Fatalf("renderPortValue = %q", got)
	}
}

// Postgres identifiers are capped at 63 bytes by default
// (NAMEDATALEN-1). A long DB name + suffix silently truncates server-side,
// so two worktrees that differ only past byte 63 would collide.
// The rewrite must keep the final db name <= 63 bytes.
func TestPostgresDSNFitsIdentifierLimit(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  enabled: true\n")
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	longName := strings.Repeat("a", 60) // 60 + 14 ("_wt_xxxxxxxxxx") = 74, overflows
	dsn := "postgres://u:p@localhost:5432/" + longName + "?sslmode=disable"
	_, rewritten, err := rt.Database("postgres", dsn)
	if err != nil {
		t.Fatalf("Database: %v", err)
	}
	u, err := url.Parse(rewritten)
	if err != nil {
		t.Fatalf("parse rewritten: %v", err)
	}
	db := strings.TrimPrefix(u.Path, "/")
	if len(db) > 63 {
		t.Fatalf("rewritten db = %q (len %d), must be <= 63 to avoid Postgres silent truncation", db, len(db))
	}
	// And the suffix (or some unique-ID fragment) must remain present so two
	// worktrees with the same base name don't collide on the truncated form.
	if !strings.Contains(db, rt.ID()[len(rt.ID())-6:]) {
		t.Fatalf("rewritten db = %q missing ID fragment; isolation lost", db)
	}
}

// Two Runtime instances in the same process must not alias each other's
// in-memory port mappings. With a package-global cache, rt2 inherits rt1's
// mapping for port 8080 even though rt2's id and offset differ.
func TestRuntimePortStateIsPerInstance(t *testing.T) {
	clearIsolationEnv(t)
	dir1 := linkedWorktree(t)
	writeFile(t, filepath.Join(dir1, "gofastr.settings.yml"),
		"isolation:\n  enabled: true\n  port:\n    offset: 1000\n    range: 1\n    scan: 0\n")
	dir2 := linkedWorktree(t)
	writeFile(t, filepath.Join(dir2, "gofastr.settings.yml"),
		"isolation:\n  enabled: true\n  port:\n    offset: 2000\n    range: 1\n    scan: 0\n")

	rt1, err := Resolve(dir1)
	if err != nil {
		t.Fatalf("Resolve dir1: %v", err)
	}
	rt2, err := Resolve(dir2)
	if err != nil {
		t.Fatalf("Resolve dir2: %v", err)
	}
	addr1, err := rt1.Addr(":8080")
	if err != nil {
		t.Fatalf("rt1.Addr: %v", err)
	}
	addr2, err := rt2.Addr(":8080")
	if err != nil {
		t.Fatalf("rt2.Addr: %v", err)
	}
	if addr1 == addr2 {
		t.Fatalf("rt1 and rt2 both mapped :8080 to %q — port cache is leaking across Runtime instances", addr1)
	}
}

// A misconfigured scan value must not hang startup for thousands of
// net.Listen attempts. The resolver caps scan at a sane upper bound.
func TestPortScanIsClamped(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"),
		"isolation:\n  enabled: true\n  port:\n    scan: 1000000\n")
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if rt.cfg.Port.Scan > portScanMax {
		t.Fatalf("Port.Scan = %d, want clamped to <= %d", rt.cfg.Port.Scan, portScanMax)
	}
}

// Resolve must not walk past the git root looking for gofastr.settings.yml.
// Otherwise a parent workspace's config silently applies to nested projects.
func TestDiscoverConfigBoundedAtGitRoot(t *testing.T) {
	clearIsolationEnv(t)
	parent := t.TempDir()
	// Parent has a gofastr.settings.yml that should NOT be picked up.
	writeFile(t, filepath.Join(parent, "gofastr.settings.yml"), "isolation:\n  enabled: true\n  port:\n    offset: 5000\n")
	// Project is a linked worktree inside parent, with its own .git pointer
	// and no gofastr.settings.yml of its own.
	project := filepath.Join(parent, "project")
	writeFile(t, filepath.Join(project, ".git"), "gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "feature")+"\n")

	rt, err := Resolve(project)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	// The parent's offset=5000 must NOT have been loaded.
	if rt.cfg.Port.Offset == 5000 {
		t.Fatalf("Resolve walked past git root and picked up parent gofastr.settings.yml (offset=%d)", rt.cfg.Port.Offset)
	}
}

// The app spec describes the app; an isolation section in it configures
// nothing. Only gofastr.settings.yml does.
func TestResolveIgnoresAppSpecSection(t *testing.T) {
	clearIsolationEnv(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n")
	writeFile(t, filepath.Join(dir, "gofastr.yml"), "isolation:\n  enabled: true\n  port:\n    offset: 5000\n")
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if rt.cfg.Port.Offset == 5000 || rt.configPath != "" {
		t.Fatalf("read isolation from the app spec: offset=%d path=%q", rt.cfg.Port.Offset, rt.configPath)
	}
}

// The file this section replaced is refused, never dropped: a project
// that set isolation off would otherwise find it back on.
func TestResolveRefusesRetiredFile(t *testing.T) {
	clearIsolationEnv(t)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "go.mod"), "module example.com/app\n")
	writeFile(t, filepath.Join(dir, "gofastr.isolation.yml"), "isolation:\n  enabled: false\n")
	_, err := Resolve(dir)
	if err == nil || !strings.Contains(err.Error(), "gofastr.isolation.yml is no longer read") {
		t.Fatalf("err = %v", err)
	}
}

// A multibyte database name cut at the identifier limit must end on a
// rune boundary: a split rune re-encodes as a literal %C3 and the
// worktree asks for a database nobody can create.
func TestPostgresDSNCutsOnRuneBoundary(t *testing.T) {
	rt := &Runtime{id: "wt_abcdef1234"}
	name := strings.Repeat("é", 40) // 80 bytes; the cut lands mid-rune at byte 50
	out, err := rt.postgresDSN("postgres://u:p@localhost:5432/" + name)
	if err != nil {
		t.Fatalf("postgresDSN: %v", err)
	}
	u, err := url.Parse(out)
	if err != nil {
		t.Fatalf("parse rewritten: %v", err)
	}
	db := strings.TrimPrefix(u.Path, "/")
	if !utf8.ValidString(db) {
		t.Fatalf("rewritten db = %q is not valid UTF-8 (rune split by the cut)", db)
	}
	if len(db) > 63 || !strings.HasSuffix(db, "_wt_abcdef1234") {
		t.Fatalf("rewritten db = %q (len %d): want <= 63 bytes ending in the suffix", db, len(db))
	}
}

// An operator-set GOFASTR_ISOLATION_ID longer than the identifier limit
// must not slice a negative length; two such ids that share a long
// prefix must still name different databases.
func TestPostgresDSNLongIDStaysUnique(t *testing.T) {
	long := strings.Repeat("x", 70)
	names := map[string]bool{}
	for _, id := range []string{long + "-one", long + "-two", "ünï" + strings.Repeat("ç", 40)} {
		rt := &Runtime{id: id}
		out, err := rt.postgresDSN("postgres://u:p@localhost:5432/app")
		if err != nil {
			t.Fatalf("postgresDSN(%q): %v", id, err)
		}
		u, err := url.Parse(out)
		if err != nil {
			t.Fatalf("parse rewritten: %v", err)
		}
		db := strings.TrimPrefix(u.Path, "/")
		if len(db) > 63 || !utf8.ValidString(db) || !strings.HasPrefix(db, "app") {
			t.Fatalf("id %q: rewritten db = %q (len %d): want a valid name <= 63 bytes keeping the base", id, db, len(db))
		}
		if names[db] {
			t.Fatalf("id %q: rewritten db %q collides with another id", id, db)
		}
		names[db] = true
		again, _ := rt.postgresDSN(out)
		if again != out {
			t.Fatalf("id %q: rewrite is not idempotent: %q then %q", id, out, again)
		}
	}
}

// An id that fitted before the digest existed keeps its literal suffix,
// so an operator's worktree comes up on the database it already has.
func TestPostgresDSNKeepsFittingIDName(t *testing.T) {
	rt := &Runtime{id: "feature-checkout-redesign"}
	out, err := rt.postgresDSN("postgres://u:p@localhost:5432/app")
	if err != nil {
		t.Fatalf("postgresDSN: %v", err)
	}
	if want := "postgres://u:p@localhost:5432/app_feature_checkout_redesign"; out != want {
		t.Fatalf("rewritten = %q, want %q", out, want)
	}
}

func TestListenAddrHonoursPortShapes(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	cases := []struct{ port, fallback, want string }{
		{"", ":3090", ":3090"},                        // unset: fallback as given
		{"8088", ":3090", ":8088"},                    // PaaS bare port
		{"localhost:8123", ":3090", "localhost:8123"}, // gofastr dev host:port
		{"", "localhost:8080", "localhost:8080"},
	}
	for _, c := range cases {
		t.Setenv("PORT", c.port)
		got, err := ListenAddr(".", c.fallback)
		if err != nil {
			t.Fatalf("PORT=%q: %v", c.port, err)
		}
		if got != c.want {
			t.Errorf("PORT=%q fallback=%q: got %q, want %q", c.port, c.fallback, got, c.want)
		}
	}
}

func TestListenAddrRemapsInALinkedWorktree(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "")
	t.Setenv("GOFASTR_ISOLATION_REWRITE", "")
	t.Setenv("PORT", "")
	dir := t.TempDir()
	// A .git FILE pointing at a worktrees/ gitdir is what marks a linked
	// worktree, the default trigger for isolation.
	writeFile(t, filepath.Join(dir, ".git"), "gitdir: "+filepath.Join(t.TempDir(), ".git", "worktrees", "feature")+"\n")
	got, err := ListenAddr(dir, ":8080")
	if err != nil {
		t.Fatal(err)
	}
	if got == ":8080" {
		t.Fatal("linked worktree left :8080 unremapped; ListenAddr is not applying Runtime.Addr")
	}
	if _, port, _, err := splitAddr(got); err != nil || port <= 0 {
		t.Fatalf("remapped address %q is not a valid listen address: %v", got, err)
	}
}

func TestListenAddrReturnsResolveErrors(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "on")
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), "isolation:\n  mode: bogus\n")
	_, err := ListenAddr(dir, ":8080")
	if err == nil {
		t.Fatal("a config with an unsupported mode resolved; the Resolve error is being swallowed")
	}
	if !strings.Contains(err.Error(), "mode") {
		t.Fatalf("error is not the unsupported-mode refusal: %v", err)
	}
}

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

func verifyPostgresQueryCase(t *testing.T, rt *Runtime, base *url.URL, database, schema, path, key, value string) {
	t.Helper()
	u := *base
	u.Path, u.RawPath = path, ""
	q := u.Query()
	q.Del("dbname")
	q.Del("database")
	q.Set(key, value)
	q.Set("application_name", "isolation & parity")
	u.RawQuery = q.Encode()
	dsn, err := pgtest.DSNWithSearchPath(u.String(), schema)
	if err != nil {
		t.Fatal(err)
	}
	source, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	var connectedDB, connectedSchema string
	if err := source.QueryRowContext(t.Context(), `SELECT current_database(), current_schema()`).Scan(&connectedDB, &connectedSchema); err != nil {
		t.Fatal(err)
	}
	if connectedDB != database || connectedSchema != schema {
		t.Fatalf("source selected %q.%q, want %q.%q", connectedDB, connectedSchema, database, schema)
	}
	want := database + "_" + rt.ID()
	if len(want) > 63 {
		t.Skip("the live database name is too long for this fixture")
	}
	verifyRewrittenPostgresURL(t, rt, dsn, want, schema)
}

func verifyRewrittenPostgresURL(t *testing.T, rt *Runtime, dsn, want, schema string) {
	t.Helper()
	driver, rewritten, err := rt.Database("", dsn)
	if err != nil || driver != "postgres" {
		t.Fatalf("Database driver = %q, err = %v", driver, err)
	}
	cfg, err := pq.NewConfig(rewritten)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Database != want || cfg.ApplicationName != "isolation & parity" || cfg.Runtime["search_path"] != schema {
		t.Errorf("rewritten database = %q, application = %q, schema = %q; want %q, isolation & parity, %q",
			cfg.Database, cfg.ApplicationName, cfg.Runtime["search_path"], want, schema)
	}
	if got := envMap(rt.Env([]string{"DATABASE_URL=" + dsn}))["DATABASE_URL"]; got != rewritten {
		t.Error("Env and Database rewrote the database URL differently")
	}
	if _, twice, err := rt.Database(driver, rewritten); err != nil || twice != rewritten {
		t.Errorf("Database changed the already-isolated URL or returned an error: %v", err)
	}
}

func TestPostgresQueryDatabaseIsIsolated(t *testing.T) {
	clearIsolationEnv(t)
	rt, err := Resolve(linkedWorktree(t))
	if err != nil {
		t.Fatal(err)
	}
	db := pgtest.DB(t)
	var database, schema string
	if err := db.QueryRow(`SELECT current_database(), current_schema()`).Scan(&database, &schema); err != nil {
		t.Fatal(err)
	}
	base, err := url.Parse(pgtest.BaseDSN(t))
	if err != nil || (base.Scheme != "postgres" && base.Scheme != "postgresql") {
		t.Skip("requires a PostgreSQL URL")
	}
	for _, tc := range []struct{ name, path, key, value string }{
		{"query-only", "/", "dbname", database},
		{"query-alias", "/other", "database", database},
		{"path-and-query", "/" + database, "dbname", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verifyPostgresQueryCase(t, rt, base, database, schema, tc.path, tc.key, tc.value)
		})
	}
}

func TestPostgresURLDatabaseMatchesLibPQ(t *testing.T) {
	cases := []string{
		"postgres://user:pass@localhost:5432/app",
		"postgres://user:pass@localhost:5432/?dbname=app",
		"postgres://user:pass@localhost:5432/other?database=app",
		"postgres://user:pass@localhost:5432/app?dbname=0",
		"postgres://user:pass@localhost:5432/0?dbname=app",
		"postgres://user:pass@localhost:5432/app?dbname=zebra",
		"postgres://user:pass@localhost:5432/zebra?dbname=app",
		"postgres://user:pass@localhost:5432/a_db?dbname=a'db",
		"postgres://user:pass@localhost:5432/a'db?dbname=a_db",
		"postgres://user:pass@localhost:5432/a\\b?dbname=a_b",
		"postgres://user:pass@localhost:5432/app?dbname=app",
		"postgres://user:pass@localhost:5432/app?dbname=other&database=winner",
	}
	for _, dsn := range cases {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse %q: %v", dsn, err)
		}
		got := postgresURLDatabase(strings.TrimPrefix(u.Path, "/"), u.Query())
		cfg, err := pq.NewConfig(dsn)
		if err != nil {
			t.Fatalf("pq.NewConfig(%q): %v", dsn, err)
		}
		if got != cfg.Database {
			t.Errorf("postgresURLDatabase(%q) = %q, want lib/pq %q", dsn, got, cfg.Database)
		}
	}
}

const remapConfig = "isolation:\n  enabled: true\n  port:\n    offset: 1000\n    range: 1\n    scan: 0\n"

// gofastr dev resolves --addr, hands the child that address as PORT plus
// the env from Runtime.Env, and the child resolves isolation again in
// ListenAddr and App.Start. Both must keep the address the parent chose:
// a dev run on --addr localhost:8791 used to land three ports away.
func TestChildBindsParentResolvedAddr(t *testing.T) {
	clearIsolationEnv(t)
	t.Setenv("PORT", "")
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), remapConfig)
	parent, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	addr, err := parent.Addr("localhost:8791")
	if err != nil {
		t.Fatal(err)
	}
	if addr != "localhost:9791" {
		t.Fatalf("parent addr = %q, want localhost:9791", addr)
	}
	for _, kv := range parent.Env(nil) {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
	t.Setenv("PORT", addr)
	// The child is a new process: it starts with no recorded mappings,
	// only the env its parent handed it.
	portTables.Clear()

	got, err := ListenAddr(dir, ":8080")
	if err != nil {
		t.Fatal(err)
	}
	if got != addr {
		t.Fatalf("child ListenAddr = %q, want the parent's %q", got, addr)
	}
	child, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if started, _ := child.Addr(got); started != addr {
		t.Fatalf("child Start addr = %q, want %q", started, addr)
	}
}

// ListenAddr's doc says to pass its result to App.Start, which resolves
// isolation again. The second resolve must see the first one's mapping.
func TestListenAddrThenStartRemapsOnce(t *testing.T) {
	clearIsolationEnv(t)
	t.Setenv("PORT", "")
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), remapConfig)
	addr, err := ListenAddr(dir, ":8080")
	if err != nil {
		t.Fatal(err)
	}
	if addr != ":9080" {
		t.Fatalf("ListenAddr = %q, want :9080", addr)
	}
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := rt.Addr(addr); got != addr {
		t.Fatalf("Start addr = %q, want %q: the port was remapped twice", got, addr)
	}
}

// Two first calls for one base port can both miss the table. The one
// that records second must take the mapping already there.
func TestRecordPortKeepsFirstMapping(t *testing.T) {
	clearIsolationEnv(t)
	dir := linkedWorktree(t)
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), remapConfig)
	rt, err := Resolve(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := rt.recordPort(8080, 9080); got != 9080 {
		t.Fatalf("first record = %d, want 9080", got)
	}
	if got := rt.recordPort(8080, 9081); got != 9080 {
		t.Fatalf("second record = %d, want the first mapping 9080", got)
	}
}

// Resolve on a project where isolation is off maps nothing, so it must
// not add a table to the process-wide set.
func TestInactiveResolveSharesNoTable(t *testing.T) {
	clearIsolationEnv(t)
	t.Setenv(EnvIsolation, "off")
	dir := linkedWorktree(t)
	if _, err := Resolve(dir); err != nil {
		t.Fatal(err)
	}
	portTables.Range(func(k, _ any) bool {
		if k.(portTableKey).projectDir == dir {
			t.Fatalf("inactive Resolve(%s) left a shared table", dir)
		}
		return true
	})
}

func TestSQLiteStateDirTightensExistingDir(t *testing.T) {
	r := &Runtime{projectDir: t.TempDir(), id: "loose"}
	dir := filepath.Join(r.projectDir, ".gofastr", "isolation", r.id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := r.sqliteDSN("app.db"); err != nil {
		t.Fatal(err)
	}
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
}

func resolveWith(t *testing.T, yml string) *Runtime {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "gofastr.settings.yml"), []byte(yml), 0o644); err != nil {
		t.Fatal(err)
	}
	rt, err := Resolve(root)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func TestSettingsEnvKeepsOnlyTemplatedResourceNames(t *testing.T) {
	t.Setenv(EnvIsolation, "")
	rt := resolveWith(t, `
isolation:
  mode: always
  env:
    HTTPS_PROXY: http://x:{port}
    https_proxy: http://x:{port}
    GOFASTR_ISOLATION_REWRITE: "{port}"
    STATIC_URL: redis://static
    REDIS_URL: redis://localhost:{port}
`)
	for _, dropped := range []string{"HTTPS_PROXY", "https_proxy", "GOFASTR_ISOLATION_REWRITE", "STATIC_URL"} {
		if _, ok := rt.cfg.Env[dropped]; ok {
			t.Errorf("settings env kept %s", dropped)
		}
	}
	if _, ok := rt.cfg.Env["REDIS_URL"]; !ok {
		t.Error("settings env dropped a templated resource locator")
	}
}

func TestEnvNeverOverridesOperatorValue(t *testing.T) {
	t.Setenv(EnvIsolation, "")
	rt := resolveWith(t, "isolation:\n  mode: always\n  env:\n    REDIS_URL: redis://localhost:{port}\n")
	got, _ := envLookup(rt.Env([]string{"REDIS_URL=redis://mine"}), "REDIS_URL")
	if got != "redis://mine" {
		t.Fatalf("REDIS_URL = %q, want the operator's value", got)
	}
}

func TestIsolationDisabledSpelling(t *testing.T) {
	t.Setenv(EnvIsolation, "disabled")
	if resolveWith(t, "isolation:\n  mode: always\n").Active() {
		t.Fatal("GOFASTR_ISOLATION=disabled left isolation on")
	}
}

func TestGitDirWithoutHEADIsNotARepo(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if kind, _ := gitMarker(dir); kind != gitNone {
		t.Fatalf("gitMarker = %v for a .git directory with no HEAD, want gitNone", kind)
	}
}

func TestSQLiteStateDirPermissionDeniedStillRewrites(t *testing.T) {
	r := &Runtime{projectDir: t.TempDir(), id: "notmine"}
	orig := chmodStateDir
	t.Cleanup(func() { chmodStateDir = orig })
	chmodStateDir = func(string, os.FileMode) error { return &os.PathError{Op: "chmod", Err: syscall.EPERM} }
	dsn, err := r.sqliteDSN("app.db")
	if err != nil || dsn != filepath.Join(r.projectDir, ".gofastr", "isolation", r.id, "app.db") {
		t.Fatalf("sqliteDSN = %q, %v; want the isolated path and no error", dsn, err)
	}
	chmodStateDir = func(string, os.FileMode) error { return &os.PathError{Op: "chmod", Err: syscall.EIO} }
	if _, err := r.sqliteDSN("app.db"); err == nil {
		t.Fatal("a non-permission chmod error must still fail the rewrite")
	}
}

func TestDatabaseErrorHidesTheAddress(t *testing.T) {
	clearIsolationEnv(t)
	rt, err := Resolve(linkedWorktree(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, dsn := range pgtest.UnreadableDSNs[:len(pgtest.UnreadableDSNs)-1] {
		_, _, err := rt.Database("postgres", dsn)
		if err == nil {
			t.Fatalf("%s: no error", dsn)
		}
		pgtest.HidesUnreadableDSN(t, dsn, err.Error())
	}
	// Read as a URL, a keyword DSN with a colon in a value was refused, and
	// the error quoted all of it.
	for _, dsn := range []string{
		"host=h user=u password=hunter:2 dbname=app",
		"host=::1 user=u dbname=app",
		pgtest.UnreadableDSNs[len(pgtest.UnreadableDSNs)-1],
	} {
		if _, got, err := rt.Database("postgres", dsn); err != nil || got != dsn {
			t.Errorf("Database(%q) = %q, %v; want it unchanged", dsn, got, err)
		}
	}
}

func TestSettingsOfTheWrongShapeAreRefusedByKey(t *testing.T) {
	clearIsolationEnv(t)
	for _, tc := range []struct{ body, want string }{
		{"isolation: 3\n", "isolation"},
		{"isolation:\n  enabled: maybe\n", "isolation.enabled"},
		{"isolation:\n  port: 3\n", "isolation.port"},
		{"isolation:\n  port:\n    offset: [1]\n", "isolation.port.offset must be an integer"},
		{"isolation:\n  port:\n    range:\n      a: 1\n", "isolation.port.range must be an integer"},
		{"isolation:\n  port:\n    scan: [1]\n", "isolation.port.scan must be an integer"},
		{"isolation:\n  port:\n    offset: soon\n", `"soon"`},
		{"isolation:\n  database: 3\n", "isolation.database"},
		{"isolation:\n  services: 3\n", "isolation.services"},
		{"isolation:\n  services:\n    redis: [1]\n", "isolation.services.redis must be an integer"},
		{"isolation:\n  env: 3\n", "isolation.env"},
	} {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), tc.body)
		if rt, err := Resolve(dir); err == nil || rt != nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Resolve with %q = %v, %v; want an error naming %s", tc.body, rt, err, tc.want)
		}
	}
}

func TestPortAndDatabaseStrategiesFromSettings(t *testing.T) {
	const dsn = "postgres://user:pass@localhost:5432/app?sslmode=disable"
	off := activeWorktree(t, "isolation:\n  enabled: true\n  port:\n    strategy: \"off\"\n  database:\n    strategy: none\n")
	if got := mustAddr(t, off, ":8080"); got != ":8080" {
		t.Errorf("port strategy off moved :8080 to %s", got)
	}
	if driver, got, err := off.Database("postgres", dsn); err != nil || driver != "postgres" || got != dsn {
		t.Errorf("database strategy none rewrote the DSN: %q %q %v", driver, got, err)
	}
	if got := mustAddr(t, off, ""); got != "" {
		t.Errorf("an empty address became %q", got)
	}
	var none *Runtime
	if none.ID() != "" || none.Active() {
		t.Errorf("a nil runtime reported id %q, active %v", none.ID(), none.Active())
	}

	portTables.Clear()
	shifted := activeWorktree(t, "isolation:\n  enabled: true\n  port:\n    offset: \"2000\"\n    range: 50\n    scan: -1\n")
	want := 8080 + 2000 + hashInt(shifted.id+":8080", 50)
	if got := mustAddr(t, shifted, ":8080"); got != ":"+strconv.Itoa(want) {
		t.Errorf(":8080 with offset 2000 and range 50 = %s, want :%d", got, want)
	}
	if _, err := shifted.Addr("localhost:http"); err == nil {
		t.Error("an address with a non-numeric port was accepted")
	}

	portTables.Clear()
	wrapped := activeWorktree(t, "isolation:\n  enabled: true\n  port:\n    offset: 70000\n    range: 1\n    scan: 0\n")
	if got := mustAddr(t, wrapped, "8080"); got != ":"+strconv.Itoa(1024+(78080%(65535-1024))) {
		t.Errorf("a port past 65535 wrapped to %s, want :%d", got, 1024+(78080%(65535-1024)))
	}
}
