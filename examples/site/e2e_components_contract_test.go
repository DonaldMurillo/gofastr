package main

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// Contract tests for each /components/* primitive, assert the
// behavioural baseline that other people build on. Failing any of
// these means the primitive has regressed and apps depending on it
// will silently break.
//
// Each test exercises one primitive end-to-end through a real
// headless browser: open, ARIA attrs, focus management, dismiss
// affordances. Keeps tight signal-to-noise, one assert per
// behaviour, no scaffolding noise.

// --- Modal ---------------------------------------------------------

func TestE2E_Modal_OpensWithCorrectARIA(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var role, ariaModal, labelledBy string
	var backdrop bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/modal"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-open="site-demo-modal"]').click()`),
		waitFor(`(() => {
            const el = document.querySelector('[data-cui-widget="site-demo-modal"]');
            return !!el && !el.hasAttribute('hidden') && getComputedStyle(el).display !== 'none' && !!document.querySelector('[data-cui-widget="site-demo-modal"]')?.matches(':modal');
        })()`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="site-demo-modal"]')?.tagName.toLowerCase()`, &role),
		chromedptest.EvalInto(`String(!!document.querySelector('[data-cui-widget="site-demo-modal"]')?.matches(':modal'))`, &ariaModal),
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="site-demo-modal"]')?.getAttribute('aria-labelledby')`, &labelledBy),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="site-demo-modal"]')?.matches(':modal')`, &backdrop),
	); err != nil {
		t.Fatalf("modal: %v", err)
	}
	if role != "dialog" {
		t.Errorf("modal root = <%s>, want <dialog>", role)
	}
	if ariaModal != "true" {
		t.Errorf(":modal = %q, want true (opened with showModal)", ariaModal)
	}
	if labelledBy != "site-demo-modal-heading" {
		t.Errorf("aria-labelledby = %q, want site-demo-modal-heading", labelledBy)
	}
	if !backdrop {
		t.Error("expected backdrop element to be present")
	}
}

func TestE2E_Modal_EscClosesAndReturnsFocus(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var dismissed bool
	var bodyOverflow string
	var focusReturned bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/modal"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-open="site-demo-modal"]').focus()`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-open="site-demo-modal"]').click()`),
		// Lazy-fetched widget needs time for the chrome request + mount.
		waitFor(`(() => {
            const el = document.querySelector('[data-cui-widget="site-demo-modal"]');
            return !!el && !el.hasAttribute('hidden') && getComputedStyle(el).display !== 'none';
        })()`),
		// Opening adds the widgetfocus module, the modal's only Escape
		// handler, and does not wait for it. An Escape sent before it
		// registers is lost, so wait for the page's modules again.
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true}))`),
		waitFor(`(() => {
            const el = document.querySelector('[data-cui-widget="site-demo-modal"]');
            const closed = !el || el.hasAttribute('hidden') || getComputedStyle(el).display === 'none';
            return closed && document.documentElement.style.overflow === '' && document.activeElement === document.querySelector('button[data-cui-open="site-demo-modal"]');
        })()`),
		// Lazy-fetched (non-hydrated) widgets are detached on close;
		// SSR-inlined (hydrated) widgets are hidden in place. Either
		// way the widget should NOT be visible after Esc.
		chromedptest.EvalInto(`(() => {
            const el = document.querySelector('[data-cui-widget="site-demo-modal"]');
            return !el || el.hasAttribute('hidden') || getComputedStyle(el).display === 'none';
        })()`, &dismissed),
		chromedptest.EvalInto(`document.documentElement.style.overflow`, &bodyOverflow),
		chromedptest.EvalInto(`document.activeElement === document.querySelector('button[data-cui-open="site-demo-modal"]')`, &focusReturned),
	); err != nil {
		t.Fatalf("modal Esc: %v", err)
	}
	if !dismissed {
		t.Error("modal should be dismissed after Esc (detached if lazy-fetched, hidden if SSR-inlined)")
	}
	if bodyOverflow != "" {
		t.Errorf("body overflow = %q, want '' (scroll restored)", bodyOverflow)
	}
	if !focusReturned {
		t.Error("focus should return to opener button on close")
	}
}

func TestE2E_Modal_DeepLinkOpensFromURL(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var heading string
	if err := chromedp.Do(ctx,
		// site-demo-modal deep-link: ?modal=user-edit&user_id=42
		chromedp.Navigate(base+"/components/modal?modal=user-edit&user_id=42"),
		pageReady(),
		waitFor(`(document.querySelector('[data-cui-widget="site-demo-modal"] h3')?.textContent || '').includes('Edit user')`), // boot-time deep-link sync
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="site-demo-modal"] h3')?.textContent`, &heading),
	); err != nil {
		t.Fatalf("modal deeplink: %v", err)
	}
	// The site modal heading is "Edit user" (static; user_id is a deep-link param
	// that seeds a signal but the body text does not interpolate it).
	if !strings.Contains(heading, "Edit user") {
		t.Errorf("deeplinked modal heading = %q, want to contain 'Edit user'", heading)
	}
}

// --- Drawer --------------------------------------------------------

func TestE2E_Drawer_OpensWithBackdropAndScrollLock(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var role, ariaModal string
	var backdrop bool
	var overflow string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/drawer"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button[data-cui-open="site-demo-drawer"]').click()`),
		waitFor(`!!document.querySelector('[data-cui-widget="site-demo-drawer"]') && !!document.querySelector('[data-cui-widget="site-demo-drawer"]')?.matches(':modal') && document.documentElement.style.overflow === 'hidden'`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="site-demo-drawer"]')?.tagName.toLowerCase()`, &role),
		chromedptest.EvalInto(`String(!!document.querySelector('[data-cui-widget="site-demo-drawer"]')?.matches(':modal'))`, &ariaModal),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="site-demo-drawer"]')?.matches(':modal')`, &backdrop),
		chromedptest.EvalInto(`document.documentElement.style.overflow`, &overflow),
	); err != nil {
		t.Fatalf("drawer: %v", err)
	}
	if role != "dialog" {
		t.Errorf("drawer root = <%s>, want <dialog>", role)
	}
	if ariaModal != "true" {
		t.Errorf("drawer :modal = %q, want true", ariaModal)
	}
	if !backdrop {
		t.Error("drawer should have a backdrop")
	}
	if overflow != "hidden" {
		t.Errorf("drawer should lock body scroll; got overflow=%q", overflow)
	}
}

// --- Toast ---------------------------------------------------------

func TestE2E_Toast_ServerHeaderFiresToast(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var titles string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toast"),
		pageReady(),
		// The server-toast button on site is #guide-toast-server-header ("Server X-Gofastr-Toast").
		chromedp.Evaluate[chromedp.Void](`document.getElementById('guide-toast-server-header').click()`),
		waitFor(`Array.from(document.querySelectorAll('.fui-notification__title')).some(n => n.textContent.includes('Saved'))`),
		chromedptest.EvalInto(`Array.from(document.querySelectorAll('.fui-notification__title')).map(n => n.textContent).join(',')`, &titles),
	); err != nil {
		t.Fatalf("toast server: %v", err)
	}
	if !strings.Contains(titles, "Saved") {
		t.Errorf("expected server toast 'Saved' in titles=%q", titles)
	}
}

func TestE2E_Toast_ClientJSAPIFiresToast(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var title, role string
	var hasLive bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/toast"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.toast({variant: 'danger', title: 'Test alert', body: 'body'})`),
		waitFor(`document.querySelector('.fui-notification__title')?.textContent === 'Test alert'`),
		chromedptest.EvalInto(`document.querySelector('.fui-notification__title')?.textContent`, &title),
		chromedptest.EvalInto(`document.querySelector('.fui-notification')?.getAttribute('role')`, &role),
		chromedptest.EvalInto(`document.querySelector('.fui-notification')?.hasAttribute('aria-live')`, &hasLive),
	); err != nil {
		t.Fatalf("toast client: %v", err)
	}
	if title != "Test alert" {
		t.Errorf("client toast title = %q", title)
	}
	if role != "alert" {
		t.Errorf("danger variant should use role=alert; got %q", role)
	}
	if hasLive {
		t.Error("danger variant should announce through role=alert without redundant aria-live")
	}
}

// Note: burst-of-3 test dropped, the site's /components/toast page has
// client + server toast buttons but no "burst of 3" multi-toast trigger.

// --- Menu ----------------------------------------------------------

func TestE2E_Menu_RolesAndKeyboardNav(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	var triggerHasPopup, panelRole, afterArrowDown, afterEnd, afterTypeS string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/menu"),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('summary.fui-menu__trigger')?.getAttribute('aria-haspopup')`, &triggerHasPopup),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('summary.fui-menu__trigger').click()`),
		waitFor(`(() => {
            const d = document.querySelector('summary.fui-menu__trigger').closest('details');
            const item = document.querySelector('[role="menuitem"]');
            return d.open && !!item && item.getClientRects().length > 0;
        })()`),
		chromedptest.EvalInto(`document.querySelector('[role="menu"]')?.getAttribute('role')`, &panelRole),
		// Keyboard nav: dispatch on the focused item so e.target.closest works.
		// Site menu items: Profile → Settings → Sign out
		chromedptest.EvalInto(`(() => {
            const items = document.querySelectorAll('[role="menuitem"]');
            items[0].focus();
            items[0].dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowDown', bubbles:true, cancelable:true}));
            return document.activeElement?.textContent.trim();
        })()`, &afterArrowDown),
		chromedptest.EvalInto(`(() => {
            document.activeElement.dispatchEvent(new KeyboardEvent('keydown', {key:'End', bubbles:true, cancelable:true}));
            return document.activeElement?.textContent.trim();
        })()`, &afterEnd),
		// Type-ahead 'a' from first item should jump to Archive draft.
		chromedptest.EvalInto(`(() => {
            const items = document.querySelectorAll('[role="menuitem"]');
            items[0].focus();
            items[0].dispatchEvent(new KeyboardEvent('keydown', {key:'a', bubbles:true, cancelable:true}));
            return document.activeElement?.textContent.trim();
        })()`, &afterTypeS),
	); err != nil {
		t.Fatalf("menu: %v", err)
	}
	if triggerHasPopup != "menu" {
		t.Errorf("aria-haspopup = %q", triggerHasPopup)
	}
	if panelRole != "menu" {
		t.Errorf("panel role = %q", panelRole)
	}
	if afterArrowDown != "Copy invoice ID" {
		t.Errorf("ArrowDown from Browse components should reach Copy invoice ID, got %q", afterArrowDown)
	}
	if afterEnd != "Archive draft" {
		t.Errorf("End should jump to last item Archive draft, got %q", afterEnd)
	}
	if afterTypeS != "Archive draft" {
		t.Errorf("Type-ahead 'a' should jump to Archive draft, got %q", afterTypeS)
	}
}

// --- Sidebar (mobile nav drawer) -----------------------------------
//
// The /components/sidebar showcase renders a ui.Sidebar whose hamburger
// (< 900px) opens the guide-sidebar-drawer widget mounted from the same
// SidebarConfig. That drawer must open as a modal dialog and carry the
// exact same destinations and current-page state as the inline rail.

func TestE2E_Sidebar_HamburgerOpensDrawer(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	const extractNav = `(root) => [...document.querySelectorAll(root + ' nav a[href]')].map(a => ({
		href: a.getAttribute('href') || '',
		label: (a.querySelector('.fui-sidebar__label')?.textContent || a.textContent || '').trim(),
		current: a.getAttribute('aria-current') || '',
	}))`
	type navLink struct {
		Href    string `json:"href"`
		Label   string `json:"label"`
		Current string `json:"current"`
	}

	var triggerExists, drawerPresent bool
	var role, ariaModal string
	var inlineLinks, drawerLinks []navLink
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/sidebar"),
		pageReady(),
		chromedptest.EvalInto(`!!document.querySelector('button.fui-sidebar__hamburger[data-cui-open="guide-sidebar-drawer"]')`, &triggerExists),
		chromedptest.EvalInto(`(`+extractNav+`)('#example [data-hui-sidebar] .fui-sidebar__inline')`, &inlineLinks),
		// Click via JS so the test is viewport-independent, the open is gated
		// on the runtime handler, not CSS visibility.
		chromedp.Evaluate[chromedp.Void](`document.querySelector('button.fui-sidebar__hamburger[data-cui-open="guide-sidebar-drawer"]')?.click()`),
		waitFor(`!!document.querySelector('[data-cui-widget="guide-sidebar-drawer"]')`),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="guide-sidebar-drawer"]')`, &drawerPresent),
		// Coalesce undefined→'' so an absent drawer fails on the assertion below
		// rather than a chromedp "undefined value" error.
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="guide-sidebar-drawer"]')?.tagName.toLowerCase() ?? ''`, &role),
		chromedptest.EvalInto(`String(!!document.querySelector('[data-cui-widget="guide-sidebar-drawer"]')?.matches(':modal')) ?? ''`, &ariaModal),
		chromedptest.EvalInto(`(`+extractNav+`)('[data-cui-widget="guide-sidebar-drawer"]')`, &drawerLinks),
	); err != nil {
		t.Fatalf("sidebar hamburger: %v", err)
	}
	if !triggerExists {
		t.Fatal("hamburger trigger button[data-cui-open=guide-sidebar-drawer] missing from the showcase")
	}
	if !drawerPresent {
		t.Fatal("hamburger click did not open the sidebar drawer — guide-sidebar-drawer is not mounted")
	}
	if role != "dialog" {
		t.Errorf("sidebar drawer root = <%s>, want <dialog>", role)
	}
	if ariaModal != "true" {
		t.Errorf("sidebar drawer :modal = %q, want true", ariaModal)
	}
	if len(inlineLinks) == 0 {
		t.Fatal("inline sidebar rendered no navigation links")
	}
	if len(drawerLinks) != len(inlineLinks) {
		t.Fatalf("drawer link count = %d (%v), want %d matching inline rail (%v)", len(drawerLinks), drawerLinks, len(inlineLinks), inlineLinks)
	}
	foundCurrent := false
	for i := range inlineLinks {
		if drawerLinks[i] != inlineLinks[i] {
			t.Errorf("drawer link[%d] = %+v, want %+v (matching inline rail)", i, drawerLinks[i], inlineLinks[i])
		}
		if drawerLinks[i].Href == "/components/sidebar" && drawerLinks[i].Current == "page" {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		t.Errorf("sidebar drawer missing aria-current=\"page\" on /components/sidebar: %+v", drawerLinks)
	}
}

func TestE2E_SidebarVariantsAdaptAndPersist(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := startE2EServer(t)
	ctx := newE2EBrowserCtx(t)

	const storageKey = "gofastr.sidebar.guide-sidebar-drawer.collapsed"
	var collapsed, persisted, labelHidden, offCanvasHidden, hamburgerVisible bool
	var offCanvasState []bool
	var expanded string
	var inlineWidth float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/components/sidebar"),
		pageReady(),
		chromedp.Evaluate[chromedp.Void](`localStorage.removeItem("`+storageKey+`")`),
		chromedp.Reload(),
		pageReady(),
		chromedp.WaitVisible(chromedp.CSS(`[data-hui-sidebar-toggle]`)),
		chromedp.Click(chromedp.CSS(`[data-hui-sidebar-toggle]`)),
		chromedptest.EvalInto(`document.querySelector('[data-hui-sidebar]')?.dataset.collapsed === 'true'`, &collapsed),
		chromedptest.EvalInto(`document.querySelector('[data-hui-sidebar-toggle]')?.getAttribute('aria-expanded') ?? ''`, &expanded),
		// Labels are clipped (visually-hidden pattern), NOT display:none,
		// focusable links must keep their accessible names when collapsed.
		chromedptest.EvalInto(`(() => {
			const l = document.querySelector('[data-hui-sidebar] .fui-sidebar__label');
			const cs = getComputedStyle(l);
			return cs.position === 'absolute' && l.getBoundingClientRect().width <= 1 && cs.display !== 'none';
		})()`, &labelHidden),
		chromedptest.EvalInto(`document.querySelector('[data-hui-sidebar] .fui-sidebar__inline').getBoundingClientRect().width`, &inlineWidth),
		chromedp.Reload(),
		pageReady(),
		chromedptest.EvalInto(`document.querySelector('[data-hui-sidebar]')?.dataset.collapsed === 'true'`, &persisted),
		chromedptest.EvalInto(`
			const sidebar = document.querySelector('[data-hui-sidebar]');
			// An off-canvas render names the variant on the root AND on the
			// drawer hamburger (its visibility keys on its own modifier, so
			// the standalone SidebarDrawerTrigger works outside the root).
			sidebar.classList.remove('fui-sidebar--collapsible');
			sidebar.classList.add('fui-sidebar--off-canvas');
			sidebar.querySelector('.fui-sidebar__hamburger').classList.replace('fui-sidebar__hamburger--collapsible', 'fui-sidebar__hamburger--off-canvas');
			[
				getComputedStyle(sidebar.querySelector('.fui-sidebar__inline')).display === 'none',
				getComputedStyle(sidebar.querySelector('.fui-sidebar__hamburger')).display !== 'none'
			]
		`, &offCanvasState),
	); err != nil {
		t.Fatalf("sidebar variants: %v", err)
	}
	if len(offCanvasState) == 2 {
		offCanvasHidden, hamburgerVisible = offCanvasState[0], offCanvasState[1]
	}
	if !collapsed || expanded != "false" || !labelHidden || inlineWidth > 80 {
		t.Errorf("collapsed state incomplete: collapsed=%v expanded=%q labelHidden=%v width=%.1f", collapsed, expanded, labelHidden, inlineWidth)
	}
	if !persisted {
		t.Error("collapsed state did not survive reload")
	}
	if !offCanvasHidden || !hamburgerVisible {
		t.Errorf("off-canvas desktop state incorrect: inlineHidden=%v hamburgerVisible=%v", offCanvasHidden, hamburgerVisible)
	}
}
