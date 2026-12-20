# On-device speech-to-text dictation

GoFastr ships the client behaviour, UI controls, and compute-worker primitives needed for on-device speech-to-text dictation while keeping heavy ML runtimes and model weights out of the core framework (for example in a dedicated plugin in `gofastr-plugins`). Audio stays on the user's device, and every script, WebAssembly binary, and model file is served from the app's own origin under strict CSP.

## What the framework provides

- **`core-ui/compute`:** ES module workers (`compute.RegisterWorkerWithOptions`), long-running tasks (`compute.NoTimeout` or per-task `timeoutMs`), progress frames (`onProgress`), worker events (`compute.on`), zero-copy `Transferable` payloads (`opts.transfer`), and read-only `fs.FS` asset serving (`compute.RegisterFS`) under `/__gofastr/compute/<name>/<filepath...>` with ETag/304 caching and `computeWorkerCSP`.
- **`framework/ui` `dictate` behaviour:** demand-loaded when `[data-cui-dictate]` appears (requiring `compute`), captures microphone audio via `getUserMedia` + `MediaRecorder`, decodes and resamples to 16 kHz mono `Float32Array`, transfers the buffer to the configured worker, inserts text at the cursor, fires `input`, tracks `data-state` / `aria-busy` / `aria-pressed`, and announces results and errors in `#cui-dictate-status` (`role="status"`, `aria-live="polite"`).
- **Kit mic button and status pill (zero bespoke CSS):** `framework/ui` registers `<template data-cui-dictate-button>` (a `ui.Button` with `icons.Mic`, `IconOnly: true`, `Variant: ui.ButtonGhost`), which `uihost` emits on full documents, client-navigation partials, deferred parts, embeds, and static exports carrying `data-cui-dictate`. `ui.TextFieldConfig` and `ui.TextAreaConfig` expose `Dictate`, `DictateModel`, `DictateWorker`, `DictateLang`, and `DictateStatus`, and `data-cui-dictate-trigger="<field-id>"` binds an explicit `ui.Button`. By default a live `.fui-dictate-status` pill renders next to the trigger showing audio-level bars, elapsed timer, download progress, and errors.
- **Plugin data-block seam (`#gofastr-dictate`):** a speech plugin publishes its default `{ worker, model, config }` JSON via `registry.RegisterDataBlock("gofastr-dictate", ...)` so fields only need `Dictate: true` (`data-cui-dictate`) without repeating worker names or asset URLs.

## Opening the microphone in `Permissions-Policy`

GoFastr's default `SecurityHeaders` middleware closes the microphone (`geolocation=(), microphone=(), camera=()`). On a `framework.NewApp`, open `microphone=(self)` via `framework.WithSecurityHeaders` so the app's built-in security middleware does not overwrite it:

```go
app := framework.NewApp(
	framework.WithSecurityHeaders(middleware.SecurityHeadersConfig{
		PermissionsPolicy: "geolocation=(), microphone=(self), camera=()",
	}),
)
```

For standalone `uihost` setups mounted on a bare `router.New()`, wrap the router with `middleware.SecurityHeaders(middleware.SecurityHeadersConfig{PermissionsPolicy: "geolocation=(), microphone=(self), camera=()"})(r)`.

Plugins using `framework/pluginhost` can declare `"permissions-policy:microphone"` in `Manifest.HostRequirements` and call `pluginhost.CheckHostRequirements` at boot so a closed policy logs a startup warning.

## Wiring fields and mic buttons

Enable dictation on a `framework/ui` text control with `Dictate: true`:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/framework/ui"
-->
```go
ui.TextArea(ui.TextAreaConfig{
	Name:    "notes",
	Label:   "Notes",
	Dictate: true,
})
```

`ui.TextField` also supports `Dictate: true`. When no explicit trigger button is present in the page, `uihost` emits `<template data-cui-dictate-button>` and the `dictate` behaviour clones and inserts it after the field.

To place the mic button yourself anywhere in your layout, give a `ui.Button` `data-cui-dictate-trigger="<field-id>"`:

<!-- gofastr:compile
import (
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
)
-->
```go
ui.Cluster(ui.ClusterConfig{},
	ui.TextField(ui.TextFieldConfig{ID: "note", Name: "note", Label: "Note", Dictate: true}),
	ui.Button(ui.ButtonConfig{
		Label:      "Dictate",
		Icon:       icons.Mic,
		IconOnly:   true,
		Variant:    ui.ButtonGhost,
		ExtraAttrs: html.Attrs{"data-cui-dictate-trigger": "note"},
	}),
)
```

### Attributes and accessibility contract

| Attribute | Target | Purpose |
| --- | --- | --- |
| `data-cui-dictate` | `<input>`, `<textarea>` | Enables dictation; optional value overrides `model` from `#gofastr-dictate` (`Dictate` / `DictateModel`) |
| `data-cui-dictate-worker` | `<input>`, `<textarea>` | Overrides the compute worker name from `#gofastr-dictate` (`DictateWorker`) |
| `data-cui-dictate-lang` | `<input>`, `<textarea>` | Optional language code for multilingual speech models (`DictateLang`, e.g. `en`, `es`) |
| `data-cui-dictate-status` | `<input>`, `<textarea>` | Controls the built-in `.fui-dictate-status` pill (`DictateStatus`): `"none"` suppresses it for custom HUDs; an element `id` mounts it inside that container (one active pill per shared slot; omitted if target is absent) |
| `data-cui-dictate-trigger` | `<button>` | Binds an existing button to the dictated field with the matching `id` |

While active, both the field and trigger track:

- `data-state`: `idle`, `recording`, `loading` (first-time model download/init), `transcribing`, or `error`
- `aria-busy`: `"true"` during `loading` and `transcribing`, `"false"` otherwise
- `aria-pressed`: `"true"` on the trigger while recording
- CSS custom properties: `--fui-dictate-level` (`0.000`–`1.000` live RMS mic volume while recording) and `--fui-dictate-progress` (`0%`–`100%` while loading model weights)
- Bubbling `gofastr:dictate` `CustomEvent` on the field (`detail: { state, trigger, level, progress, file, text, error }`). Calling `event.preventDefault()` when `detail.text` is present suppresses both default cursor insertion and the default `#cui-dictate-status` announcement so custom listeners own text handling and accessibility feedback.
- Polite live region `#cui-dictate-status` (`role="status"`, `aria-live="polite"`, `aria-atomic="true"`, `.cui-visually-hidden`): announces recording start, transcription progress, dictated text, and errors (denied permission, missing microphone, or model/worker load failure).

## Building a Whisper plugin (e.g. in `gofastr-plugins`)

A speech plugin (Whisper via Transformers.js + ONNX Runtime Web, or any other on-device ASR engine) plugs into these primitives with zero custom HTTP handlers:

1. **Register the worker and filesystems** in the plugin's `Init`:
   - `compute.RegisterWorkerWithOptions("whisper", whisperWorkerJS, compute.WorkerOptions{Module: true, Timeout: compute.NoTimeout})`
   - `compute.RegisterFS("whisper-runtime", runtimeFS)` for the vendored JS runtime and ONNX Runtime WASM binary (served at `/__gofastr/compute/whisper-runtime/...` with worker CSP and ETag/304 caching)
   - `compute.RegisterFS("whisper-models", cfg.Models)` for the app-supplied `fs.FS` containing Whisper ONNX weights (such as `embed.FS` or `os.DirFS`)
2. **Publish `#gofastr-dictate`** with `registry.RegisterDataBlock("gofastr-dictate", fn)` returning JSON:
   ```json
   {
     "worker": "whisper",
     "model": "whisper-tiny.en",
     "config": {
       "runtimeBase": "/__gofastr/compute/whisper-runtime/",
       "modelsBase": "/__gofastr/compute/whisper-models/"
     }
   }
   ```
3. **Handle `{ id, fn: "transcribe", payload }` in the worker:**
   - `payload` carries `{ audio: ArrayBuffer, model, language, config }` where `audio` is a transferred 16 kHz mono `Float32Array` buffer.
   - Configure the ML runtime to stay strictly same-origin (`env.allowRemoteModels = false`, `env.allowLocalModels = true`, `env.localModelPath = config.modelsBase`, `env.useWasmCache = false`, `env.backends.onnx.wasm.numThreads = 1`, `device: "wasm"`).
   - Emit optional `{ id, progress: { status: "download" | "progress" | "transcribing", file, progress } }` messages while loading, then reply `{ id, ok: true, result: { text } }` or `{ id, ok: false, error }`.

## Desktop webviews (`battery/desktop`)

Because dictation targets single-threaded WASM (COEP is off and WebGPU is not required), the same browser code runs in desktop webviews. OS-level microphone permissions vary by platform:

- **Windows (WebView2):** inherits Chromium's media permission prompt; ensure microphone privacy access is allowed for desktop apps in Windows Settings.
- **macOS (WKWebView):** requires `NSMicrophoneUsageDescription` in the app bundle's `Info.plist` and a `WKUIDelegate` media-capture permission handler (`webView:requestMediaCapturePermissionForOrigin:...`).
- **Linux (WebKitGTK):** requires connecting the `permission-request` signal on `WebKitWebView` to allow `WebKitUserMediaPermissionRequest` for microphone capture. WebKitGTK often lacks WebGPU, so the WASM backend is the baseline.

## Common mistakes

- **Leaving the default `Permissions-Policy` unchanged:** GoFastr closes `microphone=()` by default; `getUserMedia` rejects with `NotAllowedError` until `microphone=(self)` is opened in `middleware.SecurityHeadersConfig.PermissionsPolicy`.
- **Registering no speech worker or `#gofastr-dictate` block:** `data-cui-dictate` needs either a plugin publishing `#gofastr-dictate` or an explicit `data-cui-dictate-worker="<name>"` naming a registered `core-ui/compute` worker.
- **Enabling blob-cached WASM factories under strict CSP:** keep `env.useWasmCache = false` (or equivalent) so the worker imports its `.mjs` factory directly from `/__gofastr/compute/<name>/` under `script-src 'self' 'wasm-unsafe-eval'`.
- **Expecting WebGPU or WASM threads:** GoFastr does not enable COEP (`SharedArrayBuffer` is unavailable) and WebKitGTK often lacks WebGPU, so single-threaded WASM is the baseline.
