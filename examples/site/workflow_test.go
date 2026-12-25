package main

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	cdplog "github.com/chromedp/cdproto/log"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestFlowsAreReadAsWritten(t *testing.T) {
	t.Parallel()
	for _, text := range []string{startFlow, "~none", "order1--40-0-1~none", "order1-0-0_if2-8000--8000-2~1next2"} {
		f, err := readFlow(text)
		if err != nil || f.String() != text {
			t.Errorf("%q comes back as %q, %v", text, f, err)
		}
	}
	for _, text := range []string{
		"x~none", "order1~none", "order0-1-1~none", "order1-1-1_order1-2-2~none", "nothing1-1-1~none", "order1-1-1-2~none", "order1-8001-1~none", "order1-1-8001~none", "order1-1-1 ~none",
		"order1-1-1~1next1", "order1-1-1_mail2-1-1~1yes2", "order1-1-1_mail2-1-1~2next1", "order1-1-1~1next2", "order1-1-1_mail2-1-1~1next2_1next2",
		"mail1-1-1_mail2-1-1~1next2_2next1", "order1-1-1_mail2-1-1~x",
		strings.TrimSuffix(strings.Repeat("order1-1-1_", 25), "_") + "~none",
		// String writes none of these.
		"", "order1-1-1", "order1-1-1~", "~", "order1-1-1_mail2-1-1~1next2_none", "order1-01-1~none", "order1--0-1~none", "order1-1-1-0~none",
	} {
		if f, err := readFlow(text); err == nil {
			t.Errorf("%q is read as %q", text, f)
		}
	}
}

func TestAWorkflowAddressIsReadOrRefused(t *testing.T) {
	t.Parallel()
	const flow = "flow=order1-1-1~none"
	for query, want := range map[string]string{
		"": "?flow=" + startFlow, "utm_source=mail": "?flow=" + startFlow, flow: "?" + flow, "run=1&" + flow: "?" + flow + "&run=1",
	} {
		if v, err := readWorkflow(query); err != nil || v.query() != want {
			t.Errorf("%q is read as %s, %v", query, v.query(), err)
		}
	}
	for _, query := range []string{"flow=", "flow=x", "flow=%zz", flow + ";", flow + "&" + flow, flow + "&run=", flow + "&run=2", flow + "&run=1&run=1"} {
		if v, err := readWorkflow(query); err == nil || v.Steps != nil {
			t.Errorf("%q is read as %s, %v", query, v.query(), err)
		}
	}
}

// An address that ends where its wires should start is refused, and its page
// offers the steps: whether there were wires is the reader's to say.
func TestAnAddressWithoutItsWires(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	for query, want := range map[string]string{
		"flow=order1-1-1~": "?flow=order1-1-1~none", "run=1&flow=order1-1-1_mail2-9-9~": "?flow=order1-1-1_mail2-9-9~none&run=1",
		"run=2": "", "flow=~": "", "flow=order1-1-1": "", "flow=order1-1-1_ma": "", "flow=x~": "", "flow=order1-1-1~&flow=order1-1-1~": "", "flow=order1-1-1~&run=2": "",
		"flow=order1-1-1_mail2-9-9~1next": "", "flow=order1-1-1~1next1~": "", "flow=" + strings.TrimSuffix(strings.Repeat("order1-1-1_", 2), "_") + "~": "",
	} {
		resp, err := http.Get(base + "/examples/workflow?" + query)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		_, link, _ := strings.Cut(html.UnescapeString(string(body)), `href="/examples/workflow?`)
		link, _, _ = strings.Cut(link, `"`)
		if link != "" {
			link = "?" + link
		}
		if resp.StatusCode != http.StatusNotFound || link != want || strings.Contains(string(body), "data-fui-board") {
			t.Errorf("%s: status %d and a link to %q, want %q", query, resp.StatusCode, link, want)
		}
	}
	if v, ok := withoutWires("flow=" + startFlow); ok {
		t.Errorf("a whole address is offered as %s", v.query())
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
		// board answers for what it cannot read, and the demo for the rest.
		if want := map[bool]int{true: http.StatusBadRequest, false: http.StatusUnprocessableEntity}[strings.Contains(w.Body.String(), " must ")]; w.Code != want {
			t.Errorf("%s: status %d, want %d: %s", what, w.Code, want, w.Body)
		}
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
	t.Parallel()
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
		"connect to no port":     {"connect", "&from=2&out=next&to=3&in=x", "Nothing goes there."},
		"connect half":           {"connect", "&from=2", "must name two nodes"},
		"add":                    {"add", "&kind=chat", "order1-40-40_mail2-340-40_wait3-340-200_chat4-640-40~1next2"},
		"add what nobody knows":  {"add", "&kind=x", "This is not a workflow."},
		"remove":                 {"remove", "&step=2", "order1-40-40_wait3-340-200~none"},
		"remove what is gone":    {"remove", "&step=9", "That step is gone."},
		"cut one before all":     {"cut", "&wire=-1", "That wire is gone."},
		"cut":                    {"cut", "&wire=0", strings.TrimSuffix(flow, "1next2") + "none"},
		"cut what is gone":       {"cut", "&wire=1", "That wire is gone."},
		"choose":                 {"choose", "&step=2&choice=Accounts", "order1-40-40_mail2-340-40-2_wait3-340-200~1next2"},
		"choose what is not one": {"choose", "&step=2&choice=x", "That is not one of the choices."},
		"choose for none":        {"choose", "&step=7&choice=x", "That step is gone."},
		"tidy":                   {"tidy", "", "order1-40-40_mail2-340-40_wait3-40-200~1next2"},
		"run":                    {"run", "", flow + "&run=1"},
		"stop":                   {"run", "&run=1", flow},
		"start again":            {"start", "&run=1", "order4-40-200_if5-340-200-1_chat6-640-40_mail7-640-200-1_mail8-640-360~4next5_5yes6_5yes7_5no8"},
		"move by another name":   {"move", "&node=02&x=1&y=1", "That step is gone."},
		"remove by another name": {"remove", "&step=%2B2", "That step is gone."},
		"cut by another name":    {"cut", "&wire=00", "That wire is gone."},
		"choose by another name": {"choose", "&step=02&choice=Accounts", "That step is gone."},
		"connect by another":     {"connect", "&from=2&out=next&to=03&in=in", "That step is gone."},
		"move two":               {"move", "&node=2&node=3&x=1&y=1", "That says two things at once."},
		"move a step and more":   {"move", "&node=2%00x&x=1&y=1", "That says two things at once."},
		"connect to more":        {"connect", "&from=2&out=next&to=3&in=in%7F", "That says two things at once."},
		"remove two":             {"remove", "&step=2&step=2", "That says two things at once."},
		"run in no known way":    {"tidy", "&run=2", "This is not a workflow."},
	} {
		got := edit(t, tc.what, flow, tc.query)
		if refused := strings.HasPrefix(got, "{"); got != tc.want && !(refused && strings.Contains(got, tc.want)) {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
	// An edit never falls back to the first workflow.
	for _, bad := range []string{"x", "", "%zz", flow + "&flow=" + flow} {
		if got := edit(t, "tidy", bad, ""); !strings.Contains(got, "This is not a workflow.") {
			t.Errorf("an edit of %q: %s", bad, got)
		}
	}
	r := router.New()
	mountWorkflowDemo(r)
	w := httptest.NewRecorder()
	if r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/__site/workflow/tidy", nil)); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("an edit of nothing: %d, %s", w.Code, w.Body)
	}
	w = httptest.NewRecorder()
	both := httptest.NewRequest(http.MethodGet, "/__site/workflow/move?flow="+flow+"&node=2&x=1&y=1", strings.NewReader(`{"node":"3"}`))
	both.Header.Set("Content-Type", "application/json")
	if r.ServeHTTP(w, both); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("an edit that names one step in the address and one in its body: %d, %s", w.Code, w.Header())
	}
	if got := edit(t, "remove", flow+"_2next3", "&step=2"); got != "order1-40-40_wait3-340-200~none" {
		t.Errorf("without a step that has wires both ways: %s", got)
	}
	if got := edit(t, "add", "order1-100-50~none", "&kind=chat"); got != "order1-100-50_chat2-340-40~none" {
		t.Errorf("a new step next to one that was moved: %s", got)
	}
	// Start again takes numbers that are free, and the first ones when they are.
	if got := edit(t, "start", edit(t, "start", startFlow, ""), ""); got != startFlow {
		t.Errorf("start again and again: %s", got)
	}
	full := startFlow
	for i := 0; i < maxSteps-5; i++ {
		full = edit(t, "add", full, "&kind=wait")
	}
	if got := edit(t, "start", full, ""); !strings.HasPrefix(got, "order25-40-200_if26-") {
		t.Errorf("start again from %d steps: %s", maxSteps, got)
	}
	if f, err := readFlow(full); err != nil || len(f.Steps) != maxSteps {
		t.Fatalf("%d steps: %v", len(f.Steps), err)
	}
	if got := edit(t, "add", full, "&kind=wait"); !strings.Contains(got, "A workflow here has 24 steps at most.") {
		t.Errorf("one step more: %s", got)
	}
}

func TestOrdersGoThroughTheFlow(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]int{
		startFlow: {20, 8, 8, 12},
		"order1-0-0_if2-0-0-2_mail3-0-0_mail4-0-0~2yes3_1next2_2no3_3next4":    {4, 20, 16, 20},
		"mail1-0-0_mail2-0-0~1next2":                                           {0},
		"order1-0-0_mail2-0-0_mail3-0-0_mail4-0-0~1next2_1next3_2next4_3next4": {20, 20, 20, 20},
		"if1-0-0_order2-0-0_mail3-0-0~2next1_1no3_1yes3":                       {20, 6, 14},
		"order1-0-0_order2-0-0_wait3-0-0_sheet4-0-0~1next3_2next3_3next4":      {20, 20, 20},
		// A large order and a small one meet again.
		"order1-0-0_if2-0-0_mail3-0-0_mail4-0-0_wait5-0-0_mail6-0-0~1next2_2yes3_2no4_3next5_4next5_5next6": {20, 14, 6, 14, 6, 20},
		"wait1-0-0_wait2-0-0_order3-0-0_wait4-0-0~1next2_3next1_2next4_3next4":                              {20, 20, 20, 20},
		"order1-0-0_if2-0-0_if3-0-0-1_mail4-0-0_mail5-0-0~1next2_2yes3_3yes4_3no5":                          {20, 14, 8, 6},
		"order1-0-0_if2-0-0-1_if3-0-0_mail4-0-0_mail5-0-0~1next2_2yes3_3yes4_3no5":                          {20, 8, 8, 0},
		"order1-0-0_if2-0-0-1_if3-0-0-2_mail4-0-0_mail5-0-0~1next2_2no3_3yes4_3no5":                         {20, 12, 0, 12},
		"order1-0-0_mail2-0-0~none": nil,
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

// knot is a flow in which each step goes to the next ones, as far as wires last.
func knot(wires int) string {
	steps, joins := []string{"order1-0-0"}, []string{}
	for i := 2; i <= maxSteps; i++ {
		steps = append(steps, fmt.Sprintf("mail%d-0-0", i))
	}
	for far := 1; far < maxSteps; far++ {
		for i := 1; i+far <= maxSteps && len(joins) < wires; i++ {
			joins = append(joins, fmt.Sprintf("%dnext%d", i, i+far))
		}
	}
	slices.Reverse(joins)
	return strings.Join(steps, "_") + "~" + strings.Join(joins, "_")
}

// Anyone can write an address. In this one there are over 46,000 ways from the
// first step to the last, and an order still passes each step once.
func TestAKnottedFlow(t *testing.T) {
	t.Parallel()
	f, err := readFlow(knot(maxWires))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readFlow(knot(maxWires + 1)); err == nil || err.Error() != "a workflow here has 48 wires at most" {
		t.Errorf("one wire more: %v", err)
	}
	for i, n := range f.run() {
		if n != len(sampleOrders) {
			t.Errorf("%d orders go down wire %d", n, i)
		}
	}
	// Here each step goes to the next by two wires, which makes 4 million ways.
	// Reading that takes less than a millisecond, or a second when it walks each,
	// as long as the wires at the end come first.
	steps, joins := []string{"order1-0-0"}, []string{"1next2"}
	for i := 2; i <= maxSteps; i++ {
		steps = append(steps, fmt.Sprintf("if%d-0-0", i))
		if i < maxSteps {
			joins = append(joins, fmt.Sprintf("%dyes%d_%[1]dno%[2]d", i, i+1))
		}
	}
	slices.Reverse(joins)
	double, took := strings.Join(steps, "_")+"~"+strings.Join(joins, "_"), time.Hour
	for range 3 {
		start := time.Now()
		if _, err := readFlow(double); err != nil {
			t.Fatal(err)
		}
		took = min(took, time.Since(start))
	}
	if took > 100*time.Millisecond {
		t.Errorf("a flow with two wires between its steps is read in %v", took)
	}
}

func TestStepsOfAKindAreNumbered(t *testing.T) {
	t.Parallel()
	f, err := readFlow("mail1-0-0_wait3-0-0_mail2-0-0_mail5-0-0~none")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range map[int]string{1: "Send an email", 3: "Wait", 2: "Send an email 2", 5: "Send an email 3"} {
		if got := f.name(id); got != want {
			t.Errorf("step %d is %q, want %q", id, got, want)
		}
	}
}

func TestE2E_Workflow(t *testing.T) {
	t.Parallel()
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
	toast := func(text string) chromedp.Action[chromedp.Void] {
		return waitFor(`[...document.querySelectorAll('[role=status]')].some((el) => el.textContent.includes('` + text + `'))`)
	}
	moved := strings.Replace(startFlow, "1-40-200", "1-60-200", 1)
	both := strings.Replace(moved, "2-340-200", "2-340-220", 1)
	if err := chromedp.Do(ctx,
		chromedptest.Send(runtime.Enable, cdp.Empty{}),
		chromedptest.Send(cdplog.Enable, cdp.Empty{}),
		chromedp.Navigate(base+"/examples/workflow"),
		pageReady(),
		waitFor(`!!document.querySelector('`+node("5")+`')?.style.left`),
		// Back to the address the reader came to, which holds no flow.
		focus(node("1")+grip), chromedp.KeyEvent(kb.ArrowRight), flow(moved), chromedp.NavigateBack(),
		waitFor(`location.search === '' && document.querySelector('`+node("1")+`')?.style.left === '40px'`),
		// The second move goes with the flow that the first one made.
		focus(node("1")+grip), chromedp.KeyEvent(kb.ArrowRight), focus(node("2")+grip), chromedp.KeyEvent(kb.ArrowDown), flow(both),
		focus(node("5")+" [data-fui-board-out]"), chromedp.KeyEvent(kb.Enter), focus(node("4")+" [data-fui-board-in]"), chromedp.KeyEvent(kb.Enter), flow(both+"_5next4"),
		click(`[data-cui-rpc^="/__site/workflow/cut"][data-cui-rpc$="wire=4"]`), flow(both),
		chromedp.NavigateBack(), flow(both+"_5next4"),
		waitFor(`document.querySelectorAll('[data-fui-board-middle]').length === 5`),
		click(`[data-cui-rpc^="/__site/workflow/run"]`),
		waitFor(`document.querySelector('[data-fui-board-middle="1"]').textContent.trim() === '8 orders' && location.search.endsWith('&run=1')`), toast("20 orders went through"),
		on("#step-2", "el.value = '$50'; el.dispatchEvent(new Event('input', { bubbles: true }))"),
		waitFor(`document.querySelector('[data-fui-board-middle="1"]').textContent.trim() === '14 orders'`),
		// What the reader pressed has the focus again, though the answer replaced it.
		focus("#workflow-tidy"), chromedp.KeyEvent(kb.Enter), waitFor(`!location.search.includes('_1-60-200') && !document.querySelector('[aria-busy]') && document.activeElement.id === 'workflow-tidy'`),
		focus("#workflow-run"), chromedp.KeyEvent(kb.Enter), waitFor(`!location.search.includes('run=1') && !document.querySelector('[aria-busy]') && document.activeElement.textContent.trim() === 'Run 20 orders'`),
		focus("[data-hui-menu=workflow-add] > summary"), chromedp.KeyEvent(kb.Enter), waitFor(`document.activeElement.role === 'menuitem'`), chromedp.KeyEvent(kb.Enter), toast("Added New order"),
		waitFor(`!document.querySelector('[aria-busy]') && document.activeElement.matches('[data-hui-menu=workflow-add] > summary')`),
		// A new step shows without a look around for it.
		click(`[data-cui-rpc^="/__site/workflow/add"][data-cui-rpc$="kind=mail"]`), toast("Added Send an email 3"),
		waitFor(`(() => {
			const view = document.querySelector('[data-fui-board] > div').getBoundingClientRect(), at = document.querySelector('`+node("6")+`').getBoundingClientRect();
			return at.top >= view.top && at.bottom <= view.bottom && at.left >= view.left && at.right <= view.right;
		})()`),
	); err != nil {
		t.Fatal(err)
	}
	if errs := sink.errors(); len(errs) > 0 {
		t.Errorf("console: %s", strings.Join(errs, "\n"))
	}
	// A move that waits while "Start again" is on its way is for a step that the
	// answer takes away, and moves none of the new ones.
	fresh := edit(t, "start", startFlow, "")
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/workflow?flow="+startFlow), pageReady(), waitFor(`!!document.querySelector('`+node("1")+`')?.style.left`),
		chromedp.Evaluate[chromedp.Void](`const real = window.__gofastr.fetch; window.__gofastr.fetch = async (url, how) => { if (String(url).includes('/start')) await new Promise((r) => { window.go = r; }); return real(url, how); }`),
		focus("#workflow-start"), chromedp.KeyEvent(kb.Enter), waitFor(`!!window.go`),
		focus(node("1")+grip), chromedp.KeyEvent(kb.ArrowRight), waitFor(`document.querySelector('`+node("1")+`').style.left === '60px'`),
		chromedp.Evaluate[chromedp.Void](`window.go()`), waitFor(`[...document.querySelectorAll('[data-hui-toast-id]')].some((el) => el.textContent.includes('That step is gone.'))`), flow(fresh),
		waitFor(`document.querySelector('`+node("6")+`').style.left === '40px' && document.querySelectorAll('[data-fui-board-node]').length === 5`),
	); err != nil {
		t.Error("a move that waits for Start again is not refused: ", err)
	}
	// The reader sees why a control was refused.
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/workflow?flow="+knot(1)), pageReady(),
		click(`[data-cui-rpc^="/__site/workflow/add"][data-cui-rpc$="kind=mail"]`), waitFor(`document.body.textContent.includes('A workflow here has 24 steps at most.')`),
	); err != nil {
		t.Error("a workflow with 24 steps takes one more, or does not say why not: ", err)
	}
}

// An address the editor cannot read gets no board: not the first workflow, and
// nothing to change.
func TestABadWorkflowAddressIsRefused(t *testing.T) {
	t.Parallel()
	base := siteE2EServer(t)
	for _, query := range []string{"flow=x", "flow=", "flow=%zz", "flow=" + startFlow + "&run=2", "flow=" + knot(maxWires+1)} {
		resp, err := http.Get(base + "/examples/workflow?" + query)
		if err != nil {
			t.Fatal(err)
		}
		body := new(strings.Builder)
		err = resp.Write(body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		page := body.String()
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(page, "This address holds no workflow that works here") {
			t.Errorf("%s: status %d", query, resp.StatusCode)
		}
		for _, part := range []string{"data-fui-board", "/__site/workflow/"} {
			if strings.Contains(page, part) {
				t.Errorf("%s: the page has %s", query, part)
			}
		}
	}
	if testing.Short() {
		return
	}
	ctx := siteBrowserCtx(t)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/workflow?flow=x"), pageReady(),
		waitFor(`document.title.startsWith('No workflow at this address')`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('main .fui-empty-state a').click()`),
		waitFor(`location.search === '' && document.title.startsWith('Workflow editor') && document.querySelectorAll('[data-fui-board-node]').length === 5`),
	); err != nil {
		t.Error("the first workflow does not open from there: ", err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/examples/workflow?flow=order1-40-40_mail2-340-40~"), pageReady(),
		waitFor(`document.querySelector('main .fui-empty-state a').textContent.trim() === 'Open 2 steps without wires'`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('main .fui-empty-state a').click()`),
		waitFor(`location.search === '?flow=order1-40-40_mail2-340-40~none' && document.querySelectorAll('[data-fui-board-node]').length === 2`),
	); err != nil {
		t.Error("the steps without wires do not open: ", err)
	}
}
