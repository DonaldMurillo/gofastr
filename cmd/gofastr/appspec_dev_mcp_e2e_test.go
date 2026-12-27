package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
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
	cmd.Env = append(append(os.Environ(), "PORT=localhost:"+port, "DATABASE_URL=file:"+dbPath), extraEnv...)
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
