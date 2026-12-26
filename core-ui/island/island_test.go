package island

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/render"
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
