# Runtime contract: SSR, hydration, islands, and the `data-cui-*` reference

This page is the authoritative runtime contract for both contributors and
readers of the embedded docs (`gofastr docs`, the `framework_docs_*` MCP
tools from `framework/docs/mcptools`): the SSR/hydration/island/SSE model,
the full `data-cui-*` / `data-hui-*` / `data-fui-*` attribute reference, and
the `DOC_MANIFEST` global document state table. Architectural invariants and
design decisions live in `primitives/` (`go run ./cmd/primitives for <path>`).

## The model in one paragraph

Every page is **server-rendered (SSR)** on first request: full HTML, full
data, no skeleton, no client-side data fetch on initial load. The browser
receives the rendered page and `runtime.js` **hydrates** the existing DOM:
attaches event listeners, signal bindings, SSE streams. After hydration,
**page-to-page navigation is client-side** (Angular-router style: pushState,
partial fetch, swap content, with cache so back is instant, no hard
refreshes). **Interactions that change state inside the current page are
handled by islands**: a click triggers an RPC to the server-side island
handler, which returns the updated island HTML; the runtime swaps just
that island's content. The rest of the page stays put. **Passive freshness
is polled**: a region with `data-cui-poll` (or a widget with
`Builder.Poll`) re-fetches server-rendered HTML on an interval, no held
connection, no cross-replica infrastructure. **Server-pushed updates**
(e.g. another user changed something) flow through signals + SSE to update
bound DOM nodes without any client action, reserved for semantics that
need the connection itself (presence, collaboration, sub-second updates).
The full escalation ladder, client signals → RPC → poll → SSE push, is
[reactivity](reactivity.md); the interactive layer is stateless (sessions
are signed tokens, state lives in the DB or the client signal store), so
any replica serves any request.

An existing HTTP server can [hydrate headless controls](browser-runtime.md#hydrate-a-control-in-an-existing-go-page) with `widget.HydrationHandler()` and one `widget.HydrationTag()` per document. The handler serves `/__gofastr/hydration.js` and `/__gofastr/runtime/{name}`. This composition omits navigation, widget discovery and the eager widget click handlers. The host owns page transitions, form routes and CSS. The shared boot code still handles GoFastr actions, signals, toast buttons, RPC forms and module markers. An explicit GET on a `data-cui-spa` form uses native browser submission, including a submit button's `formmethod="get"` override. No router listener is required. An explicit `data-cui-rpc-navigate` destination goes to the host router. Listen on `window` for the cancelable `gofastr:requestnavigate` event. Call `event.preventDefault()` to acknowledge the request and pass `event.detail.href` to your router. The absolute HTTP(S) URL must be same-origin. The detail also carries `replace` and `force`. An unhandled request leaves the page in place and logs a warning. This also applies when the control carries `data-cui-rpc-open`. Opening a registered widget needs the full runtime and its catalog.

For [one stable container](browser-runtime.md#keep-hydration-inside-one-container), use the same handler with `widget.HydrationTagFor(id)` after the container. Its `/__gofastr/hydration-root.js` entry point observes that subtree and delegates signal clicks there. It skips the document action and RPC handlers. A [host RPC can update an HTML signal](browser-runtime.md#refresh-an-island-from-a-host-endpoint) with trusted markup. The scoped runtime hydrates inserted controls without loading stylesheets from the document widget catalog. The tag embeds `runtime.RootManifests()` as inert JSON with the IDs `gofastr-root-runtime-modules` and `gofastr-root-behaviors`. Only registered behaviors that opt in with `registry.RootScoped()` participate. The built-in scoped behaviors are `headless-tabs`, `headless-numbers`, `headless-when`, `headless-controls`, `headless-copy` and `headless-validity`.

A scoped behavior must use `window.__gofastr.root || document` for initial scans and listeners, check containment after ancestor lookups and respect the subtree passed to its scanner. This is a contract for trusted code. The runtime shares the page's JavaScript environment. Registration rejects combinations with `OnRequest`, dependencies or interaction replay.

For navigation and widget discovery, use `widget.RuntimeHandler()` with `widget.RuntimeTag()`. This pair serves `/__gofastr/runtime.js`, the same module paths and the process-wide `/__gofastr/widgets` catalog. Both tags include the module and behavior manifests. Both runtimes scan the whole document and observe inserted HTML.

All five compositions (`runtime.js`, static `runtime.js`, `embed-runtime.js`, `hydration.js` and `hydration-root.js`) share one internal progressive hydration engine (`frag/hydrate.js`) placed directly before `boot.js` or `boot-root.js`:

- **DOM scope & manifests** (`frag/document.js` or `frag/root.js`): selects `document` or one `#<id>` container (`window.__gofastr.root` in scoped mode) and supplies the module and behavior manifests. Missing or duplicate root IDs return before the kernel starts.
- **Module cache & allowlist** (`frag/loader.js`): holds `_modulePromises`, `window.__gofastr.loadedModules`, and the registered behavior list `_registered`. `loadModule(name)` enforces scoped manifest membership before checking the cache so discovery, explicit calls, and internal runtime callers share one gate.
- **Signal store & click delegation** (`frag/signals.js`): owns `window.__gofastr._signals` and delegates `[data-cui-signal-*]` clicks inside the active scope.
- **Discovery, activation & `MutationObserver`** (`frag/hydrate.js`): owns the single `MutationObserver` (attached to `document.body` or the scoped container), `_detach` callbacks, marker discovery, and scanner activation for inserted subtrees and emptied signal nodes.
- **Host capabilities** (`frag/nav.js`, `frag/toast.js`, `frag/widgets-*.js`, `frag/boot.js`, `frag/boot-hydration.js`, `frag/boot-root.js`): navigation, widget discovery, document actions, RPC forms, prefetch and component CSS are chosen by composition. One runtime and one hydration scope per document remains the contract.

Screens and standalone hydration tags can opt into **lazy JS loading** on cold full-document loads (`app.LazyJS(mode)`, `widget.HydrationTagLazy(mode)`, and `widget.HydrationTagForLazy(rootID, mode)`):

- **Trigger modes**: `interaction` (load only on interaction with a GoFastr control), `hover` (warm on `pointerover`/`focusin` of a GoFastr control), `visible` (`IntersectionObserver` with `200px` rootMargin on the scoped root or interactive controls), `idle` (`requestIdleCallback` with a 2 s timeout fallback), and `never` (screen option only: GoFastr's runtime, manifest, action scripts and module preloads are left out). `never` has three exceptions: a shared page with a native POST form keeps a small `visitor.js` so its CSRF token works, a screen with `data-cui-spa`, `data-cui-confirm` or `data-hui-leave-guard` loads at `idle`, and a screen with a script from `RegisterExternalScript`, `RegisterDocumentScript` or `WithExtraScripts` loads the eager `runtime.js` before it.
- **Standalone CSP-safe loader (`/__gofastr/lazy.js`)**: served externally with `defer` (never inline) and enforces a fail-closed same-origin `/__gofastr/*.js` script allowlist. Both `lazy.js` and `frag/kernel.js` share the single `gofastr` Trusted Types policy via `window.__gofastr_tp`.
- **`jsaction`-inspired event capture and replay**: decides synchronously during capture whether to `preventDefault()` (GoFastr clicks, the keys a control's own module acts on, and GoFastr form submits) while leaving plain `<a href>` navigation, native text selection, and native `<input>` typing unblocked. It cancels a key or click only when the live control would act on it: Alt+Left still goes back from a tab or a calendar day, and a Ctrl, Cmd, Shift or Alt click on a link still does what the browser does, such as opening a new tab. Keys a live control takes with a modifier, such as Ctrl+Enter in a tag input, are still captured. Once deferred scripts and matching demand modules finish loading, `lazy.js` replays queued connected targets in FIFO order. It keeps capturing while it replays, so a click made during a wait joins the end of the queue, and it removes its listeners when the queue is empty, also when a module failed to load. The answer to an open question goes straight to its dialog, by mouse or keyboard. Replay repeats what the user did, in the user's order: each queued edit and Save runs with the fields holding what the user had entered by then, and what an earlier replayed item filled in stays. When the queue is empty, the fields show the user's latest values again. An item that opens a `data-cui-confirm` or leave-guard question (a press, Enter or a shortcut) holds the items after it until the question is answered. Typing in an input-triggered form does not, because that request goes out only after a pause. An RPC or kiln button, checkbox or form sends its fields as they were at the press or submit, also when a shortcut reached it: the items after it wait until the `rpc` module has loaded and read the form, but not for the server's answer, and they still run if the module fails to load. A field edited during a wait keeps that edit, and a Save queued before the edit is still sent without it. A script cannot put an old file back into a file input, so a queued Save whose chosen file has changed since is not sent; the user presses Save again.
- **Controls that cannot wait load at `idle`**: a screen loads at `idle` instead of `interaction`, `hover` or `visible` when it holds a control that must work without, or before, an action `lazy.js` captures. Examples are a saved draft (`data-cui-persist-storage`), a growing textarea, a character count, a scroll effect, a control moved by a drag (a script cannot recreate the pointer's capture), a dialog the page arrives with open, and a registered behaviour with a `keydown` interaction or `registry.LazyLoad(registry.LazyIdle)`. `never` stays `never`. Background freshness (`data-cui-poll`, `data-cui-push`, live data, the notification bell) does not change the mode, so it starts at the trigger you asked for. `widget.HydrationTagLazy` and `widget.HydrationTagForLazy` keep the mode you pass, so pass `"idle"` around those controls. With another mode, the first press of a key that a registered `keydown` interaction names only starts the loading: the browser still acts on it, `lazy.js` does not replay it, and the next press reaches the module.
- **Controls that cannot wait at all turn lazy loading off**: a screen that holds a record picker (`data-hui-combobox-pick`) or markup a behaviour registers with `registry.LazyLoad(registry.LazyEager)` does not use `app.LazyJS`. It is served with the normal eager runtime, also when it asks for `idle`. The picker empties its hidden record id when the reader clears the name and leaves the field, and no event `lazy.js` could replay would do that in time for a Save. `never` stays `never`. On a standalone page with such a control, use `widget.HydrationTag` or `widget.HydrationTagFor`, not the lazy tags.
- **Offline forms (`runtime/forms-answer-offline`)**: screens containing `data-cui-spa`, `data-cui-confirm`, or `data-hui-leave-guard` automatically promote `interaction`/`hover`/`visible`/`never` to `idle` and retain module preloads so `rpc` and `confirm` stay warm offline; if a lazy script load fails on a native-submittable form, `lazy.js` falls back to native submission. Live lazy screens also inline `#gofastr-behaviors` so registered behavior selectors are known before `manifest.js` loads. Soft SPA navigations reuse the already-resident runtime.

---

## First-paint CSS caching

On a full document request, the host can inline component CSS that fits the
first-paint budget. It prepares a smaller subset when the full bundle is
too large. When CSS is minified, the inlined copy leaves out the fallback of
a `var()` whose token the theme sets and no registered sheet or
`WithCustomCSS` rule can take away. An empty fallback, a keyword such as
`inherit` and one that reads `var()`, `env()`, `attr()`, `if()` or a custom
function stay, and linked sheets keep every fallback. The host does not read a
stylesheet you link through `WithHeadHTML` or a screen's `HeadHTML()`, or
one you add with `registry.RegisterRuntimeStyle` after its first page, so do
not unset a theme token there. If one of the sheets it reads has an open or
broken bracket, string, comment or URL, every fallback stays.

By default, a host learns which stylesheet combinations recur and caches
them on repeat use. Configure reuse per host with
`uihost.WithFirstPaintCache`.
For example, an application with changing traffic can raise the limit on
cached CSS and expire entries after ten minutes without a hit.

```go
host := uihost.New(site, uihost.WithFirstPaintCache(uihost.FirstPaintCacheConfig{
    Mode:     uihost.FirstPaintCacheAdaptive,
    MaxBytes: 32 << 20,
    IdleTTL:  10 * time.Minute,
}))
```

| Mode | When the host keeps a result | Maximum full bundles / subsets |
|---|---|---|
| `FirstPaintCacheAdaptive` (default) | Repeated use. Cold entries age out and new recurring combinations can replace the least recently used ones. | 256 / 256 |
| `FirstPaintCacheFixed` | First use, while there is room. Later misses build on demand. | 256 / 256 |
| `FirstPaintCacheCompact` | Same adaptive policy for smaller working sets. | 64 / 64 |
| `FirstPaintCacheOff` | Only overlapping requests share the same build. | 0 / 0 |

Choose `FirstPaintCacheFixed` to cache each combination on first use, for
a stable set of pages. Adaptive and compact modes learn from recent
stylesheet combinations on each replica. A rarely requested combination
can be rebuilt on every visit even when there is room in the cache. This
keeps a one-time scan from filling the cache with unused styles.

The host records no visitor identity or browsing history
for this purpose. A change in traffic can free space as new requests arrive.
Use `IdleTTL` to release unused entries even when requests stop. Zero
disables timed expiry.

`MaxBytes` limits the estimated payload of full bundles and subsets combined,
including prepared tags, compressed buffers and CSS pruning data. Zero
selects 16 MiB in every mode, and the entry limits apply as well. A result
larger than the budget is served on demand. Raise it for an app with many
busy layouts: past the budget, a request for a combination that is no longer
cached prepares its CSS again, a few milliseconds of CPU per page. To keep
only the entry limits, set it to `math.MaxInt64`. Allow extra memory for
cache metadata, in-flight requests, shared app styles, the component registry
and the Go runtime. Unknown modes, negative budgets and negative durations
panic during configuration.

All modes share simultaneous builds for identical keys and preserve the
same inline budget and CSP checks. Turning the cache off still allows
inlining. To keep first-paint resources linked, use
`uihost.WithNoInlineFirstPaint()` instead.

## The scenarios

| Scenario | What runs | What's on the wire |
|---|---|---|
| **Initial load** of any URL | Full SSR via `framework/uihost` → `app.RenderPage` → `ScreenLoader.Load(ctx)` → `Screen.RenderCtx(ctx)` | One HTML response with everything inline |
| **Page → page navigation** (`/a` → `/b`) | Client-side router intercepts `<a>` click, fetches partial via `X-Gofastr-Navigate: 1` + `X-Gofastr-From: /a`, swaps the content cell of the deepest layout layer the two routes share (`X-Gofastr-Swap` names it), caches the previous page for instant back. No shared root → full fetch + shell swap | One small partial HTML response: only the screen content plus whatever layout layers actually differ; shared chrome never re-sent |
| **A list screen's own sort, page or filter** | A query-string link on the same route (`<a href="?p=2">`). The router intercepts it like a page navigation and the server renders the list from the query | The same partial response as a navigation |
| **In-page state change on an island** (sort or page a region embedded in a page, expand a row, open a tab) | Click on an island element → RPC to the island's handler → server returns new island HTML → runtime swaps just the island's slot | One small RPC response with the changed island HTML |
| **Passive freshness** (a counter, a status, a dashboard that should stay roughly current) | `data-cui-poll` region (or `Builder.Poll` widget) → interval GET of a server-rendered fragment → runtime swaps the region | One small GET per interval; no connection held, any replica answers |
| **Server-pushed update** (background event, another user's action) | Server renders fresh island HTML and calls `Manager.PushUpdate` → `island` SSE frame → runtime swaps the matching `[data-cui-push][data-island="…"]` region | SSE frames over a single long-lived connection |
| **Live data** (a record field, region or channel value that must track other sessions' writes) | The stream joins the page's channel addresses through each channel's join → a write stages a change → the bus sends a `live` frame naming the bumped addresses, the commit and opaque record tags → the `live` behaviour POSTs one batched sync to `/__gofastr/live` and the server runs the joins and renders what the bump reached as the viewer → `live-region` swaps regions whose tag moved, fields and values change through the signal store | Small frames on the one SSE bus, then one HTTP read per page per coalescing window |

**Forms and mutations** follow the in-page pattern: POST to the island's
RPC handler, response carries the new island HTML.

---

## What is an island?

An island is a **server-rendered, server-driven component** with its own
RPC endpoints and (optionally) signal bindings. It owns:

1. Its rendered HTML (SSR).
2. Its server-side state (in the DB: the interactive layer is stateless, so never in process RAM; any replica serves any request).
3. Its update logic (handlers that re-render and respond).

A pager or sortable table embedded in a page is an island (a list
screen's own pager is query-string links; Hard rule 1). A "favorite" toggle
on a card is an island. A page header that needs to react to user-scope
changes is an island. **Inline content that never changes** (a static
heading, a piece of marketing copy, a footer) is **not** an island; it's
just rendered HTML.

Islands are built with the `core-ui/widget` builder (see
[widgets](widgets.md)) or wired by hand with the attributes below (see
[interactive-patterns](interactive-patterns.md) → "Writing a
hand-written island, end to end").

- `core-ui/noderender`: walks a `node.Node` tree and emits HTML via
  `core-ui/html`. Two entry points, split by trust: `RenderNode` (and
  `RenderKind`) treats the IR as untrusted and strips `data-action`,
  `data-action-*`, `data-param-*`, and registered behaviour markers
  (`registry.IsMarkerAttr`), while refusing `data-island` outright (the
  SSE swap target). `RenderTrustedNode` and `RenderTrustedKind` are the
  first-party pair that keep action attributes for generated apps.
  Code that writes markup without a config struct can use the same rules
  from `core-ui/html`: `AttrList` holds attributes and writes them sorted
  and escaped, `SetURL` leaves out a URL its policy refuses, and the
  `Apply*Attrs` functions (`ApplyButtonAttrs`, `ApplyImageAttrs`,
  `ApplyLinkAttrs` and the rest) add what the matching builder adds.
  `HeadingSlug` returns the slug a `Heading` puts after `heading-` in its
  automatic id.

---

## Runtime primitives (the wiring)

The runtime understands a small set of `data-cui-*` attributes on the
hydrated DOM. **You don't write JavaScript**; you compose these on the
server side and the runtime does the work.

### Who owns which prefix

Every class and `data-*` attribute the framework emits carries the
prefix of the tree that DEFINES it, and a lower layer never names an
upper layer's vocabulary. The gate is `core-ui/check.LintLayerPrefixJS`
/ `LintLayerPrefixGo`, run over the kernel and headless trees by their
own test suites.

| Prefix | Defined by | Read or written by | Examples |
|---|---|---|---|
| `data-cui-*`, `cui-*`, `#cui-*` | `core-ui` (the kernel: `runtime.js`, `core-ui/app`, `core-ui/widget`, `core-ui/interactive`) | anyone: the kernel reads them, every layer above emits them | `data-cui-rpc`, `data-cui-open`, `data-cui-comp`, `cui-widget`, `cui-visually-hidden`, `#cui-toast-fallback` |
| `data-hui-*` | `framework/headless` (structure + behaviour hooks) | headless modules, the kit's sheets, and the two kernel modules that place content into headless markup (`formerrors.js` reads `data-hui-field`, `data-hui-field-error`, `data-hui-choice`; `feedback.js` clones `data-hui-toast-template`) | `data-hui-field-error`, `data-hui-copy-state`, `data-hui-toast-template` |
| `fui-*`, `data-fui-*`, `--fui-*` | the rest of `framework/`: `framework/ui` (classes, its own modules), `framework/uihost`, `framework/pluginhost` | framework code and app sheets; never the kernel or headless | `fui-notification`, `data-fui-lightbox`, `data-fui-plugin`, `data-fui-page-loading`, `--fui-button-bg` |
| a plugin's own prefix | the plugin repository | the plugin | `gofastr-plugins` names its attributes after itself, not `data-fui-plugin*` |
| `data-search*` | `framework/ui`: the hooks `CommandPalette` (with `Search`) and `SearchResults` declare | `battery/sitesearch`'s runtime modules, which fill and update that markup | `data-search`, `data-search-all`, `data-search-page`, `data-search-ignore` |

What this rules out: a
kernel module that names a kit class (`fui-notification__title`,
`fui-field__error`, `fui-copied`), a headless module that mounts a kit
container (`fui-toast-stack-auto`), and a kit class an app's owned
sheet overrides. The fix shapes are a hook the lower layer declares
(`data-hui-field-error`, `data-hui-copy-state`), a template the kit
registers for the lower layer to clone (`registry.RegisterTemplate`,
`preset.ToastTemplate`), or a module the kit ships itself
(`framework/ui/searchinput.js`, `filedropzone.js`, `lightbox.js`, and
`lightbox-zoom.js`).

The `data-fui-*` keys that remain are the framework's own modules'
and hosts': `data-fui-lightbox*` and `data-fui-zoomed` (the kit's
lightbox module), `data-fui-dropzone-preview*` (its dropzone module),
`data-fui-local-*` (`framework/localentity`'s `localentity` and
`localentity-form` behaviours), `data-fui-canvas`,
`data-fui-canvas-box`, `data-fui-canvas-select` and
`data-fui-canvas-select-text`
(`framework/experimental/canvas`'s `canvas` and `canvas-select`
behaviours: the recorded drawing as JSON, an element the drawing places
over itself, the element a reader marks an area on, with the drawing's
width and height, whose `<template>` holds the form that sends the
area, and the sentence that says where the box is
after a key moves it, with `{{left}}`, `{{right}}`, `{{top}}` and
`{{bottom}}` for its sides), `data-fui-board`, `data-fui-board-edit`,
`data-fui-board-node`, `data-fui-board-at`, `data-fui-board-grip`,
`data-fui-board-in`, `data-fui-board-out`, `data-fui-board-middle` and
`data-fui-board-send` (`framework/experimental/canvas/board`'s
`canvas-board`, `canvas-board-keep`, `canvas-board-view`,
`canvas-board-send` and `canvas-board-edit` behaviours:
the board with its wires and the sentences it says as JSON, a board the
reader can change, a node with its ID, its place as `x y`, the button
that moves it, a port on its left or right with the port's ID, the HTML
at the middle of a wire with the wire's number, and the form in the
board's `<template>` that sends a `move` or a `connect`),
`data-fui-z-tier` (`ui.Sticky`'s sheet),
`data-fui-plugin*` (`framework/pluginhost`) and `data-fui-page-loading`
(`framework/uihost`). (`PaneHost` and `NetworkRetryBanner` moved to
`framework/headless` and use `data-hui-pane*` and `data-hui-network-retry`
/ `data-hui-system-offline`.) Every other attribute the runtime reads is
`data-cui-*`, in the table below.

RPC writes send `Content-Type: application/json` even when an action
has no body (for example a state move or restore). Bodyless GET and HEAD
requests carry no content type. Multipart RPC forms let the browser set
`multipart/form-data` with its boundary.

| Attribute | Purpose |
|---|---|
| `data-cui-rpc="<path>"` | Click / form-submit fires a request to `<path>`. A non-2xx answer to a form submission is never silent: the server's validation envelope (`{error, fields: {name: [messages]}}`) marks each named field's control (`aria-invalid`, and the error node's id added to its `aria-describedby` beside any hint already there; the retry that removes a live node drops only that id) and places a message by the headless hooks, never by a kit class (no message is an alert of its own: the refusal is read once, one sentence per field, from the document's one polite region `#cui-form-errors`) (a reserved or live `[data-hui-field-error]` node inside the `[data-hui-field]` group, or the next sibling of a bare `[data-hui-choice]` label), opens every closed `<details>` around a marked control so its message is on screen (the toggle reaches the disclosure controller, which updates `aria-expanded`), and when no field matched, the `error` text is toasted. A refused submit (a `data-cui-rpc` form or a plain form the bridge sends), never a click on a control or an as-you-type dispatch, then moves focus to the first refused control in the form's order that can take it (a hidden value or a disabled control, a disabled fieldset's included, is skipped; a radio group takes it on its checked radio, or its first, among those that can take it), but only while focus is still inside the form or on the body. Every route answers in that one envelope (`{error: "…", code, reason, fields, field_reasons, success: false}`): the CRUD routes and `core/handler.WriteError`, which every typed handler (`handler.ValidationError`, `HandlerAdapter`) answers through, alike. The form's next answer, refused or successful, first clears every error the form shows, the messages the server rendered with the page and those on a control associated from outside the form (`form="id"`), in its field or after its bare choice, included: `aria-invalid` goes, live nodes are removed and every other error node empties back to reserved. When a form (or, outside a form, a node) fires again before its last request answers, only the newest request touches the page, whichever control inside the form sent it: an older answer that lands later (refused, successful or a network error) paints no errors, clears none, fires no `gofastr:formresult`, resets nothing, opens no widget, toasts no error and leaves the busy state to the newer request. A superseded control still clears its own busy state. A node with `data-cui-rpc-signal` also aborts the older request. A `<form data-cui-rpc>` whose method is POST (the default) holds a re-submit while its own POST is in flight. A re-submit carrying the same fields as the request in flight is ignored, so a double click plus Ctrl+S creates one record, not three. One carrying different fields (save A, edit to B, save again) is kept, the latest only, and sent when the first answers; the first answer is then superseded and touches nothing, so the newest value reaches the server and its answer alone drives the page. The form keeps its busy state (`cui-loading`, `aria-busy`) until the held save settles. A POST that has not answered in 30 seconds stops holding the form (the request is left to finish, and an answer it brings after a newer submit is superseded), so a hung request never locks the form until reload; a fetch that fails releases it at once. A PUT or PATCH form, a form submitting on input (`data-cui-rpc-trigger="input"`), a button inside the form, a control and a signal-targeted trigger supersede instead, the newest dispatch winning. On a radio or a checkbox the click also makes the choice. When the server refuses the request, redirects or does not answer it, when the reader declines a `data-cui-confirm` question, or when `rpc.js` or `confirm.js` cannot load, the control goes back and fires `input` and `change` (`change` alone without `rpc.js`). A checkbox goes back to what it was before the click. A radio group goes back to the newest choice the server accepted or has yet to answer, on its own or with the form, else to the rendered one; after a `data-cui-rpc-reset` save it is the rendered one again. The control stays when the reader has chosen again since, and under `data-cui-rpc-trigger="input"`, as typed text does. A request sent since that sends the choice too (a write of the whole form, or another control of the form that sends the form to the same path) decides it instead. When a newer request on the same `data-cui-rpc-signal` replaces one, that one's answer is never read, so its choice stays unless the newer one sends it too and fails. Going back is not an edit of the reader's: a save of the form that is out meanwhile still resets, closes or navigates. A click made before `rpc.js` has loaded is dropped when a navigation commits first, and a control in the layout then keeps the choice. The request carries the new choice when the control belongs to a form and sets no `data-cui-rpc-body`; without a form its body is empty. |
| `data-cui-rpc-method="GET\|POST\|…"` | HTTP method (default POST) |
| `data-cui-rpc-signal="<name>"` | The response body is broadcast as a signal value. A `Content-Type` containing `application/json` (case-insensitively) is decoded as JSON; other bodies are read as text. |
| `data-cui-rpc-close` | Containing widget closes on 2xx (skipped when a form's fields were edited after the submitted payload was captured, so unsaved edits are not discarded) |
| `data-cui-rpc-reset` | Containing form resets on 2xx (skipped when the form's fields were edited after the submitted payload was captured, so newer edits are preserved) |
| `data-cui-rpc-open="<widget-name>"` | A registered widget opens on 2xx (e.g. "save in drawer → open results sheet"; for a form, skipped if the form's fields were edited after the submitted payload was captured). Without `data-cui-rpc-navigate`, a modal that a control in an intercepted pane opens closes with that pane |
| `data-cui-rpc-navigate="<path>"` | With `HydrationTag()`, a successful RPC requests the same-origin destination through `gofastr:requestnavigate` on `window`. With the full runtime, client-side SPA navigation to `<path>` on 2xx (for a form, skipped if the form's fields were edited after the submitted payload was captured). Bypasses the screen cache and re-renders even when `<path>` is the current page; the RPC mutated server state, so the destination must be fetched fresh |
| `data-cui-rpc-refresh="<widget-name>"` | On 2xx, triggers an immediate `/state` re-fetch (`pollNow`) on the NAMED polling widget instead of the one the button lives in. For a mutation whose result a *different* widget renders, e.g. a Reset button inside a confirm modal refreshing the chat panel. |
| `data-cui-rpc-error-toast="<title>"` | On a non-form RPC trigger: a non-2xx answer shows an error toast (`_toastOrFallback`, so the kernel fallback region catches it when the feedback module cannot load) titled `<title>`, with the response's JSON `error` string, clipped to 300 characters, as the body; a network failure toasts the same title with a network-error body. An empty value titles it `Request failed (<status>)`. Without it a refused button RPC stays silent; a form source's refusal ignores it, since `formerrors` already reports one: beside the fields the answer names or, when it names none, as the last line of a form with something to type into until the next answer, scrolled to when it is near, or in a toast when that line is out of sight or the form is only a button. A form whose fetch never answers (offline, a dropped connection; not a 2xx whose body fails to parse) always toasts, titled with this value or `Request failed`, and reports `gofastr:formresult` `{ok: false}`, so the leave guard keeps the edits unsaved. Set from Go with `interactive.Action.OnErrorToast`. |
| `data-cui-clear-on-refusal` | On a notice about an earlier write, such as a "Saved" callout: the element is removed when a form on the page is refused, so the reader is never told both. |
| `data-cui-rpc-success-toast="<title>"` | On a 2xx RPC answer (button or form), a success toast titled `<title>` finishes through `_toastOrFallback` BEFORE the trigger's `data-cui-rpc-navigate` runs, including when the feedback module must load first. The toast stack lives outside the swapped region, so the toast survives the SPA navigation its own RPC triggered. An empty value titles it `Done`. Set from Go with `interactive.Action.OnSuccessToast`. |
| `data-cui-rpc-success-action='{"label":"<label>","attrs":{…}}'` | Puts one button on the toast `data-cui-rpc-success-toast` shows on a 2xx answer; without that toast it shows nothing. The button is labelled `<label>` and carries `attrs`, so pressing it fires that RPC through the toast stack's own widget dispatch, and closes the toast. `headless-feedback` copies only `data-cui-rpc` and `data-cui-rpc-*` keys onto the button and leaves the button out when the label or `data-cui-rpc` is missing; JSON that does not parse shows the toast without it. `rpc.js` passes the JSON through as the toast's `action`, which `__gofastr.toast(cfg)` also takes as an object; a toast that keeps its button stays up at least 10 s, paused while hovered or focused. The kernel's fallback region draws no button. Set from Go with `interactive.Action.OnSuccessToastAction`; `headless.Button` and `headless.Form` refuse one that is not a label and an RPC, whose wiring fails a button's own checks, or that has no success toast to ride. |
| `data-cui-signal="<name>"` | This node's content/attribute updates when the named signal changes |
| `data-cui-signal-mode="text\|number\|html\|attr"` | How to apply the signal value (default `text`). `number` loads the `headless-numbers` module, which writes a numeric value using the language of `<html>` or, for scoped hydration, the nearest `lang` on the root or its ancestors, so a live count matches the server's `i18n.Number` text |
| `data-cui-signal-attr="<attr>"` | Attribute name when mode is `attr`. For the boolean attributes `disabled`, `hidden`, `checked`, `open` and `selected`, a false value (`false`, `null`, `""`, `0`, `"false"`) removes the attribute and any other value sets it, since a boolean attribute is on whenever it is present; `checked` and `selected` also write the live property (`disabled`, `hidden` and `open` reflect the attribute), so a checkbox the reader already clicked still follows the signal. `value` writes the live `el.value` as well as the attribute. Other attributes, `aria-*` included, get the value as text. |
| `data-cui-signal-set="<name>[:<value>]"` | Click sets the named signal to `<value>` purely client-side (no RPC). Omit `:<value>` to set the empty string. Used by `framework/ui.Tabs` buttons (`<name>:<index>`). |
| `data-cui-signal-inc="<name>[:<delta>]"` | Click increments the named signal by `<delta>` (default `1`; negative decrements) client-side. Used by `framework/ui.Counter`. |
| `data-cui-signal-toggle="<name>"` | Click flips the named boolean signal client-side. Used by `framework/ui.SignalToggle` and `interactive.ToggleLocal`. |
| `data-cui-tab-index="<n>"` | Set on enabled `framework/ui.Tabs` buttons and all panels to associate each with its zero-based index (disabled tabs omit `data-cui-tab-index`). CSS keys the active-button highlight off the wrapper's `data-active` matching this index and off `aria-selected="true"`; panel visibility is the `hidden` attribute (see `data-hui-tabs`). When the wrapper's `data-active` attribute is updated through a signal (`data-cui-signal-mode="attr"`), the core runtime mirrors the new index into `aria-selected` on the strip's own `:scope>[role=tablist]>[role=tab]` buttons (falling back to positional index for disabled tabs without `data-cui-tab-index`) so assistive tech tracks the selection without touching nested strips or custom tabs inside panels. |
| `data-hui-tabs` | On a `headless.Tabs` strip: the registered `headless-tabs` module (framework/headless) owns the roving-tabindex keyboard contract (RTL-aware arrows, Home/End), the panels' `hidden`, the data-state mirror and the vacate stash restore. Selection stays the kernel's signal contract (`data-cui-signal-set` beside each tab's fragment href). The server paints every panel but the active one `hidden="until-found"` with `tabindex="-1"` (a disabled tab's panel plain `hidden`), and the module keeps that in step with `data-active` and adds `aria-hidden="true"` to inactive panels, because Chromium still lists an until-found panel, empty, in the accessibility tree; the server never paints it, so a panel revealed with no script stays readable. When find-in-page or a fragment link reveals a panel, the browser fires `beforematch` and the module selects its tab through the strip's signal; a panel revealed before the module loaded (a fragment URL on first load) is selected when the module wires the strip, while a tab clicked before the module arrived keeps its selection. If a live selection names no tab, the module selects tab 0 and writes `0` back to the signal. A signal can explicitly select a disabled tab. Tabs carry no `aria-controls`; each panel names its tab with `aria-labelledby`. The framework's `[hidden]` reset leaves `hidden="until-found"` alone, so no rule may set a panel's `display`. |
| `data-hui-tabs-state` | On a `framework/ui.Tabs` wrapper (`TabsConfig.StateAttrs`): the `headless-tabs` module mirrors `data-active` into `data-state="active"/"inactive"` on each `[role=tab]` button, the contract Radix-style ports pin test locators to. |
| `data-hui-tabs-vacate` | On a `framework/ui.Tabs` wrapper (`TabsConfig.VacateHidden`): hidden panels ship empty (content in `data-hui-tabs-stash`); the `headless-tabs` module restores content on first show and moves live nodes out/in on later switches, so swapped island content survives re-show. Vacated panels are detached: document-scoped updates targeting them are dropped permanently (nothing is queued; re-show resurrects the pre-vacate nodes, and only updates arriving after re-show land). |
| `data-hui-tabs-stash` | On the JSON `<script>` beside the panels of a `VacateHidden` strip: map of tab index → panel HTML for the panels that shipped empty. Escaped so embedded `</script>` cannot terminate it. |
| `data-cui-computed="<reducer>"` | Marks a `core-ui/store` computed slice. The `computed` runtime module subscribes the node to its dependency signals and, on any change, runs the host-registered JS reducer `window.__gofastr._reducers[<reducer>]` over the current dep values and broadcasts the result to this node's `data-cui-signal`. CSP-safe; the reducer is a real function the host registers (no `eval`). |
| `data-cui-computed-deps="<a,b>"` | Comma-separated dependency signal names a `data-cui-computed` node recomputes from. A node never recomputes inside its own recompute, so a dependency cycle stops after one pass; `store.Computed` refuses one at declaration. |
| `data-cui-compute` | Loads the `compute` demand module, which exposes `window.__gofastr.compute`. It is a trigger marker only; worker name, function, and payload stay in the imperative `compute.task(...)` call. |
| `data-cui-dictate` | On an `<input>` or `<textarea>`: enables on-device speech-to-text dictation via `framework/ui`'s `dictate` behaviour (which requires the `compute` module). Captures microphone audio with `getUserMedia` + `MediaRecorder`, decodes and resamples to 16 kHz mono, transfers the `Float32Array` buffer to the configured `core-ui/compute` worker (`data-cui-dictate-worker` or the `#gofastr-dictate` JSON data block `{worker, model, config}` published by a speech plugin), inserts the transcribed text at the cursor, fires `input`, tracks `data-state` (`idle`, `recording`, `loading`, `transcribing`, `error`) and `aria-busy`, and announces status and errors in `#cui-dictate-status` (`role="status"`, `aria-live="polite"`). An optional attribute value overrides `model` from `#gofastr-dictate`. Set from Go with `TextFieldConfig.Dictate`, `TextAreaConfig.Dictate`, or `headless.InputProps.Dictate` / `TextareaProps.Dictate`. |
| `data-cui-dictate-worker="<name>"` / `data-cui-dictate-lang="<lang>"` / `data-cui-dictate-status="none\|<id>"` | Optional companions beside `data-cui-dictate` on the input or textarea: `data-cui-dictate-worker` selects a registered `core-ui/compute` worker (overriding `#gofastr-dictate`'s `worker`), `data-cui-dictate-lang` passes a language code to multilingual speech workers, and `data-cui-dictate-status` controls the built-in `.fui-dictate-status` pill (`none` suppresses it for custom HUDs driven by `gofastr:dictate` events and `--fui-dictate-level` / `--fui-dictate-progress` CSS variables; an element `id` mounts the pill inside that container — sharing at most one visible pill per slot — and skips inline mounting if the target element is absent). Every state change, live audio-level tick, model download chunk, error, and completed transcript dispatches a bubbling `gofastr:dictate` `CustomEvent` on the field (`detail`: `{state, trigger, level, progress, file, text, error}`); calling `preventDefault()` when `detail.text` is present suppresses both the default cursor insertion and the default `#cui-dictate-status` announcement so custom code owns both text handling and accessibility feedback. |
| `data-cui-dictate-trigger="<id>"` / `data-cui-dictate-auto` / `<template data-cui-dictate-button>` | Associates a `<button>` (for example `ui.Button` with `icons.Mic`) with the `[data-cui-dictate]` control whose `id` matches `<id>`. When a dictated control has no matching trigger in the document, the `dictate` behaviour clones `<template data-cui-dictate-button>` (registered by `framework/ui` under `preset.DictateButtonTemplate`, emitted by `uihost` on full documents, client-navigation partials, deferred parts, embeds, and static exports carrying `data-cui-dictate`), stamps `data-cui-dictate-auto` so SPA cache replay reuses it without duplicating buttons on ID-less fields, and inserts it after the control, loading its component stylesheet. |
| `data-cui-open="<widget-name>"` | Click opens a registered widget surface. The runtime keeps the trigger's `aria-controls` and `aria-expanded` in step with the widget, and after every client navigation sets every trigger's `aria-expanded` from whether its widget is open, so a page brought back from the screen cache does not announce a widget closed since it was saved as expanded, and a freshly fetched trigger for a panel still open says so. |
| `data-cui-ctx="<opaque>"` | On a `data-cui-open` trigger: per-trigger context for the opened widget's chrome. The runtime forwards it as `?ctx=` on the chrome fetch and keys the client chrome cache by `(name, ctx)` (LRU, capped at 32 entries, cleared on SPA navigation). Opaque to the framework — never parsed. `serveChrome` is the validation boundary: it bounds a URL-carried `ctx` at 256 bytes and rejects invalid UTF-8 and control runes before rendering. `widget.ChromeContext(ctx)` only reads the accepted value, and the slot MUST authorise the entity it names against the request context. Use for per-entity dialogs: `data-cui-open="layout-remove" data-cui-ctx="inv-42"`. |
| `data-cui-push-state="<path>"` | After the RPC succeeds and its whole answer is read, apply this URL via `history.pushState` (no re-fetch), just before the signal is set. An answer that breaks off, or JSON that does not parse, changes no address. Nor does an answer that ends while a navigation loads, or when the address is not that of the page or the intercepted pane the control is in. A control in a widget is in the pane the widget was opened from, until that pane closes. When the browser refuses the write, which it does past a limit of writes in a short time, a toast says `runtime.address_failed`. An embed writes no address: it shares the history of the page around it. Useful when the button knows the canonical URL ahead of time (e.g. pagination button "page 3" → `data-cui-push-state="?p=3"`). Server-supplied `X-Gofastr-Push-State` header takes precedence. The runtime also refuses a destination that is not same-origin: the SPA navigator applies its own origin check, and the pre-boot `location.href` fallback applies the same one inline, so a `javascript:` or cross-origin value in this attribute navigates nowhere. |
| `data-cui-confirm="<message>"` | Pre-flight confirmation gate, honored on every form submit the runtime sees — native POST, `data-cui-spa`, and `data-cui-rpc` forms alike — and on non-form `data-cui-rpc` clicks. On a form, an attribute on the submit button takes precedence over one on the form element. The `confirm` module asks in the kit's dialog (`<template data-cui-confirm-dialog>`, below); the submit is cancelled while it is open and submitted again, with the same submitter, on an accept. A page with no confirm template, or a browser without `showModal`, asks with `window.confirm(<message>)`. Cancel aborts: the submit stays prevented (a native form never navigates), the RPC never fires. Use for destructive actions (delete, revoke). |
| `data-cui-confirm-title="<text>"` / `data-cui-confirm-accept="<label>"` / `data-cui-confirm-cancel="<label>"` / `data-cui-confirm-tone="danger"` | Beside `data-cui-confirm`: the dialog's heading, its accept and cancel buttons' labels, and the danger tone (the danger accept button in place of the primary one). Absent, the dialog's defaults stand. `interactive.Action.WithConfirmDialog` writes them. |
| `data-cui-confirm-if="<selector>"` | Beside `data-cui-confirm`: ask only while a field the CSS selector matches holds words, such as an objection half written beside an Approve button. With none, the action goes ahead unasked. `interactive.Confirm.If` writes it. |
| `<template data-cui-confirm-dialog>` / `data-cui-confirm-part="title\|message\|accept\|accept-danger\|cancel\|label"` | The kit's confirm dialog, emitted once per page by the host from the template `framework/ui` registers (`preset.ConfirmTemplate`). The module clones its `<dialog>`, fills the parts, waits for the sheets the clone names on its root and inside it (prefetched by the host at first paint; each wait bounded at 3 seconds), opens it with `showModal()` and focuses `cancel`; `Tab`/`Shift+Tab` trap and cycle focus explicitly across visible focusable controls (so WebKit/WKWebView can reach `<button>` elements even with macOS full keyboard access off), `ArrowLeft`/`ArrowRight`/`ArrowUp`/`ArrowDown`/`Home`/`End` move between dialog buttons, accept answers yes, and cancel, Escape or a backdrop click answers no. However it closes, the dialog leaves the page and the ask answers in the same task, without waiting for the browser's `close` event, which Chromium holds until the next frame. An ask made while another is waiting or open answers no at once, so a double click opens one dialog. |
| `data-cui-rpc-trigger="input"` | On a `data-cui-rpc` carrier (a `<form>` or any element — the combobox uses a `<div>` so a host form survives HTML parsing), dispatch the RPC on every `input` event from any control inside, after a debounce window. Clicks on or inside the carrier do not dispatch the RPC. A non-form carrier's named, enabled controls are serialized into the body exactly like a form's. |
| `data-cui-rpc-debounce-ms="<ms>"` | Debounce window in milliseconds for `data-cui-rpc-trigger="input"`. The runtime defaults to 250 ms when the attribute is absent. `interactive.LiveSearch` and the default headless combobox also use 250 ms when their debounce argument is zero. Any other dispatch of the same node inside the window (a submit) cancels the pending request, so the form is sent once, and a node that left the page before its window ends sends nothing. |
| `data-cui-rpc-after-text="<text>"` | On 2xx RPC, replace the trigger's text content with `<text>`. One-shot; idempotent on re-click via `data-cui-rpc-after-done`. |
| `data-cui-rpc-after-disable` | On 2xx RPC, mark the trigger as `aria-disabled="true"` and (for `<button>`/`<input>`) set `disabled=true` permanently. Use with `after-text` for "Saved ✓" / "Revealed ✓" feedback. |
| `data-cui-rpc-scroll-to="<selector>"` | On 2xx RPC, smooth-scroll the matching element into view. Use to direct the user's eye at newly-inserted content. A malformed selector is a no-op; it can never corrupt the RPC response signal. |
| `data-cui-comp="<name>"` | Marks an instance of a registered styled component. The runtime scans for it on every DOM insertion and lazily loads `/__gofastr/comp/<name>.css` once per session via a `<link data-cui-style="<name>">` (dedup'd, never re-fetched). See "Component CSS" below. |
| `data-cui-scope="<name>"` | Marks the root of an owned style: a layout root (`LayoutSpec.Style`), a screen's wrapper (`Screen.WithStyle`: its `<article>`, or one plain `<div>`, never the primary cell), or a component root (`Style.Scope`). The server writes it; the runtime never does. It is two things at once: the root of the style's compiled `@scope`, whose lower bound stops at the children of any nested owner, and a loader marker, read exactly like `data-cui-comp`: the SSR head scan (`registry.Scan`) links `/__gofastr/comp/<name>.css` for every name on the page, and the runtime's `scanAndLoadCSS` loads it on insertion (a cross-layout `swapShell` scans the new shell's parent, because the shell root carries its layout's scope). An element may carry both markers (`Style.Scope(ui.Card(...))`) and loads both sheets. `interactive.Reveal` also uses the scope marker to load `cui-reveal` alongside an existing component sheet. Owned rules use cascade priority over normal kit rules regardless of load order. Their scopes limit which elements they can match. App markup cannot set it: `html.SafeExtraAttrs` drops every `data-cui-*` key. |
| `data-cui-internal` | Marks kit component markup that holds none of the caller's content: a label or title built from a string field, a control's input, a dismiss button, an icon the component draws. Every compiled owned style's `@scope` lower bound stops at it, so an owner styles the content it passes into a component and never the component's insides. Components set it through `headless.Internal`, and a component that builds markup and hands it to another as slot content marks it with `headless.Own`, which also marks the element holding that slot. Never on a component's root (an owner may place the root), never on an element that holds a slot or on an ancestor of one; a mark inside a marked subtree is allowed and inert. `TestKitMarksInternalSubtrees` (framework/ui) renders every kit component with every slot filled and every slot empty and fails on unmarked internal markup, a marked root, or caller content under a mark. The server writes it; the runtime never reads it. App markup cannot set it: `html.SafeExtraAttrs` drops every `data-cui-*` key. |
| `data-cui-bundle="<a,b,c>"` | Set on the SSR-emitted bundle, a `<link>` or, when the page inlines its first-paint head, a `<style>`, to list the components it covers. The runtime reads it from either element at boot and seeds `_pendingLinks` so the per-component scan never double-loads anything already in the bundle. |
| `data-cui-bundle-href="<url>"` | Set beside `data-cui-bundle` on an inline `<style>` that carries only the rules the page's markup can match (see "First-paint inlining"). The value is the URL a linked head would name for the same sheets. The `fullbundle` behaviour, a registered module `framework/uihost` ships, links that URL right after the `<style>` at boot and removes the attribute. It reads the attribute in `<head>` only, links nothing for a URL other than a component-sheet route (`/__gofastr/comp-bundle.css?…`, `/__gofastr/comp/<name>.css?…`), and joins the link to the kernel's stylesheet wait. |
| `data-cui-layout="<name>"` | Set by EVERY layout layer on its wrapper `<div>` with the layout's name (e.g. `app`, `marketing`). Emit-only since the layout-chain rewrite: it is the CSS/debug contract (`.layout-<name>` pairing); the runtime's swap decisions read `data-cui-layout-key` instead. |
| `data-cui-layout-key="<key>"` | The layer's comparable identity, on the same wrapper `<div>`: `l:<name>` for a plain layout (the app default root, a direct screen's layout), `g:<prefix>:<name>` for a screen-group layer (`g:<prefix>` when the level is marker-only because its layout already renders at an outer level). The route manifest carries each route's chain as the `layouts` array of these keys, outermost → innermost; document order of the marked elements is the chain order. On SPA navigation the runtime compares the DOM's key spine against the destination's chain positionally: it swaps at the deepest shared layer, and when no root is shared it fetches the full page and replaces the whole shell. A group layer's key embeds the layout name so a per-screen layout override inside a group compares as a different layer than its siblings. |
| `data-cui-layout-slot="<key>"` | On the layer's content cell: the `<main id="main-content">` for layer 0, the `.layout-content` div (tabindex="-1") for nested layers, the group wrapper itself for marker-only levels. This is the runtime's swap target: a partial response's `X-Gofastr-Swap: <key>` (or a cache entry's recorded layer) selects the cell whose slot key matches. After the swap the runtime focuses the cell so screen readers announce the new content — with `focusVisible: false` when the navigation began from a pointer click, so the focus ring stays keyboard signal (a keyboard-activated navigation, a history move, or a programmatic `navigate()` leaves the ring to the browser's `:focus-visible` heuristic). |
| `data-cui-outlet="<layer key>#<name>"` | On a tree-layout outlet cell (`app.NewLayout`): a non-primary outlet of a layout layer, addressed by its layer key plus outlet name. The SPA navigator resolves envelope fills by this address (loop + string compare, like `findSlot`) and replaces the cell's innerHTML with the fill on every navigation its layer survives (no hash, no skip). |
| `data-cui-area="<layer key>~<name>"` | On a tree-layout route-area cell: a layout area re-rendered by the server on every navigation its layer survives. Same addressing and swap rules as `data-cui-outlet`; the area's fn runs on every render, kept layers included (collect mode on partials). |
| `data-cui-fill="<addr>"` | On the `<template>` elements of a fills-envelope partial body (`X-Gofastr-Envelope: 2`): the primary payload is addressed by the bare swap key (no hash, always applied), every non-primary fill by its `data-cui-outlet`/`data-cui-area` address. Parsed inert in a detached template. No fill-hash attribute exists: every kept-layer fill is re-applied on every navigation; outlet DOM that must persist lives in a nested layout layer the chain keeps. |
| `data-cui-vt="<name>"` | On a tree-layout placed cell (primary, outlet, or route area) whose Go placement names a view transition (`app.PrimaryConfig.Transition` on the LayoutSpec primary / `app.OutletOptions.Transition` (the typed `app.Outlet` handle's options) / `app.AreaSpec.Transition`, typed `app.Transition` values). The server renders the name (the author's raw `Transition.Name`, or a generated `vt-<layout>-<slot>`); the transition demand module (runtime `src/transition.js`, loaded when the document holds a `data-cui-vt` cell or a `data-cui-vt-kinds` vocabulary, at boot or after any apply) mirrors every `data-cui-vt` cell onto the CSSOM `view-transition-name` before a client navigation's view-transition snapshots (a `style` attribute is refused by the framework's default CSP, a CSSOM write is not), and wraps the swap in `document.startViewTransition({update, types})` with types `forward` / `back` / `reload`. Before that module loads — and on every page that declares no transition — the swap applies directly, with no view transition at all. `Layout.TransitionCSS()` generates the animation rules (enter/exit, back-direction variants, the name assignment), which `NewLayout` registers as the layout's own component sheet, loaded by the pages that render the layer (its root carries the sheet's `data-cui-comp` marker); a raw `Transition.Name` with zero anims generates only the assignment and leaves the animation to author CSS (the platform's full power: shared-element morphs, geometry, custom keyframes); root-wide presets ship as `app.ViewTransitionPresetCSS` (fade / slide / none). Under `prefers-reduced-motion: reduce` the runtime starts no transition at all. A cancelable `gofastr:transition` event (detail `{from, to, types}`) fires on `document` before each transition; `preventDefault()` commits the swap with no transition. A streamed envelope's first unit (seed + primary + ready fills) commits through the same wrapper, so loading content being replaced by the real fill rides the same transition; late units apply directly ( merge). |
| `data-cui-vt-when="<media condition>"` | Beside `data-cui-vt` on a placed cell, or on the region the layout build marks via `app.LayoutTree.VTRegion()`, when the transition declares `app.Transition.Narrow` ("920px"): the name is breakpoint-conditional — the placed cell owns it at `(width >= Narrow)`, the region below it. The master-detail collapse: below the breakpoint list and detail are one pane and the whole pane must transition; a detail-only snapshot there would morph its group geometry across the list. The runtime mirror writes the CSSOM `view-transition-name` only while the condition matches and CLEARS it otherwise, so a viewport resize across the breakpoint moves the name instead of duplicating it (two live names of one spelling make the browser skip the whole transition); `Layout.TransitionCSS()` wraps the two assignment rules in the same `@media` conditions, keyed on this attribute. |
| `data-cui-vt-kinds="<names>"` | On `<html>` at first paint and on the doc shell every swapped payload's root layer carries (copied onto the documentElement after a swap): the document's declared keyed-transition vocabulary, the sorted union of the chain's `Transitions` map keys (`app.PrimaryConfig` / `app.OutletOptions` `.Transitions`). The runtime gates the page answer's `X-Gofastr-Transition` pick against it — a name outside the vocabulary is ignored and the navigation keeps the direction type only. After a swap the transition demand module copies the vocabulary off the payload's doc shell with a direct `setAttribute`; the attribute is module-owned, so the `__gofastr.doc` manifest does not list it. |
| `data-cui-loading="<addr>"` | On the inert `<template>` the server renders BESIDE an outlet cell, an area cell, or the primary slot's cell (addressed by the bare layer key) when that region declares `Loading` (`app.OutletOptions.Loading` / `app.AreaSpec.Loading` / `app.PrimaryConfig.Loading`): the browser already holds the loading content before any navigation fetch starts. A loading template also opts a bare-primary layout with no outlets or route areas into the envelope navigator at navigation time; the envelope and loading modules remain demand-loaded, and a layout without these declarations fetches neither. The envelope navigator checks live templates before scheduling, including templates first received by client navigation; no full reload is required. On a navigation that will change the region, after `data-cui-after` ms of in-flight wait the runtime moves the region's old nodes into an in-document hidden park and clones the template's content in; on apply the response replaces it (honoring `data-cui-min`), and on failure, abort or a superseded navigation the parked nodes come back exactly — same nodes, so input values, listeners and island state survive. Inert with JavaScript off: SSR pages never show loading content, the real content is in the region. |
| `data-cui-after="<ms>"` / `data-cui-min="<ms>"` | On the loading template: `after` is how long the navigation must be in flight before the loading content shows (default 120 ms, the dim's delay — a faster response paints nothing extra); `min` keeps it, once shown, at least this long before the apply replaces it (no skeleton flash). Emitted by the server from `app.Loading.After` / `.Min`. |
| `data-cui-loadstate="shown\|exit\|error"` | Runtime-written, on the outlet/slot cell across the loading content's lifecycle: `shown` while it holds the cloned content (the enter animation runs now — author CSS keys richer enter/exit effects off the same states; the framework ships a default fade in `frameworkDimCSS`), `exit` while the apply waits for the region's own `animationend` (capped at 400 ms, child animations ignored) before replacing it, `error` on a deferred outlet whose part request failed twice (the request and its one retry): the runtime's `runtime.part_failed` phrase replaces the loading content, and the mark stays while that phrase does (a later navigation that refills the region drops it), absent otherwise. The framework CSS also exempts the region from the aria-busy dim (the loading content replaces the old content; dimming it would double the signal). Removed when the content is replaced or restored. |
| `data-fui-page-loading` | On the body-level `<div>` a host's `uihost.WithPageLoading(component)` renders into every full page: the host's own page-wide loading indicator, REPLACING the default `html[aria-busy]::after` progress strip (both never show at once). Pure CSS state — visibility keys off the same `html[aria-busy]` carrier, so it transitions in and out with no runtime involvement. The component is presentational config, rendered once per page with no Load/DI. |
| `data-cui-dir="rtl\|ltr"` | Same carrier as `data-cui-lang`, always beside it: the direction of that language (`i18n.Dir`: the language's script, its own subtag or CLDR's likely one). The server also writes it as `<html dir>` on every full page. The core runtime does not copy it; the `doc-dir` registered behaviour (`core-ui/app`), which the first `[data-cui-dir="rtl"]` marker loads, sets `<html dir>` after every SPA swap from the carrier whose `data-cui-lang` matches `<html lang>`, and from the language's likely script (`Intl.Locale(lang).maximize().script`) when no carrier names one (the cached first page's). It writes `<html dir>` with a direct `setAttribute`; the attribute is module-owned, so the `__gofastr.doc` manifest does not list it. A left-to-right site never fetches it. |
| `data-cui-lang="<tag>"` | On the outermost layer the server renders (layer 0 of a full page, the first re-rendered layer of a subtree partial, the bare `<main>` of a layout-less page): the page's resolved document language (`App.LangFor`: the route's `LangFunc`, then the request's negotiated locale, then the app's `Lang`, layered with the screen's `ScreenLang`). `<html lang>` lives outside the shell the runtime swaps, so the value must travel with the swap payload; after every SPA swap the runtime copies it onto `document.documentElement.lang` via `doc.setHtmlAttr` (in the DOC_MANIFEST). A payload without the marker leaves the document alone. The inert page-head template carries the same resolved language and direction when navigation retains the outer layout. The server trims the screen's `ScreenLang` override and uses the route language if the hook returns blank or panics. |
| `data-cui-page-head` | Escaped page-owned meta/link HTML on an inert template in the navigation payload, with the site's default description and `og:`/`twitter:` tags the page does not set. Error pages carry it too; when the site has any `og:` tag, theirs has an `og:title` matching `X-Gofastr-Title`. The runtime replaces marked head nodes on navigation and cache replay; it never replays scripts. |
| `data-cui-page-meta` | Per-screen meta/link ownership marker. The navigator preserves unmarked site-wide head metadata. |
| `data-cui-skip-label="<text>"` | Same carrier and same rule as `data-cui-lang`, for the app shell's skip-link text (`App.SkipLabelFor` / `WithSkipLabelFunc`; the default is the `app.skip_to_main` phrase in the request's language): after every SPA swap the runtime writes it into the `[data-skip-link]` link, the first string a keyboard user tabs to, so it speaks the destination page's language (#411). |
| `data-cui-strings="<json>"` | On the page-head template a partial response carries, beside `data-cui-lang`: the runtime's own words (the `#gofastr-strings` table) in the destination reader's locale. After every swap the runtime replaces `say()`'s table with it; a page without it is English, which clears the previous page's table. A full fetch carries the `#gofastr-strings` block instead. |
| `data-hui-disclosure` / `data-hui-disclosure-persist="<key>"` | On a `headless.Disclosure` / `framework/ui.Collapsible` `<details>` (and on menu dropdowns, which compose the same anatomy): `headless-disclosure` (a registered behaviour of `framework/headless`) mirrors `aria-expanded` onto the controller, closes the deepest open disclosure containing focus on Escape with focus returned to its controller, closes non-persistent disclosures on `gofastr:navigate` (except non-popup disclosures inside `<nav>` that hold an active `a[data-cui-activelink][aria-current="page"]`, so a `NoPersist` navigation subgroup keeps the current page visible), restores/writes the open state of persistent ones under a namespaced, component-encoded session key, shifts an opened dismiss disclosure's panel back inside the viewport when it would cross an inline edge (writing `--hui-panel-shift`, which the kit's menu and dropdown panels read as a `translate`), and floats an opened dismiss panel that a scrolling ancestor would clip (a table's last-row menu) as `position: fixed` at its trigger's edge, flipped above the trigger when the viewport has no room below and moved with it while anything scrolls, its inline styles cleared on close. |
| `data-hui-disclosure-trap` | Opt-in modifier on a `data-hui-disclosure` `<details>` element (`headless.Disclosure`'s `Trap` prop): while open, the `headless-disclosure` module confines Tab inside the disclosure, its summary included, so the toggle that closes it stays a Tab stop. A trap disclosure already open when the module loads (rendered open, or opened before the module arrived) is confined from the module's arrival on. Use for mobile drawer / full-sheet popover patterns that need modal-style focus containment (vs. the default non-trapping inline disclosure). A followed link inside an open trap disclosure closes it, as it closes a `data-hui-disclosure-dismiss` popup. A trap holds only while its disclosure is drawn: when its sheet stops drawing an open one (a phone menu hidden from a breakpoint up, after the window widens or a tablet rotates), the module closes it and releases the containment, so Tab and the regions the trap made inert come back. |
| `data-hui-disclosure-dismiss` | Opt-in modifier on a `data-hui-disclosure` `<details>` element (`headless.Disclosure`'s `Dismiss` prop; every menu root carries it): a click outside the open disclosure closes it, and so does a touch or pen release on plain content outside it (iOS Safari sends no click for a tap on content with no click handler of its own). A tap on a control outside it (a link, button, field, label or summary) closes it through the control's click, so an in-flow panel never collapses before the browser aims that click. A click on a caller-owned menu trigger is the trigger's. Escape with focus in no disclosure closes the open dismiss popups and never a section without the modifier. A followed link inside the popup closes it (a same-page `#anchor` too, and a link the client router takes, on its `gofastr:beforenavigate`); a click a handler already took (`defaultPrevented`: a tab, an island anchor), a modified or middle click, a `target`/`download` link and a `data-cui-open` widget link leave it open. Use it for a panel that floats over the page; an accordion section leaves it off, and a link click inside one keeps it open (non-persistent disclosures also close on `gofastr:navigate`, except non-popup disclosures inside `<nav>` that hold an active `a[data-cui-activelink][aria-current="page"]`, so a `NoPersist` navigation subgroup keeps the current page visible). A panel whose computed `position-anchor`, read with `popover` set, is `--hui-disclosure` (the kit's menu and dropdown sheets set it on the `[popover]` panel where the browser has anchor positioning) opens as a manual popover in the top layer, so no clipping box cuts it, and leaves it on close; any other panel stays in its flow. Either way the panel is placed as soon as its disclosure's `open` attribute changes, before the `toggle` event. |
| `data-cui-action="close"` | On any element inside a mounted widget: clicking it dismisses the widget (the widget's scoped click handler in `widgets.js`), with no request. `close` is the only value the runtime reads; `headless.ButtonProps.Action` (and so `ui.Button` `ExtraAttrs`) admits exactly that value and refuses any other at render. |
| `data-cui-widget="<name>"` | Marks a registered widget instance; the runtime mounts behavior on it after first paint. |
| `data-cui-backdrop="<widget-name>"` | For a modal widget whose root is not a `<dialog>` (a host `Skeleton`; the default chrome is a `<dialog>` and its scrim is `::backdrop`). On an existing backdrop for that exact widget name, with `widget.Definition.Backdrop` enabled: the runtime reuses it, otherwise creates its own matching element. A bare attribute does not identify a widget. Clicking dismisses only when `widget.Definition.CloseOnClickOutside` is enabled (runtime `closeOnClick`); `data-cui-open` alone does not enable backdrop dismissal. |
| `data-cui-style="<name>"` | Set on the runtime-injected `<link rel="stylesheet">` so duplicates are dedup'd by component name. |
| `data-hui-shortcut-click="<chord>"` / `data-hui-shortcut-focus="<chord>"` | Global keyboard shortcut: e.g. `Meta+K`, `Alt+R`, `Esc`, or `/` focuses or clicks the target element. Rendered by `ui.GlobalSearch`, `ui.CommandPalette`, `ui.ShortcutHint` (BindTarget) and host chrome; bound by the registered `headless-navigation` module, which owns one document keydown with an isComposing guard and resolves the first connected target outside an `inert` subtree, so a chord under an open drawer's lower layers or the page beneath reaches the top layer's control. Key aliases (`Esc`, `Return`, `Space`, `Up`/`Down`/`Left`/`Right`, `Opt`, `Control`) normalize to DOM `KeyboardEvent.key` names, and `Alt`+alphanumeric chords also match `e.code` (`Key*`/`Digit*`) so macOS Option-composed characters still trigger while preserving modifier checks. A chord without Mod or Alt never fires while focus is in an input, a contenteditable editor or a `role="textbox"` widget, and a modifier the chord does not name makes it a different chord (Shift+K is not `k`), except Shift on a non-letter, which is how `?` is typed. |
| `data-cui-submit-on-enter` | On a `<form>`, Enter inside any child textarea submits the form, including textareas inserted or replaced later inside that form. Shift+Enter and an Enter that confirms an IME composition (`isComposing`, or keyCode 229, Safari's spelling) do not submit; other controls keep their own key behavior. The seven form helpers (`submit-on-enter`, `clear-on-esc`, `charcount-source`, `persist-storage`, `fill-input`, `tick-elapsed`, `disable-when-invalid`) demand-load on ordinary pages as well as widgets, at boot and after DOM insertion; no widget or manual module load is required. |
| `data-cui-clear-on-esc` | On an `<input>`/`<textarea>`, Escape clears the value. |
| `data-cui-autogrow` | On a `<textarea>`, height auto-grows with content. `ui.TextArea` stops at 60vh and scrolls from there. |
| `data-cui-charcount-source="<selector>"` | An element that displays the live character count of the input matched by this CSS selector (for example, `#message`, not the bare id `message`). |
| `data-hui-copy` | On the wrapper `framework/ui.CopyButton` renders (the button and its status span live inside it): marks a copy control. The `headless-copy` module's delegated click reader performs the clipboard write (`navigator.clipboard.writeText` on the target's text) — no clipboard mutation is promised without script, the target stays readable and selectable. |
| `data-hui-copy-target="<id>"` | On the same wrapper: the element ID of the copy source. A leading `#` is stripped at render. Scoped copy resolves IDs inside the root and uses local status feedback without starting the toast runtime. The copy is an `<input>` or `<textarea>`'s current `value`, exactly as typed (the click copies nothing from a native password field or a PasswordInput in either visibility state), a `<pre>`'s exact `textContent`, including indentation and trailing newlines, or the trimmed rendered text of other elements. |
| `data-hui-copy-copied` / `data-hui-copy-back` | The copied and idle label texts: on success (the `writeText` promise resolved, not the click) the module swaps `data-hui-copy-copied` into a `[data-hui-copy-label]` span inside the wrapper, when one exists, and back after ~1.2s — the same window `data-hui-copy-state="done"` sits on the wrapper. `framework/ui.CopyButton` renders no `data-hui-copy-label` span: it draws both labels and its sheet shows one at a time from `data-hui-copy-state`. The span is for a host's own copy button. |
| `data-hui-copy-sentence` / `data-hui-copy-name` / `data-hui-copy-status` | The announcement contract: on success the module writes the sentence (with `{{name}}` substituted from `data-hui-copy-name`) into the visually-hidden `role="status"` span carrying `data-hui-copy-status`, clear then frame, so screen-reader users hear "Copied" without focus loss. |
| `data-hui-copy-failed` | On the same wrapper (`framework/ui.CopyButton` renders it from the `ui.copy.failed` phrase): the sentence the module writes into the status span, `{{name}}` substituted, when the clipboard refuses the write (a declined permission) or has none (an insecure origin). A failed copy shows no copied label and fires no toast; it sets `data-hui-copy-state="failed"` on the wrapper for ~3s, which the kit's sheet draws in the danger colour with the `ui.copy.notCopied` label. |
| `data-hui-copy-failed-label` | On the same wrapper, optional: the short label the module swaps into a `[data-hui-copy-label]` span while the wrapper reads `failed`, and back to `data-hui-copy-back` after. `framework/ui.CopyButton` renders no label span and does not set it: it draws its failed label from the state. |
| `data-hui-copy-toast="<json>"` | On the button (or any element) inside a `data-hui-copy` wrapper: the module reads the first `[data-hui-copy-toast]` in the wrapper and, once the clipboard write resolves, hands `<json>` to the kernel's `_toastOrFallback`: `headless-feedback` renders it into the page's stack (the copy wrapper is among that module's markers too, so it is usually loaded already), and a page with no stack gets the kernel's `data-cui-toast-fallback` region. Use for "Copied to clipboard" notifications without per-button JS. |
| `data-cui-os` *(on `<html>`)* | Set by the runtime at boot to `"mac"` or `"other"` based on best-effort platform detection. Used by `framework/ui.ShortcutHint` to display platform-correct `Mod` (`⌘`/`Ctrl`) and `Alt` (`⌥`/`Alt`) glyphs purely in CSS (no per-component JS). Functional shortcut matching does not depend on this attribute. |
| `data-cui-visitor="<needs>"` *(on a `<script>`)* | On the visitor script of a [shared page](#shared-pages), and nowhere else. A space-separated list of what the page needs: `stream` asks for the visitor at once because a region takes pushes, and `no-widgets` answers the widget catalog request in the page, from `data-cui-visitor-widgets`, because the catalog is the same for everyone on every page. It is left out when a widget has `Routes`, `ListedFor`, `RequireAuthenticated` or `RequireSession`. Empty on a page that asks only when a request or a form needs it. |
| `data-cui-visitor-widgets="<catalog>"` *(on a `<script>`)* | Next to `no-widgets`: the JSON that `/__gofastr/widgets` would answer, `[]` when no widget is registered. A script tag without it, as the runtime adds when it navigates to a shared page, leaves the request to the server. |
| `data-cui-hydration-root` | The startup script from `widget.HydrationTagFor(id)` (or `widget.HydrationTagForLazy(id, mode)`) reads this container ID once. A missing or duplicate ID skips startup. |
| `data-cui-lazy="<mode>"` *(on a `<script>`)* | On the `/__gofastr/lazy.js` loader script emitted by `app.LazyJS(...)`, `widget.HydrationTagLazy(mode)`, or `widget.HydrationTagForLazy(id, mode)`. Declares the trigger mode (`interaction`, `hover`, `visible`, or `idle`); unknown values skip startup. |
| `data-cui-lazy-scripts="<urls>"` *(on a `<script>`)* | Next to `data-cui-lazy`: space-separated, same-origin `<base>/__gofastr/*.js` script URLs (where `<base>` matches the loader script's own `/__gofastr/lazy.js` prefix, e.g. empty on live hosts or the static `BasePath`) loaded in order when the trigger fires. Any URL outside that prefix, with `.`/`..` path segments, or on another origin is ignored fail-closed. |
| `data-cui-static` *(on `<html>`)* | Injected **only** by the static exporter (`framework/static.Builder`) onto `<html>`. When present, the runtime enters static mode: it fetches the dumped catalog file (`/__gofastr/widgets.json`) instead of the live session-gated endpoint, at boot and after every client-side navigation (which mounts and deep-links from that one catalog rather than asking `/__gofastr/widgets?page=`), and a `data-cui-rpc` click/submit surfaces a "Needs the Go server" notice (via the CSP-clean `#cui-nav-toast` mini toast) instead of firing a dead request, so a visitor who tries a server-backed demo learns why it's inert and how to run it locally. A `data-cui-poll` region and a widget's `.Poll` cadence start no timer, and `__gofastr.action.request` shows the same notice and resolves false without a request. `data-cui-open` is **not** gated; overlays resolve against the widget catalog + chrome HTML the exporter dumps as query-free files, so navigation surfaces (command palette, section-menu drawers) work. Client-only features (theme toggle, copy, signal mutations) are unaffected. Live pages never carry it, so every static-mode guard is a no-op in the normal server-backed app. |
| `data-hui-tree` / `data-hui-tree-toggle` | On a `framework/ui.Tree` (headless.Tree anatomy): the registered `headless-tree` module (framework/headless, `Requires("rpc")` for the lazy branches) owns the WAI-ARIA keyboard contract — the roving tabindex, arrows, Home/End, type-ahead (the same letter again moves to the next item starting with it), clicking non-linked branch rows (ignoring child `[role="group"]` gutters) and expand/collapse that drives the same toggle button a click drives, so any lazy-load `data-cui-rpc` on the toggle fires either way. Through `_moduleScanners['headless-tree']`, it also remembers per-`(tree.id, item.id)` expanded state in memory across SPA re-renders (keeping branches containing an `aria-selected="true"` descendant open, skipping empty lazy signal groups, and repairing roving `tabindex="0"` onto a visible row after restoration or lazy child replacement). |
| `data-cui-fill-input="<selector>"` / `data-cui-fill-text="<text>"` | A button that fills the selected input or textarea's value with the literal `fill-text` value, including an explicitly empty value; if `fill-text` is absent, it uses the button's trimmed text content. `data-value` is not read. The target receives an input event and focus. |
| `data-cui-disable-when-invalid` | On a submit button or image input: disabled while any field in its associated form reports `:invalid`. On a form, applies to all its submit controls, including image inputs and buttons with an omitted type. Fields and submitters associated via `form="<id>"` are included; input, change, reset and an inserted field or submitter resync validity. |
| `data-cui-persist-storage="<key>"` | The element's value persists across reloads in `localStorage`, stored namespaced as `gofastr.persist.` + `encodeURIComponent(<key>)` so an attribute-borne key can only ever touch that namespace. A value stored under the pre-namespace raw `<key>` is not read. |
| `data-cui-flash-on-update` / `data-cui-flash-duration-ms="<ms>"` | A signal-bound element flashes (CSS class `cui-flash`) for `<ms>` after each update (default 600). The built-in app.css styles the class: a `--color-primary` tint fading to the element's own background over `--duration-slow`, only under `prefers-reduced-motion: no-preference` (the runtime skips the class under `reduce`). |
| `data-cui-scroll-bottom-on-update` | A signal-bound scroll container auto-scrolls to the bottom on each update (chat / log views). |
| `data-cui-scroll-persist="<key>"` | A scrolling container whose `scrollTop` belongs to the history entry, like the window offset: the runtime stores it by `<key>` with that entry in its `sessionStorage` scroll store (`gofastr:scroll`, the newest 50 entries), together with the `[data-hui-toc]`/`[data-hui-rail]` anchor marked active. Saved on `scrollend`, `visibilitychange` (hidden), `pagehide` and when the entry is left, and restored synchronously at runtime boot (usually before first paint), after persistent disclosures so scroll height matches, only on a reload or a Back/Forward into that entry. A fresh load (a link, a typed URL, `location.assign`) starts a new entry with nothing stored, so a rail brings its current link into view and no stale TOC anchor is marked; a URL fragment marks its own anchor on any load. |
| `data-cui-tick-elapsed="<unix-ms>"` | Element's text updates every 200 ms with the elapsed interval since the given epoch: milliseconds below one second, tenths of a second below ten seconds, and whole seconds thereafter, using the reader's number locale. |
| `data-cui-rpc-body="<json>"` | Static JSON body for `data-cui-rpc` requests that don't come from a `<form>`. |
| `data-cui-rpc-after-done` | Internal marker: set by the runtime after a one-shot `after-text` / `after-disable` fires so re-clicks are idempotent. |
| `data-cui-deeplink="<k1=v1&k2=v2>"` | On a `data-cui-open` button: per-click overrides for the opened widget's declared `DeepLinkParams`. The runtime mirrors the pairs into the widget's signals on open AND pushes them onto the URL (alongside the widget's `DeepLinkKey=DeepLinkValue`) so refresh / share / back-button preserve the open modal AND its data. Used for row-level "Edit user 42" flows. |
| `data-hui-toast-id="<id>"` | Marks one item inside a toast stack. Items the module builds carry the id `NS.toast()` assigned (`t<n>`); a server-rendered row is given one on sight (`s<n>`) — the id is what arms its TTL timer and keys the timer registry (a Map, so an attribute-borne `__proto__` re-parents nothing). |
| `data-cui-toast-stack="<name>"` | Marks the container into which `__gofastr.toast()` appends items. The name matches the widget name passed to `preset.ToastStack`; `headless-feedback` scans both this and the `data-hui-toast-stack` spelling. `framework/uihost` mounts one named `uihost.DefaultToastStack` (`gofastr-toasts`) at boot when the app mounted none, so a header toast always has a region; the module mounts no container of its own and returns `null` without one, which hands the toast to the kernel's `data-cui-toast-fallback` region. A stack mounted in a widget (uihost's default, `preset.ToastStack`) rises with it: the module makes the `data-cui-widget` root a manual popover while the stack holds a row, so toasts show above whatever is already in the top layer, raises it again when a new row joins (a popover opened since does not cover the new toast; focus inside the stack stays put), and closes it once the last row leaves; a row a signal swap inserts inside a stack counts as joining it. A stack a layout places itself stays put. A toast raised while a modal is open (a `<dialog>` matching `:modal`, a widget modal; a fullscreen element leaves the page live and holds nothing) or while the stack is inert is held, its id still returned, and joins the stack once no modal is open and the stack is no longer inert, whichever clears last. |
| `data-hui-toast-template` | On the inert `<template>` `preset.ToastSlotHTML` renders inside the stack: the row `headless-feedback` clones for a runtime toast. The kit registers it under `preset.ToastTemplate` (`registry.RegisterTemplate`), rendered by `headless.ToastTemplate`; the template carries `data-hui-toast-glyph-<tone>` (the icon text), `data-hui-toast-variant-<tone>` (the class the root gains), and the stack's words as fallbacks (`data-hui-toast-dismiss-label`, `data-hui-toast-tone-<tone>`). The tones are info, success, warning and danger; a toast with `variant: 'error'` (the kernel's own failure toasts) is drawn and announced as danger. Variants beyond the tones (`ToastTemplateProps.Variants`: `framework/ui` lists neutral and every `RegisterStatusVariant` name) ride `data-hui-toast-variants`, a JSON map of `{"<name>": {"class": "…", "glyph": "…"}}`: a row of that variant wears its class and glyph, is polite, and says no tone word. A variant the template does not list gets no variant class, no glyph and no tone word. Inside, the row is hooks: `data-hui-toast-item` (the stack row), `data-hui-toast` (the root), `data-hui-toast-tone`, `-icon`, `-title`, `-body` (filled, or removed when empty), `data-hui-toast-action` (a button, `hidden` until a toast's `action: {label, attrs}` fills it, removed otherwise) and `data-hui-toast-dismiss`. No template on the page: the module builds the same row bare. |
| `data-hui-notification-bell` / `data-hui-notification-label` / `data-hui-notification-count-fmt` | The notification anchor's accessible name is its required label followed by the localized unread-count sentence. `headless-bell` watches the bound `data-hui-notification-count` badge and rebuilds the same name on changes. The label travels separately from the sentence format; `{{n}}` is substituted only in the count sentence, never in the caller's label. |
| `data-hui-toast-leaving` | Written by `headless-feedback` on a toast item the moment it is dismissed; the kit's `ui-toast-stack` sheet animates the row out on it and the module removes the row when the animation ends. A focused row returns focus at dismissal, before an action RPC can disable its button: next available row control, previous row, then the last connected external control. Removal and capacity eviction use the same recovery only while focus remains inside the row; they never steal focus moved elsewhere. A leaving row cannot rearm its TTL. |
| `data-hui-toast-ttl-ms="<n>"` | On a toast item: auto-dismiss after `n` milliseconds, armed by `headless-feedback` for module-built and server-rendered rows alike. The timer runs only while the item is neither hovered nor holding focus: the pointer leaving while focus is still inside keeps it paused, and an item holds one timer at most. Leaving both resumes from where it stopped. Omit (or 0) for persistent toasts that require explicit dismissal. |
| `data-hui-toast-dismiss` | Click target inside a module-built toast item that triggers dismiss. A server row's dismiss is a link with its Island — the kernel owns that click — and pairs with the module's CSS-driven fade-out animation. |
| `data-cui-embed-state` *(on the embed root)* | Lifecycle of an embedded surface. The server writes `loading` into the shell HTML; the `boot-embed` fragment writes every later value, and ships **only** in the `embed` bundle served at `/__gofastr/embed-runtime.js`. `ready` once the handshake completed and the surface's server-rendered content was injected. `error` when there is no parent to hand over a nonce, no token arrived within 15s, the exchange was refused, or the content fetch failed. `expired` when the grant's absolute lifetime ran out and refresh could not renew it. Nothing in the runtime branches on it; it exists so tests can see the frame's state. The host page is cross-origin and can neither read nor style inside the frame. See `framework/docs/content/embed.md`. |
| `data-cui-toast-fallback` | Marks the degraded inline container core injects when the `headless-feedback` module fails to load (transient 5xx, network hiccup). Used by `__gofastr._fallbackToast(cfg)` so an X-Gofastr-Toast payload still reaches the user even when the full module is unavailable. Unstyled-but-visible; no TTL, no animation. |
| `data-cui-toast="<json>"` | On a clickable element: clicking fires a toast with the given config (variant/title/body/ttl/stack). The runtime's global click delegator parses + dispatches via `__gofastr.toast()`. |
| `data-hui-menu="<id>"` | Marks a `<details data-hui-disclosure>` as a `framework/ui.Menu` dropdown (the headless menu anatomy, bound by the registered `headless-menu` module) — at the top level and on nested submenu rows alike (`MenuItem.Children` renders a nested `<details data-hui-menu>` whose `<summary role="menuitem">` carries `aria-haspopup="menu"`). The module focuses the first `[role=menuitem]`/`[role=menuitemradio]`/`[role=menuitemcheckbox]` when the disclosure opens; arrow keys / Home / End / type-ahead navigate within the item's own panel (the same letter typed again moves to the next row starting with it) (a submenu's rows never leak into the parent's rotation); Escape closes one level and returns focus to its controller. Choosing a `[role=menuitem]` row that is not a submenu parent closes the whole chain and returns focus to the trigger, in the capture phase, so a confirm dialog the row opens restores focus there; radio and checkbox rows keep the menu open. The base disclosure behaviours (aria-expanded mirror, close-on-navigate) are `headless-disclosure`'s, which `headless-menu` requires. |
| `data-hui-menu-radio="<group>"` | Emitted by `framework/ui.Menu` on a `role="menuitemradio"` row: `MenuItem.Radio` names the group, `MenuItem.Checked` the initial `aria-checked` state. On activation (click / Enter / Space) the menu module arbitrates the group client-side — the activated row goes `aria-checked="true"`, every same-group sibling anywhere in the same menu — submenus included; a group split across a submenu boundary stays one group — goes `false` (the same mutex pattern the headless package's tabs use). |
| `data-hui-menu-panel` | Emitted by `framework/ui.Menu` on the `role="menu"` panel `<div>`. No runtime or CSS consumer today (the menu module scopes by `data-hui-menu` + the panel part); emit-only structural marker. |
| `data-hui-menu-lazy` | Emitted by `framework/ui.Menu` when `MenuConfig.LazyPanel` is set: the panel's rows ship inside this inert `<template>` as the panel div's only child, so closed-menu row text, labels, and roles are invisible to live-DOM queries (host Playwright `getByText`/`getByLabel` contracts) until first open; the rows are still in the HTML source, so nothing is hidden from a crawler that parses the response. The panel `<div>` itself always renders, so `aria-controls` still resolves while closed. |
| `data-hui-menu-trigger="<menu-id>"` | Emitted by `framework/ui.Menu` when `MenuConfig.TriggerElement` is set: the presentation wrapper (`role="presentation"`, `display: contents`) holding the caller's own button/anchor, beside the summary-less `<details data-hui-menu="<menu-id>" data-hui-disclosure>` that carries the panel. An interactive element inside `<summary>` is axe `nested-interactive` (SERIOUS), so a caller-owned trigger must not route through `TriggerHTML`. The value pairs the wrapper with the details it names so the module can wire `aria-expanded`/`aria-controls` onto the caller's trigger. |
| `data-cui-match-prefix` | On an `<a>` link, inside a `<nav>` landmark or not: opts the link into prefix-matching for active-route highlighting AND hands the link's current-state to the `activelink` module. The prefix is the attribute's value when non-empty (`ui.Sidebar` writes its `MatchPath` there, which can differ from the href) and the link's href when the value is empty or `true`, so `data-cui-match-prefix="true"` reads as the bare attribute. The runtime tags it `aria-current="page"` + `.active` when the current path equals the href, or equals or continues the prefix at a segment boundary: `/docs` and `/docs/` both light up on `/docs` and `/docs/getting-started`, and neither matches `/docs-old`. A server-rendered first-paint mark on such a link is activelink-owned too: the sweep clears it when the route moves elsewhere (without the handover a stale SSR `aria-current` survived beside the new mark — two lit entries). Links with neither the handover attribute nor the module's own `.active` class (pagination, server breadcrumbs, hand-set state) keep owning their attributes. Without this attribute the runtime does exact-href matching only, and sets/clears only what it stamped. Root `/` is never a prefix match. |
| `data-cui-activelink` | On an `<a>` link, inside a `<nav>` landmark or not: hands the link's current-state to the `activelink` module without changing how it matches (exact href unless `data-cui-match-prefix` is present too). `headless.Sidebar` marks every leaf with it, so the `aria-current="page"` the server settled for first paint is the module's to clear after a client navigation. The module loads idle, so a navigation can land before it ever stamped `.active` on the old link; without the handover the stale first-paint mark survived beside the fresh one, two lit entries. On a document that has not navigated client-side, the load-time sweep stamps matches and leaves these marks alone (so `Active` on an ordinary screen link at `/orders?page=2` or on a detail page keeps its mark), except inside a query-defined tab strip (where the nav also links that path with a query) or a `SectionMenu` deduplicating multiple matches, where competing or non-matching query-less tab marks for the current path are cleared so at most one current link survives. Links with neither handover attribute nor the module's `.active` class keep owning their attributes. |
| `data-cui-activelink-skip` | On a `<nav> <a>` link: opts OUT of active-route highlighting entirely. The `activelink` runtime module neither sets nor clears `aria-current` or `.active` on it, at load or after SPA navigation. The escape hatch for a link whose current-state is owned by something else: a hand-set attribute (`aria-current="location"` on an in-page anchor), app JS, a signal binding. Same hands-off treatment as href-less links. |
| `data-cui-popover-anchor` | On a `data-cui-open` trigger button: opt the opened widget into trigger-anchored positioning. The value is the preferred side: `"top"`, `"bottom"`, `"left"`, `"right"`, or empty / `"auto"` (= bottom-first, then top, right, left). The runtime measures both rects after open and applies inline `position: fixed; top; left` so the popover sits next to the trigger. The popover stays unseen until it is placed, and a second click on the same trigger closes it. It tries the preferred side first, then bottom → top → right → left (skipping duplicates), taking the first side that fits its viewport axis with an 8px margin. It clamps the final coordinates into the viewport when no side fits. Re-runs on `window.resize` AND `window.scroll` (capture, rAF-throttled) so the popover tracks the trigger when the page scrolls. Distinct from `preset.Modal`'s deep-link affordances; popovers are click-driven and don't deep-link. The widget root is a manual popover while open, so it renders in the top layer above menus, toasts, tooltips and non-modal dialogs already open; it leaves the top layer when it closes, and a root that a page swap re-attaches or a closing dialog hands back to `<body>` rises again. Placement stays in script, because the arrow needs the side the popover took. A trigger inside an open auto popover (a phone sheet) holds the popover inside it, so a click in the popover leaves the sheet open, and the popover closes with the sheet and goes back to `<body>`; the screen cache leaves it out of the page it saves, and after a navigation a trigger that is not an open popover's anchor loses its open marks (`is-popover-trigger-active`, `data-cui-popover-trigger`); a trigger the navigation kept on the page keeps its open popover and its marks. A modal dialog nearer the trigger keeps the popover inside the dialog. After a client navigation an anchored popover whose trigger left the page closes. While open, the popover is hidden while its trigger is scrolled out of view or clipped by a box that scrolls, and shown again when the trigger comes back, except while it holds focus, so focus is never dropped: the check runs once focus has settled, so a window switch keeps it drawn, and it hides once focus has moved outside. The runtime gives an anchored root `tabindex="-1"` (kept after it closes), so a click on the popover's text focuses the root rather than `<body>`; it is never a Tab stop, and a screen reader may announce the popover on that click. Hidden, it still closes on Escape or a click outside. A trigger removed from the page closes it at once. |
| `data-hui-system-dismiss` | On the × button inside a `framework/ui.Banner` (the `headless.SystemBanner` contract): the headless module's delegated click sets `hidden` on the nearest `[data-hui-system]` ancestor and remembers its `data-hui-system-id` for the session when present, so dismissal survives partial-island swaps. The offline banner carries none — its ending is the reconnect. |
| `data-hui-rail` | Marks a scroll-spy rail nav (`framework/ui.AnchoredRail` renders `headless.Rail`'s anatomy; bound by the registered `headless-rail` module, which owns the shared observer used by the TOC too). The module IntersectionObserves the anchored targets inside the configured region and tags the link whose target is in the active band `aria-current="true"` + `.is-active`. The `activelink` module leaves these links alone (the rail owns their current-state; its links carry `.is-active`, never activelink's `.active`). |
| `data-hui-rail-observe="<selector>"` / `data-hui-rail-target="<selector>"` | On the rail root: the selector for the observed content region (whose scroll position picks the active link) and, optionally, ADDITIONAL target elements when sections aren't headings (default `h2[id], h3[id], h4[id]`, e.g. `section[id]`). Only anchors whose `href="#id"` resolves to an element inside the observed region participate. Unrendered targets (`hidden`, `display:none`, or closed-details content, even when it has rectangles) are skipped in initial selection, in view, and when retaining the last section scrolled past. If every target is hidden at startup, no link is marked. When an island or navigation swap replaces the region, its targets or the rail's links, the module re-resolves them on the next arrival instead of watching detached nodes. |
| `data-hui-action` / `data-hui-action-endpoint` / `data-hui-action-method` | On an action button (the headless action contract, bound through the kernel's `action` primitive): the click flips the button between idle and done, dispatches a fetch to endpoint+method (default POST), rolls back on non-2xx, and mirrors `data-state` (`idle`/`pending`/`committed`/`error`) plus `aria-pressed` for toggles. A toggle is an APG toggle button: the server renders its idle label as its `aria-label` (unless the caller set one), so the name never changes and `aria-pressed` alone says it is on; only the visible label flips. Used by `framework/ui.OptimisticAction` for "Save / Saved!" patterns without per-button JS. |
| `data-hui-action-untoggle` / `data-hui-action-group` | The ToggleAction halves of the same contract (`framework/ui.ToggleAction`, `framework/ui/toggleaction.go`): `untoggle` is present only when the button may revert — its value is the endpoint a second click hits (same method), empty for a local flip with no request of its own; `group` joins buttons into a client-side mutex — committing any button with the same key optimistically reverts the previously-committed sibling (no extra RPC; the server stays the source of truth and a later navigation refreshes from server state), with a three-state re-entry guard so rapid clicks can't race. |
| `data-hui-action-idle` / `data-hui-action-done` | Markers on the two label spans inside an action button. The runtime shows/hides them as the button transitions between idle and committed states. SSR ships the initial visible state. |
| `data-hui-reveal` / `data-hui-reveal-hide` / `data-hui-reveal-hide-label` | On a `headless.Password` reveal button (`framework/ui.PasswordInput`), inside the `data-hui-affix` shell: a click retypes the shell's `data-hui-affix-input` between `password` and `text`, swaps the button's visible word (`Strings.RevealShow` ↔ `Strings.RevealHide`, "Show" ↔ "Hide") and `aria-label` (`Strings.ShowPassword` ↔ `Strings.HidePassword`, "Show password" ↔ "Hide password") without `aria-pressed`, and focuses the input with its caret at the end. |
| `data-hui-action-failed` / `data-hui-action-status` | The rollback's voice: the failure sentence travels on the root (`data-hui-action-failed`, from the component's Strings) and the polite `role="status"` span carrying `data-hui-action-status` inside the button is where the module announces it — clear then frame, so a repeated sentence is heard again. |
| `data-cui-push` | Explicit subscription to background updates on the shared SSE bus. Add to a pushed `data-island` slot; a bare island identity is RPC-only. It neither opens SSE nor receives swaps when another subscriber opens the stream. `Island.WithPush()` emits the marker. The stream closes when the final subscriber and offline banner leave, and reopens after navigation or deferred insertion. |
| `data-cui-live-ch="<address> ..."` | The channel addresses an element follows, space separated, as framework/live renders them on a live region and a Feed's template. Loads the `live` behaviour (`core-ui/live`; it requires `sse`), and once `live` can name what the stream joins, the SSE stream opens with `j`, the base64url JSON array of every address the page follows in document order, each once, at most 64 whose encoding fits 4 KiB; the rest are skipped with a console warning. The stream's ready frame lists what the server denied or skipped. A `live` frame's batch bumps addresses: every region that follows a bumped address is re-read, unless it carries `data-cui-live-rt` and the bump names other records. A clear frame empties everything that follows the address at once, a dirty form included, and an answer in flight when it came applies nothing there. A recheck frame re-reads everything and, when some address was refused, joins again on a new stream. A page that comes to follow a new address opens a second stream beside the open one after 25 ms and retires the old one at the new one's first frame; a set that only shrank waits 2 s. Every same-origin write sends the page's addresses in `X-Gofastr-Live-Want`, and the `X-Gofastr-Live-Changes` answer applies before the stream's frame for the same commit, which is then skipped (1024 commit ids, 60 s). |
| `data-cui-live="<descriptor>"` | A live region, as framework/live renders one: the value is the signed descriptor the server issued. Loads the `live-region` behaviour (`core-ui/live`; it requires `live`). When a bump reaches one of the addresses in its `data-cui-live-ch`, `live` sends it, by index, in the next `POST /__gofastr/live` sync; a ready frame, an id gap, a reset or a recheck sends every region. One sync is in flight at a time, and the next waits as long after it as it took, at most 100 ms; `live` sends regions only once `live-region` has loaded, and a sync with nothing to read is not posted. `live-region` swaps in the HTML the sync answers when its tag moved, keeping open `<details>`, scroll offsets and focus, found again by id, by the control it drives (`aria-controls`), by its sortable row's `data-hui-sort-key` (that row's grip when the grip had it), or as a write trigger by the mutation, field, record and value it writes. A region holding a focused control, a changed text input, a dirty form, an open menu, or a sortable list (an empty one included) while a drag is under way waits and takes its update when the edit ends: a focus change, a key release, a pointer drag ending or losing its capture, a closed menu or a form result lets it in. While it waits, its syncs send the waiting content's tag, so a change back to what it shows still answers. An answer applies only to the region elements its sync sent. A sync body stays under 60 KiB: regions that do not fit beside the records wait for the next sync, and one too big to fit alone stays as rendered. A sync answered 413 anyway is sent again with half as many regions; a region the server refuses alone stays as rendered and syncs again the next time a bump reaches it. A region the server answers as gone (its join denied, or it refused the descriptor or the render) is emptied at once and keeps its element. Regions, fields and feeds a swap brings count as read when its sync went out: one that a later bump or clear reaches is read again after the swap, the others are not. |
| `data-cui-live-tag="<tag>"` | On a live region: the tag of the content it shows. Sent with the region in each sync; the `live` behaviour rewrites it after a swap. |
| `data-cui-live-rt="<tag>"` | On a live region rendered with `ForRecord`, or a live field: the opaque tag of the one record it shows. A bump that names record tags re-reads it only when one of them is its tag; a bump that names none re-reads it. |
| `data-cui-live-say="<words>"` | On an element inside a region: when a swap changes these words, the `live-region` behaviour speaks the new ones through the page's announcer. The first render says nothing. |
| `data-cui-live-held` | On a hidden element inside a region: shown, with the words the new content has for it, while an edit in the region keeps that content waiting, and gone with the swap that brings it in. |
| `data-cui-live-lost` | On a hidden element outside the regions: the `live` behaviour shows it while every address the page follows is denied, and hides it once one is granted again. |
| `data-cui-live-stale` | The `live` behaviour writes this attribute on a region while its address appears in a stale frame or its last sync failed. It never reads the attribute. A fresh frame, a clear of the address or a new stream ends the first cause. A sync answer the page applies or a clear that empties the region ends the second. A region added while its address is stale carries the attribute at once. `window.__gofastr.liveStatus` (`{stale, addresses, syncFailing}`, updated in place) keeps `syncFailing` set while any region, channel value or record on the page has a failed sync outstanding, including a refusal the page does not retry. A discarded answer cannot settle a failure. `gofastr:live-status` fires on `document` when the addresses or `syncFailing` change. The app chooses how to show or announce the change. |
| `data-cui-live-feed="<json>"` | On the inert `<template>` `live.Feed` renders: `{a, k, s, v, o}`, the channel address, the key of its value (empty for the bump counter), the store slice it fills, and the viewer's revision and object. Loads the `live-value` behaviour, which requires `live`. The module sets the slice as untrusted text. The core runtime also reads every such template at boot and before each navigation's seed merge, and one an outlet fill, a deferred part or a live region's update brings before any value that came with it, so an html-mode binding of the slice, or of a computed over it, shows text whichever path set the value. A patch in a bump applies only on top of the revision it was made from; any other one, a lost frame or a reconnect reads the value again in the next sync, and a snapshot older than what the page holds never applies. A patch with a `__proto__`, `constructor` or `prototype` key, or nested past 16, is refused and the value read again. A bare bump counts on the bump counter. A clear, or the sync listing the address as denied, sets the slice to null. |
| `data-cui-live-field="<entity>.<column>"` | One record field, as framework/live renders one, with `data-cui-live-id`, `data-cui-live-version` and `data-cui-live-rt`. Loads the `live-field` behaviour, which requires `live`. The module holds each field's confirmed HTML and version, sends a record in the next sync when a bump names its tag or names none, and paints a newer value through the signal store: the element's own `data-cui-signal`, else one the module stamps (`live:<entity>#<id>.<column>`, `html` mode). Shows `data-state="pending"` and `aria-busy="true"` while a write to it is pending and `data-state="error"` after one fails. A record the sync reports lost takes its field elements off the page. A sync holds at most 256 records per entity, 1024 in all and 30 KiB of them; the rest wait for the next sync. A sync with no region in it answered 413 is sent again with records in half the bytes. A page of fields that follows no channel opens no stream; its fields move through their own writes' answers. |
| `data-cui-live-id="<id>"` | The record id on a live field or write trigger. |
| `data-cui-live-version="<version>"` | The record version a live field shows (the module rewrites it as values arrive), or the base version a write trigger carries for a record no field on the page shows. `v` or `w` and digits (`v17`, an `updated_at`; `w4`, a version column) order as numbers against a version of the same prefix. Any other pair, such as framework/live's `h` content hash or a `v` against a `w`, has no order: one the server sends that differs is applied, and an element the page renders with a different one is painted over with the confirmed value while the next sync asks the server. A trigger's unordered version is used only for a record the page knows nothing of. |
| `data-cui-live-m="<mutation>"` | A write trigger, as framework/live renders one for a field's option: a click posts `{e, id, field, value, v, fs}` to `/__gofastr/live/m/<mutation>` with an `Idempotency-Key` and shows the prediction at once. Loads the `live-write` behaviour, which requires `live`; a click before it loads is retained. Per field one write is in flight and one waits, a newer click replacing the waiting one; per record one request is in flight. A write's answer moves the field to its version when that is newer or the same, never older; a rejection shows the next pending or confirmed value, and a client navigation drops the writes not yet sent and marks them `data-state="error"`. An ack's `v` is the write's own version and `cur` the record as it reads after; a `cur`, or a version a sync brought while the write was in flight, past the write's own is another session's change, so a waiting write keeps the version it was clicked on. A write clicked while another is in flight is based on the version the page shows, not one a sync brought behind the first write's prediction. A write with no answer, a 5xx, an ack without `cur` or without its own `v`, or an ack at an unordered version while a sync was in flight syncs the records again; a `cur` that comes without `v` still shows at once. A failed write shows as an error toast through the kernel's `_toastOrFallback`, which is announced; on a page without it the failure is read out in the polite `#cui-live-status` region (`role="status"`, visually hidden). Either way the text is the server's `error`, else `live.write_failed` or `live.write_conflict`. The trigger carries `data-state` and `aria-busy` like the field; it stays pending while another write from it waits, and a success clears the error on the field's other triggers. |
| `data-cui-live-set="<entity>.<column>"` | On a write trigger: the field it writes. |
| `data-cui-live-value="<value>"` | On a write trigger: the value it writes. |
| `data-cui-live-html="<html>"` | On a write trigger: the server-rendered HTML the field shows while the write is pending. |
| `data-hui-system` / `data-hui-system-offline` | On a NetworkRetryBanner — the offline SystemBanner: the banner ships hidden and the headless module shows it when the framework reports the connection lost with a retry scheduled (reading `window.__gofastr.sseStatus`; the failure-count and SSE-silence triggers retired with the old module) and hides it on reconnect. A banner arriving during an outage reads the mirrored state on arm instead of waiting for the next event. |
| `data-hui-network-retry` | On the banner's retry anchor (a real link to the health endpoint — no script reloads through it): with script, `headless-feedback` fetches the endpoint in place, marking the anchor `aria-busy="true"` and the banner root `data-state="checking"` until the probe settles (a click meanwhile is a no-op); a 2xx reports recovery and hides every mounted offline banner, a failed probe leaves it shown. `window.__gofastr.networkStatus.reportFailure()/reportRecovery()` drive the same banners from app-level connection signals. |
| `data-hui-system-id="<id>"` | The message's identity on a SystemBanner (from `BannerConfig.DismissID`, else `ID`, else a name `framework/ui.Banner` derives from the message, the same on every render): a dismissal is remembered for the session under it — `sessionStorage` (`hui.system.dismissed`) plus the cookie `gofastr.banner-dismiss.<encodeURIComponent(id)>` the module writes, component-encoded at the storage boundary so a DOM-sourced id can never contribute cookie delimiters. `framework/ui.Banner` reads the same cookie, by that encoded name, to skip rendering a dismissed banner server-side; for the usual letters-and-digits ids the cookie name is the id verbatim. Use for "deprecation notice — got it" banners. The dismissed set never applies to the offline banner. |
| `data-hui-slider-output` | On the `<output>` of a `framework/ui.Slider` with `ShowValue`: the `headless-controls` module writes the input's live value into it as the thumb moves (a real form output, `for`-associated, whose SSR text is the true value), and the same words into the input's `aria-valuetext`, which the server renders only beside an output. Auto-emitted when `SliderConfig.ShowValue` is true; a slider without an output renders no hook at all. |
| `data-hui-number-input-decrement` / `data-hui-number-input-increment` | On the −/+ buttons of a `framework/ui.NumberInput`: clicking steps the linked `<input type="number">` through the browser's `stepUp`/`stepDown`, so the value lands inside the bounds its own `min`/`max`/`step` declare and on the step base (`min=1 step=5` walks 1, 6, 11) — the declared bounds are the server's, never repaired client-side — then dispatches an `input` + `change` event after writing the new value so form-RPC pipelines see the change. |
| `data-hui-number-input-for="<input-id>"` | On a `data-hui-number-input-decrement`/`-increment` button: the id of the `<input type="number">` it controls. The module looks for it among the button's siblings in the control's row, so two forms whose fields share the default id (the name) each step their own input, and an island swap that replaces the row rebinds on arrival. The label's `for` still resolves page-wide: set `ID` when one page draws the field twice. |
| `data-hui-multiselect` / `data-hui-multiselect-chips` / `data-hui-multiselect-placeholder="<text>"` / `data-hui-multiselect-remove-label="<fmt>"` / `data-hui-multiselect-remove="<input-id>"` | On a `framework/ui.MultiSelect` (headless.MultiSelect anatomy; the disclosure itself is `data-hui-disclosure`'s): the registered `headless-multiselect` module (framework/headless, `Requires("headless-disclosure")`) rebuilds the chips strip from the checkboxes' own state after every change, names each chip's × from the remove-label format (`{{label}}` substituted), unchecks the checkbox a × names inside that ×'s own multiselect (option ids derive from the instance id, which defaults to the field name, so two multiselects for one field share them), and closes the disclosure on click-outside. Removing a chip moves focus to the next chip, else the previous one, else the disclosure summary, so keyboard focus never drops to `<body>`. The placeholder is the sheet's `:empty::before` content. The submit contract is the plain form: every checkbox shares the field name, no script needed. |
| `data-hui-datepicker` / `-input="single\|start\|end"` / `-calendar` / `-nav="prev-year\|prev-month\|next-month\|next-year"` / `-caption` / `-grid="<month reference>"` / `-calendar-id` / `-month-span` / `data-hui-date="<YYYY-MM-DD>"` / `-range="start\|end\|inside"` / `-range-mode` / `-status` / `-chosen` / `-choose-end` / `-ranged` | On a `framework/ui.DatePicker` (headless.DatePicker anatomy): the registered `headless-datepicker` module (framework/headless) writes a clicked day into the native `<input type=date>` (a range's first pick is the start, the second the end, a pick before the start restarts it), dispatching `input` and `change`, and keeps `aria-selected` and the range place on each cell in step with whatever the inputs hold, a typed date included. It owns the date-grid keyboard (arrows a day or a week, mirrored when the computed direction is rtl; Home/End the row's ends; PageUp/PageDown a month, with Shift a year) with one day in the tab order; a move past the shown month clicks the matching nav anchor, whose `data-cui-rpc` GET the kernel fetches and swaps into the calendar (`data-cui-signal` mode html, no push-state), and when the swap lands the module focuses the day the key named or the anchor that was clicked and says the new caption in the status region. The pick sentences travel on the root (`-chosen`, `-choose-end`, `-ranged`, `{{date}}`/`{{start}}`/`{{end}}` filled at say-time). Each day button carries `aria-pressed` mirroring its cell's selection, so the element focus lands on says it; a range's grid is `aria-multiselectable`. Keys pressed during a keyboard month change replay against the calendar that arrives; a reader whose focus left the calendar keeps it; the module listens on the calendar's signal slot, so a failed month (the anchor's `data-cui-rpc-error-toast` says it) ends the wait at once, and the next key after five seconds retries an unanswered request before replaying the queue. A day or nav anchor clicked while the module is cold is replayed once it registers. The server holds the shown month between Min's and Max's months, and an anchor that would not move is disabled. Without script the inputs submit and the nav anchors are plain links. The grid carries an ISO month reference in `YYYY-MM` or `YYYY-MM-DD` and the server's calendar ID. The grid and each enabled link carry three slash-separated ISO dates in `data-hui-datepicker-month-span`. They give the calendar month start, first rendered day, and last rendered day. Page keys keep the calendar day when possible and clamp it to the destination's rendered span. |
| `data-cui-dropdown` | On a dropdown trigger button. The `dropdown` runtime module toggles `aria-expanded` and shows/hides the paired panel on click. Opening a nested dropdown keeps its ancestors open and closes unrelated open dropdowns and sibling branches. Outside-click and SPA navigation close all dropdowns. Escape defers to modals, then closes the innermost focused (or topmost) dropdown and returns panel focus to its trigger. |
| `data-cui-dropdown-wrap` | On the wrapper around a `data-cui-dropdown` trigger + `data-cui-dropdown-panel`. Scopes open/close to one dropdown instance; the runtime sets/clears `data-cui-dropdown-open` on it to track state. |
| `data-cui-dropdown-panel` | On the floating panel sibling of a `data-cui-dropdown` trigger. The runtime toggles its `hidden` attribute as the dropdown opens/closes. |
| `data-cui-dropdown-open` | Runtime-written marker on a `data-cui-dropdown-wrap` while its dropdown is open. CSS keys the open state off it; the runtime uses it to find and close open dropdowns. |
| `data-cui-animate-signal="<name>"` | On an element wired by the `animate` runtime module: names the signal to watch. When the signal becomes truthy the runtime adds `data-cui-animate-class`; falsy removes it. Initial state is applied on wire. |
| `data-cui-animate-class="<class>"` | The CSS class the `animate` module toggles on the element as its `data-cui-animate-signal` value flips between truthy and falsy. |
| `data-cui-reveal="<type>"` | Marks an element for the `reveal` runtime module's scroll-into-view animation. The element gets `cui-hidden` immediately; when it enters the viewport the runtime swaps in `cui-revealed` + `cui-reveal-<type>` (e.g. `data-cui-reveal="fade-up"` → `cui-reveal-fade-up`). One-shot. An element already visible at first paint stays visible. `interactive.Reveal` loads the registered `cui-reveal` sheet through `data-cui-comp`, or through `data-cui-scope` when the element already has a component marker. If both markers are occupied, it animates a surrounding `div`. |
| `data-fui-dropzone-preview` | On a `<input type="file">` inside a `framework/ui.FileDropzone`: opt the input into image-preview rendering. After each `change`, the `filedropzone` module (framework/ui's own) delegates to `headless-upload-preview` to render CSP-safe `FileReader.readAsDataURL()` previews (compatible with GoFastr's default `img-src 'self' data:` CSP), track `img.decode()` via `data-state="loading\|ready"`, and mount `<img>` tags into `[data-fui-dropzone-preview-for="<input-id>"]` (supporting `data-fui-dropzone-preview-mode="strip\|avatar\|cover"` and `data-fui-dropzone-preview-current` restore); the drop itself, queue, validation, and announcements are the headless modules' `data-hui-drop*` hooks. |
| `data-fui-dropzone-preview-for="<input-id>"` | On the previews container element: links it to the input it should display previews for, optionally paired with `data-fui-dropzone-preview-mode` and `data-fui-dropzone-preview-current`. |
| `data-hui-range-slider-low` / `data-hui-range-slider-high` / `data-hui-range-slider-top` | On the two `<input type="range">` thumbs of a `framework/ui.RangeSlider` pair: the `headless-controls` module cross-clamps a drag that would cross the pair (the moved thumb yields) on every input event and toggles runtime-written `data-hui-range-slider-top` on the low thumb when both thumbs meet in the upper half so the stylesheet raises it above high (keeping thumbs stacked at `Max` draggable back left on touch/pointer). The pair submits as `Name-min` / `Name-max`, each thumb named from the group label. |
| `data-hui-range-slider-output` | On the `<output>` of a RangeSlider with `ShowValue=true`: the sentence SHAPE travels in the attribute (a phrase with `{{low}}` and `{{high}}` tokens), and the module re-formats the live `low – high` through it as the user drags — so a translated page keeps its own words live. The SSR text is the true pair. |
| `data-hui-tag-input="<form-field-name>"` | On the root of a `framework/ui.TagInput`: carries the form-field name the module gives each chip's hidden `<input>` (the standard repeated-key pattern — what a reader sees removed is what a submit stops carrying). Enter or comma commits the draft. Pasting comma-separated tags commits each one. Commas wait for text composition to finish. Blur commits a half-typed tag, Backspace-on-empty removes the last chip, and `data-hui-tag-input-maxlength` caps a committed tag's length in code points (an emoji counts once), applied before the duplicate check so a truncated tag cannot slip past it. |
| `data-hui-tag-input-field` / `data-hui-tag-input-list` / `data-hui-tag-input-add` | The text `<input>` (where the module listens and where it returns focus after a removal, so keyboard / screen-reader users stay in the field instead of dropping to `<body>`), the chip list it appends into, and the Add button that commits the draft. |
| `data-hui-tag-input-remove` / `data-hui-tag-input-remove-label` / `data-hui-tag-input-added` / `data-hui-tag-input-removed` / `data-hui-tag-input-status` | The removal and announcement contract: each chip (the list item holding the tag, its × button and its hidden input) carries `data-hui-tag-input-remove`, and the chip and its × take their accessible name from `-remove-label` (`{{label}}` the tag); the module says "<tag> added"/"<tag> removed" (`{{name}}` the tag; a removal names the chip's hidden value) through the sentences on the visually-hidden live region carrying `data-hui-tag-input-status`. |
| `data-hui-counter-value="<n>"` | On a stepping `headless.Counter` root (not a `Display` figure, not `Seeded`): the value the counter shows, in plain digits. `data-cui-signal-inc` steps the value the signal store holds, not the markup, so a counter no page seed covers would step from 0 while it shows its value. The `headless-controls` module (this hook is one of its markers) hands the store the value when the counter arrives: page load, an island swap, a navigation. Fresh markup is the number on screen, so it wins over a count the reader stepped on the markup it replaced; a rescan of the same markup (the pass a navigation that kept it runs) is not an arrival and changes nothing. `framework/ui.Counter` sets `Seeded`, so the page's `store.Slice` seed (the signals block and every partial) stays the only one. Until the module has loaded, a + steps an unseeded signal from 0. |
| `data-hui-counter-animate` | On a `framework/ui.AnimatedCounter` (the signal-bound counter's root): the `headless-controls` module queues an arrival walk with `requestAnimationFrame`, from `data-hui-counter-from` to `data-hui-counter-to` over `data-hui-counter-ms`, each frame written in the page's language. A live signal value that differs from the arrival target stops the walk, even before its first frame or when it matches the last painted number; the animation never owns the signal. A counter animates once, so a rescan never walks the number again. The SSR text is the true count for readers without script; `prefers-reduced-motion` leaves it untouched. |
| `data-hui-counter-from="<n>"` / `data-hui-counter-to="<n>"` / `data-hui-counter-ms="<n>"` | AnimatedCounter starting and final values (plain digits; the display text is localized and never parsed) and animation duration (ms; the module's default when unset). |
| `data-hui-combobox*` (input, listbox, static, loader, loading, empty, status, count, no-results, inline, auto-highlight, fetch-on-focus) | On a `headless.Combobox` / `ui.GlobalSearch` / `ui.CommandPalette`: the registered `headless-combobox` module (framework/headless) owns the keyboard contract, the non-clickable `[data-hui-combobox-empty]` message shown when a query matches zero options (hiding the empty listbox and setting `aria-expanded="false"` while Escape and outside-click still dismiss the empty message), and the pick (Escape on an open listbox closes only the list, in the capture phase, so a surrounding modal, intercept overlay or disclosure stays open; `-inline` on the input, set by `Inline` and by the command palette, marks a list that is the dialog's own content, whose Escape closes the dialog; `-auto-highlight` makes the first enabled visible option active when the list opens or receives island results; `-fetch-on-focus` dispatches `input` when focused with no enabled options (including when `EmptyHTML` is shown) to load initial island suggestions); the RPC debounce and the signal swap stay the kernel's `data-cui-rpc` contract; the no-script path is the same-origin GET form. The retired combobox-module static-list marker went with the `combobox` module. |
| `data-hui-theme-toggle` / `data-hui-theme-option` / `data-hui-theme-cycle` | On a `framework/ui.ThemeToggle`: the pill group's root carries `data-hui-theme-toggle` with each option button `data-hui-theme-option="light\|auto\|dark"` (a real radiogroup); the icon and label variants carry `data-hui-theme-cycle` on the button. The `headless-navigation` module applies the scheme through the colour-scheme bootstrap's `window.__gofastr_colorScheme.set`, which persists it under the storage key the bootstrap reads (so a reload never flashes) and writes the resolved `data-color-scheme` (`light` or `dark`, never `auto`) and the `<meta name="color-scheme">` the native controls follow (the forced mode, or `light dark` while the page follows the OS); a page without the bootstrap gets the same storage and the resolved attribute written by the module. The arrow keys move through the option group as a native radio set does, ArrowLeft and ArrowRight following the screen in a right-to-left page. The server ships `auto` checked as the group's one Tab stop, and the module re-checks the current option's `aria-checked` and moves the Tab stop with it. The cycle button steps dark → light → auto and skips a step whose resolved scheme is the one already shown (on a dark OS with no stored choice, the first click goes to light, not dark), so every click changes what the reader sees. A step that lands on the scheme the OS already shows stores no choice (it applies `auto`), so the page keeps following the OS. |
| `data-hui-theme-picker` / `data-hui-theme-pick="<class>"` | On a `framework/ui.ThemePicker`: the pill group's root carries `data-hui-theme-picker` (a radiogroup) and each option button `data-hui-theme-pick` naming one registered override class (`cui-theme-<hex>`), or empty for the app's own theme. The `headless-navigation` module applies the choice through the colour-scheme bootstrap's `window.__gofastr_theme.set`, which removes any `cui-theme-*` class from `<html>`, adds the picked one and stores it under `localStorage["gofastr.theme"]` (the key removed for the app's own theme); the bootstrap re-applies the stored class at the top of `<head>`, so a reload never flashes. Both refuse a value that is not one `cui-theme-<hex>` class. A page without the bootstrap gets the same class and storage written by the module. Every picker on the page has the picked option's `aria-checked` set; the server ships Default checked (the first-visit state), and the arrival pass re-checks the stored one, or the Default option when no option names the stored class (an edited theme's old hash). The checked option is the group's one Tab stop (`tabindex="0"`, the others `-1`), and the arrow keys move the choice through the group, wrapping at either end, with Home and End for the first and last; the toggle's pill radiogroup moves the same way. |
| `data-hui-back-to-top` | On a `framework/ui.BackToTop` anchor: marks the real same-origin link (its href is the no-script jump). The `headless-navigation` module adds the threshold, the in-page scroll, pointer blur (so taps don't leave a persistent focus ring), and keyboard focus transfer to the target element (writing `tabindex="-1"` when needed). |
| `data-hui-back-to-top-threshold="<px>"` / `data-hui-back-to-top-target="<id>"` / `data-hui-back-to-top-smooth` | BackToTop tuning: the scroll threshold before the control becomes visible, the target ELEMENT ID to scroll to (never a selector — the module resolves it with `getElementById`; empty scrolls the document root), and the smooth-scroll opt-in (ignored under reduced motion). |
| `data-hui-back-to-top-visible` | Runtime-written BackToTop visibility marker (`headless-navigation` owns it; no component renders it). CSS keys off it to reveal the control on every threshold crossing, including after Back or Forward — one document-top sentinel and an IntersectionObserver, no scroll listener. |
| `data-hui-toc` | On a `framework/ui.TableOfContents` nav (the headless primitive's anatomy): the table itself ships SERVER-RENDERED — the entries are real links in the first response, not harvested after paint — and the registered `headless-toc` module tracks the active entry through the shared rail observer (`Requires("headless-rail")` loads it first) and tags its link `aria-current` / `.is-active`. |
| `data-hui-toc-target="<selector>"` | On the same nav: a CSS selector for the observed content region, passed as the shared rail observer's root, not a heading selector. Empty leaves a static link list with no active marking. The shared heading selector defaults to `h2[id], h3[id], h4[id]`. Only anchors whose `href="#id"` resolves to an element inside the observed region participate; the active link is still whichever anchored target is in view. |
| `data-hui-toolbar-overflow` / `data-hui-toolbar-overflow-menu` / `data-hui-toolbar-overflow-panel` / `data-hui-toolbar-pin` / `data-hui-toolbar-spacer` / `data-hui-toolbar-ready` / `data-hui-toolbar-collapsed` / `data-hui-toolbar-idx` | On a collapsible `headless.Toolbar` / `framework/ui.Toolbar` (`Collapsible: true`): the bar ships its controls once in the server HTML with a hidden `<details data-hui-disclosure data-hui-disclosure-dismiss data-hui-toolbar-overflow-menu>` (without script items wrap and the disclosure stays hidden). The registered `headless-toolbar` module (`Requires("headless-disclosure")`) stamps `data-hui-toolbar-ready` (switching the bar to a single row) and `data-hui-toolbar-idx` (so SPA Back/Forward cache replay recovers items stored in the panel in their exact original order), observes its inline width via a shared `ResizeObserver`, moves trailing unpinned direct children (skipping `[data-hui-toolbar-pin]` and `[data-hui-toolbar-spacer]`) into `[data-hui-toolbar-overflow-panel]` in reading order while keeping the live DOM nodes (`id`s, `aria-pressed`, signal bindings, nested menus) intact, marks `data-hui-toolbar-collapsed` while any item sits in the panel, and restores exact original DOM order when the bar widens. |
| `data-hui-otp` / `data-hui-otp-cells` / `data-hui-otp-cell="<index>"` / `data-hui-otp-input` / `data-hui-otp-ready` | On a `headless.OneTimeCode` / `framework/ui.OneTimeCode`: ships separate per-digit inputs (`data-hui-otp-cell`) inside a `[data-hui-otp-cells]` group beside one canonical `<input type="text" data-hui-otp-input>` carrying `name`, `id`, `autocomplete="one-time-code"`, `inputmode="numeric"`, `pattern`, `minlength`, and `maxlength` so no-JS submission works natively. The registered `headless-otp` module stamps `data-hui-otp-ready`, moves the canonical input out of sequential tab order, forwards label/`formerrors.js` focus and `aria-invalid`/`aria-describedby`/`disabled`/`required` mutations to the cells, handles digit auto-advance, full-code paste into any cell, SMS autofill on cell 0, Backspace-to-previous, RTL-aware ArrowLeft/ArrowRight navigation, and native form reset, and syncs the combined digits back into `[data-hui-otp-input]`. |
| `data-hui-sortable` / `data-hui-sortable-rpc="<path>"` / `data-hui-sortable-item` / `data-hui-sortable-grip` / `data-hui-sort-key="<key>"` / `data-hui-sortable-group="<id>"` / `data-hui-sortable-container="<id>"` / `data-hui-sortable-version="<token>"` / `data-hui-sortable-conflict="<rpc>"` / `data-hui-sortable-s-*` | On a `framework/ui.SortableList` (headless.SortableList anatomy): the registered `headless-sortablelist` module (framework/headless) owns the keyboard model (Space grabs, Arrow Up/Down moves within a column, Arrow Left/Right crosses to an adjacent column of the same group, the column on screen to that side in a right-to-left board, Space drops, Esc cancels, and so do focus leaving the grabbed row and a grab of another row, so the next drop commits only its own move), the pointer drag through `headless-sortabledrag`, which requires it (mouse, pen or touch pressed on a row's aria-hidden grip, `data-hui-sortable-grip`, and captured there; the kit sets `touch-action: none` on the grip alone, so a touch elsewhere on the row still scrolls; no row moves while the pointer does, the landing place is marked `is-drop-before` or `is-drop-after` on a row or `is-drop-target` on a list with no other row, and the release moves the row once into the same commit as a keyboard drop; a release off every list or over the dragged row, Esc and a lost pointer capture move and commit nothing), the polite per-move announcements (the `data-hui-sortable-s-*` attributes carry the Strings, `{{label}}`/`{{list}}`/`{{position}}` substituted at say-time), and, only with `RPCPath`, the server-authoritative commit: same-container reorders POST `order=<keys>` plus `container=` when configured and `version=` when versioned; cross-container drops add `moved=<key>` and always carry `container=`; non-2xx reverts the DOM, unless a newer commit has gone out on that list since (it sent the whole newer order, so a slow failure never repaints over a later save); a revert restores the last order the server confirmed on that list, not the order the failed move started from, so two overlapping commits that both fail leave the list where the server has it, and an older commit that succeeds after the newest one failed moves the list to the order it saved; a versioned 409 fires the conflict path (GET the conflict endpoint, replace the list's rows — an empty body reconciles the column to zero items), after reading the 409 body under hard bounds (JSON content-type, ~4 KB, the error envelope's `{"error":<string>}`, capped ~300 chars); a versioned list renews its `data-hui-sortable-version` from the `X-Gofastr-Sortable-Version` response header: a 2xx move renews every list of its group still holding the token it sent, and the conflict refresh renews the list whose rows it replaced. A conflict refresh waits while the newest move on that list is pending. A newer save supersedes it. If the newest move fails, the refresh supplies the server's rows and version for recovery. Pointer and keyboard moves skip any destination list inside the moving row. A list rendered with `InteractiveItems` has no listbox or option roles and no focusable row: its grip is a named `<button data-hui-sortable-grip aria-pressed>`, and the keyboard model runs on that button, where Enter grabs and drops as Space does and `aria-pressed` is `true` while the grab lasts (focus stays on the grip through moves and Escape), while keys on any other element in the row stay that element's own. |
| `data-hui-sortable-name="<name>"` | Without `RPCPath`, a drop stays local and announces the position, not a save. `Name` adds one hidden input per row under this name. Form submission reads the keys in DOM order; an uncancelled reset restores the rendered rows and field names. Grouped moves stay within the same save mode and, for named lists, the same form. `Name` and `RPCPath` are mutually exclusive. |
| `data-hui-shortcut-target="<selector>"` | Optional companion to a page-level `data-hui-shortcut-focus` on a non-focusable wrapper: when the chord fires, `headless-navigation` focuses the element matched by this selector instead of the wrapper itself. Used by `framework/ui.GlobalSearch` where the chord lives on the wrapper but the focus target is the inner `<input>`. |
| `data-hui-shortcut-hint="<selector>"` | On a `framework/ui.ShortcutHint` with a `BindTarget`: names the selector the hint is bound to. The same span carries `data-hui-shortcut-click` (the chord) and `data-hui-shortcut-target` (the selector), which do the binding; `headless-navigation` reads the hint marker on scan and arms nothing from it. |
| `data-fui-lightbox="<name>"` | On the slot wrapper of a `framework/ui.Lightbox`: identifies the open viewer for the lightbox module — a registered behaviour `framework/ui` ships, so the kernel's own tables name no lightbox; the module's cold-load interactions arrive through the behaviours block. Pair with optional `data-fui-lightbox-nav="true"` to enable Prev/Next + ArrowLeft/Right keyboard nav across siblings sharing `data-fui-lightbox-group`. The arrow keys step only while the lightbox is the top of the modal stack: a dialog opened over it keeps its own arrow keys. Only a bare arrow steps: with Alt, Ctrl, Meta or Shift held, the keystroke stays the browser's (history, word jumps, selection). |
| `data-fui-lightbox-nav="true"` | On the lightbox slot wrapper: opts into the lightbox module's arrow-key + Prev/Next button navigation. |
| `data-fui-lightbox-group="<id>"` | On a trigger anchor that opens a Lightbox: identifies the gallery group whose siblings the lightbox module walks during Prev/Next nav. |
| `data-fui-lightbox-prev` / `data-fui-lightbox-next` | On Prev/Next buttons inside the open Lightbox: clicking steps to the previous/next image in the gallery group. The module's registration declares these as its retained click selectors. |
| `data-fui-lightbox-image` | On the `<img>` inside a Lightbox viewer: the image the module's pinch-to-zoom owns, named by attribute rather than class (the module contract binds attributes only; an unwired `headless.LightboxViewer` publishes the same fact as `data-hui-lightbox-image` — one vocabulary per render, the two spellings never ride the same element). |
| `data-hui-carousel` | Marks a `framework/ui.Carousel` root (the headless primitive's anatomy). The registered `headless-carousel` module wires Prev/Next clicks, dot clicks, ArrowLeft/Right keyboard nav, and the live slide status. The arrows, Home and End are the track's only when the key is not a modifier chord and focus is not in a field inside a slide (an input, a select, a textarea, editable content), which keeps its caret keys. The deferred-slide virtual scroll went with the retired core-ui/runtime module. |
| `data-hui-carousel-track` | The inner scrolling `<ul>` of a carousel. The module reads its `scrollLeft` + slide offsets to compute the current index, and marks the slide at the track's start when a manual scroll (swipe, trackpad, scrollbar) settles. It measures slides per view from the layout; the reachable positions are the slide count minus that, plus one. |
| `data-hui-carousel-status` / `data-hui-carousel-status-fmt` | The live slide sentence ("Slide 2 of 5") and its `"<sentence>\|<total>"` format (the sentence's `{{n}}` and `{{total}}` filled in the browser), resolved through the strings bridge; the module rewrites the status on every slide change and announces it politely. |
| `data-hui-carousel-prev` / `data-hui-carousel-next` | On the Prev/Next `<button type="button">`s, which come before the track in the markup: stepping by one slide, bounded by the last reachable position rather than the last slide. When Loop is off the module sets `aria-disabled="true"` on Prev at the first position and on Next at the last (the server marks Prev, and Next for a lone slide); the button stays focusable. |
| `data-hui-carousel-goto="<i>"` | On a pagination dot, a `<button type="button">` after the track: clicking scrolls to slide `<i>`; the active dot carries `aria-current`. The server renders one dot per slide; the module sets `hidden` on the dots past the last reachable position (with three in view, six slides show four dots) and re-counts when the track or a slide resizes. |
| `data-hui-carousel-pause` | On a rotating carousel's rotation `<button type="button">`, after the dots, named by `Strings.CarouselPause` ("Pause slides"). `aria-pressed="true"` says the rotation is held: a press holds it until the next press, and a carousel nobody pressed it on is held while prefers-reduced-motion is reduce, so a press there starts the rotation. Hover and focus on the button itself do not hold the rotation. The styled sheet hides the arrows, the dots and this button under `@media (scripting: none)`. |
| `data-hui-carousel-rotate-ms="<ms>"` | Opt-in auto-advance interval on the root; it also draws the `data-hui-carousel-pause` button. The module pauses while that button says held, on hover, focus-within (the button excepted) and Page Visibility hidden. A client navigation disarms only the carousels it took away; one in kept layout chrome keeps rotating. |
| `data-hui-carousel-loop` | On the root: wrap-around — Next at the last reachable position goes to the first, Prev on the first goes to the last position. |
| `data-cui-popover-side` | Written by the runtime onto the anchored popover's widget root after placement: value is the final chosen side (`"top"`, `"bottom"`, `"left"`, `"right"`, post auto-flip). CSS uses it to position the directional arrow (`::before`) and to apply the anchored chrome (border, shadow, max-inline/block-size). Cleared on dismiss. |
| `data-cui-popover-trigger` | Written by the runtime onto the originating trigger button while its anchored popover is open. The runtime also adds the `.is-popover-trigger-active` class so the trigger can be highlighted while its popover is the currently-active surface. Both are stripped on dismiss or when the popover re-anchors to a different trigger. |
| `data-cui-poll="<duration>"` | Marks a region for passive freshness. The runtime re-fetches `data-cui-poll-src` on the given Go-duration interval (`30s`, `5m`, `1h`; 5s floor) with request header `X-Gofastr-Poll: 1` and replaces the region's `innerHTML` with the response body, the same swap path an RPC signal uses. Jittered so a fleet of tabs does not synchronize; pauses while the tab is hidden or the region is off screen; stops for good when an answer carries `X-Gofastr-Poll-Stop`; doubles the interval on a failed fetch (HTTP errors included; capped at 5x the base, reset on the next success). Any replica can answer the fetch; no fanout, no held connection. Each successful tick, page-level and widget-level (`Builder.Poll`) alike, increments `window.__gofastr.pollStatus` (`{ ticks, lastTickAt }`), whether or not it changed the region (an unchanged body, or one held back while the reader is inside it, still counts), the poll analog of `sseStatus`, for health UI and tests. |
| `data-cui-poll-src="<url>"` | The URL the runtime fetches on each `data-cui-poll` tick. The response body replaces the host region's `innerHTML`. Pair with `data-cui-poll`. Use a read endpoint: the poller fires on a timer, so a write endpoint would write on every tab on every interval. |
| `data-cui-prefetch="<module>"` | On any element: opt the page into hover/focus-prefetch of a split runtime module (e.g. `data-cui-prefetch="popover"`). On the first `pointerover` or `focusin` (capture phase, once per element) the runtime fires `__gofastr.loadModule(<module>)` so the module is ready by the time the user clicks. Multiple modules can be listed space-separated. Used to keep typical pages on `core.js` only while still feeling instant on interaction. Module names are shape-checked (`^[\w-]+$`) before the URL is built: the value is DOM input, and a `../../../evil` token would otherwise normalize out of the runtime serve route onto an arbitrary same-origin script. See `runtime-minification.md` for the size story. |
| `data-cui-nav="off"` | On an anchor: decline SPA navigation for this link. The runtime lets the click through to the browser, so the destination gets a full document load. For hosts whose destination page binds behavior at script load — a soft swap never re-runs those initializers, so every handler on the destination dies. The screen-level equivalent is `Screen.NoSPA`, which excludes a route from the client manifest so *every* link to it loads fully. |
| `data-cui-doc` | On a `<script src>` emitted by `uihost.RegisterDocumentScript(src, scope)`: the script has a DOCUMENT lifetime, shipping only on routes the scope predicate accepts (the predicate sees the registered route pattern, `/session/:id`, at render time and in the manifest alike). The runtime reads the live document's `data-cui-doc` srcs and compares them against the destination route's manifest `docScripts` at every soft-nav entry point (click hijack before `preventDefault`, `navigate()`, `popstate`, `loadPage`'s redirect leg). A difference — entering OR leaving the scope — performs a real document load instead of a partial swap; equal sets stay partial, and Back/Forward across an edge loads the destination fresh. The reason is a browser fact: such a script installs capabilities INTO the document (WebMCP's `navigator.modelContext` tools are the driving case), and DOM removal is not capability revocation, nor does a partial swap ever run a body script. |
| `data-cui-screen-group="<prefix>"` | On the `.cui-screen-group` wrapper div around each group layer. Since the layout-chain rewrite the swap logic no longer keys on it (chains carry group identity in `data-cui-layout-key`); the runtime still reads it in one place, locating the outermost shell element for a cross-chain shell replacement, and it remains the CSS/introspection contract for group boundaries. The prefix matches the group's URL prefix (trailing slash). |
| `data-hui-panehost` | Emitted by `framework/ui.PaneHost` on its root `<div>` (alongside `data-cui-comp="ui-pane-host"`). Marker the registered `headless-panehost` module scans for to wire open/close/swap triggers and the responsive overlay-drawer collapse. |
| `data-hui-pane="primary\|secondary\|tertiary"` | Emitted by `PaneHost` on each of its three slot children. The module addresses a pane by this value when opening/closing it; CSS keys the overlay-drawer chrome off it under the mode attribute. |
| `data-hui-pane-open` | Written by the render (from `SecondaryOpen`/`TertiaryOpen`) and maintained by the module: the space-separated list of open side panes, `secondary`, `tertiary`, or `secondary tertiary`. The sheet's grid column rules match it token-wise (`[data-hui-pane-open~="secondary"]`), so a client-side open changes the columns, and the module's topmost/Escape/bare-close read it as the open stack. |
| `data-hui-pane-open-control="secondary\|tertiary"` | On a button: click opens the named side pane (reveals the column, hands focus to the pane's first focusable, remembers the trigger for restore). Rendered by `core-ui/interactive`'s `OpenPaneOnClick`. The trigger resolves its host via `data-hui-pane-host-target`, else the nearest `[data-hui-panehost]` ancestor, else the first host on the page. |
| `data-hui-pane-close="secondary\|tertiary"` | On a button: click hides the named pane and restores focus to the element that opened it. Bare attribute (empty value, matched by presence) closes the topmost open pane. Rendered by `ClosePaneOnClick`. |
| `data-hui-pane-swap="secondary\|tertiary"` | On a button: click opens the named pane AND closes the other secondary/tertiary sibling: the "opening a link fills the third pane instead of navigating" flow that swaps which side pane is shown. Rendered by `SwapPaneOnClick`. |
| `data-hui-pane-host-target="<id>"` | On an open/close/swap trigger that lives OUTSIDE its `[data-hui-panehost]` ancestor: the `id` of the host the trigger drives. Without it the runtime resolves the host by `closest('[data-hui-panehost]')`, falling back to the first host. |
| `data-hui-pane-mode="overlay"` | Written by the `headless-panehost` module onto the host when `matchMedia('(max-width: 768px)')` matches AND a side pane is open (removed otherwise, so a closed narrow page paints no scrim). CSS flips the open pane to a fixed overlay drawer (backdrop scrim via `::before`, right edge, full height) and the module applies a Tab focus trap + refcounted scroll lock + ESC/backdrop-to-close. Cleared when the viewport widens or the pane closes. A host that leaves the document releases its lock (the module tracks the hosts holding one, since a detached host is no longer in a document query): a client navigation releases it before it settles, and an island swap that re-renders the host's region, with no navigation to announce it, releases it through a childList watcher on the body that runs only while some host holds the lock. A host in kept chrome keeps its drawer and lock, and a swap that renders the host again with its pane open hands the lock to the new host. |
| `data-hui-pane-deeplink="<param>"` | Emitted by `PaneHost` when `PaneHostConfig.DeepLinkParam` is set: opt-in URL round-tripping, naming the query parameter that records pane state. Opening through a keyed trigger writes `?<param>=<pane>:<key>`, closing strips it, and `popstate` and a page load replay the state by re-clicking the matching trigger: the `[data-hui-pane-key]` that opens or swaps to the named pane (one key may label a trigger for each pane). A key no trigger on the page carries opens the pane empty. Pane state stays in-page state (Hard Rule 1); the parameter only records it so refresh/share/Back reproduce what is on screen, the same contract widget deep links give modals. The SERVER renders first paint from the same parameter via `ui.PaneDeepLink`; without that a shared link paints the pane closed and opens and fills it after hydration. Absent on every host that does not opt in, so the popstate listener is inert for them. |
| `data-hui-pane-key="<key>"` | On a pane-open/swap trigger (`interactive.PaneKey`): the identity of what the pane will show: a record id or slug. Read only on hosts carrying `data-hui-pane-deeplink`; it supplies the `<key>` half of the query value and, with the pane, is how `popstate` and a page load find the trigger to replay. An unkeyed trigger still opens its pane but leaves the URL alone. The value lands in the URL verbatim, so the server must look it up, never reflect it. |
| `data-cui-intercept-overlay` | Written by the demand-loaded `intercept` module on the container it appends to `<body>` for an intercepted route. Holds the screen render the server returned as an overlay variant; the scrim and docking come from `app.InterceptOverlayCSS()`, which the host injects only when some route declares an intercept. The container's children are the LAYERS of an open stack, deepest first. Removed when the last layer closes. |
| `data-cui-intercept-as="drawer\|sheet"` | On each layer (a child of the overlay container): which presentation the SERVER chose for it, mirrored from the `X-Gofastr-Overlay` response header (itself derived from the registered `app.InterceptFrom` ScreenType). CSS keys each layer's docking edge off it, so one stack can hold a sheet over a drawer. The client never picks its own chrome: a forged request can change the wrapper element and nothing else, since policy, params, Load, and content are identical on the canonical and overlay paths. |
| `data-cui-intercept-close` | On a button inside intercepted overlay content: click closes the TOP layer. Closing routes through `history.back()`, so the button, ESC, and the backdrop all resolve to the same history move and the page underneath is not refetched unless a save inside the stack changed it, in which case it re-renders when uncovered. A layer whose form carries `data-hui-leave-guard` and unsaved edits asks first. |
| `data-cui-intercept-page` | On a link inside the TOP intercepted layer: open the link's target as the page instead of in the pane. The stack closes, history walks back over every entry the layers wrote (each layer's open and its pane's own query moves) to the page under the stack, and the page is pushed there and loaded by the router, so Back returns to the page under the stack, never to a layer that is gone or a pane's earlier URL. The leave guard asks about the whole document first. `ui.DrawerBar`'s `PageURL` draws one. |
| `data-cui-intercept-swap` | On a link inside the TOP intercepted layer: render the link's target in that layer instead of stacking a new one or navigating, the way a query-only link to the layer's own path re-renders it. The fetch names the layer's own origin (`X-Gofastr-From`), so the server answers only when the target opens over the page under the layer; each swap is one history entry of the layer, so Back steps back inside it and closing the layer consumes them all. The leave guard asks about the layer's content first. `ui.DrawerBar`'s `Prev` and `Next` draw them: a record drawer steps through the list under it. |
| `data-cui-intercept-panel="<path>"` | On a link on a page with no intercept stack open: the link's href is the page a record opens over (a list) and the attribute names the record's root-relative path. The page under the link takes the current history entry, the router loads it, then the record mounts as the first layer over it, so Back from the layer lands on that page. The reverse of `data-cui-intercept-page`. When the record's route does not open over the href's route (its `app.InterceptFrom` origin), or the path is not same-origin, it is a plain navigation to the href. `ui.LinkButton` carries it through `ExtraAttrs`. |
| `data-hui-leave-guard` / `data-hui-leave-guard-message="<text>"` / `data-hui-leave-guard-title` / `data-hui-leave-guard-accept` / `data-hui-leave-guard-cancel` | On a `<form>` whose unsaved edits must ask before the user leaves them: the registered `headless-leaveguard` module keeps one shared "changed" state per guarded form — dirty on `input`/`change` in the form or in a control outside it that joins it through `form=`, clean after a successful submit (the rpc module dispatches `gofastr:formresult` on the form; a refused answer with `ok:false` puts the dirt back), a `reset`, or once every edited native control holds again what it held at the last save or as rendered (a hidden input, a file or an editor cannot be compared, so its edit stays). The guard asks only when a move would discard a dirty form, scoped to what that move discards: a router-taken link asks through `gofastr:beforenavigate` (the intercept module's `_interceptScope` says what the click discards: nothing when it stacks a layer over the edits or the cap refuses it, the top pane for a query move inside it, everything when the router replaces the page); Back and Forward on a page with no open stack ask through the router's first popstate hook; the intercept module's close paths (Esc, the close control, a popstate that closes layers, refetches a pane, or leaves for a page other than the one under the stack) ask through `__gofastr._leaveGuard.ok(scope)`; a combobox's keyboard pick of a linked option asks through `__gofastr._leaveGuard.ok(document, retry)` before it closes its widget and navigates; and `beforeunload` is armed so a reload or tab close gets the browser's own prompt. A plain form's save that redirects to its own path redraws the page without asking: what the other guarded forms hold is put aside in the tab for that one load and typed back in, their closed `<details>` opened. The words return only to a form about the same record: the same action, hidden inputs and buttons, on a page with the same query. Only the fields the reader changed come back; the rest shows what the redrawn page gives it. Otherwise the form keeps its own, and a toast shows what was written or chosen. The CSRF token is left out of that. Three marks change what counts: `data-hui-carry` on a hidden input brings its old value back with the edit, for the version an edit began from; `data-hui-carry="new"` on one says that its value differs on every page and names no record; `data-hui-carry` on the form (`ui.FormConfig.LeaveGuardAnyQuery`) says that its action or hidden inputs name the record, so a changed query does not matter. A form with a file, an editor, a typed password or another edit that cannot be put back is not carried, nor is anything when the page that comes back has no guarded form, and the browser asks. No password goes into the tab's storage. On a page carrying the kit's `<template data-cui-confirm-dialog>` the guard asks in that dialog: the hooks it answers are synchronous, so it declines the move at once, opens the dialog (the confirm module's `askWords`, worded by `data-hui-leave-guard-message`, `-title`, `-accept` and `-cancel`, with the danger accept), and on Discard cleans the dirty forms the move drops and makes the move again (the link clicked again, the history move gone again by the same distance or, with no known distance, a navigation to where it was headed, the close path run again); `__gofastr._leaveGuard.ok(scope, retry)` takes that retry. Cancel leaves everything where the decline put it, and a move made while the dialog is open is declined without a second ask. A page without the template, or a caller that passes no retry, asks with `window.confirm` (the message attribute's text, defaulting to "You have unsaved changes."). A declined Back is repaired with a re-push, so the URL, the layers and history.length all stay where they were. While a form is dirty the module sets `data-hui-dirty` on it and on every control outside it that names it by `form=` (a header Save), and removes both when it cleans; `ui.ButtonConfig.QuietUntilDirty` draws from it. Without the runtime the hook is inert markup. |
| `data-hui-password` | Marks the input rendered by `headless.Password`. CopyButton uses this marker to recognize the password field after reveal changes its type to text. |
| `data-hui-table-sort="<key>"` / `data-hui-page="<page>"` | Sort and pager controls on an island table. The server owns the sort/page computation; the headless module records the clicked key or page so it can restore focus after the table's RPC answer replaces its markup. |
| `data-hui-step-wizard` / `data-hui-step-wizard-current="<index>"` / `data-hui-step-wizard-action="next\|back"` / `data-hui-step-wizard-status` | On a `headless.StepWizard` form, its submit controls and live status: the current step is zero-based. The server owns the steps and validation. On an island submit, `headless-wizard` records the departing form and step; after its replacement arrives it focuses the error summary first, otherwise the new step heading, and re-announces the server-rendered status when the step changed. Plain POST works without script. |
| `data-hui-json="<message>"` | On a JSON text control: `headless-controls` parses nonempty input on arrival and input events. Invalid JSON sets the attribute's translated message as custom validity and sets `aria-invalid`; valid or empty input clears both. Required handles emptiness. |
| `data-hui-slider` / `data-hui-range-slider` | Root markers grouping a single slider's input and output, or a range pair's low/high thumbs and output. `headless-controls` resolves the controls inside their own root when updating values. |
| `data-hui-when="<field-name>"` / `data-hui-when-value` / `data-hui-when-in="<json-array>"` / `data-hui-when-off` | On a conditional region: `headless-when` shows it when the watched field equals `-value` or belongs to the JSON array in `-in`. It prefers controls owned by the region's form, then form-less controls, then other matching controls. With `HydrationTagFor`, only controls and regions inside the root participate, including newly inserted fields. Keep the form in scope for reset events. Hidden regions and their descendants disable controls; runtime-written `-off` marks only controls the module disabled, so showing a region preserves controls the host had disabled. Regions render visible without script. |
| `data-hui-carousel-live` | On the carousel's live region: `headless-carousel` writes the slide sentence here and sets `aria-live="off"` while auto-rotating, `polite` when paused or not rotating. The track's status attribute carries the same sentence. |
| `data-hui-affix` / `data-hui-affix-input` / `data-hui-affix-swatch` / `data-hui-color` | Affix-shell root, text input and colour swatch hooks. The reveal button resolves its password input inside this shell; a colour shell synchronizes the swatch and text value without replacing text the native picker cannot represent. |
| `data-hui-form-errors` | Marks a form-error summary region. On arrival, `headless` focuses the first available `role="alert"` summary with `tabindex="-1"` once per region; wizard swaps give that summary priority over the step heading. |
| `data-hui-drop` / `data-hui-drop-input="<id>"` / `data-hui-drop-list` / `data-hui-drop-status` / `data-hui-drop-one` / `data-hui-drop-many` / `data-hui-drop-over` | Drop-zone root, input ID, selected-file list and live status. The root's one/many sentences fill `{{name}}` or `{{n}}` and `{{names}}`. The module updates the native input's files and dispatches change; it writes `-over` only during drag-over for styling. |
| `data-hui-drop-max="<MB>"` / `data-hui-drop-big` / `data-hui-drop-type` / `data-hui-drop-clear` / `data-hui-drop-error` | Bound by `headless-upload`. A chosen file over `-max` megabytes is taken out of the input at once, and `-big`, with `{{name}}` and `{{size}}` filled, is added to the field as its `data-hui-field-error` with `-error`; the next pick removes it. The `-clear` button is hidden while nothing is chosen; a click empties the input, dispatches change and focuses it. While a refused file is still named beside a field with a `-clear` button, that button shows and the form does not go out: a submit focuses it instead, so nobody sends a form believing the file went with it. The input’s `accept` list also applies to drops and picks. A mismatch uses `-type` with `{{name}}` and `{{accept}}` from `Strings.FileWrongType`. Each pick or drop replaces the previous selection (unless `data-hui-drop-append` is set) and clears its error. The server still checks size and type. |
| `data-hui-drop-append` / `data-hui-drop-max-files` / `data-hui-drop-many-err` / `data-hui-drop-max-total` / `data-hui-drop-total-err` / `data-hui-drop-paste` / `data-hui-drop-removable` / `data-hui-drop-remove-label` / `data-hui-drop-item-template` / `data-hui-drop-item-index` / `data-hui-drop-item-name` / `data-hui-drop-item-size` / `data-hui-drop-item-preview` / `data-hui-drop-item-remove` / `data-hui-drop-item-progress` / `data-hui-drop-item-status` / `data-hui-drop-preview-for` / `data-hui-drop-preview-mode` / `data-hui-drop-preview-current` / `data-hui-drop-preview-state` / `data-hui-drop-trigger` / `data-hui-drop-focus` | Composable queue, custom card template, data-URL preview, and trigger hooks bound by `headless-upload` (triggered on `[data-hui-drop]` and `[data-hui-drop-trigger]`) and `headless-upload-preview` (triggered on `[data-hui-drop-preview-for]`, `[data-hui-drop-item-template]`, and `[data-hui-drop-removable]`, emitted by `headless.QueueDrop`, `DropPreviewHooks`, `DropItemTemplateHooks`, `DropTriggerHooks`, and `FileTrigger`). `-append` accumulates files across picks/drops via `DataTransfer`; `-max-files` and `-max-total` pre-check aggregate count and MB limits; `-paste` accepts clipboard file pastes while focus is inside the root; `-removable` and `<template data-hui-drop-item-template>` render custom per-file cards (`-item-index`, `-item-name`, `-item-size`, `-item-preview`, `-item-progress`, `-item-status`, `-item-remove`); `-preview-for` manages CSP-safe `FileReader.readAsDataURL()` previews (compatible with default `img-src 'self' data:` CSP) with stale-load generation guards, `img.decode()` loading state (`loading\|ready\|empty`), and `-preview-current` restoration on clear; `-trigger` syncs `aria-disabled` and mirrors keyboard `:focus-visible` via runtime-written `-focus` onto standalone `<label for>` triggers. Every selection change dispatches a bubbling `hui:upload-change` event with `{files, rejected, keptUnchanged, count, totalBytes}`. |
| `data-hui-upload-mode="form\|direct\|presigned\|chunked"` / `data-hui-upload-url` / `data-hui-upload-auto` / `data-hui-upload-field` / `data-hui-upload-value-name` / `data-hui-upload-chunk-kb` / `data-hui-upload-progress-fmt` / `data-hui-upload-done` / `data-hui-upload-paused` / `data-hui-upload-canceled` / `data-hui-upload-failed` / `data-hui-upload-pause-label` / `data-hui-upload-resume-label` / `data-hui-upload-progress` / `data-hui-upload-progress-text` / `data-hui-upload-start` / `data-hui-upload-pause` / `data-hui-upload-cancel` / `data-hui-upload-retry` / `data-hui-upload-values` / `data-hui-upload-state` | Demand-loaded `headless-upload-transfer` controller (triggered on `[data-hui-upload-mode]`, emitted by `headless.TransferDrop` and transfer slot hooks) paired with `headless-upload-form` (for `mode="form"` XHR `FormData` submission with in-place same-URL 200 HTML response swapping) and `headless-upload-chunked` (for `direct`, `presigned`, and `chunked` pipelines, preloaded on `[data-hui-upload-url]` or loaded on demand by `headless-upload-transfer`). Streams `FormData` (`form`), multipart files (`direct`), presigned PUTs (`presigned`), or resumable `Upload-Offset` chunks (`chunked`) over `XMLHttpRequest`, forwarding `X-CSRF-Token` from `meta[name="csrf-token"]` on every state-changing same-origin request (never to cross-origin presigned PUT URLs). Updates `<progress>`, progress text, per-item progress, hidden key inputs inside `-values` (stripped non-destructively via `formdata` events on form submit), and runtime-owned `data-hui-upload-state` (`idle\|uploading\|paused\|done\|error\|canceled`), while supporting Cancel/Abort, Pause/Resume (`HEAD` offset confirmation + `404` recovery), Retry, SPA detach abort, localized transfer messages (`-progress-fmt`, `-done`, `-paused`, `-canceled`, `-failed`, `-pause-label`, `-resume-label`), and bubbling `hui:upload-start`, `hui:upload-progress`, `hui:upload-pause`, `hui:upload-resume`, `hui:upload-cancel`, `hui:upload-complete`, and `hui:upload-error` events. |
| `data-hui-table` / `data-hui-table-scroll` / `data-hui-table-announcement` / `data-hui-table-status` / `data-hui-table-select-all="<name>"` / `data-hui-table-signal` / `data-hui-table-row-click` | Table root, scroll wrapper, server-rendered sort sentence and live status. After a sort/page island swap the module restores focus to its control or scroll wrapper and announces the sentence; it also synchronizes the named row checkboxes with select-all. `-signal` names the table region whose sort/page responses update its markup. `-row-click` loads `headless-row-click`, delegating primary clicks on non-interactive parts of a body row to its row-header link (falling back to the first cell link). |
| `data-hui-selection` / `data-hui-selection-count` / `data-hui-selection-signal="<name>"` / `data-hui-selection-copy="<url>"` / `data-hui-selection-copied` / `data-hui-selection-copy-failed` | Selection root, count slots, and optional client signal mirror. Checking or resetting rows updates `[data-hui-selection-count]`, syncs the checked count to the named signal (refusing reserved names), and dispatches a bubbling `selection:change` `CustomEvent` with `{count, values}` on user changes. Copy fetches a same-origin URL with one `_id` per checked row, excluding select-all and nested-form checkboxes, then writes the returned text to the clipboard. Success fills `{{n}}` in `-copied`; fetch or clipboard refusal toasts `-copy-failed`. A redirected fetch is a failure. |
| `data-hui-repeater` / `data-hui-repeater-action="add\|remove"` / `data-hui-repeater-item` / `data-hui-repeater-index` / `data-hui-repeater-default` / `data-hui-repeater-status` | Repeater root, submit controls, indexed rows, hidden default submitter and live status. The server adds/removes rows; after its island answer the module restores focus to a surviving row control or Add and announces the server's status. The hidden default forwards an implicit submit to the host form's submitter outside repeaters. |
| `data-hui-multiselect-chip` / `data-hui-multiselect-chip-text` | Runtime-built chip and text hooks inside a multiselect's chips strip. The module rebuilds the strip from checked-option labels and removal buttons. |
| `data-hui-sortable-preview` | A direct child `<template>` holds `SortableItem.Preview` (`render.HTML`). Without a template, a rich row carries its text label in this attribute; a simple row uses its own text. The inert `.is-drag-preview` popover follows the pointer, cloning only the template content and removing IDs. Release removes it and animates changed positions unless reduced motion is requested. Cancellation removes it without moving rows. |
| `data-hui-sortable-live` | Runtime-created shared live region on `<body>`. `headless-sortablelist` writes its translated grab, move, save, revert and conflict sentences here, filling the list's `data-hui-sortable-s-*` formats. |
| `data-hui-datepicker-calendar` / `data-hui-datepicker-grid="<month reference>"` / `data-hui-datepicker-calendar-id` / `data-hui-datepicker-month-span` / `data-hui-datepicker-caption` / `data-hui-datepicker-input="single\|start\|end"` / `data-hui-datepicker-nav="prev-month\|next-month\|prev-year\|next-year"` / `data-hui-datepicker-status` | Date-picker calendar, month grid, caption, native value inputs, month links and live region. The module owns date-grid keyboard movement and value synchronization; the server renders each month's permitted days. After a month island swap, focus follows the requested day or navigation link and the caption is announced. The grid carries an ISO month reference in `YYYY-MM` or `YYYY-MM-DD` and the server's calendar ID. The grid and each enabled link carry three slash-separated ISO dates in `data-hui-datepicker-month-span`. They give the calendar month start, first rendered day, and last rendered day. Page keys keep the calendar day when possible and clamp it to the destination's rendered span. |
| `data-hui-datepicker-range-mode` / `data-hui-datepicker-range` / `data-hui-datepicker-chosen` / `data-hui-datepicker-choose-end` / `data-hui-datepicker-ranged` | Range-mode root marker, runtime-written day position (`single`, `start`, `end`, `inside`) and translated selection sentences. Single/start announcements fill `{{date}}`; a completed range fills `{{start}}` and `{{end}}` from the chosen day labels. |
| `data-hui-tooltip` / `data-hui-tooltip-placement="top\|bottom\|left\|right"` / `data-hui-tooltip-pop` / `data-hui-tooltip-live` | `headless.Tooltip` (`framework/ui.Tooltip`): the wrapper, its preferred side (left and right are the reading direction's start and end) and the `role=tooltip` pop whose id joins the trigger's `aria-describedby` list. Without script the kit's sheet shows the pop on hover and focus. On the wrapper's first hover or focus, or at load for a trigger that already has either (focus winning when the two are on different tooltips), the `headless-tooltip` module makes the pop a manual popover, so it renders in the top layer past any clipping ancestor, and writes `data-hui-tooltip-live` on the wrapper, which turns the sheet's `:hover` reveal off. From then on the module opens one tooltip at a time on hover or focus, keeps it open while the pointer is over the trigger or the pop (WCAG 1.4.13), closes it once both pointer and focus have left (the pointer counting as over every tooltip whose wrapper holds it, and pointer and focus leaving every tooltip they were in, nested ones included) and then reopens a tooltip whose trigger still has focus, and closes it on Escape, which it consumes from every later listener (an Escape during IME composition, one another handler already took with `preventDefault`, or one for a tooltip whose wrapper has left the page or whose pop other code has hidden passes through); a dismissed pop stays closed until pointer and focus have both left the wrapper. A tap on a trigger keeps the pop open until the next tap outside the wrapper, and a click on the open pop stays on the pop, so it does not reach a label or row the tooltip sits in, and dismisses the tooltip, so a control the pop covered takes the next click. The pop sits `--fui-tooltip-gap` (1.5 × `--spacing-sm`) from its trigger, and under forced colours it keeps a `CanvasText` border. The kit's sheet places the pop by anchor positioning (`anchor-scope` on the wrapper, `position-area` with `position-try-fallbacks` on the pop: the opposite side, and below then above for left and right) inside `@supports`; where the pop's computed `position-area` is unset (a browser without it, or a skin without the kit's sheet) the module places it with fixed coordinates on the preferred side, then the opposite one, then below and above for left and right, clamped into the viewport, kept in step on scroll and resize, and hidden while the trigger is scrolled out of view or out of a box that clips it on an axis that box clips. |
| `data-hui-toast-stack` / `data-hui-toast-max="<n>"` | Toast container and optional maximum visible row count. The feedback module adopts this headless stack as well as `data-cui-toast-stack`; when a positive maximum is exceeded it dismisses older rows. |
| `data-hui-toast-title` / `data-hui-toast-body` / `data-hui-toast-icon` / `data-hui-toast-variants` / `data-hui-toast-glyph-*` / `data-hui-toast-tone-*` / `data-hui-toast-variant-*` | Toast-template parts, variant JSON and per-tone glyph, spoken tone and class fallbacks. The feedback module fills the title/body/icon from the toast payload and template, removes unused parts, and applies the configured variant. These hooks belong to the inert template and cloned rows. |
| `data-hui-btt-armed` | Runtime-owned BackToTop initialization marker. The navigation module sets it while the link's observer is armed and removes it when disarming; hosts leave it unset. |
| `data-hui-fullscreen` / `data-hui-fullscreen-trigger` / `data-hui-fullscreen-open` / `data-hui-fullscreen-slot` / `data-hui-fullscreen-content` / `data-hui-fullscreen-dialog` / `data-hui-fullscreen-body` / `data-hui-fullscreen-close` | `headless.Fullscreen` (`framework/ui.Fullscreen`): `headless-fullscreen` moves the live `-content` node from `-slot` into the top-layer `<dialog>` `-body` on `-trigger` / `-open` click and restores it on `-close` or Escape. History restores the panel closed. Changes inside the live content keep the dialog open. |
| `data-hui-overlay` / `data-hui-overlay-placement` / `data-hui-overlay-no-backdrop-close` / `data-hui-overlay-trigger` / `data-hui-overlay-open` / `data-hui-overlay-dialog` / `data-hui-overlay-panel` / `data-hui-overlay-close` | `headless.Overlay`: `headless-overlay` opens the top-layer `<dialog>` via `showModal()`, locks scroll, traps Tab through `__gofastr._overlay`, supports Escape/backdrop/`-close`/drag-dismiss, and restores trigger focus. |
| `data-hui-resizable` / `data-hui-resizable-axis` / `data-hui-resizable-split` / `data-hui-resizable-min` / `data-hui-resizable-min-secondary` / `data-hui-resizable-max` / `data-hui-resizable-initial` / `data-hui-resizable-step` / `data-hui-resizable-persist="<key>"` / `data-hui-resizable-preset` / `data-hui-resizable-size` / `data-hui-resizable-pane` / `data-hui-resizable-secondary` / `data-hui-resizable-handle` / `data-hui-resizable-dragging` | `headless.Resizable` (`framework/ui.Resizable`): `headless-resizable` wires pointer drag, keyboard separator stepping, and preset width buttons. Only the chosen preset is pressed when several widths hit the same limit. With `-persist`, the module stores user-adjusted sizes in `localStorage` under `gofastr.resizable.` + `encodeURIComponent(<key>)`, restores them clamped to current bounds on load, and clears the entry on reset. The module writes `--hui-resizable-size`, `aria-valuenow`, `-size`, and `-dragging`. |
| `data-hui-validation-live` / `data-hui-validation-client` | On a `headless.ValidationSummary` with `Live: true`: `headless-validity` observes native constraint validity on the enclosing form and populates `-client` rows without overwriting server-rendered errors. Scoped hydration leaves native form validation enabled and limits summary entries to fields inside the root. |
| `data-widget="<id>"` | Widget root marker. Names the widget for hydration, chrome lookup, and `X-FUI-Widget` on scoped RPCs. |
| `data-cui-drag-dismiss="true"` | On a widget root whose Definition has `DragDismiss=true` (e.g. `preset.BottomSheet`) or an intercepted overlay layer (`data-cui-intercept-as`). Driven by the demand-loaded `runtime/src/dragdismiss.js` module (the marker itself is the load trigger: present at boot for SSR-inlined sheets; dynamically-opened chrome and intercepted layers are caught by the MutationObserver scan). Drag starts only from the `data-cui-drag-handle` bar; for widgets, pointer Y movement translates down and closes on `pointerup` when distance > 80px or downward velocity > 0.5 px/ms; for intercepted bottom sheets, dragging up resizes up to `92dvh`, tapping toggles expanded/default height, and swiping down past 80px or flicking down closes the top layer through the history/leave-guard close path. Snaps back otherwise. While dragging, `data-cui-dragging` is set on the root (used by CSS to suppress conflicting animations). |
| `data-cui-drag-handle="true"` | On the visible handle bar of a drag-dismiss widget or bottom-docked intercepted overlay (`ScreenSheet`, or `ScreenDrawer` below `768px`). Shows a `grab` cursor at rest and `grabbing` while an ancestor carries `data-cui-dragging`. Pointer handling is delegated from the document. |
| `data-cui-dragging="true"` | Set by the `dragdismiss` runtime module on the widget root while a drag gesture is active, and removed when it ends. The widget stylesheet keys off it to suppress the entrance animation and transitions and to show the handle's `grabbing` cursor. The server never writes it. |
| `data-fui-lightbox-viewport` | Focusable image scroll region rendered by `ui.Lightbox`. Enter toggles zoom, including when pressed during the module's initial fetch. The focused region's arrow keys scroll a zoomed image. Outside the region, Left and Right still step the gallery. One-finger touch panning uses browser scrolling, and dragging the image with a mouse changes the same scroll offsets. Escape closes the lightbox. |
| `data-fui-lightbox-zoom-status` | The viewport's live status describes the current zoom as a localized percentage. It updates after a zoom gesture ends and when zoom resets. |
| `data-fui-zoomed` | Written by the lightbox module onto `[data-fui-lightbox-image]` above 1×. CSS removes the image's size caps so the viewport can scroll the enlarged image. Returning to 1×, using Prev or Next, closing, or resizing the window clears the marker and resets the scroll offsets. A direct `openWidget` call changing `src` on an open lightbox preserves zoom. |
| `data-cui-trusted` | Marks a server-emitted region as trusted to host the legacy `data-kiln-tool` click/submit delegators. Without this ancestor (or `<body class="kiln-app">`), the legacy delegator refuses to dispatch, preventing stored-XSS content from forging authenticated kiln-tool POSTs. Apply only to chrome you fully control. |
| `data-hui-sidebar` | On `headless.Sidebar`'s root div (rendered by `framework/ui.Sidebar`). The `headless-sidebar` module scopes collapse state and controls to this element (styling keys off `.fui-sidebar` classes). |
| `data-hui-sidebar-variant="<variant>"` | On the same root: the layout posture (`persistent`, `collapsible`, `off-canvas`, `auto-hide`). The module reads it to skip the collapse restore for off-canvas roots, which have no inline column to restore. |
| `data-hui-sidebar-collapse="<mode>"` | On the root of a collapsible sidebar: `auto` names the module-owned mode. Never a click target — the collapse BUTTON carries `data-hui-sidebar-toggle`, and a link click inside the nav is navigation, not a collapse. |
| `data-hui-sidebar-toggle` | On the collapse button. Toggling flips `data-collapsed` on the root, `aria-expanded` and the accessible name on the button, and persists under the storage key when the root carries one. |
| `data-hui-sidebar-storage="<key>"` | On a collapsible sidebar root with `SidebarCollapseAuto` (the zero value). Names the local-storage entry used to restore the collapsed state across navigation and reloads; the state is stored namespaced as `gofastr.sidebar-collapse.` + `encodeURIComponent(<key>)`; a value stored under the pre-namespace raw `<key>` is not read. A server-owned collapse state (`SidebarCollapseCollapsed`/`Expanded`, rendered as `data-collapsed` on the root) omits this attribute, which suppresses BOTH the hydration-time localStorage read and the post-toggle write: a per-user state restored from the database survives first paint on a device whose localStorage says otherwise, and no stale local value is written back. |
| `data-hui-sidebar-collapse-label="<text>"` / `data-hui-sidebar-expand-label="<text>"` | On the collapse button, always (the component resolved the words — `SidebarConfig.CollapseLabel`/`ExpandLabel`, else the i18nui defaults). The module uses the matching attribute when flipping the button's `aria-label` on a client-side toggle, so a host's custom wording survives interaction. |
| `data-hui-sidebar-group-toggle` | On a button-dialect group header (`SidebarConfig.GroupMarkup: SidebarGroupButton`). The sidebar module toggles `aria-expanded` on the button plus the `hidden` attribute on the element named by `aria-controls`. The default `<details>` dialect instead carries the disclosure hooks (`data-hui-disclosure` + `data-hui-disclosure-persist` with a per-group key). |
| `data-fui-z-tier="<tier>"` | Emitted by `framework/ui.Sticky` with the layering tier from `StickyConfig.ZIndexTier` (`sticky` default, or `dropdown`/`modal`/`popover`/`toast` matching the theme's `ZIndexSet` tokens). CSS-only consumer: the `ui-sticky` stylesheet keys `z-index: var(--z-<tier>)` off this attribute so a sticky toolbar can layer above/below other surfaces without bespoke CSS. |
| `data-cui-window-drag` | On any element inside a desktop-host window: marks the drag surface of a borderless (ChromeNone) window, the widget drag-handle pattern. The demand-loaded `desktop` module's delegated `mousedown` listener matches the click target (or an ancestor) against this attribute and calls `__gofastr.desktop.window.startDrag()`, which posts `{"type":"drag"}` through the WebView's `window.webkit.messageHandlers.gofastr` message channel rather than the HTTP bridge, because the native `performWindowDragWithEvent:` needs the still-current mouse-down event. In a plain browser (no message handler) the call is a no-op, so screens carrying the attribute render unchanged in `--serve` mode. Only a primary-button press drags, and never one on a control inside the region (`button`, `input`, `select`, `textarea`, `a[href]`, an editable `[contenteditable]`) or inside a `data-cui-window-no-drag` subtree, because the native host takes the mouse once a drag starts. |
| `data-cui-window-no-drag` | On an element inside a `data-cui-window-drag` region: a press on it or inside it keeps its click instead of starting a window drag. For clickable elements the built-in control list does not cover (a menu trigger, a `role="button"` div). |
| `data-cui-browser-zone="<zone>"` | On the marker `browserzone.Detect` renders: the IANA zone the server drew the page's times in, empty when it could not tell. The `browserzone` behaviour saves the browser's zone in the `gofastr_tz` cookie, which `browserzone.From(ctx)` reads, and refreshes the page once when it was drawn in another zone. |
| `data-cui-time-choice="zone\|hours"` | On a `<select>` or an element around one, from `browserzone.ZoneChoice()` or `browserzone.HoursChoice()`: a change saves the value in the `gofastr_zone` cookie (`browser` or an IANA zone) or the `gofastr_hours` cookie (`auto`, `12` or `24`), which `browserzone.With` reads, and refreshes the page, keeping the focus. While a form on the page has unsaved edits the page stays as it is, and the next one shows the choice. |
| `data-cui-confirming` | Set by the confirm module on a control while its confirm dialog is open, and removed once the caller has acted on the answer, when `gofastr:confirmed` fires on `document`. A live region or polled region holding one waits to redraw, so the form being asked about is still there to submit. |
| `data-search` / `data-search-loading` / `data-search-empty` / `data-search-all="<path>"` / `data-search-all-label` | On the listbox of a `ui.CommandPalette` with `Search`. The marker loads `battery/sitesearch`'s `sitesearch` module, which adds result rows (`data-search-result`) as the reader types, a disabled row in the loading or empty words while there are none, and, with `data-search-all` (`CommandPaletteConfig.SearchPage`), a last row opening that search page for the query, worded by `data-search-all-label` with `{{q}}` filled. Tests: `battery/sitesearch/parity_chromium_test.go`. |
| `data-search-page="<path>"` / `-query` / `-count` / `-one` / `-none` / `-more` / `-limit` / `-input` / `-status` / `-list` / `-pager` | On the `<section>` `ui.SearchResults` renders and its parts. The root names the page's path and the query the server rendered, the status words (`{{n}}`, `{{q}}`) and the page size; the parts mark the input, the status line, the result list and the pager. The marker loads `battery/sitesearch`'s `sitesearch-page` module. As the reader types it fetches the page's own render for the new query with the router's partial headers and swaps in the status, list and pager, never the input; the address follows with `_pushURL(url, {replace: true})`, and a submit runs at once instead of reloading. On a static export (`data-cui-static`) it ranks with `sitesearch-static`, draws the rows with DOM calls, runs a `?q=` from the address on load, and pages with a "more" button worded by `-more`. Without the runtime the form GETs the page and the pager links page it. Tests: `battery/sitesearch/page_chromium_test.go`. |
| `data-behavior="/__gofastr/widget/<id>.js"` | On a `[data-widget]` / `[data-component]` root: the behaviour script the runtime appends as `<script src>` on first hydration. **The runtime's most privileged attribute**: it is a script-loading sink, so the value is matched against exactly the shape `core-ui/component` emits and anything else is refused with a console warning. Never hand-write it. |
| `data-bind="<key>"` | Two-way input binding: the runtime mirrors the element's value into the named state key on `input`. |


For the authoritative list, grep `data-cui-` in
`core-ui/runtime/frag/` and `core-ui/runtime/src/`, and in the modules
registered beside Go components (`core-ui/live`, `core-ui/app`,
`framework/ui`, `framework/headless`). Adding a new attribute
requires updating the table above and a runtime test.

### Global document state (`__gofastr.doc`)

Persistent state on `<html>`/`<body>` (attributes, classes, and
runtime-created body children) goes through `window.__gofastr.doc`. Its
frozen `MANIFEST` enumerates every allowed name; the table below mirrors it
and `core-ui/runtime/doc_manifest_test.go` fails the build when they drift
(hard rule 5 applied to document-level state).

| Surface | Name | Writer | Consumer |
|---|---|---|---|
| `<html>` attr | `aria-busy` | core runtime during an in-flight SPA-nav fetch (`doc.setHtmlAttr`), removed when the nav settles | CSS progress strip and assistive tech region busy state |
| `<html>` attr | `data-color-scheme` | `colorscheme.js`, the synchronous `<head>` bootstrap (and theme toggle via `window.__gofastr_colorScheme.set`) | every `--color-*` token block; `<meta name="color-scheme">` mirrors it |
| `<html>` attr | `data-cui-os` | core runtime at boot (`doc.setHtmlAttr`) | `framework/ui.ShortcutHint` CSS picks ⌘ vs Ctrl glyphs |
| `<html>` attr | `data-cui-static` | static exporter (`framework/static.Builder`), server-side only | runtime static-mode guards read it at boot |
| `<html>` attr | `lang` | core runtime after an SPA swap (`doc.setHtmlAttr`), copying `data-cui-lang` | `documentElement.lang` for screen readers and indexers |
| `<body>` class | `cui-sse-down` | kiln dev-mode reload client (`kiln/live/reload.go`) on EventSource error | CSS connection-state styling (kiln panel dot) |
| `<body>` class | `cui-sse-up` | kiln dev-mode reload client (`kiln/live/reload.go`) | CSS connection-state styling |
| `<body>` singleton | `cui-backtotop-sentinel` | `headless-navigation` (`doc.singleton`): shared scroll sentinel for BackToTop | its own IntersectionObserver |
| `<body>` singleton | `cui-nav-toast` | core `_showNavToast` (`doc.singleton`): nav-failure / static-mode notices | `.cui-nav-toast` mini toast |
| `<body>` singleton | `cui-toast-fallback` | core `_fallbackToast` (`doc.singleton`): degraded toast region when `headless-feedback` fails to load | `data-cui-toast-fallback` fallback notices |

**Component-action attributes** (the compiled `data-action` family, distinct
from the `data-cui-*` runtime primitives above): `data-action="<name>"` on an
element inside a `[data-component]` binds the named compiled action to that
element's click (and `data-action-<event>` / `data-action-type` to
input/change/submit). `data-action-mount="<name>"` fires the named action
*once on hydration* (and again after each SPA nav): the hook a server-rendered
island uses to populate itself on load, since the other triggers are
user-event-driven. Any `data-param-*` on the element flows into the handler's
`params`. The action runs from the script compiled under the owning
`data-component` id: a screen with a `ComponentID() string` method compiles
its actions under that id, whether or not it has the rest of `app.ScreenSpec`
(a generated screen with no description has no `ScreenDescription`), and any
other screen under the id of its path. Covered by `core-ui/runtime/action_mount_e2e_test.go`. Markup inserted outside a navigation (an intercepted
route's overlay, an island swap, a widget's chrome) fires its mounts too,
each element once, through the `actionloader` module a page with compiled
actions loads (boot marks what its own pass fired). The module also
fetches the compiled action script of a component such markup brings (retrying one that
failed to load), then fires that component's mounts once it registers
(`core-ui/runtime/action_mount_inserted_e2e_test.go`,
`actionloader_inserted_e2e_test.go`).

**Response headers the runtime understands:**

| Header | Effect |
|---|---|
| `X-Gofastr-Push-State: <path>` | Apply via `history.pushState` once the RPC succeeded and its whole answer is read (URL update without re-fetch); see `data-cui-push-state` for a write that the browser refuses |
| `X-Gofastr-Partial: true` | Body is a screen-partial (used by the cross-page nav path) |
| `X-Gofastr-Swap: <layer key>` | Names the layout layer the partial body renders BELOW (see `data-cui-layout-key`). The runtime swaps the matching `data-cui-layout-slot` cell and records the key on the cache entry so a replay swaps the same cell. Emitted when the navigation request carried `X-Gofastr-From` and the two routes share an addressable chain prefix; a key the DOM doesn't have (deploy skew) makes the runtime recover with a full-page load. Absent → the body is bare screen content for the whole `<main>`. |
| `X-Gofastr-Envelope: 2` | Set when the partial body is a fills envelope: the seed island, then the primary `<template data-cui-fill>` (addressed by the bare swap key, no hash), then one template per kept-layer fill. Emitted only when the request carried `X-Gofastr-Fills: 2` and the render produced fills; otherwise today's body. |
| `X-Gofastr-Title: <text>` | Percent-encoded title: `decodeURIComponent` it, then set `document.title` after the partial swap. (It's encoded because HTTP header values are Latin-1; a raw UTF-8 title like `Docs — GoFastr` would otherwise arrive mojibaked as `Docs â GoFastr`. The server strips invisible/bidi codepoints — `core/textsafe` — from the screen title before this header and the full page's `<title>` element, so a title computed from loaded data cannot reorder or salt the tab readout. An untitled screen's header carries the app name, the title its full document gets.) |
| `X-Gofastr-Invalidate: <JSON string array>` | Evict entries from the SPA screen cache. Read on a 2xx answer to an RPC, widget RPC, intercepted overlay, toggle/optimistic action or sortable reorder, and on a navigation answer (partial or full shell) of any status; never on a poll reply. `"/orders"` drops that pathname **and** every cached query variant (`/orders?page=2`, …); `"/orders?page=2"` drops exactly that entry; `"*"` clears the cache. No prefix matching: `"/orders"` never touches `/orders/42`. Applied before `X-Gofastr-Location`, so a mutated-and-redirected response evicts first and the redirect target is fetched fresh. Set from Go with `ui.InvalidateScreens(w, paths...)` (accumulates like `AddToast`). |
| `X-Gofastr-Sortable-Version: <token>` | Percent-encoded: `decodeURIComponent` it. On the 2xx that accepts a sortable move, every list of the move's group (the list alone when ungrouped) still holding the token the move sent takes it as its `data-hui-sortable-version`; on a conflict-refresh response, the refreshed list takes it with its rows. A list holding another token keeps it, a value that does not decode is ignored, and a 409 never renews. Set from Go with `ui.RenewSortableVersion(w, version)` (or `headless.RenewSortableVersion`). |
| `X-Gofastr-Document: <URL>` | Load the URL as a page (`location.replace`) and swap nothing. uihost sends it with a 200 and no body when a screen policy redirects a runtime fetch to an absolute http(s) URL: a nav partial, or the whole-page fetch of a cross-chain navigation (told apart from a document load by `Sec-Fetch-Mode`). fetch follows a 303 itself, and a site that refuses CORS, an identity provider's login for one, fails it. Anything but an `http://` or `https://` URL fails the navigation instead. A relative target keeps `X-Gofastr-Location`. |
| `X-Gofastr-Session-Expires-In: <seconds>` | On a prefetch answer (`X-Gofastr-Prefetch: 1`) with a live session: the whole seconds until the session token stops verifying. The preload cache drops the entry then if that comes before its 30-second TTL, so a click after the session ends fetches the page (and uihost re-mints the session) instead of painting a page whose islands, actions and SSE would answer 401. Relative, so the browser's clock does not matter. An answer without it keeps the TTL alone. |
| `X-Gofastr-CSS: <utf16Len>; names=<a,b,c>` | Emitted only by `UIHost.writePartialCSSHeader` on partial responses when the client opted in with `X-Gofastr-Styles: <loaded-names>` (or `-` when none). The server prepends the missing layered (`!IsUnlayered()`), relative-URL-free registry stylesheets ahead of the partial HTML/envelope body and sets `<utf16Len>` to their exact UTF-16 code-unit length. Before HTML parsing, `_adoptPartialCSS` in `frag/nav.js` (the sole audited Constructable Stylesheet sink, enforced by `core-ui/check.LintAdoptedStylesSinks`) slices `0..<utf16Len>` into `new CSSStyleSheet().replaceSync()` + `document.adoptedStyleSheets`, records `names` in `_pendingLinks`, and passes the remainder to the swap path — eliminating post-navigation CSS round trips without `<style>` CSP violations while keeping `@layer gofastr-kit` below `#cui-app-css`. Browsers without Constructable Stylesheets and unlayered owned styles fall back to one bundled `/__gofastr/comp-bundle.css?names=...&strict=1` `<link>` before `#cui-app-css`; `strict=1` rejects partial-unknown or relative-URL sets so those fall back to per-sheet `/__gofastr/comp/<name>.css` links while `_sheetsFor` continues awaiting them. |
| `X-Gofastr-Widgets-Global: 1` | Emitted on `/__gofastr/widgets` when `widget.AllGlobal()` is true (no widget uses `.Pages`/`.PagesPrefix`/`.PagesMatch`, `.ListedFor`, `RequireAuthenticated`, or `RequireSession`). Once boot catalog parsing and initialization succeed, soft navigations skip re-fetching `/__gofastr/widgets?page=...` and reuse the boot catalog for `_catalogPass` and deep-link sync. |
| `X-Gofastr-Poll: 1` | Sent on every `data-cui-poll` region fetch (in addition to `Accept: text/html`) so server middleware such as `battery/telemetry` can distinguish passive background polling from user page views without relying on URL conventions alone. |

Headers described with the feature that uses them: `X-Gofastr-Location`
and `X-Gofastr-Toast` (form submissions, below), `X-Gofastr-Overlay`
(`data-cui-intercept-as` above), `X-Gofastr-Transition`
(`data-cui-vt-kinds` above), `X-Gofastr-Poll-Stop`
([reactivity](reactivity.md)) and `X-Gofastr-Live-Changes`
([live data](live-data.md)). Three more pass only between uihost and the
runtime: `X-Gofastr-Session` carries a re-minted session's ID,
`X-Gofastr-Tab` names the viewer a partial was rendered for, so a page
leaves the event stream it shared as someone else, and a 409 with
`X-Gofastr-Part-Reset` makes the page re-request a deferred part or reload.

**Layer-key encoding.** `X-Gofastr-Swap` percent-encodes C0 control bytes,
DEL, non-ASCII bytes and literal percent signs. Decode it once with
`decodeURIComponent` to recover the DOM's layout key.

**Deploy skew: `X-Gofastr-Markup`.** Every navigation request the
runtime makes (the click's partial fetch, the envelope navigator,
prefetch, intercepted overlays) names the markup generation its kernel
reads in `X-Gofastr-Markup` (`window.__gofastr._markup`,
`runtime.MarkupVersion` in Go: generation 2 is the current `data-cui-*`
spelling). A tab opened before a deploy keeps its
runtime, and markup that kernel cannot read leaves every interactive
marker dead: a `data-cui-rpc` form submits as a native GET with its
fields in the URL. When a browser script fetch (`Sec-Fetch-Mode` of
`cors`, `same-origin` or `no-cors`) names another generation or none,
uihost answers 409 with an HTML partial at the swap key the live DOM
holds, carrying a `<meta http-equiv="refresh">` to the destination and
a reload link. Every runtime applies an HTML partial the same way, so
inserting it starts the browser's own navigation and the destination
loads whole with the current runtime. A request without Fetch Metadata
(curl, a Go test, a browser older than Safari 16.4) gets the ordinary
partial. An old runtime's cross-chain navigation fetches the whole
document with no navigate header, which the server cannot tell from app
code fetching a page, so it is not covered. Bump the generation in
`frag/kernel.js` and `core-ui/runtime/markup.go` together when the
attribute vocabulary changes again.

**Screen cache + invalidation.** The router keeps a 20-entry LRU of
rendered screens keyed by `pathname+search` (the initial page included)
so back/forward is instant. Screens that display live server state that
changes without a local mutation opt out via `app.NoScreenCache()` /
`Screen.WithNoScreenCache()` (manifest field `noCache: true`): neither
navigator writes them to the screen cache and `preload` skips them, so
every navigation fetches fresh server HTML. When a `data-cui-poll` region
applies a changed reply, it also evicts the current page from the screen
cache so navigating away and returning does not replay the pre-poll copy.
Eviction never re-renders the visible page.
An RPC that changed what the *current* screen shows should return island
HTML or use `data-cui-rpc-navigate`: that updates what the reader sees.
The cached copy of that screen is the runtime's to drop. A successful
`data-cui-rpc` (in a widget too) or toggle/optimistic action whose
method is not `GET` evicts the page it ran on: the URL when the request
was sent, as that exact entry, or as every query variant when the URL
has no query, on every locale. Back to that page then fetches it,
instead of replaying the copy fetched before the write. A `GET` RPC is
a read and evicts nothing, so a pager or sort island that wants Back to
replay its page from the cache sends `GET`; sent as `POST`, its Back
fetches. The header exists for screens you
are **not** on (an admin action that stales `/pricing`, a create that
stales every page of a list). The JS mirrors are
`__gofastr.invalidate(...selectors)` (same selector rules as the header)
and `__gofastr.refresh()` (re-fetch and re-render the current screen,
bypassing the cache; when nothing on the page holds focus, it moves
none). A forced fetch (`refresh()`,
`navigate(path, {force: true})`, `data-cui-rpc-navigate`) joins a
navigation already fetching the same path, never one replaying a cached
or prefetched copy: that copy is what the force exists to replace. Scope is per tab: the header only reaches the tab
whose request carried it, and an evicted entry costs nothing until that
tab actually navigates; surfaces that must stay fresh across tabs
belong on the polling rung (`data-cui-poll`), not on cache eviction.
Iframe embeds have no screen cache, so the header is a no-op there.

**Keyboard containment.** Widgets, intercepted drawers, trap disclosures
and responsive pane overlays move focus one control at a time on Tab and
Shift+Tab, wrapping at either end. Tab reaches controls in open shadow
roots, embedded frames and media players. The browser handles movement
between fields in native date and time inputs. Radios with the same name
and form owner in one tree share one stop, the checked radio or the first
available one.

An intercepted drawer or sheet makes the page behind it inert (removing
it from focus and assistive technology while allowing modal dialogs to
escape) until the last layer closes. Isolation exempts selected direct
children of `body`, including dialogs, popovers, live regions, toast
stacks and supported widget portals. Notification regions nested inside
isolated page content inherit `inert` until isolation ends.

A negative `tabindex` excludes every element type, including native links
and form controls. Normalization uses
the browser's numeric `tabIndex`, so values such as `-7` and ` -12 ` are
excluded too. Explicit `autofocus` and programmatic focus targets remain
separate from the sequential Tab order.

**Same-destination navigation.** `__gofastr.navigate(path)` compares the
resolved same-origin URL, including its query and fragment, with the current
URL before writing history. An identical destination is a no-op, including
an equivalent absolute URL. Changing or removing a fragment is a distinct
navigation. `{force: true}` still fetches again and replaces the current
entry when the complete destination is unchanged.

`navigate()` resolves `path` once, against the document base, before it
writes history: `?p=2` and `sub/page` name the URL a link with that
`href` would. The fragment rides the URL, where the scroll after the
swap reads it. The router's own path never holds one:
`__gofastr.currentPath`, the screen-cache key and `gofastr:navigate`'s
`detail.path` are `pathname+search`, whether the page was reached by a
link, `navigate()`, a `data-cui-spa` GET form whose action carries a
fragment, or an `X-Gofastr-Location` redirect to `/b#frag`. An in-page
`#anchor` link on a page reached any of those ways fetches nothing.

Combobox link options commit their input value and close their list even
when the link router has already claimed the click. They do not start a
second navigation or bypass a cancelled `gofastr:beforenavigate` event.
Keyboard picks, and clicks the router has not claimed, navigate once
through the picker instead.

**Cancelling a navigation (`gofastr:beforenavigate`).** The router
dispatches this cancelable event on the anchor element (`bubbles`,
`cancelable`, so a `document`-level listener sees it and `target` is the
link) immediately before committing an intercepted click — after every
fall-through check, so it fires only for clicks the router would
actually handle. `detail` carries `href` (the raw attribute value),
`path` (the resolved path+search the router would navigate to), `hash`
(the `#fragment`, `''` when there is none), and `anchor` (the element).
A listener calling `preventDefault()` on it claims the click: the
router still suppresses the browser default (a cancelled click never
becomes a hard page load) and then does nothing — no `pushState`, no
partial fetch, no intercept overlay. This is the supported way for
userland to take over a link (e.g. smooth-scroll to an in-page section)
instead of racing the router with a capture-phase click listener. The
event does NOT fire for clicks the router ignores: modifier-key clicks,
external / `mailto:` / `tel:` links, `<a download>`, non-`_self`
targets, unknown routes, `data-cui-rpc` anchors, clicks a listener
that ran first already `preventDefault()`ed (a listener on the anchor
or any element below `document` runs before the router's delegated
listener, and the router then leaves the click alone), and links to
the current path. A link to the current path with a `#fragment` falls
through to native hash behavior; one without a fragment, including a
repeat click on a link whose navigation is still loading, is
suppressed and does nothing, never a whole-document reload.

The framework's own listener on this event is the leave guard: a form
marked `data-hui-leave-guard` with unsaved edits makes a
router-intercepted link that would discard it ask first (see the
attribute table), declining by calling `preventDefault()` — the router
stands down exactly as it does for a userland listener. A link that
opens an intercept layer over the form discards nothing and does not
ask.

A declined link also invalidates pending navigation work, so an earlier
overlay response cannot mount behind the confirmation dialog. Cancel
keeps the dirty pane in place; Discard retries the original scoped move
without an intervening pane changing which edits it discards. A declined
close or post-save return also invalidates pending pane opens and query
replies before asking. Discard closes the captured pane, not a new top
layer, and a cancelled dialog preserves its original form and edits.
If a page navigation is already in flight, the decline also restores its
prior URL and router path and clears its navigation busy markers. Its late
response cannot replace the guarded form.

**Guarding departures (`__gofastr.guardNavigation`).**
`gofastr:beforenavigate` covers one source, a link the router takes, and
only a synchronous answer. Code that has to finish something before the
page goes away (flush a draft to durable storage, ask in its own dialog)
registers a navigation guard. Every managed departure asks the guards
before it discards anything: a link, `navigate()`, Back and Forward, and
the intercept stack's own moves. The guards live in the `navguard` demand
module, and nothing loads it on its own. Without it a page pays only for
core's two seams and the history entry tags (below), which core writes
either way.

```js
await __gofastr.loadModule('navguard');
const stop = __gofastr.guardNavigation(async (nav) => {
  if (!editor.dirty || !nav.affects(editor.root)) return true;
  return editor.checkpoint({ signal: nav.signal }); // resolves true or false
});
// When the editor unmounts:
stop(); // safe to call more than once
```

- A guard returns `true` or `undefined` to allow, `false` to deny, or a
  promise of either. A throw, a rejected promise, or a returned object
  whose `then` getter throws denies; the error is logged with
  `console.warn` and reported as `'error'`, and a Back or Forward is put
  back as on any denial.
- Guards run in registration order, one at a time: a guard is asked only
  after every guard before it allowed, and the first denial ends the
  decision. Order comes from registration alone, never from listener
  order or from which package replaced a router property last.
- `guardNavigation(fn)` returns a disposer. A second call does nothing.
  Disposing a guard while its own answer is pending cancels the attempt:
  the move does not run, and the report says `'disposed'`. A guard
  disposed before its turn is skipped; one registered during a decision
  is first asked on the next move.
- With no guard registered, or when every guard allows synchronously,
  the move runs in the same tick it did before the module existed. A
  move that discards nothing is not asked about: an intercept layer
  opening over the page, a layer refused at the stack cap, a URL-only
  write such as `replaceURL()`.
- There is no timeout and no bypass. A guard that never settles keeps
  the page where it is until the reader makes another move, which
  supersedes the attempt. `navigate(path, {force: true})` asks like any
  other navigate; `force` only skips the cache.

The attempt a guard receives is frozen:

| Field | Meaning |
|---|---|
| `id` | A number unique to the attempt, increasing over the page's life. Not consecutive: moves the guards are not asked about take ids too. |
| `intent` | `'push'` (a link, `navigate()`), `'replace'` (`navigate(path, {replace: true})`, or a forced navigate to the current path), `'traverse'` (Back, Forward, `history.go`), `'overlay'` (a move inside an open intercept stack: Esc, the backdrop, the close control, Back or Forward between layers, a pane's query link, a save returning to a layer). |
| `from` | `{url, entry}`: the absolute URL of the page the move leaves and the key of the history entry it shows (see "History entries" below). |
| `to` | `{url, entry}`: the destination's absolute URL, and the key of its entry when that entry already exists (a traversal); `entry` is `null` for a push or a replace, and for an entry no router wrote. |
| `delta` | The history distance of the move (`-1` for one Back, or for an Esc that closes one layer), or `null` when it is unknown or the move is not a history move. |
| `signal` | An `AbortSignal`. It aborts with `'superseded'` when a newer move replaces the attempt and with `'disposed'` when the guard being waited on is disposed. An aborted attempt's late answer is dropped and never authorizes a later move. Aborting undoes nothing a guard already did: a checkpoint it wrote stays written. |
| `affects(node)` | Whether the move discards `node`. A page move discards everything; an overlay move discards only the layers it closes or re-renders. |

**History entries.** Where the browser has the Navigation API, `entry`
is the entry's `key`. Elsewhere it comes from the tag core writes on
every history entry it makes: `history.state` carries `__fui` (the
entry's id) and `__fup` (`[numbering, position]`), and `entry` is
`numbering:position:id`. A push gets a new id one position past the
entry it leaves, in that entry's numbering. A replace keeps the entry's
id, its position and the rest of its state. When the router lands on an
entry without a tag (the document's first entry, an entry that code
outside the runtime wrote), it adopts it: the entry keeps its state, and
its id if it has one, and starts a numbering of its own (a random number,
position 0), so no position is guessed. The tags live in `history.state`
and survive a reload. Two entries are a known distance apart only when
they share a numbering. One URL can name several entries (the same page
visited twice), so a guard that tracks entries compares `entry`, never
`url`. Code that writes `history.state` itself keeps the tags by
spreading the state it replaces (`{...history.state, mine: 1}`). A foreign
push writes its own state, never a copy of core's entry tags: copying
those tags would give two entries one identity.

**Back and Forward under a guard.** When `popstate` fires the browser has
already moved its history, but the router has swapped nothing. A move
the guards allow synchronously goes straight on. Otherwise the module
undoes the traversal at once and takes the browser back to the entry the
page still shows: by key with the Navigation API
(`navigation.traverseTo`), and without it (Safari before 26.2, Firefox
before 147) by `history.go(-delta)`, the distance read off the two
entries' tags. That entry returns with its own state, not as a new entry
carrying a copy of its URL. The leaving page's DOM, inputs, focus and
scroll stay as they were. On allow the module goes to the destination
entry again (by key, or by its distance), and that landing goes on to
the router, the leave guard and the intercept stack without a second
ask. On denial the page stays on its own entry and the move is reported.
A landing counts only on the entry the module was heading for, so a Back
the reader makes meanwhile is never taken for the undo. No entry is
added, dropped or rewritten, and nothing reloads. While one of the
module's own traversals is in flight, a new link or `navigate()` is
refused (reported as `'pending'`) and `replaceURL()` returns `false`,
because a write from the wrong entry would cut off the forward history
being restored; a Back or Forward made during it is overtaken by it.

**When there is no known way back.** The module cannot measure the move
when the landing has no tag (an entry that code outside the runtime
wrote), when the two entries are in different numberings (an entry the
browser makes for a `#fragment` jump starts a numbering of its own, so a
move of more than one step across it is unknown), when
`navigation.traverseTo` throws or its commit rejects, or when a fallback
`history.go` does not reach the entry (a few tries, 2 seconds each).
Nothing is
pushed and nothing is cut off then: the browser stays on the landing
while the page stays on the entry it shows, with the destination's URL
in the address bar while the guards decide. On allow the landing goes on
to the router. On denial the module replaces that landing, and only it,
with the page's URL; the landing keeps its own state and identity (it
never takes the id of the page's entry), every other entry stays where
it was, and the report's reason is `'unknown'`. An allowed move whose
destination cannot be reached after the undo has landed leaves the page
where it is and also reports `'unknown'`.

Inside an open intercept stack the guards are asked with intent
`'overlay'`, and `affects` is true only for the layers the move closes
or re-renders. A Back between layers, or back to the page under the
stack, is undone the way the stack always undid one (its entries carry
their positions), and the approval is bound to the entry the retry
lands on, so no other landing can use it. A Back or Forward that leaves
the stack for some other page (Back past the page under it to an
earlier one) is asked as `'traverse'` and undone and replayed like a
page traversal, by key or by the tags' distance: the stack's entries
carry core's tags too. A page link clicked inside the stack is asked
once, before the stack walks back out of history to the page under it.

| Departure | Asked | Notes |
|---|---|---|
| A link the router takes | `'push'`; `'overlay'` for a pane's query link inside a stack | After `gofastr:beforenavigate`: a cancelled event never reaches the guards. |
| `navigate()` | `'push'` or `'replace'` | Also a `data-cui-spa` GET form, a save's `data-cui-rpc-navigate`, and an RPC button or toggle whose answer redirects (asked after the write). A `navigate()` to a document boundary is asked before the document load. |
| Back, Forward, `history.go` between router pages | `'traverse'` | Includes entries that survived a reload of this document. A move that changes only the fragment is not asked. One that changes only a pane's or a widget's deep-link query loads nothing, but it can close that pane and drop a form in it, which the guards cannot see: it is asked as a page move, and `affects()` is true for every node. |
| Moves inside an intercept stack | `'overlay'`; `'traverse'` for a Back or Forward that leaves the stack for a page other than the one under it | |
| A redirect inside a partial navigation | no second ask | The move was asked once; the redirect leg replaces its entry. |
| An intercepted POST or JSON form whose answer redirects | no | The runtime loads the target as a new document after the write. |
| `refresh()`, `invalidate()` | no | They re-render or evict in place. |
| URL-only writes (`replaceURL()`, pagination, widget deep links, `X-Gofastr-Push-State`) | no | They record state; nothing departs. A later Back or Forward across their entries is asked like any other. |
| Reload, tab close, the address bar, external links, links marked `data-cui-nav="off"`, document-boundary links | no | Browser loads; only `beforeunload` can prompt. |
| Back or Forward onto an entry of another document | no | The browser loads that document, or restores it from the back-forward cache. |
| `history.pushState` from code outside the runtime | the write is not asked | A later Back or Forward onto that entry is asked as `'traverse'` when its URL differs from the router's page. The entry has no tag, so the move has no known way back (see above). |

A blocked move dispatches `gofastr:navigateblocked` on `window`, with
`detail: {attempt, reason, error}`. `reason` is `'denied'`, `'error'` (a
guard threw or rejected, and `error` holds what it threw), `'disposed'`,
`'pending'`, or `'unknown'` (refused with no known way back, as above;
`error` holds a guard's throw if one caused the refusal). A superseded
attempt does not report: the newer move replaced it. A denial leaves the page interactive, so a guard that wants
to tell the reader why says so itself or listens for this event.

Order with the older hooks: `gofastr:beforenavigate` listeners, the leave
guard's link ask among them, run before the guards, and so does the
leave guard's ask on a `data-cui-spa` GET form. On Back, Forward and the
stack's moves the guards run first and the leave guard after them. A
leave-guard Discard makes the move again, which asks the guards again:
with the kit's themed dialog a guard is asked twice about one Back the
reader discards, once before the dialog and once for the replay. When
the leave guard itself declines a Back or Forward, its own repair
applies, as without this module: back by the distance its own tags
give, or, when it has none, a push of the page's URL again.

A host shell that held a departure by wrapping `_interceptPopstate` or
`_pushURL` registers a guard instead, and no package needs to replace a
router property to take part. The guards see the departures those
wrappers saw (Back and Forward, the stack's moves, the router's own
pushes) and links and `navigate()` besides. They are not asked about
URL-only writes, which a `_pushURL` wrapper also saw: pagination, deep
links, `X-Gofastr-Push-State`, `replaceURL()`. A shell that rewrote the
address with `_pushURL(url, {replace: true})` calls `replaceURL(url)`.

**Rewriting the address (`__gofastr.replaceURL(url)`).** Replaces the URL
of the history entry the browser is on, and does nothing else: no fetch,
no `gofastr:navigate`, no guard asked, no view transition. The page, its
scroll position and focus, and the entry's id, position and every other
key on its state stay; `__gofastr.currentPath` follows. Inside an open
intercept stack the top layer's entry takes the URL and `currentPath`
stays on the page under the stack, as for every URL write there. It
returns `true` once written, and `false`, with nothing written, for a URL
on another origin (a `javascript:` URL included), a path outside the
app's base, one in another document (another locale, or a route with
other document scripts), or a write the browser refuses (Safari limits
how often a page may write its history). With the `navguard` module
loaded it also returns `false` while a guarded Back or Forward is
unresolved. A later Back or Forward from the rewritten entry is measured
like any other, because it is the same entry.

**Active-link highlighting.** After every navigation (and at module
load) the idle-loaded `activelink` module walks every `nav a`, plus any
`<a>` carrying `data-cui-match-prefix` or `data-cui-activelink` outside a
nav, with an `href` and tags the one matching the current path with
`aria-current="page"` and the `active` class — the value is `page`, the
ARIA-correct value for a page link, NOT `true`, so
`[aria-current="true"]` selectors do not match it. A widget root
announced by `fui:widget-open` gets the same sweep, scoped to that
root: the sidebar's phone drawer is fetched after load and rendered
with no current path, and no navigation follows its mount. Clearing is
ownership-based: a link loses both when it carries the module's own
`.active` class, the `data-cui-activelink` handover or the
`data-cui-match-prefix` handover — those attributes are the contract
by which a server-rendered first-paint mark (`ui.Sidebar`'s
`CurrentPath`, an exact-match `aria-current`) becomes activelink's to
move, so a kept sidebar never shows two lit entries after a client
navigation. `headless.Sidebar` marks every leaf `data-cui-activelink`
because the module loads idle: a navigation can land before it ever
stamped the old link, and only the handover tells it the stale mark is
its own. On a document that has not navigated client-side, the load-time
sweep stamps matches and leaves `data-cui-activelink` marks alone (so
the server's `Active` on a detail page or an ordinary screen URL with a
query keeps its mark), except inside a query-defined tab strip (where
competing or stale query-less tab marks for the current path are
cleared) or a `SectionMenu` enforcing a single winner. A link with none of the three (pagination's
`aria-current="page"`, server breadcrumbs, hand-set state) keeps
whatever it carries: the sweep sets and clears only what it owns.
Marking a link current also opens its closest
`details[data-hui-sidebar-group]` ancestor, so a collapsed sidebar
group opens for its current child with no request. Left completely
untouched (neither set nor cleared): href-less links (server-managed),
links inside a rail nav (`data-hui-rail`, whose links carry `.is-active`,
never `activelink`'s `.active`, so the sweep's strip branch never
touches them), and links carrying `data-cui-activelink-skip` (the
opt-out for a current-state owned by app code or a hand-set attribute).
`data-cui-match-prefix` opts a link into segment-prefix matching: the
attribute's VALUE, when non-empty, names the prefix (a link can own a
section it does not live at — `framework/ui.Sidebar` emits its items'
`MatchPath` there, so a section stays lit across client navigations
into it); an empty value, or `true`, falls back to the href. `/docs` lights up on
`/docs` and `/docs/getting-started`, never on `/docs-old`.

**Deferred parts announce themselves (`gofastr:fill`).** When a
route's outlet defers (`app.OutletOptions.Deferred`, the manifest's
`deferred` list), its fill travels as its own part request
(`X-Gofastr-Part`) beside the page fetch, and the runtime dispatches
`gofastr:fill` on `window` once per applied part, right after its DOM
lands: `detail` carries `addr` (the fill's `data-cui-outlet` address),
`path` (the destination path), and `t` (`performance.now()` at apply
time). A part arrives well after `gofastr:navigate` (which fires with
the page commit), so this event is the supported hook for "the
activity panel landed 700 ms later" UI — no MutationObserver
heuristics. (Streaming was the old transport for this; it is gone —
Chrome keeps no body in DevTools for a fetch read through a stream
reader, and a navigation's requests must be inspectable.)

**The widget catalog announces itself (`gofastr:widgets-synced`).**
The widget catalog (`/__gofastr/widgets`) is fetched at boot and again
after each `gofastr:navigate`. When one page's pass settles (the
widgets it mounts and the deep-link opens `_syncDeepLinks` starts have
settled, or the fetch failed) the runtime dispatches `gofastr:widgets-synced` on `window` with `detail.path`, the
page the pass was for (its path, without the query string; the catalog's
`?page=` names the same path). The static-export runtime fires it too, after
its boot and after each navigation's re-mount. It is the hook for "the
widgets on /b are in"; a test waits on it rather than counting calls.

**The flow for an in-page update** (e.g. clicking "page 2" on a pagination island):

```
[click]
  → button has data-cui-rpc="/island/customers/page" data-cui-rpc-method="POST" data-cui-rpc-signal="customers-rows"
  → runtime POSTs {"page": 2}
  → server handler computes new rows, renders HTML, returns it
  → runtime treats the response body as the new value of signal "customers-rows"
  → every node with data-cui-signal="customers-rows" data-cui-signal-mode="html" gets innerHTML replaced
  → no URL change, no <main> swap, no other DOM touched
```

---

## Forms

A successful RPC waits for its success toast before navigating. If the form
submits again during that wait, the older request does not navigate.

**Default: forms behave like standard HTML forms.** The runtime only
intercepts a form when you explicitly ask it to, so auth flows,
file uploads, password-manager UX, and Location-follow redirects
work the moment you drop a `<form>` into the page.

### When the runtime intercepts

| Trigger                                | Body sent by runtime                              | Server reads via                    |
|----------------------------------------|---------------------------------------------------|--------------------------------------|
| `enctype="application/json"`           | `application/json` of every form input; a name that repeats (a checkbox group, a multi-select) is an array, and a hidden input paired with one checkbox is one value | `json.NewDecoder(r.Body)`            |
| `data-cui-spa` (no/urlencoded enctype) | `application/x-www-form-urlencoded`               | `r.ParseForm()` + `r.PostFormValue`  |
| `data-cui-rpc="/some/endpoint"`        | Per the RPC contract (see [Runtime primitives](#runtime-primitives-the-wiring) and [widgets](widgets.md)) | RPC handler |

An intercepted plain form that POSTs is held while its request is in
flight, as a `data-cui-rpc` POST form is: a re-submit of the payload
already out is dropped (a double click creates one row), a changed one
is sent when the first answers, and the form reads `aria-busy="true"`
meanwhile. A request with no answer after 30 seconds lets the form go.
Other methods replace state, so each submit is sent.

Every other form, with no special attribute and the default or
`multipart/form-data` enctype, is **NOT intercepted**. The browser
submits it the standard way: POST body matches enctype, Set-Cookie
headers apply, 303→Location is followed, file inputs upload natively.

A form's `action` names a handler registered for its method, never a
bare screen path. A screen answers GET and HEAD: any other method to a
screen path that no route takes is a **405** with `Allow: GET, HEAD`
(OPTIONS: 204 with the same `Allow`), and the screen's policy and
`Load` never run and no session is minted. An intercepted form gets the
405 as a refusal and toasts its status. A route registered at the
screen's path (`r.Post("/contact", h)`) wins its method; see
[ui-wiring](ui-wiring.md) → "Posting a form to a screen's own path".

### Server redirects (after intercept)

When the interceptor IS active and the handler responds with a `30x`
+ `Location` header, the runtime loads the location as a new document
(`window.location.assign`): the target may not be in the SPA route
table, and the load resets the SSE connection the way a native form
submit would. For the non-intercepted default path, redirect-following
is the browser's own job, same result. That load comes after the write
and does not ask the navigation guards: a guard that must run before a
form leaves the page acts before the submit, not on the redirect.

A location on the page the form is on, under any query, keeps the
reader's place: the runtime moves the address and reloads, so
`?notice=saved` shows without a jump to the top. Any other location
starts at its top.

An answer that is not a redirect is handled as on a `data-cui-rpc`
form. A refusal (non-2xx) renders the server's validation envelope
(`{error, fields}`, the one error envelope every route answers with)
into the fields through the `formerrors` module. A field loses its
error once the reader changes it. When no field matches, the message is
the form's last line, or a toast when that line would be out of sight
or the form has nothing to type into. A 2xx answer delivers its
`X-Gofastr-Toast` and `X-Gofastr-Invalidate` headers. Every intercepted
submit carries the page's `<meta name="csrf-token">` as `X-CSRF-Token`,
since a JSON body has no form field for `middleware.CSRF` to read.

<!-- gofastr:compile
import "net/http"
var w http.ResponseWriter
var r *http.Request
-->
```go
http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
```

The redirect rule above is the intercepted plain form's (`enctype="application/json"`,
`data-cui-spa`), whose redirect is its post/redirect/get answer. Every
other runtime fetch reads a followed redirect as **no answer**. fetch
follows a 3xx itself, so a request whose answer was a redirect (an
expired session sends it to the sign-in page) resolves with a 200 for
another URL; `response.redirected` is the only sign. The runtime never
takes that body as the request's own:

- **`data-cui-rpc` and optimistic actions** fail. No success effect
  runs, no success toast, no `data-cui-rpc-navigate`, and the response
  signal reads `{ok: false, status: 0}`. An optimistic action rolls
  back. A **form** stays where it is with what the reader typed
  (`gofastr:formresult` reports `ok: false`, so a leave guard keeps the
  form dirty) and toasts `runtime.submit_failed`: navigating away would
  throw the input away. When no answer came at all, the toast stays until
  it is closed or a later submit is answered, and adds `runtime.submit_lost`: the form may have gone
  through, so the reader checks before sending it again. When the browser knew it had no
  connection as the submit went out, it adds `runtime.submit_offline` instead: nothing was sent. **Anything else** (a button, an optimistic
  toggle) hands the redirect target to the client navigator, so a
  same-origin sign-in page opens with no reload and another origin
  loads as a document. Answer a successful RPC with a 2xx, never a 3xx.
  To move the reader after it, name the destination on the element in
  `data-cui-rpc-navigate`; the RPC path does not read
  `X-Gofastr-Location`.
- **Passive fetches** swap, parse and cache nothing: region and widget
  poll (a failed poll, so it backs off), widget chrome (a failed open)
  and state, widget discovery, `fetchPage` and server actions (empty
  and `null`), deferred parts (the slot is restored), the SSE session
  re-mint, and the desktop bridge (the call rejects). The embed
  handshake's exchange and content fetches refuse redirects outright.
- Headless behaviours follow the same rule: a sortable reorder whose
  commit redirects reverts, its conflict refresh mounts nothing, and a
  selection Copy fails.

### Cookie-set + redirect: the canonical auth flow

```go
// /auth/login form handler; battery/auth ships this out of the box.
http.SetCookie(w, sessionCookie)
http.Redirect(w, r, successRedirect(r, "/"), http.StatusSeeOther)
```

The browser stores the cookie and loads the redirect target as a new
document, whether or not the form is intercepted, so a form POST to
`/auth/login` from an SSR login page needs no client-side glue in the host.

## Heavy-JS plugin markers

Pages that mount a sandboxed heavy-JS plugin (see
[plugin-platform](plugin-platform.md)) carry a mount marker emitted by
`framework/pluginhost.MountMarker`: `data-fui-plugin="<name>"` with
`data-fui-plugin-docid`, `data-fui-plugin-doc` (server-rendered initial
JSON), `data-fui-plugin-minheight`, and `data-fui-plugin-capabilities`
(the grant set, `resource:verb` grammar). An optional
`data-fui-plugin-fallback` wrapper (from `MountConfig.Fallback`) holds a
server-rendered node the broker shows while the frame loads and swaps
back to on `bootError`, so a dead frame degrades to static output. These
are scanned by the plugin host broker: a separate script served at its
own route, NOT part of `runtime.js` or its budgets. Plugins may add
namespaced extras (the wysiwyg editor adds `data-fui-plugin-for` naming
its hidden form fields); those are documented by the owning plugin.

---

## Registered behaviours

A package can register its own runtime module beside its stylesheet:
`registry.RegisterBehavior(name, js, registry.Markers("[data-x]"))`.
Add `registry.LazyLoad(registry.LazyIdle)` when the control must work
before the reader acts on it, such as one that restores a saved value, so
a screen with `app.LazyJS` loads it at `idle`. Use `registry.LazyEager`
when something the reader does before the JS is in would be lost and
change what a form sends: a screen that holds such a control does not use
`app.LazyJS` at all. Selectors after the class, as in
`registry.LazyLoad(registry.LazyIdle, "[data-x-saved]")`, limit it to the
markup that needs it. A `keydown` interaction implies `LazyIdle`, unless
its `Scope` starts inside an open widget
(`[data-cui-widget]:not([hidden])`).
The host serves it at `/__gofastr/runtime/<name>.js?v=<hash>` and lists
it in the module manifest; its markers reach the kernel as
`window.__gofastr_behaviors` (from `/__gofastr/manifest.js`) on live
pages and as the inline `<script type="application/json"
id="gofastr-behaviors">` block in static exports and the embed frame.
The kernel scans those markers after its own table, so the module loads
once when a marker appears, at boot, on DOM insertion, or after a
client navigation, and `data-cui-prefetch="<name>"` warms it on hover.
Register at package init: the host builds the behaviours block once, so
`RegisterBehavior` panics after the host has frozen the registry (its
first manifest), the same rule `RegisterStyle` keeps. To put off the
work instead, call `registry.OnPrepare(fn)` from `init` and register
inside `fn`: it runs once, before the first read of the registry or of
the phrases `runtime.RegisterStrings` holds, and every other reader waits
for it, so `fn` must not read either itself. Code that keeps its own list
filled by such a function calls `registry.Prepare()` before reading it. The built-in kit registers this way (`ui.EnsureRegistered`,
`headless.EnsureRegistered`, `interactive.EnsureRegistered`).
`registry.RegisterBuiltins`, `registry.RegisterBuiltinsOnce` and
`registry.LazyStyle` are for the kit only: they register past the
freeze, where a name the manifest already left out stays out until the
process restarts. A requirement
graph the loader cannot satisfy (a cycle, an unknown module) stops a
`framework.App` at boot (`ValidateBoot`); a host mounted without an App
answers every request that builds the manifest (a page,
`/__gofastr/manifest.js`) with a 500, its log line naming the cycle,
never an empty manifest.

The module route (`/__gofastr/runtime/<name>.js`) and the compute asset
route (`/__gofastr/compute/<name>.js|.wasm`) cache `immutable` only when
`?v=` names the bytes the process serves. Any other `?v=` (a page from
another replica mid-deploy, no version at all) is `no-cache` with the
content hash as its `ETag`, so a browser or CDN never pins one build's
bytes under another build's URL. A static export writes every registered
compute asset to `/__gofastr/compute/` beside the runtime modules.
An exported page's head preloads the demand modules it uses except
`rpc.js`: the static runtime answers `data-cui-rpc` with its stub and never
loads the module.
A malformed block (a `window.__gofastr_behaviors` that is not a
descriptor map, an inline `#gofastr-behaviors` that is not JSON) is
ignored: the kernel registers no behaviours and boots on its own
module table. The catch is silent on purpose — a `console.warn` does
not clear the core gzip budget (measured: +17 bytes at the shortest
useful wording, against 8 bytes of clearance), and unlike a failed
fetch the console reports nothing on its own.

An API module that page code calls, rather than one that binds
markup, registers with `registry.OnRequest()` and no markers. It is
served and listed in the module manifest like any module but left out
of the marker block, and it loads only through
`__gofastr.loadModule(<name>)` or another behaviour's
`registry.Requires(<name>)`. Because it lives in its own package, a
binary that never imports that package never contains it, and a page
that never asks for it never downloads it. `core-ui/localdb` is one.

Data such a module needs from the server rides a registered data
block: `registry.RegisterDataBlock("gofastr-<name>", fn)` makes the host
emit `<script type="application/json" id="gofastr-<name>">` holding
`fn()`'s JSON in every page head, live and exported, without importing
the package. Every `<` in the JSON is written as `\u003c`, so no value
can end or comment out the script. Ids the kernel or host already use
(`gofastr-signals`, `gofastr-routes`, `gofastr-behaviors`, and the
rest) are refused.

Registered markers use the package's own `data-` prefix; a
`data-cui-*` marker is admitted only when the attribute is in the table
above — and a `data-cui-*` attribute named by an interaction selector
(a click's `Selector`, a keydown's `Scope`) is held to the same rule by
`TestInteractionSelectorsInTheTreeUseDocumentedDataFuiAttrs`. The
module is held to the same source lints as the kernel's own
(`core-ui/check`: no `var`, no selector or storage key built from a raw
value, and the rest): the clean-tree tests find every registered
behaviour through its `//go:embed` directive. `LintLegacyIdioms` holds
out the pre-ES2015 spellings: `.push.apply` (spread the list),
`Array.prototype.<m>.call` (`[...list]` or `Array.from`), the
`arguments` object (rest parameters) and assignments to
`<Ctor>.prototype` (a class body). Contract and rules live in
`primitives/runtime/modules/` and `primitives/uiregistry/behavior/`.

A behaviour may declare dependencies:
`registry.Requires("action")` names the modules that must be loaded and
registered before it, embedded kernel modules or other registered
behaviours; the behaviours block carries them as `r`, and the loader
honours them on every load path, requirements first, then the module's
script. A name that is neither, or a cycle, panics when the host builds the
behaviours block: `framework.App.Start` calls `UIHost.ValidateBoot()` at
startup so a broken graph fails before serving; a host mounted without
an `App` panics on the first request that builds the manifest, where the
recovery middleware surfaces it as a 500 with the cycle path in the log
line. The interaction bridge is a
load path for registered behaviours too: a behaviour declares the
interactions it needs retained through its module's cold-cache fetch
with `registry.Interactions(...)` — one spec per interaction, in the
bridge's own shape (`Event`; a click's `Selector`, the node resolved
with `closest`; a keydown's `Keys` and `Scope`, a selector that must
match somewhere in the document before the key is retained; a key
held with Alt, Ctrl, Meta or Shift is a browser shortcut and is never
retained) — the behaviours block carries them as `x` beside `s`, `i` and `r`, and the
kernel installs one document-level listener per spec over the
registered descriptors exactly as over its own marker table,
preventing the default synchronously and replaying the event on the
original node once the module registers. A behaviour that declares no
interactions installs no listener and costs nothing; a malformed `x`
field is swallowed with the rest of a broken block. An interaction
selector is owned the way a marker is: one that names a `data-cui-*`
attribute names an attribute in the table above, and a selector
belongs to one behaviour — nothing refuses two descriptors that claim
the same event and selector, and each of them retains and replays, so
one user action arrives at both modules twice. The grammar is wider
than the marker grammar, and deliberately: a marker is parsed back out
of rendered HTML host-side for preload, while an interaction selector
only ever reaches the browser's own `querySelector` and `closest`, so
it may carry combinators, `:not([attr])`, comma lists and a trailing
`:focus`. A keydown scope with `:focus` retains a key only while its
target region has focus. What the browser throws on is refused at
registration, because a throw inside
the bridge's document-level listener kills retention silently; class
and id selectors are refused too, not because they throw but because a
registered module binds by attribute. Readiness is
registration: the loader resolves a module's
promise only when `loadedModules[name]` is set after its script ran —
and the module sets its flag FIRST, before it installs anything (a
script that failed halfway with its flag unset has its load rejected
and fetched again, and the retry re-executes the file: a flag at the
end leaves every listener of the first pass installed twice) — and a
script that ran and never registered rejects with "module failed
to register", drops its cached promise, and a retry fetches again.
Preload and the static export list a needed behaviour's requirements
beside it. A module with no marker (a primitive) is reachable only
through `Requires` or an explicit `loadModule`; the kernel's `action`
module is one — `window.__gofastr.action.request(url, method)` performs
a same-origin mutation with the CSRF header and resolves to a boolean,
and `window.__gofastr.action.bind(el, spec)` attaches the whole
optimistic lifecycle (idle → pending → committed → error, the label
flip, `aria-busy` while pending, the `action:*` events) to
an element from a spec of `endpoint`, `method`, `idle`, `done`,
`group`, `untoggle` and `pressed`. A bound group converges on one
committed member: the revoke runs at click time and again when a
commit settles, so a failed commit restores the sibling it displaced
while a successful one displaces every other, and two members clicked
inside one round trip still end with exactly one committed. Group
members whose elements left the document are pruned on
`gofastr:navigate`.

The framework's own `headless` module is registered this way by
`framework/headless/behavior.go`, binding that package's `data-hui-*`
hooks with the markers `[data-hui-reveal]`, `[data-hui-color]`,
`[data-hui-form-errors]`, `[data-hui-action]`, `[data-hui-drop]`,
`[data-hui-system]`, `[data-hui-table]` and `[data-hui-selection]`,
retaining cold-cache `click` interactions on `[data-hui-table-sort]` and
`[data-hui-page]` via `registry.Interactions(...)`, and declaring
`registry.Requires("action")`. Its `headless-when` sibling
(`framework/headless/when_behavior.go`) binds `[data-hui-when]`.

## Shared pages

A screen marked `app.Shared` is rendered once and answered to every
visitor, so its document holds no session, CSRF token or stream
address ([Shared pages and CDNs](shared-pages.md)). It differs from
other documents in three places:

- `<meta name="gofastr-sse" content="">` is there and empty.
- There is no `<meta name="csrf-token">`, and a form has no hidden
  `_csrf` field.
- `/__gofastr/visitor.js` runs ahead of the runtime.

`GET /__gofastr/visitor` answers `{"sse": …, "csrf": …}` with
`Cache-Control: no-store` and sets the session cookie. It refuses
another origin and an embed. The script calls it once, the first time
the page needs its visitor: before the runtime's first request that has
to reach the server, before a native `method="post"` form submits, or
at once when the page has a region that takes pushes. It then writes
both meta tags, sends `X-CSRF-Token` with the requests it held back and
adds `_csrf` to the form. If the call fails the request still goes
out, and the next one asks again.

The widget catalog the runtime reads at boot does not count as such a
request when every widget is on every page for everyone, as the toast
stack is. The page then carries the catalog, and a visitor who only
reads sends no request at all.

A client-side navigation to a shared page renders it without the
visitor too, but the answer is private and nothing keeps it.

## Host transport (`window.__gofastr_transport`)

Every request the runtime makes goes through `window.__gofastr.fetch`.
It calls `window.__gofastr_transport` when a host installed one, and
the global `fetch` otherwise. The slot exists for native hosts whose
WebView cannot carry what fetch sends, such as a phone shell serving the
app through request interception (Android drops every request body, iOS
drops Blob and File bodies, and neither can return a redirect). In a
plain browser only a [shared page](#shared-pages) sets it, and takes it
away again once it knows its visitor.

```js
// Installed by the host, at document start or from a rail script.
window.__gofastr_transport = async (input, init) => {
  const req = new Request(input, init);
  const u = new URL(req.url);
  // Scheme and host, not .origin: a custom scheme (gofastr://app) has
  // the opaque origin "null", which every other opaque URL shares.
  if (u.protocol !== location.protocol || u.host !== location.host) return fetch(req); // input's body moved into req
  return carryOverNativeChannel(req); // must resolve to a Response
};
```

The runtime reads the slot each time it sends a request, so a
transport installed after boot covers every later request. The
transport must answer the way fetch does. After following a redirect,
it reports the final address in `response.url` and sets
`response.redirected`, because the runtime treats a redirected answer
as no answer. A network failure rejects with a `TypeError`. A script
of your own that should reach the app through the host calls
`window.__gofastr.fetch` instead of `fetch`. The embed loader inside
third-party frames is the one runtime path that keeps the global
`fetch`. `EventSource` and `WebSocket` connections are not fetches and
never reach the slot; a host serves them through its request
interception, which carries a GET with no body.

## See also

- [UI capability map](ui-capability-map.md) maps product architectures to this runtime boundary and its scaling semantics.
- [UI composition recipes](ui-composition-recipes.md) turns that architecture into product-shaped page grammar.
- [Events and SSE](events.md) defines best-effort push and durable alternatives.

## Common mistakes

These are the misreadings of the model that have already cost rework:

- **Intercepting all link clicks for SPA.** A list screen's own page,
  sort or filter is a query-string link on the same route
  (`<a href="?p=2">`); the state of a region embedded in a page is an
  island RPC. Cross-page navigation (`/a` → `/b`) IS intercepted by
  design; don't disable that to "fix" an in-page interaction that
  should never have been a route.
- **Making every interaction a full navigation.** Clicking a sort
  header must not reload the page; that's a hard refresh, which the
  model rules out for in-page state. Use an island RPC.
- **Making every interaction client-only after hydration.** Client-
  managed pagination state only works for datasets that fit in one
  render, and it duplicates server logic. Islands are server-driven;
  let the server do the math and return HTML.
- **Shipping CSS from the app or a generator to make a surface look
  right.** All styling lives in the design system (component CSS via
  `registry.RegisterStyle`, layouts via `core-ui/app`, tokens via
  `core-ui/style`). A surface that needs CSS the components don't
  provide is a design-system gap to fix upstream; see
  [theming](theming.md).
- **Delivering a user action's response over SSE.** SSE is push-only
  (background events). The result of a user action arrives in the RPC
  response itself. See [Optimistic UI](optimistic-ui.md) for the full
  mutation lifecycle.
