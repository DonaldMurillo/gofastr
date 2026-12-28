package island_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/island"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/render"
)

type htmlComp string

func (c htmlComp) Render() render.HTML { return render.HTML(c) }

type panicComp struct{ msg string }

func (p panicComp) Render() render.HTML { panic(p.msg) }

type trackingComp struct {
	mu    sync.Mutex
	count int
}

func (tc *trackingComp) Render() render.HTML {
	tc.mu.Lock()
	tc.count++
	tc.mu.Unlock()
	return render.Text("tracked")
}

func (tc *trackingComp) Count() int {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	return tc.count
}

type stalledFanout struct{}

func (stalledFanout) Publish(ctx context.Context, _ string, _ []byte) error {
	<-ctx.Done()
	return ctx.Err()
}
func (stalledFanout) Subscribe(string, func([]byte)) (func(), error) { return func() {}, nil }

func expectUpdate(t *testing.T, ch <-chan island.IslandUpdate, d time.Duration) island.IslandUpdate {
	t.Helper()
	select {
	case u := <-ch:
		return u
	case <-time.After(d):
		t.Fatal("timed out waiting for island update")
		return island.IslandUpdate{}
	}
}

func pairFanout(t *testing.T) (*island.Manager, *island.Manager, func(), func()) {
	t.Helper()
	f := fanout.NewInProcess()
	a, b := island.NewManager(), island.NewManager()
	stopA, err := a.SetFanout(f)
	if err != nil {
		t.Fatalf("SetFanout A: %v", err)
	}
	stopB, err := b.SetFanout(f)
	if err != nil {
		stopA()
		t.Fatalf("SetFanout B: %v", err)
	}
	return a, b, stopA, stopB
}

func TestSecurity_IslandID_HTMLInjection(t *testing.T) {
	t.Parallel()
	out := string(island.NewIsland(`<script>alert('xss')</script>`, htmlComp("safe")).Render())
	if strings.Contains(out, "<script>alert('xss')</script>") {
		t.Errorf("SECURITY: [injection] island ID not HTML-escaped: %s", out)
	}
	if !strings.Contains(out, "&lt;script&gt;") {
		t.Errorf("SECURITY: [injection] expected escaped angle brackets: %s", out)
	}
}

func TestSecurity_IslandID_AttributeInjection(t *testing.T) {
	t.Parallel()
	out := string(island.NewIsland(`" onclick="alert(1)`, htmlComp("content")).Render())
	if strings.Contains(out, `onclick="alert(1)`) {
		t.Errorf("SECURITY: [injection] island ID broke out of attribute: %s", out)
	}
}

func TestSecurity_IslandID_NewlineInjection(t *testing.T) {
	t.Parallel()
	if strings.Contains(string(island.NewIsland(`foo\nbar`, htmlComp("safe")).Render()), "\n") {
		t.Errorf("SECURITY: [injection] literal newline found in rendered island output")
	}
}

func TestSecurity_IslandID_EventHandlerInjection(t *testing.T) {
	t.Parallel()
	out := string(island.NewIsland(`x" onmouseover="alert(document.cookie)`, htmlComp("safe")).Render())
	if strings.Contains(out, `onmouseover=`) && !strings.Contains(out, `&quot;`) {
		t.Errorf("SECURITY: [injection] event handler injected via island ID: %s", out)
	}
	if n := strings.Count(out, `data-island=`); n != 1 {
		t.Errorf("SECURITY: [injection] expected 1 data-island attribute, got %d in %s", n, out)
	}
}

func TestSecurity_IslandID_StyleInjection(t *testing.T) {
	t.Parallel()
	out := string(island.NewIsland(`x" style="display:none" data-island="real`, htmlComp("hidden")).Render())
	if n := strings.Count(out, `<div data-island=`); n != 1 {
		t.Errorf("SECURITY: [injection] expected 1 div with data-island, got %d in %s", n, out)
	}
	if !strings.HasPrefix(out, `<div data-island="`) || !strings.HasSuffix(out, `</div>`) {
		t.Errorf("SECURITY: [injection] div wrapper structure broken: %s", out)
	}
}

func TestSecurity_IslandID_PathTraversal(t *testing.T) {
	t.Parallel()
	out := string(island.NewIsland("../../../../etc/passwd", htmlComp("traversal")).Render())
	if !strings.Contains(out, `data-island="`) || !strings.HasPrefix(out, `<div`) || !strings.HasSuffix(out, `</div>`) {
		t.Errorf("SECURITY: [path-traversal] render structure broken: %s", out)
	}
	if strings.Count(out, `<`) != 2 || strings.Count(out, `>`) != 2 {
		t.Errorf("SECURITY: [path-traversal] unexpected HTML tags in output: %s", out)
	}
}

func TestSecurity_IslandID_NullBytes(t *testing.T) {
	t.Parallel()
	out := string(island.NewIsland("id\x00malicious", htmlComp("null")).Render())
	if strings.Contains(out, "idmalicious") {
		t.Errorf("SECURITY: [injection] null byte may have caused truncation: %s", out)
	}
}

func TestPushPreservesServerHTML(t *testing.T) {
	t.Parallel()
	mgr := island.NewManager()
	updates, cancel := mgr.Subscribe("evil-sess")
	defer cancel()
	mgr.PushUpdate(island.IslandUpdate{IslandID: "safe", HTML: `<script>steal()</script>`}, "evil-sess")
	u := expectUpdate(t, updates, time.Second)
	if u.IslandID != "safe" || u.HTML != `<script>steal()</script>` {
		t.Fatalf("pushed update changed: %+v", u)
	}
}

func assertBadSSERequest(t *testing.T, target string) {
	t.Helper()
	w := httptest.NewRecorder()
	island.NewManager().ServeSSE(w, httptest.NewRequest(http.MethodGet, target, nil))
	if w.Code != http.StatusBadRequest {
		t.Errorf("SECURITY: [sse] %s should return 400, got %d", target, w.Code)
	}
}

func TestSecurity_SSE_MissingSessionReturnsError(t *testing.T) {
	t.Parallel()
	assertBadSSERequest(t, "/islands/sse")
}

func TestSecurity_SSE_EmptySessionID(t *testing.T) {
	t.Parallel()
	assertBadSSERequest(t, "/islands/sse?session=")
}

func TestSecurity_PanicInRender_DuringIslandRender(t *testing.T) {
	t.Parallel()
	panicked := false
	func() {
		defer func() { panicked = recover() != nil }()
		island.NewIsland("panic-direct", panicComp{msg: "direct boom"}).Render()
	}()
	if panicked {
		t.Errorf("SECURITY: [panic] island.Render() propagated component panic")
	}
}

func TestSecurity_PanicInPushUpdate(t *testing.T) {
	t.Parallel()
	mgr := island.NewManager()
	ch, cancel := mgr.Subscribe("panic-sess")
	defer cancel()
	for i := range 64 {
		mgr.PushUpdate(island.IslandUpdate{IslandID: fmt.Sprintf("fill-%d", i), HTML: "x"}, "panic-sess")
	}
	for range 64 {
		<-ch
	}
	cancel()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("SECURITY: [panic] PushUpdate panicked on closed session: %v", r)
		}
	}()
	mgr.PushUpdate(island.IslandUpdate{IslandID: "late", HTML: "data"}, "panic-sess")
}

func TestSecurity_ContextCancel_DuringSSE(t *testing.T) {
	t.Parallel()
	mgr := island.NewManager()
	server := httptest.NewServer(http.HandlerFunc(mgr.ServeSSE))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"?session=cancel-sess", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE connection failed: %v", err)
	}
	defer resp.Body.Close()
	buf := make([]byte, 4096)
	_, _ = resp.Body.Read(buf)
	cancel()
	deadline := time.After(3 * time.Second)
	for {
		if _, readErr := resp.Body.Read(buf); readErr != nil {
			return
		}
		select {
		case <-deadline:
			t.Errorf("SECURITY: [cancellation] SSE did not terminate after context cancel")
			return
		default:
		}
	}
}

func TestSecurity_MultiTabSubscribe_OutlivesOneClose(t *testing.T) {
	t.Parallel()
	mgr := island.NewManager()
	chA, cancelA := mgr.Subscribe("shared-sess")
	defer cancelA()
	chB, cancelB := mgr.Subscribe("shared-sess")
	defer cancelB()
	cancelA()
	mgr.PushUpdate(island.IslandUpdate{IslandID: "multi-tab", HTML: "<p>live</p>"}, "shared-sess")
	expectUpdate(t, chB, time.Second)
	select {
	case <-chA:
	default:
	}
	cancelB()
	mgr.PushUpdate(island.IslandUpdate{IslandID: "multi-tab", HTML: "<p>live</p>"}, "shared-sess")
}

func TestSecurity_VeryLongIslandID_Render(t *testing.T) {
	t.Parallel()
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("SECURITY: [long-id] Render panicked with long ID: %v", r)
		}
	}()
	out := string(island.NewIsland(strings.Repeat("x", 8*1024), htmlComp("content")).Render())
	if !strings.HasPrefix(out, "<div") || !strings.HasSuffix(out, "</div>") {
		t.Errorf("SECURITY: [long-id] render output structure broken: len=%d", len(out))
	}
}

func TestPushPreservesLongID(t *testing.T) {
	t.Parallel()
	mgr := island.NewManager()
	longID := strings.Repeat("z", 4*1024)
	updates, cancel := mgr.Subscribe("sess")
	defer cancel()
	mgr.PushUpdate(island.IslandUpdate{IslandID: longID, HTML: "<p>push-long</p>"}, "sess")
	u := expectUpdate(t, updates, time.Second)
	if u.IslandID != longID || u.HTML != "<p>push-long</p>" {
		t.Fatalf("long-ID update changed: id bytes=%d, HTML=%q", len(u.IslandID), u.HTML)
	}
}

func TestSecurity_SpecialCharsIslandID_Render(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, id string }{
		{"null", "id\x00null"}, {"tab", "id\ttab"}, {"backslash", `id\backslash`},
		{"unicode", "id\u202E\uFEFFrtl"}, {"emoji", "id🎉fire"}, {"mixed", "a<b>&\"'c"}, {"control", "id\x01\x02\x7f"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("SECURITY: [special-chars] Render panicked for %q: %v", tc.id, r)
				}
			}()
			out := string(island.NewIsland(tc.id, htmlComp("x")).Render())
			if !strings.HasPrefix(out, "<div") || !strings.HasSuffix(out, "</div>") {
				t.Errorf("SECURITY: [special-chars] render broken for %q: %s", tc.id, out[:min(len(out), 200)])
			}
		})
	}
}

func TestSecurity_EmptyHTML(t *testing.T) {
	t.Parallel()
	mgr := island.NewManager()
	isl := island.NewIsland("empty-html", htmlComp(""))
	_, cancel := mgr.Subscribe("sess")
	defer cancel()
	out := string(isl.Render())
	mgr.PushUpdate(island.IslandUpdate{IslandID: "empty-html", HTML: out}, "sess")
	if !strings.Contains(out, `data-island="empty-html"`) {
		t.Errorf("SECURITY: [empty] missing data-island attribute")
	}
}

func TestSecurity_ConcurrentRender_SameIsland(t *testing.T) {
	t.Parallel()
	tc := &trackingComp{}
	isl := island.NewIsland("shared-render", tc)
	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("SECURITY: [concurrency] concurrent Render panicked: %v", r)
				}
			}()
			if !strings.Contains(string(isl.Render()), "data-island") {
				t.Errorf("SECURITY: [concurrency] render output missing data-island")
			}
		})
	}
	wg.Wait()
	if tc.Count() != 100 {
		t.Errorf("Render called %d times, want 100", tc.Count())
	}
}

func TestSubscribeCapRefusalObservable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		per, glob int
	}{{"per-session cap", 1, 0}, {"global cap", 0, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := island.NewManager(island.WithStreamCaps(tc.per, tc.glob))
			_, c1 := mgr.Subscribe("sess")
			defer c1()
			ch, c2 := mgr.Subscribe("sess")
			defer c2()
			select {
			case _, ok := <-ch:
				if !ok {
					return
				}
			case <-time.After(250 * time.Millisecond):
				t.Errorf("SECURITY: [subscribe-cap] refused Subscribe hung instead of returning closed channel")
			}
		})
	}
}

func TestIslandFanoutCrossDelivery(t *testing.T) {
	a, b, stopA, stopB := pairFanout(t)
	defer stopA()
	defer stopB()
	chB, cancelB := b.Subscribe("sess-cross")
	defer cancelB()
	a.PushUpdate(island.IslandUpdate{IslandID: "isl-cross", HTML: "<p>remote</p>"}, "sess-cross")
	u := expectUpdate(t, chB, 2*time.Second)
	if u.IslandID != "isl-cross" || u.HTML != "<p>remote</p>" {
		t.Errorf("got %+v, want isl-cross/<p>remote</p>", u)
	}
}

func TestIslandFanoutOwnNodeNoDup(t *testing.T) {
	a, b, stopA, stopB := pairFanout(t)
	defer stopA()
	defer stopB()
	chA, cancelA := a.Subscribe("sess-dup")
	defer cancelA()
	chB, cancelB := b.Subscribe("sess-dup")
	defer cancelB()
	a.PushUpdate(island.IslandUpdate{IslandID: "isl-dup", HTML: "x"}, "sess-dup")
	expectUpdate(t, chA, 2*time.Second)
	expectUpdate(t, chB, 2*time.Second)
	time.Sleep(120 * time.Millisecond)
	select {
	case extra := <-chA:
		t.Fatalf("A received duplicate update: %+v", extra)
	default:
	}
}

func TestIslandFanoutNoFanoutStillWorks(t *testing.T) {
	mgr := island.NewManager()
	ch, cancel := mgr.Subscribe("solo")
	defer cancel()
	mgr.PushUpdate(island.IslandUpdate{IslandID: "i", HTML: "local"}, "solo")
	if u := expectUpdate(t, ch, time.Second); u.HTML != "local" {
		t.Errorf("HTML = %q, want local", u.HTML)
	}
}

func TestIslandFanoutStopDetaches(t *testing.T) {
	a, b, stopA, stopB := pairFanout(t)
	defer stopB()
	chB, cancelB := b.Subscribe("sess-stop")
	defer cancelB()
	a.PushUpdate(island.IslandUpdate{IslandID: "i", HTML: "first"}, "sess-stop")
	expectUpdate(t, chB, 2*time.Second)
	stopA()
	a.PushUpdate(island.IslandUpdate{IslandID: "i", HTML: "second"}, "sess-stop")
	select {
	case extra := <-chB:
		t.Fatalf("B received update after A's fanout stopped: %+v", extra)
	case <-time.After(120 * time.Millisecond):
	}
}

func TestPushUpdateNonBlockingOnStalledFanout(t *testing.T) {
	m := island.NewManager()
	if _, err := m.SetFanout(stalledFanout{}); err != nil {
		t.Fatalf("SetFanout: %v", err)
	}
	done := make(chan struct{})
	go func() {
		for range 50 {
			m.PushUpdate(island.IslandUpdate{IslandID: "i1", HTML: "<b>x</b>"}, "s1")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("PushUpdate blocked on stalled fanout")
	}
}
