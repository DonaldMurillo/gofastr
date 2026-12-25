package live_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// listPage is the live list region plus record 42's priority and
// record 43's status shown again outside it.
func listPage(f *fakeLive) string {
	return f.region("list", "list") + `<aside id="aside">` + f.field("42", "priority") + f.field("43", "status") + `</aside>`
}

func open(t *testing.T, f *fakeLive) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	visit(t, ctx, f)
	return ctx
}

// visit loads the page in ctx and waits for the sync that follows the
// connection's first frame.
func visit(t *testing.T, ctx context.Context, f *fakeLive) {
	t.Helper()
	before := f.syncCount()
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first sync", func() bool { return f.syncCount() > before })
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-region']`)
}

func eval[T any](t *testing.T, ctx context.Context, expr string) T {
	t.Helper()
	var v T
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(expr, &v))
	return v
}

func until(t *testing.T, ctx context.Context, expr string) {
	t.Helper()
	if err := chromedptest.Poll(ctx, expr, 15*time.Second); err != nil {
		t.Fatal(err)
	}
}

// texts is every element bound to a record field, as text joined by commas.
func texts(id, col string) string {
	return fmt.Sprintf(`[...document.querySelectorAll('[data-cui-live-field="issues.%s"][data-cui-live-id="%s"]')].map(e => e.textContent).join()`, col, id)
}

// attr reads an attribute of the first element bound to a record field.
func attr(id, col, name string) string {
	return fmt.Sprintf(`document.querySelector('[data-cui-live-field="issues.%s"][data-cui-live-id="%s"]').getAttribute(%q)`, col, id, name)
}

func click(id string) string {
	return fmt.Sprintf(`document.getElementById(%q).click()`, id)
}

// watch records every text record 42's priority shows from now on.
const watch = `window.__shown = []; new MutationObserver(() => {
  for (const e of document.querySelectorAll('[data-cui-live-field="issues.priority"][data-cui-live-id="42"]')) window.__shown.push(e.textContent);
}).observe(document.body, {subtree: true, childList: true, characterData: true});`

func TestLiveTwoSessionsConverge(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	// The write's answer waits until the pending state has been read, so
	// a fast ack cannot clear it first.
	ack := make(chan struct{})
	f.ackHook = func(i int) chan struct{} {
		if i == 0 {
			return ack
		}
		return nil
	}
	a := open(t, f)
	first := f.syncAt(0)
	if len(first.Regions) != 1 || first.Regions[0].I != 0 || first.Regions[0].D != "list" || first.Regions[0].Tag == "" {
		t.Fatalf("first sync body = %+v, want region 0 with its descriptor and tag", first)
	}
	if first.Recs["issues"]["42"] != "v3" || first.Recs["issues"]["43"] != "v3" || !slices.Equal(first.Fields["issues"], []string{"priority", "status"}) {
		t.Fatalf("first sync records = %v fields = %v", first.Recs, first.Fields)
	}
	b, cancel := chromedp.NewContext(a)
	t.Cleanup(cancel)
	visit(t, b, f)

	// The click shows its prediction everywhere the field is bound, at once.
	if got := eval[string](t, a, `(() => { `+click("priority-42-urgent")+`; return `+texts("42", "priority")+` })()`); got != "urgent,urgent" {
		t.Fatalf("prediction right after the click = %q, want urgent on both elements", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "data-state")); got != "pending" {
		t.Errorf("data-state while pending = %q", got)
	}
	close(ack)
	until(t, b, texts("42", "priority")+` === 'urgent,urgent' && document.getElementById('sum').textContent === 'urgent: 1'`)
	// The writer's own regions catch up too, through the write's receipt
	// or its stream, whichever names the commit first.
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4'`)
	if got := eval[string](t, b, `window.__gofastr.getSignal('live:issues#42.priority')`); got != "urgent" {
		t.Errorf("field signal in the other session = %q, want urgent (fields apply through the signal store)", got)
	}
	until(t, a, attr("42", "priority", "data-state")+` === null && `+attr("42", "priority", "aria-busy")+` === null`)
}

func TestLiveSerializesWritesAndReplacesTheWaitingOne(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-medium")+`; `+click("priority-42-urgent")))
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("shown while writes are pending = %q, want the newest prediction", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "aria-busy")); got != "true" {
		t.Errorf("aria-busy while pending = %q", got)
	}
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	time.Sleep(400 * time.Millisecond)
	if n := len(f.mutations()); n != 1 {
		t.Fatalf("%d writes reached the server while the first was in flight, want 1", n)
	}
	close(gate)
	waitFor(t, "the second write", func() bool { return len(f.mutations()) == 2 })
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v5' && `+texts("42", "priority")+` === 'urgent,urgent'`)
	time.Sleep(300 * time.Millisecond)
	m := f.mutations()
	if len(m) != 2 || m[0].Value != "low" || m[1].Value != "urgent" {
		t.Fatalf("writes = %+v, want low then urgent (medium was replaced before it was sent)", m)
	}
	if m[0].V != "v3" || m[1].V != "v4" {
		t.Errorf("base versions = %s, %s; want v3, then the ack's v4", m[0].V, m[1].V)
	}
	for _, w := range m {
		if !slices.Equal(w.Want, []string{"issues"}) || w.CSRF != "tok-1" || w.Name != "set-priority" || w.ID != "42" || w.Field != "priority" {
			t.Errorf("write request = %+v: want the page's addresses, the CSRF token and the field", w)
		}
	}
}

// The same holds for "w" versions, which a version column gives.
func TestLiveStaleSyncNeverRevertsAnAck(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"v", "w"} {
		t.Run(prefix, func(t *testing.T) { staleSyncNeverRevertsAnAck(t, prefix) })
	}
}

func staleSyncNeverRevertsAnAck(t *testing.T, prefix string) {
	f := newFake(t, listPage)
	f.prefix = prefix
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](watch))
	gate := make(chan struct{})
	held := f.syncCount()
	f.mu.Lock()
	f.syncHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	// Another session changes status: the sync this starts reads v4
	// (priority still high), then waits.
	f.set("42", "status", "done", true)
	waitFor(t, "the held sync", func() bool { return f.syncCount() > held })
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`' && `+attr("42", "priority", "data-state")+` === null`)
	close(gate)
	until(t, a, texts("43", "status")+` !== '' && `+texts("42", "status")+` === 'done'`)
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("priority after the older sync landed = %q, want urgent", got)
	}
	shown := eval[[]string](t, a, `window.__shown`)
	at := slices.Index(shown, "urgent")
	if at < 0 || slices.Contains(shown[at:], "high") {
		t.Fatalf("priority showed %v: the older sync reverted the acked write", shown)
	}
}

func TestLiveRejectShowsTheNextPendingWriteAndNeverRevertsANewerSuccess(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gates := map[int]chan struct{}{0: make(chan struct{}), 2: make(chan struct{})}
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		switch i {
		case 0:
			return gates[0], 422
		case 3:
			return nil, 422
		}
		return gates[i], 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](watch+click("priority-42-low")+`; `+click("priority-42-medium")))
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	close(gates[0])
	// The rejected low goes; the waiting medium shows and is sent.
	until(t, a, texts("42", "priority")+` === 'medium,medium'`)
	waitFor(t, "the second write", func() bool { return len(f.mutations()) == 2 })
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === null`)
	shown := eval[[]string](t, a, `window.__shown`)
	if slices.Contains(shown, "high") {
		t.Fatalf("priority showed %v: the rejection fell back to the old value while a newer write was pending", shown)
	}

	// A write that succeeds, then a newer one that is rejected: the
	// field stays on the success and shows the error.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")+`; `+click("priority-42-low")))
	waitFor(t, "the held success", func() bool { return len(f.mutations()) == 3 })
	close(gates[2])
	waitFor(t, "the rejected write", func() bool { return len(f.mutations()) == 4 })
	until(t, a, attr("42", "priority", "data-state")+` === 'error'`)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("after a rejection following a success: %q, want urgent", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "data-cui-live-version")); got != "v5" {
		t.Errorf("version = %q, want v5", got)
	}
}

func TestLiveConflictAppliesTheAuthoritativeValue(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	// Another session moved priority; this page was not told.
	f.set("42", "priority", "medium", false)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, attr("42", "priority", "data-state")+` === 'error'`)
	if got := eval[string](t, a, texts("42", "priority")); got != "medium,medium" {
		t.Fatalf("after a 409: %q, want the authoritative medium", got)
	}
	if got := eval[string](t, a, attr("42", "priority", "data-cui-live-version")); got != "v4" {
		t.Errorf("version after a 409 = %q, want v4", got)
	}
	if m := f.mutations(); len(m) != 1 || m[0].Status != 409 {
		t.Fatalf("writes = %+v, want one answered 409", m)
	}
}

func TestLiveRemoteChangeDuringAPendingWrite(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	b, cancel := chromedp.NewContext(a)
	t.Cleanup(cancel)
	visit(t, b, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the held write", func() bool { return len(f.mutations()) == 1 })
	// Another session changes the same record's status while the write
	// is in flight: the refresh raises confirmed but leaves the prediction.
	f.set("42", "status", "done", true)
	until(t, a, texts("42", "status")+` === 'done'`)
	if got := eval[string](t, a, texts("42", "priority")+` + '|' + `+attr("42", "priority", "data-state")); got != "urgent,urgent|pending" {
		t.Fatalf("priority during the refresh = %q, want the pending prediction", got)
	}
	close(gate)
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v5' && `+attr("42", "priority", "data-state")+` === null`)
	until(t, b, texts("42", "priority")+` === 'urgent,urgent' && `+texts("42", "status")+` === 'done'`)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("writer after settling = %q", got)
	}
}

func TestLiveDefersARegionWhileEditing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	// Real clicks, so focus moves and focusout fires as it does for a reader.
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`note`)))
	f.set("42", "priority", "urgent", true)
	// The field outside the region proves the sync landed.
	until(t, a, `document.querySelector('#aside [data-cui-live-field="issues.priority"]').textContent === 'urgent'`)
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("region swapped under a focused input: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`ready`)))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// Typed text the reader has not sent holds the region past the blur.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('note').value = 'draft'`))
	n := f.syncCount()
	f.set("43", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent + '|' + document.getElementById('note').value`); got != "urgent: 1|draft" {
		t.Fatalf("region swapped over unsent typing: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`const n = document.getElementById('note'); n.value = ''; n.dispatchEvent(new FocusEvent('focusout', {bubbles: true}))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
}

func TestLiveDefersARegionDuringADragAndAnOpenMenu(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "list") + `<ol><li data-hui-sortable-item id="card">card</li></ol>` +
			`<details data-hui-menu id="menu"><summary>Menu</summary>items</details>`
	})
	a := open(t, f)
	// A sortable item inside the region and a drag in progress anywhere.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').append(Object.assign(document.createElement('div'), {innerHTML: '<span data-hui-sortable-item></span>'})); document.getElementById('card').classList.add('is-dragging')`))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("region swapped during a drag: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('card').classList.remove('is-dragging'); document.dispatchEvent(new Event('dragend'))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// An open menu inside the region holds it until it closes.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`const m = document.getElementById('menu'); document.getElementById('list').append(m); m.open = true`))
	n = f.syncCount()
	f.set("43", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 1" {
		t.Fatalf("region swapped under an open menu: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('menu').open = false`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
}

func TestLiveSwapKeepsFocusDetailsAndScroll(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('more').open = true; document.getElementById('scroller').scrollTop = 100; document.getElementById('focusme').focus(); window.__old = document.getElementById('focusme')`))
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
	got := eval[string](t, a, `[!window.__old.isConnected, document.activeElement === document.getElementById('focusme'), document.getElementById('more').open, document.getElementById('scroller').scrollTop].join()`)
	if got != "true,true,true,100" {
		t.Fatalf("after the swap [old button gone, focus on new button, details open, scroll] = %s", got)
	}
	// Panels without an id are told apart by their summary and their place, and a focused summary stays focused.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`const add = document.querySelectorAll('.add')[1]; add.open = true; add.querySelector('summary').focus(); window.__old = add`))
	f.set("43", "priority", "urgent", true)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
	if got := eval[string](t, a, `(() => { const [one, two] = document.querySelectorAll('.add'); return [window.__old.isConnected, one.open, two.open, document.activeElement === two.querySelector('summary')].join(); })()`); got != "false,false,true,true" {
		t.Fatalf("after the swap [old panel there, first open, second open, its summary focused] = %s", got)
	}
}

// A focused control nothing names is not looked for again, and the regions after its own still swap.
func TestLiveSwapGoesOnWithoutANameForTheFocusedControl(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("list", "list") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__failed = []; addEventListener('error', (e) => __failed.push(e.message)); addEventListener('unhandledrejection', (e) => __failed.push(String(e.reason)));
window.__old = document.getElementById('focusme'); __old.removeAttribute('id'); __old.focus()`))
	f.set("42", "priority", "urgent", true)
	until(t, a, `!window.__old.isConnected`)
	if got := eval[string](t, a, `[...document.querySelectorAll('[id=sum]')].map((s) => s.textContent).join() + '|' + window.__failed.join()`); got != "urgent: 1,urgent: 1|" {
		t.Fatalf("both regions and any script error = %q", got)
	}
}

// bumpIssues is a batch frame bumping "issues", unkeyed, with no commit id.
const bumpIssues = `{"b":[{"k":"issues"}]}`

func TestLiveIDGapAndResetFrameRereadEverything(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "list") + f.region("count", "count-a") + f.region("c42", "card-42") + f.region("c43", "card-43")
	})
	a := open(t, f)
	// A change whose frame was lost: the next frame's id skips.
	f.set("42", "priority", "urgent", false)
	n := f.syncCount()
	f.eachConn(func(c *fakeConn) { c.send("island", `{"island":"none","html":""}`, 2) })
	waitFor(t, "the reread", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 4 {
		t.Fatalf("sync after an id gap sent %d regions, want all 4", len(s.Regions))
	}
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// The server's reset frame does the same.
	f.set("43", "priority", "urgent", false)
	n = f.syncCount()
	f.eachConn(func(c *fakeConn) { c.send("live", `{"r":1}`, 0) })
	waitFor(t, "the reread", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 4 {
		t.Fatalf("sync after {r:1} sent %d regions, want all 4", len(s.Regions))
	}
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)

	// A bump of one address sends only the regions that follow it.
	f.set("42", "priority", "low", false)
	n = f.syncCount()
	f.bump("card/42")
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 1 || s.Regions[0].D != "card-42" {
		t.Fatalf("sync after a bump of card/42 sent %+v, want card-42 only", s.Regions)
	}
	// A record tag on a followed address leaves out a region that shows
	// another record.
	n = f.syncCount()
	f.mu.Lock()
	f.live("", map[string]any{"b": []any{entry("card/42", "y1", []string{"t43"}), entry("issues", "y1", []string{"t43"})}})
	f.mu.Unlock()
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	for _, r := range f.syncAt(n).Regions {
		if r.D == "card-42" {
			t.Fatalf("a bump naming record 43 reread card-42: %+v", f.syncAt(n).Regions)
		}
	}
	until(t, a, `document.querySelector('#c42 .card').textContent === 'low'`)
}

func TestLiveCoalescesFramesIntoOneSyncInFlight(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	open(t, f)
	gate := make(chan struct{})
	held := f.syncCount()
	f.mu.Lock()
	f.syncHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	f.eachConn(func(c *fakeConn) { c.send("live", bumpIssues, 0) })
	waitFor(t, "the held sync", func() bool { return f.syncCount() == held+1 })
	for range 20 {
		f.eachConn(func(c *fakeConn) { c.send("live", bumpIssues, 0) })
	}
	time.Sleep(500 * time.Millisecond)
	if n := f.syncCount(); n != held+1 {
		t.Fatalf("%d syncs started while one was in flight", n-held-1)
	}
	close(gate)
	waitFor(t, "the follow-up sync", func() bool { return f.syncCount() == held+2 })
	time.Sleep(700 * time.Millisecond)
	if n := f.syncCount(); n != held+2 {
		t.Fatalf("20 frames during a sync led to %d syncs after it, want 1", n-held-1)
	}
}

// A new stream rereads everything the page shows: it may have missed a
// commit while it was down.
func TestLiveReconnectRereadsEverything(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("count", "count-a") })
	a := open(t, f)
	f.set("42", "priority", "urgent", false)
	n := f.syncCount()
	f.eachConn(func(c *fakeConn) { close(c.done) })
	waitFor(t, "the second stream", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.nconn == 2
	})
	waitFor(t, "the reread", func() bool { return f.syncCount() > n && len(f.syncAt(f.syncCount()-1).Regions) == 2 })
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
}

func TestLiveLostRecordsLeaveAndGoneRegionsStop(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return listPage(f) + `<section id="nope" data-cui-live="forbidden"><p>row the viewer may no longer read</p></section>`
	})
	a := open(t, f)
	if s := f.syncAt(0); len(s.Regions) != 2 {
		t.Fatalf("first sync sent %d regions, want 2", len(s.Regions))
	}
	f.remove("43")
	until(t, a, `document.querySelectorAll('[data-cui-live-id="43"][data-cui-live-field]').length === 0`)
	// The element stays, so the layout holds, but what the viewer may no
	// longer read leaves the screen.
	until(t, a, `document.getElementById('nope')?.childNodes.length === 0`)
	n := f.syncCount()
	f.set("42", "priority", "low", true)
	waitFor(t, "a later sync", func() bool { return f.syncCount() > n })
	for i := 1; i < f.syncCount(); i++ {
		for _, x := range f.syncAt(i).Regions {
			if x.D == "forbidden" {
				t.Fatalf("sync %d still sent the gone region", i)
			}
		}
	}
}

// A region that left the page is not synced again; the sync holds no
// state on the server to drop.
func TestLiveRegionsThatLeaveAreNotSynced(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("count", "count-a") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('count').remove()`))
	n := f.syncCount()
	f.set("42", "priority", "low", true)
	waitFor(t, "a later sync", func() bool { return f.syncCount() > n })
	if s := f.syncAt(n); len(s.Regions) != 1 || s.Regions[0].D != "list" {
		t.Fatalf("regions = %+v, want the list only", s.Regions)
	}
}

func TestLiveBoundsRegionsAndRecordsPerSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for i := range 300 {
			b += fmt.Sprintf(`<div data-cui-live="count-%d" data-cui-live-tag="x" data-cui-live-ch="issues"></div><span data-cui-live-field="issues.priority" data-cui-live-id="r%d" data-cui-live-version="v1">x</span>`, i, i)
		}
		return b
	})
	open(t, f)
	s := f.syncAt(0)
	if len(s.Regions) != 256 || len(s.Recs["issues"]) != 256 {
		t.Fatalf("first sync held %d regions and %d records, want 256 of each", len(s.Regions), len(s.Recs["issues"]))
	}
}

func TestLiveNavigationDropsUnsentWrites(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-medium")+`; window.dispatchEvent(new CustomEvent('gofastr:navigate', {detail: {}}))`))
	if got := eval[string](t, a, `document.getElementById('priority-42-medium').getAttribute('data-state') + '|' + `+texts("42", "priority")); got != "error|low,low" {
		t.Fatalf("after navigating = %q, want the dropped trigger in error and the in-flight prediction shown", got)
	}
	close(gate)
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4'`)
	time.Sleep(400 * time.Millisecond)
	if m := f.mutations(); len(m) != 1 || m[0].Value != "low" {
		t.Fatalf("writes = %+v, want only the one in flight", m)
	}
	if got := eval[string](t, a, texts("42", "priority")); got != "low,low" {
		t.Fatalf("after the in-flight write settled = %q", got)
	}
}

func TestLiveModulesStayOffPagesWithoutMarkers(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(*fakeLive) string { return `<p>plain</p>` })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	time.Sleep(1500 * time.Millisecond)
	for _, m := range []string{"sse", "live", "live-region", "live-write"} {
		if f.loaded(m) {
			t.Errorf("module %s loaded on a page with no live marker", m)
		}
	}
	if got := eval[bool](t, ctx, `!window.__gofastr.loadedModules?.live && !window.__gofastr._liveW`); !got {
		t.Error("the live module ran on a page with no live marker")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nconn != 0 {
		t.Errorf("%d SSE connections opened on a page with no live marker", f.nconn)
	}
}

func TestLiveWriteTriggerAloneLoadsWithoutAStream(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.option("42", "priority", "urgent") })
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-write']`)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { return len(f.mutations()) == 1 })
	until(t, ctx, `document.getElementById('priority-42-urgent').getAttribute('data-state') === null`)
	if m := f.mutations()[0]; m.Value != "urgent" || m.V != "v3" || len(m.Want) != 0 {
		t.Errorf("write = %+v, want urgent on the trigger's own version v3 and no address wanted", m)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nconn != 0 {
		t.Errorf("a page with only a write trigger opened %d SSE connections", f.nconn)
	}
}

func TestLiveWaitingWriteIsNotRebasedOverAnotherSessionsChange(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")))
	waitFor(t, "the held write", func() bool { return len(f.mutations()) == 1 })
	// Another session sets the same field while low is in flight and
	// urgent waits; this page learns of it before either settles.
	f.set("42", "priority", "medium", true)
	until(t, a, `document.querySelector('[data-cui-live-field="issues.priority"][data-cui-live-id="42"]').getAttribute('data-cui-live-version') === 'v4'`)
	close(gate)
	waitFor(t, "the waiting write", func() bool { return len(f.mutations()) == 2 })
	until(t, a, attr("42", "priority", "data-state")+` === 'error'`)
	m := f.mutations()
	if m[1].Value != "urgent" || m[1].V != "v3" || m[1].Status != 409 {
		t.Fatalf("waiting write = %+v: it was clicked before the other session's change, so it keeps its own base v3 and conflicts", m[1])
	}
	if got := eval[string](t, a, texts("42", "priority")); got != "medium,medium" {
		t.Fatalf("after both conflicts = %q, want the other session's medium", got)
	}
}

// A write that moves a sibling field too (a hook setting completed_at
// along with status) reaches the writer's page through its answer, which
// renders every field the page holds of the record, before any sync.
func TestLiveAnswerRefreshesEveryHeldField(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("sum", "sum") + f.option("42", "priority", "urgent") + f.field("42", "priority") + f.field("42", "status")
	})
	f.mutAfter = func(int) { f.recs["42"].f["status"] = "triaged" }
	a := open(t, f)
	// Every later sync waits, so only the write's answer can bring status.
	held := make(chan struct{})
	defer close(held)
	f.mu.Lock()
	syncs := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i >= syncs {
			return held
		}
		return nil
	}
	f.mu.Unlock()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, texts("42", "priority")+` === 'urgent'`)
	until(t, a, texts("42", "status")+` === 'triaged'`)
}
