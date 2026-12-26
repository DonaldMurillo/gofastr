package runtime

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

func startSSEStream(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl, _ := w.(http.Flusher)
	fmt.Fprint(w, ": connected\n\n")
	if fl != nil {
		fl.Flush()
	}
	return fl
}

func checkStreams(t *testing.T, body, script string) {
	t.Helper()
	base := newRuntimeSite(t, htmlRoute("/", htmlDoc(
		`<title>Streams</title><meta name="gofastr-sse" content="/__gofastr/sse?session=dead">`,
		body+`<script>window.__streams=[];window.EventSource=class{constructor(){window.__streams.push(this)}addEventListener(){}close(){this.shut=true}};</script>`,
	)))
	tab := openTab(t, base, chromedptest.Timeout(45*time.Second))
	tab.waitJS(`window.__streams.length && window.__gofastr?.loadedModules?.sse`)
	var failures []string
	tab.evalJSON(script, &failures)
	if len(failures) > 0 {
		t.Fatal(strings.Join(failures, "; "))
	}
}

func TestSSERetriesBackOffWithJitter(t *testing.T) {
	t.Parallel()
	checkStreams(t, `<div data-island="live" data-cui-push>Live</div>`, `(() => {
		const failures = [], G = window.__gofastr;
		const timeout = window.setTimeout, random = Math.random;
		function fail(draw) {
			let retry;
			window.setTimeout = (callback, delay) => { retry = {callback, delay}; return timeout(() => {}, 10000000); };
			Math.random = () => draw;
			try { window.__streams.at(-1).onerror(); } finally { window.setTimeout = timeout; Math.random = random; }
			if (!retry) throw Error('missing retry timer');
			const count = window.__streams.length;
			G._moduleScanners.sse(document);
			if (window.__streams.length !== count) failures.push('DOM scan bypassed retry '+G.sseStatus.retryCount);
			return retry;
		}
		for (let attempt = 0; attempt < 12; attempt++) {
			const draw = attempt % 2 ? 0.999999 : 0;
			const retry = fail(draw);
			const ceiling = Math.min(60000, 3000 * 2 ** attempt);
			const expected = Math.round(ceiling * (0.5 + draw / 2));
			if (retry.delay !== expected) failures.push('attempt '+attempt+' delay '+retry.delay+', want '+expected);
			retry.callback();
		}
		window.__streams.at(-1).onopen();
		if (G.sseStatus.retryCount !== 0) failures.push('open did not reset retries');
		if (fail(0).delay !== 1500) failures.push('retry after open did not reset its delay');
		const beforeRestore = window.__streams.length;
		window.dispatchEvent(new PageTransitionEvent('pagehide', {persisted: true}));
		G._moduleScanners.sse(document);
		G.sseRejoin();
		if (window.__streams.length !== beforeRestore) failures.push('scan or rejoin reopened hidden stream');
		window.dispatchEvent(new PageTransitionEvent('pageshow', {persisted: true}));
		if (window.__streams.length !== beforeRestore + 1) failures.push('bfcache restore kept a cancelled retry pending');
		window.__streams.at(-1).onopen();
		return failures;
	})()`)
}

func waitAtomicInt32(v *atomic.Int32, want int32, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if v.Load() == want {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func TestSSEClosesStreamOnHardNav(t *testing.T) {
	t.Parallel()
	var active atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			startSSEStream(w)
			active.Add(1)
			defer active.Add(-1)
			<-r.Context().Done()
		}),
		htmlRoute("/a", htmlDoc(`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-1">`, `<div data-island="a" data-cui-push></div><span id="ready-a">a</span>`)),
		pageRoute("/b", `<span id="ready-b">b</span>`),
	)
	tab := openTab(t, base+"/a", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready-a")
	if !waitAtomicInt32(&active, 1, 15*time.Second) {
		t.Fatalf("page A never opened SSE stream (active=%d)", active.Load())
	}
	tab.navigate(base + "/b")
	tab.waitVisible("#ready-b")
	if !waitAtomicInt32(&active, 0, 10*time.Second) {
		t.Fatalf("page A's SSE stream survived hard nav (active=%d)", active.Load())
	}
}

func TestSSE_IslandSwapLoadsComponentCSS(t *testing.T) {
	t.Parallel()
	var cssHits atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			fl := startSSEStream(w)
			fmt.Fprint(w, "event: island\ndata: {\"island\":\"rpc\",\"html\":\"unwanted\"}\n\n")
			fmt.Fprint(w, "event: island\ndata: {\"island\":\"live\",\"html\":\"<span data-cui-comp=\\\"sse-probe\\\">arrived</span>\"}\n\n")
			if fl != nil {
				fl.Flush()
			}
			<-r.Context().Done()
		}),
		route("/css/sse-probe.css", func(w http.ResponseWriter, _ *http.Request) { cssHits.Add(1); writeCSS(w, `body{}`) }),
		htmlRoute("/", htmlDoc(
			`<meta name="gofastr-sse" content="/__gofastr/sse"><script>window.__gofastr_catalog={"sse-probe":{stylePath:"/css/sse-probe.css"}};</script>`,
			`<div id="rpc" data-island="rpc">original</div><div id="live" data-island="live" data-cui-push><span id="before">before</span></div><span id="ready">ready</span>`,
		)),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.querySelector('#live')?.textContent.includes('arrived')`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(150*time.Millisecond))
	if tab.evalStr(`document.querySelector('#rpc').textContent`) != "original" {
		t.Errorf("SSE changed RPC-only island")
	}
	if !tab.evalBool(`!!document.querySelector('link[data-cui-style="sse-probe"]')`) || cssHits.Load() == 0 {
		t.Error("SSE island swap did not load component CSS")
	}
}

func TestSSEIdleSessionRecovery(t *testing.T) {
	t.Parallel()
	var minted atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("session") == "sess-DEAD" {
				http.Error(w, "unknown session", http.StatusUnauthorized)
				return
			}
			startSSEStream(w)
			<-r.Context().Done()
		}),
		route("/__gofastr/session", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method", http.StatusMethodNotAllowed)
				return
			}
			writeJSON(w, fmt.Sprintf(`{"sessionId":"sess-FRESH-%d"}`, minted.Add(1)))
		}),
		htmlRoute("/", htmlDoc(`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-DEAD">`, `<div data-island="recover" data-cui-push></div><span id="ready">ready</span>`)),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.querySelector('meta[name="gofastr-sse"]')?.getAttribute('content')?.indexOf('sess-DEAD') === -1`, chromedp.WithPollingTimeout(20*time.Second), chromedp.WithPollingInterval(250*time.Millisecond))
	meta := tab.evalStr(`document.querySelector('meta[name="gofastr-sse"]')?.getAttribute('content') || ''`)
	if minted.Load() == 0 || meta == "/__gofastr/sse?session=sess-DEAD" || meta == "" {
		t.Errorf("SSE idle session recovery failed: minted=%d meta=%q", minted.Load(), meta)
	}
}

type sseNetLog struct {
	mu       sync.Mutex
	opened   []string
	reqURL   map[string]string
	finished map[string]string
}

func newSSENetLog() *sseNetLog {
	return &sseNetLog{reqURL: map[string]string{}, finished: map[string]string{}}
}

func (l *sseNetLog) listen(ctx context.Context) {
	chromedp.Listen(ctx, func(ev any) {
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			if strings.Contains(e.Request.URL, "/__gofastr/sse") {
				l.mu.Lock()
				l.opened = append(l.opened, e.Request.URL)
				l.reqURL[string(e.RequestID)] = e.Request.URL
				l.mu.Unlock()
			}
		case *network.EventLoadingFinished:
			l.mark(string(e.RequestID))
		case *network.EventLoadingFailed:
			l.mark(string(e.RequestID))
		}
	})
}

func (l *sseNetLog) mark(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if u, ok := l.reqURL[id]; ok {
		l.finished[id] = u
	}
}

func (l *sseNetLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.opened)
}

func (l *sseNetLog) finishedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.finished)
}

func (l *sseNetLog) waitFinished(t *testing.T, tab *e2eTab, want int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for l.finishedCount() < want && time.Now().Before(deadline) {
		tab.do(chromedp.Sleep(100 * time.Millisecond))
	}
}

func openSSETab(t *testing.T, url string, opts ...chromedptest.Option) (*e2eTab, *sseNetLog) {
	t.Helper()
	tab := openTab(t, "", opts...)
	log := newSSENetLog()
	log.listen(tab.ctx)
	tab.do(chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Navigate(url))
	return tab, log
}

func TestSSERescanDuringRetryOpensOneStream(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) == 1 {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			startSSEStream(w)
			<-r.Context().Done()
		}),
		htmlRoute("/", htmlDoc(
			`<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-1"><script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>`,
			`<main role="main" tabindex="-1"><div data-island="live" data-cui-push><span id="home">Home</span></div></main>`,
		)),
	)
	tab, log := openSSETab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.retryCount >= 1`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	tab.eval(`document.body.appendChild(document.createElement('p')); true`)
	time.Sleep(4500 * time.Millisecond)
	if live := log.count() - log.finishedCount(); live != 1 {
		t.Fatalf("%d live SSE streams after rescan (opened %d, finished %d), want 1", live, log.count(), log.finishedCount())
	}
}

func sseDemandURL(t *testing.T) string {
	t.Helper()
	const routesHead = `<meta name="gofastr-sse" content="/__gofastr/sse?session=sess-1"><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/plain"},{"path":"/rpc"},{"path":"/presence"},{"path":"/banner"},{"path":"/subscriber"}]</script>`
	page := func(body string) string {
		return htmlDoc(routesHead, `<main role="main" tabindex="-1">`+body+`</main>`)
	}
	serve := func(body string, roll bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				if roll {
					w.Header().Set("X-Gofastr-Session", "sess-2")
				}
				writeHTML(w, body)
				return
			}
			writeHTML(w, page(body))
		}
	}
	return newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) { startSSEStream(w); <-r.Context().Done() }),
		route("/rpc-action", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		route("/", serve(`<div data-island="live" data-cui-push><span id="home">Home</span></div><a id="to-plain" href="/plain">plain</a><a id="to-rpc" href="/rpc">RPC</a>`, true)),
		route("/rpc", serve(`<div data-island="rpc-only"><button id="rpc" data-cui-rpc="/rpc-action" data-cui-rpc-after-text="Done">Run</button></div><a id="to-home" href="/">home</a>`, false)),
		route("/plain", serve(`<h1 id="plain">Plain</h1><a id="to-home" href="/">home</a>`, true)),
		route("/presence", serve(`<div data-island="presence-roster" data-cui-push>Roster</div><span id="subscriber">Ready</span><a id="to-plain" href="/plain">plain</a>`, true)),
		route("/banner", serve(`<div data-hui-system-offline hidden>Offline</div><span id="subscriber">Ready</span><a id="to-plain" href="/plain">plain</a>`, true)),
		route("/subscriber", serve(`<span data-cui-push>Subscriber</span><span id="subscriber">Ready</span><a id="to-plain" href="/plain">plain</a>`, true)),
	)
}

func TestSSEClosedOnPageWithoutPushTargets(t *testing.T) {
	t.Parallel()
	tab, log := openSSETab(t, sseDemandURL(t)+"/plain", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#plain")
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 0 {
		t.Fatalf("page without push targets made %d SSE requests (%v)", log.count(), log.opened)
	}
}

func TestSSEOpensForIsland(t *testing.T) {
	t.Parallel()
	tab, log := openSSETab(t, sseDemandURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 1 || !strings.Contains(log.opened[0], "session=sess-1") {
		t.Fatalf("island page SSE requests = %v, want 1 with sess-1", log.opened)
	}
}

func TestSSEClosesAndReopensAcrossNavigation(t *testing.T) {
	t.Parallel()
	tab, log := openSSETab(t, sseDemandURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	if log.count() != 1 {
		t.Fatalf("island page opened %d streams, want 1", log.count())
	}
	tab.click("#to-plain")
	tab.waitVisible("#plain")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === false`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	log.waitFinished(t, tab, 1, 10*time.Second)
	if log.finishedCount() < 1 {
		t.Fatalf("SSE request never finished after leaving push targets")
	}
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 1 {
		t.Fatalf("plain page opened another stream: %v", log.opened)
	}
	tab.click("#to-home")
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	if log.count() != 2 || !strings.Contains(log.opened[1], "session=sess-2") {
		t.Fatalf("reopened stream = %v, want 2 with sess-2", log.opened)
	}
}

func TestSSEClosesWhenLastIslandRemoved(t *testing.T) {
	t.Parallel()
	tab, log := openSSETab(t, sseDemandURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#home")
	tab.waitJS(`window.__gofastr?.sseStatus?.connected === true`, chromedp.WithPollingTimeout(15*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	tab.eval(`document.querySelector('[data-island]').remove(); true`)
	tab.waitJS(`window.__gofastr.sseStatus.connected === false`, chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(100*time.Millisecond))
	log.waitFinished(t, tab, 1, 5*time.Second)
	if log.finishedCount() != 1 || log.count() != 1 {
		t.Fatalf("opened %d finished %d, want 1 and 1", log.count(), log.finishedCount())
	}
}

func TestRPCOnlyIslandNeverDemandsSSE(t *testing.T) {
	t.Parallel()
	tab, log := openSSETab(t, sseDemandURL(t)+"/rpc")
	tab.click("#rpc")
	tab.waitJS(`document.getElementById('rpc').textContent === 'Done'`)
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 0 {
		t.Fatalf("RPC-only island opened %d SSE requests", log.count())
	}
	tab.click("#to-home")
	tab.waitJS(`window.__gofastr.sseStatus?.connected === true`)
	tab.click("#to-rpc")
	tab.waitVisible("#rpc")
	tab.waitJS(`window.__gofastr.sseStatus.connected === false`)
	tab.click("#rpc")
	tab.waitJS(`document.getElementById('rpc').textContent === 'Done'`)
	time.Sleep(1500 * time.Millisecond)
	if log.count() != 1 {
		t.Fatalf("RPC-only navigation reopened SSE: %d requests", log.count())
	}
}

func TestSSEFollowsMarkerChangesInPlace(t *testing.T) {
	t.Parallel()
	tab, log := openSSETab(t, sseDemandURL(t)+"/rpc")
	tab.waitVisible("#rpc")
	for _, marker := range []string{"data-cui-push", "data-hui-system-offline"} {
		tab.eval(fmt.Sprintf(`window.__gofastr.setAttr('[data-island]', %q, ''); true`, marker))
		tab.waitJS(`window.__gofastr.sseStatus?.connected === true`)
		tab.eval(fmt.Sprintf(`document.querySelector('[data-island]').removeAttribute(%q); true`, marker))
		tab.waitJS(`window.__gofastr.sseStatus.connected === false`)
	}
	if log.count() != 2 {
		t.Fatalf("marker toggles opened %d streams, want 2", log.count())
	}
}

func TestPushSubscribersReconnectAcrossNavigation(t *testing.T) {
	t.Parallel()
	base := sseDemandURL(t)
	for _, r := range []string{"/presence", "/banner", "/subscriber"} {
		t.Run(r, func(t *testing.T) {
			tab, log := openSSETab(t, base+r)
			tab.waitJS(`window.__gofastr.sseStatus?.connected === true`)
			tab.click("#to-plain")
			tab.waitVisible("#plain")
			tab.waitJS(`window.__gofastr.sseStatus.connected === false`)
			tab.eval(`history.back()`)
			tab.waitVisible("#subscriber")
			tab.waitJS(`window.__gofastr.sseStatus.connected === true`)
			if log.count() != 2 || !strings.Contains(log.opened[1], "session=sess-2") {
				t.Fatalf("subscriber must reopen with sess-2: %v", log.opened)
			}
		})
	}
}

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

func liveHookSite(t *testing.T, body string) (string, *liveStreams) {
	t.Helper()
	ls := &liveStreams{opens: make(chan int, 16)}
	base := newRuntimeSite(t,
		route("/__gofastr/sse", func(w http.ResponseWriter, r *http.Request) {
			out := make(chan string, 16)
			ls.mu.Lock()
			ls.js = append(ls.js, r.URL.Query().Get("j"))
			ls.outs = append(ls.outs, out)
			i := len(ls.js) - 1
			ls.mu.Unlock()
			ls.opens <- i
			fl := startSSEStream(w)
			for {
				select {
				case f := <-out:
					if f == "" {
						return
					}
					fmt.Fprint(w, f)
					if fl != nil {
						fl.Flush()
					}
				case <-r.Context().Done():
					return
				}
			}
		}),
		htmlRoute("/", htmlDoc(`<meta name="gofastr-sse" content="/__gofastr/sse?session=s1">`, body+`<span id="ready">ready</span>`)),
	)
	return base, ls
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

const liveStub = `window.__got = []; window.__j = 'J1'; window.__es = new Map();
window.__gofastr._liveJ = (r) => (window.__rejoin = !!r, window.__j);
window.__gofastr._live = (e, es) => { if (!window.__es.has(es)) window.__es.set(es, window.__es.size); window.__got.push(window.__es.get(es) + ':' + e.type + ':' + e.lastEventId); };`

func openLiveStream(t *testing.T, withErrTrap bool) (*e2eTab, *liveStreams, int) {
	t.Helper()
	base, ls := liveHookSite(t, `<div data-island="i" data-cui-push></div>`)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	waitOpen(t, ls)
	prefix := ""
	if withErrTrap {
		prefix = `window.__errs = []; addEventListener('error', (e) => window.__errs.push(String(e.message)));`
	}
	tab.eval(prefix + liveStub + `window.__gofastr.sseRejoin()`)
	a := waitOpen(t, ls)
	ls.send(a, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1'`, chromedp.WithPollingTimeout(15*time.Second))
	return tab, ls, a
}

func TestLiveGetsFramesWithTheirStream(t *testing.T) {
	t.Parallel()
	base, ls := liveHookSite(t, `<div data-island="i" data-cui-push></div>`)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	i := waitOpen(t, ls)
	tab.eval(liveStub + `window.__gofastr.sseRejoin()`)
	k := waitOpen(t, ls)
	if ls.js[i] != "" || ls.js[k] != "J1" {
		t.Fatalf("streams joined %q then %q, want '' then J1", ls.js[i], ls.js[k])
	}
	ls.send(k, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	ls.send(k, "id: 2\nevent: island\ndata: {\"island\":\"i\",\"html\":\"x\"}\n\n")
	tab.waitJS(`document.querySelector('[data-island="i"]').textContent === 'x'`, chromedp.WithPollingTimeout(15*time.Second))
	ls.send(k, "id: 3\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:island:2,0:live:3'`, chromedp.WithPollingTimeout(15*time.Second))
}

func TestLiveSetChangeIsMakeBeforeBreak(t *testing.T) {
	t.Parallel()
	tab, ls, a := openLiveStream(t, false)
	tab.eval(`window.__j = 'J2'; window.__gofastr.sseRejoin()`)
	b := waitOpen(t, ls)
	if ls.js[b] != "J2" || !tab.evalBool(`window.__rejoin`) {
		t.Fatalf("rejoin asked for %q, want J2", ls.js[b])
	}
	ls.send(a, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:live:2'`, chromedp.WithPollingTimeout(15*time.Second))
	ls.send(b, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:live:2,1:live:1'`, chromedp.WithPollingTimeout(15*time.Second))
	go func() { defer func() { _ = recover() }(); ls.send(a, "id: 3\nevent: live\ndata: {\"b\":[]}\n\n") }()
	ls.send(b, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,0:live:2,1:live:1,1:live:2'`, chromedp.WithPollingTimeout(15*time.Second))
	if ls.count() != 3 {
		t.Errorf("%d streams opened, want 3", ls.count())
	}
}

func TestLiveRejoinTakesOverWhenTheOldStreamFails(t *testing.T) {
	t.Parallel()
	tab, ls, a := openLiveStream(t, true)
	tab.eval(`window.__j = 'J2'; window.__gofastr.sseRejoin()`)
	b := waitOpen(t, ls)
	ls.send(a, "")
	tab.waitJS(`window.__gofastr.sseStatus.connected === false`, chromedp.WithPollingTimeout(15*time.Second))
	ls.send(b, "id: 1\nevent: live\ndata: {\"ready\":1}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,1:live:1' && window.__gofastr.sseStatus.connected`, chromedp.WithPollingTimeout(15*time.Second))
	time.Sleep(4 * time.Second)
	if errs := tab.evalStr(`window.__errs.join()`); errs != "" {
		t.Errorf("handoff threw: %s", errs)
	}
	if ls.count() != 3 {
		t.Errorf("%d streams opened, want 3", ls.count())
	}
	ls.send(b, "id: 2\nevent: live\ndata: {\"b\":[]}\n\n")
	tab.waitJS(`window.__got.join() === '0:live:1,1:live:1,1:live:2'`, chromedp.WithPollingTimeout(15*time.Second))
}

func TestLiveChannelsArePushTargetsOnceLiveCanJoin(t *testing.T) {
	t.Parallel()
	base, ls := liveHookSite(t, `<div id="r" data-cui-live="d" data-cui-live-ch="a/1"></div><template id="f" data-cui-live-ch="b/2"></template>`)
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.eval(`window.__gofastr.loadModule('sse')`)
	time.Sleep(500 * time.Millisecond)
	if ls.count() != 0 {
		t.Fatalf("%d streams opened before live could join, want 0", ls.count())
	}
	tab.eval(liveStub + `window.__gofastr._moduleScanners.sse()`)
	tab.waitJS(`!!window.__gofastr.sseStatus?.connected`, chromedp.WithPollingTimeout(15*time.Second))
	tab.eval(`document.getElementById('r').remove()`)
	time.Sleep(300 * time.Millisecond)
	if !tab.evalBool(`window.__gofastr.sseStatus.connected`) {
		t.Fatal("stream closed while feed still followed a channel")
	}
	tab.eval(`document.getElementById('f').remove()`)
	tab.waitJS(`!window.__gofastr.sseStatus.connected`, chromedp.WithPollingTimeout(15*time.Second))
	if ls.count() != 1 {
		t.Errorf("%d stream connections, want 1", ls.count())
	}
}

func TestLiveFailedRejoinTriesTheRejoinAgain(t *testing.T) {
	t.Parallel()
	tab, ls, _ := openLiveStream(t, true)
	tab.eval(`window.__j = 'J2'; window.__gofastr.sseRejoin()`)
	b := waitOpen(t, ls)
	ls.send(b, "")
	c := waitOpen(t, ls)
	if ls.js[c] != "J2" {
		t.Fatalf("retry asked to join %q, want J2", ls.js[c])
	}
	if errs := tab.evalStr(`window.__errs.join()`); errs != "" {
		t.Errorf("retry threw: %s", errs)
	}
}
