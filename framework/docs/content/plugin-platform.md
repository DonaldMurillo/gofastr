# Plugin platform (sandboxed UI plugins)

GoFastr keeps its core browser runtime tiny (~20 KB gzip). Heavy client-side features — rich text editors, diagram canvases, code editors, or third-party UI extensions — live outside the core as UI plugins. Most run inside opaque-origin sandboxed `<iframe>` containers over a versioned `postMessage` bridge (while a few plugins that require direct host-page capabilities, such as WebGL maps, opt into trusted host-page mounting).

## Why sandboxed iframes

- **Zero runtime bloat:** core pages never pay for megabytes of JS used on one screen.
- **Hard security boundary:** an opaque-origin sandboxed iframe (`sandbox="allow-scripts"`) has no access to your app's cookies, `localStorage`, DOM, or CSRF tokens, and your main app's strict `default-src 'self'` CSP stays intact.
- **Typed host bridge:** the plugin talks to your GoFastr host only through explicitly declared capabilities and actions over `postMessage`, validated on both sides.

## Mounting a plugin

Official plugins live in the sibling `gofastr-plugins` repository as ordinary Go modules (`go get` + `app.RegisterPlugin(...)` — no runtime plugin marketplace downloads). Register the plugin on your `framework.App` and render its sandboxed frame marker in a screen using `framework/pluginhost`:

```go
// Register the plugin at startup:
app.RegisterPlugin(myplugin.New(myplugin.Config{}))

// Render the sandboxed plugin mount inside a screen:
pluginhost.MountMarker(pluginhost.MountConfig{
	Plugin:    "myplugin",
	DocID:     "doc-42",
	MinHeight: "420px",
})
```

Every plugin mounted through `framework/pluginhost` runs inside an opaque-origin sandboxed iframe (`sandbox="allow-scripts"`). `pluginhost` **rejects `allow-same-origin` in manifests** — it is not a manifest opt-out from opaque isolation.

## Building a custom UI plugin

1. **Bundle static assets** into your Go package with `//go:embed` and serve them under a dedicated plugin prefix with a plugin-scoped CSP.
2. **Mount the iframe** through the framework's plugin container component, passing only initial props and allowed action names.
3. **Handle host actions in Go:** when the iframe posts an action message, the host runtime routes it through an authenticated GoFastr endpoint or island RPC so auth, owner scoping, and validation run on the server.
4. **Keep state durable:** persist edits on the server (or `localdb`), never solely inside transient iframe memory.

Describe the client half with `pluginhost.NewClientModule(name, manifest, assets)`. It validates the `pluginhost.Manifest` and returns a `pluginhost.ClientModule`.

### Serving assets with the manifest's CSP

Build the asset server from the module with `ClientModule.AssetServer(prefix, specs)`. It is `pluginhost.NewAssetServer(module.Assets, prefix, specs).WithCSP(manifest.CSP)`, so the framed script-src keywords in `Manifest.CSP` reach the frame. `Manifest.CSP` accepts only `'wasm-unsafe-eval'`. Use `NewAssetServer` directly only for assets that belong to no module.

A framed document has `connect-src 'none'`, so it cannot fetch anything, a `.wasm` file included. Serve the file unframed and compile it in a worker that the host page starts:

```go
mod, err := pluginhost.NewClientModule("diagram", pluginhost.Manifest{
	Entry: "/plugins/diagram/frame.html",
}, assetsFS)
if err != nil {
	return err
}
assets := mod.AssetServer("/plugins/diagram", []pluginhost.AssetSpec{
	{Name: "frame.html", Framed: true},
	{Name: "diagram.wasm", Framed: false},
})
assets.AddBytes("/plugins/diagram/worker.js", "text/javascript", false, workerJS,
	pluginhost.WithWorkerCSP(pluginhost.WorkerCSP{
		WASM:           true,
		ConnectSources: []string{"'self'"}, // to fetch diagram.wasm
	}))
assets.Register(app.Router())
```

The adapter script starts the worker and passes messages between it and the frame. A frame that has to run WebAssembly itself needs `CSP: []string{"'wasm-unsafe-eval'"}` in its manifest, and gets the bytes in a message from the adapter.

Bytes built at startup go in with `AssetServer.AddBytes(route, contentType, framed, b, opts...)`. Three options apply per asset:

- `pluginhost.WithWorkerCSP(pluginhost.WorkerCSP{WASM: true})` marks a trusted worker script (OpenCV, ONNX) and gives its own response a narrow CSP that allows `'wasm-unsafe-eval'` (or `'unsafe-eval'` in `ScriptKeywords`) and `connect-src 'self'` at most. The host page's CSP stays as it is. It panics on a framed asset or a keyword outside that list.
- `pluginhost.WithCache(profile)` sets `Cache-Control`: `CacheDefault` (`no-store`), `CachePublicImmutable` (a year, immutable; only for content-hashed URLs with no secrets in them), `CachePrivateRevalidate`, or `CachePrivateNoStore`.

```go
assets.AddBytes("/plugins/vision/worker.js", "text/javascript", false, workerJS,
	pluginhost.WithWorkerCSP(pluginhost.WorkerCSP{WASM: true}),
	pluginhost.WithCache(pluginhost.CachePublicImmutable))
```

- `pluginhost.WithInlineScript(js)` lets a framed document run `js`, the exact text
  of a `<script>` in it. Its hash goes in that one response's policy.

### Let the browser keep the frame

A browser gives every sandboxed frame an empty cache, so a script file the frame
loads is downloaded again on each page view. It does keep the frame document. Put
the script inside the document, serve that under a name with a hash of its bytes,
and register it as `cached`:

```go
page := bytes.Replace(frameHTML, []byte("%SCRIPT%"), script, 1)
sum := sha256.Sum256(page)
entry := fmt.Sprintf("/plugins/diagram/frame.%x.html", sum[:8])
assets.AddBytes(entry, "text/html; charset=utf-8", true, page,
	pluginhost.WithInlineScript(script),
	pluginhost.WithCache(pluginhost.CachePublicImmutable))
```

The adapter script then registers `manifest: {entry: "/plugins/diagram/frame.….html",
cached: true}`. Without `cached` the broker adds a query that differs every time, so
an entry with a fixed name is always read fresh.

**Do not use `CachePublicImmutable` on a framed asset when one CDN serves several host
names from the same cache entry.** The frame's policy names the origin that asked for
it, so the copy made for one host is blocked on the others. The response says
`Vary: Host, X-Forwarded-Proto`, but many CDNs ignore `Vary`. Use
`CachePrivateRevalidate` there, which keeps the frame out of the CDN, or make the host
name part of the CDN's cache key. Assets that are not framed carry no origin and can
stay public.

### Host-page permissions

A plugin that calls `getUserMedia` or the geolocation API on the host page fails when the page's `Permissions-Policy` denies the feature, and the only sign is a browser console error. Declare what the module needs in `Manifest.HostRequirements` as `permissions-policy:<feature>` tokens (`permissions-policy:camera`, `permissions-policy:microphone`). `Validate` refuses an unknown feature. Call `pluginhost.CheckHostRequirements(logger, policy, modules...)` at boot with the page's policy string: it logs a warning for each requirement the policy denies. An empty policy is checked as the default `geolocation=(), microphone=(), camera=()`.

This is also the sanctioned boundary for runtime generative UI plugins (see [Generative UI](generative-ui.md)).

## Common mistakes

- **Adding `allow-same-origin` alongside `allow-scripts` on an untrusted plugin iframe:** lets the iframe escape its own sandbox by removing the `sandbox` attribute and reading your app's cookies/DOM.
- **Trusting `postMessage` payloads without checking `event.source`, `event.origin`, and schema:** always validate message source and structure before acting on host commands.
- **Pulling heavy npm bundles directly into the core `uihost` page:** defeats the runtime size budget and CSP. Isolate heavy JS widgets inside a plugin iframe.
- **Letting a plugin call arbitrary backend endpoints:** expose only the explicit actions the plugin needs.
