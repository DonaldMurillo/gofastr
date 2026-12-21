# Background compute (Web Workers & WebAssembly)

Keep CPU-heavy browser work off the main thread and out of GoFastr's tiny core runtime by registering classic or ES module Web Workers and optional WebAssembly modules in Go (`core-ui/compute`) and invoking them on demand via the `compute` runtime module.

## API summary

| API | Purpose |
| --- | --- |
| `compute.RegisterWorker(name, js)` | Register a classic, self-contained worker script (30 s default timeout) |
| `compute.RegisterWorkerWithOptions(name, js, opts)` | Register a worker with `WorkerOptions{Module, Timeout}` (use `compute.NoTimeout` to disable the default timer) |
| `compute.RegisterWASM(name, wasm)` | Register WebAssembly bytes |
| `compute.RegisterFS(name, fsys)` | Register a read-only `fs.FS` served under `/__gofastr/compute/<name>/<filepath...>` with ETag/304 caching and worker CSP on `.js`/`.mjs` |
| `window.__gofastr.compute.task(worker, fn, payload, opts)` | Send a request and await its `Promise` result; `opts` accepts `{ timeoutMs, onProgress, transfer, signal }` |
| `window.__gofastr.compute.on(worker, handler)` | Subscribe to worker-scoped `{ event, data }` messages; returns an unsubscribe function |
| `window.__gofastr.compute.workerURL(name)` | Get the content-addressed `/__gofastr/compute/<name>.js?v=<sha256>` URL |
| `window.__gofastr.compute.wasmURL(name)` | Get the content-addressed `/__gofastr/compute/<name>.wasm?v=<sha256>` URL |
| `window.__gofastr.compute.assetBase(name)` | Get the `/__gofastr/compute/<name>/` base URL for a filesystem registered with `RegisterFS` |
| `window.__gofastr.compute.dispose(worker)` | Terminate a cached worker and reject pending tasks |
| `data-cui-compute` | Trigger demand-loading of the `compute` client module |

## Registering embedded assets

Register workers and Wasm bytes before `uihost` serves its first page (`uihost.New` mounts `/__gofastr/compute/<name>.{js,wasm}?v=<sha256>` automatically with immutable caching):

```go
//go:embed web/sum-worker.js
var sumWorker []byte

//go:embed web/sum.wasm
var sumWASM []byte

func init() {
	compute.RegisterWorker("sum-worker", sumWorker)
	compute.RegisterWASM("sum", sumWASM)
}
```

For ES module workers (for example workers that `import` same-origin modules such as Transformers.js) or long-running tasks that exceed the 30-second default timeout, use `RegisterWorkerWithOptions`. For multi-file runtimes, WASM sidecars, or ML model directories (`embed.FS` or `os.DirFS`), register a read-only filesystem with `RegisterFS`:

```go
compute.RegisterWorkerWithOptions("ml-worker", mlWorkerJS, compute.WorkerOptions{
	Module:  true,
	Timeout: compute.NoTimeout, // or a positive time.Duration such as 5 * time.Minute
})
compute.RegisterFS("ml-models", os.DirFS("./models"))
```

Filesystem trees registered with `RegisterFS` are served through `core/static`: `os.DirFS` and `fs.Sub(os.DirFS(...), ...)` trees are kernel-confined via `os.Root` so symlinks cannot escape the directory, dotfiles and non-regular files are refused, `.js`/`.mjs` files carry the strict worker CSP header, and responses default to `Cache-Control: no-cache` with ETag revalidation (promoting to `immutable` only when `?v=` matches the response `ETag`).

Add the `data-cui-compute` marker on the screen (or register a behaviour with `registry.Requires("compute")`):

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core-ui/html"
-->
```go
html.Div(html.DivConfig{
	ExtraAttrs: html.Attrs{"data-cui-compute": ""},
},
	html.Button(html.ButtonConfig{ID: "run-sum", Label: "Add 19 + 23"}),
	html.Span(html.TextConfig{ID: "sum-result"}),
)
```

Invoke from an external classic script (`uihost.WithExtraScripts("/compute-client.js")` — wrap `await` inside an `async` handler since classic scripts do not allow top-level `await`):

```js
document.getElementById('run-sum')?.addEventListener('click', async () => {
  await window.__gofastr.loadModule('compute');
  const result = await window.__gofastr.compute.task('sum-worker', 'sum', {
    wasmURL: window.__gofastr.compute.wasmURL('sum'),
    a: 19,
    b: 23,
  });
  document.getElementById('sum-result').textContent = String(result);
});
```

## Task options: timeouts, progress, events, and transferables

`compute.task(worker, fn, payload, opts)` accepts an optional fourth argument:

- **`timeoutMs`** (`number`): overrides the worker's default timeout for this call. Pass `0` to disable the timeout for long-running tasks such as first-time model loading. Negative or non-finite values reject immediately.
- **`onProgress`** (`(data) => void`): invoked whenever the worker posts `{ id, progress }` for that task. Progress frames do not settle the task's promise.
- **`transfer`** (`Transferable[]`): passed as the transfer list to `worker.postMessage` for zero-copy transfer of large buffers such as audio `Float32Array.buffer`.
- **`signal`** (`AbortSignal`): cancels only this pending task when aborted — clearing its timeout and removing its pending entry without terminating the shared worker or failing other in-flight tasks.

To receive out-of-band worker events (`{ event, data }`) not tied to a single task ID, call `const unsubscribe = window.__gofastr.compute.on(worker, (eventName, data) => { ... })`. Listeners persist across worker restarts until unsubscribed.

```js
const samples = new Float32Array(16000);
const unsubscribe = window.__gofastr.compute.on('ml-worker', (eventName, data) => {
  console.log(eventName, data);
});
const out = await window.__gofastr.compute.task('ml-worker', 'run', { buf: samples.buffer }, {
  timeoutMs: 0,
  transfer: [samples.buffer],
  onProgress: (p) => console.log('progress', p),
});
unsubscribe();
```

## Worker message protocol

Every worker implements a tiny request/response contract (no generated shim):

- **Incoming:** `{ id, fn, payload }`
- **Progress (optional, repeatable):** `{ id, progress }`
- **Worker event (optional, out-of-band):** `{ event, data }`
- **Terminal reply:** `{ id, ok: true, result }` or `{ id, ok: false, error: "message" }`

```js
// web/sum-worker.js
self.onmessage = ({ data: { id, fn, payload } }) => {
  if (fn === 'sum') self.postMessage({ id, ok: true, result: payload.a + payload.b });
  else self.postMessage({ id, ok: false, error: 'unknown fn: ' + fn });
};
```

Workers reuse one instance per name across SPA navigations, time out silent tasks after their configured timeout (30 seconds by default, terminating the hung worker), and reject pending tasks on uncaught errors.

## Compiling Go or TinyGo to Wasm

- **Standard Go (`GOOS=js GOARCH=wasm`):** pair with the matching `wasm_exec.js` from `$(go env GOROOT)/lib/wasm/wasm_exec.js` loaded via same-origin `importScripts`.
- **Go 1.24+ WASI reactor (`//go:wasmexport`, `GOOS=wasip1 GOARCH=wasm -buildmode=c-shared`):** supply a WASI import object in the worker (browsers do not provide WASI imports natively).
- **TinyGo (`tinygo build -target wasm`):** pair with TinyGo's matching `wasm_exec.js`.

## CSP and threading limits

- Workers load from same-origin URLs (no `blob:`/`data:` workers), preserving `default-src 'self'`. The worker script route sets `script-src 'self' 'wasm-unsafe-eval'` to allow Wasm compilation without enabling JS `eval`.
- GoFastr does **not** enable COEP, so `SharedArrayBuffer` and Wasm threads are not available here. Single-threaded WASM works everywhere.

## Command palette assistant

`ui.CommandPalette` can route plain words through a tool-calling model that runs in a compute worker, such as Cactus Needle 3 in the `gofastr-plugins` local AI example. Give the palette an `Assistant` naming the worker:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework/ui"
-->
```go
_, palette := ui.CommandPalette(ui.CommandPaletteConfig{
	Commands: []ui.PaletteCommand{
		{Label: "Theming", Href: "/docs/theming", Meta: "Colours, fonts and tokens"},
		{Label: "Deploy", Href: "/docs/deploy", Meta: "Ship one binary"},
	},
	FallbackHref: "/search",
	Assistant: &ui.PaletteAssistant{
		Worker: "vision-cactus",
		Payload: map[string]any{
			"modelFile": "needle3.cact",
			"config": map[string]string{
				"runtimeBase": "/__gofastr/compute/cactus-runtime/",
				"modelsBase":  "/__gofastr/compute/cactus-models/",
			},
		},
	},
})
_ = palette
```

The palette shows a line saying the reader can describe the page they want in plain words, with an Ask button. Ask, Cmd/Ctrl+Enter, or Enter while the list shows no row calls `compute.task(Worker, Fn, payload)` with the reader's words as `prompt`, a fixed `systemPrompt`, and one tool, `open_page`, whose `page` argument is an enum of the commands' labels (each command's `Meta` describes it). When the result's `function_calls` (or `parsed.function_calls`) holds an `open_page` call naming a command's label (the exact label first, then in any case when only one label fits; a `page` that is not a string names none), the palette closes and opens that command's link through the client router, after asking a dirty `data-hui-leave-guard` form first, as a link click does. The bar renders each route as a hidden link, so a locale prefix or a static export's base path applies to the page the assistant opens as it does to the palette's rows. Any other answer opens nothing and says no page matches. The model's text never becomes a URL. Progress frames with a numeric `progress` show as a loading percentage while the model downloads. Typing again or closing the palette aborts the call. The `palette-assistant` module loads when the palette first opens; an Ask made before it and `compute` arrive does nothing, so on a slow first open the reader asks again.

| `PaletteAssistant` field | Contract |
| --- | --- |
| `Worker` | Required. A compute worker name (1-64 lowercase letters, digits, `-` or `_`); the palette panics at config time on a bad name and at render when no worker is registered under it. |
| `Fn` | The worker function. Default `complete`, the Cactus worker's tool-calling entry. |
| `Payload` | Extra JSON fields on every call, such as the model file and asset bases. It cannot set `prompt`, `systemPrompt` or `tools`, and must encode as JSON. |
| `Hint` | Replaces the localized hint line. |

Only commands whose `Href` is a same-origin path become routes, once per label (the first command wins a repeated label). The palette panics when the assistant has no such command or more than 64: every label rides each call, and a small model has little room. The hint, the Ask button and the progress and answer words are `ui.commandPalette.*` phrases resolved per request.

## Common mistakes

- **Omitting `data-cui-compute` and skipping `loadModule("compute")`:** `window.__gofastr.compute` will be undefined.
- **Dropping a reply in the worker:** every incoming message must reply with its `id` (with `ok`) or it times out and kills the worker.
- **Hardcoding `/__gofastr/compute/sum.wasm`:** always call `compute.wasmURL("sum")` so cache-busting hashes update on rebuild.
- **Using ES module `import` in a classic worker:** register with `compute.RegisterWorkerWithOptions(name, js, compute.WorkerOptions{Module: true})`.
- **Expecting `SharedArrayBuffer` / Wasm threads:** COEP is intentionally off.
- **A palette assistant worker that answers in prose:** the palette reads only `function_calls`; a worker that returns text, or a call naming a page that is not one of the commands, opens nothing.
- **A long palette list for the assistant:** route to the pages people ask for most; past 64 commands the palette panics, and long enums make small models guess worse.
