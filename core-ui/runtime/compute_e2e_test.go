package runtime_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	gofastrruntime "github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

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
	got := gofastrruntime.NeededModules(`<div data-cui-compute></div>`)
	if want := []string{"compute"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("NeededModules=%v want %v", got, want)
	}
}

func TestComputeTaskRoundTrip(t *testing.T) {
	chromedptest.Parallel(t)
	base := startComputeServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var raw string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.compute`),
		chromedp.Evaluate[chromedp.Void](`window.__computeRoundTrip = 'pending'; (async function () {
  var c = window.__gofastr.compute;
  var first = await c.task('e2e-worker', 'count', null);
  var second = await c.task('e2e-worker', 'count', null);
  var wasmURL = c.wasmURL('e2e-wasm');
  var sum = await c.task('e2e-worker', 'sum', { wasmURL: wasmURL, a: 19, b: 23 });
  c.dispose('e2e-worker');
  var afterDispose = await c.task('e2e-worker', 'count', null);
  return JSON.stringify({ first: first, second: second, afterDispose: afterDispose, wasmURL: wasmURL, sum: sum });
})().then(function (result) { window.__computeRoundTrip = result; },
          function (error) { window.__computeRoundTrip = 'ERROR:' + error.message; });`),
		chromedp.Poll[chromedp.Void](`window.__computeRoundTrip !== 'pending'`),
		chromedptest.EvalInto(`window.__computeRoundTrip`, &raw),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.compute`),
		chromedp.Evaluate[chromedp.Void](`window.__computeRejects = 'pending'; (async function () {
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
          function (error) { window.__computeRejects = 'ERROR:' + error.message; });`),
		chromedp.Poll[chromedp.Void](`window.__computeRejects !== 'pending'`),
		chromedptest.EvalInto(`window.__computeRejects`, &raw),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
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
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.compute`),
		chromedp.Evaluate[chromedp.Void](`window.__computeExt = 'pending'; (async function () {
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
          function (error) { window.__computeExt = 'ERROR:' + error.message; });`),
		chromedp.Poll[chromedp.Void](`window.__computeExt !== 'pending'`),
		chromedptest.EvalInto(`window.__computeExt`, &raw),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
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

	core, err := gofastrruntime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	module, ok := gofastrruntime.Module("compute")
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
