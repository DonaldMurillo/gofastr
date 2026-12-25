package hosttest

import (
	"context"
	"fmt"
	_ "github.com/DonaldMurillo/gofastr/battery/sitesearch"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCancelledComboboxLinkStaysPut(t *testing.T) {
	for _, rows := range []string{"ssr", "island", "search"} {
		for _, signal := range []bool{false, true} {
			for _, absolute := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/signal=%t/absolute=%t", rows, signal, absolute), func(t *testing.T) {
					cancelledComboboxLinkStaysPut(t, rows, signal, absolute)
				})
			}
		}
	}
}

func cancelledComboboxLinkStaysPut(t *testing.T, rows string, signal, absolute bool) {
	server := comboboxLinkSite(t, rows, "", "")
	ctx := comboboxLinkPage(t, server, rows, "")
	recordComboboxHistory(t, ctx)
	destination := "/cedar?view=branch#needles"
	if absolute {
		destination = server.URL + destination
	}
	const option = `#links-listbox a[href="/birch?view=tree#leaves"]`
	var label string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(fmt.Sprintf(`
		const option = document.querySelector('%s');
		option.setAttribute('href', %q);
		option.setAttribute('data-cui-push-state', %q);
		if (%t) option.setAttribute('data-cui-signal-inc', 'cancel-count');
		option.addEventListener('click', event => {
			window.cancelledClickObserved = event.isTrusted && event.button === 0;
			event.preventDefault();
		});
		option.getAttribute('data-value');
	`, option, destination, destination, signal), &label))
	var state struct {
		Path         string
		Pushes       int
		Replaces     int
		Navigations  int
		Programmatic int
		Observed     bool
		Picked       bool
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#links-listbox a[href="`+destination+`"] span`),
		chromedptest.EvalInto(fmt.Sprintf(`({
			Path: location.pathname + location.search + location.hash,
			Pushes: historyPushes, Replaces: historyReplaces, Navigations: navEvents,
			Programmatic: programmaticPicks, Observed: cancelledClickObserved,
			Picked: pickedInput.value === %q && pickedList.hidden
		})`, label), &state),
	)
	if state.Path != "/" || state.Pushes != 0 || state.Replaces != 0 || state.Navigations != 0 || state.Programmatic != 0 || !state.Observed || !state.Picked {
		t.Errorf("cancelled click was not preserved: %+v", state)
	}
}

func TestCancelledEnterKeepsCombobox(t *testing.T) {
	for _, rows := range []string{"ssr", "island", "search"} {
		for _, listener := range []string{"document-before-boot", "input"} {
			t.Run(rows+"/"+listener, func(t *testing.T) {
				cancelledEnterKeepsCombobox(t, rows, listener)
			})
		}
	}
}

func cancelledEnterKeepsCombobox(t *testing.T, rows, listener string) {
	server := comboboxLinkSite(t, rows, "", "")
	const cancel = `event => {
		if (event.key === 'Enter' && event.target.id === 'links' && window.cancelComboboxEnter !== false) {
			window.cancelledEnterTrusted = event.isTrusted; event.preventDefault();
		}
	}`
	var beforeBoot []string
	if listener == "document-before-boot" {
		beforeBoot = []string{`document.addEventListener('keydown', ` + cancel + `);`}
	}
	ctx := comboboxLinkPage(t, server, rows, "", beforeBoot...)
	recordComboboxHistory(t, ctx)
	enter := chromedptest.PressEnter()
	if listener == "input" {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`pickedInput.addEventListener('keydown', `+cancel+`);`))
	}
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Home),
		chromedp.Evaluate[chromedp.Void](`window.enterInputValue = pickedInput.value; window.enterActiveOption = pickedInput.getAttribute('aria-activedescendant')`),
		chromedp.Poll[chromedp.Void](`!!enterActiveOption && !!document.getElementById(enterActiveOption).getAttribute('href')`),
		enter,
	)
	var state struct {
		Path                                        string
		Pushes, Replaces, Navigations, Programmatic int
		Trusted, Unchanged                          bool
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({
		Path: location.pathname + location.search + location.hash,
		Pushes: historyPushes, Replaces: historyReplaces, Navigations: navEvents,
		Programmatic: programmaticPicks, Trusted: cancelledEnterTrusted,
		Unchanged: pickedInput.value === enterInputValue && !pickedList.hidden &&
			pickedInput.getAttribute('aria-activedescendant') === enterActiveOption
	})`, &state))
	if state.Path != "/" || state.Pushes != 0 || state.Replaces != 0 || state.Navigations != 0 || state.Programmatic != 0 || !state.Trusted || !state.Unchanged {
		t.Fatalf("cancelled Enter changed the combobox or navigated: %+v", state)
	}
	chromedptest.MustDof(t, ctx, "uncancelled Enter did not navigate once", chromedp.Evaluate[chromedp.Void](`window.cancelComboboxEnter = false`), enter, chromedp.Poll[chromedp.Void](`programmaticPicks === 1 && historyPushes === 1 && navEvents === 1`))
}

func recordComboboxHistory(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.historyPushes = 0; window.historyReplaces = 0; window.historyPops = 0; window.navEvents = 0;
		window.programmaticPicks = 0;
		const originalNavigate = __gofastr.navigate;
		__gofastr.navigate = function(...args) { window.programmaticPicks++; return originalNavigate.apply(this, args); };
		const originalPush = history.pushState.bind(history);
		const originalReplace = history.replaceState.bind(history);
		history.pushState = function(...args) { window.historyPushes++; return originalPush(...args); };
		history.replaceState = function(...args) { window.historyReplaces++; return originalReplace(...args); };
		addEventListener('popstate', () => window.historyPops++);
		addEventListener('gofastr:navigate', () => window.navEvents++);
		window.pickedInput = document.getElementById('links');
		window.pickedList = document.getElementById('links-listbox');
	`))
}

func TestComboboxPickWritesHistoryOnce(t *testing.T) {
	for _, rows := range []string{"ssr", "island", "search"} {
		for _, method := range []string{"click", "keyboard"} {
			t.Run(rows+"/"+method, func(t *testing.T) {
				comboboxPickWritesHistoryOnce(t, rows, method)
			})
		}
	}
}

func comboboxPickWritesHistoryOnce(t *testing.T, rows, method string) {
	server := comboboxLinkSite(t, rows, "", "")
	ctx := comboboxLinkPage(t, server, rows, "")
	recordComboboxHistory(t, ctx)
	const option = `#links-listbox a[href="/birch?view=tree#leaves"]`
	var label string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('`+option+`').getAttribute('data-value')`, &label))
	if method == "click" {
		chromedptest.MustDo(t, ctx, chromedp.Click(option+` span`))
	} else {
		pickComboboxOptionByKeyboard(t, ctx, option)
	}
	checkComboboxPick(t, ctx, method, label)
	var destination string
	chromedptest.MustDo(t, ctx,
		chromedp.NavigateBack(),
		chromedp.Poll[chromedp.Void](`window.historyPops === 1`),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &destination),
	)
	if destination != "/" {
		t.Errorf("one Back landed on %q, want /", destination)
	}
}

// pickComboboxOptionByKeyboard opens the combobox, arrows down to option
// and presses Enter on it.
func pickComboboxOptionByKeyboard(t *testing.T, ctx context.Context, option string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Click(`#links`))
	var active bool
	for attempts := 0; attempts < 6; attempts++ {
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('links').getAttribute('aria-activedescendant') === document.querySelector('`+option+`').id`, &active))
		if active {
			break
		}
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(kb.ArrowDown))
	}
	if !active {
		t.Fatal("keyboard did not reach the destination option")
	}
	chromedptest.MustDo(t, ctx, chromedptest.PressEnter())
}

// checkComboboxPick checks that the pick of label by method navigated once, through the programmatic navigator only.
func checkComboboxPick(t *testing.T, ctx context.Context, method, label string) {
	t.Helper()
	var pushes int
	var programmatic int
	var picked bool
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`window.navEvents > 0 && location.pathname + location.search + location.hash === '/birch?view=tree#leaves' && !!document.getElementById('leaves')`),
		chromedptest.EvalInto(`window.historyPushes`, &pushes),
		chromedptest.EvalInto(`window.programmaticPicks`, &programmatic),
		chromedptest.EvalInto(fmt.Sprintf(`window.pickedInput.value === %q && window.pickedList.hidden && window.pickedInput.getAttribute('aria-expanded') === 'false'`, label), &picked),
	)
	if pushes != 1 {
		t.Errorf("one pick wrote %d history entries, want 1", pushes)
	}
	wantProgrammatic := 0
	if method == "keyboard" {
		wantProgrammatic = 1
	}
	if programmatic != wantProgrammatic {
		t.Errorf("pick invoked the programmatic navigator %d times, want %d", programmatic, wantProgrammatic)
	}
	if !picked {
		t.Error("pick did not fill the input and close the list")
	}
}

func TestClaimedComboboxLinkStaysClaimed(t *testing.T) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	recordComboboxHistory(t, ctx)
	var preserved bool
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.beforeNavigations = 0; document.addEventListener('gofastr:beforenavigate', event => { window.beforeNavigations++; event.preventDefault(); })`), chromedp.Click(`#links-listbox a span`), chromedptest.EvalInto(`historyPushes === 0 && programmaticPicks === 0 && beforeNavigations === 1 && location.pathname === '/' && pickedInput.value === 'Birch' && pickedList.hidden`, &preserved))
	if !preserved {
		t.Fatal("combobox retried a navigation claimed by beforenavigate")
	}
}

func TestNavigateComparesFullDestination(t *testing.T) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	recordComboboxHistory(t, ctx)
	chromedptest.MustDo(t, ctx, chromedp.Click(`#plain-link`), chromedp.Poll[chromedp.Void](`window.navEvents === 1 && !!document.getElementById('leaves')`))
	for _, step := range []struct {
		path     string
		force    bool
		pushes   int
		replaces int
		events   int
	}{
		{path: "/birch?view=tree#leaves", pushes: 1, events: 1},
		{path: server.URL + "/birch?view=tree#leaves", pushes: 1, events: 1},
		{path: "/birch?view=tree#other", pushes: 2, events: 2},
		{path: "/birch?view=tree", pushes: 3, events: 3},
		{path: "/birch?view=tree", pushes: 3, events: 3},
		{path: "/birch?view=branch#leaves", pushes: 4, events: 4},
		{path: "/birch?view=branch#leaves", force: true, pushes: 4, replaces: 1, events: 5},
		{path: server.URL + "/birch?view=branch#leaves", force: true, pushes: 4, replaces: 2, events: 6},
	} {
		var pushes int
		var replaces int
		var destination string
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`__gofastr.navigate(%q, {force: %t})`, step.path, step.force)), chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.navEvents >= %d && !!document.getElementById('leaves')`, step.events)), chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &destination), chromedptest.EvalInto(`window.historyPushes`, &pushes), chromedptest.EvalInto(`window.historyReplaces`, &replaces))
		if pushes != step.pushes {
			t.Errorf("navigate(%q) total pushes=%d, want %d", step.path, pushes, step.pushes)
		}
		if replaces != step.replaces {
			t.Errorf("navigate(%q, force=%t) total replaces=%d, want %d", step.path, step.force, replaces, step.replaces)
		}
		if destination != step.path && server.URL+destination != step.path {
			t.Errorf("navigate(%q) left destination %q", step.path, destination)
		}
	}
}

func comboboxLinkSite(t *testing.T, rows, surface string, negative render.HTML) *httptest.Server {
	t.Helper()
	options := []headless.ComboboxOption{
		{Label: "Birch", Href: "/birch?view=tree#leaves"},
		{Label: "Cedar", Href: "/cedar?view=tree#needles"},
	}
	props := headless.ComboboxProps{ID: "links", Name: "q", Label: "Search", Options: options}
	switch rows {
	case "island":
		props.Options = nil
		props.NoScriptAction = "/"
		props.Island = &headless.Island{Endpoint: "/options", Signal: "link-options"}
	case "search":
		props.Options = []headless.ComboboxOption{{Label: "Help", Href: "/cedar"}}
		props.Parts.Attrs = headless.PartAttrs{headless.PartComboboxListbox: {"data-search": ""}}
	}
	box := headless.Combobox(props, nil)
	content := render.Join(negative, box, negative)
	page := content
	switch surface {
	case "widget":
		page = render.Tag("section", map[string]string{"id": "link-surface", "data-cui-widget": "link-trap"}, content)
	case "intercept":
		page = render.Tag("a", map[string]string{"id": "open-surface", "href": "/inspect"}, render.Text("Inspect"))
	case "disclosure":
		page = headless.Disclosure(headless.DisclosureProps{
			ID: "link-surface", Summary: render.Text("Search"), Open: true, Trap: true, Content: content,
			Parts: headless.Parts{Attrs: headless.PartAttrs{headless.PartSummary: {"tabindex": "-1"}}},
		}, nil)
	case "panehost":
		page = headless.PaneHost(headless.PaneHostProps{
			ID: "link-surface", Primary: render.Text("Primary"), Secondary: content, SecondaryOpen: true,
		}, nil)
	}
	if surface == "" {
		page = render.Join(page, render.Tag("a", map[string]string{"id": "plain-link", "href": "/birch?view=tree#leaves"}, render.Text("Birch leaves")))
	}
	site := app.NewApp("Combobox links")
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(page)), nil)
	site.RegisterScreen(app.NewScreen("/birch", app.NewStaticComponent(`<h1 id="leaves">Birch leaves</h1>`)), nil)
	site.RegisterScreen(app.NewScreen("/cedar", app.NewStaticComponent(`<h1 id="needles">Cedar needles</h1>`)), nil)
	site.Register("/inspect", app.NewStaticComponent(content), nil, app.InterceptFrom("/", app.ScreenDrawer))
	host := uihost.New(site)
	routes := router.New()
	host.Mount(routes)
	mux := http.NewServeMux()
	mux.HandleFunc("/options", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, headless.ComboboxRows("links-listbox", options, nil))
	})
	mux.HandleFunc("/__gofastr/search/query", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"url":"/birch?view=tree","title":"Birch","sections":[{"heading":"Leaves","id":"leaves"}]}]}`)
	})
	mux.HandleFunc("/trap.css", func(w http.ResponseWriter, request *http.Request) {
		w.Header().Set("Content-Type", "text/css")
	})
	mux.Handle("/", routes)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func comboboxLinkPage(t *testing.T, server *httptest.Server, rows, surface string, beforeBoot ...string) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	for _, script := range beforeBoot {
		chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: script})
			return err
		}))
	}
	chromedptest.MustDo(t, ctx, chromedp.EmulateViewport(390, 844), chromedp.Navigate(server.URL))
	if surface == "intercept" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.intercept`), chromedp.Click(`#open-surface`), chromedp.WaitVisible(`#links`))
	}
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.['headless-combobox']`))
	if surface == "widget" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`__gofastr.loadModule('widgets').then(() => __gofastr.mountWidget({name:'link-trap', backdrop:true, stylePath:'/trap.css'}, null, document.getElementById('link-surface')))`),
			chromedp.Poll[chromedp.Void](`!!__gofastr.loadedModules.widgetfocus`),
		)
	}
	if surface == "panehost" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!__gofastr.loadedModules['headless-panehost']`))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`
		window.trapInitialFocus = document.activeElement.id || document.activeElement.tagName;
		document.addEventListener('keydown', event => {
			if (event.key === 'Tab') window.trapReverse = event.shiftKey;
		}, true);
	`))
	chromedptest.MustDo(t, ctx, chromedp.Click(`#links`))
	if rows == "search" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!__gofastr.loadedModules.sitesearch`))
	}
	if rows != "ssr" {
		chromedptest.MustDo(t, ctx, chromedp.SendKeys(`#links`, "bir"))
	}
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`document.querySelector('#links-listbox a[role="option"]') && !document.getElementById('links-listbox').hidden`))
	if rows == "search" {
		chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!document.querySelector('#links-listbox [data-search-result]')`))
	}
	return ctx
}

func TestComboboxLinksStayOutOfTrap(t *testing.T) {
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		for _, rows := range []string{"ssr", "island", "search"} {
			t.Run(surface+"/"+rows, func(t *testing.T) {
				server := comboboxLinkSite(t, rows, surface, "")
				ctx := comboboxLinkPage(t, server, rows, surface)
				for _, tabindex := range []string{"-1", "-7", " -12 "} {
					for _, reverse := range []bool{true, false} {
						tabPastComboboxLinks(t, ctx, tabindex, reverse)
					}
				}
			})
		}
	}
}

// tabPastComboboxLinks gives every option link tabindex, presses Tab from the input, Shift+Tab when reverse, and.
func tabPastComboboxLinks(t *testing.T, ctx context.Context, tabindex string, reverse bool) {
	t.Helper()
	var focused string
	var observedReverse bool
	chromedptest.MustDo(t, ctx,
		chromedp.Click(`#links`),
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`document.querySelectorAll('#links-listbox a').forEach(option => option.setAttribute('tabindex', %q))`, tabindex)),
		tab(reverse),
		chromedptest.EvalInto(`window.trapReverse`, &observedReverse),
		chromedptest.EvalInto(activeElementExpr, &focused),
	)
	if focused != "links" {
		t.Fatalf("Tab with tabindex=%q focused %q, want links", tabindex, focused)
	}
	if observedReverse != reverse {
		t.Fatalf("Tab modifier reverse=%t, want %t", observedReverse, reverse)
	}
}

func TestTrapSkipsNegativeControls(t *testing.T) {
	negative := render.HTML(`<button tabindex="-2">Skip button</button><input tabindex=" -3 " aria-label="Skip input"><select tabindex="-4" aria-label="Skip select"><option>Skip</option></select><textarea tabindex="-5" aria-label="Skip textarea"></textarea><a href="/cedar" tabindex="-6">Skip link</a><span tabindex="-7">Skip span</span>`)
	for _, surface := range []string{"widget", "intercept", "disclosure", "panehost"} {
		t.Run(surface, func(t *testing.T) {
			server := comboboxLinkSite(t, "ssr", surface, negative)
			ctx := comboboxLinkPage(t, server, "ssr", surface)
			if surface != "disclosure" {
				checkTrapInitialFocus(t, ctx)
			}
			for _, reverse := range []bool{true, false} {
				tabFromNegativeControl(t, ctx, reverse)
			}
		})
	}
}

// checkTrapInitialFocus checks that the trap first focused the input,
// its first tabbable control.
func checkTrapInitialFocus(t *testing.T, ctx context.Context) {
	t.Helper()
	var initial string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.trapInitialFocus`, &initial))
	if initial != "links" {
		t.Errorf("initial focus=%q, want first tabbable links", initial)
	}
}

// tabFromNegativeControl focuses the first negative-tabindex button, the last when not reverse, presses Tab,.
func tabFromNegativeControl(t *testing.T, ctx context.Context, reverse bool) {
	t.Helper()
	var focused string
	var observedReverse bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => { const targets = document.querySelectorAll('button[tabindex="-2"]'); targets[%t ? 0 : targets.length - 1].focus(); })()`, reverse)),
		tab(reverse),
		chromedptest.EvalInto(`window.trapReverse`, &observedReverse),
		chromedptest.EvalInto(activeElementExpr, &focused),
	)
	if focused != "links" {
		t.Fatalf("negative-tabindex control became a trap boundary: focus=%q", focused)
	}
	if observedReverse != reverse {
		t.Fatalf("Tab modifier reverse=%t, want %t", observedReverse, reverse)
	}
}

func TestSignalComboboxLinkNavigates(t *testing.T) {
	for _, absolute := range []bool{true, false} {
		t.Run(fmt.Sprintf("absolute=%t", absolute), func(t *testing.T) {
			signalComboboxLinkNavigates(t, absolute)
		})
	}
}

func signalComboboxLinkNavigates(t *testing.T, absolute bool) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	recordComboboxHistory(t, ctx)
	destination := "/birch?view=tree#leaves"
	if absolute {
		destination = server.URL + destination
	}
	var landed string
	var selected bool
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`
			const option = document.querySelector('#links-listbox a');
			option.setAttribute('href', %q); option.setAttribute('data-cui-push-state', %q);
			option.setAttribute('data-cui-signal-set', 'selected:yes');
		`, destination, destination)),
		chromedp.Click(`#links-listbox a span`),
		chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &landed),
		chromedptest.EvalInto(`__gofastr.getSignal('selected') === 'yes' && pickedInput.value === 'Birch' && pickedList.hidden && historyPushes === 1`, &selected),
	)
	if landed != "/birch?view=tree#leaves" || !selected {
		t.Fatalf("signal-bearing pick landed on %q, committed signal/value/list/history=%t", landed, selected)
	}
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`navEvents === 1 && !!document.getElementById('leaves')`))
	var programmatic int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`programmaticPicks`, &programmatic))
	want := 0
	if absolute {
		want = 1
	}
	if programmatic != want {
		t.Errorf("signal pick invoked programmatic navigation %d times, want %d", programmatic, want)
	}
}
