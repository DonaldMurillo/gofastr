package load

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

// Two regions of one name and params, signed apart, go in a sync once
// with no content tag, as they show different content, and the answer
// reaches both; a 503 sends half as many entries, as a 413 does.
func TestLiveClientSendsOneEntryPerDescriptor(t *testing.T) {
	var got syncBody
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&got)
		io.WriteString(w, `{"regions":{"1":{"tag":"new","html":""}}}`)
	}))
	defer srv.Close()
	c := liveTestClient(srv.URL, twoRegions+
		`<div data-cui-live="d1.other" data-cui-live-ch="B" data-cui-live-tag="old"></div>`)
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
