// Seeded by `gofastr generate app gofastr.yml`, then hand-evolved.
// Meridian is hand-maintained and NOT regenerable. See doc.go.

package main

// Browser-driven checks for the interactive design-system surfaces the
// plain-HTTP TestE2E can't see: the quick-add customer modal (a plain
// preset.Modal relying on the default centered panel) and the Customers
// list's sort + pagination as query-param navigation (the link navigates,
// the client router fetches the screen partial and swaps it, never a
// document navigation).

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

var (
	meridianBinOnce sync.Once
	meridianBinDir  string
	meridianBinPath string
	meridianBinErr  error
)

func TestMain(m *testing.M) {
	// Load .env and default ADMIN_SEED_PASSWORD once so parallel e2e tests do
	// not call t.Setenv concurrently.
	_ = dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)
	if os.Getenv("ADMIN_SEED_PASSWORD") == "" {
		_ = os.Setenv("ADMIN_SEED_PASSWORD", "e2e-seed-admin-pw")
	}
	code := m.Run()
	if meridianBinDir != "" {
		_ = os.RemoveAll(meridianBinDir)
	}
	os.Exit(code)
}

func meridianTestBinary(t *testing.T) string {
	t.Helper()
	meridianBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "meridian-e2e-bin-*")
		if err != nil {
			meridianBinErr = err
			return
		}
		meridianBinDir = dir
		binName := "app"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		bin := filepath.Join(dir, binName)
		build := exec.Command("go", "build", "-o", bin, ".")
		build.Stderr = os.Stderr
		if err := build.Run(); err != nil {
			meridianBinErr = err
			return
		}
		meridianBinPath = bin
	})
	if meridianBinErr != nil {
		t.Fatalf("build: %v", meridianBinErr)
	}
	return meridianBinPath
}

// e2eBootApp builds and boots the app on a free port with a throwaway
// database, mirroring TestE2E's boot, and returns the base URL.
func e2eBootApp(t *testing.T) string {
	t.Helper()
	return e2eBootAppIn(t, nil)
}

// e2eBootAppIn is e2eBootApp with prepare run on the app's working
// directory before it starts, to put files there it reads at boot.
func e2eBootAppIn(t *testing.T, prepare func(dir string)) string {
	t.Helper()
	dir := t.TempDir()
	bin := meridianTestBinary(t)
	if prepare != nil {
		prepare(dir)
	}
	addr := e2eFreeAddr(t)
	srv := exec.Command(bin)
	srv.Dir = dir
	env := append(os.Environ(), "PORT="+addr, "DATABASE_URL=file:"+filepath.Join(dir, "e2e.db"))
	if os.Getenv("ADMIN_SEED_PASSWORD") == "" {
		env = append(env, "ADMIN_SEED_PASSWORD=e2e-seed-admin-pw")
	}
	srv.Env = env
	serverLog, err := os.CreateTemp(dir, "server-*.log")
	if err != nil {
		t.Fatal(err)
	}
	srv.Stdout, srv.Stderr = serverLog, serverLog
	t.Cleanup(func() {
		_ = serverLog.Close()
		if t.Failed() {
			data, err := os.ReadFile(serverLog.Name())
			if err != nil {
				t.Errorf("read server log: %v", err)
				return
			}
			t.Logf("server output:\n%s", data)
		}
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := "http://" + addr
	e2eWaitReady(t, base)
	return base
}

// e2eLogin signs the seeded admin in through the real login form.
// chromedp.Submit doesn't fire the submit event, click the button.
func e2eLogin(t *testing.T, ctx context.Context, base string) {
	t.Helper()
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/login"),
		chromedp.WaitVisible(chromedp.CSS(`#auth-email`)),
		chromedp.SendKeys(chromedp.CSS(`#auth-email`), "admin@meridian.dev"),
		chromedp.SendKeys(chromedp.CSS(`#auth-password`), os.Getenv("ADMIN_SEED_PASSWORD")),
		chromedp.Click(chromedp.CSS(`button[type="submit"]`)),
		chromedp.WaitVisible(chromedp.CSS(`a[href="/app/customers"]`)),
	); err != nil {
		t.Fatalf("login: %v", err)
	}
}

func TestE2E_QuickAddModal(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)

	// A dismissed widget is hidden in place when it hydrated from SSR
	// chrome, and detached when it was lazy-mounted, both count as closed.
	const closedJS = `(() => {
		const w = document.querySelector('[data-cui-widget="customer-quick-add"]');
		return !w || w.hidden;
	})()`
	var panelBG string
	var closedAfterEsc, closedAfterSave, countBumped bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/app/customers"),
		chromedp.WaitVisible(chromedp.CSS(`button[data-cui-open="customer-quick-add"]`)),
		chromedp.Click(chromedp.CSS(`button[data-cui-open="customer-quick-add"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#qa-name`)),
		// The default centered panel must paint a surface behind the form.
		chromedptest.EvalInto(`(() => {
			const s = document.querySelector('[data-cui-widget="customer-quick-add"] .cui-panel');
			return s ? getComputedStyle(s).backgroundColor : "";
		})()`, &panelBG),
		// ESC dismisses…
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(closedJS, &closedAfterEsc),
		// …and re-opening + submitting creates the customer and closes.
		chromedp.Click(chromedp.CSS(`button[data-cui-open="customer-quick-add"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#qa-name`)),
		chromedp.SendKeys(chromedp.CSS(`#qa-name`), "Modal E2E"),
		chromedp.SendKeys(chromedp.CSS(`#qa-email`), "modal-e2e@example.com"),
		chromedp.Click(chromedp.CSS(`[data-cui-widget="customer-quick-add"] button[type="submit"]`)),
		// The submit's 2xx closes the widget and data-cui-rpc-navigate
		// re-fetches the page (page partial + widget catalog), so the
		// close and the re-rendered count land after a fetch round-trip:
		// poll for both instead of sleeping a fixed window.
		chromedptest.PollInto(closedJS, &closedAfterSave, chromedp.WithPollingTimeout(8*time.Second)),
		// The count subtitle is entityui's "{{count}} {{plural}}" with the
		// title-cased plural label.
		chromedptest.PollInto(`document.body.innerText.includes("11 customers")`, &countBumped, chromedp.WithPollingTimeout(8*time.Second)),
	); err != nil {
		t.Fatalf("modal flow: %v", err)
	}
	if panelBG == "" || panelBG == "rgba(0, 0, 0, 0)" || panelBG == "transparent" {
		t.Errorf("modal panel background = %q: default panel surface missing", panelBG)
	}

	if !closedAfterEsc {
		t.Error("Escape did not close the modal")
	}
	if !closedAfterSave {
		t.Error("successful submit did not close the modal")
	}
	if !countBumped {
		t.Error("list did not refresh to 11 customers after quick add")
	}
}

func TestE2E_CustomersSortQueryNav(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)

	sortAnchor := `.fui-data-table th:first-child a.fui-data-table__sort`
	var mark int
	var first, loc string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/app/customers"),
		chromedp.WaitVisible(chromedp.CSS(`.fui-data-table`)),
		chromedp.Evaluate[chromedp.Void](`window.__e2eMark = 1`),
		// Two clicks on the Name anchor: asc, then desc. Each click is a
		// client-side navigation (the anchor's ?sort=&dir= ride the page's
		// own URL), so re-query the anchor per click: the swap replaced it.
		chromedp.Click(chromedp.CSS(sortAnchor)),
		chromedp.Sleep(700*time.Millisecond),
		chromedp.Click(chromedp.CSS(sortAnchor)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('.fui-data-table tbody tr td').innerText`, &first),
		chromedptest.EvalInto(`window.__e2eMark || 0`, &mark),
		chromedptest.EvalInto(`location.search`, &loc),
	); err != nil {
		t.Fatalf("sort flow: %v", err)
	}
	if first != "Tim Berners-Lee" {
		t.Errorf("first row after desc name sort = %q, want Tim Berners-Lee", first)
	}
	if mark != 1 {
		t.Error("window marker lost: sort caused a document navigation, not a client-side swap")
	}
	// The primitive builds the href through net/url, whose Encode
	// orders parameters alphabetically.
	if loc != "?dir=desc&sort=name" {
		t.Errorf("sort URL = %q, want ?dir=desc&sort=name", loc)
	}
}

func TestE2E_CustomersPageQueryNav(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds + boots the binary")
	}
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)

	var mark, rows int
	var loc string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/app/customers"),
		chromedp.WaitVisible(chromedp.CSS(`.fui-data-table`)),
		chromedp.Evaluate[chromedp.Void](`window.__e2eMark = 1`),
		// 10 seeded customers at page size 8 → the seed data alone
		// paginates. Page 2 holds the last two rows. The pager is a
		// plain link whose ?page= rides the page's own URL: the click
		// is a client-side navigation that swaps the screen partial.
		chromedp.Click(chromedp.CSS(`.fui-data-table__footer a[href$="page=2"]`)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`document.querySelectorAll('.fui-data-table tbody tr').length`, &rows),
		chromedptest.EvalInto(`window.__e2eMark || 0`, &mark),
		chromedptest.EvalInto(`location.search`, &loc),
	); err != nil {
		t.Fatalf("page flow: %v", err)
	}
	if rows != 2 {
		t.Errorf("page 2 rows = %d, want 2", rows)
	}
	if mark != 1 {
		t.Error("window marker lost: paging caused a document navigation, not a client-side swap")
	}
	if loc != "?page=2" {
		t.Errorf("page URL = %q, want ?page=2", loc)
	}
}
