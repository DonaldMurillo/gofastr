//go:build chromium

package interactive

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	uiruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// filterMenuSite serves /docs/auth and /components/button inside one
// layout whose rail SectionMenu (with a filter and a persistent
// "Inputs" subgroup) stays on screen across client navigations, with
// the runtime, activelink, headless-disclosure and sectionmenu inlined.
func filterMenuSite(t *testing.T) string {
	return menuSite(t, menuSiteOpts{})
}

// menuSiteOpts shapes a menuSite. The zero value is filterMenuSite's.
type menuSiteOpts struct {
	// menu builds the rail's config for a page; nil is the filter
	// fixture's docs menu.
	menu func(path string) SectionMenuConfig
	// paths lists the routes, the first page's link target (#go) second.
	paths []string
	// column styles the rail's column.
	column string
	// disclosureFirst inlines headless-disclosure before activelink, so
	// its gofastr:navigate listener runs first.
	disclosureFirst bool
}

// menuSite serves opts.paths inside one layout whose rail SectionMenu
// stays on screen across client navigations; each page's main holds a
// link (#go) to the second path. headless-disclosure is read from its
// source file: core-ui cannot import framework/headless.
func menuSite(t *testing.T, opts menuSiteOpts) string {
	t.Helper()
	activeLink, ok := uiruntime.Module("activelink")
	if !ok {
		t.Fatal("activelink module not embedded")
	}
	disclosure, err := os.ReadFile(filepath.Join("..", "..", "framework", "headless", "disclosure.js"))
	if err != nil {
		t.Fatal(err)
	}
	css := kitCSS(&sectionMenuStyle)
	if opts.menu == nil {
		opts.menu = func(path string) SectionMenuConfig {
			return SectionMenuConfig{
				AriaLabel: "Docs", Filter: true, CurrentPath: path,
				Groups: []SectionGroup{
					{Label: "Guides", Items: []SectionItem{{Label: "Auth", Href: "/docs/auth"}}},
					{Label: "Components", Items: []SectionItem{
						{Subgroup: "Inputs", Label: "Button", Href: "/components/button"},
						{Subgroup: "Inputs", Label: "Checkbox", Href: "/components/checkbox"},
					}},
				},
			}
		}
		opts.paths = []string{"/docs/auth", "/components/button", "/components/checkbox"}
	}
	if opts.column == "" {
		opts.column = "width:240px"
	}
	var routes []string
	for _, p := range opts.paths {
		routes = append(routes, fmt.Sprintf(`{"path":%q,"layouts":["l:docs"]}`, p))
	}
	content := func(path string) string {
		return `<h1 id="page">` + path + `</h1><a id="go" href="` + opts.paths[1] + `">go</a>`
	}
	scripts := []string{string(activeLink), string(disclosure)}
	if opts.disclosureFirst {
		scripts[0], scripts[1] = scripts[1], scripts[0]
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__menu-runtime.js" {
			w.Header().Set("Content-Type", "application/javascript")
			fmt.Fprint(w, uiruntime.MustRuntimeJS())
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			w.Header().Set("X-Gofastr-Swap", "l:docs")
			fmt.Fprint(w, content(r.URL.Path))
			return
		}
		fmt.Fprintf(w, `<!doctype html><html><head><meta charset=utf-8><title>menu</title>
<script type="application/json" id="gofastr-routes">[%s]</script>
<style>body{margin:0;font-family:sans-serif}</style><style>%s</style></head><body>
<div data-cui-layout="docs" data-cui-layout-key="l:docs"><div style="%s">%s</div>
<main role="main" tabindex="-1" data-cui-layout-slot="l:docs">%s</main></div>
<script src="/__menu-runtime.js"></script><script>%s</script><script>%s</script><script>%s</script></body></html>`,
			strings.Join(routes, ","), css, opts.column, SectionMenu(opts.menu(r.URL.Path)), content(r.URL.Path), scripts[0], scripts[1], sectionMenuJS)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// The reader filters the rail for "Button" on /docs/auth, which opens
// the closed "Inputs" subgroup, follows the match to /components/button
// and clears the filter. The subgroup now holds the current page and
// stays open, and the filter's passing opens never reach the session's
// stored choice for it. Before the fix clearing the filter shut the
// subgroup over the current page and stored "0" (after a "1" for the
// filter's own open).
func TestSectionMenuFilterClearKeepsCurrentGroup(t *testing.T) {
	url := filterMenuSite(t)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const sub = `.cui-section-menu__rail details.cui-section-menu__subgroup`
	const input = `.cui-section-menu__rail .cui-section-menu__filter-input`
	const stored = `(() => { const d = document.querySelector('` + sub + `');` +
		`return sessionStorage.getItem('gofastr.disclosure.' + encodeURIComponent(d.getAttribute('data-hui-disclosure-persist'))); })()`
	setFilter := func(q string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void](`(() => { const i = document.querySelector('` + input + `'); i.value = ` +
			fmt.Sprintf("%q", q) + `; i.dispatchEvent(new Event('input', { bubbles: true })); })()`)
	}
	var atStart, afterFilter, afterNav, afterClear *string
	var openFiltered, open, soft bool
	var current string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/docs/auth"),
		chromedp.WaitVisible(chromedp.CSS(input)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-disclosure'] && window.__gofastr.loadedModules.sectionmenu)`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(stored, &atStart),
		setFilter("Button"),
		chromedp.Sleep(150*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('`+sub+`').open`, &openFiltered),
		chromedptest.EvalInto(stored, &afterFilter),
		chromedp.Evaluate[chromedp.Void](`window.__softNav = 1`),
		chromedp.Click(chromedp.CSS(`.cui-section-menu__rail a[href="/components/button"]`)),
		chromedp.Poll[chromedp.Void](`document.getElementById('page')?.textContent === '/components/button'`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__softNav === 1`, &soft),
		chromedptest.EvalInto(stored, &afterNav),
		setFilter(""),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('`+sub+`').open`, &open),
		chromedptest.EvalInto(`document.querySelector('`+sub+` a[aria-current="page"]')?.textContent || ''`, &current),
		chromedptest.EvalInto(stored, &afterClear),
	); err != nil {
		t.Fatal(err)
	}
	show := func(p *string) string {
		if p == nil {
			return "none"
		}
		return fmt.Sprintf("%q", *p)
	}
	if atStart != nil {
		t.Fatalf("the fixture starts with a stored choice %s for the subgroup; want none", show(atStart))
	}
	if !openFiltered {
		t.Fatal("filtering for Button did not open the Inputs subgroup: the fixture no longer exercises the filter's open")
	}
	if !soft {
		t.Fatal("following the match was a full document load, not a client navigation")
	}
	if strings.TrimSpace(current) != "Button" {
		t.Fatalf("after the navigation the subgroup's current link is %q, want Button", current)
	}
	if !open {
		t.Error("clearing the filter shut the subgroup that holds the current page")
	}
	if afterFilter != nil || afterNav != nil || afterClear != nil {
		t.Errorf("the filter's passing opens reached the stored choice: after filter %s, after navigation %s, after clear %s; want none stored",
			show(afterFilter), show(afterNav), show(afterClear))
	}
}

// A menu that links one screen with and without a query keeps exactly
// one current link once activelink has swept the page: the server's
// first paint and the module's sweep pick the same, exact, tab.
func TestSectionMenuQueryTabsHaveOneCurrentPage(t *testing.T) {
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
		menu := SectionMenu(SectionMenuConfig{AriaLabel: "Orders", CurrentPath: r.URL.RequestURI(), Groups: []SectionGroup{{
			Label: "Orders", Items: []SectionItem{{Label: "All", Href: "/orders"}, {Label: "Open", Href: "/orders?status=open"}},
		}}})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><meta charset=utf-8><style>%s</style><div style="width:240px">%s</div>
<script src="/__menu-runtime.js"></script><script>%s</script><script>%s</script>`, css, menu, activeLink, sectionMenuJS)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	const marked = `[...document.querySelectorAll('.cui-section-menu__rail a[aria-current="page"]')].map((a) => a.textContent.trim())`
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/orders?status=open", []string{"Open"}},
		{"/orders", []string{"All"}},
	} {
		var swept []string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(srv.URL+tc.path),
			chromedp.WaitVisible(chromedp.CSS(`.cui-section-menu__rail`)),
			chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.activelink)`, chromedp.WithPollingTimeout(10*time.Second)),
			chromedp.Sleep(100*time.Millisecond),
			chromedptest.EvalInto(marked, &swept),
		); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(swept) != fmt.Sprint(tc.want) {
			t.Errorf("%s: current links after hydration = %v, want %v", tc.path, swept, tc.want)
		}
	}
}
