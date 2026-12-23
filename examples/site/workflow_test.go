package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestFlowsAreReadAsWritten(t *testing.T) {
	for _, text := range []string{startFlow, "~", "order1--40-0-1~", "order1-0-0_if2-8000--8000-2~1next2"} {
		f, err := readFlow(text)
		if err != nil || f.String() != text {
			t.Errorf("%q comes back as %q, %v", text, f, err)
		}
	}
	for _, text := range []string{
		"x", "order1", "order0-1-1", "order1-1-1_order1-2-2", "nothing1-1-1", "order1-1-1-2", "order1-8001-1", "order1-1-1 ",
		"order1-1-1~1next1", "order1-1-1_mail2-1-1~1yes2", "order1-1-1_mail2-1-1~2next1", "order1-1-1~1next2", "order1-1-1_mail2-1-1~1next2_1next2",
		"mail1-1-1_mail2-1-1~1next2_2next1", "order1-1-1_mail2-1-1~x",
		strings.TrimSuffix(strings.Repeat("order1-1-1_", 25), "_"),
	} {
		if f, err := readFlow(text); err == nil {
			t.Errorf("%q is read as %q", text, f)
		}
	}
}

// edit asks for one change to a flow and returns the flow that comes of it, or
// what the server said.
func edit(t *testing.T, what, flow, query string) string {
	t.Helper()
	r := router.New()
	mountWorkflowDemo(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/__site/workflow/"+what+"?flow="+flow+query, nil))
	if w.Code != http.StatusOK {
		return w.Body.String()
	}
	to, err := url.Parse(w.Header().Get("X-Gofastr-Push-State"))
	if err != nil || to.Path != "/examples/workflow" {
		t.Errorf("%s: the page goes to %v, %v", what, to, err)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s: Cache-Control is %q", what, got)
	}
	return strings.TrimPrefix(to.RawQuery, "flow=")
}

func TestWorkflowEdits(t *testing.T) {
	const flow = "order1-40-40_mail2-340-40_wait3-340-200~1next2"
	for name, tc := range map[string]struct{ what, query, want string }{
		"move":                   {"move", "&node=2&x=-20&y=60.4", "order1-40-40_mail2--20-60_wait3-340-200~1next2"},
		"move what is gone":      {"move", "&node=9&x=1&y=1", "That step is gone."},
		"move off the board":     {"move", "&node=2&x=9000&y=1", "must put a node on the board"},
		"connect":                {"connect", "&from=2&out=next&to=3&in=in", flow + "_2next3"},
		"connect twice":          {"connect", "&from=1&out=next&to=2&in=in", "Those two are connected already."},
		"connect round":          {"connect", "&from=2&out=next&to=2&in=in", "An order would go round forever."},
		"connect to the start":   {"connect", "&from=2&out=next&to=1&in=in", "Nothing goes there."},
		"connect what is gone":   {"connect", "&from=2&out=next&to=8&in=in", "That step is gone."},
		"connect half":           {"connect", "&from=2", "must name two nodes"},
		"add":                    {"add", "&kind=chat", "order1-40-40_mail2-340-40_wait3-340-200_chat4-40-360~1next2"},
		"add what nobody knows":  {"add", "&kind=x", "This is not a workflow."},
		"remove":                 {"remove", "&step=2", "order1-40-40_wait3-340-200~"},
		"cut":                    {"cut", "&wire=0", strings.TrimSuffix(flow, "1next2")},
		"cut what is gone":       {"cut", "&wire=1", "That wire is gone."},
		"choose":                 {"choose", "&step=2&choice=Accounts", "order1-40-40_mail2-340-40-2_wait3-340-200~1next2"},
		"choose what is not one": {"choose", "&step=2&choice=x", "That is not one of the choices."},
		"choose for none":        {"choose", "&step=7&choice=x", "That step is gone."},
		"tidy":                   {"tidy", "", "order1-40-40_mail2-340-40_wait3-40-200~1next2"},
		"run":                    {"run", "", flow + "&run=1"},
		"stop":                   {"run", "&run=1", flow},
		"start again":            {"start", "&run=1", startFlow},
	} {
		if got := edit(t, tc.what, flow, tc.query); got != tc.want && !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	if got := edit(t, "tidy", "x", ""); !strings.Contains(got, "This is not a workflow.") {
		t.Errorf("a bad address: %s", got)
	}
	full := startFlow
	for i := 0; i < maxSteps-5; i++ {
		full = edit(t, "add", full, "&kind=wait")
	}
	if f, err := readFlow(full); err != nil || len(f.Steps) != maxSteps {
		t.Fatalf("%d steps: %v", len(f.Steps), err)
	}
	if got := edit(t, "add", full, "&kind=wait"); !strings.Contains(got, "A workflow here has 24 steps at most.") {
		t.Errorf("one step more: %s", got)
	}
}

func TestOrdersGoThroughTheFlow(t *testing.T) {
	for text, want := range map[string][]int{
		startFlow: {20, 8, 8, 12},
		"order1-0-0_if2-0-0-2_mail3-0-0_mail4-0-0~2yes3_1next2_2no3_3next4":         {4, 20, 16, 20},
		"mail1-0-0_mail2-0-0~1next2":                                                {0},
		"order1-0-0_mail2-0-0_mail3-0-0_mail4-0-0~1next2_1next3_2next4_3next4":      {20, 20, 20, 20},
		"if1-0-0_order2-0-0_mail3-0-0~2next1_1no3_1yes3":                            {20, 6, 14},
		"order1-0-0_order2-0-0_wait3-0-0_sheet4-0-0~1next3_2next3_3next4":           {20, 20, 40},
		"wait1-0-0_wait2-0-0_order3-0-0_wait4-0-0~1next2_3next1_2next4_3next4":      {20, 20, 20, 20},
		"order1-0-0_if2-0-0_if3-0-0-1_mail4-0-0_mail5-0-0~1next2_2yes3_3yes4_3no5":  {20, 14, 8, 6},
		"order1-0-0_if2-0-0-1_if3-0-0_mail4-0-0_mail5-0-0~1next2_2yes3_3yes4_3no5":  {20, 8, 8, 0},
		"order1-0-0_if2-0-0-1_if3-0-0-2_mail4-0-0_mail5-0-0~1next2_2no3_3yes4_3no5": {20, 12, 0, 12},
		"order1-0-0_mail2-0-0~": nil,
	} {
		f, err := readFlow(text)
		if err != nil {
			t.Fatal(text, err)
		}
		if got := f.run(); !slices.Equal(got, want) {
			t.Errorf("%s: %v orders, want %v", text, got, want)
		}
	}
}

func TestE2E_Workflow(t *testing.T) {
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	base := siteE2EServer(t)
	ctx := siteBrowserCtx(t)
	sink := &consoleErrSink{}
	sink.listen(ctx)
	const grip = ` [data-fui-board-grip]`
	node := func(id string) string { return `[data-fui-board-node="` + id + `"]` }
	// An answer replaces the board, so nothing holds one of its elements.
	on := func(selector, do string) chromedp.Action[chromedp.Void] {
		return chromedp.Evaluate[chromedp.Void]("(() => { const el = document.querySelector('" + selector + "'); " + do + " })()")
	}
	focus := func(selector string) chromedp.Action[chromedp.Void] { return on(selector, "el.focus()") }
	click := func(selector string) chromedp.Action[chromedp.Void] { return on(selector, "el.click()") }
	flow := func(want string) chromedp.Action[chromedp.Void] {
		return waitFor(`new URLSearchParams(location.search).get('flow') === '` + want + `' && !document.querySelector('[aria-busy]')`)
	}
	moved := strings.Replace(startFlow, "1-40-200", "1-60-200", 1)
	both := strings.Replace(moved, "2-340-200", "2-340-220", 1)
	if err := chromedp.Do(ctx,
		chromedptest.Send(runtime.Enable, cdp.Empty{}),
		chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+"/examples/workflow"),
		pageReady(),
		waitFor(`!!document.querySelector('`+node("5")+`')?.style.left`),
		// The second move goes with the flow that the first one made.
		focus(node("1")+grip), chromedp.KeyEvent(kb.ArrowRight), focus(node("2")+grip), chromedp.KeyEvent(kb.ArrowDown), flow(both),
		focus(node("5")+" [data-fui-board-out]"), chromedp.KeyEvent(kb.Enter), focus(node("4")+" [data-fui-board-in]"), chromedp.KeyEvent(kb.Enter), flow(both+"_5next4"),
		click(`[data-cui-rpc^="/__site/workflow/cut"][data-cui-rpc$="wire=4"]`), flow(both),
		chromedp.NavigateBack(), flow(both+"_5next4"),
		waitFor(`document.querySelectorAll('[data-fui-board-middle]').length === 5`),
		click(`[data-cui-rpc^="/__site/workflow/run"]`),
		waitFor(`document.querySelector('[data-fui-board-middle="1"]').textContent.trim() === '8 orders' && location.search.endsWith('&run=1')`),
		on("#step-2", "el.value = '$50'; el.dispatchEvent(new Event('input', { bubbles: true }))"),
		waitFor(`document.querySelector('[data-fui-board-middle="1"]').textContent.trim() === '14 orders'`),
	); err != nil {
		t.Fatal(err)
	}
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console: %s", strings.Join(errs, "\n"))
	}
}

func TestABadWorkflowAddressShowsTheFirst(t *testing.T) {
	base := siteE2EServer(t)
	resp, err := http.Get(base + "/examples/workflow?flow=x")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body := new(strings.Builder)
	if err := resp.Write(body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(body.String(), "This address holds no workflow that works here") || strings.Count(body.String(), "data-fui-board-node") != 5 {
		t.Errorf("status %d, %d steps", resp.StatusCode, strings.Count(body.String(), "data-fui-board-node"))
	}
}
