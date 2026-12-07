package hosttest

import (
	"context"
	"fmt"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// rawEnter presses and releases Enter as raw key events.
func rawEnter() chromedp.Action[chromedp.Void] {
	key := input.DispatchKeyEventParams{Type: input.DispatchKeyEventTypeRawKeyDown, Key: "Enter", Code: "Enter", WindowsVirtualKeyCode: 13}
	up := key
	up.Type = input.DispatchKeyEventTypeKeyUp
	return chromedp.Steps(chromedptest.Send(input.DispatchKeyEvent, key), chromedptest.Send(input.DispatchKeyEvent, up))
}

func recordComboboxHistory(t *testing.T, ctx context.Context) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`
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
	`)); err != nil {
		t.Fatal(err)
	}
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
	chromedptest.MustDo(t, ctx, rawEnter())
}

// checkComboboxPick checks that the pick of label by method navigated
// once, through the programmatic navigator only for the keyboard, and
// filled the input and closed the list.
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
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.beforeNavigations = 0; document.addEventListener('gofastr:beforenavigate', event => { window.beforeNavigations++; event.preventDefault(); })`),
		chromedp.Click(`#links-listbox a span`),
		chromedptest.EvalInto(`historyPushes === 0 && programmaticPicks === 0 && beforeNavigations === 1 && location.pathname === '/' && pickedInput.value === 'Birch' && pickedList.hidden`, &preserved),
	); err != nil {
		t.Fatal(err)
	}
	if !preserved {
		t.Fatal("combobox retried a navigation claimed by beforenavigate")
	}
}

func TestNavigateComparesFullDestination(t *testing.T) {
	server := comboboxLinkSite(t, "ssr", "", "")
	ctx := comboboxLinkPage(t, server, "ssr", "")
	recordComboboxHistory(t, ctx)
	if err := chromedp.Do(ctx, chromedp.Click(`#plain-link`), chromedp.Poll[chromedp.Void](`window.navEvents === 1 && !!document.getElementById('leaves')`)); err != nil {
		t.Fatal(err)
	}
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
		if err := chromedp.Do(ctx,
			chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`__gofastr.navigate(%q, {force: %t})`, step.path, step.force)),
			chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.navEvents >= %d && !!document.getElementById('leaves')`, step.events)),
			chromedptest.EvalInto(`location.pathname + location.search + location.hash`, &destination),
			chromedptest.EvalInto(`window.historyPushes`, &pushes),
			chromedptest.EvalInto(`window.historyReplaces`, &replaces),
		); err != nil {
			t.Fatal(err)
		}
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
