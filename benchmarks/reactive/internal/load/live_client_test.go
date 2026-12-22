package load

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The headless client keeps the browser's rules for a commit's effects,
// a stream's ready and a reset (core-ui/live/live.js); these pin them
// without a SUT.

// twoRegions is a page whose screen region follows A and whose row
// region follows B.
const twoRegions = `<div data-cui-live="d0" data-cui-live-ch="A" data-cui-live-tag="t0"></div>` +
	`<div data-cui-live="d1" data-cui-live-ch="B" data-cui-live-tag="t1"></div>`

// liveTestClient is a client of root holding page, with no sync loop:
// the test runs syncs itself.
func liveTestClient(root, page string) *client {
	c := &client{root: root, kind: "list", rows: map[int]rowView{}, http: http.DefaultClient}
	c.live.started = true
	c.mu.Lock()
	c.livePage(page)
	c.mu.Unlock()
	return c
}

// dirtied lists the addresses of the regions a batch marked, and unmarks them.
func dirtied(c *client) []string {
	var out []string
	for _, r := range c.live.regions {
		if c.live.dirty[r] {
			out = append(out, r.chs[0])
		}
	}
	clear(c.live.dirty)
	return out
}

func entryOf(k, x string, patch bool, v string) liveEntry {
	e := liveEntry{K: k, X: json.RawMessage(x), V: v}
	if patch {
		e.P = json.RawMessage(`{"t":1}`)
	}
	return e
}

func TestLiveClientAppliesEachEffectOfACommitOnce(t *testing.T) {
	c := liveTestClient("", twoRegions)
	c.mu.Lock()
	defer c.mu.Unlock()
	// A move from A to B: one commit, two entries.
	move := []liveEntry{entryOf("A", `"x1"`, false, ""), entryOf("B", `"x1"`, false, "")}
	c.batchLocked(move)
	if got := dirtied(c); len(got) != 2 {
		t.Fatalf("a commit bumping A and B marked %v, want both", got)
	}
	c.batchLocked(move)
	if got := dirtied(c); len(got) != 0 {
		t.Fatalf("the same commit again marked %v", got)
	}
	// Split over two frames.
	c.batchLocked(move[:1])
	dirtied(c)
	c.batchLocked([]liveEntry{entryOf("B", `"x2"`, false, "")})
	c.batchLocked([]liveEntry{entryOf("A", `"x2"`, false, "")})
	if got := dirtied(c); len(got) != 2 {
		t.Fatalf("the second frame of a split commit marked %v, want A and B", got)
	}
	// A merged commit list applies when any commit in it is new.
	c.batchLocked([]liveEntry{entryOf("A", `["x2","x3"]`, false, "")})
	if got := dirtied(c); len(got) != 1 {
		t.Fatalf("a merged list with a new commit marked %v, want A", got)
	}
	// Two patches of one commit to one address: both are new.
	n := len(c.live.seen)
	c.batchLocked([]liveEntry{entryOf("A", `"x4"`, true, "2"), entryOf("A", `"x4"`, true, "3")})
	if got := len(c.live.seen) - n; got != 2 {
		t.Fatalf("two patches of one commit applied %d effects, want 2", got)
	}
}

// A ready, a rejoin's included, rereads everything, and a sync that went
// out before it applies nothing of its answer.
func TestLiveClientReadyDropsTheAnswerReadBefore(t *testing.T) {
	arrived, release := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(arrived)
		<-release
		io.WriteString(w, `{"regions":{"0":{"tag":"stale","html":""}}}`)
	}))
	defer srv.Close()
	c := liveTestClient(srv.URL, twoRegions)
	c.mu.Lock()
	c.live.ready, c.live.all = true, true
	c.mu.Unlock()
	done := make(chan struct{})
	go func() { c.sync(context.Background()); close(done) }()
	<-arrived
	c.mu.Lock()
	c.readyLocked(context.Background(), nil)
	if !c.live.all || !c.live.need {
		t.Error("ready did not reread everything")
	}
	c.mu.Unlock()
	close(release)
	<-done
	c.mu.Lock()
	defer c.mu.Unlock()
	if got := c.live.regions[0].tag; got != "t0" {
		t.Fatalf("the answer read before the ready applied: tag %q", got)
	}
}

// nopCloser stands in for a stream body.
type nopCloser struct{}

func (nopCloser) Close() error { return nil }

// A reset frame or a skipped id joins the refused addresses again.
func TestLiveClientResetAndGapRejoinRefused(t *testing.T) {
	for _, how := range []string{"reset", "gap"} {
		t.Run(how, func(t *testing.T) {
			opened := make(chan string, 4)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				opened <- r.URL.Query().Get("j")
				<-r.Context().Done()
			}))
			defer srv.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := liveTestClient(srv.URL, twoRegions)
			c.mu.Lock()
			c.ctx, c.sseURL, c.stream, c.streamGen = ctx, "/__gofastr/sse?session=s", nopCloser{}, 1
			c.readyLocked(ctx, []string{"B"})
			c.mu.Unlock()
			if how == "reset" {
				c.liveFrame(ctx, `{"r":1}`, 2, 1)
			} else {
				c.liveFrame(ctx, `{"b":[]}`, 2, 1)
				c.liveIDFrame(5, 1)
			}
			select {
			case j := <-opened:
				if j != encodeJoin([]string{"A", "B"}) {
					t.Fatalf("the rejoin asked for %q", j)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no rejoin after the " + how)
			}
		})
	}
}

// Two regions of one descriptor go in a sync once with no content tag,
// as they show different content, and the answer reaches both; a 503
// sends half as many entries, as a 413 does. Copies signed apart go in
// turn (TestLiveClientSendsCopiesSignedApartInTurn).
func TestLiveClientSendsOneEntryPerDescriptor(t *testing.T) {
	var got syncBody
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"regions":{"1":{"tag":"new","html":""}}}`)
	}))
	defer srv.Close()
	c := liveTestClient(srv.URL, twoRegions+
		`<div data-cui-live="d1" data-cui-live-ch="B" data-cui-live-tag="old"></div>`)
	c.mu.Lock()
	c.live.ready, c.live.all = true, true
	c.mu.Unlock()
	c.sync(context.Background())
	if len(got.Regions) != 2 || got.Regions[1].D != "d1" || got.Regions[1].Tag != "" {
		t.Fatalf("sync regions = %+v, want d0, then d1 once with no tag", got.Regions)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, b := c.live.regions[1].tag, c.live.regions[2].tag; a != "new" || b != "new" {
		t.Fatalf("the answer left the regions at tags %q and %q, want both new", a, b)
	}
	c.syncAnswered(sentSync{sent: byDesc(c.live.regions, c.live.regions)}, http.StatusServiceUnavailable, nil)
	if c.live.lim != 1 {
		t.Fatalf("a 503 on 2 entries left lim at %d, want 1", c.live.lim)
	}
}

// Two unanswered joins must still let the third region and the
// standalone record receive their own answers.
func TestLiveClientSplitsAnUnansweredJoin(t *testing.T) {
	c := liveTestClient("", twoRegions+`<div data-cui-live="d2" data-cui-live-ch="C" data-cui-live-tag="t2"></div>`+
		`<span data-cui-live-field="issues.priority" data-cui-live-id="42" data-cui-live-version="v1">high</span>`)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rereadAllLocked()
	var region, record bool
	for range 8 {
		p := c.nextSync()
		if slices.ContainsFunc(p.body.Regions, func(r syncRegion) bool { return r.D != "d2" }) {
			c.syncAnswered(p, http.StatusInternalServerError, nil)
			continue
		}
		region = region || len(p.sent) > 0
		record = record || len(p.recs) > 0
		c.syncAnswered(p, http.StatusOK, nil)
	}
	if !region || !record || !c.live.dirty[c.live.regions[0]] || !c.live.dirty[c.live.regions[1]] {
		t.Errorf("region answered = %t, record answered = %t, still waiting for %v", region, record, dirtied(c))
	}
	c.readyLocked(context.Background(), nil)
	p := c.nextSync()
	if len(p.sent) != 3 || len(p.recs) != 1 {
		t.Fatalf("fresh stream sent %d regions and %d records, want all 3 regions and the record", len(p.sent), len(p.recs))
	}
	c.readyLocked(context.Background(), nil)
	c.syncAnswered(p, http.StatusInternalServerError, nil)
	if c.live.lim != liveMaxSubs || c.live.retry != 0 {
		t.Fatalf("a replaced stream set the limit to %d and retry delay to %s", c.live.lim, c.live.retry)
	}
}

// syncServer answers each sync with answer(body), or with status when
// slow(body) says the body takes too long, and records the bodies.
func syncServer(t *testing.T, slow func(syncBody) bool, answer func(syncBody) string) (*httptest.Server, *[]syncBody) {
	var mu sync.Mutex
	var got []syncBody
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b syncBody
		json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		got = append(got, b)
		mu.Unlock()
		if slow(b) {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, answer(b))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

// newTags answers every region of a sync with tag "new".
func newTags(b syncBody) string {
	m := map[string]any{}
	for _, r := range b.Regions {
		m[strconv.Itoa(r.I)] = map[string]string{"tag": "new", "html": ""}
	}
	out, _ := json.Marshal(map[string]any{"regions": m})
	return string(out)
}

// A region the server cannot read in time even alone (503) goes behind
// the others, after a full reread too, so they still settle.
func TestLiveClientSlowRegionWaitsBehindTheRest(t *testing.T) {
	srv, _ := syncServer(t, func(b syncBody) bool {
		return slices.ContainsFunc(b.Regions, func(r syncRegion) bool { return r.D == "d0" })
	}, newTags)
	c := liveTestClient(srv.URL, twoRegions+`<div data-cui-live="d2" data-cui-live-ch="B" data-cui-live-tag="t2"></div>`)
	c.mu.Lock()
	c.live.ready, c.live.all = true, true
	c.mu.Unlock()
	for range 8 {
		c.sync(context.Background())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, b, d := c.live.regions[0].tag, c.live.regions[1].tag, c.live.regions[2].tag; a != "t0" || b != "new" || d != "new" {
		t.Fatalf("tags after 8 syncs = %q, %q, %q, want t0, new, new", a, b, d)
	}
}

// A sync of one region and records the server refuses (503) sends the
// region and the records apart, so the records still settle.
func TestLiveClientSendsARegionAndRecordsApart(t *testing.T) {
	srv, _ := syncServer(t, func(b syncBody) bool { return len(b.Regions) > 0 }, func(syncBody) string {
		return `{"recs":{"issues":{"42":{"v":"v9","f":{"priority":"urgent"}}}}}`
	})
	c := liveTestClient(srv.URL, `<div data-cui-live="d0" data-cui-live-ch="A" data-cui-live-tag="t0"></div>`+
		`<span data-cui-live-field="issues.priority" data-cui-live-id="42" data-cui-live-version="v1">high</span>`)
	c.mu.Lock()
	c.rereadAllLocked()
	c.live.ready = true
	c.mu.Unlock()
	for range 4 {
		c.sync(context.Background())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if v := c.live.recs["issues#42"].v; v != "v9" {
		t.Fatalf("the record is at %q after 4 syncs, want v9", v)
	}
}

// Two regions of one name and params signed apart go in syncs of their
// own, one signature each, as the server refuses one name and params
// twice in a sync: the copy whose signature no longer verifies is gone
// and empties, and the one that verifies takes the new content.
func TestLiveClientSendsCopiesSignedApartInTurn(t *testing.T) {
	srv, got := syncServer(t, func(syncBody) bool { return false }, staleGone)
	c := liveTestClient(srv.URL, `<div data-cui-live="d0" data-cui-live-ch="A" data-cui-live-tag="t0"></div>`+
		`<div data-cui-live="d1.stale" data-cui-live-ch="B" data-cui-live-tag="t1"></div>`+
		`<div data-cui-live="d1.ok" data-cui-live-ch="B" data-cui-live-tag="t1"></div>`)
	c.mu.Lock()
	c.live.ready, c.live.all = true, true
	c.mu.Unlock()
	c.sync(context.Background())
	c.sync(context.Background())
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, b := c.live.regions[1].tag, c.live.regions[2].tag; a != "" || b != "new" {
		t.Fatalf("the stale copy is at tag %q and the valid one at %q, want empty and new", a, b)
	}
	for i, s := range *got {
		var ds []string
		for _, r := range s.Regions {
			ds = append(ds, descKey(r.D))
		}
		if slices.Sort(ds); len(slices.Compact(slices.Clone(ds))) != len(ds) {
			t.Fatalf("sync %d listed one name and params twice: %v", i, ds)
		}
	}
}

// staleGone answers a region signed ".stale" gone and every other row
// region with tag "new". The screen's region (d0) keeps its content: new
// content there would replace the row regions.
func staleGone(b syncBody) string {
	m, gone := map[string]any{}, []int{}
	for _, r := range b.Regions {
		switch {
		case r.D == "d0":
		case strings.HasSuffix(r.D, ".stale"):
			gone = append(gone, r.I)
		default:
			m[strconv.Itoa(r.I)] = map[string]string{"tag": "new", "html": ""}
		}
	}
	out, _ := json.Marshal(map[string]any{"regions": m, "gone": gone})
	return string(out)
}

// tagRow is the row region of issue id, following A, at version v.
func tagRow(id, v string) string {
	return `<div data-cui-live="row` + id + `" data-cui-live-ch="A" data-cui-live-rt="t` + id + `" data-cui-live-tag="v` + v + `"></div>`
}

// readsAfter syncs a screen whose answer brings rows 1 and 2 while pass
// runs, then syncs again and returns what that sync read.
func readsAfter(t *testing.T, pass func(c *client)) []string {
	var c *client
	never := func(syncBody) bool { return false }
	srv, asked := syncServer(t, never, func(b syncBody) string {
		if len(b.Regions) != 1 || b.Regions[0].D != "screen" {
			return newTags(b)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		pass(c)
		html, _ := json.Marshal(tagRow("1", "1") + tagRow("2", "1"))
		return `{"regions":{"0":{"tag":"s2","html":` + string(html) + `}}}`
	})
	c = liveTestClient(srv.URL, `<div data-cui-live="screen" data-cui-live-ch="S" data-cui-live-tag="s1"></div>`+tagRow("1", "1"))
	c.live.ready, c.live.need = true, true
	c.live.dirty[c.live.regions[0]] = true
	c.sync(context.Background())
	c.sync(context.Background())
	if c.live.need {
		t.Error("the page still has something to read after both syncs")
	}
	var got []string
	for _, b := range (*asked)[1:] {
		for _, r := range b.Regions {
			got = append(got, r.D)
		}
	}
	return got
}

// A bump or a clear heard while a sync runs reaches the rows its answer
// brings, which were read before it.
func TestLiveClientReadsAgainTheRowsABumpPassed(t *testing.T) {
	bump := func(c *client) {
		c.batchLocked([]liveEntry{{K: "A", X: json.RawMessage(`"x1"`), R: &[]string{"t1"}}})
	}
	if got := readsAfter(t, bump); !slices.Equal(got, []string{"row1"}) {
		t.Errorf("after a bump of row 1 the next sync read %v", got)
	}
	revoke := func(c *client) { c.clearLocked([]string{"A"}) }
	if got := readsAfter(t, revoke); !slices.Equal(got, []string{"row1", "row2"}) {
		t.Errorf("after a clear the next sync read %v", got)
	}
	if got := readsAfter(t, func(*client) {}); len(got) != 0 {
		t.Errorf("with nothing heard the next sync read %v", got)
	}
}
