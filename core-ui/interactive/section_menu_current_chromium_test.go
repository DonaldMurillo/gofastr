//go:build chromium

package interactive

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	uiruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// After activelink has swept the page a menu shows one current link:
// the server's pick. A group heading linking /orders/?status=open names
// the same URL as the item /orders?status=open; the server marks the
// item, and the sweep once stamped the heading as well. A menu resolved
// from the request carries the query; one resolved from the path alone
// marks "All" on /orders?page=2, and the sweep clears that mark, since a
// tab strip's "All" is current only at its exact URL.
func TestSectionMenuHydratesOneCurrentLink(t *testing.T) {
	tabs := []SectionGroup{{Label: "Orders", Items: []SectionItem{{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}}}}
	serve := func(menu func(r *http.Request) SectionMenuConfig) string { return serveSectionMenu(t, menu) }
	heading := serve(func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{
			{Label: "Open orders", Href: "/orders/?status=open", Items: []SectionItem{{Label: "Open", Href: "/orders?status=open"}}},
		}}
	})
	fromRequest := serve(func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{Ctx: render.WithRequestQuery(render.WithRequestPath(r.Context(), r.URL.Path), r.URL.RawQuery), Groups: tabs}
	})
	pathOnly := serve(func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.Path, Groups: tabs}
	})
	// An item set Active by hand after an earlier link to the same page:
	// the server marks only it, and hydration picked the earlier link and
	// left both lit.
	handSet := serve(func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "Index", Href: "/orders/"}, {Label: "Orders", Href: "/orders", Active: true},
		}}}}
	})
	// A tab strip and, in the same nav, a link to another screen the host
	// marked: the load-time sweep cleared it on /orders?page=2 as if it
	// were the strip's "All" tab.
	otherScreen := serve(func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
			{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}, {Label: "Reports", Href: "/reports", Active: true},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"heading and item", heading + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"request query, filter tab", fromRequest + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"request query, paged view", fromRequest + "/orders?page=2", nil, nil},
		{"path-only menu, paged view", pathOnly + "/orders?page=2", []string{"All"}, nil},
		{"hand-set item after an earlier match", handSet + "/orders", []string{"Orders"}, []string{"Orders"}},
		{"another screen's mark beside a tab strip", otherScreen + "/orders?page=2", []string{"Reports"}, []string{"Reports"}},
	})
}

// The server and the browser key a link the same way: the URL as the
// browser sent it (an escaped ? or / is no query or separator), Unicode
// raw or escaped as one path, and no fragment. The server read the
// decoded path, so on /orders%3Fstatus=open it marked the Open tab and
// hydration marked the escaped link beside it; a link carrying
// #details was never current.
func TestSectionMenuServerAndBrowserKeyAlike(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		// What app.WithRequest attaches.
		ctx := render.WithRequestPath(r.Context(), r.URL.Path)
		ctx = render.WithRequestEscapedPath(ctx, r.URL.EscapedPath())
		ctx = render.WithRequestQuery(ctx, r.URL.RawQuery)
		return SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "All", Href: "/orders"},
			{Label: "Open", Href: "/orders?status=open#details"},
			{Label: "Escaped", Href: "/orders%3Fstatus=open"},
			{Label: "Slash", Href: "/docs/a/b"},
			{Label: "Encoded slash", Href: "/docs/a%2Fb"},
			{Label: "Café", Href: "/café"},
			{Label: "Thé", Href: "/th%C3%A9"},
			{Label: "Pipe", Href: "/a|b%2Fc"},
			{Label: "Caret", Href: "/a^b"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"escaped ?", menu + "/orders%3Fstatus=open", []string{"Escaped"}, []string{"Escaped"}},
		{"escaped /", menu + "/docs/a%2Fb", []string{"Encoded slash"}, []string{"Encoded slash"}},
		{"plain /", menu + "/docs/a/b", []string{"Slash"}, []string{"Slash"}},
		{"raw Unicode href", menu + "/caf%C3%A9", []string{"Café"}, []string{"Café"}},
		{"escaped Unicode href", menu + "/thé", []string{"Thé"}, []string{"Thé"}},
		{"fragment on the href and the URL", menu + "/orders?status=open#details", []string{"Open"}, []string{"Open"}},
		// Chromium requests /a%7Cb%2Fc and /a%5Eb for these.
		{"raw |", menu + "/a|b%2Fc", []string{"Pipe"}, []string{"Pipe"}},
		{"raw ^", menu + "/a^b", []string{"Caret"}, []string{"Caret"}},
	})
	// A ? inside a fragment is no query, on either side.
	frag := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		ctx := render.WithRequestPath(r.Context(), r.URL.Path)
		ctx = render.WithRequestEscapedPath(ctx, r.URL.EscapedPath())
		ctx = render.WithRequestQuery(ctx, r.URL.RawQuery)
		return SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "Details", Href: "/orders#details?spec"},
			{Label: "Ask", Href: "/ask"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"? in the href's fragment", frag + "/orders?page=2", []string{"Details"}, []string{"Details"}},
	})
}

// Both sides resolve a link against the page it sits on, as the browser
// follows it: a query-only href keeps the page's path, a dot segment
// collapses, and the query is spelled as URL.search spells it. On each
// page the server marked nothing (or the wrong tab) and the sweep agreed
// with neither the server nor the browser.
func TestSectionMenuHydrationResolvesHrefs(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "All", Href: "/orders"},
			{Label: "Open", Href: "?status=open"},
			{Label: "Café", Href: "/search?q=café"},
			{Label: "Tea", Href: "/search?q=tea"},
			{Label: "Here", Href: "/docs/../here"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"query-only href", menu + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"raw Unicode query", menu + "/search?q=caf%C3%A9", []string{"Café"}, []string{"Café"}},
		{"dot segments", menu + "/here", []string{"Here"}, []string{"Here"}},
	})
}

// A link that spells out the page's own origin is that page's link on
// both sides, as the browser's URL.origin compares them: on
// /orders?status=open the absolute "Open" tab is current, whatever case
// its scheme and host take. The server read every scheme-bearing href as
// another site's and marked "All", and hydration moved the mark to
// "Open". A protocol-relative "Open" renders with no href (urlsafe
// refuses it), so both sides mark "All".
func TestSectionMenuSameOriginAbsoluteHref(t *testing.T) {
	tabs := func(open string) string {
		return serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
			// What app.WithRequest attaches.
			ctx := render.WithRequestPath(r.Context(), r.URL.Path)
			ctx = render.WithRequestEscapedPath(ctx, r.URL.EscapedPath())
			ctx = render.WithRequestQuery(ctx, r.URL.RawQuery)
			ctx = render.WithRequestOrigin(ctx, "http://"+r.Host)
			return SectionMenuConfig{Ctx: ctx, Groups: []SectionGroup{{Label: "Orders", Items: []SectionItem{
				{Label: "All", Href: "/orders"},
				{Label: "Open", Href: strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(strings.ReplaceAll(open,
					"PADDED", strings.Replace(r.Host, ":", ":0", 1)),
					"SHORTV4", strings.Replace(r.Host, "127.0.0.1", "127.1", 1)),
					"PCV4", strings.Replace(r.Host, "127.0.0.1", "127%2E0%2E0%2E1", 1)),
					"HOST", r.Host)},
			}}}}
		})
	}
	absolute := tabs("http://HOST/orders?status=open")
	shouting := tabs("HTTP://HOST/orders?status=open")
	relative := tabs("//HOST/orders?status=open")
	// PADDED is the host with its port zero-padded (127.0.0.1:0PORT): the
	// same origin to the browser, another site's to a server comparing
	// the port as text.
	padded := tabs("http://PADDED/orders?status=open")
	doublePort := tabs("http://HOST:080/orders?status=open")
	shortIPv4 := tabs("http://SHORTV4/orders?status=open")
	pctIPv4 := tabs("http://PCV4/orders?status=open")
	sameSchemeRel := tabs("http:/orders?status=open")
	runSectionMenuCases(t, []sectionMenuCase{
		{"absolute same-origin tab, zero-padded port", padded + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"absolute same-origin tab", absolute + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"absolute same-origin tab, upper case", shouting + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"absolute same-origin tab, other page", absolute + "/orders", []string{"All"}, []string{"All"}},
		{"protocol-relative tab", relative + "/orders?status=open", []string{"All"}, []string{"All"}},
		{"malformed double-port tab", doublePort + "/orders?status=open", []string{"All"}, []string{"All"}},
		{"shorthand IPv4 tab", shortIPv4 + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"percent-encoded IPv4 tab", pctIPv4 + "/orders?status=open", []string{"Open"}, []string{"Open"}},
		{"same-scheme relative path tab", sameSchemeRel + "/orders?status=open", []string{"Open"}, []string{"Open"}},
	})
}

// serveSectionMenu serves one menu, built per request, with the runtime,
// activelink and the section menu's script. The page URL is the menu's
// current page, so it carries no fixture parameter.
func serveSectionMenu(t *testing.T, menu func(r *http.Request) SectionMenuConfig) string {
	t.Helper()
	activeLink, ok := uiruntime.Module("activelink")
	if !ok {
		t.Fatal("activelink module not embedded")
	}
	css := kitCSS(&sectionMenuStyle)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__menu-runtime.js" {
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, uiruntime.MustRuntimeJS())
			return
		}
		cfg := menu(r)
		cfg.AriaLabel = "Orders"
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><style>%s</style><div style="width:240px">%s</div>
<script>window.__ssr = [...document.querySelectorAll('.cui-section-menu__rail a[aria-current="page"]')].map((a) => a.textContent.trim())</script>
<script src="/__menu-runtime.js"></script><script>%s</script><script>%s</script>`, css, SectionMenu(cfg), activeLink, sectionMenuJS)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

type sectionMenuCase struct {
	name, url string
	ssr, want []string
}

// runSectionMenuCases loads each case's URL and compares the rail's
// current links as served and after activelink's load-time sweep.
func runSectionMenuCases(t *testing.T, cases []sectionMenuCase) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const marked = `[...document.querySelectorAll('.cui-section-menu__rail a[aria-current="page"]')].map((a) => a.textContent.trim())`
	for _, tc := range cases {
		var ssr, swept []string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(tc.url),
			chromedp.WaitVisible(chromedp.CSS(`.cui-section-menu__rail`)),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.activelink`, chromedp.WithPollingTimeout(10*time.Second)),
			chromedp.Sleep(100*time.Millisecond),
			chromedptest.EvalInto(`window.__ssr`, &ssr),
			chromedptest.EvalInto(marked, &swept),
		); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(ssr) != fmt.Sprint(tc.ssr) {
			t.Errorf("%s: server marked %v, want %v", tc.name, ssr, tc.ssr)
		}
		if fmt.Sprint(swept) != fmt.Sprint(tc.want) {
			t.Errorf("%s: current links after hydration = %v, want %v", tc.name, swept, tc.want)
		}
	}
}

// subgroupState reads the Inputs subgroup's open state, its current
// link and the session's stored choice for it (null when none).
const subgroupState = `(() => {
	const d = document.querySelector('.cui-section-menu__rail details.cui-section-menu__subgroup');
	const k = d.getAttribute('data-hui-disclosure-persist');
	return {
		open: d.open,
		current: d.querySelector('a[aria-current="page"]')?.textContent.trim() || '',
		stored: k ? sessionStorage.getItem('gofastr.disclosure.' + encodeURIComponent(k)) : null,
	};
})()`

type subgroupRead struct {
	Open    bool    `json:"open"`
	Current string  `json:"current"`
	Stored  *string `json:"stored"`
}

func storedText(p *string) string {
	if p == nil {
		return "none"
	}
	return fmt.Sprintf("%q", *p)
}

// menuReady waits for the menu's three modules.
var menuReady = chromedp.Poll[chromedp.Void](`!!(window.__gofastr?.loadedModules?.['headless-disclosure'] && window.__gofastr.loadedModules.sectionmenu && window.__gofastr.loadedModules.activelink)`, chromedp.WithPollingTimeout(10*time.Second))

// A navigation that lands on a page inside a collapsed persistent
// subgroup opens it for the current page without touching the session's
// stored choice: the reader closed it ("0"), or never chose. The
// runtime's rescan restores the stored closed state before activelink
// opens the group for its new current link; both flips are passing
// states, never the reader's. Before the fix the open was stored as "1",
// through the filter (and the Escape that clears it) and through an
// in-page link alike.
func TestSectionMenuNavigationKeepsStoredChoice(t *testing.T) {
	for _, tc := range []struct {
		name, stored string // stored is a JS literal: "'0'" or "null"
		filter       bool
	}{
		{"filter then Escape, stored closed", "'0'", true},
		{"in-page link, stored closed", "'0'", false},
		{"in-page link, no stored choice", "null", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runStoredChoiceCase(t, tc.stored, tc.filter)
		})
	}
}

func runStoredChoiceCase(t *testing.T, stored string, filter bool) {
	t.Helper()
	const input = `.cui-section-menu__rail .cui-section-menu__filter-input`
	url := filterMenuSite(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	var start, nav, end subgroupRead
	var soft bool
	steps := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(url + "/docs/auth"),
		chromedp.WaitVisible(chromedp.CSS(input)),
		menuReady,
		setSubgroupStored(stored),
		chromedp.Reload(),
		chromedp.WaitVisible(chromedp.CSS(input)),
		menuReady,
		chromedp.Sleep(150 * time.Millisecond),
		chromedptest.EvalInto(subgroupState, &start),
		chromedp.Evaluate[chromedp.Void](`window.__softNav = 1`),
	}
	steps = append(steps, navToButtonSteps(input, filter)...)
	steps = append(steps,
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/components/button'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__softNav === 1`, &soft),
		chromedptest.EvalInto(subgroupState, &nav),
	)
	if filter {
		steps = append(steps,
			chromedp.Evaluate[chromedp.Void](`document.querySelector('`+input+`').dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))`),
			chromedp.Sleep(200*time.Millisecond),
		)
	}
	steps = append(steps, chromedptest.EvalInto(subgroupState, &end))
	if err := chromedp.Do(ctx, steps...); err != nil {
		t.Fatal(err)
	}
	assertStoredChoiceUnchanged(t, stored, soft, start, nav, end)
}

func setSubgroupStored(v string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`(() => {
		const d = document.querySelector('.cui-section-menu__rail details.cui-section-menu__subgroup');
		const k = 'gofastr.disclosure.' + encodeURIComponent(d.getAttribute('data-hui-disclosure-persist'));
		` + v + ` === null ? sessionStorage.removeItem(k) : sessionStorage.setItem(k, ` + v + `);
	})()`)
}

func navToButtonSteps(input string, filter bool) []chromedp.Action[chromedp.Void] {
	if !filter {
		return []chromedp.Action[chromedp.Void]{chromedp.Click(chromedp.ID(`go`))}
	}
	return []chromedp.Action[chromedp.Void]{
		chromedp.Evaluate[chromedp.Void](`(() => { const i = document.querySelector('` + input + `'); i.value = 'Button'; i.dispatchEvent(new Event('input', { bubbles: true })); })()`),
		chromedp.Sleep(150 * time.Millisecond),
		chromedp.Click(chromedp.CSS(`.cui-section-menu__rail a[href="/components/button"]`)),
	}
}

func assertStoredChoiceUnchanged(t *testing.T, stored string, soft bool, start, nav, end subgroupRead) {
	t.Helper()
	want := map[string]*string{"'0'": ptr("0"), "null": nil}[stored]
	if start.Open || storedText(start.Stored) != storedText(want) {
		t.Fatalf("fixture: on /docs/auth the subgroup is open=%v with stored %s, want closed with %s", start.Open, storedText(start.Stored), storedText(want))
	}
	if !soft {
		t.Fatal("the navigation was a document load, not a client navigation")
	}
	if !end.Open || end.Current != "Button" {
		t.Errorf("after the navigation the subgroup is open=%v with current %q, want open over Button", end.Open, end.Current)
	}
	if storedText(nav.Stored) != storedText(want) || storedText(end.Stored) != storedText(want) {
		t.Errorf("the stored choice changed: after the navigation %s, at the end %s; want %s", storedText(nav.Stored), storedText(end.Stored), storedText(want))
	}
}

func ptr(s string) *string { return &s }

// A NoPersist rail's subgroups close on a client navigation, except the
// one holding the new current page, which activelink opened: it stays
// open whichever module's gofastr:navigate listener registered first.
// Before the fix, with activelink first, headless-disclosure closed the
// group activelink had just opened and hid the current page.
func TestSectionMenuNoPersistKeepsCurrentGroupOpen(t *testing.T) {
	for _, disclosureFirst := range []bool{false, true} {
		name := "activelink first"
		if disclosureFirst {
			name = "disclosure first"
		}
		t.Run(name, func(t *testing.T) {
			url := menuSite(t, menuSiteOpts{
				menu: func(path string) SectionMenuConfig {
					return SectionMenuConfig{AriaLabel: "Docs", NoPersist: true, CurrentPath: path, Groups: []SectionGroup{
						{Label: "Guides", Items: []SectionItem{{Label: "Auth", Href: "/docs/auth"}}},
						{Label: "Components", Items: []SectionItem{
							{Subgroup: "Inputs", Label: "Button", Href: "/components/button"},
							{Subgroup: "Inputs", Label: "Checkbox", Href: "/components/checkbox"},
						}},
					}}
				},
				paths:           []string{"/docs/auth", "/components/button", "/components/checkbox"},
				disclosureFirst: disclosureFirst,
			})
			ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
			var start, end subgroupRead
			if err := chromedp.Do(ctx,
				chromedp.Navigate(url+"/docs/auth"),
				chromedp.WaitVisible(chromedp.ID(`go`)),
				menuReady,
				chromedptest.EvalInto(subgroupState, &start),
				chromedp.Click(chromedp.ID(`go`)),
				chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/components/button'`, chromedp.WithPollingTimeout(10*time.Second)),
				chromedp.Sleep(200*time.Millisecond),
				chromedptest.EvalInto(subgroupState, &end),
			); err != nil {
				t.Fatal(err)
			}
			if start.Open {
				t.Fatal("fixture: the Inputs subgroup starts open on /docs/auth")
			}
			if !end.Open || end.Current != "Button" {
				t.Errorf("after the navigation the subgroup is open=%v with current %q, want open over Button", end.Open, end.Current)
			}
		})
	}
}

// A rail in the layout stays on screen across client navigations. Back
// puts it at the offset the entry recorded, which here leaves the
// entry's current link out of view, and the rail keeps that offset: the
// sectionmenu module's navigate listener sees the move restored an entry
// and does not reveal the current link. Before the fix it scrolled the
// rail to the link, and the runtime's settle pass put the offset back a
// frame later.
func TestSectionMenuPersistentRailKeepsOffsetOnBack(t *testing.T) {
	url := menuSite(t, menuSiteOpts{
		menu: func(path string) SectionMenuConfig {
			cfg := longMenu()
			cfg.FillColumn = true
			cfg.CurrentPath = path
			return cfg
		},
		paths:  []string{"/alpha/0", "/gamma/12"},
		column: "width:240px;height:260px;display:flex;flex-direction:column",
	})
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const body = `document.querySelector('.cui-section-menu__rail > .cui-section-menu__body')`
	var deep, seen, after float64
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/alpha/0"),
		chromedp.WaitVisible(chromedp.ID(`go`)),
		menuReady,
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](body+`.scrollTop = 300`),
		chromedp.Sleep(300*time.Millisecond),
		chromedp.Click(chromedp.ID(`go`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/gamma/12'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(body+`.scrollTop`, &deep),
		// Registered after the menu's own listener: reads the rail right
		// after it ran.
		chromedp.Evaluate[chromedp.Void](`addEventListener('gofastr:navigate', () => { window.__seen = `+body+`.scrollTop; })`),
		chromedp.Evaluate[chromedp.Void](`history.back()`),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/alpha/0'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(400*time.Millisecond),
		chromedptest.EvalInto(`window.__seen`, &seen),
		chromedptest.EvalInto(body+`.scrollTop`, &after),
	); err != nil {
		t.Fatal(err)
	}
	if deep < 400 {
		t.Fatalf("fixture: /gamma/12 should reveal its deep link, rail at %v", deep)
	}
	if seen < 290 || seen > 310 {
		t.Errorf("Back: the menu's navigate listener moved the restored rail to %v, want ≈300", seen)
	}
	if after < 290 || after > 310 {
		t.Errorf("Back: the rail settled at %v, want ≈300", after)
	}
}

// A link urlsafe refuses (/a\b) renders without an href, so neither
// side marks it: /a/b after it is the one current link. Before the fix
// the server marked the href-less link and hydration marked /a/b too.
func TestSectionMenuHrefLessLinkIsNotCurrent(t *testing.T) {
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		return SectionMenuConfig{CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "Backslash", Href: `/a\b`}, {Label: "Slash", Href: "/a/b"},
		}}}}
	})
	runSectionMenuCases(t, []sectionMenuCase{
		{"backslash ahead of its slash twin", menu + "/a/b", []string{"Slash"}, []string{"Slash"}},
	})
}

// Special-scheme triple-slash authorities, IDNA/fullwidth-dot IPv4 hosts, and
// same-scheme relative paths containing "://" match Chromium's active-link sweep.
func TestSectionMenuChromiumParitySpecialURLs(t *testing.T) {
	var host string
	menu := serveSectionMenu(t, func(r *http.Request) SectionMenuConfig {
		origin := "http://" + r.Host
		ctx := render.WithRequestOrigin(render.WithRequestPath(r.Context(), r.URL.Path), origin)
		return SectionMenuConfig{Ctx: ctx, CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{Label: "Pages", Items: []SectionItem{
			{Label: "Triple", Href: "http:///" + host + "/triple"},
			{Label: "FullwidthIP", Href: "http://127。1:" + strings.Split(host, ":")[1] + "/ip"},
			{Label: "ColonRef", Href: "http:/url://ref"},
		}}}}
	})
	host = strings.TrimPrefix(menu, "http://")
	runSectionMenuCases(t, []sectionMenuCase{
		{"triple-slash authority", menu + "/triple", []string{"Triple"}, []string{"Triple"}},
		{"fullwidth dot IPv4", menu + "/ip", []string{"FullwidthIP"}, []string{"FullwidthIP"}},
		{"same-scheme colon in path", menu + "/url://ref", []string{"ColonRef"}, []string{"ColonRef"}},
	})
}
