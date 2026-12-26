package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// liveStreams is a fake SSE bus: each stream it opens records its j
// parameter and writes what arrives on its own channel.
type liveStreams struct {
	mu    sync.Mutex
	js    []string
	outs  []chan string
	opens chan int
}

func (l *liveStreams) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.js)
}

func (l *liveStreams) send(i int, frame string) {
	l.mu.Lock()
	out := l.outs[i]
	l.mu.Unlock()
	out <- frame
}

// liveHookServer serves a page with body and the fake bus.
func liveHookServer(t *testing.T, body string) (*httptest.Server, *liveStreams) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	ls := &liveStreams{opens: make(chan int, 16)}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/sse.js", func(w http.ResponseWriter, _ *http.Request) {
		mod, _ := Module("sse")
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(mod))
	})
	mux.HandleFunc("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
		out := make(chan string, 16)
		ls.mu.Lock()
		ls.js = append(ls.js, r.URL.Query().Get("j"))
		ls.outs = append(ls.outs, out)
		i := len(ls.js) - 1
		ls.mu.Unlock()
		ls.opens <- i
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		fmt.Fprint(w, ": open\n\n")
		fl.Flush()
		for {
			select {
			case f := <-out:
				// An empty frame ends the stream, as a dropped connection does.
				if f == "" {
					return
				}
				fmt.Fprint(w, f)
				fl.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><meta name="gofastr-sse" content="/__gofastr/sse?session=s1"></head><body>`+
			body+`<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, ls
}

func waitOpen(t *testing.T, ls *liveStreams) int {
	t.Helper()
	select {
	case i := <-ls.opens:
		return i
	case <-time.After(15 * time.Second):
		t.Fatal("no stream opened")
		return -1
	}
}

// liveStub stands in for core-ui/live: it names "J1" as what a stream
// joins until told otherwise, and records each frame with its stream.
const liveStub = `window.__got = []; window.__j = 'J1'; window.__es = new Map();
window.__gofastr._liveJ = (r) => (window.__rejoin = !!r, window.__j);
window.__gofastr._live = (e, es) => { if (!window.__es.has(es)) window.__es.set(es, window.__es.size); window.__got.push(window.__es.get(es) + ':' + e.type + ':' + e.lastEventId); };`

// TestLiveGetsFramesWithTheirStream pins the hook sse.js keeps for the
// live-data module (core-ui/live): a stream asks the module which
// channel addresses it joins (the j parameter), and every frame of the
// stream, island frames included, reaches the module with its stream,
// so the module can tell a gap per stream.
func TestLiveGetsFramesWithTheirStream(t *testing.T) {
	chromedptest.Parallel(t)
	srv, ls := liveHookServer(t, `<div data-island="i" data-cui-push></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	i := waitOpen(t, ls)
	// The page loaded sse before the stub existed: the first stream asked
	// for nothing. A rejoin asks again.
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](liveStub+`window.__gofastr.sseRejoin()`))
	k := waitOpen(t, ls)
	if ls.js[i] != "" || ls.js[k] != "J1" {
		t.Fatalf("streams asked to join %q then %q, want nothing then J1", ls.js[i], ls.js[k])
	}
	ls.send(k, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	ls.send(k, "id: 2\nevent: island\ndata: {\"island\":\"i\",\"html\":\"x\"}\n\n")
	if err := chromedptest.Poll(ctx, `document.querySelector('[data-island="i"]').textContent === 'x'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	ls.send(k, "id: 3\nevent: live\ndata: {\"b\":[]}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1,0:island:2,0:live:3'`, 15*time.Second); err != nil {
		var got string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__got.join()`, &got))
		t.Fatalf("frames handed to the live module = %q, want 0:live:1,0:island:2,0:live:3", got)
	}
}

// TestLiveSetChangeIsMakeBeforeBreak pins the rejoin: the new stream
// opens beside the old one, which keeps delivering until the new
// stream's first live frame; then the old one closes and its frames stop
// reaching the module.
func TestLiveSetChangeIsMakeBeforeBreak(t *testing.T) {
	chromedptest.Parallel(t)
	srv, ls := liveHookServer(t, `<div data-island="i" data-cui-push></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitOpen(t, ls)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](liveStub+`window.__gofastr.sseRejoin()`))
	a := waitOpen(t, ls)
	ls.send(a, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__j = 'J2'; window.__gofastr.sseRejoin()`))
	b := waitOpen(t, ls)
	var rejoin bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__rejoin`, &rejoin))
	if ls.js[b] != "J2" || !rejoin {
		t.Fatalf("the rejoin asked for %q (rejoin %v), want J2 as a rejoin", ls.js[b], rejoin)
	}
	// Until the new stream answers, the old one still delivers.
	ls.send(a, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1,0:live:2'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	ls.send(b, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1,0:live:2,1:live:1'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	// The old stream is closed: what it would still say goes nowhere.
	go func() { defer func() { _ = recover() }(); ls.send(a, "id: 3\nevent: live\ndata: {\"b\":[]}\n\n") }()
	ls.send(b, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1,0:live:2,1:live:1,1:live:2'`, 15*time.Second); err != nil {
		var got string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__got.join()`, &got))
		t.Fatalf("frames after the swap = %q, want only the new stream's", got)
	}
	if n := ls.count(); n != 3 {
		t.Errorf("%d streams opened, want 3", n)
	}
}

// TestLiveRejoinTakesOverWhenTheOldStreamFails pins the handoff when the
// old stream fails before the rejoin answers: the rejoin takes over at its
// first live frame, nothing throws, the status reads connected again, and
// no reconnect opens another stream beside it.
func TestLiveRejoinTakesOverWhenTheOldStreamFails(t *testing.T) {
	chromedptest.Parallel(t)
	srv, ls := liveHookServer(t, `<div data-island="i" data-cui-push></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitOpen(t, ls)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message)));`+liveStub+`window.__gofastr.sseRejoin()`))
	a := waitOpen(t, ls)
	ls.send(a, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__j = 'J2'; window.__gofastr.sseRejoin()`))
	b := waitOpen(t, ls)
	// The old stream drops while the rejoin is still being admitted.
	ls.send(a, "")
	if err := chromedptest.Poll(ctx, `window.__gofastr.sseStatus.connected === false`, 15*time.Second); err != nil {
		t.Fatalf("the old stream's failure went unnoticed: %v", err)
	}
	ls.send(b, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1,1:live:1' && window.__gofastr.sseStatus.connected`, 15*time.Second); err != nil {
		var got string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__got.join() + ' ' + window.__errs.join()`, &got))
		t.Fatalf("the rejoin did not take over: frames and errors %q", got)
	}
	// Past the first reconnect delay (1.5 to 3 s): none may fire.
	time.Sleep(4 * time.Second)
	var errs string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__errs.join()`, &errs))
	if errs != "" {
		t.Errorf("the handoff threw: %s", errs)
	}
	if n := ls.count(); n != 3 {
		t.Errorf("%d streams opened, want 3: a reconnect ran beside the rejoin that took over", n)
	}
	ls.send(b, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1,1:live:1,1:live:2'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
}

// TestLiveChannelsArePushTargetsOnceLiveCanJoin pins that content
// following a channel keeps the stream open only once core-ui/live can
// name what it joins, and that the stream closes when the last such
// element leaves.
func TestLiveChannelsArePushTargetsOnceLiveCanJoin(t *testing.T) {
	chromedptest.Parallel(t)
	srv, ls := liveHookServer(t, `<div id="r" data-cui-live="d" data-cui-live-ch="a/1"></div><template id="f" data-cui-live-ch="b/2"></template>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('sse')`))
	time.Sleep(500 * time.Millisecond)
	if n := ls.count(); n != 0 {
		t.Fatalf("%d streams opened before core-ui/live could name what they join, want 0", n)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](liveStub+`window.__gofastr._moduleScanners.sse()`))
	if err := chromedptest.Poll(ctx, `!!window.__gofastr.sseStatus?.connected`, 15*time.Second); err != nil {
		t.Fatalf("a page following channels did not open the stream: %v", err)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('r').remove()`))
	time.Sleep(300 * time.Millisecond)
	var open bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr.sseStatus.connected`, &open))
	if !open {
		t.Fatal("the stream closed while a feed still followed a channel")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('f').remove()`))
	if err := chromedptest.Poll(ctx, `!window.__gofastr.sseStatus.connected`, 15*time.Second); err != nil {
		t.Fatalf("the stream stayed open after the last channel follower left: %v", err)
	}
	if n := ls.count(); n != 1 {
		t.Errorf("%d stream connections, want 1", n)
	}
}

// TestLiveFailedRejoinTriesTheRejoinAgain pins the retry of a rejoin that
// fails beside the open stream, as one a relabel or a recheck asks for
// does: after the retry delay the page opens the rejoin again for what it
// now follows, and nothing throws.
func TestLiveFailedRejoinTriesTheRejoinAgain(t *testing.T) {
	chromedptest.Parallel(t)
	srv, ls := liveHookServer(t, `<div data-island="i" data-cui-push></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	waitOpen(t, ls)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message)));`+liveStub+`window.__gofastr.sseRejoin()`))
	a := waitOpen(t, ls)
	ls.send(a, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	if err := chromedptest.Poll(ctx, `window.__got.join() === '0:live:1'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__j = 'J2'; window.__gofastr.sseRejoin()`))
	b := waitOpen(t, ls)
	// The rejoin fails before it answers; the open stream stays.
	ls.send(b, "")
	c := waitOpen(t, ls)
	if ls.js[c] != "J2" {
		t.Fatalf("the retry asked to join %q, want J2", ls.js[c])
	}
	var errs string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__errs.join()`, &errs))
	if errs != "" {
		t.Errorf("the retry threw: %s", errs)
	}
}
