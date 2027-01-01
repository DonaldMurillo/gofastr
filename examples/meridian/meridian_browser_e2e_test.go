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
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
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
	dir := t.TempDir()
	binName := "app"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	bin := filepath.Join(dir, binName)
	build := exec.Command("go", "build", "-o", bin, ".")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		t.Fatalf("build: %v", err)
	}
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

func TestE2E_CustomersSortQueryNav(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)

	const sortAnchor = `.fui-data-table th:first-child a.fui-data-table__sort`
	var mark int
	var first, loc string
	chromedptest.MustDof(t, ctx, "sort flow",
		chromedp.Navigate(base+"/app/customers"),
		chromedp.WaitVisible(chromedp.CSS(`.fui-data-table`)),
		chromedp.Evaluate[chromedp.Void](`window.__e2eMark = 1`),
		chromedp.Click(chromedp.CSS(sortAnchor)),
		chromedp.Sleep(700*time.Millisecond),
		chromedp.Click(chromedp.CSS(sortAnchor)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('.fui-data-table tbody tr td').innerText`, &first),
		chromedptest.EvalInto(`window.__e2eMark || 0`, &mark),
		chromedptest.EvalInto(`location.search`, &loc),
	)
	if first != "Tim Berners-Lee" || mark != 1 || loc != "?dir=desc&sort=name" {
		t.Errorf("first=%q mark=%d loc=%q", first, mark, loc)
	}
}

func TestE2E_CustomersPageQueryNav(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	e2eLogin(t, ctx, base)

	var mark, rows int
	var loc string
	chromedptest.MustDof(t, ctx, "page flow",
		chromedp.Navigate(base+"/app/customers"),
		chromedp.WaitVisible(chromedp.CSS(`.fui-data-table`)),
		chromedp.Evaluate[chromedp.Void](`window.__e2eMark = 1`),
		chromedp.Click(chromedp.CSS(`.fui-data-table__footer a[href$="page=2"]`)),
		chromedp.Sleep(700*time.Millisecond),
		chromedptest.EvalInto(`document.querySelectorAll('.fui-data-table tbody tr').length`, &rows),
		chromedptest.EvalInto(`window.__e2eMark || 0`, &mark),
		chromedptest.EvalInto(`location.search`, &loc),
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
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800), chromedptest.Timeout(5*time.Minute))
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
	for _, loc := range []struct{ tag, dashboard string }{
		{pseudoLocale, i18nui.Pseudo(i18nui.AdminDashboard.English())},
		{"es", "Panel"},
	} {
		checkLocaleOverflow(t, ctx, base, loc.tag, loc.dashboard, paths)
	}
}

func checkLocaleOverflow(t *testing.T, ctx context.Context, base, tag, dashboard string, paths []string) {
	t.Helper()
	prefix := "/" + strings.ToLower(tag)
	var heading string
	chromedptest.MustDo(t, ctx,
		chromedp.EmulateViewport(1280, 800),
		chromedp.Navigate(base+prefix+"/admin"),
		chromedptest.Into(&heading, chromedp.Text(chromedp.CSS(`h1`))),
	)
	if !strings.Contains(heading, dashboard) {
		t.Fatalf("setup: admin in %s heading=%q, want %q", tag, heading, dashboard)
	}
	for _, size := range []struct {
		name string
		w, h int64
	}{{"desktop", 1280, 800}, {"phone", 375, 812}} {
		for _, path := range paths {
			var problems []string
			chromedptest.MustDof(t, ctx, fmt.Sprintf("%s %s %s", tag, size.name, path),
				chromedp.EmulateViewport(size.w, size.h),
				chromedp.Navigate(base+prefix+path),
				chromedp.WaitVisible(chromedp.CSS(`main`)),
				chromedp.Sleep(300*time.Millisecond),
				chromedptest.EvalInto(overflowProbe, &problems),
			)
			for _, p := range problems {
				t.Errorf("%s %s %s: %s", tag, size.name, path, p)
			}
		}
	}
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

func TestE2EVisualSurfaces(t *testing.T) {
	skipShort(t)
	base := e2eBootApp(t)
	browser := axetest.NewBrowser(t)
	chromedptest.MustDof(t, browser, "chrome warm-up", chromedp.Navigate("about:blank"))
	for _, s := range []struct{ name, path string }{
		{"marketing", "/"}, {"auth", "/login"}, {"sdkdocs", "/docs/api"}, {"sdkdocs-entity", "/docs/api/entities/customers"},
	} {
		captureMeridianSurface(t, browser, base, s.name, s.path)
	}
	loginCtx, cancel := axetest.NewTab(t, browser)
	e2eLogin(t, loginCtx, base)
	invoiceID := seedVisualRecords(t, loginCtx)
	cancel()
	for _, s := range []struct{ name, path string }{
		{"app", "/app"}, {"admin", "/admin"}, {"admin-list", "/admin/entities/customers"},
		{"admin-form", "/admin/entities/plans/create"}, {"admin-trash", "/admin/entities/payments?view=deleted"},
		{"admin-record", "/admin/entities/invoices/" + invoiceID},
		{"admin-record-api", "/admin/entities/invoices/" + invoiceID + "?tab=api"},
		{"admin-audit", "/admin/audit"},
	} {
		captureMeridianSurface(t, browser, base, s.name, s.path)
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

func captureOneAttempt(browser context.Context, base, surface, path, scheme string, w, h int64) (visualViewportMetrics, []byte, error) {
	tab, tabCancel := chromedp.NewContext(browser)
	defer tabCancel()
	ctx, timeoutCancel := context.WithTimeout(tab, 30*time.Second)
	defer timeoutCancel()
	var metrics visualViewportMetrics
	var inkBand visualInkBandMetrics
	var shot []byte
	actions := []chromedp.Action[chromedp.Void]{
		chromedp.EmulateViewport(w, h),
		chromedp.Navigate(base + path),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			return chromedp.Do(ctx, chromedptest.Send(page.BringToFront, cdp.Empty{}))
		}),
		axetest.Prepare(scheme),
		chromedp.Sleep(300 * time.Millisecond),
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

func captureSurfaceVariant(t *testing.T, browser context.Context, base, surface, path, vpName, scheme string, w, h int64) {
	t.Helper()
	var metrics visualViewportMetrics
	var shot []byte
	var lastErr error
	for attempt := 1; attempt <= 6; attempt++ {
		metrics, shot, lastErr = captureOneAttempt(browser, base, surface, path, scheme, w, h)
		if lastErr == nil {
			break
		}
		t.Logf("capture attempt %d failed: %v", attempt, lastErr)
	}
	if lastErr != nil {
		t.Fatalf("capture %s after retries: %v", path, lastErr)
	}
	if metrics.DocumentWidth > metrics.ViewportWidth+1 {
		t.Errorf("horizontal overflow: document=%.1f viewport=%.1f", metrics.DocumentWidth, metrics.ViewportWidth)
	}
	if dir := os.Getenv("GOFASTR_VISUAL_DIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("meridian-%s-%s-%s.png", surface, vpName, scheme)), shot, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func captureMeridianSurface(t *testing.T, browser context.Context, base, surface, path string) {
	t.Helper()
	for _, vp := range []struct {
		name          string
		width, height int64
	}{{"desktop", 1440, 1000}, {"mobile", 390, 844}} {
		for _, scheme := range axetest.Schemes {
			t.Run(surface+"/"+vp.name+"/"+scheme, func(t *testing.T) {
				captureSurfaceVariant(t, browser, base, surface, path, vp.name, scheme, vp.width, vp.height)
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

func meridianTemporalSteps() int {
	if raw := os.Getenv("GOFASTR_TEMPORAL_STEPS"); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			return v
		}
	}
	return 60
}

func summarizeTemporalTrace(tr temporal.Trace[browser.State, browser.Action]) (paths, forms, maxListeners, maxLiveDOM int) {
	seen := map[string]bool{}
	for _, s := range tr.Steps {
		if s.State.Path != "" {
			seen[s.State.Path] = true
		}
		if s.Action != nil && s.Action.Kind == browser.ActionSubmitForm {
			forms++
		}
		maxListeners = max(maxListeners, s.State.JSEventListeners)
		maxLiveDOM = max(maxLiveDOM, s.State.LiveDOMNodes)
	}
	return len(seen), forms, maxListeners, maxLiveDOM
}

func queryMeridianDBCounts(db *sql.DB) (adminCustomers, totalOwnedRows, unscopedRows int, err error) {
	for _, tbl := range []string{"customers", "invoices", "subscriptions", "payments"} {
		var u, n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl + ` WHERE user_id IS NULL OR user_id = ''`).Scan(&u); err != nil {
			return 0, 0, 0, err
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil {
			return 0, 0, 0, err
		}
		unscopedRows += u
		totalOwnedRows += n
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM customers WHERE user_id = (SELECT id FROM auth_users WHERE email = 'admin@meridian.dev')`).Scan(&adminCustomers); err != nil {
		return 0, 0, 0, err
	}
	return adminCustomers, totalOwnedRows, unscopedRows, nil
}

func checkMeridianOwnerScope(db *sql.DB, st browser.State) temporal.Formula[browser.State] {
	_, _, unscoped, err := queryMeridianDBCounts(db)
	if err != nil {
		return temporal.False[browser.State](fmt.Sprintf("query unscoped rows on %s: %v", st.Path, err))
	}
	if unscoped != 0 {
		return temporal.False[browser.State](fmt.Sprintf("found %d unscoped rows across owned tables after %v on %s", unscoped, st.LastAction, st.Path))
	}
	return temporal.True[browser.State]()
}

func checkMeridianCustomersCount(db *sql.DB, st browser.State) temporal.Formula[browser.State] {
	if st.Path != "/app/customers" || strings.Contains(st.URL, "?") {
		return temporal.True[browser.State]()
	}
	got, ok := st.Custom["customersCount"].(float64)
	if !ok || got < 0 {
		return temporal.False[browser.State](fmt.Sprintf("/app/customers missing valid customer count (got %v)", st.Custom["customersCount"]))
	}
	want, _, _, err := queryMeridianDBCounts(db)
	if err != nil {
		return temporal.False[browser.State](fmt.Sprintf("query admin customers: %v", err))
	}
	if int(got) != want {
		return temporal.False[browser.State](fmt.Sprintf("/app/customers rendered %d customers, DB has %d", int(got), want))
	}
	return temporal.True[browser.State]()
}

func meridianSemanticDBProperties(db *sql.DB) []temporal.Property[browser.State] {
	return []temporal.Property[browser.State]{
		{
			Name: "all-owned-entities-owner-scoped",
			Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
				return checkMeridianOwnerScope(db, st)
			})),
		},
		{
			Name: "customers-ui-count-matches-db",
			Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
				return checkMeridianCustomersCount(db, st)
			})),
		},
		{
			Name: "no-unescaped-bold-injection",
			Formula: temporal.Always(temporal.Observe(func(st browser.State) temporal.Formula[browser.State] {
				injected, _ := st.Custom["injectedBoldCount"].(float64)
				if injected > 0 {
					return temporal.False[browser.State](fmt.Sprintf("detected %d unescaped injected <b> elements on %s", int(injected), st.Path))
				}
				return temporal.True[browser.State]()
			})),
		},
	}
}

func TestPropertyMeridianTemporal(t *testing.T) {
	skipShort(t)
	steps := meridianTemporalSteps()
	var dbDir string
	base := e2eBootAppIn(t, func(dir string) {
		dbDir = dir
		if err := os.CopyFS(filepath.Join(dir, "static"), os.DirFS("static")); err != nil {
			t.Fatalf("copy static: %v", err)
		}
	})
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dbDir, "e2e.db")+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatalf("open meridian db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	t.Run("public", func(t *testing.T) {
		drv := browser.NewTestDriver(t, browser.Config{
			Origin:      base + "/",
			SettleDelay: 35 * time.Millisecond,
		})
		props := append(
			browser.GoFastrDefaults(),
			browser.NoHardNavigation("/", "/pricing", "/about", "/privacy", "/terms"),
		)
		res := temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
			Driver:          drv,
			Properties:      props,
			Actions:         browser.DefaultActions(),
			Seed:            17,
			MaxSteps:        steps,
			ExitOnViolation: true,
		})
		paths, _, maxL, maxLive := summarizeTemporalTrace(res.Trace)
		if paths < 2 {
			t.Fatalf("expected public exploration to visit at least 2 paths, visited %d", paths)
		}
		t.Logf("public temporal run: steps=%d paths=%d maxListeners=%d maxLiveDOM=%d stop=%s", res.Steps, paths, maxL, maxLive, res.StopReason)
	})

	t.Run("authenticated", func(t *testing.T) {
		ctx := chromedptest.Context(t, chromedptest.WindowSize(1024, 768), chromedptest.Timeout(180*time.Second))
		e2eLogin(t, ctx, base)
		startCust, startRows, _, err := queryMeridianDBCounts(db)
		if err != nil {
			t.Fatalf("initial db counts: %v", err)
		}
		drv := browser.NewTestDriver(t, browser.Config{
			Origin:      base + "/app/customers",
			Context:     ctx,
			SettleDelay: 75 * time.Millisecond,
			Extractors: map[string]string{
				"customersCount":    `(() => { const scope = document.querySelector('main header, main [data-cui-page-header]') || document.querySelector('main') || document.body; const m = (scope.innerText || '').match(/\b(\d+)\s+customers?\b/i); return m ? parseInt(m[1], 10) : -1; })()`,
				"injectedBoldCount": `Array.from(document.querySelectorAll('b')).filter(b => /^\d+$/.test((b.textContent || '').trim())).length`,
			},
		})
		actions := temporal.FilterGenerator(browser.DefaultActionsWithForms(), func(a browser.Action) bool {
			lbl := strings.ToLower(a.Label)
			href := strings.ToLower(a.Href)
			if a.Kind == browser.ActionSubmitForm {
				return !strings.Contains(href, "/auth/password") &&
					!strings.Contains(lbl, "password") &&
					!strings.Contains(href, "/app/webhooks/new")
			}
			if a.Kind != browser.ActionClick {
				return true
			}
			return !strings.Contains(lbl, "sign out") &&
				!strings.Contains(lbl, "cerrar sesión") &&
				!strings.Contains(href, "/auth/logout") &&
				!strings.Contains(href, "/es/")
		})
		props := append(browser.GoFastrDefaults(),
			browser.NoHardNavigationPrefix("/app"),
			browser.NoHardNavigationPrefix("/admin"),
		)
		props = append(props, meridianSemanticDBProperties(db)...)
		res := temporal.Check(t, context.Background(), temporal.Config[browser.State, browser.Action]{
			Driver:          drv,
			Properties:      props,
			Actions:         actions,
			Seed:            23,
			MaxSteps:        steps,
			ExitOnViolation: true,
		})
		endCust, endRows, _, err := queryMeridianDBCounts(db)
		if err != nil {
			t.Fatalf("final db counts: %v", err)
		}
		paths, forms, maxL, maxLive := summarizeTemporalTrace(res.Trace)
		if paths < 2 || forms == 0 {
			t.Fatalf("expected authenticated exploration to visit >=2 paths and submit >=1 form, got paths=%d forms=%d", paths, forms)
		}
		t.Logf("authenticated temporal run: steps=%d paths=%d formsSubmitted=%d customers=%d->%d ownedRows=%d->%d maxListeners=%d maxLiveDOM=%d stop=%s",
			res.Steps, paths, forms, startCust, endCust, startRows, endRows, maxL, maxLive, res.StopReason)
	})
}
