package runtime

// Widget chrome (the MountSidebar phone drawer) is fetched and mounted
// after load, so its nav links are not in the document for the
// load-time sweep, and no navigation follows to sweep them. The module
// sweeps a root when the widgets module announces it (fui:widget-open).

import (
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestWidgetOpenMarksCurrentLink(t *testing.T) {
	chromedptest.Parallel(t)
	srv := activelinkSweepServer(t, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	// The mounted root stands in for lazily fetched drawer chrome: the
	// server rendered it with no current path, so nothing is marked.
	const mount = `(() => {
		const root = document.createElement('div');
		root.setAttribute('data-cui-widget', 'ui-sidebar-drawer');
		root.innerHTML = '<nav aria-label="Primary">' +
			'<a id="d-orders" href="/orders" data-cui-activelink>Orders</a>' +
			'<a id="d-sub" href="/settings" data-cui-activelink data-cui-match-prefix="/settings">Settings</a>' +
			'</nav>';
		document.body.appendChild(root);
		document.dispatchEvent(new CustomEvent('fui:widget-open',
			{detail: {name: 'ui-sidebar-drawer', root: root, hydrated: false, reinserted: false}}));
		return true;
	})()`
	var orders, settings string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/settings/profile"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedp.Poll[chromedp.Void](activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](mount),
		chromedptest.EvalInto(ariaCurrent("d-orders"), &orders),
		chromedptest.EvalInto(ariaCurrent("d-sub"), &settings),
	); err != nil {
		t.Fatalf("mount drawer: %v", err)
	}
	if settings != "page" {
		t.Errorf("drawer entry for the current section has aria-current=%q, want page", settings)
	}
	if orders != "" {
		t.Errorf("drawer entry for another page has aria-current=%q, want none", orders)
	}
}

func TestActiveLinkDoesNotOpenDismissPopoverInNav(t *testing.T) {
	srv := activelinkSweepServer(t, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))

	// A FilterToolbar{Dropdown: true} inside ListDetail's <nav> list pane
	// places its Reset link (<a href="/">) inside a light-dismiss <details>.
	// The activelink sweep must open collapsed sidebar nav groups, never a
	// light-dismiss popover or menu.
	const mount = `(() => {
		const nav = document.createElement('nav');
		nav.setAttribute('aria-label', 'Ticket queue');
		nav.innerHTML =
			'<details id="filter-drop" data-hui-disclosure-dismiss="">' +
			'  <summary>Filters</summary>' +
			'  <div><a id="reset-link" href="/orders">Reset</a></div>' +
			'</details>' +
			'<details id="nav-group">' +
			'  <summary>Section</summary>' +
			'  <a id="group-link" href="/orders" data-cui-activelink>Orders</a>' +
			'</details>';
		document.body.appendChild(nav);
		document.dispatchEvent(new CustomEvent('fui:widget-open',
			{detail: {name: 'list-detail-test', root: nav, hydrated: false, reinserted: false}}));
		return true;
	})()`
	var dropOpen, groupOpen bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/orders"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedp.Poll[chromedp.Void](activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](mount),
		chromedptest.EvalInto(`document.getElementById('filter-drop').open`, &dropOpen),
		chromedptest.EvalInto(`document.getElementById('nav-group').open`, &groupOpen),
	); err != nil {
		t.Fatalf("popover nav check: %v", err)
	}
	if dropOpen {
		t.Errorf("light-dismiss filter dropdown inside <nav> was auto-opened by activelink")
	}
	if !groupOpen {
		t.Errorf("plain sidebar <details> group inside <nav> was not opened for active link")
	}
}
