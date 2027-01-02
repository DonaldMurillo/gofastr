package island

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/liveseam"
)

type testComponent struct{ html render.HTML }

func (tc *testComponent) Render() render.HTML { return tc.html }

type twoSections struct{}

func (twoSections) Render() render.HTML { return "" }
func (twoSections) RenderCtx(ctx context.Context) render.HTML {
	return render.HTML(render.UniqueID(ctx, "features", "-title") + " " + render.UniqueID(ctx, "features", "-title"))
}

type derivedThenExplicit struct{}

func (derivedThenExplicit) Render() render.HTML { return "" }
func (derivedThenExplicit) RenderCtx(ctx context.Context) render.HTML {
	d := render.UniqueID(ctx, "features", "-title")
	render.ReserveID(ctx, "cart--features", "-title")
	return render.HTML(d + " cart--features")
}

type cutFanout struct {
	*fanout.InProcess
	sent atomic.Int32
	cut  atomic.Bool
}

func (c *cutFanout) Publish(ctx context.Context, topic string, payload []byte) error {
	c.sent.Add(1)
	if c.cut.Load() {
		return nil
	}
	return c.InProcess.Publish(ctx, topic, payload)
}

func TestNewIsland(t *testing.T) {
	comp := &testComponent{html: render.Text("hello")}
	isl := NewIsland("test-id", comp)
	if isl.ID != "test-id" || isl.Component != comp {
		t.Errorf("got %+v, want ID=test-id and comp", isl)
	}
}

func TestIslandRender(t *testing.T) {
	got := string(NewIsland("my-island", &testComponent{html: render.Text("hello")}).Render())
	if !strings.HasPrefix(got, "<div") || !strings.HasSuffix(got, "</div>") ||
		!strings.Contains(got, `data-island="my-island"`) || !strings.Contains(got, "hello") {
		t.Errorf("unexpected render: %q", got)
	}
}

func TestManagerSubscribe(t *testing.T) {
	mgr := NewManager()
	ch, c1 := mgr.Subscribe("sess-sub")
	defer c1()
	ch2, c2 := mgr.Subscribe("sess-sub")
	defer c2()
	if ch == nil || ch == ch2 {
		t.Fatalf("expected two distinct non-nil channels")
	}
}

func TestTwoTabsBothReceiveUpdates(t *testing.T) {
	mgr := NewManager()
	a, cA := mgr.Subscribe("sess-1")
	defer cA()
	b, cB := mgr.Subscribe("sess-1")
	defer cB()
	mgr.PushUpdate(IslandUpdate{IslandID: "x", HTML: "<p>hi</p>"}, "sess-1")
	for name, ch := range map[string]<-chan IslandUpdate{"tab A": a, "tab B": b} {
		select {
		case u := <-ch:
			if u.IslandID != "x" {
				t.Fatalf("%s got %q", name, u.IslandID)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s never received update", name)
		}
	}
}

func TestManagerUnsubscribe(t *testing.T) {
	mgr := NewManager()
	entry := func() *streamEntry {
		mgr.mu.Lock()
		defer mgr.mu.Unlock()
		return mgr.streams["sess-unsub"]
	}
	ch, cancel := mgr.Subscribe("sess-unsub")
	if entry() == nil {
		t.Fatal("expected stream entry after subscribe")
	}
	cancel()
	if entry() != nil {
		t.Error("expected entry removed after cancel")
	}
	cancel()
	mgr.PushUpdate(IslandUpdate{IslandID: "test-island", HTML: "x"}, "sess-unsub")
	select {
	case <-ch:
		t.Error("channel should not receive after unsubscribe")
	default:
	}
}

func serveOneSSEPush(t *testing.T, session string, upd IslandUpdate) (*http.Response, string) {
	t.Helper()
	mgr := NewManager()
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	t.Cleanup(server.Close)
	resp, cancel := openStream(t, server.URL+"?session="+session)
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = resp.Body.Close() })
	mgr.PushUpdate(upd, session)
	bodyCh := make(chan string, 1)
	go func() {
		b, _ := readSSE(t, resp.Body, func(s string) bool { return strings.Contains(s, "event: island") })
		bodyCh <- b
	}()
	select {
	case body := <-bodyCh:
		return resp, body
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SSE data")
		return nil, ""
	}
}

func TestServeSSE(t *testing.T) {
	resp, body := serveOneSSEPush(t, "sess-sse", IslandUpdate{IslandID: "sse-1", HTML: "<p>sse-content</p>"})
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", ct)
	}
	if !strings.Contains(body, "event: island") {
		t.Fatalf("expected 'event: island', got %q", body)
	}
	_, after, ok := strings.Cut(body, "data: ")
	if !ok {
		t.Fatal("expected 'data: ' in SSE output")
	}
	jsonStr, _, _ := strings.Cut(after, "\n")
	var payload ssePayload
	if err := json.Unmarshal([]byte(jsonStr), &payload); err != nil {
		t.Fatalf("parse SSE payload: %v (%q)", err, jsonStr)
	}
	if payload.Island != "sse-1" || !strings.Contains(payload.HTML, "sse-content") {
		t.Errorf("unexpected payload: %+v", payload)
	}
}

func TestServeSSEMissingSession(t *testing.T) {
	w := httptest.NewRecorder()
	NewManager().ServeSSE(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.Code)
	}
}

func TestServeSSEUsesStreamPackage(t *testing.T) {
	_, body := serveOneSSEPush(t, "sess-stream", IslandUpdate{IslandID: "stream-1", HTML: "<p>stream-test</p>"})
	if !strings.Contains(body, "event: island\n") {
		t.Errorf("expected 'event: island\\n', got %q", body)
	}
}

func assertIslandPush(t *testing.T, isl *Island, wantPush bool, wantBody string) {
	t.Helper()
	for _, body := range []string{string(isl.Render()), string(isl.RenderCtx(context.Background()))} {
		if strings.Contains(body, "data-cui-push") != wantPush {
			t.Errorf("push=%v rendered %s", wantPush, body)
		}
		if wantBody != "" && !strings.Contains(body, wantBody) {
			t.Errorf("push=%v dropped body %q: %s", wantPush, wantBody, body)
		}
	}
}

func TestIslandPushIsExplicit(t *testing.T) {
	var absent *Island
	if absent.WithPush() != nil {
		t.Fatal("nil island opted into push")
	}
	assertIslandPush(t, NewIsland("rpc-or-push", nil), false, "")
	assertIslandPush(t, NewIsland("rpc-or-push", nil).WithPush(), true, "")
	comp := &testComponent{html: render.Text("live body")}
	assertIslandPush(t, NewIsland("rpc-or-push", comp), false, "live body")
	assertIslandPush(t, NewIsland("rpc-or-push", comp).WithPush(), true, "live body")
}

func TestIslandIDsMatchOnRerender(t *testing.T) {
	page := render.WithIDScope(context.Background())
	if got := render.UniqueID(page, "features"); got != "features" {
		t.Fatalf("page section: %q", got)
	}
	is := NewIsland("cart", twoSections{})
	want := render.HTML(`<div data-island="cart">cart--features cart--features-2</div>`)
	if ssr, rpc := is.RenderCtx(page), is.RenderCtx(context.Background()); ssr != want || rpc != want {
		t.Errorf("ssr=%s rpc=%s want=%s", ssr, rpc, want)
	}
	if got := render.UniqueID(page, "cart--features"); got != "cart--features-3" {
		t.Errorf("page handed out island's id again: %q", got)
	}
}

func TestIslandExplicitIDWins(t *testing.T) {
	is := NewIsland("cart", derivedThenExplicit{})
	want := render.HTML(`<div data-island="cart">cart--features-2 cart--features</div>`)
	if ssr, rpc := is.RenderCtx(render.WithIDScope(context.Background())), is.RenderCtx(context.Background()); ssr != want || rpc != want {
		t.Errorf("ssr=%s rpc=%s want=%s", ssr, rpc, want)
	}
}

func TestIslandIDIsEscapedInIDs(t *testing.T) {
	ids := render.NewRegionBatch(render.WithIDScope(context.Background()), 1)
	h := NewIsland(`x" onmouseover="alert(1)" data-x="`, twoSections{}).RenderCtx(ids.Context(0))
	if got := string(ids.Settle(0)(h)); strings.Contains(got, `onmouseover="`) {
		t.Errorf("island id reached attribute raw: %s", got)
	}
}

func TestManager_DroppedUpdatesCounter(t *testing.T) {
	m := NewManager()
	mb, cancel, err := m.connect("s1", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	for i := range 3 * maxIslandSlots {
		m.PushUpdate(IslandUpdate{IslandID: "same", HTML: fmt.Sprint(i)}, "s1")
	}
	if m.DroppedUpdates() != 0 {
		t.Fatalf("same-island updates should replace, got %d drops", m.DroppedUpdates())
	}
	for i := 1; i < maxIslandSlots; i++ {
		m.PushUpdate(IslandUpdate{IslandID: fmt.Sprint("i", i), HTML: "x"}, "s1")
	}
	if m.DroppedUpdates() != 0 {
		t.Fatalf("no drops expected within %d islands, got %d", maxIslandSlots, m.DroppedUpdates())
	}
	m.PushUpdate(IslandUpdate{IslandID: "one-too-many", HTML: "x"}, "s1")
	if m.DroppedUpdates() != 1 {
		t.Errorf("DroppedUpdates = %d, want 1", m.DroppedUpdates())
	}
	frames := mb.drain()
	if len(frames) != maxIslandSlots || frames[0].data != islandJSON("same", fmt.Sprint(3*maxIslandSlots-1)) {
		t.Fatalf("drained %d frames, first=%q", len(frames), frames[0].data)
	}
}

func TestDefaultPresenceTimes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		bus := fanout.NewInProcess()
		near := &cutFanout{InProcess: bus}
		a, b := NewManager(), NewManager()
		stopA, err := a.SetFanout(near)
		if err != nil {
			t.Fatal(err)
		}
		defer stopA()
		stopB, err := b.SetFanout(bus)
		if err != nil {
			t.Fatal(err)
		}
		defer stopB()
		defer a.PresenceJoin("s1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
		synctest.Wait()
		time.Sleep(time.Second)
		before := near.sent.Load()
		time.Sleep(60 * time.Second)
		synctest.Wait()
		if got := near.sent.Load() - before; got != 4 {
			t.Errorf("%d announcements in a minute, want 4", got)
		}
		near.cut.Store(true)
		time.Sleep(44*time.Second - time.Millisecond)
		if n := len(b.PresenceRoster("doc:1")); n != 1 {
			t.Errorf("%d members under 45s, want 1", n)
		}
		time.Sleep(2 * time.Millisecond)
		if n := len(b.PresenceRoster("doc:1")); n != 0 {
			t.Errorf("%d members over 45s, want 0", n)
		}
	})
}

func TestRefusedStreamSaysWhenToRetry(t *testing.T) {
	mgr := NewManager(WithStreamCaps(1, 0))
	_, held, _ := mgr.ConnectSession("sess", "")
	defer held()
	rec := httptest.NewRecorder()
	mgr.ServeSSE(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/sse?session=sess", nil))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d Retry-After=%q, want 429 with Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestRemoteRosterCapsMembersAndReplicas(t *testing.T) {
	m := NewManager()
	stop, err := m.SetFanout(fanout.NewInProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	members := make([]PresenceMember, maxRemoteMembersPerReplica+100)
	for i := range members {
		members[i] = PresenceMember{UserID: fmt.Sprintf("u%d", i)}
	}
	m.mergeRemotePresence("peer-1", presenceFanoutMsg{Topic: "big", Members: members})
	for i := range maxRemoteReplicasPerTopic + 50 {
		m.mergeRemotePresence(fmt.Sprintf("forged-%d", i), presenceFanoutMsg{Topic: "wide", Members: members[:1]})
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if got := len(m.remoteRosters["big"]["peer-1"].members); got != maxRemoteMembersPerReplica {
		t.Errorf("stored %d members, want cap %d", got, maxRemoteMembersPerReplica)
	}
	if got := len(m.remoteRosters["wide"]); got != maxRemoteReplicasPerTopic {
		t.Errorf("topic holds %d replicas, want cap %d", got, maxRemoteReplicasPerTopic)
	}
}

func TestSetFanoutTwiceIsRefused(t *testing.T) {
	mgr := NewManager()
	stop, err := mgr.SetFanout(fanout.NewInProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := mgr.SetFanout(fanout.NewInProcess()); err == nil {
		t.Fatal("a second SetFanout was accepted")
	}
}

func TestSetFanoutAnnouncesEarlierJoins(t *testing.T) {
	bus := fanout.NewInProcess()
	a, b := NewManager(), NewManager()
	stopB, err := b.SetFanout(bus)
	if err != nil {
		t.Fatal(err)
	}
	defer stopB()
	h := a.PresenceJoin("sess-a", PresenceIdentity{UserID: "u1"}, []string{"doc:1"})
	defer h.Leave()
	stopA, err := a.SetFanout(bus)
	if err != nil {
		t.Fatal(err)
	}
	defer stopA()
	waitFor(t, time.Second, "earlier join announced on SetFanout", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
}

func TestCancelReleasesGlobalAndPeerSlots(t *testing.T) {
	mgr := NewManager(WithStreamCaps(0, 1), WithPeerStreamCap(1))
	_, c1, err := mgr.ConnectSession("a", "peer")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.ConnectSession("b", "peer"); err == nil {
		t.Fatal("second stream passed cap of 1")
	}
	c1()
	_, c2, err := mgr.ConnectSession("b", "peer")
	if err != nil {
		t.Fatalf("released slot not reusable: %v", err)
	}
	c2()
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	if mgr.globalSubs != 0 || len(mgr.peerSubs) != 0 || len(mgr.streams) != 0 {
		t.Fatalf("cancel left state: global=%d peers=%v streams=%d", mgr.globalSubs, mgr.peerSubs, len(mgr.streams))
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time      { return c.t }
func (c *fakeClock) add(d time.Duration) { c.t = c.t.Add(d) }

func newClockedMailbox(c *fakeClock) *mailbox {
	return newMailbox(c.now, 100*time.Millisecond, 400*time.Millisecond, &atomic.Int64{})
}

func newJoinedMailbox(addrs ...string) *mailbox {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.Join(joined(addrs...))
	return mb
}

func eventsOf(frames []eventFrame) []string {
	out := make([]string, len(frames))
	for i, f := range frames {
		out[i] = f.event + " " + f.data
	}
	return out
}

func drained(mb *mailbox) string { return strings.Join(eventsOf(mb.drain()), "|") }

func assertDrain(t *testing.T, mb *mailbox, want string) {
	t.Helper()
	if got := drained(mb); got != want {
		t.Fatalf("drain = %q, want %q", got, want)
	}
}

func assertDrainHas(t *testing.T, mb *mailbox, wantSub, forbidSub, wantSuffix string) {
	t.Helper()
	got := drained(mb)
	if wantSub != "" && !strings.Contains(got, wantSub) {
		t.Fatalf("drain = %q, want substring %q", got, wantSub)
	}
	if forbidSub != "" && strings.Contains(got, forbidSub) {
		t.Fatalf("drain = %q, must not contain %q", got, forbidSub)
	}
	if wantSuffix != "" && !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("drain = %q, want suffix %q", got, wantSuffix)
	}
}

func bump(mb *mailbox, addr string, gen uint64, commit string, tags ...string) {
	mb.Bump(liveseam.Bump{Addr: addr, Gen: gen, Commit: commit, Tags: tags})
}

func secretPatch(mb liveseam.Mailbox, commit string) {
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`)})
}

func joined(addrs ...string) map[string]uint64 {
	out := map[string]uint64{}
	for i, a := range addrs {
		out[a] = uint64(i + 1)
	}
	return out
}

func runCheck(mb *mailbox, ok bool) *liveCheck {
	c := mb.startCheck()
	mb.checked(ok)
	return c
}

func TestMailboxIslandKeepsLatestPerID(t *testing.T) {
	mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
	mb.island("a", "1")
	mb.island("b", "1")
	mb.island("a", "2")
	assertDrain(t, mb, "island "+islandJSON("a", "2")+"|island "+islandJSON("b", "1"))
	assertDrain(t, mb, "")
}

func TestMailboxBumpsMergePerAddress(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	bump(mb, "a", 1, "c1", "t1")
	bump(mb, "a", 1, "c2", "t2", "t1")
	mb.Bump(liveseam.Bump{Addr: "b", Gen: 2, Commit: "c3"})
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["c1","c2"],"r":["t1","t2"]},{"k":"b","x":"c3"}]}`)
}

func TestMailboxDropsStaleGenerations(t *testing.T) {
	mb := newJoinedMailbox("a")
	bump(mb, "a", 2, "c1", "t")
	bump(mb, "z", 1, "c1", "t")
	assertDrain(t, mb, "")
	bump(mb, "a", 1, "c2", "t")
	mb.Join(map[string]uint64{"a": 3})
	assertDrain(t, mb, "")
	bump(mb, "a", 3, "c3", "t")
	assertDrainHas(t, mb, `"c3"`, "", "")
}

func TestMailboxCommitAndTagCaps(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	for i := range maxCommitsPerKey + 1 {
		bump(mb, "a", 1, "c"+strconv.Itoa(i), "t")
	}
	tags := make([]string, maxTagsPerKey+1)
	for i := range tags {
		tags[i] = "t" + strconv.Itoa(i)
	}
	bump(mb, "b", 2, "c", tags...)
	assertDrain(t, mb, `live {"b":[{"k":"a","r":["t"]},{"k":"b","x":"c"}]}`)
}

func TestMailboxOverflowResets(t *testing.T) {
	for name, fill := range map[string]func(*mailbox){
		"addresses": overflowAddresses,
		"patches":   overflowPatches,
		"bytes":     overflowBytes,
	} {
		t.Run(name, func(t *testing.T) {
			mb := newClockedMailbox(&fakeClock{t: time.Unix(0, 0)})
			fill(mb)
			bump(mb, "a", 1, "late")
			assertDrain(t, mb, `live {"r":1}`)
			if mb.liveBytes != 0 || mb.patches != 0 || len(mb.items) != 0 {
				t.Fatalf("after reset counts %d bytes, %d patches, %d items", mb.liveBytes, mb.patches, len(mb.items))
			}
		})
	}
}

func overflowAddresses(mb *mailbox) {
	gens := map[string]uint64{}
	for i := range maxLiveAddrs + 1 {
		gens["a"+strconv.Itoa(i)] = 1
	}
	mb.Join(gens)
	for a := range gens {
		bump(mb, a, 1, "c")
	}
}

func overflowPatches(mb *mailbox) {
	mb.Join(map[string]uint64{"a": 1})
	for i := range maxLivePatches + 1 {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c", Prev: strconv.Itoa(i), Rev: strconv.Itoa(i + 1), Patch: []byte(`{}`)})
	}
}

func overflowBytes(mb *mailbox) {
	mb.Join(map[string]uint64{"a": 1})
	for range 8 {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c", Prev: "1", Rev: "2", Patch: []byte(`"` + strings.Repeat("x", maxLiveBytes/4) + `"`)})
	}
}

func TestMailboxPatchEntry(t *testing.T) {
	mb := newJoinedMailbox("v/1")
	mb.Bump(liveseam.Bump{Addr: "v/1", Gen: 1, Commit: "c1", Prev: "4", Rev: "5", Patch: []byte(`{"n":1}`)})
	assertDrain(t, mb, `live {"b":[{"k":"v/1","x":"c1","r":[],"pv":"4","v":"5","p":{"n":1}}]}`)
}

func TestMailboxClearGoesFirstAndDropsWork(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	bump(mb, "a", 1, "c1", "t")
	bump(mb, "b", 2, "c1", "t")
	mb.island("i", "x")
	mb.Clear([]string{"a"})
	bump(mb, "a", 1, "c2", "t")
	got := eventsOf(mb.drain())
	if len(got) != 3 || got[0] != `live {"clear":["a"]}` || !strings.HasPrefix(got[1], `live {"b":[{"k":"b"`) || strings.Contains(got[1], `"k":"a"`) {
		t.Fatalf("drain = %v, want clear then b's bump then island", got)
	}
}

func TestMailboxCheckHoldsItsAddresses(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	bump(mb, "a", 1, "c1", "t")
	bump(mb, "b", 2, "c1", "t")
	if c := mb.startCheck(); c == nil || c.all || !c.addrs["a"] || c.tick {
		t.Fatalf("startCheck = %+v, want check of a", c)
	}
	if mb.startCheck() != nil {
		t.Fatal("second check started while one runs")
	}
	assertDrainHas(t, mb, `"k":"b"`, `"k":"a"`, "")
	mb.checked(true)
	assertDrainHas(t, mb, `"k":"a"`, "", "")
}

func TestMailboxCheckOwesItsFrame(t *testing.T) {
	for then, want := range map[liveseam.Then]string{liveseam.ThenRecheck: `live {"recheck":1}`, liveseam.ThenReset: `live {"r":1}`} {
		mb := newJoinedMailbox("a")
		mb.Check(nil, then)
		if c := mb.startCheck(); c == nil || !c.all {
			t.Fatalf("startCheck = %+v, want all", c)
		}
		assertDrain(t, mb, "")
		mb.checked(true)
		assertDrain(t, mb, want)
	}
}

func TestMailboxDeferredResetWaitsForTheTimer(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check(nil, liveseam.ThenReset)
	if c := runCheck(mb, false); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want budgeted check", c)
	}
	assertDrain(t, mb, `live {"r":1}`)
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	assertDrain(t, mb, `live {"b":[{"k":"a","x":"c1","r":[],"q":1}]}`)
	if mb.startCheck() != nil {
		t.Fatal("deferred check started before timer")
	}
	mb.tickCheck()
	if c := runCheck(mb, true); c == nil || !c.all || !c.tick {
		t.Fatalf("startCheck after timer = %+v, want budgeted check", c)
	}
	assertDrain(t, mb, "")
}

func TestMailboxIslandsGoAtOnceBumpsArePaced(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	mb.Join(joined("a"))
	bump(mb, "a", 1, "c1")
	if d := mb.delay(); d != 0 {
		t.Fatalf("first bump waits %v", d)
	}
	mb.drain()
	bump(mb, "a", 1, "c2")
	if d := mb.delay(); d != 100*time.Millisecond {
		t.Fatalf("second bump waits %v, want 100ms", d)
	}
	mb.island("i", "x")
	if d := mb.delay(); d != 0 {
		t.Fatalf("island waits %v, want 0", d)
	}
	if got := eventsOf(mb.drain()); len(got) != 2 || !strings.Contains(got[0], `"c2"`) {
		t.Fatalf("drain = %v, want bump and island", got)
	}
}

func TestMailboxIslandByteBudget(t *testing.T) {
	var dropped atomic.Int64
	mb := newMailbox(time.Now, 100*time.Millisecond, 400*time.Millisecond, &dropped)
	mb.island("a", strings.Repeat("x", maxPendingBytes-1))
	mb.island("b", "x")
	if dropped.Load() != 1 || len(mb.drain()) != 1 {
		t.Fatalf("dropped=%d, want 1 drop and 1 frame", dropped.Load())
	}
}

func assertDelay(t *testing.T, mb *mailbox, want time.Duration, label string) {
	t.Helper()
	if got := mb.delay(); got != want {
		t.Fatalf("%s: delay=%v, want %v", label, got, want)
	}
}

func TestPacerAdaptiveWindow(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	gens := map[string]uint64{}
	for n := range 40 {
		gens["a"+strconv.Itoa(n)] = 1
	}
	mb.Join(gens)
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 0, "first bump")
	mb.drain()
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 100*time.Millisecond, "after one flush")
	var last time.Duration
	for range 10 {
		for n := range 40 {
			bump(mb, "a"+strconv.Itoa(n), 1, "c")
		}
		clock.add(mb.delay())
		mb.drain()
		last = mb.pace.window
	}
	if last != 400*time.Millisecond {
		t.Fatalf("burst window = %v, want 400ms", last)
	}
	clock.add(300 * time.Millisecond)
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 100*time.Millisecond, "mid-window")
	mb.drain()
	clock.add(time.Second)
	bump(mb, "a1", 1, "c")
	assertDelay(t, mb, 0, "after quiet")
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("window after quiet = %v, want 100ms", mb.pace.window)
	}
}

func TestPacerShrinksWhenFramesSlowDown(t *testing.T) {
	clock := &fakeClock{t: time.Unix(100, 0)}
	mb := newClockedMailbox(clock)
	mb.pace = pacer{min: 100 * time.Millisecond, max: 400 * time.Millisecond, window: 160 * time.Millisecond, last: clock.t}
	clock.add(350 * time.Millisecond)
	mb.Join(joined("a"))
	bump(mb, "a", 1, "c")
	mb.drain()
	if mb.pace.window != 100*time.Millisecond {
		t.Fatalf("slow bump window = %v, want 100ms", mb.pace.window)
	}
}

func TestSetStaleWindowBounds(t *testing.T) {
	m := NewManager()
	isl, ok := liveseam.IslandsOf(m)
	if !ok {
		t.Fatal("manager not registered with liveseam")
	}
	isl.SetStaleWindow(0, time.Second)
	if lo, hi := m.flushWindow(); lo != defaultFlushMin || hi != defaultFlushMax {
		t.Fatalf("zero min changed window to %v..%v", lo, hi)
	}
	isl.SetStaleWindow(50*time.Millisecond, 10*time.Millisecond)
	if lo, _ := m.flushWindow(); lo != defaultFlushMin {
		t.Fatal("inverted window accepted")
	}
	isl.SetStaleWindow(20*time.Millisecond, 80*time.Millisecond)
	mb, cancel, err := m.connect("s", "")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	if mb.pace.min != 20*time.Millisecond || mb.pace.max != 80*time.Millisecond {
		t.Fatalf("new stream window %v..%v, want 20ms..80ms", mb.pace.min, mb.pace.max)
	}
}

func TestDefaultStaleWindow(t *testing.T) {
	if defaultFlushMin != 25*time.Millisecond || defaultFlushMax != 200*time.Millisecond {
		t.Fatalf("default window %v..%v, want 25ms..200ms", defaultFlushMin, defaultFlushMax)
	}
}

func TestMailboxExplicitCheckBesideAResetSpendsNoBudget(t *testing.T) {
	for name, asks := range map[string][]func(*mailbox){
		"recheck then reset": {
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenRecheck) },
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenReset) },
		},
		"reset then address": {
			func(mb *mailbox) { mb.Check(nil, liveseam.ThenReset) },
			func(mb *mailbox) { mb.Check([]string{"a"}, liveseam.ThenNothing) },
		},
	} {
		mb := newJoinedMailbox("a")
		for _, ask := range asks {
			ask(mb)
		}
		if c := mb.startCheck(); c == nil || c.tick || c.then != liveseam.ThenReset {
			t.Fatalf("%s: startCheck = %+v, want unbudgeted reset", name, c)
		}
	}
}

func TestMailboxCheckReleasesWhatItReviewed(t *testing.T) {
	mb := newJoinedMailbox("a")
	each := func(commit string) { mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Check: true}) }
	each("c1")
	if c := mb.startCheck(); c == nil || !c.addrs["a"] {
		t.Fatalf("startCheck = %+v, want check of a", c)
	}
	each("c2")
	mb.checked(true)
	assertDrainHas(t, mb, `"c1"`, `"c2"`, "")
	if c := mb.startCheck(); c == nil || !c.addrs["a"] {
		t.Fatalf("startCheck = %+v, want check of c2", c)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	assertDrain(t, mb, "")
	if runCheck(mb, true) == nil {
		t.Fatal("explicit check did not start")
	}
	assertDrainHas(t, mb, `"c2"`, "", "")
}

func assertTiers(t *testing.T, mb *mailbox, want ...tier) {
	t.Helper()
	items := mb.items["a"]
	if len(items) != len(want) {
		t.Fatalf("tiers len=%d, want %v", len(items), want)
	}
	for i, w := range want {
		if items[i].tier != w {
			t.Fatalf("tier[%d]=%v, want %v", i, items[i].tier, w)
		}
	}
}

func TestMailboxQueuesOneItemPerTier(t *testing.T) {
	mb := newJoinedMailbox("a")
	bump(mb, "a", 1, "c1", "t")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c2", Tags: []string{"t"}, Check: true})
	mb.startCheck()
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c3", Tags: []string{"t"}, Check: true})
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c3", Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	bump(mb, "a", 1, "c4", "u")
	assertTiers(t, mb, tierFree, tierReview, tierWait)
	mb.checked(true)
	assertTiers(t, mb, tierFree, tierWait)
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["c1","c2"],"r":["t"]}]}`)
	runCheck(mb, true)
	assertDrainHas(t, mb, `"x":["c3","c4"],"r":["t","u"]`, "", "")
	if mb.liveBytes != 0 || mb.patches != 0 || len(mb.items) != 0 || len(mb.order) != 0 {
		t.Fatalf("after drain: bytes=%d patches=%d items=%d order=%v", mb.liveBytes, mb.patches, len(mb.items), mb.order)
	}
}

func TestMailboxResetKeepsARequestedRecheck(t *testing.T) {
	for name, order := range map[string][]liveseam.Then{
		"reset first":   {liveseam.ThenReset, liveseam.ThenRecheck},
		"recheck first": {liveseam.ThenRecheck, liveseam.ThenReset},
	} {
		t.Run(name, func(t *testing.T) {
			mb := newJoinedMailbox("a")
			for _, then := range order {
				mb.Check(nil, then)
			}
			if runCheck(mb, true) == nil {
				t.Fatal("no check started")
			}
			assertDrain(t, mb, `live {"r":1}|live {"recheck":1}`)
		})
	}
}

func TestMailboxPutOffResetHoldsOnlyPatches(t *testing.T) {
	mb := newJoinedMailbox("a")
	patch := func(commit string) {
		mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: commit, Prev: "1", Rev: "2", Patch: []byte(`{}`)})
	}
	mb.Check(nil, liveseam.ThenReset)
	if c := runCheck(mb, false); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want budgeted", c)
	}
	assertDrain(t, mb, `live {"r":1}`)
	patch("p1")
	bump(mb, "a", 1, "c1", "secret")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p1","c1"]}]}`)
	mb.retryBudget()
	if c := mb.startCheck(); c == nil || !c.tick || c.then == liveseam.ThenReset {
		t.Fatalf("retry startCheck = %+v, want budgeted without second reset", c)
	}
	patch("p2")
	bump(mb, "a", 1, "c2", "secret")
	mb.checked(false)
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p2","c2"]}]}|live {"stale":["a"]}`)
	mb.retryBudget()
	if runCheck(mb, true) == nil {
		t.Fatal("retried check did not start")
	}
	assertDrain(t, mb, `live {"fresh":1}`)
}

func TestMailboxUnansweredCheckHoldsWhatItReviewed(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	if c := runCheck(mb, false); c == nil || c.tick {
		t.Fatalf("startCheck = %+v, want explicit", c)
	}
	assertDrain(t, mb, `live {"stale":["a"]}`)
	mb.retryCheck()
	if c := runCheck(mb, true); c == nil || c.tick {
		t.Fatalf("retry = %+v, want explicit outside budget", c)
	}
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func TestMailboxStaleAndFreshFrames(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	unanswered := func(addr string) {
		mb.Check([]string{addr}, liveseam.ThenNothing)
		runCheck(mb, false)
	}
	unanswered("a")
	assertDrain(t, mb, `live {"stale":["a"]}`)
	unanswered("a")
	assertDrain(t, mb, "")
	mb.retryCheck()
	if c := runCheck(mb, false); c == nil || c.all || !c.covers("a") || c.covers("b") {
		t.Fatalf("retry = %+v, want a alone", c)
	}
	assertDrain(t, mb, "")
	unanswered("b")
	assertDrain(t, mb, `live {"stale":["a","b"]}`)
	mb.retryCheck()
	runCheck(mb, true)
	assertDrain(t, mb, `live {"fresh":1}`)
	unanswered("a")
	mb.drain()
	mb.Clear([]string{"a"})
	assertDrain(t, mb, `live {"clear":["a"]}|live {"fresh":1}`)
}

func TestMailboxPutOffTickKeepsWhatAnUnansweredCheckHeld(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	if c := mb.startCheck(); c == nil || c.tick {
		t.Fatalf("startCheck = %+v, want explicit", c)
	}
	mb.tickCheck()
	mb.checked(false)
	if c := runCheck(mb, false); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want queued tick", c)
	}
	assertDrain(t, mb, `live {"stale":["a"]}`)
	mb.retryCheck()
	runCheck(mb, true)
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func TestMailboxFreshWaitsForTheRetry(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, false)
	assertDrain(t, mb, `live {"stale":["a"]}`)
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, true)
	assertDrain(t, mb, "")
	mb.Check([]string{"b"}, liveseam.ThenNothing)
	mb.startCheck()
	mb.retryCheck()
	mb.checked(true)
	assertDrain(t, mb, "")
	if c := runCheck(mb, true); c == nil || !c.retry {
		t.Fatalf("startCheck = %+v, want retry", c)
	}
	assertDrain(t, mb, `live {"fresh":1}`)
}

func TestMailboxFreshWaitsForQueuedExplicitCheck(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check(nil, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	mb.retryCheck()
	mb.startCheck()
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	secretPatch(mb, "c1")
	mb.checked(true)
	assertDrain(t, mb, "")
	if !mb.stale["a"] || mb.stale["b"] {
		t.Fatalf("stale = %v, want only a", mb.stale)
	}
	if c := runCheck(mb, true); c == nil || c.retry || c.tick {
		t.Fatalf("next check = %+v, want explicit", c)
	}
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func TestMailboxFreshDoesNotWaitForPeriodicBudget(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	mb.retryCheck()
	mb.startCheck()
	mb.tickCheck()
	mb.checked(true)
	assertDrain(t, mb, `live {"fresh":1}`)
	runCheck(mb, false)
	assertDrain(t, mb, "")
}

func TestMailboxStaleAddressSendsNoPatchData(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	secretPatch(mb, "c1")
	assertDrainHas(t, mb, `"q":1`, "secret", "")
	mb.retryCheck()
	runCheck(mb, true)
	mb.drain()
	secretPatch(mb, "c2")
	assertDrainHas(t, mb, "secret", "", "")
}

func TestMailboxUnansweredTickHoldsThroughItsExplicitCheck(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.tickCheck()
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want periodic", c)
	}
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	secretPatch(mb, "c1")
	if c := runCheck(mb, false); c == nil || c.tick || !c.covers("a") {
		t.Fatalf("startCheck = %+v, want explicit of a", c)
	}
	assertDrain(t, mb, `live {"stale":["a"]}`)
}

func TestMailboxPutOffTickHoldsAStaleAddressAfterTheRetryQueued(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Bump(liveseam.Bump{Addr: "a", Gen: 1, Commit: "c1", Prev: "1", Rev: "2", Patch: []byte(`{"secret":1}`), Check: true})
	mb.startCheck()
	mb.tickCheck()
	mb.checked(false)
	mb.drain()
	if c := mb.startCheck(); c == nil || !c.tick {
		t.Fatalf("startCheck = %+v, want queued periodic", c)
	}
	mb.retryCheck()
	mb.checked(false)
	assertDrainHas(t, mb, "", "secret", "")
	runCheck(mb, true)
	assertDrainHas(t, mb, "secret", "", `live {"fresh":1}`)
}

func deferBothChecks(t *testing.T, mb *mailbox, tickFirst bool) {
	t.Helper()
	for _, tick := range []bool{tickFirst, !tickFirst} {
		if tick {
			mb.tickCheck()
		} else {
			mb.Check([]string{"a"}, liveseam.ThenNothing)
		}
		if c := runCheck(mb, false); c == nil || c.tick != tick {
			t.Fatalf("tickFirst=%v: got %+v, want tick=%v", tickFirst, c, tick)
		}
	}
}

func TestMailboxRetryKeepsPeriodicWorkBudgeted(t *testing.T) {
	for _, tickFirst := range []bool{false, true} {
		mb := newJoinedMailbox("a", "b")
		deferBothChecks(t, mb, tickFirst)
		assertDrain(t, mb, `live {"stale":["a"]}`)
		mb.retryBudget()
		mb.retryCheck()
		if c := runCheck(mb, true); c == nil || c.tick || !c.covers("a") || c.covers("b") {
			t.Fatalf("tickFirst=%v: explicit retry %+v, want a alone", tickFirst, c)
		}
		assertDrain(t, mb, `live {"fresh":1}`)
		if c := runCheck(mb, true); c == nil || !c.tick || !c.periodic || !c.all {
			t.Fatalf("tickFirst=%v: periodic retry %+v, want budgeted all", tickFirst, c)
		}
	}
}

func TestMailboxUnansweredCheckSendsRecheckOnce(t *testing.T) {
	mb := newJoinedMailbox("a")
	mb.Check(nil, liveseam.ThenRecheck)
	mb.startCheck()
	secretPatch(mb, "c1")
	mb.checked(false)
	assertDrain(t, mb, `live {"recheck":1}|live {"stale":["a"]}`)
	mb.retryCheck()
	runCheck(mb, true)
	assertDrainHas(t, mb, "secret", "recheck", `live {"fresh":1}`)
}

func TestMailboxExplicitRetryPreservesResetGate(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check(nil, liveseam.ThenReset)
	runCheck(mb, false)
	mb.drain()
	mb.Check([]string{"b"}, liveseam.ThenNothing)
	runCheck(mb, false)
	mb.drain()
	mb.retryCheck()
	if c := mb.startCheck(); c == nil || c.tick || c.covers("a") || !c.covers("b") {
		t.Fatalf("retry %+v, want explicit of b", c)
	}
	secretPatch(mb, "before")
	mb.checked(true)
	secretPatch(mb, "after")
	assertDrainHas(t, mb, `"q":1`, "secret", "")
	mb.retryBudget()
	if c := runCheck(mb, true); c == nil || !c.tick || !c.gated || !c.all {
		t.Fatalf("retry %+v, want budgeted reset retry", c)
	}
	secretPatch(mb, "released")
	assertDrainHas(t, mb, "secret", `"r":1`, "")
}

func assertRetryDelay(t *testing.T, mb *mailbox, want time.Duration) {
	t.Helper()
	if _, retry := mb.checked(false); retry == nil || retry.retryDelay(liveRecheckSoon) != want {
		t.Fatalf("retry %+v, want delay %v", retry, want)
	}
}

func TestMailboxEscalatedCheckBacksOff(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.tickCheck()
	mb.startCheck()
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.checked(true)
	for _, seconds := range []time.Duration{5, 10, 20, 40, 60, 60} {
		if c := mb.startCheck(); c == nil || c.tick || !c.covers("a") || c.covers("b") {
			t.Fatalf("escalated check %+v, want a alone", c)
		}
		assertRetryDelay(t, mb, seconds*time.Second)
		mb.tickCheck()
		mb.startCheck()
		assertRetryDelay(t, mb, liveRecheckSoon)
		mb.retryBudget()
		runCheck(mb, true)
		mb.retryCheck()
	}
	runCheck(mb, true)
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	mb.startCheck()
	assertRetryDelay(t, mb, liveRecheckSoon)
}

func TestMailboxPutOffPatchGoesAsAQuietBump(t *testing.T) {
	mb := newJoinedMailbox("a", "b")
	mb.Check(nil, liveseam.ThenReset)
	runCheck(mb, false)
	assertDrain(t, mb, `live {"r":1}`)
	secretPatch(mb, "p1")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":"p1","r":[],"q":1}]}`)
	secretPatch(mb, "p2")
	bump(mb, "a", 1, "c2", "secret")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p2","c2"]}]}`)
	mb.retryBudget()
	secretPatch(mb, "p3")
	if mb.startCheck() == nil {
		t.Fatal("retried check did not start")
	}
	secretPatch(mb, "p4")
	mb.checked(false)
	assertDrain(t, mb, `live {"b":[{"k":"a","x":["p3","p4"],"r":[],"q":1}]}|live {"stale":["a","b"]}`)
	mb.Check([]string{"a"}, liveseam.ThenNothing)
	secretPatch(mb, "p5")
	assertDrain(t, mb, "")
	runCheck(mb, true)
	secretPatch(mb, "p6")
	assertDrain(t, mb, `live {"b":[{"k":"a","x":"p6","r":[],"q":1},{"k":"a","x":"p5","r":[],"pv":"1","v":"2","p":{"secret":1}}]}`)
	mb.retryBudget()
	runCheck(mb, true)
	secretPatch(mb, "p7")
	assertDrainHas(t, mb, `"p":{"secret":1}`, `"q"`, "")
}

type fakeAuthUser struct{ id, email string }

func (u *fakeAuthUser) GetID() string    { return u.id }
func (u *fakeAuthUser) GetEmail() string { return u.email }

type dropFirstN struct {
	Fanout  fanout.Fanout
	Topic   string
	Drop    int
	mu      sync.Mutex
	dropped int
}

func (d *dropFirstN) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == d.Topic {
		d.mu.Lock()
		if d.dropped < d.Drop {
			d.dropped++
			d.mu.Unlock()
			return nil
		}
		d.mu.Unlock()
	}
	return d.Fanout.Publish(ctx, topic, payload)
}

func (d *dropFirstN) Subscribe(topic string, fn func([]byte)) (func(), error) {
	return d.Fanout.Subscribe(topic, fn)
}

type holdRoster struct {
	fanout.Fanout
	entered, release, landed chan struct{}
	once                     sync.Once
	mu                       sync.Mutex
	order                    []int
}

func newHoldRoster(f fanout.Fanout) *holdRoster {
	return &holdRoster{Fanout: f, entered: make(chan struct{}), release: make(chan struct{}), landed: make(chan struct{})}
}

func (h *holdRoster) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == presenceFanoutTopic {
		if _, body, err := fanout.Unwrap(payload); err == nil {
			var msg presenceFanoutMsg
			if json.Unmarshal(body, &msg) == nil {
				if len(msg.Members) > 0 {
					held := false
					h.once.Do(func() { held = true })
					if held {
						close(h.entered)
						<-h.release
						defer close(h.landed)
					}
				}
				h.mu.Lock()
				h.order = append(h.order, len(msg.Members))
				h.mu.Unlock()
			}
		}
	}
	return h.Fanout.Publish(ctx, topic, payload)
}

type cancelGoodbyeFanout struct {
	*holdRoster
	goodbye chan struct{}
}

func (f *cancelGoodbyeFanout) Publish(ctx context.Context, topic string, payload []byte) error {
	if topic == presenceFanoutTopic {
		if _, body, err := fanout.Unwrap(payload); err == nil {
			var msg presenceFanoutMsg
			if json.Unmarshal(body, &msg) == nil && len(msg.Members) == 0 {
				close(f.goodbye)
				<-ctx.Done()
				return ctx.Err()
			}
		}
	}
	return f.holdRoster.Publish(ctx, topic, payload)
}

type unsubscribeSignal struct {
	fanout.Fanout
	island, presence chan struct{}
}

func (f *unsubscribeSignal) Subscribe(topic string, fn func([]byte)) (func(), error) {
	cancel, err := f.Fanout.Subscribe(topic, fn)
	if err != nil {
		return cancel, err
	}
	var ch chan struct{}
	switch topic {
	case islandFanoutTopic:
		ch = f.island
	case presenceFanoutTopic:
		ch = f.presence
	default:
		return cancel, nil
	}
	return func() { cancel(); close(ch) }, nil
}

func waitFor(t *testing.T, deadline time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", what)
}

func awaitSignal(t *testing.T, ch <-chan struct{}, d time.Duration, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func twoManagersOnOneBus(t *testing.T, heartbeat, ttl time.Duration) (a, b *Manager, f *fanout.InProcess, stopA, stopB func()) {
	t.Helper()
	bus := fanout.NewInProcess()
	ra, rb := NewManager(), NewManager()
	sa, err := ra.SetFanout(bus)
	if err != nil {
		t.Fatalf("SetFanout A: %v", err)
	}
	sb, err := rb.SetFanout(bus)
	if err != nil {
		sa()
		t.Fatalf("SetFanout B: %v", err)
	}
	ra.reconfigurePresence(heartbeat, ttl)
	rb.reconfigurePresence(heartbeat, ttl)
	return ra, rb, bus, sa, sb
}

func fanoutManager(t *testing.T) (*Manager, func()) {
	t.Helper()
	m := NewManager()
	stop, err := m.SetFanout(fanout.NewInProcess())
	if err != nil {
		t.Fatal(err)
	}
	m.reconfigurePresence(time.Hour, time.Hour)
	return m, stop
}

func panickyHook(bad string, fired *[]string) func(string) {
	return func(topic string) {
		*fired = append(*fired, topic)
		if topic == bad {
			panic("app hook failed for " + topic)
		}
	}
}

func seedFullRemoteRosters(m *Manager, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range maxRemoteRosterTopics {
		topic := "t:" + strconv.Itoa(i)
		entry := remoteRosterEntry{members: []PresenceMember{{UserID: "u"}}, expiresAt: now.Add(time.Hour)}
		touched := now
		if i == 0 {
			entry.expiresAt = now.Add(-time.Second)
			touched = now.Add(-time.Minute)
		}
		m.remoteRosters[topic] = map[string]remoteRosterEntry{"r1": entry}
		m.remoteRosterTouch[topic] = touched
	}
}

func fillRemoteTopics(m *Manager, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range maxRemoteRosterTopics {
		topic := "t:" + strconv.Itoa(i)
		m.remoteRosters[topic] = map[string]remoteRosterEntry{
			"r1": {members: []PresenceMember{{UserID: "u" + strconv.Itoa(i)}}, expiresAt: now.Add(time.Hour)},
		}
		m.remoteRosterTouch[topic] = now.Add(-time.Duration(maxRemoteRosterTopics-i) * time.Second)
	}
}

func serveDeclared(t *testing.T, m *Manager, declared ...string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ServeSSEWithPresence(w, r, PresenceIdentity{UserID: "u1"}, PresenceTopics{
			Declared:  declared,
			Requested: ParsePresenceTopics(r.URL.Query().Get("presence")),
		})
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func connectSSE(t *testing.T, rawURL string) {
	t.Helper()
	resp, cancel := openStream(t, rawURL)
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = resp.Body.Close() })
}

func TestPresenceJoinAddsToRoster(t *testing.T) {
	m := NewManager()
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:42"}).Leave()
	if r := m.PresenceRoster("doc:42"); len(r) != 1 || r[0].UserID != "u1" || r[0].DisplayName != "Alice" {
		t.Fatalf("unexpected roster: %+v", r)
	}
}

func TestPresenceLeaveRemovesMember(t *testing.T) {
	m := NewManager()
	m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:42"}).Leave()
	if got := m.PresenceRoster("doc:42"); len(got) != 0 {
		t.Errorf("expected empty roster after leave, got %+v", got)
	}
}

func TestPresenceMultiTabRefCount(t *testing.T) {
	m := NewManager()
	id := PresenceIdentity{UserID: "u1", DisplayName: "Alice"}
	h1 := m.PresenceJoin("sess-1", id, []string{"doc:42"})
	h2 := m.PresenceJoin("sess-2", id, []string{"doc:42"})
	if len(m.PresenceRoster("doc:42")) != 1 {
		t.Fatal("same user should dedup to 1")
	}
	h1.Leave()
	if len(m.PresenceRoster("doc:42")) != 1 {
		t.Fatal("member must persist until last tab leaves")
	}
	h2.Leave()
	if got := m.PresenceRoster("doc:42"); len(got) != 0 {
		t.Errorf("roster must be empty after last tab leaves: %+v", got)
	}
}

func TestPresenceAnonymousHandled(t *testing.T) {
	m := NewManager()
	defer m.PresenceJoin("sess-anon", PresenceIdentity{}, []string{"room"}).Leave()
	r := m.PresenceRoster("room")
	if len(r) != 1 || !strings.HasPrefix(r[0].UserID, "anon:") || !strings.HasPrefix(r[0].DisplayName, "Guest ") {
		t.Fatalf("unexpected anonymous member: %+v", r)
	}
}

func TestPresenceMultipleTopics(t *testing.T) {
	m := NewManager()
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "A"}, []string{"a", "b"}).Leave()
	if r := m.PresenceRoster("a"); len(r) != 1 || r[0].UserID != "u1" {
		t.Errorf("topic a = %+v", r)
	}
	if r := m.PresenceRoster("b"); len(r) != 1 || r[0].UserID != "u1" {
		t.Errorf("topic b = %+v", r)
	}
	if r := m.PresenceRoster("c"); len(r) != 0 {
		t.Errorf("topic c = %+v, want empty", r)
	}
}

func TestParsePresenceTopicsBounds(t *testing.T) {
	if got := ParsePresenceTopics(""); got != nil {
		t.Errorf("empty = %v, want nil", got)
	}
	if got := ParsePresenceTopics("a,b,a"); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("dedup = %v", got)
	}
	if got := ParsePresenceTopics("ok," + strings.Repeat("x", maxPresenceTopicLen+1)); len(got) != 1 || got[0] != "ok" {
		t.Errorf("oversize = %v", got)
	}
	many := make([]string, maxPresenceTopics+5)
	for i := range many {
		many[i] = "t" + string(rune('a'+i%26)) + string(rune('0'+i))
	}
	if got := ParsePresenceTopics(strings.Join(many, ",")); len(got) > maxPresenceTopics {
		t.Errorf("count = %d, want <= %d", len(got), maxPresenceTopics)
	}
}

func TestPresenceIdentityServerDerived(t *testing.T) {
	ctx := handler.SetUser(context.Background(), &fakeAuthUser{id: "real-alice", email: "alice@test.com"})
	id := PresenceIdentityFromContext(ctx)
	if id.UserID != "real-alice" || id.DisplayName != "alice@test.com" {
		t.Fatalf("identity = %+v", id)
	}
	m := NewManager()
	defer m.PresenceJoin("sess-1", id, []string{"doc:42"}).Leave()
	if r := m.PresenceRoster("doc:42"); len(r) != 1 || r[0].UserID != "real-alice" {
		t.Fatalf("SPOOF: roster = %+v", r)
	}
}

func TestPresenceIdentityNoUserAnonymous(t *testing.T) {
	if id := PresenceIdentityFromContext(context.Background()); id.UserID != "" {
		t.Errorf("empty ctx yielded %+v", id)
	}
}

type idOnlyUser string

func (u idOnlyUser) GetID() string { return string(u) }

type panicCtxComp struct{ twoSections }

func (panicCtxComp) RenderCtx(context.Context) render.HTML { panic("boom") }

func TestIdentityAndShellFallbacks(t *testing.T) {
	bg := context.Background()
	for _, tc := range []struct {
		user           any
		wantID, wantPI string
	}{
		{&fakeAuthUser{id: "u1", email: "u1@test.com"}, "u1", "u1"},
		{idOnlyUser("u2"), "u2", ""},
		{&fakeAuthUser{email: "ghost@test.com"}, "", ""},
		{"not a user", "", ""},
		{nil, "", ""},
	} {
		ctx := handler.SetUser(bg, tc.user)
		if got, pi := UserIDFromContext(ctx), PresenceIdentityFromContext(ctx); got != tc.wantID || pi.UserID != tc.wantPI {
			t.Errorf("%#v: UserIDFromContext = %q, presence identity %+v; want %q and %q", tc.user, got, pi, tc.wantID, tc.wantPI)
		}
	}
	if got := UserIDFromContext(bg); got != "" {
		t.Errorf("UserIDFromContext without a user = %q", got)
	}
	var none *Island
	if none.Render() != "" || none.RenderCtx(bg) != "" {
		t.Error("a nil island renders nothing")
	}
	const shell = `<div data-island="a&quot;b"></div>`
	if got := NewIsland(`a"b`, nil).RenderCtx(bg); got != shell {
		t.Errorf("island without a component = %s, want %s", got, shell)
	}
	if got := NewIsland(`a"b`, panicCtxComp{}).RenderCtx(bg); got != shell {
		t.Errorf("island whose component panics = %s, want the empty shell %s", got, shell)
	}
}

func TestManagerCallbacksCanBeRemoved(t *testing.T) {
	m := NewManager()
	var events []string
	m.SetOnPresenceChange(func(topic string) { events = append(events, topic) })
	m.SetOnPresenceChange(nil)
	m.PresenceJoin("s1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	if len(events) != 0 {
		t.Errorf("a removed presence callback still fired: %v", events)
	}
	topics := PresenceTopics{Declared: []string{"doc:1"}, Requested: []string{"doc:2"}}
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "doc:2" })
	if got := m.admitTopics(context.Background(), topics); !slices.Equal(got, []string{"doc:2"}) {
		t.Errorf("gated topics = %v, want [doc:2]", got)
	}
	m.SetAuthorizeTopic(nil)
	if got := m.admitTopics(context.Background(), topics); !slices.Equal(got, []string{"doc:1"}) {
		t.Errorf("ungated topics = %v, want the declared [doc:1]", got)
	}
	if got := m.PresenceSessions(""); got != nil {
		t.Errorf("PresenceSessions(\"\") = %v, want nil", got)
	}
	if got := m.PresenceSessions("nobody"); got == nil || len(got) != 0 {
		t.Errorf("PresenceSessions(\"nobody\") = %#v, want an empty list", got)
	}
	if stop, err := m.SetFanout(nil); stop != nil || err == nil || err.Error() != "island: SetFanout: nil fanout" {
		t.Errorf("SetFanout(nil) = %v, want the nil-fanout refusal", err)
	}
}

func TestPresenceRosterSorted(t *testing.T) {
	m := NewManager()
	_ = m.PresenceJoin("s1", PresenceIdentity{UserID: "charlie", DisplayName: "C"}, []string{"t"})
	_ = m.PresenceJoin("s2", PresenceIdentity{UserID: "alpha", DisplayName: "A"}, []string{"t"})
	_ = m.PresenceJoin("s3", PresenceIdentity{UserID: "bravo", DisplayName: "B"}, []string{"t"})
	r := m.PresenceRoster("t")
	if len(r) != 3 || r[0].UserID != "alpha" || r[1].UserID != "bravo" || r[2].UserID != "charlie" {
		t.Fatalf("roster = %+v, want sorted", r)
	}
}

func TestPresenceSessionsForTopic(t *testing.T) {
	m := NewManager()
	_ = m.PresenceJoin("sess-b", PresenceIdentity{UserID: "u2"}, []string{"t"})
	_ = m.PresenceJoin("sess-a", PresenceIdentity{UserID: "u1"}, []string{"t"})
	_ = m.PresenceJoin("sess-c", PresenceIdentity{UserID: "u3"}, []string{"other"})
	if got := m.PresenceSessions("t"); !slices.Equal(got, []string{"sess-a", "sess-b"}) {
		t.Errorf("sessions = %v, want [sess-a sess-b]", got)
	}
}

func TestPresenceOnChangeFires(t *testing.T) {
	m := NewManager()
	var events []string
	m.SetOnPresenceChange(func(topic string) { events = append(events, topic) })
	m.PresenceJoin("s1", PresenceIdentity{UserID: "u1"}, []string{"doc:1", "doc:2"}).Leave()
	if len(events) != 4 {
		t.Fatalf("got %d change events (%v), want 4", len(events), events)
	}
}

func TestPresenceDedupByUserID(t *testing.T) {
	m := NewManager()
	id := PresenceIdentity{UserID: "shared-user", DisplayName: "Same Person"}
	_ = m.PresenceJoin("sess-1", id, []string{"t"})
	_ = m.PresenceJoin("sess-2", id, []string{"t"})
	if len(m.PresenceRoster("t")) != 1 {
		t.Errorf("expected 1 deduped member")
	}
}

func TestPresenceJoinNoTopicsReturnsNil(t *testing.T) {
	if h := NewManager().PresenceJoin("s1", PresenceIdentity{UserID: "u1"}, nil); h != nil {
		t.Errorf("expected nil handle, got %v", h)
	}
	var nilHandle *PresenceHandle
	nilHandle.Leave()
}

func TestPresenceRosterEmptyTopic(t *testing.T) {
	if got := NewManager().PresenceRoster(""); got != nil {
		t.Errorf("empty topic = %v, want nil", got)
	}
}

func TestPresenceFanoutJoinVisibleCrossReplica(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees A's member", func() bool {
		r := b.PresenceRoster("doc:1")
		return len(r) == 1 && r[0].UserID == "u1"
	})
}

func TestPresenceFanoutLeaveDropsCrossReplica(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	h := a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"})
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	h.Leave()
	waitFor(t, time.Second, "B drops member", func() bool { return len(b.PresenceRoster("doc:1")) == 0 })
}

func TestPresenceFanoutDeathExpiresByTTL(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 20*time.Millisecond, 80*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	a.haltPresenceHeartbeat()
	waitFor(t, 2*time.Second, "B expires member", func() bool { return len(b.PresenceRoster("doc:1")) == 0 })
}

func TestTTLExpiryFiresPresenceChange(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 20*time.Millisecond, 80*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	var fired atomic.Int32
	b.SetOnPresenceChange(func(topic string) {
		if topic == "doc:1" {
			fired.Add(1)
		}
	})
	a.haltPresenceHeartbeat()
	waitFor(t, 2*time.Second, "TTL expiry fires hook", func() bool {
		return fired.Load() > 0 && len(b.PresenceRoster("doc:1")) == 0
	})
}

func TestCapEvictOfExpiredFiresChange(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	seedFullRemoteRosters(m, time.Now())
	var fired []string
	m.SetOnPresenceChange(func(topic string) { fired = append(fired, topic) })
	m.mergeRemotePresence("r2", presenceFanoutMsg{ReplicaID: "r2", Topic: "new", Members: []PresenceMember{{UserID: "u2"}}})
	if !slices.Contains(fired, "t:0") {
		t.Fatalf("OnPresenceChange fired %v, want t:0", fired)
	}
}

func TestPresenceFanoutGracefulLeavePrompt(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 5*time.Second)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	stopA()
	waitFor(t, time.Second, "B drops A on graceful leave", func() bool { return len(b.PresenceRoster("doc:1")) == 0 })
}

func TestPresenceFanoutHeartbeatReconverges(t *testing.T) {
	drop := &dropFirstN{Fanout: fanout.NewInProcess(), Topic: presenceFanoutTopic, Drop: 1}
	a, b := NewManager(), NewManager()
	stopA, err := a.SetFanout(drop)
	if err != nil {
		t.Fatal(err)
	}
	defer stopA()
	stopB, err := b.SetFanout(drop)
	if err != nil {
		t.Fatal(err)
	}
	defer stopB()
	a.reconfigurePresence(40*time.Millisecond, 200*time.Millisecond)
	b.reconfigurePresence(40*time.Millisecond, 200*time.Millisecond)
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "heartbeat heals dropped announce", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
}

func TestPresenceFanoutOnChangeFiresOnRemote(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	var mu sync.Mutex
	var firedOn []string
	b.SetOnPresenceChange(func(topic string) {
		mu.Lock()
		firedOn = append(firedOn, topic)
		mu.Unlock()
	})
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:9"}).Leave()
	waitFor(t, time.Second, "B hook fires for doc:9", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Contains(firedOn, "doc:9")
	})
}

func TestPresenceFanoutMergedRosterDedup(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	id := PresenceIdentity{UserID: "shared", DisplayName: "Same Person"}
	defer a.PresenceJoin("sess-a", id, []string{"doc:5"}).Leave()
	defer b.PresenceJoin("sess-b", id, []string{"doc:5"}).Leave()
	waitFor(t, time.Second, "deduped merged roster", func() bool {
		r := b.PresenceRoster("doc:5")
		return len(r) == 1 && r[0].UserID == "shared"
	})
}

func TestPresenceFanoutNoFanoutByteIdentical(t *testing.T) {
	m := NewManager()
	if m.PresenceRoster("") != nil {
		t.Fatal("empty topic must yield nil")
	}
	defer m.PresenceJoin("s1", PresenceIdentity{UserID: "zeta", DisplayName: "Z"}, []string{"t"}).Leave()
	defer m.PresenceJoin("s2", PresenceIdentity{UserID: "alpha", DisplayName: "A"}, []string{"t"}).Leave()
	r := m.PresenceRoster("t")
	if len(r) != 2 || r[0].UserID != "alpha" || r[1].UserID != "zeta" {
		t.Fatalf("roster = %+v", r)
	}
	m.mu.RLock()
	remote := m.remoteRosters
	m.mu.RUnlock()
	if remote != nil {
		t.Errorf("remoteRosters must be nil without fanout")
	}
}

func TestPresenceFanoutStopDetachesCleanly(t *testing.T) {
	a, _, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	stopA()
	stopB()
	a.mu.RLock()
	ok := a.presenceDone == nil && a.remoteRosters == nil && a.presenceSend == nil
	a.mu.RUnlock()
	if !ok {
		t.Fatal("presence fanout state not cleared after stop")
	}
	if _, err := a.SetFanout(fanout.NewInProcess()); err != nil {
		t.Fatalf("re-attach after stop: %v", err)
	}
}

func TestPresenceFanoutRosterExcludesExpired(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1"}, []string{"doc:7"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:7")) == 1 })
	b.mu.Lock()
	if b.remoteRosters["doc:7"] == nil {
		b.remoteRosters["doc:7"] = map[string]remoteRosterEntry{}
	}
	b.remoteRosters["doc:7"]["stale-replica"] = remoteRosterEntry{
		members:   []PresenceMember{{UserID: "ghost", DisplayName: "G"}},
		expiresAt: time.Now().Add(-time.Hour),
	}
	b.mu.Unlock()
	for _, mem := range b.PresenceRoster("doc:7") {
		if mem.UserID == "ghost" {
			t.Errorf("expired remote member appeared: %+v", mem)
		}
	}
}

func TestPresenceFanoutAnnouncementCarriesNoSessionID(t *testing.T) {
	a, _, f, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, 200*time.Millisecond)
	defer stopA()
	defer stopB()
	var captured []byte
	var mu sync.Mutex
	cancel, _ := f.Subscribe(presenceFanoutTopic, func(payload []byte) {
		mu.Lock()
		captured = append([]byte(nil), payload...)
		mu.Unlock()
	})
	defer cancel()
	defer a.PresenceJoin("sess-secret", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "announcement observed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return captured != nil
	})
	mu.Lock()
	s := string(captured)
	mu.Unlock()
	if strings.Contains(s, "sess-secret") || !strings.Contains(s, "u1") || !strings.Contains(s, "Alice") {
		t.Errorf("unexpected announcement: %s", s)
	}
}

func TestLeaveOverExpiredFiresChange(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	m.mu.Lock()
	m.remoteRosters["doc:1"] = map[string]remoteRosterEntry{
		"r1": {members: []PresenceMember{{UserID: "u1"}}, expiresAt: time.Now().Add(-time.Second)},
	}
	m.remoteRosterTouch["doc:1"] = time.Now().Add(-time.Minute)
	m.mu.Unlock()
	var fired []string
	m.SetOnPresenceChange(func(topic string) { fired = append(fired, topic) })
	m.mergeRemotePresence("r1", presenceFanoutMsg{ReplicaID: "r1", Topic: "doc:1"})
	if !slices.Contains(fired, "doc:1") {
		t.Fatalf("OnPresenceChange fired %v, want doc:1", fired)
	}
}

func TestFanoutStopContextAlreadyExpired(t *testing.T) {
	h := newHoldRoster(fanout.NewInProcess())
	close(h.release)
	m := NewManager()
	stop, err := m.SetFanoutContext(h)
	if err != nil {
		t.Fatal(err)
	}
	defer m.PresenceJoin("session", PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for range 64 {
		if err := stop(expired); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("stop(expired) = %v, want DeadlineExceeded", err)
		}
	}
	if err := stop(context.Background()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("later stop = %v, want DeadlineExceeded", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if slices.Contains(h.order, 0) {
		t.Fatalf("goodbye sent after context ended: %v", h.order)
	}
}

func TestFanoutStopReportsInterruptedGoodbye(t *testing.T) {
	f := &cancelGoodbyeFanout{holdRoster: newHoldRoster(fanout.NewInProcess()), goodbye: make(chan struct{})}
	release := sync.OnceFunc(func() { close(f.release) })
	defer release()
	m := NewManager()
	stop, err := m.SetFanoutContext(f)
	if err != nil {
		t.Fatal(err)
	}
	defer m.PresenceJoin("session", PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	awaitSignal(t, f.entered, 2*time.Second, "queued roster")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- stop(ctx) }()
	release()
	awaitSignal(t, f.goodbye, 2*time.Second, "goodbye Publish")
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "island fanout stop interrupted") {
			t.Errorf("stop = %v, want interrupted wrapping Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stop did not return")
	}
}

func TestFanoutStopUnsubscribesBeforeQueuedRosters(t *testing.T) {
	bus := fanout.NewInProcess()
	h := newHoldRoster(bus)
	f := &unsubscribeSignal{Fanout: h, island: make(chan struct{}), presence: make(chan struct{})}
	m := NewManager()
	stop, err := m.SetFanoutContext(f)
	if err != nil {
		t.Fatal(err)
	}
	ch, unsub := m.Subscribe("session")
	defer unsub()
	defer m.PresenceJoin("session", PresenceIdentity{UserID: "user"}, []string{"doc:1"}).Leave()
	awaitSignal(t, h.entered, 2*time.Second, "roster Publish")
	stopped := make(chan error, 1)
	go func() { stopped <- stop(context.Background()) }()
	defer func() {
		close(h.release)
		select {
		case err := <-stopped:
			if err != nil {
				t.Errorf("stop = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Error("stop did not return")
		}
	}()
	awaitSignal(t, f.island, 2*time.Second, "island unsubscribe")
	awaitSignal(t, f.presence, 2*time.Second, "presence unsubscribe")
	body, _ := json.Marshal(islandFanoutMsg{SessionID: "session", IslandID: "isl", HTML: "<p>late</p>"})
	if err := bus.Publish(context.Background(), islandFanoutTopic, fanout.Wrap("peer", body)); err != nil {
		t.Fatal(err)
	}
	select {
	case upd := <-ch:
		t.Fatalf("peer update arrived after stop began: %+v", upd)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStopGoodbyeLandsLast(t *testing.T) {
	h := newHoldRoster(fanout.NewInProcess())
	m := NewManager()
	stop, err := m.SetFanout(h)
	if err != nil {
		t.Fatal(err)
	}
	m.reconfigurePresence(time.Hour, time.Hour)
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"}).Leave()
	awaitSignal(t, h.entered, 2*time.Second, "join roster Publish")
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(100 * time.Millisecond):
	}
	close(h.release)
	awaitSignal(t, stopped, 5*time.Second, "stop return")
	awaitSignal(t, h.landed, 2*time.Second, "held roster")
	h.mu.Lock()
	order := append([]int(nil), h.order...)
	h.mu.Unlock()
	if len(order) == 0 || order[len(order)-1] != 0 {
		t.Fatalf("order = %v, want goodbye (0) last", order)
	}
}

func TestAuthorizeTopic_NilHookKeepsJoined(t *testing.T) {
	if got := NewManager().filterAuthorizedTopics(context.Background(), []string{"a", "b"}); len(got) != 2 {
		t.Fatalf("nil hook got %v, want 2", got)
	}
}

func TestAuthorizeTopic_FiltersTopics(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:public" })
	if got := m.filterAuthorizedTopics(context.Background(), []string{"room:public", "room:secret"}); !slices.Equal(got, []string{"room:public"}) {
		t.Fatalf("got %v, want [room:public]", got)
	}
}

func TestAuthorizeTopic_UnauthorizedTopicHasNoRoster(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:public" })
	topics := m.filterAuthorizedTopics(context.Background(), []string{"room:public", "room:secret"})
	defer m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1", DisplayName: "alice@x.com"}, topics).Leave()
	if len(m.PresenceRoster("room:public")) != 1 {
		t.Fatal("authorized topic missing")
	}
	if len(m.PresenceRoster("room:secret")) != 0 || len(m.PresenceSessions("room:secret")) != 0 {
		t.Fatal("SECURITY: unauthorized topic leaked roster or sessions")
	}
}

func TestAuthorizeTopic_AllRejectedIsSafe(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(context.Context, string) bool { return false })
	topics := m.filterAuthorizedTopics(context.Background(), []string{"a", "b"})
	if len(topics) != 0 {
		t.Fatalf("got %v, want empty", topics)
	}
	m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1"}, topics).Leave()
}

func TestServeSSEWithPresence_AuthorizeTopicGate(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:public" })
	base := serveDeclared(t, m)
	connectSSE(t, base+"?session=sess-1&presence=room:public,room:secret")
	waitFor(t, 5*time.Second, "authorized topic joins", func() bool { return len(m.PresenceRoster("room:public")) == 1 })
	if len(m.PresenceRoster("room:secret")) != 0 || len(m.PresenceSessions("room:secret")) != 0 {
		t.Fatal("SECURITY: unauthorized topic leaked via ServeSSEWithPresence")
	}
	if r := m.PresenceRoster("room:public"); len(r) != 1 || r[0].UserID != "u1" {
		t.Fatalf("authorized roster = %v, want [u1]", r)
	}
}

func TestServeSSEWithPresence_PanickingHookLeaksNoSubscription(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(context.Context, string) bool { panic("boom") })
	base := serveDeclared(t, m)
	if resp, err := http.Get(base + "?session=leak-sess&presence=room:x"); err == nil {
		resp.Body.Close()
	}
	waitFor(t, 2*time.Second, "no ghost stream entry", func() bool {
		m.mu.RLock()
		_, leaked := m.streams["leak-sess"]
		m.mu.RUnlock()
		return !leaked
	})
}

func seedRemotePair(m *Manager, expiresAt time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, topic := range []string{"doc:1", "doc:2"} {
		m.remoteRosters[topic] = map[string]remoteRosterEntry{
			"r1": {members: []PresenceMember{{UserID: "u1"}}, expiresAt: expiresAt},
		}
		m.remoteRosterTouch[topic] = time.Now().Add(-time.Minute)
	}
}

func TestExpirySweepRecoversHookPanic(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	seedRemotePair(m, time.Now().Add(-time.Second))
	var fired []string
	m.SetOnPresenceChange(panickyHook("doc:1", &fired))
	m.presenceBeat()
	if !slices.Contains(fired, "doc:2") {
		t.Fatalf("hook fired %v, panic on doc:1 skipped doc:2", fired)
	}
}

func TestRemoteMergeRecoversHookPanic(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	seedFullRemoteRosters(m, time.Now())
	var fired []string
	m.SetOnPresenceChange(panickyHook("t:0", &fired))
	m.mergeRemotePresence("r2", presenceFanoutMsg{ReplicaID: "r2", Topic: "new", Members: []PresenceMember{{UserID: "u2"}}})
	if !slices.Contains(fired, "t:0") || !slices.Contains(fired, "new") {
		t.Fatalf("hook fired %v, want t:0 and new", fired)
	}
}

func TestFanoutStopRecoversHookPanic(t *testing.T) {
	m, stop := fanoutManager(t)
	seedRemotePair(m, time.Now().Add(time.Hour))
	var fired []string
	m.SetOnPresenceChange(panickyHook("doc:1", &fired))
	stop()
	if !slices.Contains(fired, "doc:2") {
		t.Fatalf("hook fired %v, panic on doc:1 skipped doc:2", fired)
	}
}

func TestNilHookRefusesRequestedTopic(t *testing.T) {
	m := NewManager()
	connectSSE(t, serveDeclared(t, m, "doc:1")+"?session=sess-1&presence=doc:2")
	waitFor(t, 3*time.Second, "declared topic joins", func() bool { return len(m.PresenceRoster("doc:1")) == 1 })
	if len(m.PresenceRoster("doc:2")) != 0 || len(m.PresenceSessions("doc:2")) != 0 {
		t.Fatal("SECURITY: requested topic joined with nil hook")
	}
}

func TestHookGatesDeclaredTopics(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "doc:2" })
	connectSSE(t, serveDeclared(t, m, "doc:1")+"?session=sess-1&presence=doc:2")
	waitFor(t, 3*time.Second, "authorized requested topic joins", func() bool { return len(m.PresenceRoster("doc:2")) == 1 })
	if r := m.PresenceRoster("doc:1"); len(r) != 0 {
		t.Fatalf("declared topic refused by hook joined: %v", r)
	}
}

func TestDeclaredTopicsBounded(t *testing.T) {
	m := NewManager()
	m.SetAuthorizeTopic(func(context.Context, string) bool { return true })
	got := m.admitTopics(context.Background(), PresenceTopics{
		Declared:  []string{"a", "a", string(make([]byte, maxPresenceTopicLen+1))},
		Requested: []string{"a", "b"},
	})
	if !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("admitted = %q, want [a b]", got)
	}
	many := make([]string, 0, 2*maxPresenceTopics)
	for i := range 2 * maxPresenceTopics {
		many = append(many, "t"+string(rune('A'+i)))
	}
	if got := m.admitTopics(context.Background(), PresenceTopics{Declared: many}); len(got) != maxPresenceTopics {
		t.Fatalf("admitted %d topics, want %d", len(got), maxPresenceTopics)
	}
}

func TestSetFanoutStartsHeartbeat(t *testing.T) {
	m := NewManager()
	stop, err := m.SetFanout(fanout.NewInProcess())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	m.mu.RLock()
	hb := m.presenceHeartbeat
	m.mu.RUnlock()
	if hb != defaultPresenceHeartbeat {
		t.Fatalf("heartbeat = %v, want %v", hb, defaultPresenceHeartbeat)
	}
}

func TestDetachFanoutNotifiesViewers(t *testing.T) {
	a, b, _, stopA, stopB := twoManagersOnOneBus(t, 50*time.Millisecond, time.Second)
	defer stopA()
	var mu sync.Mutex
	var fired []string
	b.SetOnPresenceChange(func(topic string) {
		mu.Lock()
		fired = append(fired, topic)
		mu.Unlock()
	})
	defer a.PresenceJoin("sess-a1", PresenceIdentity{UserID: "u1", DisplayName: "Alice"}, []string{"doc:1"}).Leave()
	waitFor(t, time.Second, "B sees member", func() bool { return len(b.PresenceRoster("doc:1")) == 1 })
	mu.Lock()
	fired = nil
	mu.Unlock()
	stopB()
	if len(b.PresenceRoster("doc:1")) != 0 {
		t.Fatal("roster not empty after detach")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(fired, "doc:1") {
		t.Fatalf("OnPresenceChange after detach = %v, want doc:1", fired)
	}
}

func TestPresenceHooksConcurrentSetAndRead(t *testing.T) {
	m := NewManager()
	ctx := context.Background()
	allow := func(context.Context, string) bool { return true }
	deny := func(context.Context, string) bool { return false }
	cb := func(string) {}
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() { m.SetAuthorizeTopic(allow) })
		wg.Go(func() { m.SetAuthorizeTopic(deny) })
		wg.Go(func() { m.SetOnPresenceChange(cb) })
		wg.Go(func() { _ = m.filterAuthorizedTopics(ctx, []string{"a", "b"}) })
	}
	wg.Wait()
}

func TestLeaveNotOvertakenByHeartbeat(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	h := m.PresenceJoin("sess-1", PresenceIdentity{UserID: "u1"}, []string{"doc:1"})
	var mu sync.Mutex
	var sent []presenceFanoutMsg
	var calls int
	left := make(chan struct{})
	m.mu.Lock()
	m.presenceSend = func(raw []byte) {
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			go func() { h.Leave(); close(left) }()
			select {
			case <-left:
			case <-time.After(200 * time.Millisecond):
			}
		}
		_, body, err := fanout.Unwrap(raw)
		var msg presenceFanoutMsg
		if err != nil || json.Unmarshal(body, &msg) != nil {
			t.Errorf("decode presence msg: %v", err)
			return
		}
		mu.Lock()
		sent = append(sent, msg)
		mu.Unlock()
	}
	m.mu.Unlock()
	m.broadcastAllLocalTopics()
	<-left
	mu.Lock()
	defer mu.Unlock()
	if len(sent) == 0 || len(sent[len(sent)-1].Members) != 0 {
		t.Fatalf("last announcement must be empty, got %v", sent)
	}
}

func TestPresenceLeavesRevokedTopic(t *testing.T) {
	m := NewManager(WithSSEHeartbeat(50 * time.Millisecond))
	var revoked atomic.Bool
	m.SetAuthorizeTopic(func(_ context.Context, topic string) bool { return topic == "room:a" && !revoked.Load() })
	connectSSE(t, serveDeclared(t, m)+"?session=sess-1&presence=room:a")
	waitFor(t, 3*time.Second, "viewer joins room:a", func() bool { return len(m.PresenceRoster("room:a")) == 1 })
	revoked.Store(true)
	waitFor(t, 3*time.Second, "SECURITY: revoked viewer leaves room:a", func() bool { return len(m.PresenceRoster("room:a")) == 0 })
}

func TestTopicCapKeepsLiveTopics(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	fillRemoteTopics(m, time.Now())
	var fired []string
	m.SetOnPresenceChange(func(topic string) { fired = append(fired, topic) })
	for i := range 64 {
		m.mergeRemotePresence("flood", presenceFanoutMsg{ReplicaID: "flood", Topic: "x:" + strconv.Itoa(i), Members: []PresenceMember{{UserID: "f"}}})
	}
	for i := range maxRemoteRosterTopics {
		if len(m.PresenceRoster("t:"+strconv.Itoa(i))) != 1 {
			t.Fatalf("SECURITY: live topic t:%d evicted by flood", i)
		}
	}
	if len(m.PresenceRoster("x:0")) != 0 || len(fired) != 0 {
		t.Errorf("flood admitted topic or fired hooks: fired=%v", fired)
	}
	m.mu.RLock()
	n := len(m.remoteRosters)
	m.mu.RUnlock()
	if n > maxRemoteRosterTopics {
		t.Errorf("remote table grew to %d past cap %d", n, maxRemoteRosterTopics)
	}
}

func TestTopicCapReclaimsOnlyExpired(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	now := time.Now()
	fillRemoteTopics(m, now)
	m.mu.Lock()
	m.remoteRosters["t:0"]["r0"] = remoteRosterEntry{members: []PresenceMember{{UserID: "old"}}, expiresAt: now.Add(-time.Second)}
	m.remoteRosters["t:1"]["r1"] = remoteRosterEntry{members: []PresenceMember{{UserID: "u1"}}, expiresAt: now.Add(-time.Second)}
	m.mu.Unlock()
	m.mergeRemotePresence("r2", presenceFanoutMsg{ReplicaID: "r2", Topic: "new", Members: []PresenceMember{{UserID: "n"}}})
	if got := m.PresenceRoster("t:0"); len(got) != 1 || got[0].UserID != "u0" {
		t.Errorf("SECURITY: live topic t:0 reclaimed: %v", got)
	}
	if len(m.PresenceRoster("new")) != 1 {
		t.Error("new topic not admitted into expired slot")
	}
	m.mu.RLock()
	_, kept := m.remoteRosters["t:1"]
	m.mu.RUnlock()
	if kept {
		t.Error("expired topic t:1 kept its slot")
	}
}

func TestRosterRedBoundsForgedPeer(t *testing.T) {
	m, stop := fanoutManager(t)
	defer stop()
	for i := range 2048 {
		m.mergeRemotePresence("peer-1", presenceFanoutMsg{Topic: fmt.Sprintf("forged-%d", i), Members: []PresenceMember{{UserID: "u0", DisplayName: "forged"}}})
	}
	m.mu.RLock()
	topics := len(m.remoteRosters)
	m.mu.RUnlock()
	if topics > 1024 {
		t.Errorf("SECURITY: [island-roster-unbounded] %d topics > 1024", topics)
	}
	members := make([]PresenceMember, 100_000)
	for i := range members {
		members[i] = PresenceMember{UserID: fmt.Sprintf("u%063d", i), DisplayName: "n"}
	}
	m.mergeRemotePresence("peer-1", presenceFanoutMsg{Topic: "forged-big", Members: members})
	m.mu.RLock()
	stored := len(m.remoteRosters["forged-big"]["peer-1"].members)
	m.mu.RUnlock()
	if stored > 4096 {
		t.Errorf("SECURITY: [island-roster-unbounded] %d members > 4096", stored)
	}
	m2, stop2 := fanoutManager(t)
	defer stop2()
	m2.mergeRemotePresence("legit-1", presenceFanoutMsg{Topic: "doc:1", Members: []PresenceMember{{UserID: "u1", DisplayName: "Alice"}}})
	if r := m2.PresenceRoster("doc:1"); len(r) != 1 || r[0].UserID != "u1" {
		t.Errorf("positive control failed: %v", r)
	}
}

func TestSSESessionRedKeyBounded(t *testing.T) {
	m := NewManager()
	serve := func(session string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodGet, "/islands/sse?session="+session, nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { m.ServeSSE(rec, req); close(done) }()
		awaitSignal(t, done, 5*time.Second, "ServeSSE")
		return rec
	}
	if rec := serve(strings.Repeat("x", 1<<20)); rec.Code < 400 {
		t.Errorf("SECURITY: [island-sse-session-key] 1MiB session got %d, want >=400", rec.Code)
	}
	if rec := serve(strings.Repeat("s", 32)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "connected") {
		t.Errorf("positive control: 32B session got %d body %q", rec.Code, rec.Body.String())
	}
}

func BenchmarkPresenceRoster_ManyTopics(b *testing.B) {
	m := NewManager()
	for i := range 2000 {
		m.PresenceJoin(
			fmt.Sprintf("sess-%d", i),
			PresenceIdentity{UserID: fmt.Sprintf("u-%d", i), DisplayName: "User"},
			[]string{fmt.Sprintf("room:%d", i/4)},
		)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = m.PresenceRoster("room:42")
		_ = m.PresenceSessions("room:42")
	}
}
