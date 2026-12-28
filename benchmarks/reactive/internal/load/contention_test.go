package load

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/fixture"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/sut"
	"github.com/DonaldMurillo/gofastr/benchmarks/reactive/internal/wire"
)

// TestSmokeContention drives the native path's live mutation the way the
// optimistic-contention workload does: a write with the version the page
// shows commits and reaches a reader of the project; a write from a stale
// version answers 409 and the writer's page shows the value written first;
// a user outside the team cannot write at all.
func TestSmokeContention(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root := startSmokeSUT(t, ctx, "native")
	project := fixture.ViewProject(2)
	issue := fixture.ContendedIssue(project)
	writers := fixture.Viewers(project)
	a, b := openSmokeKind(t, ctx, root, writers[0], "issue"), openSmokeKind(t, ctx, root, writers[1], "issue")
	reader := openSmokeOn(t, ctx, root, writers[2], project)
	id := strconv.Itoa(issue)

	start := shownRecord(a, issue)
	status := "done"
	if start.status == status {
		status = "todo"
	}
	res := a.write(ctx, "issues", id, "status", status)
	if res.err != nil || res.status != http.StatusOK || res.version != start.version+1 {
		t.Fatalf("write from version %d: status %d, committed %d, %v", start.version, res.status, res.version, res.err)
	}
	waitFor(t, "the reader's project screen shows the write", func() bool {
		reader.mu.Lock()
		defer reader.mu.Unlock()
		return reader.rows[issue].Version == res.version && reader.rows[issue].Status == status
	})

	// b clicks on what its page showed before a's write landed there.
	b.mu.Lock()
	r := b.live.recs["issues#"+id]
	r.v = "w" + strconv.Itoa(start.version)
	for _, s := range r.f {
		s.v = r.v
	}
	b.mu.Unlock()
	other := "todo"
	for _, v := range fixture.Statuses {
		if v != start.status && v != status {
			other = v
		}
	}
	stale := b.write(ctx, "issues", id, "status", other)
	if stale.status != http.StatusConflict {
		t.Fatalf("write from stale version %d: status %d, %v; want 409", start.version, stale.status, stale.err)
	}
	// The 409 carries the column it refused, at the version that won.
	if got := shownRecord(b, issue); got.version != res.version || got.status != status {
		t.Errorf("after the 409, b shows w%d %s; want w%d %s", got.version, got.status, res.version, status)
	}

	// A user outside the team gets no write trigger and cannot post one.
	_, _, outsider := smokeUsers(t)
	o := openClient(t, ctx, root, outsider, "issue", project)
	if res := o.write(ctx, "issues", id, "status", "doing"); res.err != errNoTrigger {
		t.Errorf("outsider %d found a write trigger on issue %d: %+v", outsider, issue, res)
	}
	code, _, err := o.postMutation(ctx, "issue-status", map[string]string{"e": "issues", "id": id, "field": "status", "value": "doing",
		"v": "w" + strconv.Itoa(res.version)}, "", "", "outsider")
	if err != nil || code != http.StatusNotFound {
		t.Errorf("outsider %d posted a write to issue %d: status %d, %v; want 404", outsider, issue, code, err)
	}
}

type recordView struct {
	version          int
	status, priority string
}

func shownRecord(c *client, issue int) recordView {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.live.recs["issues#"+strconv.Itoa(issue)]
	if r == nil {
		return recordView{}
	}
	return recordView{version: versionNumber(r.v), status: r.slot("status").html, priority: r.slot("priority").html}
}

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

// smokeDeliveries are the delivery paths every smoke test runs against.
var smokeDeliveries = []string{"baseline", "native", "native-screen"}

// TestSmoke boots the SUT in process and drives three clients through the
// paths every scenario relies on: a write reaches a reader of the project,
// never a user outside it, and nothing reaches a reader once its
// membership is revoked. The timed runs live in cmd/reactive-load.
func TestSmoke(t *testing.T) {
	for _, d := range smokeDeliveries {
		t.Run(d, func(t *testing.T) { smoke(t, d) })
	}
}

func smoke(t *testing.T, delivery string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root := startSmokeSUT(t, ctx, delivery)
	smokeLoginRefused(t, root)
	writer, viewer, outsider := smokeUsers(t)
	w, v, o := openSmoke(t, ctx, root, writer), openSmoke(t, ctx, root, viewer), openSmoke(t, ctx, root, outsider)
	if v.state != wire.ScreenOK || rowCount(v) == 0 {
		t.Fatalf("viewer %d screen: state %q, %d rows", viewer, v.state, rowCount(v))
	}
	// The outsider also opens the writer's project screen by URL.
	peek := openSmokeOn(t, ctx, root, outsider, fixture.ViewProject(writer))
	if n := rowCount(peek); n != 0 {
		t.Fatalf("outsider %d opened project %d and sees %d rows", outsider, peek.project, n)
	}

	issue := fixture.WriterIssue(writer)
	version := w.rows[issue].Version
	if code := smokeWrite(t, ctx, o, issue, version); code == http.StatusOK {
		t.Fatalf("outsider %d wrote issue %d in a project it cannot see", outsider, issue)
	}
	if code := smokeWrite(t, ctx, w, issue, version); code != http.StatusOK {
		t.Fatalf("write issue %d: status %d", issue, code)
	}
	waitFor(t, "viewer sees the write", func() bool { return shownVersion(v, issue) == version+1 })
	time.Sleep(200 * time.Millisecond) // a misrouted push would arrive by now
	for _, c := range []*client{o, peek} {
		if received(c, issue, version+1) || c == peek && rowCount(c) != 0 {
			t.Errorf("outsider %d on %s received issue %d", outsider, c.screen, issue)
		}
	}

	team := fixture.ProjectTeam(fixture.ViewProject(writer))
	row := rowRegion(v, issue)
	smokeRevoked(t, ctx, root, w, v, team, issue, version+1)
	if row != nil {
		smokeStaleRow(t, ctx, v, row, issue)
	}
	if delivery != "baseline" {
		smokeRegranted(t, root, v, team, issue, version+2)
	}
}

// smokeLoginRefused checks that the bench sign-in refuses user 0.
func smokeLoginRefused(t *testing.T, root string) {
	t.Helper()
	res, err := http.Post(root+"/__bench/login?user=0", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("login as user 0: status %d, want 400", res.StatusCode)
	}
}

// smokeRevoked takes v's membership away, checks its screen empties, and
// writes issue again at version: v must not receive that write.
func smokeRevoked(t *testing.T, ctx context.Context, root string, w, v *client, team, issue, version int) {
	t.Helper()
	setMember(t, root, v.user, team, false)
	waitFor(t, "viewer sees the revocation", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.state == wire.ScreenRevoked && len(v.rows) == 0
	})
	if code := smokeWrite(t, ctx, w, issue, version); code != http.StatusOK {
		t.Fatalf("second write: status %d", code)
	}
	time.Sleep(200 * time.Millisecond) // the handler queued its pushes before it answered
	if received(v, issue, version+1) {
		t.Errorf("viewer %d received issue %d after its membership was revoked", v.user, issue)
	}
}

// smokeRegranted gives v its membership back. The cleared region stayed
// on the page, so the grant's recheck joins its address again and brings
// the rows back, the write made while revoked included, with no page read.
func smokeRegranted(t *testing.T, root string, v *client, team, issue, version int) {
	t.Helper()
	setMember(t, root, v.user, team, true)
	waitFor(t, "viewer sees its rows again after the grant", func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return v.state == wire.ScreenOK && v.rows[issue].Version == version
	})
	v.mu.Lock()
	syncs := len(v.live.syncs)
	v.mu.Unlock()
	if syncs == 0 {
		t.Errorf("viewer %d showed the rows without a live sync", v.user)
	}
}

func rowCount(c *client) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.rows)
}

func shownVersion(c *client, issue int) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rows[issue].Version
}

func setMember(t *testing.T, root string, user, team int, member bool) {
	t.Helper()
	body := `{"user":` + strconv.Itoa(user) + `,"team":` + strconv.Itoa(team) + `,"member":` + strconv.FormatBool(member) + `}`
	res, err := http.Post(root+"/__bench/membership", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("membership of user %d in team %d to %v: status %d", user, team, member, res.StatusCode)
	}
}

// TestSmokeDocuments checks the document paths: a save notifies the
// document's other reader, who reads the new revision; a caret reaches
// that reader and a user outside the team cannot post one; the stats
// endpoint counts the pushes. Carets ride island pushes on every path.
func TestSmokeDocuments(t *testing.T) {
	for _, d := range smokeDeliveries {
		t.Run(d, func(t *testing.T) { smokeDocuments(t, d) })
	}
}

func smokeDocuments(t *testing.T, delivery string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	root := startSmokeSUT(t, ctx, delivery)
	editor, reader, outsider := smokeUsers(t)
	a, b := openSmokeKind(t, ctx, root, editor, "doc"), openSmokeKind(t, ctx, root, reader, "doc")
	o := openSmokeKind(t, ctx, root, outsider, "doc")
	doc := a.doc

	code, body, err := a.call(ctx, "POST", "/api/documents/"+strconv.Itoa(doc), map[string]any{"body": fixture.DocBody(doc, 2), "revision": 1})
	if err != nil || code != http.StatusOK {
		t.Fatalf("save document %d: status %d, %v: %s", doc, code, err, body)
	}
	waitFor(t, "reader gets the save notice", func() bool { return receivedOn(b, wire.DocIsland, doc, 2) })
	if rev, err := b.readDoc(ctx); err != nil || rev != 2 {
		t.Fatalf("reader reads revision %d, %v; want 2", rev, err)
	}

	code, _, err = a.call(ctx, "POST", "/api/cursor", map[string]int{"doc": doc, "pos": 5, "seq": 1})
	if err != nil || code != http.StatusNoContent {
		t.Fatalf("cursor: status %d, %v", code, err)
	}
	waitFor(t, "reader sees the caret", func() bool { return receivedOn(b, wire.CursorIsland, editor, 1) })
	code, _, err = o.call(ctx, "POST", "/api/cursor", map[string]int{"doc": doc, "pos": 1, "seq": 1})
	if err != nil || code != http.StatusNotFound {
		t.Fatalf("outsider cursor on document %d: status %d, %v; want 404", doc, code, err)
	}

	code, body, err = a.call(ctx, "GET", "/__bench/stats", nil)
	var st wire.Stats
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &st) != nil {
		t.Fatalf("stats: status %d, %v", code, err)
	}
	switch {
	case delivery != "baseline" && (st.Push.Pushes < 1 || st.HTTP.LiveSyncs < 1):
		t.Errorf("stats count %d pushes and %d live syncs, want the caret and the notice's sync", st.Push.Pushes, st.HTTP.LiveSyncs)
	case delivery == "baseline" && st.Push.Pushes < 2:
		t.Errorf("stats count %d pushes, want at least the notice and the caret", st.Push.Pushes)
	}
}

func startSmokeSUT(t *testing.T, ctx context.Context, delivery string) string {
	t.Helper()
	dsn := "file:" + filepath.ToSlash(filepath.Join(t.TempDir(), "smoke.db")) + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	s, err := sut.New(ctx, sut.Config{DSN: dsn, MaxOpenConns: 4, Delivery: delivery})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(ln) }()
	t.Cleanup(func() {
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = s.App.Shutdown(sctx)
		_ = s.DB.Close()
	})
	return "http://" + ln.Addr().String()
}

// smokeUsers picks a writer, another reader of the writer's project, and
// a user in neither of the project's teams.
func smokeUsers(t *testing.T) (writer, viewer, outsider int) {
	t.Helper()
	writer = 2
	project := fixture.ViewProject(writer)
	team := fixture.ProjectTeam(project)
	for _, u := range fixture.Viewers(project) {
		if u != writer {
			viewer = u
			break
		}
	}
	for u := 1; u <= fixture.Users; u++ {
		if fixture.PrimaryTeam(u) != team && fixture.SecondaryTeam(u) != team && !slices.Contains(fixture.Viewers(project), u) {
			return writer, viewer, u
		}
	}
	t.Fatal("fixture has no user outside the writer's team")
	return 0, 0, 0
}

func openSmoke(t *testing.T, ctx context.Context, root string, user int) *client {
	t.Helper()
	return openSmokeKind(t, ctx, root, user, "list")
}

// openSmokeOn opens project's screen as user, whatever project user's own
// screen shows.
func openSmokeOn(t *testing.T, ctx context.Context, root string, user, project int) *client {
	t.Helper()
	return openClient(t, ctx, root, user, "list", project)
}

func openSmokeKind(t *testing.T, ctx context.Context, root string, user int, kind string) *client {
	t.Helper()
	return openClient(t, ctx, root, user, kind, 0)
}

func openClient(t *testing.T, ctx context.Context, root string, user int, kind string, project int) *client {
	t.Helper()
	c, err := newClient(root, http.DefaultTransport, user, kind)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case project > 0 && kind == "issue":
		c.project, c.issue = project, fixture.ContendedIssue(project)
		c.screen = "/i/" + strconv.Itoa(c.issue)
	case project > 0:
		c.project, c.screen = project, "/p/"+strconv.Itoa(project)
	}
	if err := c.login(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.loadPage(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.connect(ctx, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.disconnect)
	return c
}

func smokeWrite(t *testing.T, ctx context.Context, c *client, issue, version int) int {
	t.Helper()
	field, value := fixture.WriteAction(version)
	code, _, err := c.call(ctx, "POST", "/api/issues/"+strconv.Itoa(issue), map[string]any{"field": field, "value": value, "version": version})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

// received reports whether c got the row written as issue's version v.
func received(c *client, issue, v int) bool { return receivedOn(c, wire.IssueIsland, issue, v) }

// receivedOn reports whether c got a fragment on an island with this
// prefix caused by (id, v).
func receivedOn(c *client, prefix string, id, v int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.receipts, func(r receipt) bool {
		return strings.HasPrefix(r.island, prefix) && r.causeID == id && r.causeV == v
	})
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// rowRegion is the row region showing issue on c's screen, nil on a path
// without row regions.
func rowRegion(c *client, issue int) *liveRegion {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range c.live.regions {
		if r.child && r.issue == issue {
			cp := *r
			return &cp
		}
	}
	return nil
}

// smokeStaleRow syncs a row region the screen emptied at the revocation,
// as a client that kept it would: the server must answer it gone or with
// no row.
func smokeStaleRow(t *testing.T, ctx context.Context, v *client, r *liveRegion, issue int) {
	t.Helper()
	body := syncBody{Regions: []syncRegion{{I: 0, D: r.desc}}, Values: []string{}}
	status, ans, err := v.postSync(ctx, body, "")
	if err != nil || status != http.StatusOK {
		t.Fatalf("stale row sync: status %d, %v", status, err)
	}
	if rows := wire.Elements(ans.Regions["0"].HTML, "issue"); len(rows) > 0 {
		t.Errorf("viewer %d re-read issue %d through a kept row region after the revocation: %v", v.user, issue, rows)
	}
}

func TestArrival(t *testing.T) {
	t0 := time.Unix(0, 0)
	at := func(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }
	c := &client{receipts: []receipt{
		{at: at(1), island: "row-7", causeID: 7, causeV: 2, version: 2},
		// Another row's write re-rendered row 7 at version 3 before row
		// 7's own push for version 3 arrived.
		{at: at(2), island: "row-7", causeID: 9, causeV: 4, version: 3},
		{at: at(3), island: "row-7", causeID: 7, causeV: 3, version: 3},
		// Version 4 never arrived on its own: 5 stood in for it.
		{at: at(4), island: "row-7", causeID: 7, causeV: 5, version: 5},
		{at: at(5), island: "row-8", causeID: 8, causeV: 9, version: 9},
	}}
	cases := []struct {
		v      int
		at     int // 0: no arrival
		seen   bool
		reason string
	}{
		{2, 1, true, "its own push"},
		{3, 2, true, "the first arrival at its version, whatever caused it"},
		{4, 4, false, "superseded by version 5"},
		{6, 0, false, "nothing that new arrived"},
		{1, 1, false, "a newer version arrived, never this one"},
	}
	for _, tc := range cases {
		rc, seen := c.arrival("row-7", tc.v)
		switch {
		case tc.at == 0 && rc != nil:
			t.Errorf("v%d (%s): arrival at %v, want none", tc.v, tc.reason, rc.at.Sub(t0))
		case tc.at != 0 && (rc == nil || !rc.at.Equal(at(tc.at))):
			t.Errorf("v%d (%s): arrival %+v, want at %dms", tc.v, tc.reason, rc, tc.at)
		case seen != tc.seen:
			t.Errorf("v%d (%s): seen %v, want %v", tc.v, tc.reason, seen, tc.seen)
		}
	}
}
