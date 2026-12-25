package live_test

// Browser tests of the channel protocol: what a page joins, what a
// clear, a recheck and a reset do, receipts and their dedupe, channel
// values, and a board of 500 cards on one channel.

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// joinedBy is the addresses stream i (from 0) joined.
func (f *fakeLive) joinedBy(i int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.conns["k"+strconv.Itoa(i+1)]
	if c == nil {
		return nil
	}
	return slices.Clone(c.joined)
}

func (f *fakeLive) streams() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.nconn
}

// The stream joins every address the page's content follows, in
// document order, each once.
func TestLiveStreamJoinsWhatThePageFollows(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "list") + f.region("c42", "card-42") + f.region("again", "count-a")
	})
	open(t, f)
	if got := f.joinedBy(0); !slices.Equal(got, []string{"issues", "card/42"}) {
		t.Fatalf("the stream joined %v, want issues and card/42", got)
	}
}

// A write that lands before the stream is admitted, or while the first
// read is in flight, still shows: ready rereads everything, and a bump
// during a read starts another.
func TestLiveWritesAroundAdmissionAndTheFirstRead(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	admit := make(chan struct{})
	f.admitHook = func(i int) chan struct{} {
		if i == 0 {
			return admit
		}
		return nil
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the stream", func() bool { return f.streams() == 1 })
	// Before admission: no stream hears it.
	f.set("42", "priority", "urgent", true)
	read := make(chan struct{})
	f.mu.Lock()
	f.bodyHook = func(i int) chan struct{} {
		if i == 0 {
			return read
		}
		return nil
	}
	f.mu.Unlock()
	close(admit)
	waitFor(t, "the first read", func() bool { return f.syncCount() == 1 })
	// During the first read: the bump arrives while it is in flight.
	f.set("43", "priority", "urgent", true)
	close(read)
	until(t, ctx, `document.getElementById('sum')?.textContent === 'urgent: 2' && `+texts("42", "priority")+` === 'urgent,urgent'`)
}

// A clear empties what follows the address at once, a region holding an
// edit included, and a read in flight when it came never refills it.
func TestLiveClearEmptiesAtOnceAndStaysEmpty(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`note`)))
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('note').value = 'draft'`))
	gate := make(chan struct{})
	f.mu.Lock()
	held := len(f.syncs)
	f.bodyHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the held read", func() bool { return f.syncCount() > held })
	f.clearAddr("issues")
	until(t, a, `document.getElementById('list').childNodes.length === 0`)
	close(gate)
	time.Sleep(500 * time.Millisecond)
	if got := eval[int](t, a, `document.getElementById('list').childNodes.length`); got != 0 {
		t.Fatalf("a read in flight refilled the cleared region with %d nodes", got)
	}
	// Later reads answer the region gone.
	f.bump("issues")
	time.Sleep(300 * time.Millisecond)
	if got := eval[int](t, a, `document.getElementById('list').childNodes.length`); got != 0 {
		t.Fatal("the cleared region filled again")
	}
}

// The page says that its viewer lost everything it follows, not one part of
// it, and takes the words back once an address is granted again.
func TestLiveLostWordsShowWhileEveryAddressIsDenied(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<p id="lost" data-cui-live-lost hidden>Sign in again</p>` + f.region("list", "list") + f.region("c42", "card-42")
	})
	a := open(t, f)
	hidden := func() bool { return eval[bool](t, a, `document.getElementById('lost').hidden`) }
	f.clearAddr("card/42")
	until(t, a, `document.getElementById('c42').childNodes.length === 0`)
	if !hidden() {
		t.Error("one lost address says the viewer lost them all")
	}
	f.clearAddr("issues")
	until(t, a, `!document.getElementById('lost').hidden`)
	f.mu.Lock()
	f.deny = nil
	f.live("", map[string]any{"recheck": 1})
	f.mu.Unlock()
	until(t, a, `document.getElementById('lost').hidden`)
}

// A recheck frame rereads what the page shows and joins again the
// addresses it was refused, on a new stream.
func TestLiveRecheckJoinsDeniedAddressesAgain(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("c42", "card-42") })
	f.deny = func(_, a string) bool { return a == "card/42" }
	a := open(t, f)
	if got := f.joinedBy(0); !slices.Equal(got, []string{"issues"}) {
		t.Fatalf("the first stream joined %v", got)
	}
	f.mu.Lock()
	f.deny = nil
	f.live("", map[string]any{"recheck": 1})
	f.mu.Unlock()
	waitFor(t, "a second stream", func() bool { return f.streams() == 2 })
	waitFor(t, "card/42 joined", func() bool { return slices.Contains(f.joinedBy(1), "card/42") })
	f.set("42", "priority", "low", false)
	f.bump("card/42", "t42")
	until(t, a, `document.querySelector('#c42 .card')?.textContent === 'low'`)
}

// A region whose address the page newly follows joins on a new stream;
// a write to it reaches the page.
func TestLiveNewAddressRejoins(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	f.mu.Lock()
	card := f.region("c43", "card-43")
	f.mu.Unlock()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', `+js(card)+`)`))
	waitFor(t, "the rejoin", func() bool { return slices.Contains(f.joinedBy(1), "card/43") })
	f.set("43", "priority", "urgent", false)
	f.bump("card/43", "t43")
	until(t, a, `document.querySelector('#c43 .card')?.textContent === 'urgent'`)
	until(t, a, `window.__gofastr.sseStatus.connected`)
}

// receiptFor is a receipt bumping "issues" by commit x.
func receiptFor(x string) string {
	b, _ := json.Marshal(map[string]any{"b": []any{entry("issues", x, nil)}})
	return string(b)
}

// One commit applies once, whether its receipt or its stream frame comes
// first.
func TestLiveCommitAppliesOnceInEitherOrder(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	settle := func() int {
		time.Sleep(400 * time.Millisecond)
		return f.syncCount()
	}
	// The receipt first, then the stream frame.
	n := settle()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__gofastr.fetch('/echo?h=' + encodeURIComponent(`+js(receiptFor("r1"))+`), {method: 'POST', headers: {}})`))
	waitFor(t, "the receipt's sync", func() bool { return f.syncCount() > n })
	n = settle()
	f.eachConn(func(c *fakeConn) { c.send("live", receiptFor("r1"), 0) })
	if m := settle(); m != n {
		t.Fatalf("the stream frame of a commit the receipt applied started %d syncs", m-n)
	}
	// The stream frame first, then the receipt.
	f.eachConn(func(c *fakeConn) { c.send("live", receiptFor("r2"), 0) })
	waitFor(t, "the frame's sync", func() bool { return f.syncCount() > n })
	n = settle()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__gofastr.fetch('/echo?h=' + encodeURIComponent(`+js(receiptFor("r2"))+`), {method: 'POST', headers: {}})`))
	if m := settle(); m != n {
		t.Fatalf("the receipt of a commit the stream applied started %d syncs", m-n)
	}
}

// A writer whose stream misses its own commit still sees it, through the
// receipt.
func TestLiveReceiptAloneUpdatesTheWriter(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("sum", "sum") + f.option("42", "priority", "urgent") })
	f.quiet = true
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
	if m := f.mutations(); len(m) != 1 || !slices.Equal(m[0].Want, []string{"issues"}) {
		t.Fatalf("writes = %+v, want one naming issues", m)
	}
}

// valuePage feeds doc/1's value: its title into bench.title and its bump
// counter into bench.n.
func valuePage(f *fakeLive) string {
	return f.feed("doc/1", "title", "bench.title") + f.feed("doc/1", "", "bench.n") + `<p id="t" data-cui-signal="bench.title"></p>`
}

// The page already shows "one" before it joins. Wait for the initial
// snapshot to settle before sending any bumps or patches.
func openValues(t *testing.T) (*fakeLive, context.Context) {
	t.Helper()
	f := newFake(t, valuePage)
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	c := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, c, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first value read", func() bool { return f.syncCount() > 0 })
	if got := f.syncAt(0).Values; !slices.Equal(got, []string{"doc/1"}) {
		t.Fatalf("first sync read %v, want [doc/1]", got)
	}
	until(t, c, `!!window.__gofastr?.loadedModules?.['live-value'] && window.__gofastr.getSignal('bench.title') === 'one' &&
		window.__gofastr._liveW.rd() > 0 && window.__gofastr._liveW.runs() % 2 === 0`)
	return f, c
}

// A patch applies on top of the revision it was made from; one from
// another revision reads the value again; a snapshot older than what the
// page holds never applies; a patch reaching a prototype is refused.
func TestLiveValuesPatchInOrder(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	title := `String(window.__gofastr.getSignal('bench.title'))`

	f.setValue("doc/1", 1, 2, map[string]any{"title": "two"}, map[string]any{"title": "two"})
	until(t, c, title+` === 'two'`)
	n := f.syncCount()
	time.Sleep(300 * time.Millisecond)
	if f.syncCount() != n {
		t.Fatal("a patch on the held revision read the value again")
	}

	// Reversed senders: the patch from 3 arrives before the one to 3.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 4, obj: map[string]any{"title": "four"}}
	f.live("doc/1", map[string]any{"b": []any{map[string]any{"k": "doc/1", "x": "p4", "r": []string{}, "pv": "3", "v": "4", "p": map[string]any{"title": "four"}}}})
	f.mu.Unlock()
	until(t, c, title+` === 'four'`)
	if f.syncCount() == n {
		t.Fatal("a patch from a revision the page does not hold applied without a read")
	}
	if s := f.syncAt(f.syncCount() - 1); !slices.Equal(s.Values, []string{"doc/1"}) {
		t.Fatalf("the read asked for values %v", s.Values)
	}
	// The late patch to 3 is older than what the page holds: ignored.
	f.mu.Lock()
	f.live("doc/1", map[string]any{"b": []any{map[string]any{"k": "doc/1", "x": "p3", "r": []string{}, "pv": "2", "v": "3", "p": map[string]any{"title": "three"}}}})
	f.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, c, title); got != "four" {
		t.Fatalf("a late patch moved the value back to %q", got)
	}
	// A snapshot older than the held revision never applies.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "stale"}}
	f.mu.Unlock()
	f.bump("doc/1")
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, c, title); got != "four" {
		t.Fatalf("an older snapshot replaced the value: %q", got)
	}
	// A patch with a prototype key is refused and the value read again.
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 5, obj: map[string]any{"title": "five"}}
	f.mu.Unlock()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`window.__gofastr._live(new MessageEvent('live', {data: JSON.stringify({b: [{k: 'doc/1', x: 'p5', r: [], pv: '4', v: '5', p: JSON.parse('{"__proto__": {"polluted": 1}, "title": "bad"}')}]})}))`))
	until(t, c, title+` === 'five'`)
	if got := eval[bool](t, c, `({}).polluted === undefined`); !got {
		t.Fatal("a patch reached Object.prototype")
	}
}

// A bare bump counts on the bump counter; a clear drops the value at
// once and the next read leaves it denied.
func TestLiveValuesCountBumpsAndClear(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	f.bump("doc/1")
	f.bump("doc/1")
	until(t, c, `window.__gofastr.getSignal('bench.n') === 2`)
	f.clearAddr("doc/1")
	until(t, c, `window.__gofastr.getSignal('bench.title') === null`)
	if got := eval[string](t, c, `document.getElementById('t').textContent`); got != "" {
		t.Fatalf("the cleared title still shows %q", got)
	}
}

// boardFake holds n issues on one board.
func boardFake(t *testing.T, n int) *fakeLive {
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for _, id := range f.order {
			b += f.region("card"+id, "board-"+id)
		}
		return b
	})
	f.recs, f.order = map[string]*fakeRec{}, nil
	for i := range n {
		id := strconv.Itoa(i)
		f.recs[id] = &fakeRec{id: id, v: 1, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
		f.order = append(f.order, id)
	}
	return f
}

// On a board of 500 cards following one channel, a write to one card
// rereads that card only: the bump names its record, and each card
// shows one record.
func TestLiveBoardOf500CardsRereadsOneCard(t *testing.T) {
	t.Parallel()
	f := boardFake(t, 500)
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first reads", func() bool { return f.syncCount() > 0 })
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-region']`)
	time.Sleep(500 * time.Millisecond)
	if got := f.joinedBy(0); !slices.Equal(got, []string{"issues"}) {
		t.Fatalf("a board of 500 cards joined %v, want one address", got)
	}
	n := f.syncCount()
	f.set("317", "priority", "urgent", true)
	until(t, ctx, `document.querySelector('#card317 .card')?.textContent === 'urgent'`)
	var regions int
	for i := n; i < f.syncCount(); i++ {
		regions += len(f.syncAt(i).Regions)
	}
	if regions != 1 {
		t.Fatalf("one card's write reread %d regions, want 1", regions)
	}
}

// Both tabs use the same server. Keep the public viewer's refusal in
// force even when its first read arrives after the staff write.
func TestLiveStaffAndPublicSeeOnlyTheirOwn(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	f.deny = func(viewer, addr string) bool { return viewer == "public" && addr == issues }
	staff := open(t, f)
	pub, cancel := chromedp.NewContext(staff)
	t.Cleanup(cancel)
	chromedptest.MustDo(t, pub,
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedptest.Send(network.SetExtraHTTPHeaders, network.SetExtraHTTPHeadersParams{Headers: network.Headers{viewerHeader: "public"}}),
		chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the public stream", func() bool { return f.streams() == 2 })
	until(t, pub, `window.__gofastr?._liveW?.rd() === 1`)
	if got := f.joinedBy(1); len(got) != 0 {
		t.Fatalf("the public stream joined %v", got)
	}
	until(t, pub, `document.getElementById('list').childNodes.length === 0`)
	eval[any](t, pub, `new MutationObserver(ms => {
		if (ms.some(m => m.addedNodes.length)) window.refilled = true;
	}).observe(document.getElementById('list'), {childList: true})`)
	f.set("42", "priority", "urgent", true)
	until(t, staff, `document.getElementById('sum').textContent === 'urgent: 1'`)
	f.mu.Lock()
	f.live("", map[string]any{"recheck": 1})
	f.mu.Unlock()
	until(t, pub, `window.__gofastr._liveW.rd() === 2`)
	if got := f.joinedBy(2); len(got) != 0 {
		t.Fatalf("the public stream rejoined %v", got)
	}
	settled(t, f)
	until(t, pub, `window.__gofastr._liveW.runs() % 2 === 0`)
	if eval[bool](t, pub, `!!window.refilled || document.getElementById('list').childNodes.length !== 0`) {
		t.Fatal("the public page filled the region it was refused")
	}
}

// A bump that reaches nothing the page reads (a feed's bump counter
// alone) counts and posts no sync.
func TestLiveBumpWithNothingToReadPostsNoSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.feed(issues, "", "bench.n") })
	c := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, c, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the stream", func() bool { return f.streams() == 1 })
	until(t, c, `!!window.__gofastr?.loadedModules?.['live-value']`)
	f.bump(issues)
	f.bump(issues)
	until(t, c, `window.__gofastr.getSignal('bench.n') === 2`)
	time.Sleep(400 * time.Millisecond)
	if n := f.syncCount(); n != 0 {
		t.Fatalf("a page with nothing to read posted %d syncs", n)
	}
}

// A region, field or value module that loads after the stream's ready
// frame reads what it holds again: the reconcile that frame started
// went out without it, or waited for it.
func TestLiveModuleLoadedAfterReadyReconciles(t *testing.T) {
	t.Parallel()
	for _, mod := range []string{"live-region", "live-field", "live-value"} {
		t.Run(mod, func(t *testing.T) {
			f := newFake(t, func(f *fakeLive) string {
				return f.region("list", "list") + f.feed("doc/1", "title", "bench.title") + `<p>` + f.field("42", "priority") + `</p>`
			})
			f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
			gate := make(chan struct{})
			f.moduleHook = func(name string) chan struct{} {
				if name == mod {
					return gate
				}
				return nil
			}
			c := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			// The held module holds the load event: navigate without
			// waiting for it.
			chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`location.assign(`+js(f.srv.URL+"/")+`)`), chromedp.WaitVisible(chromedp.ID("ready")))
			waitFor(t, "the stream", func() bool { return f.streams() == 1 })
			time.Sleep(300 * time.Millisecond)
			n := f.syncCount()
			close(gate)
			waitFor(t, "the module's reconcile", func() bool { return f.syncedFor(mod, n) })
		})
	}
}

// syncedFor reports whether a sync from the n-th on read what module mod
// holds on the reconcile page: the list region, record 42 or doc/1.
func (f *fakeLive) syncedFor(mod string, n int) bool {
	for i := n; i < f.syncCount(); i++ {
		s := f.syncAt(i)
		if mod == "live-region" && len(s.Regions) > 0 || mod == "live-field" && s.Recs["issues"]["42"] != "" || mod == "live-value" && slices.Contains(s.Values, "doc/1") {
			return true
		}
	}
	return false
}
