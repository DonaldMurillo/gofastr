package runtime_test

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

func init() { ui.EnsureRegistered() }

const computeWorkerJS = `
var calls = 0;
self.onmessage = async function (event) {
  var msg = event.data;
  if (msg.fn === 'hang') return;
  try {
    var result;
    if (msg.fn === 'count') {
      calls++;
      result = calls;
    } else if (msg.fn === 'sum') {
      var loaded = await WebAssembly.instantiateStreaming(fetch(msg.payload.wasmURL));
      result = loaded.instance.exports.sum(msg.payload.a, msg.payload.b);
    } else if (msg.fn === 'fail') {
      throw new Error('worker rejected task');
    } else {
      throw new Error('unknown function');
    }
    self.postMessage({ id: msg.id, ok: true, result: result });
  } catch (err) {
    self.postMessage({ id: msg.id, ok: false, error: err.message || String(err) });
  }
};`

const crashWorkerJS = `self.onmessage = function () { throw new Error('worker crashed'); };`

const moduleHelperJS = `export function triple(n) { return n * 3; }`

const moduleWorkerJS = `
import { triple } from '/__gofastr/compute-test-helper.mjs';
self.onmessage = async (event) => {
  const msg = event.data;
  if (msg.fn === 'progress') {
    self.postMessage({ event: 'started', data: msg.payload.tag });
    self.postMessage({ id: msg.id, progress: { step: 1, pct: 50 } });
    self.postMessage({ id: msg.id, progress: { step: 2, pct: 100 } });
    self.postMessage({ id: msg.id, ok: true, result: triple(msg.payload.n) });
    return;
  }
  if (msg.fn === 'transfer') {
    const view = new Float32Array(msg.payload.buf);
    let sum = 0;
    for (let i = 0; i < view.length; i++) sum += view[i];
    self.postMessage({ id: msg.id, ok: true, result: { len: view.length, sum: sum } });
    return;
  }
  if (msg.fn === 'slow') {
    await new Promise((r) => setTimeout(r, msg.payload.ms));
    self.postMessage({ id: msg.id, ok: true, result: 'done' });
    return;
  }
  if (msg.fn === 'fetchfs') {
    const res = await fetch(msg.payload.base + 'hello.json');
    const data = await res.json();
    self.postMessage({ id: msg.id, ok: true, result: data.msg });
    return;
  }
  self.postMessage({ id: msg.id, ok: false, error: 'unknown fn' });
};`

var sumWASM = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
	0x01, 0x07, 0x01, 0x60, 0x02, 0x7f, 0x7f, 0x01, 0x7f,
	0x03, 0x02, 0x01, 0x00,
	0x07, 0x07, 0x01, 0x03, 0x73, 0x75, 0x6d, 0x00, 0x00,
	0x0a, 0x09, 0x01, 0x07, 0x00, 0x20, 0x00, 0x20, 0x01, 0x6a, 0x0b,
}

func TestComputeMarkerPreloads(t *testing.T) {
	chromedptest.Parallel(t)
	got := runtime.NeededModules(`<div data-cui-compute></div>`)
	if want := []string{"compute"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("NeededModules=%v want %v", got, want)
	}
}

func TestComputeTaskRoundTrip(t *testing.T) {
	chromedptest.Parallel(t)
	base := startComputeServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var raw string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.compute`), chromedp.Evaluate[chromedp.Void](`window.__computeRoundTrip = 'pending'; (async function () {
  var c = window.__gofastr.compute;
  var first = await c.task('e2e-worker', 'count', null);
  var second = await c.task('e2e-worker', 'count', null);
  var wasmURL = c.wasmURL('e2e-wasm');
  var sum = await c.task('e2e-worker', 'sum', { wasmURL: wasmURL, a: 19, b: 23 });
  c.dispose('e2e-worker');
  var afterDispose = await c.task('e2e-worker', 'count', null);
  return JSON.stringify({ first: first, second: second, afterDispose: afterDispose, wasmURL: wasmURL, sum: sum });
})().then(function (result) { window.__computeRoundTrip = result; },
          function (error) { window.__computeRoundTrip = 'ERROR:' + error.message; });`), chromedp.Poll[chromedp.Void](`window.__computeRoundTrip !== 'pending'`), chromedptest.EvalInto(`window.__computeRoundTrip`, &raw))
	var got struct {
		First        int    `json:"first"`
		Second       int    `json:"second"`
		AfterDispose int    `json:"afterDispose"`
		WASMURL      string `json:"wasmURL"`
		Sum          int    `json:"sum"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("result JSON %q: %v", raw, err)
	}
	wasm, _ := compute.LookupWASM("e2e-wasm")
	wantURL := "/__gofastr/compute/e2e-wasm.wasm?v=" + wasm.Hash()
	if got.First != 1 || got.Second != 2 || got.AfterDispose != 1 {
		t.Fatalf("worker reuse/dispose counts=%d,%d,%d", got.First, got.Second, got.AfterDispose)
	}
	if got.WASMURL != wantURL {
		t.Fatalf("wasmURL=%q want %q", got.WASMURL, wantURL)
	}
	if got.Sum != 42 {
		t.Fatalf("sum=%d want 42", got.Sum)
	}
}

func TestComputeTaskRejects(t *testing.T) {
	chromedptest.Parallel(t)
	base := startComputeServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var raw string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.compute`), chromedp.Evaluate[chromedp.Void](`window.__computeRejects = 'pending'; (async function () {
  var c = window.__gofastr.compute;
  var out = {};
  try { await c.task('e2e-worker', 'fail', null); } catch (err) { out.protocol = err.message; }
  try { await c.task('e2e-crash-worker', 'count', null); } catch (err) { out.worker = err.message; }
  var realSetTimeout = window.setTimeout;
  window.setTimeout = function (fn, ms) {
    return realSetTimeout(fn, ms === 30000 ? 25 : ms);
  };
  try { await c.task('e2e-worker', 'hang', null); } catch (err) { out.timeout = err.message; }
  finally { window.setTimeout = realSetTimeout; }
  return JSON.stringify(out);
})().then(function (result) { window.__computeRejects = result; },
          function (error) { window.__computeRejects = 'ERROR:' + error.message; });`), chromedp.Poll[chromedp.Void](`window.__computeRejects !== 'pending'`), chromedptest.EvalInto(`window.__computeRejects`, &raw))
	var got map[string]string
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("result JSON: %v", err)
	}
	if got["protocol"] != "worker rejected task" {
		t.Fatalf("protocol error=%q", got["protocol"])
	}
	if !strings.Contains(got["worker"], "worker crashed") {
		t.Fatalf("worker error=%q", got["worker"])
	}
	if !strings.Contains(got["timeout"], "timed out") {
		t.Fatalf("timeout error=%q", got["timeout"])
	}
}

func TestComputeModuleProgressEventsTransferAndTimeouts(t *testing.T) {
	chromedptest.Parallel(t)
	base := startComputeServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var raw string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.compute`), chromedp.Evaluate[chromedp.Void](`window.__computeExt = 'pending'; (async function () {
  const c = window.__gofastr.compute;
  const events = [];
  const unsub = c.on('e2e-module-worker', (ev, data) => { events.push(ev + ':' + data); });
  const progresses = [];
  const tripled = await c.task('e2e-module-worker', 'progress', { tag: 'a', n: 7 }, {
    onProgress: (p) => {
      progresses.push(p.pct);
      if (p.step === 1) throw new Error('listener error must not break task');
    },
  });
  unsub();
  await c.task('e2e-module-worker', 'progress', { tag: 'b', n: 2 });

  const samples = new Float32Array([1.5, 2.5, 3.0]);
  const xfer = await c.task('e2e-module-worker', 'transfer', { buf: samples.buffer }, {
    transfer: [samples.buffer],
  });
  const detachedLen = samples.buffer.byteLength;

  let shortTimeoutErr = '';
  try {
    await c.task('e2e-module-worker', 'slow', { ms: 200 }, { timeoutMs: 25 });
  } catch (err) {
    shortTimeoutErr = err.message;
  }
  const ac = new AbortController();
  let abortedErr = '';
  const abortedTask = c.task('e2e-module-worker', 'slow', { ms: 200 }, { timeoutMs: 40, signal: ac.signal })
    .catch((err) => { abortedErr = err.message; });
  const survivingTask = c.task('e2e-module-worker', 'slow', { ms: 120 }, { timeoutMs: 0 });
  ac.abort();
  await abortedTask;
  const survivingDone = await survivingTask;
  if (!abortedErr.includes('aborted') || survivingDone !== 'done') {
    throw new Error('signal abort broke sibling: err=' + abortedErr + ' sibling=' + survivingDone);
  }
  const slowDone = await c.task('e2e-module-worker', 'slow', { ms: 60 }, { timeoutMs: 0 });
  let workerDefaultTimeoutErr = '';
  try {
    await c.task('e2e-short-worker', 'hang', null);
  } catch (err) {
    workerDefaultTimeoutErr = err.message;
  }
  let badTimeoutErr = '';
  try {
    await c.task('e2e-module-worker', 'slow', { ms: 1 }, { timeoutMs: -5 });
  } catch (err) {
    badTimeoutErr = err.message;
  }
  let nanTimeoutErr = '';
  try {
    await c.task('e2e-module-worker', 'slow', { ms: 1 }, { timeoutMs: Number.NaN });
  } catch (err) {
    nanTimeoutErr = err.message;
  }
  let hugeTimeoutErr = '';
  try {
    await c.task('e2e-module-worker', 'slow', { ms: 1 }, { timeoutMs: 2147483648 });
  } catch (err) {
    hugeTimeoutErr = err.message;
  }
  let badTransferErr = '';
  try {
    await c.task('e2e-module-worker', 'slow', { ms: 1 }, { transfer: 'nope' });
  } catch (err) {
    badTransferErr = err.message;
  }
  let badOnErr = '';
  try {
    c.on('e2e-module-worker', 'not-a-fn');
  } catch (err) {
    badOnErr = err.message;
  }
  const workerURL = c.workerURL('e2e-module-worker');
  const assetBase = c.assetBase('e2e-fs');
  const fsMsg = await c.task('e2e-module-worker', 'fetchfs', { base: assetBase });
  return JSON.stringify({
    tripled: tripled,
    progresses: progresses,
    events: events,
    xferLen: xfer.len,
    xferSum: xfer.sum,
    detachedLen: detachedLen,
    shortTimeoutErr: shortTimeoutErr,
    workerDefaultTimeoutErr: workerDefaultTimeoutErr,
    slowDone: slowDone,
    badTimeoutErr: badTimeoutErr,
    nanTimeoutErr: nanTimeoutErr,
    hugeTimeoutErr: hugeTimeoutErr,
    badTransferErr: badTransferErr,
    badOnErr: badOnErr,
    workerURL: workerURL,
    assetBase: assetBase,
    fsMsg: fsMsg,
  });
})().then(function (result) { window.__computeExt = result; },
          function (error) { window.__computeExt = 'ERROR:' + error.message; });`), chromedp.Poll[chromedp.Void](`window.__computeExt !== 'pending'`), chromedptest.EvalInto(`window.__computeExt`, &raw))
	var got computeExtResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("result JSON %q: %v", raw, err)
	}
	assertComputeExtResult(t, got)
}

type computeExtResult struct {
	Tripled                 int      `json:"tripled"`
	Progresses              []int    `json:"progresses"`
	Events                  []string `json:"events"`
	XferLen                 int      `json:"xferLen"`
	XferSum                 float64  `json:"xferSum"`
	DetachedLen             int      `json:"detachedLen"`
	ShortTimeoutErr         string   `json:"shortTimeoutErr"`
	WorkerDefaultTimeoutErr string   `json:"workerDefaultTimeoutErr"`
	SlowDone                string   `json:"slowDone"`
	BadTimeoutErr           string   `json:"badTimeoutErr"`
	NaNTimeoutErr           string   `json:"nanTimeoutErr"`
	HugeTimeoutErr          string   `json:"hugeTimeoutErr"`
	BadTransferErr          string   `json:"badTransferErr"`
	BadOnErr                string   `json:"badOnErr"`
	WorkerURL               string   `json:"workerURL"`
	AssetBase               string   `json:"assetBase"`
	FSMsg                   string   `json:"fsMsg"`
}

func assertComputeExtResult(t *testing.T, got computeExtResult) {
	t.Helper()
	if got.Tripled != 21 || !reflect.DeepEqual(got.Progresses, []int{50, 100}) || !reflect.DeepEqual(got.Events, []string{"started:a"}) {
		t.Fatalf("progress/events mismatch: %+v", got)
	}
	if got.XferLen != 3 || got.XferSum != 7 || got.DetachedLen != 0 {
		t.Fatalf("transfer len=%d sum=%v detached=%d", got.XferLen, got.XferSum, got.DetachedLen)
	}
	if !strings.Contains(got.ShortTimeoutErr, "timed out") || !strings.Contains(got.WorkerDefaultTimeoutErr, "timed out") || got.SlowDone != "done" {
		t.Fatalf("timeout mismatch: %+v", got)
	}
	if !strings.Contains(got.BadTimeoutErr, "timeoutMs") || !strings.Contains(got.NaNTimeoutErr, "timeoutMs") || !strings.Contains(got.HugeTimeoutErr, "2147483647") {
		t.Fatalf("badTimeoutErr=%q nanTimeoutErr=%q hugeTimeoutErr=%q", got.BadTimeoutErr, got.NaNTimeoutErr, got.HugeTimeoutErr)
	}
	if !strings.Contains(got.BadTransferErr, "transfer") || !strings.Contains(got.BadOnErr, "listener") {
		t.Fatalf("badTransferErr=%q badOnErr=%q", got.BadTransferErr, got.BadOnErr)
	}
	modAsset, _ := compute.LookupWorker("e2e-module-worker")
	if want := "/__gofastr/compute/e2e-module-worker.js?v=" + modAsset.Hash(); got.WorkerURL != want {
		t.Fatalf("workerURL=%q want %q", got.WorkerURL, want)
	}
	if got.AssetBase != "/__gofastr/compute/e2e-fs/" || got.FSMsg != "from-fs" {
		t.Fatalf("assetBase=%q fsMsg=%q", got.AssetBase, got.FSMsg)
	}
}

var e2eComputeFS = fstest.MapFS{
	"hello.json": {Data: []byte(`{"msg":"from-fs"}`)},
}

func startComputeServer(t *testing.T) string {
	t.Helper()
	compute.RegisterWorker("e2e-worker", []byte(computeWorkerJS))
	compute.RegisterWorker("e2e-crash-worker", []byte(crashWorkerJS))
	compute.RegisterWorkerWithOptions("e2e-module-worker", []byte(moduleWorkerJS), compute.WorkerOptions{
		Module:  true,
		Timeout: compute.NoTimeout,
	})
	compute.RegisterWorkerWithOptions("e2e-short-worker", []byte(computeWorkerJS), compute.WorkerOptions{
		Timeout: 25 * time.Millisecond,
	})
	compute.RegisterWASM("e2e-wasm", sumWASM)
	compute.RegisterFS("e2e-fs", e2eComputeFS)

	core, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	module, ok := runtime.Module("compute")
	if !ok {
		t.Fatal("compute module not embedded")
	}
	moduleHash := widget.RuntimeModuleHash("compute")
	worker, _ := compute.LookupWorker("e2e-worker")
	crash, _ := compute.LookupWorker("e2e-crash-worker")
	modWorker, _ := compute.LookupWorker("e2e-module-worker")
	shortWorker, _ := compute.LookupWorker("e2e-short-worker")
	wasm, _ := compute.LookupWASM("e2e-wasm")
	assetHashes := map[string]string{
		"/__gofastr/compute/e2e-worker.js":        worker.Hash(),
		"/__gofastr/compute/e2e-crash-worker.js":  crash.Hash(),
		"/__gofastr/compute/e2e-module-worker.js": modWorker.Hash(),
		"/__gofastr/compute/e2e-short-worker.js":  shortWorker.Hash(),
		"/__gofastr/compute/e2e-wasm.wasm":        wasm.Hash(),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/compute-test-helper.mjs", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write([]byte(moduleHelperJS))
	})
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write([]byte(core))
	})
	mux.HandleFunc("/__gofastr/runtime/compute.js", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("v") != moduleHash {
			http.Error(w, "missing module version", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write([]byte(module))
	})
	mux.HandleFunc("/__gofastr/compute/", func(w http.ResponseWriter, r *http.Request) {
		if wantHash, ok := assetHashes[r.URL.Path]; ok && r.URL.Query().Get("v") != wantHash {
			http.Error(w, "missing asset version", http.StatusBadRequest)
			return
		}
		widget.ServeComputeAsset(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head>%s</head><body>
<div id="compute-trigger" data-cui-compute></div>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, widget.RuntimeModuleManifestScript())
	})
	handler := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{})(mux)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL
}

// envelopeApplyRig serves the new runtime against one boot page and
// one navigation target whose partial answer is the test's envelope.
type envelopeApplyRig struct {
	srv *httptest.Server

	// envelope is the partial answer's body for /a (fill templates).
	envelope string

	mu      sync.Mutex
	partial map[string]int
	full    map[string]int
}

func (r *envelopeApplyRig) partials(p string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.partial[p]
}

func (r *envelopeApplyRig) fulls(p string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.full[p]
}

// newEnvelopeApplyRig builds the rig.
func newEnvelopeApplyRig(t *testing.T, markers string) *envelopeApplyRig {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	r := &envelopeApplyRig{partial: map[string]int{}, full: map[string]int{}}
	page := func(inner string) string {
		return `<!doctype html><html lang="en"><head><title>apply</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/a","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a></nav>` + markers +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(coreJS))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			r.partial[req.URL.Path]++
		} else {
			r.full[req.URL.Path]++
		}
		r.mu.Unlock()
		if req.Header.Get("X-Gofastr-Navigate") == "1" && req.URL.Path == "/a" && r.envelope != "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "A")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprint(w, r.envelope)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page(`<p id="screen-a">A-CONTENT</p>`))
	})
	r.srv = httptest.NewServer(mux)
	t.Cleanup(r.srv.Close)
	return r
}

// TestNestedTargetsFullLoads: an envelope whose fills address two NESTED regions — the outer area cell contains.
func TestNestedTargetsFullLoads(t *testing.T) {
	chromedptest.Parallel(t)
	rig := newEnvelopeApplyRig(t, `<div data-cui-area="l:site~wrap" id="wrap"><div data-cui-outlet="l:site#aside" id="aside">HOME-ASIDE</div></div>`)
	rig.envelope = `<template data-cui-fill="l:site">A-CONTENT</template>` +
		`<template data-cui-fill="l:site~wrap"><div data-cui-outlet="l:site#aside" id="aside">WRAP-OUTER</div></template>` +
		`<template data-cui-fill="l:site#aside">INNER-ASIDE</template>`
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var mainTxt, asideTxt string
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(rig.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goA`)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('main')?.textContent || ''`, &mainTxt), chromedptest.EvalInto(`document.getElementById('aside')?.textContent || ''`, &asideTxt))
	if rig.partials("/a") < 1 {
		t.Errorf("partial requests for /a = %d, want >= 1 (the click's fetch)", rig.partials("/a"))
	}
	if rig.fulls("/a") < 1 {
		t.Errorf("full-document requests for /a = %d, want >= 1 (nested fill targets must full-load, not apply)", rig.fulls("/a"))
	}
	if !strings.Contains(mainTxt, "A-CONTENT") {
		t.Errorf("main = %q, want the destination's A-CONTENT", mainTxt)
	}
	if !strings.Contains(asideTxt, "HOME-ASIDE") {
		t.Errorf("aside = %q, want the destination document's own content (never a half-applied fill)", asideTxt)
	}
}

// TestEnvelopeMissingTargetFullLoads: an envelope whose fills name an address no DOM holds (l:site#ghost) is a.
func TestEnvelopeMissingTargetFullLoads(t *testing.T) {
	chromedptest.Parallel(t)
	rig := newEnvelopeApplyRig(t, `<div data-cui-outlet="l:site#aside" id="aside">HOME-ASIDE</div>`)
	rig.envelope = `<template data-cui-fill="l:site">A-CONTENT</template>` +
		`<template data-cui-fill="l:site#ghost">GHOST</template>`
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var mainTxt, asideTxt string
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(rig.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goA`)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('main')?.textContent || ''`, &mainTxt), chromedptest.EvalInto(`document.getElementById('aside')?.textContent || ''`, &asideTxt))
	if rig.fulls("/a") < 1 {
		t.Errorf("full-document requests for /a = %d, want >= 1 (an unresolvable fill address must full-load, not apply)", rig.fulls("/a"))
	}
	if !strings.Contains(mainTxt, "A-CONTENT") {
		t.Errorf("main = %q, want the destination's A-CONTENT", mainTxt)
	}
	if asideTxt != "HOME-ASIDE" {
		t.Errorf("aside = %q, want the destination document's own content (the ghost fill never applied)", asideTxt)
	}
}

// TestEnvelopeScriptsDoNotRun: a fill's bytes are markup, not code — parsed into the inert detached template and.
func TestEnvelopeScriptsDoNotRun(t *testing.T) {
	chromedptest.Parallel(t)
	rig := newEnvelopeApplyRig(t, `<div data-cui-outlet="l:site#aside" id="aside">HOME-ASIDE</div>`)
	rig.envelope = `<template data-cui-fill="l:site">A-CONTENT</template>` +
		`<template data-cui-fill="l:site#aside"><script>window.__pwned=1</script><img onerror="window.__imgPwned=1"><span id="fill-body">FILL</span></template>`
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var pwned, imgPwned, hasScript bool
	chromedptest.MustDof(t, ctx, "run", chromedp.Navigate(rig.srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`goA`)), chromedp.Click(chromedp.ID(`goA`)), chromedp.WaitVisible(chromedp.ID(`fill-body`)), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`window.__pwned === undefined`, &pwned), chromedptest.EvalInto(`window.__imgPwned === undefined`, &imgPwned), chromedptest.EvalInto(`!!document.querySelector('#aside script')`, &hasScript))
	if !pwned {
		t.Error("a fill's <script> executed (window.__pwned set) — fills must apply as inert markup")
	}
	if !imgPwned {
		t.Error("a fill's <img onerror> fired — fills must apply as inert markup")
	}
	if !hasScript {
		t.Error("the script NODE should be present and inert (parsed, never executed)")
	}
}

func mountExternalRuntime(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(coreJS))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
}

func serveLeaveCapture(w http.ResponseWriter, req *http.Request, home string, inOutlet bool, page func(string) string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if req.Header.Get("X-Gofastr-Navigate") == "1" {
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		w.Header().Set("X-Gofastr-Envelope", "2")
		if req.URL.Path == "/a" {
			fmt.Fprint(w, `<template data-cui-fill="l:site"><p id="screen-a">A-CONTENT</p></template>`)
			if inOutlet {
				fmt.Fprint(w, `<template data-cui-fill="l:site#side">A-SIDE</template>`)
			}
			return
		}
		fmt.Fprint(w, `<template data-cui-fill="l:site">`+home+`</template>`)
		return
	}
	if req.URL.Path == "/a" {
		fmt.Fprint(w, page(`<p id="screen-a">A-CONTENT</p>`))
		return
	}
	fmt.Fprint(w, page(home))
}

// leaveCaptureServer: "/" and "/a" share the l:site layer, so a navigation between them swaps the l:site slot and.
func leaveCaptureServer(t *testing.T, outlet ...bool) *httptest.Server {
	t.Helper()
	button := `<button id="rb" type="button" data-cui-rpc="/slow">Save</button>`
	inOutlet := len(outlet) > 0 && outlet[0]
	side, home := "SIDE", button
	if inOutlet {
		side, home = button, `<p id="screen-home">HOME</p>`
	}
	page := func(inner string) string {
		return `<!doctype html><html lang="en"><head><title>leave</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a></nav>` +
			`<div data-cui-outlet="l:site#side" id="side">` + side + `</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mountExternalRuntime(t, mux)
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		serveLeaveCapture(w, req, home, inOutlet, page)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestLeaveCaptureScrubsOutletRPC(t *testing.T) {
	chromedptest.Parallel(t)
	server := leaveCaptureServer(t, true)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var state string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL), chromedp.WaitVisible(chromedp.ID(`rb`)), chromedp.Click(chromedp.ID(`rb`)), chromedp.Poll[chromedp.Void](`document.getElementById('rb').classList.contains('cui-loading')`), chromedp.Click(chromedp.ID(`goA`)), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(2100*time.Millisecond), chromedptest.EvalInto(`(() => {const button=document.getElementById('rb');return JSON.stringify({disabled:button.disabled,busy:button.getAttribute('aria-busy'),loading:button.classList.contains('cui-loading')});})()`, &state))
	if state != `{"disabled":false,"busy":null,"loading":false}` {
		t.Fatalf("replayed outlet RPC: %s", state)
	}
}

// TestLeaveCaptureDropsInFlightState: leaving a page while an rpc is in flight captured the live markup with the.
func TestLeaveCaptureDropsInFlightState(t *testing.T) {
	chromedptest.Parallel(t)
	srv := leaveCaptureServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())

	var state string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`rb`)), chromedp.Sleep(500*time.Millisecond), chromedp.Click(chromedp.ID(`rb`)), chromedp.Sleep(200*time.Millisecond), chromedp.Click(chromedp.ID(`goA`)), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`rb`)), chromedp.Sleep(3*time.Second), chromedptest.EvalInto(`(() => {
			const b = document.getElementById('rb');
			return JSON.stringify({ disabled: b.disabled, busy: b.getAttribute('aria-busy'), loading: b.classList.contains('cui-loading') });
		})()`, &state))
	want := `{"disabled":false,"busy":null,"loading":false}`
	if state != want {
		t.Fatalf("restored button after Back: %s, want %s", state, want)
	}
}

type addressPage struct{ project string }

func (page *addressPage) SetParams(params map[string]string) { page.project = params["project"] }
func (page *addressPage) Render() render.HTML                { return render.Text(page.project) }

type addressAside struct{}

func (*addressAside) Render() render.HTML { return render.Text("READY-ASIDE") }

func TestDeferredParamUsesServerAddress(t *testing.T) {
	chromedptest.Parallel(t)
	for _, param := range []string{"{project}", ":project"} {
		t.Run(param, func(t *testing.T) {
			server, parts := addressServer(t, param)
			for _, example := range []struct{ path, value string }{
				{"/projects/a%2Fb", "a/b"},
				{"/projects/%25", "%"},
				{"/projects/a%252Fb", "a%2Fb"},
				{"/projects/%2525", "%25"},
			} {
				t.Run(example.path, func(t *testing.T) {
					deferredAddressFollows(t, server, parts, example.path, example.value)
				})
			}
		})
	}
}

type addressPart struct {
	address string
	markup  string
	status  int
	body    string
}

// addressServer serves a project screen group keyed by param, whose deferred aside outlet is filled by a part.
func addressServer(t *testing.T, param string) (*httptest.Server, chan addressPart) {
	t.Helper()
	application := app.NewApp("Addresses")
	shell := app.NewLayout("shell", app.LayoutSpec{}, func(_ context.Context, layout *app.LayoutTree) render.HTML {
		return layout.Primary()
	})
	aside := app.NewOutlet("aside", app.OutletOptions{
		Deferred: true,
		Loading:  &app.Loading{Show: app.LoadingComponent(render.Text("LOADING-ASIDE"))},
	})
	project := app.NewLayout("project", app.LayoutSpec{Outlets: []*app.Outlet{aside}}, func(_ context.Context, layout *app.LayoutTree) render.HTML {
		return render.Join(layout.Primary(), layout.Place(aside))
	})
	application.SetDefaultLayout(shell)
	group := app.NewScreenGroup("/projects/"+param, project)
	group.Screen(app.NewScreen("/projects/"+param, &addressPage{}).Fill(aside, &addressAside{}), nil)
	group.Screen(app.NewScreen("/projects/"+param+"/detail", &addressPage{}).Fill(aside, &addressAside{}), nil)
	application.Router.ScreenGroup(group)
	host := uihost.New(application)
	parts := make(chan addressPart, 32)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		address := request.Header.Get("X-Gofastr-Part")
		if address == "" {
			host.ServeHTTP(writer, request)
			return
		}
		response := httptest.NewRecorder()
		host.ServeHTTP(response, request)
		for name, values := range response.Header() {
			writer.Header()[name] = values
		}
		writer.WriteHeader(response.Code)
		_, _ = writer.Write(response.Body.Bytes())
		parts <- addressPart{address, request.Header.Get("X-Gofastr-Markup"), response.Code, response.Body.String()}
	}))
	t.Cleanup(server.Close)
	return server, parts
}

// deferredAddressFollows navigates from the project page at path to its detail page and checks the deferred part and.
func deferredAddressFollows(t *testing.T, server *httptest.Server, parts chan addressPart, projectPath, value string) {
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	path := projectPath + "/detail"
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+projectPath), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('envelope')`), chromedp.Poll[chromedp.Void](`!!window.__gofastr?._navHooks?.envelope`, chromedp.WithPollingTimeout(5*time.Second)), chromedp.Evaluate[chromedp.Void](`window.stamp=1;window.naved='';window.filled=[];window.addEventListener('gofastr:navigate',()=>window.naved=location.pathname);window.addEventListener('gofastr:fill',event=>window.filled.push(event.detail.addr))`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate(`+strconv.Quote(path)+`)`))
	want := "g:/projects/" + value + "/:project"
	select {
	case result := <-parts:
		if result.markup != runtime.MarkupVersion {
			t.Errorf("part markup = %q, want %q", result.markup, runtime.MarkupVersion)
		}
		if result.address != want+"#aside" || result.status != http.StatusOK {
			t.Fatalf("part address=%q status=%d body=%s, want %q status=200", result.address, result.status, result.body, want+"#aside")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no deferred part request")
	}
	var address string
	if err := chromedp.Do(ctx,
		chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.naved===%q && window.stamp===1 && window.filled.includes(%q) && [...document.querySelectorAll('[data-cui-outlet]')].some(outlet=>outlet.getAttribute('data-cui-outlet')===%q && outlet.textContent==='READY-ASIDE')`, path, want+"#aside", want+"#aside"), chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.querySelector('[data-cui-layout-key^="g:"]').getAttribute('data-cui-layout-key')`, &address)); err != nil {
		var state string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({nav:window.naved,stamp:window.stamp,path:location.pathname,outlets:[...document.querySelectorAll('[data-cui-outlet]')].map(outlet=>[outlet.getAttribute('data-cui-outlet'),outlet.textContent])})`, &state))
		t.Fatalf("%v: %s", err, state)
	}
	if address != want {
		t.Fatalf("live layout key=%q, want %q", address, want)
	}
}

func serveEnvelopeSeed(w http.ResponseWriter, req *http.Request, doc func(string, string) string, site func(string) string) {
	const (
		home      = `<p id="screen-home"><span data-cui-signal="quantity">1</span><span id="home-cart" data-cui-signal="cart">0</span></p>`
		screenA   = `<p id="screen-a"><span data-cui-signal="quantity">10</span><span id="a-cart" data-cui-signal="cart">0</span></p>`
		prototype = `<p id="screen-prototype"><span data-cui-signal="newGlobal">7</span><span data-cui-signal="toString">11</span><span data-cui-signal="valueOf">12</span></p>`
	)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	switch req.URL.Path {
	case "/c", "/c2":
		qty, inner := "7", `<p id="screen-c">C</p>`
		if req.URL.Path == "/c2" {
			qty, inner = "8", `<p id="screen-c2">C2</p>`
		}
		fmt.Fprint(w, doc(`{"quantity":`+qty+`,"cart":0}`,
			`<div data-cui-layout="other" data-cui-layout-key="l:other"><nav><a id="goC2" href="/c2">C2</a></nav>`+
				`<main role="main" tabindex="-1" data-cui-layout-slot="l:other">`+inner+`</main></div>`))
		return
	case "/s":
		fmt.Fprint(w, doc(`{"quantity":5,"cart":0}`, site(`<p id="screen-s">S</p>`)))
		return
	case "/f":
		fmt.Fprint(w, doc(`{"quantity":6,"cart":0}`, strings.Replace(site(`<p id="screen-f">F</p>`),
			`<main`, `<div data-cui-outlet="l:site#extra">X</div><main`, 1)))
		return
	}
	if req.Header.Get("X-Gofastr-Navigate") == "1" {
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		w.Header().Set("X-Gofastr-Envelope", "2")
		switch req.URL.Path {
		case "/prototype":
			fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":3},"g":{"newGlobal":7,"toString":11,"valueOf":12}}</script><template data-cui-fill="l:site">`+prototype+`</template>`)
		case "/prototype-page":
			fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":3,"toString":21,"valueOf":22},"g":{}}</script><template data-cui-fill="l:site"><p id="screen-prototype-page"><span data-cui-signal="toString">21</span><span data-cui-signal="valueOf">22</span></p></template>`)
		case "/a":
			fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":10},"g":{"cart":0}}</script><template data-cui-fill="l:site">`+screenA+`</template>`)
		default:
			fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":1},"g":{"cart":0}}</script><template data-cui-fill="l:site">`+home+`</template>`)
		}
		return
	}
	switch req.URL.Path {
	case "/a":
		fmt.Fprint(w, doc(`{"quantity":10,"cart":0}`, site(screenA)))
	case "/prototype":
		fmt.Fprint(w, doc(`{"quantity":3,"newGlobal":7,"toString":11,"valueOf":12}`, site(prototype)))
	default:
		fmt.Fprint(w, doc(`{"quantity":1,"cart":0}`, site(home)))
	}
}

// envelopeSeedServer: "/" and "/a" share the l:site layer and an outlet, so the envelope navigator takes every navigation.
func envelopeSeedServer(t *testing.T) *httptest.Server {
	t.Helper()
	routes := `[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]},{"path":"/prototype","layouts":["l:site"]},{"path":"/prototype-page","layouts":["l:site"]},{"path":"/s","layouts":["l:site"]},{"path":"/f","layouts":["l:site"]},{"path":"/c","layouts":["l:other"]},{"path":"/c2","layouts":["l:other"]}]`
	doc := func(seed, body string) string {
		return `<!doctype html><html lang="en"><head><title>seed</title>` +
			`<script type="application/json" id="gofastr-routes">` + routes + `</script>` +
			`<script type="application/json" id="gofastr-signals">` + seed + `</script>` +
			`<script type="application/json" id="gofastr-signals-page">["quantity"]</script>` +
			`</head><body>` + body + `<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	site := func(inner string) string {
		return `<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a><a id="goPrototype" href="/prototype">Prototype names</a><a id="goPrototypePage" href="/prototype-page">Prototype page</a><a id="goS" href="/s">S</a><a id="goC" href="/c">C</a><a id="goF" href="/f">F</a></nav>` +
			`<div data-cui-outlet="l:site#side" id="side">SIDE</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main></div>`
	}
	mux := http.NewServeMux()
	mountExternalRuntime(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) { serveEnvelopeSeed(w, req, doc, site) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A cache replay through the envelope navigator restores the page's page-scoped signals, not only its route.* keys.
func TestEnvelopeReplayRestoresPageSignals(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	qty := func(dst *string) chromedp.Action[chromedp.Void] {
		return chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, dst)
	}
	var onA, back1, fwd, back2, cart string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(500*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; __gofastr.setSignal('cart', 3); true`), chromedp.Click(chromedp.ID(`goA`)), chromedp.WaitVisible(chromedp.ID(`screen-a`)), qty(&onA), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(200*time.Millisecond), qty(&back1), chromedp.Evaluate[chromedp.Void](`history.forward(); true`), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(200*time.Millisecond), qty(&fwd), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(200*time.Millisecond), qty(&back2), chromedptest.EvalInto(`String(__gofastr.getSignal('cart'))`, &cart), chromedptest.EvalInto(`window.__softMark === 1`, &soft))
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onA != "10" {
		t.Fatalf("quantity on /a = %s, want its envelope's 10", onA)
	}
	if back1 != "1" {
		t.Errorf("Back to the boot page: quantity = %s, want its seed 1", back1)
	}
	if fwd != "10" {
		t.Errorf("Forward to /a from the cache: quantity = %s, want its envelope's 10", fwd)
	}
	if back2 != "1" {
		t.Errorf("Back to the re-captured boot page: quantity = %s, want 1", back2)
	}
	if cart != "3" {
		t.Errorf("global cart = %s after the replays, want the user's 3", cart)
	}
}

// A fill and a cache replay through the envelope navigator paint the stored global into the markup they bring.
func TestEnvelopeSwapShowsStoredGlobal(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var onA, back string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(500*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; __gofastr.setSignal('cart', 3); true`), chromedp.Click(chromedp.ID(`goA`)), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedptest.Into(&onA, chromedp.Text(chromedp.ID(`a-cart`))), chromedp.Evaluate[chromedp.Void](`__gofastr.setSignal('cart', 4); history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(200*time.Millisecond), chromedptest.Into(&back, chromedp.Text(chromedp.ID(`home-cart`))), chromedptest.EvalInto(`window.__softMark === 1`, &soft))
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onA != "3" {
		t.Errorf("cart badge filled into /a = %s, want the stored 3", onA)
	}
	if back != "4" {
		t.Errorf("cart badge after Back to the boot page = %s, want the stored 4", back)
	}
}

func TestEnvelopeSeedsPrototypeNamedGlobals(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	type snapshot struct {
		Name, Value, Text string
		Own, Global       bool
	}
	var seeded, replayed []snapshot
	var soft bool
	read := `['newGlobal', 'toString', 'valueOf'].map(name => ({
  name, value: String(__gofastr.getSignal(name)),
  text: document.querySelector('[data-cui-signal="' + name + '"]').textContent,
  own: Object.prototype.hasOwnProperty.call(__gofastr._signals, name),
  global: __gofastr._signals[name]?.global === true
}))`
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Evaluate[chromedp.Void](`window.__prototypeNavMark = true`), chromedp.Click(chromedp.ID(`goPrototype`)), chromedp.WaitVisible(chromedp.ID(`screen-prototype`)), chromedp.Poll[chromedp.Void](`Boolean(window.__gofastr?._navHooks?.envelope)`), chromedptest.EvalInto(read, &seeded), chromedp.Evaluate[chromedp.Void](`__gofastr.setSignal('newGlobal', 70); __gofastr.setSignal('toString', 110); __gofastr.setSignal('valueOf', 120); history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Evaluate[chromedp.Void](`history.forward(); true`), chromedp.WaitVisible(chromedp.ID(`screen-prototype`)), chromedptest.EvalInto(read, &replayed), chromedptest.EvalInto(`window.__prototypeNavMark === true`, &soft))
	if !soft {
		t.Fatal("expected envelope soft navigation without a document reload")
	}
	for _, stage := range []struct {
		name string
		rows []snapshot
		want map[string]string
	}{
		{"first envelope seed", seeded, map[string]string{"newGlobal": "7", "toString": "11", "valueOf": "12"}},
		{"cached replay", replayed, map[string]string{"newGlobal": "70", "toString": "110", "valueOf": "120"}},
	} {
		if len(stage.rows) != len(stage.want) {
			t.Fatalf("%s returned %d globals, want %d", stage.name, len(stage.rows), len(stage.want))
		}
		for _, row := range stage.rows {
			if want := stage.want[row.Name]; row.Value != want || row.Text != want || !row.Own || !row.Global {
				t.Errorf("%s %s: value=%q text=%q own=%v global=%v, want %q and an own global slot", stage.name, row.Name, row.Value, row.Text, row.Own, row.Global, want)
			}
		}
	}
	assertEnvelopePagePrototypeKeys(t, ctx, srv.URL)
}

func assertEnvelopePagePrototypeKeys(t *testing.T, ctx context.Context, baseURL string) {
	t.Helper()
	var pageProtoClean bool
	var pageToString, pageValueOf string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(baseURL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Click(chromedp.ID(`goPrototypePage`)),
		chromedp.WaitVisible(chromedp.ID(`screen-prototype-page`)),
		chromedp.Poll[chromedp.Void](`Boolean(window.__gofastr?._navHooks?.envelope)`),
		chromedptest.EvalInto(`Object.prototype.toString.value === undefined && Object.prototype.valueOf.value === undefined`, &pageProtoClean),
		chromedptest.EvalInto(`String(__gofastr.getSignal('toString'))`, &pageToString),
		chromedptest.EvalInto(`String(__gofastr.getSignal('valueOf'))`, &pageValueOf),
	); err != nil {
		t.Fatalf("chromedp (page-scoped prototype keys): %v", err)
	}
	if !pageProtoClean {
		t.Errorf("SECURITY: [runtime] applyPartialSeed polluted Object.prototype.toString.value or Object.prototype.valueOf.value")
	}
	if pageToString != "21" || pageValueOf != "22" {
		t.Errorf("page-scoped prototype signals = (%q, %q), want (\"21\", \"22\")", pageToString, pageValueOf)
	}
}

// A page whose cache entry was invalidated while it was live still leaves with its own page-scoped seed.
func TestInvalidatedPageKeepsSeed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var back, fwd string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(500*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`), chromedp.Click(chromedp.ID(`goA`)), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(200*time.Millisecond), chromedp.Evaluate[chromedp.Void](`__gofastr.invalidate('/a'); true`), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &back), chromedp.Evaluate[chromedp.Void](`history.forward(); true`), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &fwd), chromedptest.EvalInto(`window.__softMark === 1`, &soft))
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if back != "1" {
		t.Fatalf("Back to the boot page: quantity = %s, want 1", back)
	}
	if fwd != "10" {
		t.Errorf("Forward to the invalidated /a: quantity = %s, want its envelope's 10", fwd)
	}
}

// A plain partial (no envelope) the envelope navigator applied keeps its seed when the page is re-captured on leave.
func TestEnvelopePlainPartialKeepsSeed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := plainPartialSeedServer(t)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var onP, home1, replayP string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(500*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`), chromedp.Click(chromedp.ID(`goP`)), chromedp.WaitVisible(chromedp.ID(`screen-p`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &onP), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &home1), chromedp.Evaluate[chromedp.Void](`history.forward(); true`), chromedp.WaitVisible(chromedp.ID(`screen-p`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &replayP), chromedp.Evaluate[chromedp.Void](`__gofastr.invalidate('*'); true`), chromedp.Click(chromedp.ID(`goHome`)), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`window.__softMark === 1`, &soft))
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onP != "4" || home1 != "1" {
		t.Fatalf("quantity on /p = %s and back home = %s, want 4 and 1", onP, home1)
	}
	if replayP != "4" {
		t.Errorf("Forward to the re-captured /p: quantity = %s, want its partial's 4", replayP)
	}
}

// plainPartialSeedServer serves "/" and "/p", each with a page-scoped quantity, answering navigations with plain.
func plainPartialSeedServer(t *testing.T) *httptest.Server {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	page := func(seed, inner string) string {
		return `<!doctype html><html lang="en"><head><title>plain</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/p","layouts":["l:site"]}]</script>` +
			`<script type="application/json" id="gofastr-signals">` + seed + `</script>` +
			`<script type="application/json" id="gofastr-signals-page">["quantity"]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goP" href="/p">P</a><a id="goHome" href="/">home</a></nav>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	home := `<div data-cui-outlet="l:site#in" id="in">IN</div><p id="screen-home"><span data-cui-signal="quantity">1</span></p>`
	screenP := `<div data-cui-outlet="l:site#in" id="in">IN</div><p id="screen-p"><span data-cui-signal="quantity">4</span></p>`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(coreJS))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if req.URL.Path == "/p" {
				fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":4},"g":{"cart":0}}</script>`+screenP)
			} else {
				fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":1},"g":{"cart":0}}</script>`+home)
			}
			return
		}
		if req.URL.Path == "/p" {
			fmt.Fprint(w, page(`{"quantity":4,"cart":0}`, screenP))
			return
		}
		fmt.Fprint(w, page(`{"quantity":1,"cart":0}`, home))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A whole document the envelope navigator swaps in applies its page-scoped seed: the cross-chain swap (/c) folded.
func TestEnvelopeDocSwapAppliesPageSignals(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	for _, tc := range []struct{ link, screen, want string }{
		{"#goC", "#screen-c", "7"},
		{"#goS", "#screen-s", "5"},
		{"#goF", "#screen-f", "6"},
	} {
		t.Run(tc.screen, func(t *testing.T) { docSwapAppliesSeed(t, srv, tc.link, tc.screen, tc.want) })
	}
}

// docSwapAppliesSeed follows link from the boot page to the swapped-in document showing screen and checks its.
func docSwapAppliesSeed(t *testing.T, srv *httptest.Server, link, screen, want string) {
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var qty, back, cart string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(500*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; __gofastr.setSignal('cart', 3); true`), chromedp.Click(chromedp.CSS(link)), chromedp.WaitVisible(chromedp.CSS(screen)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &qty), chromedptest.EvalInto(`String(__gofastr.getSignal('cart'))`, &cart), chromedptest.EvalInto(`window.__softMark === 1`, &soft), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Evaluate[chromedp.Void](`history.forward(); true`), chromedp.WaitVisible(chromedp.CSS(screen)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &back))
	if !soft {
		t.Fatal("the navigation reloaded the document; the test needs a soft swap")
	}
	if qty != want {
		t.Errorf("quantity = %s after the swap, want the document's %s", qty, want)
	}
	if cart != "3" {
		t.Errorf("global cart = %s, want the user's 3", cart)
	}
	if back != want {
		t.Errorf("quantity = %s on the cached replay, want %s", back, want)
	}
}

// The entry a cross-chain swap caches holds the document's seed, so a Back inside the new chain replays it: /c's.
func TestEnvelopeCrossChainEntryKeepsSeed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var onC2, back string
	var soft bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`screen-home`)), chromedp.Sleep(500*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`), chromedp.Click(chromedp.ID(`goC`)), chromedp.WaitVisible(chromedp.ID(`screen-c`)), chromedp.Sleep(200*time.Millisecond), chromedp.Click(chromedp.ID(`goC2`)), chromedp.WaitVisible(chromedp.ID(`screen-c2`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &onC2), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(chromedp.ID(`screen-c`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &back), chromedptest.EvalInto(`window.__softMark === 1`, &soft))
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onC2 != "8" {
		t.Fatalf("quantity on /c2 = %s, want its document's 8", onC2)
	}
	if back != "7" {
		t.Errorf("Back to /c replayed quantity %s, want its document's 7", back)
	}
}

func TestEnvelopeResolvesTypedGroupKeys(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("running the served envelope module requires Node.js")
	}
	source, ok := runtime.Module("envelope")
	if !ok {
		t.Fatal("missing envelope module")
	}
	const setup = `
global.document = {
  querySelector: () => null,
  createElement: () => ({content: {querySelector: () => null}}),
};
global.window = {
  __gofastr_routes: [{path: '/projects/:project:int/detail'}],
  __gofastr: {
    _navHooks: {}, _navShown: true, _docSeed: () => '',
    _unlocalize: (p) => p, _routeSeg: (s) => s,
    _routeMatch: (pattern, segment) => pattern === ':project:int' ? /^\d+$/.test(segment) : pattern === segment,
  },
};`
	const assert = `
const {subst} = window.__gofastr._navHooks.envelope;
for (const param of ['{project:int}', ':project:int', '{project}']) {
  const got = subst('g:/projects/' + param + '/:project#aside', '/projects/42/detail');
  if (got !== 'g:/projects/42/:project#aside') {
    process.stderr.write('unresolved group address: ' + got + '\n');
    process.exitCode = 1;
  }
}`
	cmd := exec.CommandContext(t.Context(), node)
	cmd.Stdin = strings.NewReader(setup + "\n" + source + "\n" + assert)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("envelope substitution: %v\n%s", err, output)
	}
}

// nestedBackServer: "/g/a" and "/g/b" sit on l:site then l:g, with no outlets, so the plain navigator runs.
func nestedBackServer(t *testing.T) *httptest.Server {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	screen := func(name string) string {
		return `<p id="screen">` + name + `</p>`
	}
	qty := map[string]string{"A": "1", "B": "10"}
	page := func(name string) string {
		return `<!doctype html><html lang="en"><head><title>` + name + `</title>` +
			`<meta name="description" content="` + name + ` desc" data-cui-page-meta>` +
			`<script type="application/json" id="gofastr-signals">{"quantity":` + qty[name] + `}</script>` +
			`<script type="application/json" id="gofastr-signals-page">["quantity"]</script>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/g/a","layouts":["l:site","l:g"]},{"path":"/g/b","layouts":["l:site","l:g"]}]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/g/a">A</a><a id="goB" href="/g/b">B</a></nav>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` +
			`<div data-cui-layout="g" data-cui-layout-key="l:g" id="gwrap"><input id="gq" type="text">` +
			`<div data-cui-layout-slot="l:g" id="gslot">` + screen(name) + `</div></div>` +
			`</main></div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(coreJS))
	})
	mux.HandleFunc("/g/", func(w http.ResponseWriter, req *http.Request) {
		name := map[string]string{"/g/a": "A", "/g/b": "B"}[req.URL.Path]
		if name == "" {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:g")
			w.Header().Set("X-Gofastr-Title", name)
			fmt.Fprint(w, `<template data-cui-page-head="&lt;meta name=&quot;description&quot; content=&quot;`+name+` desc&quot; data-cui-page-meta&gt;"></template>`+
				`<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":`+qty[name]+`}}</script>`+screen(name))
			return
		}
		fmt.Fprint(w, page(name))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// Back to the first page of a visit keeps a shared nested layout's DOM (2026-10-27 bug bash R17).
func TestPlainBackKeepsSharedNestedLayout(t *testing.T) {
	chromedptest.Parallel(t)
	srv := nestedBackServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var screen, typed, desc, qtyB, qtyBack string
	var same, soft bool
	var layers int
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/g/a"), chromedp.WaitVisible(chromedp.ID(`gq`)), chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; document.getElementById('gwrap').__mark = 1; document.getElementById('gq').value = 'kept'; true`), chromedp.Click(chromedp.ID(`goB`)), chromedp.WaitVisible(`//p[@id="screen" and text()="B"]`), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &qtyB), chromedp.Evaluate[chromedp.Void](`history.back(); true`), chromedp.WaitVisible(`//p[@id="screen" and text()="A"]`), chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`document.getElementById('screen').textContent`, &screen), chromedptest.EvalInto(`document.getElementById('gwrap').__mark === 1`, &same), chromedptest.EvalInto(`document.querySelectorAll('[data-cui-layout-key="l:g"]').length`, &layers), chromedptest.EvalInto(`document.getElementById('gq').value`, &typed), chromedptest.EvalInto(`window.__softMark === 1`, &soft), chromedptest.EvalInto(`document.querySelector('meta[name="description"]').content`, &desc), chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &qtyBack))
	if !soft {
		t.Fatal("Back reloaded the document")
	}
	if screen != "A" {
		t.Fatalf("Back showed %q, want A", screen)
	}
	if qtyB != "10" {
		t.Fatalf("on B quantity = %s, want B's seed 10 (the fixture never moved it)", qtyB)
	}
	if desc != "A desc" || qtyBack != "1" {
		t.Errorf("Back kept B's page state: description %q, quantity %s (want \"A desc\", 1)", desc, qtyBack)
	}
	if layers != 1 {
		t.Errorf("Back left %d l:g layers, want 1: the entry's own copy of the layer landed inside its cell", layers)
	}
	if !same || typed != "kept" {
		t.Fatalf("Back rebuilt the shared l:g layer: same element %v, input %q (want true, \"kept\")", same, typed)
	}
}

// nonHTMLServer: "/raw", "/rawp" and "/rawx" answer 200 text/markdown, the shape of a docs site's raw-markdown route.
func nonHTMLServer(t *testing.T, envelope bool) *httptest.Server {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	main := `<main role="main" tabindex="-1" id="main"><p id="screen-home">HOME</p></main>`
	site := `[]`
	if envelope {
		main = `<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<div data-cui-outlet="l:site#side" id="side">SIDE</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main"><p id="screen-home">HOME</p></main></div>`
		site = `["l:site"]`
	}
	doc := func(main string) string {
		return `<!doctype html><html lang="en"><head><title>nonhtml</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":` + site + `},{"path":"/mixed","layouts":` + site + `},{"path":"/raw","layouts":` + site + `},{"path":"/plain","layouts":[]},{"path":"/rawp","layouts":[]},{"path":"/rawx","layouts":["l:other"]}]</script>` +
			`</head><body><nav><a id="goRaw" href="/raw">raw</a><a id="goRawX" href="/rawx">rawx</a><a id="goPlain" href="/plain">plain</a><a id="goRawP" href="/rawp">rawp</a><a id="goMixed" href="/mixed">mixed</a></nav>` +
			main + `<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	page, plain := doc(main), doc(`<main role="main" tabindex="-1" id="main"><p id="screen-plain">PLAIN</p></main>`)
	mixed := doc(strings.Replace(main, `<p id="screen-home">HOME</p>`, `<p id="screen-mixed">MIXED</p>`, 1))
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(coreJS))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/mixed":
			w.Header().Set("Content-Type", "Text/HTML; Charset=UTF-8")
			fmt.Fprint(w, mixed)
			return
		case "/raw", "/rawp", "/rawx":
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			fmt.Fprint(w, "# Raw\n\nnot a page\n")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if req.URL.Path == "/plain" {
			fmt.Fprint(w, plain)
			return
		}
		fmt.Fprint(w, page)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestNavAcceptsMixedCaseHTMLAnswer(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		t.Run(fmt.Sprintf("envelope=%v", envelope), func(t *testing.T) { navAcceptsMixedCaseHTML(t, envelope) })
	}
}

// navAcceptsMixedCaseHTML checks a Text/HTML answer swaps in softly,
// through the envelope navigator when envelope.
func navAcceptsMixedCaseHTML(t *testing.T, envelope bool) {
	srv := nonHTMLServer(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.CSS("#screen-home")))
	if envelope {
		chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`void window.__gofastr.loadModule('envelope')`))
	}
	hook := fmt.Sprintf("!!window.__gofastr?._navHooks?.envelope?.nav === %t", envelope)
	if err := chromedptest.Poll(ctx, hook, 10*time.Second); err != nil {
		t.Fatalf("waiting for navigator mode: %v", err)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__softMark = 1`), chromedp.Click(chromedp.CSS("#goMixed")))
	if err := chromedptest.Poll(ctx, `location.pathname === '/mixed' && !!document.getElementById('screen-mixed')`, 10*time.Second); err != nil {
		t.Fatalf("mixed-case HTML response did not swap in: %v", err)
	}
	var soft bool
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.__softMark === 1`, &soft))
	if !soft {
		t.Fatal("the navigation reloaded the document")
	}
}

func TestEnvelopeFallsBackWithoutNavCore(t *testing.T) {
	t.Parallel()
	srv := nonHTMLServer(t, true)
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.CSS("#screen-home")),
		chromedp.Evaluate[chromedp.Void](`delete window.__gofastr._navCore; window.__preDeploy = 1`),
		chromedp.Click(chromedp.CSS("#goMixed")),
	)
	if err := chromedptest.Poll(ctx, `location.pathname === '/mixed' && !!document.getElementById('screen-mixed') && !window.__preDeploy && !!window.__gofastr?._navCore`, 10*time.Second); err != nil {
		t.Fatalf("pre-deploy kernel navigation did not land cleanly on /mixed with _navCore restored: %v", err)
	}
}

// A 200 answer that is not HTML (2026-10-27 bug bash W4: a docs site's raw-markdown route under its catch-all) is.
func TestNavRefusesNonHTMLAnswer(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []nonHTMLCase{
		{"", "#goRaw", "screen-home", "HOME", "/"},
		{"", "#goRawX", "screen-home", "HOME", "/"},
		{"#goPlain", "#goRawP", "screen-plain", "PLAIN", "/plain"},
	}
	for _, envelope := range []bool{false, true} {
		srv := nonHTMLServer(t, envelope)
		for _, c := range cases {
			t.Run(fmt.Sprintf("envelope=%v/%s%s", envelope, c.via, c.link), func(t *testing.T) { navRefusesNonHTML(t, srv, c) })
		}
	}
}

// nonHTMLCase follows link, after via when set, and wants the keep
// element still showing text at the path at.
type nonHTMLCase struct{ via, link, keep, text, at string }

func navRefusesNonHTML(t *testing.T, srv *httptest.Server, c nonHTMLCase) {
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	acts := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srv.URL + "/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
	}
	if c.via != "" {
		acts = append(acts, chromedp.Click(chromedp.CSS(c.via)), chromedp.WaitVisible(chromedp.ID(`#`+c.keep)))
	}
	var kept, path string
	var soft bool
	acts = append(acts,
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`),
		chromedp.Click(chromedp.CSS(c.link)),
		chromedp.Sleep(1500*time.Millisecond),
		chromedptest.EvalInto(`(document.getElementById('`+c.keep+`') || {}).textContent || ''`, &kept),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	)
	chromedptest.MustDof(t, ctx, "chromedp", acts...)
	if !soft {
		t.Fatal("the navigation reloaded the document")
	}
	if kept != c.text || path != c.at {
		t.Fatalf("after a text/markdown answer: %s %q at %s, want the page kept at %s", c.keep, kept, path, c.at)
	}
}

// TestRegisteredBehaviourRowsAreServable holds the moduleAttrs keys a registered behaviour owns to the contract.
func TestRegisteredBehaviourRowsAreServable(t *testing.T) {
	ui.EnsureRegistered()
	for _, name := range []string{"headless-feedback"} {
		if _, ok := runtime.Module(name); !ok {
			t.Errorf("%s is a moduleAttrs row owned by a registered behaviour, and it is not servable in this binary — the link seam above broke", name)
		}
	}
}

// The anchor store holds 50 pages.
func TestScrollAnchorsEvictOldest(t *testing.T) {
	chromedptest.Parallel(t)
	srv := leaveCaptureServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	seed := `(() => { const o = {'/': {a: null, e: {}}}; for (let i = 0; i < 49; i++) o['/z' + String(i).padStart(2, '0')] = {a: null, e: {}};
		sessionStorage.setItem('gofastr:anchors', JSON.stringify(o)); return true; })()`
	var kept string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`rb`)), chromedp.Evaluate[chromedp.Void](seed), chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`rb`)), chromedp.Click(chromedp.ID(`goA`)), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`history.back()`), chromedp.WaitVisible(chromedp.ID(`rb`)), chromedp.Sleep(200*time.Millisecond), chromedptest.EvalInto(`(() => { const o = JSON.parse(sessionStorage.getItem('gofastr:anchors') || '{}');
			return JSON.stringify({n: Object.keys(o).length, home: '/' in o, a: '/a' in o, z00: '/z00' in o}); })()`, &kept))
	if kept != `{"n":50,"home":true,"a":true,"z00":false}` {
		t.Fatalf("anchors after Back: %s, want / and /a kept and /z00 evicted", kept)
	}
}
