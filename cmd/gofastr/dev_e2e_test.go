package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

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
