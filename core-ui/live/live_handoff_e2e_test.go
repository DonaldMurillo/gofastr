package live_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

// cardsPage is the list region and two card regions, each following its
// own record's address.
func cardsPage(f *fakeLive) string {
	return f.region("list", "list") + f.region("c42", "card-42") + f.region("c43", "card-43")
}

// card reads what card region id shows.
func card(id string) string {
	return fmt.Sprintf(`document.querySelector('#%s .card')?.textContent`, id)
}

// echo posts a write whose answer carries receipt h.
func echo(h string) string {
	return `window.__gofastr.fetch('/echo?h=' + encodeURIComponent(` + js(h) + `), {method: 'POST', headers: {}})`
}

// frame is a batch frame, or a receipt, of entries.
func frame(entries ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"b": entries})
	return string(b)
}

// settled waits until no sync starts for 600 ms, and returns the count.
func settled(t *testing.T, f *fakeLive) int {
	t.Helper()
	n := f.syncCount()
	deadline := time.Now().Add(15 * time.Second)
	for {
		time.Sleep(600 * time.Millisecond)
		m := f.syncCount()
		if m == n {
			return n
		}
		if time.Now().After(deadline) {
			t.Fatalf("the page never went idle: %d syncs and counting", m)
		}
		n = m
	}
}

// One commit that moves a record from one address to another carries
// two entries with the same commit id: both apply, in one frame or two,
// with the receipt first or the stream first, and neither path applies
// an effect twice.
func TestLiveEachEffectOfACommitAppliesOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t, cardsPage)
	a := open(t, f)
	move := []map[string]any{entry("card/42", "m1", []string{"t42"}), entry("card/43", "m1", []string{"t43"})}

	// One frame holding both.
	f.set("42", "priority", "low", false)
	f.set("43", "priority", "low", false)
	f.eachConn(func(c *fakeConn) { c.send("live", frame(move...), 0) })
	until(t, a, card("c42")+` === 'low' && `+card("c43")+` === 'low'`)

	// The same commit's entries split over two frames, as a recheck before
	// each delivery can split them.
	f.set("42", "priority", "medium", false)
	f.set("43", "priority", "medium", false)
	move = []map[string]any{entry("card/42", "m2", []string{"t42"}), entry("card/43", "m2", []string{"t43"})}
	f.eachConn(func(c *fakeConn) { c.send("live", frame(move[0]), 0) })
	until(t, a, card("c42")+` === 'medium'`)
	f.eachConn(func(c *fakeConn) { c.send("live", frame(move[1]), 0) })
	until(t, a, card("c43")+` === 'medium'`)

	// The receipt first, then the stream: the frame applies nothing again.
	f.set("42", "priority", "urgent", false)
	f.set("43", "priority", "urgent", false)
	move = []map[string]any{entry("card/42", "m3", []string{"t42"}), entry("card/43", "m3", []string{"t43"})}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](echo(frame(move...))))
	until(t, a, card("c42")+` === 'urgent' && `+card("c43")+` === 'urgent'`)
	n := settled(t, f)
	f.eachConn(func(c *fakeConn) { c.send("live", frame(move...), 0) })
	if m := settled(t, f); m != n {
		t.Fatalf("the stream frame of a commit the receipt applied started %d syncs", m-n)
	}

	// The stream first, then a receipt naming one of the entries.
	f.set("42", "priority", "high", false)
	f.set("43", "priority", "high", false)
	move = []map[string]any{entry("card/42", "m4", []string{"t42"}), entry("card/43", "m4", []string{"t43"})}
	f.eachConn(func(c *fakeConn) { c.send("live", frame(move...), 0) })
	until(t, a, card("c42")+` === 'high' && `+card("c43")+` === 'high'`)
	n = settled(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](echo(frame(move[1]))))
	if m := settled(t, f); m != n {
		t.Fatalf("the receipt of an effect the stream applied started %d syncs", m-n)
	}
}

// patch is a Send entry of commit x moving addr's value from revision pv
// to v.
func patch(addr, x string, pv, v int, p map[string]any) map[string]any {
	return map[string]any{"k": addr, "x": x, "r": []string{}, "pv": fmt.Sprint(pv), "v": fmt.Sprint(v), "p": p}
}

// Two Sends to one address in one transaction carry one commit id: both
// patches apply, whichever path brings them first, and a path that
// brings one the other already applied leaves the value as it is.
func TestLiveTwoPatchesOfOneCommitBothApply(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	title := `String(window.__gofastr.getSignal('bench.title'))`
	set := func(rev uint64, title string) {
		f.mu.Lock()
		f.vals["doc/1"] = &fakeVal{rev: rev, obj: map[string]any{"title": title}}
		f.mu.Unlock()
	}

	// The stream alone brings both.
	set(3, "three")
	f.eachConn(func(cn *fakeConn) {
		cn.send("live", frame(patch("doc/1", "s1", 1, 2, map[string]any{"title": "two"}), patch("doc/1", "s1", 2, 3, map[string]any{"title": "three"})), 0)
	})
	until(t, c, title+` === 'three'`)

	// The receipt brings the first, the stream both.
	set(5, "five")
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](echo(frame(patch("doc/1", "s2", 3, 4, map[string]any{"title": "four"})))))
	until(t, c, title+` === 'four'`)
	f.eachConn(func(cn *fakeConn) {
		cn.send("live", frame(patch("doc/1", "s2", 3, 4, map[string]any{"title": "four"}), patch("doc/1", "s2", 4, 5, map[string]any{"title": "five"})), 0)
	})
	until(t, c, title+` === 'five'`)

	// The stream first, then a receipt of both: nothing moves back.
	set(7, "seven")
	both := frame(patch("doc/1", "s3", 5, 6, map[string]any{"title": "six"}), patch("doc/1", "s3", 6, 7, map[string]any{"title": "seven"}))
	f.eachConn(func(cn *fakeConn) { cn.send("live", both, 0) })
	until(t, c, title+` === 'seven'`)
	n := settled(t, f)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](echo(both)))
	time.Sleep(400 * time.Millisecond)
	if got := eval[string](t, c, title); got != "seven" {
		t.Fatalf("a receipt of patches the stream applied moved the value to %q", got)
	}
	if m := settled(t, f); m != n {
		t.Fatalf("a receipt of patches the stream applied started %d syncs", m-n)
	}
}

// holdAdmission holds stream i (from 0) before its ready frame until the
// returned gate closes.
func holdAdmission(f *fakeLive, i int) chan struct{} {
	gate := make(chan struct{})
	f.mu.Lock()
	f.admitHook = func(n int) chan struct{} {
		if n == i {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	return gate
}

// addCard inserts card region id for record rid at the end of main.
func addCard(t *testing.T, ctx context.Context, f *fakeLive, id, rid string) {
	t.Helper()
	f.mu.Lock()
	h := f.region(id, "card-"+rid)
	f.mu.Unlock()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', `+js(h)+`)`))
}

// A change to an address the page keeps, whose bump the old stream never
// sent before the rejoin replaced it, shows: the rejoin reads everything.
func TestLiveRejoinRereadsWhatTheOldStreamStillHeld(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	gate := holdAdmission(f, 1)
	addCard(t, a, f, "c43", "43")
	waitFor(t, "the rejoin", func() bool { return f.streams() == 2 })
	// The old stream still holds this bump when the new one answers.
	f.set("42", "priority", "urgent", false)
	close(gate)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
}

// A rejoin whose viewer may no longer follow an address the page shows
// empties what follows it at once, while an answer read as the old viewer
// is still in flight, and that answer applies nothing when it lands.
func TestLiveRejoinRefusalEmptiesAtOnceAndDropsTheOldAnswer(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("c42", "card-42") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__cards = []; new MutationObserver(() => window.__cards.push(`+card("c42")+`)).observe(document.body, {subtree: true, childList: true, characterData: true});`))
	staff := make(chan struct{})
	f.mu.Lock()
	held := len(f.syncs)
	f.bodyHook = func(i int) chan struct{} {
		if i == held {
			return staff
		}
		return nil
	}
	f.mu.Unlock()
	// The staff read: the list and the card, at urgent, held in flight.
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the staff read", func() bool { return f.syncCount() > held })
	f.mu.Lock()
	f.deny = func(_, a string) bool { return a == issues }
	f.mu.Unlock()
	addCard(t, a, f, "c43", "43")
	waitFor(t, "the rejoin", func() bool { return len(f.joinedBy(1)) > 0 })
	until(t, a, `document.getElementById('list').childNodes.length === 0`)
	f.set("42", "priority", "low", false)
	close(staff)
	until(t, a, card("c42")+` === 'low'`)
	time.Sleep(300 * time.Millisecond)
	if got := eval[[]string](t, a, `window.__cards.filter(Boolean)`); slices.Contains(got, "urgent") {
		t.Fatalf("the answer read before the rejoin showed on the card: %v", got)
	}
	if got := eval[int](t, a, `document.getElementById('list').childNodes.length`); got != 0 {
		t.Fatal("the refused list filled again")
	}
}

// The old stream failing before the rejoin answers throws nothing and
// leaves one stream: the rejoin takes over, and the page reads what
// changed meanwhile.
func TestLiveOldStreamFailingDuringARejoinConverges(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message)));`))
	gate := holdAdmission(f, 1)
	addCard(t, a, f, "c43", "43")
	waitFor(t, "the rejoin", func() bool { return f.streams() == 2 })
	f.mu.Lock()
	close(f.conns["k1"].done)
	f.mu.Unlock()
	until(t, a, `window.__gofastr.sseStatus.connected === false`)
	f.set("42", "priority", "urgent", false)
	close(gate)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1' && `+card("c43")+` === 'high' && window.__gofastr.sseStatus.connected`)
	// Past the first reconnect delay: no stream opens beside the rejoin.
	time.Sleep(4 * time.Second)
	if errs := eval[string](t, a, `window.__errs.join()`); errs != "" {
		t.Errorf("the handoff threw: %s", errs)
	}
	if n, up := f.streams(), f.openStreams(); n != 2 || up != 1 {
		t.Fatalf("%d streams opened, %d open; want 2 and 1", n, up)
	}
	f.set("43", "priority", "low", true)
	until(t, a, card("c43")+` === 'low'`)
}

// A reset frame, or a frame id that skips, joins again an address the
// stream refused: a grant whose recheck was lost still reaches the page,
// and later bumps of the address arrive.
func TestLiveResetAndGapJoinRefusedAddressesAgain(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"reset", "gap"} {
		t.Run(how, func(t *testing.T) {
			f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("c42", "card-42") })
			f.deny = func(_, a string) bool { return a == "card/42" }
			a := open(t, f)
			if got := f.joinedBy(0); !slices.Equal(got, []string{issues}) {
				t.Fatalf("the first stream joined %v", got)
			}
			// The grant; its recheck is lost.
			f.mu.Lock()
			f.deny = nil
			f.mu.Unlock()
			f.eachConn(func(c *fakeConn) {
				if how == "reset" {
					c.send("live", `{"r":1}`, 0)
				} else {
					c.send("island", `{"island":"none","html":""}`, 2)
				}
			})
			waitFor(t, "card/42 joined", func() bool { return slices.Contains(f.joinedBy(1), "card/42") })
			until(t, a, card("c42")+` === 'high'`)
			f.set("42", "priority", "low", false)
			f.bump("card/42", "t42")
			until(t, a, card("c42")+` === 'low'`)
		})
	}
}

// keptRecords renders n records of entities e0..e<ents-1>, n/ents each,
// with ids from id, beside a region that follows a channel, so the
// stream opens.
func keptRecords(n, ents int, id func(int) string) func(*fakeLive) string {
	return func(f *fakeLive) string {
		var b strings.Builder
		b.WriteString(f.region("ra", "count-a"))
		for i := range n {
			fmt.Fprintf(&b, `<span data-cui-live-field="e%d.priority" data-cui-live-id="%s" data-cui-live-version="v1">x</span>`, i%ents, id(i))
		}
		return b.String()
	}
}

// recordReads counts how often the first n syncs read each record.
func recordReads(f *fakeLive, n int) map[string]int {
	reads := map[string]int{}
	for i := range n {
		for e, ids := range f.syncAt(i).Recs {
			for id := range ids {
				reads[e+"#"+id]++
			}
		}
	}
	return reads
}

// A full reconcile reads every held record exactly once, over as many
// syncs as the bounds take, and then the page goes idle.
func TestLiveFullReconcileReadsEveryRecordOnce(t *testing.T) {
	t.Parallel()
	short := func(i int) string { return fmt.Sprintf("r%d", i) }
	for _, c := range []struct {
		name    string
		n, ents int
		id      func(int) string
	}{
		{"500 of one entity", 500, 1, short},
		{"1024 across four entities", 1024, 4, short},
		{"1024 with 200-byte ids", 1024, 4, longID},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t, keptRecords(c.n, c.ents, c.id))
			f.keepLost = true
			ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
			chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
			waitFor(t, "the first sync", func() bool { return f.syncCount() > 0 })
			n := settled(t, f)
			reads := recordReads(f, n)
			if len(reads) != c.n {
				t.Fatalf("%d syncs read %d of %d records", n, len(reads), c.n)
			}
			for k, r := range reads {
				if r != 1 {
					t.Fatalf("record %s read %d times in one reconcile", k, r)
				}
			}
		})
	}
}

// A region that comes back with content older than a change the stream
// already brought, at an address the stream holds, is read once, and no
// new stream opens for it.
func TestLiveReinsertedRegionIsReadAgain(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return `<div id="box">` + f.region("c42", "card-42") + `</div>` })
	a := open(t, f)
	old := eval[string](t, a, `document.getElementById('box').innerHTML`)
	f.set("42", "priority", "urgent", true)
	until(t, a, card("c42")+` === 'urgent'`)
	n := f.streams()
	// A late island answer puts the region back as it was rendered.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('box').innerHTML = `+js(old)))
	until(t, a, card("c42")+` === 'urgent'`)
	time.Sleep(300 * time.Millisecond)
	if m := f.streams(); m != n {
		t.Fatalf("the reinsert opened %d streams; the address was joined already", m-n)
	}
}

// Removing the only region that follows an address shrinks the join: a
// new stream joins the rest.
func TestLiveRemovalAloneShrinksTheJoin(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("c42", "card-42") })
	a := open(t, f)
	if got := f.joinedBy(0); !slices.Equal(got, []string{issues, "card/42"}) {
		t.Fatalf("the first stream joined %v", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('c42').remove()`))
	waitFor(t, "the smaller join", func() bool { return f.streams() == 2 && slices.Equal(f.joinedBy(1), []string{issues}) })
}

// manyFeeds feeds n addresses doc/0..doc/<n-1>, one slice each.
func manyFeeds(n int) func(*fakeLive) string {
	return func(f *fakeLive) string {
		var b strings.Builder
		for i := range n {
			b.WriteString(f.feed(fmt.Sprintf("doc/%d", i), "title", fmt.Sprintf("s.t%d", i)))
		}
		return b.String()
	}
}

// valuesRead lists, in order, the values syncs from index from on read.
func valuesRead(f *fakeLive, from int) []string {
	var out []string
	for i := from; i < f.syncCount(); i++ {
		out = append(out, f.syncAt(i).Values...)
	}
	return out
}

// 65 value feeds and nothing else: a sync takes 64, the next the last
// one, and the page goes idle. The 65th address is past the join bounds,
// so no stream carries it: a write reads it again, a sync does not.
func TestLiveEveryValueFeedIsReadPast64(t *testing.T) {
	t.Parallel()
	f := newFake(t, manyFeeds(65))
	for i := range 65 {
		f.vals[fmt.Sprintf("doc/%d", i)] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	}
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first sync", func() bool { return f.syncCount() > 0 })
	n := settled(t, f)
	read := valuesRead(f, 0)
	slices.Sort(read)
	if read = slices.Compact(read); len(read) != 65 {
		t.Fatalf("%d syncs read %d of 65 values", n, len(read))
	}
	if got := f.joinedBy(0); len(got) != 64 || slices.Contains(got, "doc/64") {
		t.Fatalf("the stream joined %d addresses (doc/64: %v), want the first 64", len(got), slices.Contains(got, "doc/64"))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](echo("")))
	waitFor(t, "the read after the write", func() bool { return slices.Contains(valuesRead(f, n), "doc/64") })
	m := settled(t, f)
	if got := valuesRead(f, n); !slices.Equal(got, []string{"doc/64"}) {
		t.Fatalf("after the write %d syncs read %v, want doc/64 once", m-n, got)
	}
}

// hashFake is a fake whose versions are content hashes with no order:
// each later version sorts lower as a string, the case a row without
// updated_at hits.
func hashFake(t *testing.T, body func(f *fakeLive) string) *fakeLive {
	f := newFake(t, body)
	f.hash = true
	return f
}

func TestLiveHashVersionsMoveFields(t *testing.T) {
	t.Parallel()
	f := hashFake(t, listPage)
	a := open(t, f)
	f.set("42", "priority", "urgent", true)
	until(t, a, texts("42", "priority")+` === 'urgent,urgent' && `+attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(4)+`'`)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")))
	until(t, a, texts("42", "priority")+` === 'low,low' && `+attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`' && `+attr("42", "priority", "data-state")+` === null`)
	if m := f.mutations(); len(m) != 1 || m[0].V != f.ver(4) || m[0].Status != 200 {
		t.Fatalf("write = %+v, want it based on %s, the version the sync brought", m, f.ver(4))
	}
}

// With unordered versions an older sync answer that lands after an ack
// cannot be told apart from a newer one; the reread every write starts
// puts the field back on the server's value.
func TestLiveHashVersionLateSyncIsCorrected(t *testing.T) {
	t.Parallel()
	f := hashFake(t, listPage)
	a := open(t, f)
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
	f.set("42", "status", "done", true)
	waitFor(t, "the held sync", func() bool { return f.syncCount() > held })
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`' && `+attr("42", "priority", "data-state")+` === null`)
	close(gate)
	until(t, a, texts("42", "status")+` === 'done'`)
	until(t, a, texts("42", "priority")+` === 'urgent,urgent' && `+attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`'`)
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent,urgent" {
		t.Fatalf("priority after the late sync = %q, want urgent", got)
	}
}

// A field element the page renders with a different unordered version
// is painted over with the confirmed value, and a sync asks the server.
func TestLiveOlderHashElementIsPaintedOver(t *testing.T) {
	t.Parallel()
	f := hashFake(t, listPage)
	a := open(t, f)
	f.set("42", "priority", "urgent", true)
	until(t, a, texts("42", "priority")+` === 'urgent,urgent'`)
	n := f.syncCount()
	stale := fmt.Sprintf(`<span id="late" data-cui-live-field="issues.priority" data-cui-live-id="42" data-cui-live-version="%s">high</span>`, f.ver(3))
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('aside').insertAdjacentHTML('beforeend', `+js(stale)+`); window.__gofastr._moduleScanners['live-field'](document.getElementById('aside'))`))
	until(t, a, texts("42", "priority")+` === 'urgent,urgent,urgent'`)
	waitFor(t, "the sync the unordered element asked for", func() bool { return f.syncCount() > n })
}

// toasted reports whether a visible toast says text.
func toasted(text string) string {
	return `[...document.querySelectorAll('[data-cui-toast-fallback],[data-cui-toast-stack]')].some((n) => n.textContent.includes(` + js(text) + `) && n.checkVisibility())`
}

// A failed write shows as an error toast, which is announced; a page
// with no toast runtime reads it out in a hidden polite status region.
func TestLiveFailedWriteIsShownAndAnnounced(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 || i == 2 {
			return nil, 422
		}
		return nil, 0
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")))
	// The server's words are shown when it sends some.
	until(t, a, toasted("refused"))
	if eval[bool](t, a, `!!document.getElementById('cui-live-status')`) {
		t.Error("a toasted failure was read out a second time in the status region")
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`delete window.__gofastr._toastOrFallback`))
	// Another session moved the field: the 409 says so.
	f.set("42", "priority", "medium", false)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, `document.getElementById('cui-live-status')?.textContent === 'Updated elsewhere'`)
	if got := eval[string](t, a, `(() => { const n = document.getElementById('cui-live-status'); return [n.getAttribute('role'), n.getAttribute('aria-live'), n.className].join() })()`); got != "status,polite,cui-visually-hidden" {
		t.Errorf("status region = %s, want a hidden polite status", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-high")))
	until(t, a, `document.getElementById('cui-live-status').textContent === 'refused'`)
	if n := eval[int](t, a, `document.querySelectorAll('#cui-live-status').length`); n != 1 {
		t.Errorf("%d status regions, want one reused", n)
	}
}

func TestLiveTooManyRegionsSyncInSmallerBatches(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		b := ""
		for i := range 6 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b
	})
	f.maxSubs = 2
	a := open(t, f)
	f.remove("43")
	until(t, a, `[...document.querySelectorAll('.count')].map(e => e.textContent).join() === '1,1,1,1,1,1'`)
	// 6 answered 413, then 3 did, then one region at a time.
	if got := []int{len(f.syncAt(0).Regions), len(f.syncAt(1).Regions), len(f.syncAt(2).Regions)}; got[0] != 6 || got[1] != 3 || got[2] != 1 {
		t.Fatalf("regions per sync = %v, want 6, 3, 1", got)
	}
}

// An answer lands only on the region elements its sync sent: one that
// arrives after its region left, the stream reconnected and another
// region took its place never fills the newcomer.
func TestLiveLateAnswerLandsOnlyOnItsOwnRegions(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") })
	a := open(t, f)
	gate := make(chan struct{})
	held := f.syncCount()
	f.mu.Lock()
	f.bodyHook = func(i int) chan struct{} {
		if i == held {
			return gate
		}
		return nil
	}
	other := f.region("x", "count-a")
	f.mu.Unlock()
	// The sync this starts answers region 0 with the list, headers first.
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the held sync", func() bool { return f.syncCount() > held })
	// The list leaves, another region arrives, and the stream reconnects.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').remove(); document.querySelector('main').insertAdjacentHTML('afterbegin', `+js(other)+`)`))
	f.eachConn(func(c *fakeConn) {
		if c.id == "k1" {
			close(c.done)
		}
	})
	waitFor(t, "the new stream", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.nconn == 2
	})
	// Every content the new region shows from here on.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`window.__x = []; const x = document.getElementById('x'); new MutationObserver(() => window.__x.push(x.innerHTML)).observe(x, {childList: true, subtree: true})`))
	close(gate)
	time.Sleep(500 * time.Millisecond)
	for _, h := range eval[[]string](t, a, `window.__x`) {
		if h != `<span class="count">2</span>` {
			t.Fatalf("the new region showed %q: an answer for the old one landed on it", h)
		}
	}
}

func TestLiveDeferredRegionSettlesOnTheRevertedContent(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("summary", "sum") })
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`note`)))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("region swapped under a focused input: %q", got)
	}
	// The change is undone while the edit still holds the region.
	n = f.syncCount()
	f.set("42", "priority", "high", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(300 * time.Millisecond)
	chromedptest.MustDo(t, a, chromedp.Click(chromedp.ID(`ready`)))
	time.Sleep(500 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("after the edit ended the region shows %q, want the reverted urgent: 0", got)
	}
}

// fieldPage is record 42's priority and one write trigger, following
// issues through a feed and with no region: the writing page gets no
// bump for its own write.
func fieldPage(f *fakeLive) string {
	return f.feed(issues, "", "t.bumps") + `<p>` + f.field("42", "priority") + `</p>` + f.option("42", "priority", "urgent") + f.option("42", "priority", "low")
}

// openFields loads a page without regions and waits for its first sync.
func openFields(t *testing.T, f *fakeLive) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the first sync", func() bool { return f.syncCount() > 0 })
	until(t, ctx, `!!window.__gofastr?.loadedModules?.['live-write']`)
	return ctx
}

func TestLiveWriteWithoutAnAnswerRereads(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	f.mutHook = func(int, mutReq) (chan struct{}, int) { return nil, statusAbort }
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { m := f.mutations(); return len(m) > 0 && m[0].Status == statusAbort })
	until(t, a, toasted("Could not save that change."))
	// It committed but no answer came: the reread, or the sync its bump
	// starts, shows it. The error stays, since nothing tells the page
	// that v4 is this write's commit and not another session's.
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === 'error'`)
}

// The same write, but the page reads the committed version while the
// write still waits for its answer: the field ends as it would had the
// reread brought that version, its error kept the same way.
func TestLiveWriteWithoutAnAnswerSeenBySyncFirst(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	gate := make(chan struct{})
	f.mutHook = func(int, mutReq) (chan struct{}, int) { return nil, statusAbort }
	f.ackHook = func(int) chan struct{} { return gate }
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	// The commit's bump makes the page sync v4 while the write is pending.
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === 'pending'`)
	close(gate)
	waitFor(t, "the write", func() bool { m := f.mutations(); return len(m) > 0 && m[0].Status == statusAbort })
	until(t, a, toasted("Could not save that change."))
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === 'error'`)
}

// A write answered with a 5xx did not commit here, and another session
// then changes the field: the page shows that change, and the write's
// error stays, whether the change arrived after the failure or while the
// write was in flight. Nothing that arrives names the write's commit, so
// no version past the base clears it.
func TestLiveLostWriteKeepsItsErrorOnAnotherSessionsChange(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{"after the failure": false, "while in flight": true} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, fieldPage)
			gate := make(chan struct{})
			f.mutHook = func(int, mutReq) (chan struct{}, int) {
				if during {
					return gate, 500
				}
				return nil, 500
			}
			a := openFields(t, f)
			chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
			if during {
				waitFor(t, "the write", func() bool { return len(f.mutations()) > 0 })
				f.set("42", "priority", "low", true)
				until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === 'pending'`)
				close(gate)
			}
			until(t, a, toasted("refused"))
			if !during {
				f.set("42", "priority", "low", true)
			}
			until(t, a, texts("42", "priority")+` === 'low' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === 'error'`)
		})
	}
}

func TestLiveAckWithoutTheRecordRereads(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	f.bare = true
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === null`)
}

// A write that leaves the version where it was still shows its value.
func TestLiveAckAtTheSameVersionApplies(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	f.keep = true
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { m := f.mutations(); return len(m) == 1 && m[0].Status == 200 })
	until(t, a, attr("42", "priority", "data-state")+` === null`)
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, a, texts("42", "priority")); got != "urgent" {
		t.Fatalf("after an ack at the same version the field shows %q, want urgent", got)
	}
}

// A sync that brings this page's own write before its answer does is
// not another session's change: the waiting write goes on the new
// version and succeeds.
func TestLiveOwnWriteSeenBySyncFirstIsNotRemote(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.ackHook = func(i int) chan struct{} {
		if i == 0 {
			return gate
		}
		return nil
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")))
	// The write committed and marked this page's region; its sync reads v4.
	until(t, a, attr("42", "priority", "data-cui-live-version")+` === 'v4'`)
	close(gate)
	waitFor(t, "the waiting write", func() bool { m := f.mutations(); return len(m) == 2 && m[1].Status != 0 })
	if m := f.mutations(); m[1].V != "v4" || m[1].Status != 200 {
		t.Fatalf("waiting write = %+v, want it on v4, this page's own write, and accepted", m[1])
	}
	until(t, a, texts("42", "priority")+` === 'urgent,urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v5'`)
}

func TestLiveAckKeepsAnotherSessionsChangeApart(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	// Between the first write's commit and its answer, another session
	// sets the field; this page hears of it only through cur.
	f.mutAfter = func(i int) {
		if i == 0 {
			f.setLocked("42", "priority", "medium", false)
		}
	}
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")))
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	close(gate)
	waitFor(t, "the waiting write", func() bool { m := f.mutations(); return len(m) == 2 && m[1].Status != 0 })
	m := f.mutations()
	if m[0].Status != 200 || m[1].V != "v3" || m[1].Status != 409 {
		t.Fatalf("writes = %+v: the waiting write was clicked before the other session's change, so it keeps its base v3 and conflicts", m)
	}
	until(t, a, texts("42", "priority")+` === 'medium,medium' && `+attr("42", "priority", "data-cui-live-version")+` === 'v5'`)
}

// js is s as a JavaScript string literal.
func js(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// A region swap waits while a drag is under way and the region holds a
// sortable list, an empty one included; a pointer drag that loses its
// capture, or a key that drops a grabbed row, lets it in.
func TestLiveSortableDropsLetAWaitingRegionIn(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').insertAdjacentHTML('beforeend', '<ol data-hui-sortable></ol>');
document.querySelector('main').insertAdjacentHTML('beforeend', '<ol data-hui-sortable><li data-hui-sortable-item id="card" class="is-dragging">card</li></ol>')`))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(400 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 0" {
		t.Fatalf("a region holding an empty sortable list swapped during a drag: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('card').classList.remove('is-dragging'); document.dispatchEvent(new PointerEvent('lostpointercapture'))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)

	// A keyboard grab ends with Space and no focus change.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('list').insertAdjacentHTML('beforeend', '<ol data-hui-sortable></ol>'); document.getElementById('card').classList.add('is-grabbed')`))
	n = f.syncCount()
	f.set("43", "priority", "urgent", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	time.Sleep(400 * time.Millisecond)
	if got := eval[string](t, a, `document.getElementById('sum').textContent`); got != "urgent: 1" {
		t.Fatalf("region swapped while a row was grabbed: %q", got)
	}
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('card').classList.remove('is-grabbed'); document.dispatchEvent(new KeyboardEvent('keyup', {key: ' '}))`))
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 2'`)
}

// A page that replaced a full set of regions syncs its new one: the
// regions that left take no slot.
func TestLiveNewRegionAfterAFullSetLeavesSyncs(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		b := `<div id="old">`
		for i := range 256 {
			b += f.region(fmt.Sprintf("count%d", i), fmt.Sprintf("count-%d", i))
		}
		return b + `</div>`
	})
	a := open(t, f)
	f.mu.Lock()
	fresh := f.region("fresh", "count-new")
	f.mu.Unlock()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](`document.getElementById('old').remove(); document.querySelector('main').insertAdjacentHTML('afterbegin', `+js(fresh)+`)`))
	n := f.syncCount()
	f.set("42", "priority", "urgent", true)
	waitFor(t, "the sync for the new region", func() bool {
		return syncWhere(f, n, func(s syncReq) bool { return len(s.Regions) == 1 && s.Regions[0].D == "count-new" }) >= 0
	})
}

// A lone region the server refuses stays as rendered and syncs again
// when its address moves.
func TestLiveRefusedLoneRegionStaysAndSyncsAgain(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("a", "count-a") })
	a := open(t, f)
	f.mu.Lock()
	f.refuse = func(req syncReq) bool { return len(req.Regions) > 0 }
	f.mu.Unlock()
	n := f.syncCount()
	f.remove("43")
	waitFor(t, "the refused sync", func() bool {
		return syncWhere(f, n, func(s syncReq) bool { return len(s.Regions) == 1 }) >= 0
	})
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, a, `document.querySelector('#a .count').textContent`); got != "2" {
		t.Fatalf("the refused region shows %q, want it as rendered", got)
	}
	f.mu.Lock()
	f.refuse = nil
	f.mu.Unlock()
	f.set("42", "priority", "low", true)
	until(t, a, `document.querySelector('#a .count').textContent === '1'`)
}

// syncWhere is the index of the first sync from index from on that ok
// accepts, or -1.
func syncWhere(f *fakeLive, from int, ok func(syncReq) bool) int {
	for i := from; i < f.syncCount(); i++ {
		if ok(f.syncAt(i)) {
			return i
		}
	}
	return -1
}

func TestLiveRecordsPerSyncAreBoundedAcrossEntities(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(*fakeLive) string {
		b := ""
		for e := range 5 {
			for i := range 256 {
				b += fmt.Sprintf(`<span data-cui-live-field="e%d.priority" data-cui-live-id="r%d" data-cui-live-version="v1">x</span>`, e, i)
			}
		}
		return b + `<section data-cui-live="count-a" data-cui-live-tag="x" data-cui-live-ch="issues"></section>`
	})
	open(t, f)
	total := 0
	for _, ids := range f.syncAt(0).Recs {
		total += len(ids)
	}
	if total != 1024 {
		t.Fatalf("first sync held %d records, want 1024 across entities", total)
	}
}

func TestLiveTriggerStatesFollowTheirOwnWrites(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	gates := map[int]chan struct{}{0: make(chan struct{}), 1: make(chan struct{})}
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) { return gates[i], 0 }
	a := openFields(t, f)
	// low, then urgent, then low again: the second low replaces urgent.
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")+`; `+click("priority-42-urgent")+`; `+click("priority-42-low")))
	waitFor(t, "the first write", func() bool { return len(f.mutations()) == 1 })
	close(gates[0])
	waitFor(t, "the second write", func() bool { return len(f.mutations()) == 2 })
	if got := eval[string](t, a, `document.getElementById('priority-42-low').getAttribute('data-state')`); got != "pending" {
		t.Fatalf("a trigger whose second write is in flight shows %q, want pending", got)
	}
	close(gates[1])
	until(t, a, `document.getElementById('priority-42-low').getAttribute('data-state') === null`)
}

func TestLiveSuccessClearsASiblingTriggersError(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return nil, 422
		}
		return nil, 0
	}
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")))
	until(t, a, `document.getElementById('priority-42-low').getAttribute('data-state') === 'error'`)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-state")+` === null`)
	if got := eval[bool](t, a, `[...document.querySelectorAll('[data-cui-live-m]')].some(b => b.getAttribute('data-state') === 'error')`); got {
		t.Fatal("a trigger kept its error after a newer write to the same field succeeded")
	}
}

// A write clicked while another is in flight, after a sync brought
// another session's change the page still hides behind the first
// write's prediction, keeps the version the page showed: it conflicts
// rather than overwrite a change nobody saw.
func TestLiveWriteClickedDuringAFlightKeepsTheShownBase(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	gate := make(chan struct{})
	f.mutHook = func(i int, _ mutReq) (chan struct{}, int) {
		if i == 0 {
			return gate, 0
		}
		return nil, 0
	}
	a := openFields(t, f)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the held write", func() bool { return len(f.mutations()) == 1 })
	f.set("42", "priority", "medium", true)
	until(t, a, `window.__gofastr._liveW.recs.get('issues#42').v === 'v4' && `+texts("42", "priority")+` === 'urgent'`)
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-low")))
	close(gate)
	waitFor(t, "the second write", func() bool { m := f.mutations(); return len(m) == 2 && m[1].Status != 0 })
	if m := f.mutations()[1]; m.V != "v3" || m.Status != 409 {
		t.Fatalf("second write = %+v, want the shown base v3 and a 409", m)
	}
	until(t, a, texts("42", "priority")+` === 'medium'`)
}

// An ack at an unordered version, while a sync that read the record
// before the write was in flight, rereads: that sync's answer lands
// after the ack and, unordered, looks newer.
func TestLiveUnorderedAckRereadsAfterASyncBesideIt(t *testing.T) {
	t.Parallel()
	f := hashFake(t, fieldPage)
	a := openFields(t, f)
	gate := make(chan struct{})
	f.mu.Lock()
	n := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i >= n {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	// Another session changes the record; a sync that reads it after the
	// change is held until the write below has its answer.
	f.set("42", "status", "done", true)
	m := f.syncCount()
	waitFor(t, "a sync after the change", func() bool { return f.syncCount() > m })
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-state")+` === null`)
	close(gate)
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-cui-live-version")+` === '`+f.ver(5)+`' && window.__gofastr._liveW.recs.get('issues#42').s.get('priority').v === '`+f.ver(5)+`'`)
}

// An ack with the record as it reads now but no version of its own
// shows that record at once; the reread it starts only confirms it.
func TestLiveAckWithCurAndNoOwnVersionShowsCur(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	f.noOwn = true
	a := openFields(t, f)
	gate := make(chan struct{})
	f.mu.Lock()
	n := len(f.syncs)
	f.syncHook = func(i int) chan struct{} {
		if i >= n {
			return gate
		}
		return nil
	}
	f.mu.Unlock()
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](click("priority-42-urgent")))
	waitFor(t, "the write", func() bool { m := f.mutations(); return len(m) == 1 && m[0].Status == 200 })
	until(t, a, texts("42", "priority")+` === 'urgent' && `+attr("42", "priority", "data-cui-live-version")+` === 'v4' && `+attr("42", "priority", "data-state")+` === null`)
	waitFor(t, "the reread", func() bool { return f.syncCount() > n })
	close(gate)
}

// A region swap gives focus back to a sortable row's grip, found by the
// row's key, and to a write trigger, found by what it writes; neither
// has an id.
func TestLiveRegionSwapKeepsFocusOnGripsAndTriggers(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string { return f.region("s", "sort") })
	a := open(t, f)
	grip := `document.querySelector('#s [data-hui-sort-key="43"] [data-hui-sortable-grip]')`
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](grip+`.focus()`))
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.querySelector('#s li').textContent.includes('urgent')`)
	if !eval[bool](t, a, `document.activeElement === `+grip) {
		t.Fatalf("focus after the swap is on %s, want row 43's grip", eval[string](t, a, `document.activeElement.outerHTML.slice(0, 80)`))
	}
	trigger := `document.querySelector('#s [data-cui-live-m][data-cui-live-value="urgent"]')`
	chromedptest.MustDo(t, a, chromedp.Evaluate[chromedp.Void](trigger+`.focus()`))
	f.set("42", "priority", "low", true)
	until(t, a, `document.querySelector('#s li').textContent.includes('low')`)
	if !eval[bool](t, a, `document.activeElement === `+trigger) {
		t.Fatalf("focus after the swap is on %s, want the urgent trigger", eval[string](t, a, `document.activeElement.outerHTML.slice(0, 80)`))
	}
}

// staleOf reports the list region's data-cui-live-stale and the page's
// liveStatus as one string, for polling.
const staleOf = `[document.getElementById('list').hasAttribute('data-cui-live-stale'), window.__gofastr.liveStatus.stale, window.__gofastr.liveStatus.addresses.join(), window.__gofastr.liveStatus.syncFailing, window.__gofastr._staleEvents || 0].join()`

const countStaleEvents = `document.addEventListener('gofastr:live-status', () => { window.__gofastr._staleEvents = (window.__gofastr._staleEvents || 0) + 1 })`

// A stale frame marks the regions following the addresses it names and
// publishes them on liveStatus; fresh clears both. Each change fires
// gofastr:live-status once.
func TestLiveStaleFrameMarksTheRegion(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	addr := regionAddr("list")
	eval[any](t, a, countStaleEvents)
	until(t, a, staleOf+` === 'false,false,,false,0'`)
	f.mu.Lock()
	f.live("", map[string]any{"stale": []string{addr}})
	f.mu.Unlock()
	until(t, a, staleOf+` === 'true,true,`+addr+`,false,1'`)
	f.mu.Lock()
	f.live("", map[string]any{"fresh": 1})
	f.mu.Unlock()
	until(t, a, staleOf+` === 'false,false,,false,2'`)
}

// A sync that fails marks the regions it carried and sets syncFailing;
// the next sync that gets an answer clears them, and the region shows
// the change it was waiting for.
func TestLiveFailedSyncMarksTheRegionUntilOneAnswers(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	failing := true
	f.status = func(syncReq) int {
		if failing {
			return 500
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale') && window.__gofastr.liveStatus.syncFailing && window.__gofastr.liveStatus.stale`)
	f.mu.Lock()
	failing = false
	f.mu.Unlock()
	until(t, a, `!document.getElementById('list').hasAttribute('data-cui-live-stale') && !window.__gofastr.liveStatus.stale && document.getElementById('sum').textContent === 'urgent: 1'`)
}

// A sync the server refuses for good (a 4xx other than 429, or a
// redirect) is not retried, but what it carried is still stale.
func TestLiveTerminalSyncFailureMarksTheRegion(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale') && window.__gofastr.liveStatus.syncFailing`)
}

// A clear of a region whose sync failed settles it: the emptied region
// is no longer stale, and once no failed work is left syncFailing goes
// false.
func TestLiveClearSettlesAFailedSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.status = func(r syncReq) int {
		if len(r.Regions) > 0 {
			return 500
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale') && window.__gofastr.liveStatus.syncFailing`)
	f.clearAddr(regionAddr("list"))
	until(t, a, `!document.getElementById('list').hasAttribute('data-cui-live-stale') && !window.__gofastr.liveStatus.syncFailing`)
}

func TestLiveClearSettlesAFailedValue(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("list", "count-x") + f.feed("doc/1", "title", "s.title")
	})
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "old"}}
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.bump("doc/1")
	until(t, a, `window.__gofastr.liveStatus.syncFailing && window.__gofastr.getSignal('s.title') === 'old'`)
	f.clearAddr("doc/1")
	until(t, a, `window.__gofastr.getSignal('s.title') === null`)
	if eval[bool](t, a, `window.__gofastr.liveStatus.stale`) {
		t.Fatal("the cleared feed still counts as stale")
	}
}

// A region that comes in while the address it follows is stale, as a
// delayed region swap brings it, carries data-cui-live-stale at once.
func TestLiveRegionAddedWhileStaleIsMarked(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	f.live("", map[string]any{"stale": []string{regionAddr("list")}})
	f.mu.Unlock()
	until(t, a, `document.getElementById('list').hasAttribute('data-cui-live-stale')`)
	eval[any](t, a, `(() => {
		const c = document.getElementById('list').cloneNode(true);
		c.id = 'list2';
		c.removeAttribute('data-cui-live-stale');
		document.body.append(c);
		window.__gofastr._moduleScanners.live(c, () => true);
	})()`)
	until(t, a, `document.getElementById('list2').hasAttribute('data-cui-live-stale')`)
}

// syncFailingOf is the list region's stale mark and syncFailing, for polling.
const syncFailingOf = `[document.getElementById('list').hasAttribute('data-cui-live-stale'), window.__gofastr.liveStatus.syncFailing].join()`

// holdSyncPair holds the next answer and the one after it separately.
// Callers hold f.mu. The fake releases both on shutdown.
func (f *fakeLive) holdSyncPair() (int, chan struct{}, chan struct{}) {
	n := len(f.syncs)
	first, next := make(chan struct{}), make(chan struct{})
	f.syncHook = func(i int) chan struct{} {
		if i == n {
			return first
		}
		if i == n+1 {
			return next
		}
		return nil
	}
	return n, first, next
}

// An answer a new stream made moot settles nothing: the regions and
// records whose sync failed stay stale until the new stream's read
// answers.
func TestLiveDiscardedSyncKeepsTheFailure(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	failing := true
	f.status = func(syncReq) int {
		if failing {
			return 500
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, syncFailingOf+` === 'true,true'`)
	f.mu.Lock()
	failing = false
	held, first, rest := f.holdSyncPair()
	f.mu.Unlock()
	t.Cleanup(func() { close(rest) })
	waitFor(t, "the retry", func() bool { return f.syncCount() > held })
	eval[any](t, a, `window.oldStream = window.__gofastr._liveW.rd()`)
	f.mu.Lock()
	f.live("", map[string]any{"ready": 1}) // a new stream: the held answer is moot
	f.mu.Unlock()
	until(t, a, `window.__gofastr._liveW.rd() > window.oldStream`)
	close(first)
	waitFor(t, "the new stream's read", func() bool { return f.syncCount() > held+1 })
	if got := eval[string](t, a, syncFailingOf); got != "true,true" {
		t.Fatalf("after a moot answer the page shows %s, want the failure kept", got)
	}
}

func TestLiveReplacedStreamCannotFailAChannelFreeRegion(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return f.region("other", "count-y") + `<section id="list" data-cui-live="count-x"></section>`
	})
	a := open(t, f)
	settled(t, f)
	eval[any](t, a, `window.oldStream = window.__gofastr._liveW.rd()`)
	f.mu.Lock()
	held, first, next := f.holdSyncPair()
	f.status = func(syncReq) int { return 500 }
	f.live("", map[string]any{"r": 1})
	f.mu.Unlock()
	waitFor(t, "the old stream's read", func() bool { return f.syncCount() > held })
	f.mu.Lock()
	f.status = nil
	f.live("", map[string]any{"ready": 1})
	f.mu.Unlock()
	until(t, a, `window.__gofastr._liveW.rd() > window.oldStream`)
	close(first)
	waitFor(t, "the new stream's read", func() bool { return f.syncCount() > held+1 })
	if got := eval[string](t, a, syncFailingOf); got != "false,false" {
		t.Fatalf("a replaced stream marked a channel-free region as failing: %s", got)
	}
	if got := len(f.syncAt(held + 1).Regions); got != 2 {
		t.Fatalf("a replaced stream shrank the new read to %d regions, want 2", got)
	}
	close(next)
}

func TestLiveRecordFailureSurvivesClearDuringRetry(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return fieldPage(f) + f.region("card", "card-43")
	})
	a := open(t, f)
	settled(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	f.mu.Lock()
	f.status = nil
	held, first, next := f.holdSyncPair()
	f.mu.Unlock()
	f.bump(issues, tag("42"))
	waitFor(t, "record 42's retry", func() bool { return f.syncCount() > held })
	f.clearAddr("card/43")
	until(t, a, `!document.getElementById('card').childElementCount`)
	close(first)
	waitFor(t, "the read after the clear", func() bool { return f.syncCount() > held+1 })
	if !eval[bool](t, a, `window.__gofastr.liveStatus.syncFailing && `+texts("42", "priority")+` === 'high'`) {
		t.Fatal("the discarded answer settled record 42 before the reread")
	}
	close(next)
	until(t, a, `!window.__gofastr.liveStatus.syncFailing && `+texts("42", "priority")+` === 'urgent'`)
}

func TestLiveRemovingLastFailedFieldSettlesWithoutAnotherSync(t *testing.T) {
	t.Parallel()
	f := newFake(t, fieldPage)
	a := openFields(t, f)
	settled(t, f)
	f.mu.Lock()
	f.status = func(syncReq) int { return 403 }
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	n := f.syncCount()
	eval[any](t, a, countStaleEvents+`; document.querySelector('.fld').remove()`)
	until(t, a, `!window.__gofastr.liveStatus.stale && window.__gofastr._staleEvents === 1`)
	if got := f.syncCount(); got != n {
		t.Fatalf("the page took %d more syncs to forget the removed field", got-n)
	}
}

// A sync split by kind settles only the kind it carried: regions that
// answer leave syncFailing set while failed records still wait.
func TestLiveSplitSyncKeepsAnotherKindFailing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	f.mu.Lock()
	tries := 0
	f.status = func(r syncReq) int {
		if len(r.Recs) > 0 && tries == 0 {
			tries++
			return 503 // split the sync by kind
		}
		return 0
	}
	f.syncHook = func(i int) chan struct{} {
		f.mu.Lock()
		defer f.mu.Unlock()
		if tries > 0 && len(f.syncs[i].Recs) > 0 && len(f.syncs[i].Regions) == 0 {
			return never // the records, alone, wait
		}
		return nil
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
	if got := eval[string](t, a, syncFailingOf); got != "false,true" {
		t.Fatalf("after the regions answered alone the page shows %s, want the records still failing", got)
	}
}

// A sync refused after a clear emptied its region does not mark that
// region again: the clear settled it.
func TestLiveFailureAfterAClearMarksNothing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	gate, arrived := make(chan struct{}), make(chan struct{}, 4)
	f.mu.Lock()
	held := len(f.syncs)
	f.status = func(syncReq) int { return 403 }
	f.syncHook = func(i int) chan struct{} {
		if i != held {
			return nil
		}
		arrived <- struct{}{}
		return gate
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	<-arrived
	f.clearAddr(regionAddr("list"))
	until(t, a, `document.getElementById('list').children.length === 0 || document.getElementById('list').textContent.trim() === ''`)
	close(gate)
	// The refused answer has landed once record 42, which no clear
	// touched, counts as failing.
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	if got := eval[string](t, a, `String(document.getElementById('list').hasAttribute('data-cui-live-stale'))`); got != "false" {
		t.Fatal("a refusal after the clear marked the emptied region stale")
	}
}

// A record whose sync was refused for good stays failing until a sync
// reads it: a later sync of another record leaves syncFailing set.
func TestLiveRefusedRecordStaysFailing(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	refuse := true
	f.status = func(r syncReq) int {
		if refuse && len(r.Recs) > 0 {
			return 403
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	f.mu.Lock()
	refuse = false
	f.mu.Unlock()
	f.set("43", "status", "done", true)
	until(t, a, `document.getElementById('aside').textContent.includes('done')`)
	if got := eval[bool](t, a, `window.__gofastr.liveStatus.syncFailing`); !got {
		t.Fatal("a sync of record 43 cleared the failure of record 42, which no sync read")
	}
}

// A failed record that leaves the page stops counting: once the regions
// sync again without it, syncFailing goes false though no sync read it.
func TestLiveDepartedFailureStopsCounting(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	f.mu.Lock()
	refuse := true
	f.status = func(syncReq) int {
		if refuse {
			return 403
		}
		return 0
	}
	f.mu.Unlock()
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__gofastr.liveStatus.syncFailing`)
	eval[any](t, a, `document.getElementById('aside').remove()`)
	f.mu.Lock()
	refuse = false
	delete(f.recs, "42") // the list drops its row: record 42 leaves the page
	f.mu.Unlock()
	f.set("43", "status", "done", true)
	until(t, a, `!document.getElementById('row-42')`)
	until(t, a, `!window.__gofastr.liveStatus.syncFailing && !document.getElementById('list').hasAttribute('data-cui-live-stale')`)
}

func sayPage(f *fakeLive) string {
	return `<div id="cui-route-announce" role="status" aria-live="polite"></div>` + f.region("say", "say")
}

func feedsPage(f *fakeLive) string {
	return f.region("feeds", "feeds") + `<div id="slot"></div>` +
		`<div id="raw" data-cui-signal="bench.title" data-cui-signal-mode="html"></div>` +
		`<div id="out" data-cui-signal="bench.preview" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="bench.title"></div>`
}

func nestPage(f *fakeLive) string {
	return f.region("nest", "nest") + `<i data-cui-live-ch="doc/1"></i>` + f.feed("doc/2", "title", "bench.other")
}

func (f *fakeLive) holdSync(i int) (release func()) {
	gate := make(chan struct{})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncHook = func(n int) chan struct{} {
		if n == i {
			return gate
		}
		return nil
	}
	return func() { close(gate) }
}

func (f *fakeLive) addRec() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.recs["44"] = &fakeRec{id: "44", v: 3, f: map[string]string{"priority": "low", "status": "open"}, changed: map[string]int{}}
	f.order = append(f.order, "44")
	f.vals["doc/1"] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
}

func hear(t *testing.T, c context.Context, entries ...map[string]any) {
	t.Helper()
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`window.__heard = 0; `+echo(frame(entries...))+`.then(() => { window.__heard = 1; }); true`))
	until(t, c, `window.__heard === 1`)
}

func urgent(t *testing.T, c context.Context, f *fakeLive, id string) {
	t.Helper()
	f.set(id, "priority", "urgent", false)
	hear(t, c, entry(issues, "u"+id, []string{tag(id)}))
}

func TestLiveRegionWaitsForAnOpenConfirm(t *testing.T) {
	t.Parallel()
	f := newFake(t, listPage)
	a := open(t, f)
	eval[any](t, a, `(() => {
		document.body.insertAdjacentHTML('beforeend', '<template data-cui-confirm-dialog><dialog><p data-cui-confirm-part="message"></p><button type="button" data-cui-confirm-part="cancel">No</button><button type="button" data-cui-confirm-part="accept">Yes</button></dialog></template>');
		document.getElementById('list').insertAdjacentHTML('beforeend', '<form id="ask" method="post" action="/done" data-cui-confirm="Sure?"><button id="go">Go</button></form>');
		window.__sent = window.__taken = 0;
		const L = window.__gofastr._liveW, take = L.take;
		L.take = async (d, ...rest) => { await take(d, ...rest); if (Object.keys(d.regions || {}).length) window.__taken++; };
		document.addEventListener('submit', (e) => { if (!e.defaultPrevented && document.contains(e.target)) { window.__sent++; } e.preventDefault(); });
	})()`)
	for _, answer := range []string{"cancel", "accept"} {
		eval[any](t, a, `document.getElementById('go').click()`)
		until(t, a, `!!document.querySelector('body > dialog[open]')`)
		before := eval[int](t, a, `window.__taken`)
		f.set("42", "priority", map[string]string{"cancel": "low", "accept": "urgent"}[answer], true)
		until(t, a, fmt.Sprintf(`window.__taken > %d`, before))
		if !eval[bool](t, a, `!!document.getElementById('ask')`) {
			t.Fatalf("%s: region redrawn behind dialog", answer)
		}
		eval[any](t, a, `document.querySelector('body > dialog [data-cui-confirm-part="`+answer+`"]').click()`)
		if answer == "cancel" {
			until(t, a, `!document.getElementById('ask')`)
			eval[any](t, a, `document.getElementById('list').insertAdjacentHTML('beforeend', '<form id="ask" method="post" action="/done" data-cui-confirm="Sure?"><button id="go">Go</button></form>')`)
		}
	}
	until(t, a, `window.__sent === 1`)
	until(t, a, `document.getElementById('sum').textContent === 'urgent: 1'`)
}

func TestLiveRegionInAFormWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	f := newFake(t, func(f *fakeLive) string {
		return `<form id="book" method="post" action="/save" data-cui-spa>` + f.region("list", "list") + `<button id="go">Go</button></form>`
	})
	a := open(t, f)
	eval[any](t, a, `(() => {
		window.__results = []; window.__gofastr_transport = (u, init) => String(u).endsWith('/save') ? new Promise((r) => { window.__answer = r; }) : fetch(u, init);
		document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));
		document.getElementById('list').insertAdjacentHTML('beforeend', '<select id="slot" name="slot"><option>nine</option></select>');
		window.__taken = 0;
		const L = window.__gofastr._liveW, take = L.take;
		L.take = async (d, ...rest) => { await take(d, ...rest); if (Object.keys(d.regions || {}).length) window.__taken++; };
		document.getElementById('go').click();
	})()`)
	until(t, a, `!!window.__answer`)
	f.set("42", "priority", "urgent", true)
	until(t, a, `window.__taken > 0`)
	if !eval[bool](t, a, `!!document.getElementById('slot')`) {
		t.Fatal("region redrawn while form being sent")
	}
	eval[any](t, a, `(() => {
		const r = new Response('', { status: 200 });
		Object.defineProperties(r, { redirected: { value: true }, url: { value: location.origin + location.pathname + '#saved' } });
		window.__answer(r);
	})()`)
	until(t, a, `location.hash === '#saved' && window.__results.join() === 'true'`)
	if !eval[bool](t, a, `!!document.getElementById('slot')`) {
		t.Error("region redrawn while navigating to answer")
	}
	until(t, a, `!document.getElementById('slot')`)
}

func TestLiveFeedBroughtBySwapIsText(t *testing.T) {
	t.Parallel()
	for name, viaRegion := range map[string]bool{"region swap": true, "other swap": false} {
		t.Run(name, func(t *testing.T) { feedBySwapIsText(t, viaRegion) })
	}
}

func feedBySwapIsText(t *testing.T, viaRegion bool) {
	f := newFake(t, feedsPage)
	addr := "doc/2"
	if viaRegion {
		addr = "doc/1"
		gate := make(chan struct{})
		f.moduleHook = func(name string) chan struct{} {
			if name == "live-value" {
				return gate
			}
			return nil
		}
	}
	c := open(t, f)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`(window.__gofastr._reducers ||= {}).echo = (v) => v['bench.title'] == null ? '' : String(v['bench.title']); true`))
	f.mu.Lock()
	f.vals[addr] = &fakeVal{rev: 1, obj: map[string]any{"title": "one"}}
	feed := f.feed(addr, "title", "bench.title")
	f.mu.Unlock()
	if viaRegion {
		f.bump(issues)
		until(t, c, `!!document.querySelector('#feeds template[data-cui-live-feed]')`)
	} else {
		chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.getElementById('slot').insertAdjacentHTML('beforeend', `+js(feed)+`); true`))
		until(t, c, `window.__gofastr.getSignal('bench.title') === 'one'`)
	}
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('bench.title', '<img id="evil" src="y">'); true`))
	until(t, c, `document.getElementById('out').textContent !== '' || document.getElementById('out').childElementCount > 0`)
	if eval[bool](t, c, `!!document.getElementById('evil')`) {
		t.Fatalf("fed value reached html binding as markup: raw=%q out=%q",
			eval[string](t, c, `document.getElementById('raw').innerHTML`), eval[string](t, c, `document.getElementById('out').innerHTML`))
	}
}

func TestLiveQuietValueBumpRereadsWithoutCounting(t *testing.T) {
	t.Parallel()
	f, c := openValues(t)
	n := f.syncCount()
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	f.live("doc/1", map[string]any{"b": []any{map[string]any{"k": "doc/1", "x": "p2", "r": []string{}, "q": 1}}})
	f.mu.Unlock()
	until(t, c, `window.__gofastr.getSignal('bench.title') === 'two'`)
	if f.syncCount() == n {
		t.Fatal("quiet bump applied without read")
	}
	if got := eval[int](t, c, `window.__gofastr.getSignal('bench.n') || 0`); got != 0 {
		t.Fatalf("quiet bump moved bump counter to %d, want 0", got)
	}
	f.bump("doc/1")
	until(t, c, `window.__gofastr.getSignal('bench.n') === 1`)
}

func TestLiveSwapSpeaksWhatChanged(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	const spoken = `document.getElementById('cui-route-announce').textContent`
	if got := eval[string](t, c, spoken); got != "" {
		t.Fatalf("page speaks before change: %q", got)
	}
	f.set("42", "priority", "urgent", true)
	until(t, c, spoken+` === '1 urgent'`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](spoken+` = ''`))
	n := f.syncCount()
	f.set("43", "status", "done", true)
	waitFor(t, "the sync", func() bool { return f.syncCount() > n })
	settled(t, f)
	time.Sleep(150 * time.Millisecond)
	if got := eval[string](t, c, spoken); got != "" {
		t.Fatalf("swap without news spoke %q", got)
	}
}

func TestLiveHeldRegionSaysSo(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	if !eval[bool](t, c, `document.getElementById('held').hidden`) {
		t.Fatal("region says it waits with nothing waiting")
	}
	f.set("42", "priority", "urgent", true)
	until(t, c, `!document.getElementById('held').hidden && document.getElementById('held').textContent === '1 urgent waits.'`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`))
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1' && document.getElementById('held').hidden`)
}

func TestLiveResetFormLetsItsRegionIn(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	f.set("42", "priority", "urgent", true)
	until(t, c, `!document.getElementById('held').hidden`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.getElementById('add').reset()`))
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1'`)
	f.set("43", "priority", "urgent", true)
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 2' && document.activeElement.id === 'note'`)
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`document.activeElement.value = 'x'; document.activeElement.dispatchEvent(new Event('input', {bubbles: true}))`))
	f.set("42", "priority", "low", true)
	until(t, c, `!document.getElementById('held').hidden`)
}

func TestLiveSwapKeepsTheReadersPlaceOnThePage(t *testing.T) {
	t.Parallel()
	f := newFake(t, sayPage)
	c := open(t, f)
	settled(t, f)
	const line = `[...document.querySelectorAll('p')].find((p) => p.textContent === 'Line 30')`
	chromedptest.MustDo(t, c, chromedp.Evaluate[chromedp.Void](`for (const p of document.querySelectorAll('p')) p.dataset.x = 1; `+line+`.scrollIntoView(); window.__top = `+line+`.getBoundingClientRect().top; true`))
	f.set("42", "priority", "urgent", true)
	until(t, c, `document.getElementById('sum').textContent === 'urgent: 1'`)
	if off := eval[float64](t, c, line+`.getBoundingClientRect().top - window.__top`); off > 2 || off < -2 {
		t.Errorf("line moved %v px", off)
	}
}

func TestLiveSwapReadsAgainWhatABumpPassed(t *testing.T) {
	t.Parallel()
	f := newFake(t, nestPage)
	c := open(t, f)
	until(t, c, `!!window.__gofastr.loadedModules['live-value']`)
	settled(t, f)
	release := f.holdSync(f.syncCount())
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the held sync", func() bool { return f.syncCount() > n })
	urgent(t, c, f, "42")
	urgent(t, c, f, "44")
	f.mu.Lock()
	f.vals["doc/1"] = &fakeVal{rev: 2, obj: map[string]any{"title": "two"}}
	f.mu.Unlock()
	hear(t, c, patch("doc/1", "p2", 1, 2, map[string]any{"title": "two"}))
	release()
	until(t, c, card("b42")+` === 'urgent'`)
	until(t, c, card("b44")+` === 'urgent'`)
	until(t, c, texts("44", "priority")+` === 'urgent'`)
	until(t, c, `window.__gofastr.getSignal('bench.title') === 'two'`)
	settled(t, f)
}

func TestLiveSwapHeldByAnEditReadsAgainWhatABumpPassed(t *testing.T) {
	t.Parallel()
	t.Run("few bumps", func(t *testing.T) { heldSwap(t, 0) })
	t.Run("past the bound", func(t *testing.T) { heldSwap(t, 5000) })
}

func heldSwap(t *testing.T, others int) {
	f := newFake(t, nestPage)
	c := open(t, f)
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`note`)))
	settled(t, f)
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the parent's sync", func() bool { return f.syncCount() > n })
	settled(t, f)
	urgent(t, c, f, "42")
	urgent(t, c, f, "44")
	until(t, c, card("b42")+` === 'urgent'`)
	if others > 0 {
		tags := make([]string, others)
		for i := range tags {
			tags[i] = "o" + strconv.Itoa(i)
		}
		f.bump(issues, tags...)
	}
	settled(t, f)
	if eval[bool](t, c, `!!document.getElementById('b44')`) {
		t.Fatal("region swapped under focused input")
	}
	chromedptest.MustDo(t, c, chromedp.Click(chromedp.ID(`ready`)))
	until(t, c, card("b44")+` === 'urgent'`)
	until(t, c, card("b42")+` === 'urgent'`)
	until(t, c, texts("44", "priority")+` === 'urgent'`)
}

func TestLiveSwapDoesNotBringBackWhatAClearEmptied(t *testing.T) {
	t.Parallel()
	f := newFake(t, nestPage)
	c := open(t, f)
	settled(t, f)
	release := f.holdSync(f.syncCount())
	n := f.syncCount()
	f.addRec()
	f.bump("nest")
	waitFor(t, "the held sync", func() bool { return f.syncCount() > n })
	f.clearAddr(issues)
	until(t, c, `document.getElementById('b42').childElementCount === 0`)
	release()
	until(t, c, `document.getElementById('b44')?.childElementCount === 0 && document.getElementById('b42').childElementCount === 0`)
}

const updated = `document.getElementById('sum')?.textContent === 'urgent: %d'`

// tabFake serves pages whose tabs may share a stream.
func tabFake(t *testing.T, body func(f *fakeLive) string) *fakeLive {
	f := newFake(t, body)
	f.tabs = "viewer1"
	return f
}

// tab opens the page in one more tab of ctx's browser, which notes the
// streams it opens.
func tab(t *testing.T, ctx context.Context, f *fakeLive) (context.Context, context.CancelFunc) {
	t.Helper()
	next, cancel := chromedp.NewContext(ctx)
	t.Cleanup(cancel)
	chromedptest.MustDo(t, next, chromedptest.Send(page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `window.streams = []; window.EventSource = class extends EventSource { constructor(u) { super(u); window.streams.push(this); } }`}))
	visit(t, next, f)
	return next, cancel
}

// openTabs opens the page in n tabs and returns the one holding their stream
// first. A later tab may hold it: it claims the stream when the holder takes
// more than 50 ms to answer, as on a busy machine.
func openTabs(t *testing.T, f *fakeLive, n int) []context.Context {
	t.Helper()
	root := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, root, chromedp.Navigate("about:blank"))
	tabs := make([]context.Context, n)
	for i := range tabs {
		tabs[i], _ = tab(t, root, f)
	}
	oneStream(t, f)
	i := slices.IndexFunc(tabs, func(ctx context.Context) bool {
		return eval[bool](t, ctx, `window.streams.some((s) => s.readyState !== EventSource.CLOSED)`)
	})
	if i < 0 {
		t.Fatal("no tab holds the stream")
	}
	tabs[0], tabs[i] = tabs[i], tabs[0]
	return tabs
}

// oneStream waits until a single stream is open, and stays so.
func oneStream(t *testing.T, f *fakeLive) {
	t.Helper()
	waitFor(t, "one open stream", func() bool { return f.openStreams() == 1 })
	time.Sleep(400 * time.Millisecond)
	if n := f.openStreams(); n != 1 {
		t.Fatalf("%d streams open, want 1", n)
	}
}

// Eight tabs are more than the six connections a browser opens to a host
// over HTTP/1.1. All of them stay live, on one.
func TestLiveTabsShareOneStream(t *testing.T) {
	f := tabFake(t, listPage)
	tabs := []context.Context{open(t, f)}
	for range 7 {
		next, _ := tab(t, tabs[0], f)
		tabs = append(tabs, next)
	}
	oneStream(t, f)
	f.set("42", "priority", "urgent", true)
	for i, ctx := range tabs {
		if err := chromedptest.Poll(ctx, fmt.Sprintf(updated, 1), 15*time.Second); err != nil {
			t.Fatalf("tab %d did not hear the change: %v", i, err)
		}
	}
}

// The tab holding the stream closes, and a change lands before another
// tab has taken over: the others still show it.
func TestLiveTabsOutliveTheOneHoldingTheStream(t *testing.T) {
	f := tabFake(t, listPage)
	tabs := openTabs(t, f, 3)
	holder, a, b := tabs[0], tabs[1], tabs[2]
	n := f.streams()
	if err := chromedp.Cancel(holder); err != nil {
		t.Fatal(err)
	}
	f.set("42", "priority", "urgent", true)
	// Sooner than a tab would find out by asking (every 10 seconds).
	if err := chromedptest.Poll(a, fmt.Sprintf(updated, 1), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	until(t, b, fmt.Sprintf(updated, 1))
	oneStream(t, f)
	if f.streams() == n {
		t.Fatal("no other tab opened a stream")
	}
	f.set("43", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 2))
	until(t, b, fmt.Sprintf(updated, 2))
}

// The tab holding the stream goes to another page. A browser may cut its
// stream just before it hides the page, and the others still take that for
// a hand-over, not for an outage.
func TestLiveTabsOutliveAHolderChangingPage(t *testing.T) {
	f := tabFake(t, listPage)
	tabs := openTabs(t, f, 2)
	holder, a := tabs[0], tabs[1]
	eval[any](t, a, `window.downs = 0; document.addEventListener('gofastr:sse-status', (e) => { if (!e.detail.connected) window.downs++; })`)
	n := f.streams()
	eval[any](t, holder, `for (const es of window.streams) es.dispatchEvent(new Event('error'));
		dispatchEvent(new PageTransitionEvent('pagehide')); location.href = '/other'`)
	waitFor(t, "a stream after the page change", func() bool { return f.streams() > n })
	oneStream(t, f)
	if n := eval[int](t, a, `window.downs`); n != 0 {
		t.Fatalf("the other tab reported %d outages", n)
	}
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	until(t, holder, fmt.Sprintf(updated, 1))
}

// A browser freezes tabs it thinks nobody needs. One that held the stream
// answers nothing, so a tab in sight takes over; woken, it gives way.
func TestLiveTabTakesOverFromAFrozenOne(t *testing.T) {
	f := tabFake(t, listPage)
	tabs := openTabs(t, f, 2)
	holder, a := tabs[0], tabs[1]
	n := f.streams()
	eval[any](t, holder, `setTimeout(() => { for (const end = Date.now() + 6000; Date.now() < end;); }, 50)`)
	time.Sleep(200 * time.Millisecond)
	eval[any](t, a, `document.dispatchEvent(new Event('visibilitychange'))`)
	waitFor(t, "a stream of the tab in sight", func() bool { return f.streams() > n })
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	until(t, holder, fmt.Sprintf(updated, 1))
	oneStream(t, f)
}

// A page the browser really froze still hears the channel, while its
// stream and its timers stand still. It gives the stream up as it freezes,
// or, when it had no word of that, answers no ping.
func TestLiveTabTakesOverFromOneTheBrowserFroze(t *testing.T) {
	for name, unaware := range map[string]bool{"told": false, "untold": true} {
		t.Run(name, func(t *testing.T) {
			f := tabFake(t, listPage)
			tabs := openTabs(t, f, 2)
			holder, a := tabs[0], tabs[1]
			n := f.streams()
			if unaware {
				eval[any](t, holder, `window.addEventListener('freeze', (e) => e.stopImmediatePropagation(), true)`)
			}
			lifecycle := func(s page.SetWebLifecycleStateState) {
				chromedptest.MustDo(t, holder, chromedptest.Send(page.SetWebLifecycleState, page.SetWebLifecycleStateParams{State: s}))
			}
			froze := time.Now()
			lifecycle(page.SetWebLifecycleStateStateFrozen)
			if unaware {
				eval[any](t, a, `document.dispatchEvent(new Event('visibilitychange'))`)
			}
			waitFor(t, "a stream of the tab in sight", func() bool { return f.streams() > n })
			if took := time.Since(froze); !unaware && took > 2*time.Second {
				t.Fatalf("the next tab took over after %v, so nobody told it", took)
			}
			f.set("42", "priority", "urgent", true)
			until(t, a, fmt.Sprintf(updated, 1))
			b, _ := tab(t, a, f)
			f.set("43", "priority", "urgent", true)
			until(t, a, fmt.Sprintf(updated, 2))
			until(t, b, fmt.Sprintf(updated, 2))
			lifecycle(page.SetWebLifecycleStateStateActive)
			// It reads once somebody looks at it.
			eval[any](t, holder, `Object.defineProperty(document, 'hidden', { configurable: true, get: () => false });
				document.dispatchEvent(new Event('visibilitychange'))`)
			until(t, holder, fmt.Sprintf(updated, 2))
			oneStream(t, f)
		})
	}
}

// A frozen tab with no other to take its stream asks for one as it wakes.
func TestLiveTabAloneAsksAgainAfterAFreeze(t *testing.T) {
	f := tabFake(t, listPage)
	a := open(t, f)
	oneStream(t, f)
	n := f.streams()
	lifecycle := func(s page.SetWebLifecycleStateState) {
		chromedptest.MustDo(t, a, chromedptest.Send(page.SetWebLifecycleState, page.SetWebLifecycleStateParams{State: s}))
	}
	lifecycle(page.SetWebLifecycleStateStateFrozen)
	time.Sleep(300 * time.Millisecond)
	f.set("42", "priority", "urgent", true)
	lifecycle(page.SetWebLifecycleStateStateActive)
	waitFor(t, "a stream after the freeze", func() bool { return f.streams() > n })
	// It reads once somebody looks at it.
	eval[any](t, a, `Object.defineProperty(document, 'hidden', { configurable: true, get: () => false });
		document.dispatchEvent(new Event('visibilitychange'))`)
	until(t, a, fmt.Sprintf(updated, 1))
	oneStream(t, f)
}

// A tab asks again for an address it was refused, and that request fails
// once: the tab hears of it and tries again.
func TestLiveTabTriesAgainAfterAFailedRequest(t *testing.T) {
	f := tabFake(t, listPage)
	f.deny = func(_, addr string) bool { return addr == issues }
	a := open(t, f)
	oneStream(t, f)
	f.mu.Lock()
	f.deny = nil
	f.busy = 1
	f.mu.Unlock()
	b, _ := chromedp.NewContext(a)
	chromedptest.MustDo(t, b, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitFor(t, "the refusal", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.busy == 0 })
	waitFor(t, "a stream that joins it", func() bool { return slices.Contains(f.joinedBy(f.streams()-1), issues) })
	f.set("42", "priority", "urgent", true)
	until(t, b, fmt.Sprintf(updated, 1))
	oneStream(t, f)
}

// Tabs that follow different addresses share a stream joining both, and
// each hears only of its own: its refusals, and its values.
func TestLiveTabsHearOnlyWhatTheyFollow(t *testing.T) {
	const mine, theirs = "chat:mine", "chat:theirs"
	f := tabFake(t, func(f *fakeLive) string { return f.feed(mine, "", "a.n") + f.region("list", "list") })
	f.vals[mine] = &fakeVal{rev: 1, obj: map[string]any{"text": "one"}}
	f.vals[theirs] = &fakeVal{rev: 1, obj: map[string]any{"text": "two"}}
	f.deny = func(_, addr string) bool { return addr == theirs }
	log := `window.heard = []; const L = window.__gofastr, was = L._live; L._live = (e, es) => { window.heard.push(e.data); was(e, es); };`
	a := open(t, f)
	eval[any](t, a, log)
	f.mu.Lock()
	f.body = func(f *fakeLive) string { return f.feed(theirs, "", "b.n") + f.region("list", "list") }
	f.mu.Unlock()
	tab(t, a, f)
	oneStream(t, f)
	waitFor(t, "a stream joining what both follow", func() bool {
		j := f.joinedBy(f.streams() - 1)
		return slices.Contains(j, mine) && slices.Contains(j, issues)
	})
	f.mu.Lock()
	f.deny = nil
	f.mu.Unlock()
	f.eachConn(func(c *fakeConn) {
		if !c.ended {
			c.send("live", `{"b":[{"k":"`+theirs+`","p":{"text":"secret"},"pv":"1","v":"2"},{"k":"`+issues+`"}],"stale":["`+theirs+`","`+mine+`"],"clear":["`+theirs+`"]}`, 0)
		}
	})
	until(t, a, `window.heard.some((d) => d.includes('"b"'))`)
	if got := eval[string](t, a, `window.heard.join('\n')`); strings.Contains(got, theirs) || strings.Contains(got, "secret") || strings.Contains(got, `"clear"`) || !strings.Contains(got, issues) || !strings.Contains(got, `"stale":["`+mine) {
		t.Fatalf("a tab heard what only the other follows:\n%s", got)
	}
}

// The browser's viewer changed since these tabs were rendered: none is
// fed by another's stream.
func TestLiveTabsPartWhenTheViewerMoved(t *testing.T) {
	f := tabFake(t, listPage)
	tabs := openTabs(t, f, 2)
	f.mu.Lock()
	f.moved = true
	for _, c := range f.conns {
		if !c.ended {
			close(c.done)
		}
	}
	f.mu.Unlock()
	waitFor(t, "a stream of each tab", func() bool { return f.openStreams() == 2 })
	f.set("42", "priority", "urgent", true)
	for _, ctx := range tabs {
		until(t, ctx, fmt.Sprintf(updated, 1))
	}
	// Asked of the tabs: Chrome keeps the connection of a stream a page
	// closed for up to five seconds, so the server counts it that long.
	for i, ctx := range tabs {
		if n := eval[int](t, ctx, `window.streams.filter((s) => s.readyState !== EventSource.CLOSED).length`); n != 1 {
			t.Errorf("tab %d has %d streams open, want one of its own", i, n)
		}
	}
}

// The page has learnt that its viewer is another, and its stream is about
// to change: what still arrives for the one before is not for it.
func TestLiveTabDropsFramesForTheViewerBefore(t *testing.T) {
	f := tabFake(t, listPage)
	a := open(t, f)
	b, _ := tab(t, a, f)
	oneStream(t, f)
	eval[any](t, b, `window.heard = []; const L = window.__gofastr, was = L._live; L._live = (e, es) => { window.heard.push(e.data); was(e, es); };
		const m = document.querySelector('meta[name="gofastr-sse"]'); m.content = m.content.replace('viewer1', 'viewer2')`)
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	time.Sleep(300 * time.Millisecond)
	if got := eval[string](t, b, `window.heard.join()`); got != "" {
		t.Fatalf("SECURITY: a tab of another viewer heard %s", got)
	}
}

// One stream joins 64 addresses. A tab whose own do not fit beside the
// others' holds its own stream, and the rest go on sharing.
func TestLiveTabPastTheJoinBoundHoldsItsOwnStream(t *testing.T) {
	many := func(name string) func(f *fakeLive) string {
		return func(f *fakeLive) string {
			var b strings.Builder
			for i := range 40 {
				fmt.Fprintf(&b, `<i data-cui-live-ch="%s:%d"></i>`, name, i)
			}
			return b.String() + listPage(f)
		}
	}
	f := tabFake(t, many("a"))
	a := open(t, f)
	tab(t, a, f)
	oneStream(t, f)
	f.mu.Lock()
	f.body = many("b")
	f.mu.Unlock()
	c, _ := tab(t, a, f)
	waitFor(t, "a second stream", func() bool { return f.openStreams() == 2 })
	f.set("42", "priority", "urgent", true)
	until(t, a, fmt.Sprintf(updated, 1))
	until(t, c, fmt.Sprintf(updated, 1))
}

// A pushed island cannot be read again after a change of holder, so its
// page holds its own stream, and shares again once the island left.
func TestLiveTabWithAPushedIslandHoldsItsOwnStream(t *testing.T) {
	f := tabFake(t, listPage)
	a := open(t, f)
	b, _ := tab(t, a, f)
	oneStream(t, f)
	eval[any](t, b, `document.body.insertAdjacentHTML('beforeend', '<div id="push" data-island="i" data-cui-push></div>')`)
	waitFor(t, "a stream for the island", func() bool { return f.openStreams() == 2 })
	f.eachConn(func(c *fakeConn) {
		if !c.ended {
			c.send("island", `{"island":"i","html":"pushed"}`, 0)
		}
	})
	until(t, b, `document.getElementById('push').textContent === 'pushed'`)
	eval[any](t, b, `document.getElementById('push').remove()`)
	oneStream(t, f)
}

// A tab nobody looks at stays live.
func TestLiveTabOutOfSightKeepsTheStream(t *testing.T) {
	f := tabFake(t, listPage)
	ctx := open(t, f)
	oneStream(t, f)
	n := f.streams()
	eval[any](t, ctx, `Object.defineProperty(document, 'hidden', { configurable: true, get: () => true });
		document.dispatchEvent(new Event('visibilitychange'))`)
	oneStream(t, f)
	if f.streams() != n {
		t.Fatal("a tab out of sight opened its stream again")
	}
}
