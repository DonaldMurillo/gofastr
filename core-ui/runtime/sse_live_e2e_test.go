package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// liveHookServer serves a page with body and an SSE stream that writes
// whatever arrives on frames.
func liveHookServer(t *testing.T, body string) (*httptest.Server, chan string, *atomic.Int32) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	frames := make(chan string, 16)
	var conns atomic.Int32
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
		conns.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fl := w.(http.Flusher)
		fmt.Fprint(w, ": open\n\n")
		fl.Flush()
		for {
			select {
			case f := <-frames:
				fmt.Fprint(w, f)
				fl.Flush()
			case <-r.Context().Done():
				return
			}
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><meta name="gofastr-sse" content="/__gofastr/sse"></head><body>`+
			body+`<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, frames, &conns
}

// TestLiveChunkGetsFramesAndIDs pins the one hook sse.js keeps for the
// live-data module (core-ui/live): until the module sets
// __gofastr._live, the connection's first frame and the last three
// live frames wait in __gofastr._liveq;
// once it is set, every frame reaches it, island frames included, so
// the module sees each frame id and can tell a gap.
func TestLiveChunkGetsFramesAndIDs(t *testing.T) {
	srv, frames, _ := liveHookServer(t, `<div data-island="i" data-cui-push></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")))
	if err := chromedptest.Poll(ctx, `!!window.__gofastr.sseStatus?.connected`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	// The connection names itself in its first frame; five more follow.
	frames <- "id: 1\nevent: live\ndata: {\"c\":\"k1\"}\n\n"
	for i := 2; i <= 6; i++ {
		frames <- fmt.Sprintf("id: %d\nevent: live\ndata: {\"n\":%d}\n\n", i, i)
	}
	frames <- "id: 7\nevent: island\ndata: {\"island\":\"i\",\"html\":\"x\"}\n\n"
	if err := chromedptest.Poll(ctx, `document.querySelector('[data-island="i"]').textContent === 'x'`, 15*time.Second); err != nil {
		t.Fatal(err)
	}
	var queued string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(window.__gofastr._liveq || []).map(e => e.lastEventId + ':' + e.data).join(' ')`, &queued))
	if queued != `1:{"c":"k1"} 4:{"n":4} 5:{"n":5} 6:{"n":6}` {
		t.Fatalf("live frames waiting for the module = %q, want the connection's first frame and the last three, island frames left out", queued)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__got = []; window.__gofastr._live = (e) => window.__got.push(e.type + ':' + e.lastEventId)`))
	frames <- "id: 8\nevent: island\ndata: {\"island\":\"i\",\"html\":\"y\"}\n\n"
	frames <- "id: 9\nevent: live\ndata: {\"s\":[1]}\n\n"
	if err := chromedptest.Poll(ctx, `window.__got.join() === 'island:8,live:9'`, 15*time.Second); err != nil {
		var got string
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__got.join()`, &got))
		t.Fatalf("frames handed to the live module = %q, want island:8,live:9", got)
	}
}

// TestLiveMarkersArePushTargets pins that a live region or field keeps
// the stream open once sse.js is loaded (core-ui/live requires it), and
// that the stream closes when the last one leaves.
func TestLiveMarkersArePushTargets(t *testing.T) {
	srv, _, conns := liveHookServer(t, `<div id="r" data-cui-live="d"></div><span id="f" data-cui-live-field="issues.priority" data-cui-live-id="1"></span>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID("ready")),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('sse')`))
	if err := chromedptest.Poll(ctx, `!!window.__gofastr.sseStatus?.connected`, 15*time.Second); err != nil {
		t.Fatalf("a page with live markers did not open the stream: %v", err)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('r').remove()`))
	time.Sleep(300 * time.Millisecond)
	var open bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__gofastr.sseStatus.connected`, &open))
	if !open {
		t.Fatal("the stream closed while a live field was still on the page")
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('f').remove()`))
	if err := chromedptest.Poll(ctx, `!window.__gofastr.sseStatus.connected`, 15*time.Second); err != nil {
		t.Fatalf("the stream stayed open after the last live marker left: %v", err)
	}
	if conns.Load() != 1 {
		t.Errorf("%d stream connections, want 1", conns.Load())
	}
}
