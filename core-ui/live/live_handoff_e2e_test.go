package live_test

// Browser tests of what a page keeps across a stream handoff, a reset and
// a change of content: each effect of a commit applies once, a rejoin
// reads everything again, a refused address empties at once, a full
// reconcile reaches every record and value and then stops, and content
// that comes in or leaves after the stream is admitted is read or left.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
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
	f := newValueFake(t)
	c := chromedptest.Context(t, chromedptest.Timeout(120*time.Second))
	chromedptest.MustDo(t, c, chromedp.Navigate(f.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	until(t, c, `!!window.__gofastr?.loadedModules?.['live-value'] && window.__gofastr.getSignal('bench.title') === 'one'`)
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
	f.deny = func(a string) bool { return a == issues }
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
	for _, how := range []string{"reset", "gap"} {
		t.Run(how, func(t *testing.T) {
			f := newFake(t, func(f *fakeLive) string { return f.region("list", "list") + f.region("c42", "card-42") })
			f.deny = func(a string) bool { return a == "card/42" }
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
