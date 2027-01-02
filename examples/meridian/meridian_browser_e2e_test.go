package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/dotenv"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal"
	"github.com/DonaldMurillo/gofastr/framework/testkit/temporal/browser"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

var (
	meridianBinOnce sync.Once
	meridianBinDir  string
	meridianBinPath string
	meridianBinErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if meridianBinDir != "" {
		_ = os.RemoveAll(meridianBinDir)
	}
	os.Exit(code)
}

func builtMeridianBinary(t *testing.T) string {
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

func e2eBootApp(t *testing.T) string {
	t.Helper()
	return e2eBootAppIn(t, nil)
}

func e2eBootAppIn(t *testing.T, prepare func(dir string)) string {
	t.Helper()
	_ = dotenv.LoadAndApply(framework.DefaultDotEnvPaths()...)
	if os.Getenv("ADMIN_SEED_PASSWORD") == "" {
		t.Setenv("ADMIN_SEED_PASSWORD", "e2e-seed-admin-pw")
	}
	bin := builtMeridianBinary(t)
	dir := t.TempDir()
	if prepare != nil {
		prepare(dir)
	}
	srv := exec.Command(bin)
	srv.Dir = dir
	srv.Env = append(os.Environ(), "PORT="+e2eAnyPort, "DATABASE_URL=file:"+filepath.Join(dir, "e2e.db"))
	serverLog, err := os.CreateTemp(dir, "server-*.log")
	if err != nil {
		t.Fatal(err)
	}
	srv.Stdout, srv.Stderr = serverLog, serverLog
	t.Cleanup(func() {
		_ = serverLog.Close()
		if t.Failed() {
			if data, err := os.ReadFile(serverLog.Name()); err == nil {
				t.Logf("server output:\n%s", data)
			}
		}
	})
	if err := srv.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _, _ = srv.Process.Wait() })
	base := e2eWaitReady(t, srv)
	return base
}

func e2eLogin(t *testing.T, ctx context.Context, base string) {
	t.Helper()
	chromedptest.MustDof(t, ctx, "login",
		chromedp.Navigate(base+"/login"),
		chromedp.WaitVisible(chromedp.CSS(`#auth-email`)),
		chromedp.SendKeys(chromedp.CSS(`#auth-email`), "admin@meridian.dev"),
		chromedp.SendKeys(chromedp.CSS(`#auth-password`), os.Getenv("ADMIN_SEED_PASSWORD")),
		chromedp.Click(chromedp.CSS(`button[type="submit"]`)),
		chromedp.WaitVisible(chromedp.CSS(`a[href="/app/customers"]`)),
	)
}

func TestE2E_QuickAddModal(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)

	const closedJS = `(() => { const w = document.querySelector('[data-cui-widget="customer-quick-add"]'); return !w || w.hidden; })()`
	var panelBG string
	var closedAfterEsc, closedAfterSave, countBumped bool
	chromedptest.MustDof(t, ctx, "modal flow",
		chromedp.Navigate(base+"/app/customers"),
		chromedp.WaitVisible(chromedp.CSS(`button[data-cui-open="customer-quick-add"]`)),
		chromedp.Click(chromedp.CSS(`button[data-cui-open="customer-quick-add"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#qa-name`)),
		chromedptest.EvalInto(`(() => { const s = document.querySelector('[data-cui-widget="customer-quick-add"] .cui-panel'); return s ? getComputedStyle(s).backgroundColor : ""; })()`, &panelBG),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(closedJS, &closedAfterEsc),
		chromedp.Click(chromedp.CSS(`button[data-cui-open="customer-quick-add"]`)),
		chromedp.WaitVisible(chromedp.CSS(`#qa-name`)),
		chromedp.SendKeys(chromedp.CSS(`#qa-name`), "Modal E2E"),
		chromedp.SendKeys(chromedp.CSS(`#qa-email`), "modal-e2e@example.com"),
		chromedp.Click(chromedp.CSS(`[data-cui-widget="customer-quick-add"] button[type="submit"]`)),
		chromedptest.PollInto(closedJS, &closedAfterSave, chromedp.WithPollingTimeout(8*time.Second)),
		chromedptest.PollInto(`document.body.innerText.includes("11 customers")`, &countBumped, chromedp.WithPollingTimeout(8*time.Second)),
	)
	if panelBG == "" || panelBG == "rgba(0, 0, 0, 0)" || panelBG == "transparent" {
		t.Errorf("modal panel background = %q", panelBG)
	}
	if !closedAfterEsc || !closedAfterSave || !countBumped {
		t.Errorf("esc=%v save=%v count=%v", closedAfterEsc, closedAfterSave, countBumped)
	}
}

func runCustomersQueryNav(t *testing.T, label string, actions ...chromedp.Action[chromedp.Void]) (int, string) {
	t.Helper()
	skipShort(t)
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)
	var mark int
	var loc string
	all := append([]chromedp.Action[chromedp.Void]{
		chromedp.Navigate(base + "/app/customers"),
		chromedp.WaitVisible(chromedp.CSS(`.fui-data-table`)),
		chromedp.Evaluate[chromedp.Void](`window.__e2eMark = 1`),
	}, actions...)
	all = append(all, chromedptest.EvalInto(`window.__e2eMark || 0`, &mark), chromedptest.EvalInto(`location.search`, &loc))
	chromedptest.MustDof(t, ctx, label, all...)
	return mark, loc
}

func TestE2E_CustomersSortQueryNav(t *testing.T) {
	const sortAnchor = `.fui-data-table th:first-child a.fui-data-table__sort`
	var first string
	mark, loc := runCustomersQueryNav(t, "sort flow",
		chromedp.Click(chromedp.CSS(sortAnchor)), chromedp.Sleep(700*time.Millisecond),
		chromedp.Click(chromedp.CSS(sortAnchor)), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('.fui-data-table tbody tr td').innerText`, &first),
	)
	if first != "Tim Berners-Lee" || mark != 1 || loc != "?dir=desc&sort=name" {
		t.Errorf("first=%q mark=%d loc=%q", first, mark, loc)
	}
}

func TestE2E_CustomersPageQueryNav(t *testing.T) {
	var rows int
	mark, loc := runCustomersQueryNav(t, "page flow",
		chromedp.Click(chromedp.CSS(`.fui-data-table__footer a[href$="page=2"]`)), chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`document.querySelectorAll('.fui-data-table tbody tr').length`, &rows),
	)
	if rows != 2 || mark != 1 || loc != "?page=2" {
		t.Errorf("rows=%d mark=%d loc=%q", rows, mark, loc)
	}
}

const drawerSel = `[data-cui-widget="ui-sidebar-drawer"]`

func openPhoneDrawer(t *testing.T, path string, extra ...chromedp.Action[chromedp.Void]) string {
	t.Helper()
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)
	var text string
	var shot []byte
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.EmulateViewport(375, 812),
		chromedp.Navigate(base + path),
		chromedp.WaitVisible(chromedp.CSS(`.fui-sidebar__hamburger`)),
		chromedp.Click(chromedp.CSS(`.fui-sidebar__hamburger`)),
		chromedp.WaitVisible(chromedp.CSS(drawerSel + ` .fui-sidebar__nav`)),
		chromedp.Sleep(600 * time.Millisecond),
	}
	actions = append(actions, extra...)
	actions = append(actions, chromedptest.Into(&text, chromedp.Text(chromedp.CSS(drawerSel))), chromedptest.Into(&shot, chromedp.CaptureScreenshot()))
	chromedptest.MustDof(t, ctx, fmt.Sprintf("open phone drawer on %s", path), actions...)
	if err := os.WriteFile(filepath.Join(t.ArtifactDir(), "drawer.png"), shot, 0o600); err != nil {
		t.Fatalf("write screenshot: %v", err)
	}
	return text
}

func TestE2E_PhoneDrawerOffersSignOut(t *testing.T) {
	skipShort(t)
	if text := openPhoneDrawer(t, "/app/customers"); !strings.Contains(text, "Sign out") {
		t.Errorf("phone drawer missing Sign out:\n%s", text)
	}
}

func TestE2E_PhoneDrawerMarksCurrent(t *testing.T) {
	skipShort(t)
	var current string
	openPhoneDrawer(t, "/app/customers", chromedptest.EvalInto(`(() => { const a = document.querySelector('`+drawerSel+` a[aria-current="page"]'); return a ? a.getAttribute('href') : ''; })()`, &current))
	if current != "/app/customers" {
		t.Errorf("phone drawer current = %q, want /app/customers", current)
	}
}

func TestE2E_PhoneDrawerButtonsUseAppFont(t *testing.T) {
	skipShort(t)
	var fonts map[string]string
	openPhoneDrawer(t, "/app/customers", chromedptest.EvalInto(`(() => {
		const f = (s) => { const el = document.querySelector('`+drawerSel+` ' + s); return el ? getComputedStyle(el).fontFamily : 'missing'; };
		return {row: f('.fui-sidebar__link'), close: f('.fui-sidebar__drawer-close'), toggle: f('.fui-theme-toggle')};
	})()`, &fonts))
	for _, part := range []string{"close", "toggle"} {
		if fonts[part] != fonts["row"] {
			t.Errorf("drawer %s font %q != row font %q", part, fonts[part], fonts["row"])
		}
	}
}

func TestE2E_SignInStaysInBarAt390(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const h = `[data-cui-scope="meridian-siteheader"]`
	type rect struct {
		Present bool    `json:"present"`
		Visible bool    `json:"visible"`
		Width   float64 `json:"width"`
		Right   float64 `json:"right"`
	}
	measure := func(sel string) string {
		return "(() => { const el = document.querySelector(`" + sel + "`); if (!el) return {present: false}; const r = el.getBoundingClientRect(); return {present: true, visible: r.width > 0 && r.height > 0 && getComputedStyle(el).visibility !== 'hidden', width: r.width, right: r.right}; })()"
	}
	var signIn, toggle, menuToggle, menuSignIn rect
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(390, 844),
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedptest.EvalInto(measure(h+` .end a[href="/login"]`), &signIn),
		chromedptest.EvalInto(measure(h+` .bar-actions [data-cui-comp="ui-theme-toggle"]`), &toggle),
		chromedp.Click(chromedp.CSS(h+` summary`)),
		chromedp.WaitVisible(chromedp.CSS(h+` details[open] .panel-links`)),
		chromedptest.EvalInto(measure(h+` details[open] .panel-actions [data-cui-comp="ui-theme-toggle"]`), &menuToggle),
		chromedptest.EvalInto(measure(h+` details[open] a[href="/login"]`), &menuSignIn),
	)
	if !signIn.Present || !signIn.Visible || signIn.Right > 390 {
		t.Fatalf("Sign in bar rect invalid at 390px: %+v", signIn)
	}
	if (toggle.Present && toggle.Visible) || !menuToggle.Present || !menuToggle.Visible || menuSignIn.Present {
		t.Errorf("390px bar/menu mismatch: toggle=%+v menuToggle=%+v menuSignIn=%+v", toggle, menuToggle, menuSignIn)
	}
}

func TestAdminTriggersRequestLocale(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	e2eLogin(t, ctx, base)
	for _, req := range []struct{ path, label, keys string }{
		{"/admin", "Open command palette", "Keyboard shortcuts"},
		{"/es/admin", "Abrir la paleta de comandos", "Atajos de teclado"},
	} {
		var label, keys string
		chromedptest.MustDo(t, ctx,
			chromedp.Navigate(base+req.path),
			chromedp.WaitVisible(chromedp.CSS(`.fui-cmd-trigger`)),
			chromedptest.AttrInto(&label, chromedp.AttributeValue(chromedp.CSS(`.fui-cmd-trigger`), "aria-label")),
			chromedptest.AttrInto(&keys, chromedp.AttributeValue(chromedp.CSS(`[data-cui-open="admin-keys"]`), "aria-label")),
		)
		if label != req.label || keys != req.keys {
			t.Errorf("%s: label=%q (want %q), keys=%q (want %q)", req.path, label, req.label, keys, req.keys)
		}
	}
	captureMeridianSurface(t, browser, base, "marketing-es", "/es/")
	captureMeridianSurface(t, browser, base, "admin-es", "/es/admin")
}

const overflowProbe = `(() => {
	const out = [];
	const vw = document.documentElement.clientWidth;
	if (document.documentElement.scrollWidth > vw + 1) out.push('page scrolls sideways: ' + document.documentElement.scrollWidth + ' > ' + vw);
	const scrolled = el => { for (let a = el.parentElement; a; a = a.parentElement) { const ox = getComputedStyle(a).overflowX; if ((ox === 'auto' || ox === 'scroll') && a.scrollWidth > a.clientWidth + 1) return true; } return false; };
	const unseen = el => { if (el.closest('details:not([open]) > :not(summary)')) return true; for (let a = el.parentElement; a; a = a.parentElement) { const ar = a.getBoundingClientRect(); if (ar.width <= 2 || ar.height <= 2) return true; } return false; };
	const past = el => { const r = el.getBoundingClientRect(); return r.width > 2 && r.height > 2 && (r.right > vw + 1 || r.left < -1) && !scrolled(el) && !unseen(el); };
	for (const el of document.querySelectorAll('body *')) {
		if (!past(el) || (el.parentElement && past(el.parentElement))) continue;
		if (el.closest('[hidden], [aria-hidden="true"], dialog:not([open])')) continue;
		const cs = getComputedStyle(el);
		if (cs.visibility === 'hidden' || cs.position === 'fixed') continue;
		out.push('runs past the screen: ' + el.tagName.toLowerCase() + '.' + (el.className || '').toString().split(' ')[0]);
	}
	for (const el of document.querySelectorAll('button, a, summary, label, th, [role=tab], .fui-badge, .fui-tab-nav__link, .fui-page-header__title')) {
		const r = el.getBoundingClientRect();
		if (r.width <= 2 || r.height <= 2 || el.closest('[hidden], [aria-hidden="true"], dialog:not([open])') || unseen(el)) continue;
		const cs = getComputedStyle(el);
		for (let a = el.parentElement; a && a !== document.body; a = a.parentElement) {
			const as = getComputedStyle(a);
			const painted = parseFloat(as.borderRightWidth) > 0 || (as.backgroundColor !== 'rgba(0, 0, 0, 0)' && as.backgroundColor !== 'transparent');
			if (as.overflowX === 'visible' && !painted) continue;
			if (/^(TR|THEAD|TBODY|TFOOT)$/.test(a.tagName)) continue;
			if ((as.overflowX === 'auto' || as.overflowX === 'scroll') && a.scrollWidth > a.clientWidth + 1) break;
			const ar = a.getBoundingClientRect();
			if (ar.width <= 2 || ar.height <= 2 || scrolled(a) || (as.textOverflow === 'ellipsis' && cs.display === 'inline')) break;
			if (r.right > ar.right + 1 || r.left < ar.left - 1) out.push('runs out of ' + a.tagName.toLowerCase() + ': ' + el.textContent.trim().slice(0, 40));
			break;
		}
		if (/^(BUTTON|A|SUMMARY)$/.test(el.tagName)) {
			const x = r.left + r.width / 2, y = r.top + r.height / 2;
			if (x >= 0 && y >= 0 && x < vw && y < innerHeight) {
				const hit = document.elementFromPoint(x, y);
				if (hit && !el.contains(hit) && !hit.contains(el)) out.push('covered: ' + el.textContent.trim().slice(0, 30));
			}
		}
		if (cs.textOverflow === 'ellipsis' || el.scrollWidth <= el.clientWidth + 1) continue;
		out.push(((cs.overflowX === 'hidden' || cs.overflowX === 'clip') ? 'clipped ' : 'spills ') + el.tagName.toLowerCase() + ': ' + el.textContent.trim().slice(0, 60));
	}
	return out;
})()`

func TestE2E_AdminPseudoLocaleOverflow(t *testing.T) {
	skipShort(t)
	t.Setenv("GOFASTR_PSEUDO_LOCALE", "1")
	base := e2eBootApp(t)
	browser := axetest.NewBrowser(t)
	chromedptest.MustDof(t, browser, "chrome warm-up", chromedp.Navigate("about:blank"))
	ctx, cancel := axetest.NewTab(t, browser)
	e2eLogin(t, ctx, base)

	var paths []string
	var record string
	chromedptest.MustDof(t, ctx, "collect admin screens",
		chromedp.Navigate(base+"/admin"),
		chromedp.WaitVisible(chromedp.CSS(`main`)),
		chromedptest.EvalInto(`[...new Set([...document.querySelectorAll('nav a[href^="/admin"]')].map(a => a.getAttribute('href')))]`, &paths),
		chromedp.Navigate(base+"/admin/entities/customers"),
		chromedp.WaitVisible(chromedp.CSS(`main`)),
		chromedptest.EvalInto(`(document.querySelector('tbody a[href^="/admin/entities/customers/"]') || {}).getAttribute?.('href') || ''`, &record),
	)
	if len(paths) < 5 || record == "" {
		t.Fatalf("setup: sidebar links %v, record %q", paths, record)
	}
	paths = append(paths, record, "/admin/shortcuts", "/admin/account")

	locales := []struct{ tag, dashboard string }{
		{pseudoLocale, i18nui.Pseudo(i18nui.AdminDashboard.English())},
		{"es", "Panel"},
	}
	for _, loc := range locales {
		prefix := "/" + strings.ToLower(loc.tag)
		var heading string
		chromedptest.MustDo(t, ctx,
			chromedp.EmulateViewport(1280, 800),
			chromedp.Navigate(base+prefix+"/admin"),
			chromedptest.Into(&heading, chromedp.Text(chromedp.CSS(`h1`))),
		)
		if !strings.Contains(heading, loc.dashboard) {
			t.Fatalf("setup: admin in %s heading=%q, want %q", loc.tag, heading, loc.dashboard)
		}
	}
	cancel()

	type overflowJob struct {
		tag  string
		path string
	}
	type overflowResult struct {
		job  overflowJob
		size string
		errs []string
		fail string
	}
	var allJobs []overflowJob
	for _, loc := range locales {
		for _, p := range paths {
			allJobs = append(allJobs, overflowJob{tag: loc.tag, path: p})
		}
	}
	sizes := []struct {
		name string
		w, h int64
	}{{"desktop", 1280, 800}, {"phone", 375, 812}}

	results := make([][]overflowResult, len(allJobs))
	jobCh := make(chan int, len(allJobs))
	for i := range allJobs {
		jobCh <- i
	}
	close(jobCh)

	workers := meridianAxeWorkers(len(allJobs))
	session := chromedp.FromContext(browser).Browser
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tabCtx, cleanup, err := openMeridianWorkerTab(browser, session, base, true, 1280, 800)
			if err != nil {
				for idx := range jobCh {
					results[idx] = []overflowResult{{job: allJobs[idx], fail: err.Error()}}
				}
				return
			}
			defer cleanup()
			for idx := range jobCh {
				j := allJobs[idx]
				prefix := "/" + strings.ToLower(j.tag)
				var out []overflowResult
				for _, sz := range sizes {
					var problems []string
					stepCtx, stepCancel := context.WithTimeout(tabCtx, 30*time.Second)
					err := chromedp.Do(stepCtx,
						chromedp.EmulateViewport(sz.w, sz.h),
						chromedp.Navigate(base+prefix+j.path),
						chromedp.WaitVisible(chromedp.CSS(`main`)),
						axetest.WaitReady(),
						chromedptest.EvalInto(overflowProbe, &problems),
					)
					stepCancel()
					r := overflowResult{job: j, size: sz.name, errs: problems}
					if err != nil {
						r.fail = fmt.Sprintf("%s %s %s: %v", j.tag, sz.name, j.path, err)
					}
					out = append(out, r)
				}
				results[idx] = out
			}
		}()
	}
	wg.Wait()

	for _, resList := range results {
		for _, r := range resList {
			if r.fail != "" {
				t.Error(r.fail)
			}
			for _, p := range r.errs {
				t.Errorf("%s %s %s: %s", r.job.tag, r.size, r.job.path, p)
			}
		}
	}
}

func attachTabWithin(tab context.Context, budget time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- chromedp.Do(tab) }()
	select {
	case err := <-done:
		return err
	case <-time.After(budget):
		return fmt.Errorf("attach target: %w", context.DeadlineExceeded)
	}
}

func openMeridianWorkerTab(browser context.Context, session *chromedp.Browser, base string, auth bool, w, h int64) (context.Context, func(), error) {
	bcCtx, bcCancel := context.WithTimeout(browser, 30*time.Second)
	bc, err := cdp.Call(bcCtx, session, target.CreateBrowserContext, target.CreateBrowserContextParams{})
	bcCancel()
	if err != nil {
		return nil, nil, fmt.Errorf("create browser context: %w", err)
	}
	dispose := func() {
		disposeCtx, disposeCancel := context.WithTimeout(browser, 10*time.Second)
		defer disposeCancel()
		_, _ = cdp.Call(disposeCtx, session, target.DisposeBrowserContext, target.DisposeBrowserContextParams{
			BrowserContextID: bc.BrowserContextID,
		})
	}
	created, err := cdp.Call(browser, session, target.CreateTarget, target.CreateTargetParams{
		URL:              "about:blank",
		BrowserContextID: bc.BrowserContextID,
		NewWindow:        new(true),
		Focus:            new(false),
		Width:            w,
		Height:           h,
	})
	if err != nil {
		dispose()
		return nil, nil, fmt.Errorf("create target: %w", err)
	}
	tabCtx, tabCancel := chromedp.NewContext(browser, chromedp.WithTargetID(created.TargetID))
	chromedp.FromContext(tabCtx).BrowserContextID = bc.BrowserContextID
	cleanup := func() {
		tabCancel()
		if chromedp.FromContext(tabCtx).Target == nil {
			closeCtx, closeCancel := context.WithTimeout(browser, 10*time.Second)
			defer closeCancel()
			_, _ = cdp.Call(closeCtx, session, target.CloseTarget, target.CloseTargetParams{TargetID: created.TargetID})
		}
		dispose()
	}
	// Attach on the long-lived tabCtx so canceling a child per-page timeout
	// never stops Target.run for subsequent navigations on this worker tab.
	if err := attachTabWithin(tabCtx, 30*time.Second); err != nil {
		cleanup()
		return nil, nil, err
	}
	if auth {
		loginCtx, loginCancel := context.WithTimeout(tabCtx, 30*time.Second)
		loginErr := chromedp.Do(loginCtx,
			chromedp.EmulateViewport(1280, 800),
			chromedp.Navigate(base+"/login"),
			chromedp.WaitVisible(chromedp.CSS(`#auth-email`)),
			chromedp.SendKeys(chromedp.CSS(`#auth-email`), "admin@meridian.dev"),
			chromedp.SendKeys(chromedp.CSS(`#auth-password`), os.Getenv("ADMIN_SEED_PASSWORD")),
			chromedp.Click(chromedp.CSS(`button[type="submit"]`)),
			chromedp.WaitVisible(chromedp.CSS(`a[href="/app/customers"]`)),
		)
		loginCancel()
		if loginErr != nil {
			cleanup()
			return nil, nil, fmt.Errorf("login: %w", loginErr)
		}
	}
	return tabCtx, cleanup, nil
}

type visualViewportMetrics struct {
	ViewportWidth float64 `json:"viewportWidth"`
	DocumentWidth float64 `json:"documentWidth"`
}

type visualInkBandMetrics struct {
	Background string `json:"background"`
	Heading    string `json:"heading"`
	Paragraph  string `json:"paragraph"`
}

type meridianSurfaceSpec struct {
	name string
	path string
}

type meridianCaptureResult struct {
	surface string
	vpName  string
	scheme  string
	metrics visualViewportMetrics
	shot    []byte
	err     error
}

var meridianVisualViewports = []struct {
	name          string
	width, height int64
}{{"desktop", 1440, 1000}, {"mobile", 390, 844}}

func TestE2EVisualSurfaces(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	browser := axetest.NewBrowser(t)
	chromedptest.MustDof(t, browser, "chrome warm-up", chromedp.Navigate("about:blank"))

	anonSurfaces := []meridianSurfaceSpec{
		{"marketing", "/"}, {"auth", "/login"}, {"sdkdocs", "/docs/api"}, {"sdkdocs-entity", "/docs/api/entities/customers"},
	}
	captureMeridianSurfacesParallel(t, browser, base, anonSurfaces, false)

	loginCtx, cancel := axetest.NewTab(t, browser)
	e2eLogin(t, loginCtx, base)
	invoiceID := seedVisualRecords(t, loginCtx)
	cancel()

	authSurfaces := []meridianSurfaceSpec{
		{"app", "/app"}, {"admin", "/admin"}, {"admin-list", "/admin/entities/customers"},
		{"admin-form", "/admin/entities/plans/create"}, {"admin-trash", "/admin/entities/payments?view=deleted"},
		{"admin-record", "/admin/entities/invoices/" + invoiceID},
		{"admin-record-api", "/admin/entities/invoices/" + invoiceID + "?tab=api"},
		{"admin-audit", "/admin/audit"},
	}
	captureMeridianSurfacesParallel(t, browser, base, authSurfaces, true)
}

func captureMeridianSurfacesParallel(t *testing.T, browser context.Context, base string, surfaces []meridianSurfaceSpec, auth bool) {
	t.Helper()
	results := make([][]meridianCaptureResult, len(surfaces))
	jobs := make(chan int, len(surfaces))
	for i := range surfaces {
		jobs <- i
	}
	close(jobs)

	workers := meridianAxeWorkers(len(surfaces))
	session := chromedp.FromContext(browser).Browser
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tabCtx, cleanup, err := openMeridianWorkerTab(browser, session, base, auth, 1440, 1000)
			if err != nil {
				for idx := range jobs {
					s := surfaces[idx]
					results[idx] = []meridianCaptureResult{{surface: s.name, vpName: "setup", scheme: "all", err: err}}
				}
				return
			}
			defer cleanup()
			for idx := range jobs {
				s := surfaces[idx]
				var out []meridianCaptureResult
				for _, vp := range meridianVisualViewports {
					out = append(out, captureViewportSchemes(tabCtx, base, s.name, s.path, vp.name, vp.width, vp.height)...)
				}
				results[idx] = out
			}
		}()
	}
	wg.Wait()

	for _, batch := range results {
		for _, r := range batch {
			t.Run(r.surface+"/"+r.vpName+"/"+r.scheme, func(t *testing.T) {
				reportCaptureResult(t, r)
			})
		}
	}
}

func reportCaptureResult(t *testing.T, r meridianCaptureResult) {
	t.Helper()
	if r.err != nil {
		t.Fatalf("capture %s/%s/%s: %v", r.surface, r.vpName, r.scheme, r.err)
	}
	if r.metrics.DocumentWidth > r.metrics.ViewportWidth+1 {
		t.Errorf("horizontal overflow: document=%.1f viewport=%.1f", r.metrics.DocumentWidth, r.metrics.ViewportWidth)
	}
	if dir := os.Getenv("GOFASTR_VISUAL_DIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("meridian-%s-%s-%s.png", r.surface, r.vpName, r.scheme)), r.shot, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func seedVisualRecords(t *testing.T, ctx context.Context) string {
	t.Helper()
	const js = `(async () => {
		const post = async (path, body) => {
			const r = await fetch(path, {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)});
			if (r.status !== 201) throw new Error(path + " = " + r.status + " " + await r.text());
			const j = await r.json(); return j.id ?? j.data?.id;
		};
		const customer = await post("/api/customers", {name: "Ada Lovelace", email: "ada+" + Date.now() + "@example.com", company: "Analytical"});
		const invoice = await post("/api/invoices", {customer_id: customer, number: "INV-V" + Date.now(), amount: "1200.00"});
		const mv = await fetch("/api/invoices/" + invoice + "/transitions/issue", {method: "POST", headers: {"Content-Type": "application/json"}, body: "{}"});
		if (mv.status >= 300) throw new Error("issue = " + mv.status);
		await post("/api/payments", {invoice_id: invoice, customer_id: customer, amount: "600.00"});
		const binned = await post("/api/payments", {invoice_id: invoice, customer_id: customer, amount: "75.00", method: "wire"});
		const d = await fetch("/api/payments/" + binned, {method: "DELETE"});
		if (d.status >= 300) throw new Error("delete = " + d.status);
		return invoice;
	})()`
	var id string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &id, chromedp.EvalAwaitPromise)); err != nil || id == "" {
		t.Fatalf("seed visual records: %q (%v)", id, err)
	}
	return id
}

func captureSchemeOnLoadedTab(ctx context.Context, surface, scheme string, extraSettle time.Duration) (visualViewportMetrics, []byte, error) {
	var metrics visualViewportMetrics
	var inkBand visualInkBandMetrics
	var shot []byte
	actions := []chromedp.Action[chromedp.Void]{
		axetest.Prepare(scheme),
	}
	if extraSettle > 0 {
		actions = append(actions, chromedp.Sleep(extraSettle))
	}
	if surface == "marketing" {
		actions = append(actions, chromedptest.EvalInto(`(() => {
			const heading = [...document.querySelectorAll('.fui-card__heading')].find(h => h.textContent.trim() === "Simple, honest pricing");
			const card = heading && heading.closest('[data-cui-comp="ui-card"]');
			const paragraph = heading && heading.nextElementSibling;
			if (!heading || !card || !paragraph) return {};
			return { background: getComputedStyle(card).backgroundColor, heading: getComputedStyle(heading).color, paragraph: getComputedStyle(paragraph).color };
		})()`, &inkBand))
	}
	actions = append(actions,
		chromedptest.EvalInto(`({viewportWidth: innerWidth, documentWidth: document.documentElement.scrollWidth})`, &metrics),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			res, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{FromSurface: new(true), OptimizeForSpeed: new(true)})
			shot = res.Data
			return err
		}),
	)
	if err := chromedp.Do(ctx, actions...); err != nil {
		return metrics, nil, err
	}
	if surface == "marketing" && (inkBand.Background == "" || inkBand.Heading == inkBand.Background || inkBand.Paragraph == inkBand.Background) {
		return metrics, nil, fmt.Errorf("ink band lacks visible contrast: %#v", inkBand)
	}
	return metrics, shot, screenshotHasVariation(shot)
}

func captureViewportSchemes(tabCtx context.Context, base, surface, path, vpName string, w, h int64) []meridianCaptureResult {
	var lastResults []meridianCaptureResult
	for attempt := 1; attempt <= 6; attempt++ {
		ctx, cancel := context.WithTimeout(tabCtx, 30*time.Second)
		err := chromedp.Do(ctx,
			chromedp.EmulateViewport(w, h),
			chromedp.Navigate(base+path),
			chromedp.WaitReady(chromedp.CSS("body")),
			chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
				return chromedp.Do(ctx, chromedptest.Send(page.BringToFront, cdp.Empty{}))
			}),
		)
		if err != nil {
			cancel()
			lastResults = make([]meridianCaptureResult, len(axetest.Schemes))
			for i, scheme := range axetest.Schemes {
				lastResults[i] = meridianCaptureResult{surface: surface, vpName: vpName, scheme: scheme, err: err}
			}
			continue
		}
		var settle time.Duration
		if attempt > 1 {
			settle = 300 * time.Millisecond
		}
		out := make([]meridianCaptureResult, len(axetest.Schemes))
		allOK := true
		for i, scheme := range axetest.Schemes {
			metrics, shot, capErr := captureSchemeOnLoadedTab(ctx, surface, scheme, settle)
			out[i] = meridianCaptureResult{
				surface: surface,
				vpName:  vpName,
				scheme:  scheme,
				metrics: metrics,
				shot:    shot,
				err:     capErr,
			}
			if capErr != nil {
				allOK = false
			}
		}
		cancel()
		lastResults = out
		if allOK {
			return out
		}
	}
	return lastResults
}

func captureMeridianSurface(t *testing.T, browser context.Context, base, surface, path string) {
	t.Helper()
	tab, tabCancel := chromedp.NewContext(browser)
	defer tabCancel()
	if err := attachTabWithin(tab, 30*time.Second); err != nil {
		t.Fatalf("attach tab for %s: %v", surface, err)
	}
	for _, vp := range meridianVisualViewports {
		for _, r := range captureViewportSchemes(tab, base, surface, path, vp.name, vp.width, vp.height) {
			t.Run(surface+"/"+vp.name+"/"+r.scheme, func(t *testing.T) {
				reportCaptureResult(t, r)
			})
		}
	}
}

func screenshotHasVariation(data []byte) error {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return fmt.Errorf("decode screenshot: %w", err)
	}
	bounds := img.Bounds()
	if bounds.Empty() {
		return fmt.Errorf("empty screenshot")
	}
	r0, g0, b0, a0 := img.At(bounds.Min.X, bounds.Min.Y).RGBA()
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if r, g, b, a := img.At(x, y).RGBA(); r != r0 || g != g0 || b != b0 || a != a0 {
				return nil
			}
		}
	}
	return fmt.Errorf("single-color screenshot")
}

const meridianDBCountsSQL = `SELECT
	(SELECT COUNT(*) FROM customers WHERE user_id = (SELECT id FROM auth_users WHERE email = 'admin@meridian.dev')),
	(SELECT COUNT(*) FROM customers) + (SELECT COUNT(*) FROM invoices) + (SELECT COUNT(*) FROM subscriptions) + (SELECT COUNT(*) FROM payments),
	(SELECT COUNT(*) FROM customers WHERE user_id IS NULL OR user_id = '') + (SELECT COUNT(*) FROM invoices WHERE user_id IS NULL OR user_id = '') + (SELECT COUNT(*) FROM subscriptions WHERE user_id IS NULL OR user_id = '') + (SELECT COUNT(*) FROM payments WHERE user_id IS NULL OR user_id = '')`

func queryMeridianDBCounts(db *sql.DB) (adminCust, totalOwned, unscoped int, err error) {
	err = db.QueryRow(meridianDBCountsSQL).Scan(&adminCust, &totalOwned, &unscoped)
	return
}

func meridianSemanticDBProperties(db *sql.DB) []temporal.Property[browser.State] {
	return []temporal.Property[browser.State]{
		{Name: "all-owned-entities-owner-scoped", Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
			if _, _, unscoped, err := queryMeridianDBCounts(db); err != nil || unscoped != 0 {
				return temporal.False[browser.State](fmt.Sprintf("unscoped=%d err=%v on %s", unscoped, err, st.Path))
			}
			return temporal.True[browser.State]()
		}))},
		{Name: "customers-ui-count-matches-db", Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
			if st.Path != "/app/customers" || strings.Contains(st.URL, "?") {
				return temporal.True[browser.State]()
			}
			got, ok := st.Custom["customersCount"].(float64)
			want, _, _, err := queryMeridianDBCounts(db)
			if !ok || got < 0 || err != nil || int(got) != want {
				return temporal.False[browser.State](fmt.Sprintf("/app/customers count=%v db=%d err=%v", st.Custom["customersCount"], want, err))
			}
			return temporal.True[browser.State]()
		}))},
		{Name: "no-unescaped-bold-injection", Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
			if injected, _ := st.Custom["injectedBoldCount"].(float64); injected > 0 {
				return temporal.False[browser.State](fmt.Sprintf("detected %d unescaped <b> elements on %s", int(injected), st.Path))
			}
			return temporal.True[browser.State]()
		}))},
	}
}

func meridianAuthFilter(a browser.Action) bool {
	lbl, href := strings.ToLower(a.Label), strings.ToLower(a.Href)
	if a.Kind == browser.ActionSubmitForm {
		return !strings.Contains(href, "/auth/password") && !strings.Contains(lbl, "password") && !strings.Contains(href, "/app/webhooks/new")
	}
	return a.Kind != browser.ActionClick || (!strings.Contains(lbl, "sign out") && !strings.Contains(lbl, "cerrar sesión") && !strings.Contains(href, "/auth/logout") && !strings.Contains(href, "/es/"))
}

func TestPropertyMeridianTemporal(t *testing.T) {
	skipShort(t)
	steps := 60
	if v, err := strconv.Atoi(os.Getenv("GOFASTR_TEMPORAL_STEPS")); err == nil && v > 0 {
		steps = v
	}
	var dbDir string
	base := e2eBootAppIn(t, func(dir string) { dbDir = dir; mustOK(t, os.CopyFS(filepath.Join(dir, "static"), os.DirFS("static"))) })
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dbDir, "e2e.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	mustOK(t, err)
	t.Cleanup(func() { _ = db.Close() })

	t.Run("public", func(t *testing.T) {
		res := temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
			Driver:          browser.NewTestDriver(t, browser.Config{Origin: base + "/", SettleDelay: 35 * time.Millisecond}),
			Properties:      append(browser.GoFastrDefaults(), browser.NoHardNavigation("/", "/pricing", "/about", "/privacy", "/terms")),
			Actions:         browser.DefaultActions(),
			Seed:            17,
			MaxSteps:        steps,
			ExitOnViolation: true,
		})
		sum := browser.SummarizeTrace(res.Trace)
		if sum.Paths < 2 {
			t.Fatalf("expected >=2 public paths, got %d", sum.Paths)
		}
		t.Logf("public temporal run: steps=%d paths=%d maxListeners=%d maxLiveDOM=%d stop=%s", res.Steps, sum.Paths, sum.MaxListeners, sum.MaxLiveDOM, res.StopReason)
	})

	t.Run("authenticated", func(t *testing.T) {
		ctx := chromedptest.Context(t, chromedptest.WindowSize(1024, 768), chromedptest.Timeout(180*time.Second))
		e2eLogin(t, ctx, base)
		startCust, startRows, _, err := queryMeridianDBCounts(db)
		mustOK(t, err)
		props := append(browser.GoFastrDefaults(), browser.NoHardNavigationPrefix("/app"), browser.NoHardNavigationPrefix("/admin"))
		res := temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
			Driver: browser.NewTestDriver(t, browser.Config{
				Origin: base + "/app/customers", Context: ctx, SettleDelay: 75 * time.Millisecond,
				Extractors: map[string]string{
					"customersCount":    `(() => { const scope = document.querySelector('main header, main [data-cui-page-header]') || document.querySelector('main') || document.body; const m = (scope.innerText || '').match(/\b(\d+)\s+customers?\b/i); return m ? parseInt(m[1], 10) : -1; })()`,
					"injectedBoldCount": `Array.from(document.querySelectorAll('b')).filter(b => /^\d+$/.test((b.textContent || '').trim())).length`,
				},
			}),
			Properties: append(props, meridianSemanticDBProperties(db)...),
			Actions:    temporal.FilterGenerator(browser.DefaultActionsWithForms(), meridianAuthFilter),
			Seed:       23, MaxSteps: steps, ExitOnViolation: true,
		})
		endCust, endRows, _, err := queryMeridianDBCounts(db)
		sum := browser.SummarizeTrace(res.Trace)
		if err != nil || sum.Paths < 2 || sum.Forms == 0 || endRows <= startRows {
			t.Fatalf("authenticated coverage: err=%v paths=%d forms=%d rows=%d->%d", err, sum.Paths, sum.Forms, startRows, endRows)
		}
		t.Logf("authenticated temporal run: steps=%d paths=%d formsSubmitted=%d customers=%d->%d ownedRows=%d->%d maxListeners=%d maxLiveDOM=%d stop=%s",
			res.Steps, sum.Paths, sum.Forms, startCust, endCust, startRows, endRows, sum.MaxListeners, sum.MaxLiveDOM, res.StopReason)
	})
}
