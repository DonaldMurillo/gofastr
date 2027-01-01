# Proposal: separate the progressive hydration engine from the host runtime

**Status: proposed architecture for [#1360](https://github.com/DonaldMurillo/gofastr/issues/1360) (design review before implementation).**

This document specifies the internal boundary between GoFastr's progressive
hydration engine and its host runtime compositions so an existing Go
application can hydrate server-rendered controls on demand while keeping its
own routing, page lifecycle, and CSS, and so GoFastr's full runtime and lighter
hydration entry points share one discovery, observation, activation, and
module-restriction implementation.

Builds on #1350, #1351, #1353, #1357, and #1358. Public Go APIs
(`widget.RuntimeHandler`, `widget.RuntimeTag`, `widget.HydrationHandler`,
`widget.HydrationTag`, `widget.HydrationTagFor`, `runtime.RuntimeJS`,
`runtime.HydrationJS`, `runtime.RootJS`, `runtime.StaticJS`,
`runtime.EmbedJS`, `runtime.RootManifests`, `registry.RegisterBehavior`,
`registry.RootScoped`) remain compatible without signature changes.

## 1. Current coupling and concrete gaps

Today, progressive hydration is split across two divergent paths inside
`core-ui/runtime/frag/`:

1. **[`frag/loader.js`](../../core-ui/runtime/frag/loader.js)** mixes module
   transport/caching with DOM discovery and activation:
   - Reads `_manifest('behaviors')` at top level and iterates `_moduleMarkers`
     as an undeclared free variable that each host boot tail must define.
   - `_scanForModules(root)` and `_runScanners(root)` do not enforce
     `D.contains(root)` or check whether a scoped container is still connected.
   - Reads `_moduleManifest[name]` without `own(...)`, allowing
     `Object.prototype` property names (such as `toString` or `constructor`) to
     resolve truthy values on manifest lookups.
2. **[`frag/boot-root.js`](../../core-ui/runtime/frag/boot-root.js)** (scoped
   container entry point, `hydration-root.js`) works around `frag/boot.js`
   being omitted:
   - Declares a dummy `const _moduleMarkers = []` solely to satisfy
     `frag/loader.js`'s free variable.
   - Monkey-patches `_G.loadModule` post-hoc (`const fetchModule = _G.loadModule;
     _G.loadModule = ...`). Internal lexical calls to `loadModule(...)` inside
     `frag/loader.js` (including transitive `reqs.map(loadModule)` and
     `_scanForModules`) bypass that wrapper.
   - Duplicates `frag/boot.js`'s `MutationObserver` while omitting `_detach`
     teardown notifications on node removal, empty-`data-cui-signal` rescans,
     and a `window.MutationObserver` feature guard.
   - No-ops `_G.scanAndLoadCSS` but leaves `_G.loadComponentCSS` active.
3. **[`frag/boot.js`](../../core-ui/runtime/frag/boot.js)** (document hosts:
   `runtime.js`, `static`, `embed-runtime.js`, `hydration.js`) hardwires the
   document-wide `MutationObserver` and `_detach` alongside document-host
   concerns (`[data-action]`, `[data-bind]`, `[data-component]`/`[data-widget]`
   hydration, RPC/confirm delegation, interaction replay, prefetch, component
   CSS bootstrap).
   - It triggers route-manifest demand loads (`intercept`, `preload`, `parts`)
     whenever `window.__gofastr_routes` is present, even in `hydration.js` or
     `embed-runtime.js` where `frag/nav.js` (`loadPage`) is absent.
   - It registers two separate `gofastr:navigate` listeners instead of one.
4. **[`frag/kernel.js`](../../core-ui/runtime/frag/kernel.js)** and
   **[`frag/signals.js`](../../core-ui/runtime/frag/signals.js)** leak
   document-global behavior into scoped roots:
   - `frag/kernel.js` unconditionally executes `doc.setHtmlAttr('data-cui-os',
     ...)`. In scoped mode (`frag/root.js`), `docEl = D`, which stamps
     `data-cui-os` onto the host's own container element.
   - `frag/kernel.js` unconditionally reads `#gofastr-routes`,
     `#gofastr-catalog`, `#gofastr-locales`, and `#gofastr-signals` into
     `window.__gofastr_*` globals, and `frag/signals.js` reads
     `window.__gofastr_signals_seed` even when scoped to one container.

## 2. Proposed architecture and internal boundary

Keep the boundary **IIFE-internal**. Do not introduce a public
`window.__gofastr.createHydrator` class or a new `/__gofastr/engine.js`
endpoint in this change.

### Layered fragment composition

```
Layer 0 (Scope & manifest adapter):  frag/document.js  |  frag/root.js
Layer 1 (Core substrate):            frag/kernel.js -> frag/loader.js -> frag/signals.js
Layer 2 (Optional host features):    nav.js, toast.js, widgets-delegators.js,
                                     widgets-boot*.js, rpc-stub.js, boot-hydration.js
Layer 3 (Hydration engine — NEW):    frag/hydrate.js   (shared verbatim across all 5 bundles)
Layer 4 (Host boot tail):            frag/boot.js [+ boot-embed.js]  |  frag/boot-root.js
```

### Why `frag/hydrate.js` sits immediately before `boot` / `boot-root`

`core-ui/runtime/minify` does not mangle identifiers, and `frag/nav.js` is ~37
KiB raw — larger than DEFLATE's 32 KiB LZ77 sliding window. Placing
`frag/hydrate.js` ahead of `frag/nav.js` pushes shared DOM/observer identifiers
out of the LZ77 window relative to `frag/boot.js`, adding ~56–67 extra gzip
level-6 bytes to `runtime.js` with no behavioral benefit. Placing
`frag/hydrate.js` immediately before `boot` / `boot-root` satisfies its DAG
dependencies (`kernel`, `loader`, `signals`) while keeping shared identifiers
adjacent to `boot.js` in the compression window.

### Fragment orders ([`core-ui/runtime/runtime.go`](../../core-ui/runtime/runtime.go))

| Entry point | Fragment order |
|---|---|
| `full` (`runtime.js`) | `document`, `kernel`, `loader`, `signals`, `nav`, `toast`, `widgets-delegators`, `widgets-boot`, **`hydrate`**, `boot` |
| `static` (`StaticJS`) | `document`, `kernel`, `rpc-stub`, `loader`, `signals`, `nav`, `toast`, `widgets-delegators`, `widgets-boot-static`, **`hydrate`**, `boot` |
| `embed` (`embed-runtime.js`) | `document`, `kernel`, `loader`, `signals`, `toast`, `widgets-delegators`, `widgets-boot`, **`hydrate`**, `boot`, `boot-embed` |
| `hydration` (`hydration.js`) | `document`, `kernel`, `loader`, `signals`, `toast`, `boot-hydration`, **`hydrate`**, `boot` |
| `root` (`hydration-root.js`) | `root`, `kernel`, `loader`, `signals`, **`hydrate`**, `boot-root` |

In [`core-ui/runtime/fragments.go`](../../core-ui/runtime/fragments.go):
- Register `"hydrate": {name: "hydrate", class: bootClass, deps: []string{"kernel", "loader", "signals"}}`.
- Update `"boot-root"` `deps` to `[]string{"root", "hydrate"}`.
- Add zero new `data-cui-*` attributes (`fragmentAttrs` and `moduleAttrs` remain
  unchanged unless Option B in [section 7](#7-open-design-questions-for-review)
  is chosen).

### Internal contracts per fragment

#### 1. `frag/loader.js` — shared module transport, cache, and single allowlist gate

Retains hoisted `function loadModule(name)` (preserving `frag/kernel.js`'s
eval-time capture and `TestModuleSrcValidatesNameShape`), `_E`,
`_moduleManifest`, `_modulePromises`, and `_isModuleLoaded`. Adds a single
internal policy slot `let _allowModule;`:

```js
let _allowModule;
function loadModule(name) {
  if (_allowModule && !_allowModule(name)) {
    return Promise.reject(new Error('module outside hydration root'));
  }
  if (!/^[\w-]+$/.test(name)) {
    return Promise.reject(new Error('module failed'));
  }
  if (_isModuleLoaded(name)) return Promise.resolve();
  const cached = _modulePromises.get(name);
  if (cached) return cached;
  const modPromise = new Promise((resolve, reject) => {
    const v = own(_moduleManifest, name) ? _moduleManifest[name] : '';
    const url = '/__gofastr/runtime/' + name + '.js' + (v ? '?v=' + v : '');
    const reqs = _registered.find((m) => m.name === name)?.requires || [];
    // ... optional preload link, Promise.all(reqs.map(loadModule)),
    //     s.src = _scriptURL(url), registration check via _isModuleLoaded(name),
    //     cache eviction from _modulePromises on failure or non-registration.
  });
  _modulePromises.set(name, modPromise);
  return modPromise;
}
```

Key properties:
- **Single choke point:** discovery (`_scanForModules`), explicit
  `window.__gofastr.loadModule(name)`, transitive `requires`
  (`reqs.map(loadModule)`), and internal runtime callers (`frag/signals.js`
  HTML-mode toast load, `frag/kernel.js`) all pass through the exact same gate.
- **Reject before cache:** disallowed or malformed names are rejected before
  checking `_isModuleLoaded` or writing `_modulePromises`.
- **Prototype-safe lookups:** `own(_moduleManifest, name)` and
  `own(lm, name)` prevent `Object.prototype` keys from spoofing version hashes
  or loaded flags.

#### 2. `frag/hydrate.js` (NEW) — progressive hydration engine

Depends only on `kernel`, `loader`, and `signals` (zero references to `nav`,
`widgets-*`, `rpc`, `toast`, or `boot`). Owns `_detach`, `_registered`
(fault-tolerant `_manifest('behaviors')` parser preserving
`TestBehaviorMalformedManifestsLeaveTheKernelStanding`), `_markers`,
scope-guarded `_scanForModules(root)`, scope-guarded `_runScanners(root)`, and
the single `MutationObserver` via `_startHydration(o = {})`:

```js
const _detach = _G._detach = new Set();
const _registered = (() => {
  try {
    const o = _manifest('behaviors') || {};
    return Object.entries(o).map(([n, v]) => ({
      name: n,
      selector: v.s.join(','),
      idle: !!v.i,
      requires: v.r || [],
      interactions: (v.x || []).filter((y) => y?.event),
    }));
  } catch (_) {
    return [];
  }
})();
let _markers = _registered;

function _inScope(root) {
  if (!D || (D !== document && !D.isConnected)) return null;
  const s = root?.querySelectorAll ? root : D;
  return D.contains(s) ? s : null;
}

function _scanForModules(root) {
  const s = _inScope(root);
  if (!s) return;
  for (const { name, selector, idle } of _markers) {
    if (name === 'rpc' && document.__fuiStaticDispatch) continue;
    if (_isModuleLoaded(name)) continue;
    try {
      if (!(s.matches?.(selector) || s.querySelector(selector))) continue;
    } catch (_) {
      continue;
    }
    const load = () => loadModule(name).catch(() => {});
    idle ? (window.requestIdleCallback || setTimeout)(load) : load();
  }
}

function _runScanners(root) {
  const s = _inScope(root);
  if (!s) return;
  for (const name in _G._moduleScanners) {
    if (own(_G._moduleScanners, name) && (!_allowModule || _allowModule(name)) && _isModuleLoaded(name)) {
      try { _G._moduleScanners[name](s); } catch (_) {}
    }
  }
}

// o: { markers?, restrict?, attrs?, onAttr?, onNode? }
// Returns the MutationObserver (or undefined) so callers/tests can disconnect().
function _startHydration(o = {}) {
  _markers = (o.markers || []).concat(_registered);
  if (o.restrict) _allowModule = (n) => _markers.some((m) => m.name === n);
  const target = D === document ? document.body : D;
  let obs;
  if (window.MutationObserver && target && D.contains(target)) {
    const opts = { childList: true, subtree: true };
    if (o.attrs) opts.attributeFilter = o.attrs;
    obs = new MutationObserver((mutations) => {
      if (D !== document && !D.isConnected) return;
      let rm;
      for (const m of mutations) {
        if (m.attributeName) o.onAttr?.(m.target);
        else if (!m.addedNodes.length && m.target.hasAttribute?.('data-cui-signal')) _runScanners(m.target);
        if (m.removedNodes.length) rm = 1;
        for (const node of m.addedNodes) {
          if (node.nodeType !== 1 || !D.contains(node)) continue;
          o.onNode?.(node);
          _scanForModules(node);
          _runScanners(node);
        }
      }
      if (rm) for (const fn of _detach) fn();
    });
    obs.observe(target, opts);
  }
  _scanForModules(D);
  _runScanners(D);
  return obs;
}
```

Note on `_allowModule` + `_markers`:
- In scoped mode, `boot-root.js` calls `_startHydration({ restrict: true })`
  synchronously at IIFE evaluation, so `_allowModule` is active before any
  subsequent script can call `window.__gofastr.loadModule(...)`.
- In document mode, `boot.js` runs `_bootstrapComponentCSS()` **before**
  calling `_startHydration(...)` inside `_initialPass()`, preserving the
  existing `inline-bundle-seeds-before-observing` invariant.

#### 3. `frag/boot-root.js` — scoped container host tail

Shrinks from 19 lines of monkey-patching and duplicated observation to:

```js
_G.root = D;
_G.scanAndLoadCSS = _G.loadComponentCSS = () => {};
_startHydration({ restrict: true });
```

- Disables **both** `scanAndLoadCSS` and `loadComponentCSS` so HTML-mode signal
  swaps never append `<link>` tags to `document.head` or read
  `window.__gofastr_catalog`.
- No dummy `_moduleMarkers`, no `_G.loadModule` reassignment, no second
  `MutationObserver`.

#### 4. `frag/boot.js` — document host tail

- Removes `_detach` declaration and inline `MutationObserver`.
- Keeps `_moduleMarkers` and the interaction bridge's
  `for (const marker of _moduleMarkers.concat(_registered))` loop intact
  (preserving `TestRuntimeDemandInteractionBridgeIsGeneric`).
- Inside `_initialPass()`:
  1. Calls `_bootstrapComponentCSS()` first (seeds `_pendingLinks` before
     observing).
  2. Calls `_startHydration({ markers: _moduleMarkers, attrs: ['data-cui-push', 'data-hui-system-offline'], onAttr: (t) => (_G._moduleScanners?.sse || _scanForModules)(t), onNode })`,
     where `onNode` wires `[data-component],[data-widget]` focus/mouseenter
     hydration and calls `scanAndLoadCSS` / `loadComponentCSS`.
  3. Gates route-manifest demand loads (`intercept`, `preload`, `parts`) inside
     `if (typeof loadPage === 'function')` alongside idle `activelink` so
     `hydration.js` and `embed-runtime.js` never load SPA router modules even
     if a host page defines `window.__gofastr_routes`.
  4. Runs `_injectSignalAria()` and `_runMountActions()`.
- Merges the two separate `addEventListener('gofastr:navigate', ...)` handlers
  into one.

#### 5. `frag/kernel.js` and `frag/signals.js` — scoped-root isolation cleanup

- In `frag/kernel.js`:
  - Gate `doc.setHtmlAttr('data-cui-os', ...)` on `if (D === document)` so
    scoped roots do not stamp `data-cui-os` onto the host's container element.
  - Gate the 4 document-global inline JSON seed reads (`gofastr-routes`,
    `gofastr-catalog`, `gofastr-locales`, `gofastr-signals`) on
    `if (D === document)` and collapse the 4 repetitive `if` statements into a
    compact loop:
    ```js
    if (D === document) {
      for (const [id, k] of [['routes','routes'],['catalog','catalog'],['locales','locales'],['signals','signals_seed']]) {
        if (!window['__gofastr_' + k]) { const v = _readInlineJSON('gofastr-' + id); if (v) window['__gofastr_' + k] = v; }
      }
    }
    ```
    This fixes scoped global leakage **and** reclaims ~60 gzip bytes to keep
    `runtime.js` and `embed-runtime.js` comfortably under their ceilings.
- In `frag/signals.js`:
  - Gate the `window.__gofastr_signals_seed` boot loop on
    `if (D === document && seed)` so a document-level signal seed cannot
    pollute a scoped container.

#### 6. Unchanged fragments

`frag/document.js`, `frag/root.js` (early return before `kernel.js` on
missing/duplicate/empty root ID), `frag/nav.js`, `frag/toast.js`,
`frag/boot-hydration.js`, `frag/widgets-delegators.js`, `frag/widgets-boot*.js`,
`frag/rpc-stub.js`, and `frag/boot-embed.js` keep their existing roles and
contracts untouched.

#### 7. Direct engine-only testability in Go

Add an unexported test helper in `package runtime`
(`composeEngineForTest(scoped bool, tail string) (string, error)`) that
composes only `["document"|"root", "kernel", "loader", "signals", "hydrate"]`
plus a small test harness tail — with zero `nav`, `widgets-*`, `toast`, or
`boot*` fragments — so tests can exercise the hydration engine directly in
Chromium without starting GoFastr navigation or widget discovery.

## 3. Ownership and lifecycle map

| Runtime concern | Owning fragment | Cardinality & scope | Lifecycle & containment |
|---|---|---|---|
| **DOM scope & manifest reader** (`D`, `docEl`, `_one`, `_all`, `_manifest`) | `frag/document.js` or `frag/root.js` | 1 per document | Evaluated first. `root.js` queries `#<id>` once via `document.currentScript`; if `roots?.length !== 1`, returns before `kernel.js` runs (`window.__gofastr === undefined`). `docEl = D` keeps `formatNumber` `lang` inheritance scoped. |
| **Core substrate & Trusted Types** (`_G`, `doc`, `_html`, `_scriptURL`, `_fetch`, `say`, `formatNumber`) | `frag/kernel.js` | 1 per document | Created synchronously once scope succeeds. Single `'gofastr'` Trusted Types policy. Document-global `data-cui-os` and `#gofastr-*` seed reads run only when `D === document`. |
| **Module cache & allowlist policy** (`_moduleManifest`, `_modulePromises`, `_allowModule`, `_G.loadedModules`, `loadModule`) | `frag/loader.js` | 1 shared cache per document | Single choke point for discovery, explicit `loadModule(name)`, transitive `requires`, and internal runtime calls. `_modulePromises` deduplicates concurrent/in-flight loads; failures or non-registration evict the cache entry for retry. |
| **Signal store & click delegator** (`_G._signals`, `_G._fed`, `D.addEventListener('click', ...)`) | `frag/signals.js` | 1 store + 1 click listener on `D` | Click delegator verifies `D.contains(node)`; `setSignal` updates only `_all(...)` inside `D` (including `D` itself). HTML-mode writes trigger the engine's `MutationObserver` to hydrate inserted controls. |
| **`MutationObserver`, discovery, activation, `_detach`** (`_registered`, `_markers`, `_scanForModules`, `_runScanners`, `_startHydration`, `_detach`) | `frag/hydrate.js` | 1 engine & at most 1 observer per document | Started by host (`_startHydration`). Observes `document.body` (document hosts, avoiding `<head>` script/link self-wakeups) or `D` (scoped root). Enforces `D.contains(...)` and `D.isConnected` on every scan, activation, and inserted node. Returns `obs` for teardown. |
| **Behavior listeners & per-element wiring** | Demand modules (`src/*.js`, `framework/headless/*.js`) | Loaded at most once (`loadedModules[NAME]`) | Delegated listeners attach once on `NS.root \|\| document`; per-element state uses `WeakSet`/`WeakMap`; register `NS._moduleScanners[NAME]`. |
| **Host capabilities** (SPA nav, widgets, toast, `[data-action]`/`[data-bind]`, RPC/confirm, interaction replay, prefetch, component CSS) | Host compositions in `runtime.go` | Included or omitted by fragment order | Absent fragments cannot be activated by mistake (`runtime.bundle/embed-omits-nav`). |

## 4. Edge cases, failure modes, and security guarantees

- **Missing, empty, or duplicate root ID (`HydrationTagFor(id)`):** `frag/root.js`
  evaluates `document.querySelectorAll('#' + CSS.escape(rootID))` synchronously
  while `document.currentScript` is live. When `roots?.length !== 1`, the IIFE
  returns before `kernel.js` runs: `window.__gofastr` stays `undefined`, zero
  listeners or observers attach, and zero requests fire.
- **Root element itself carries a marker or signal:** `D.contains(D)` is `true`
  and `_scanForModules` checks `s.matches?.(selector) || s.querySelector(selector)`,
  supporting `<div id="strip" data-hui-tabs>` and `<output id="total"
  data-cui-signal-mode="number">`.
- **Outside-root isolation and detached roots:** `_inScope(node)` rejects nodes
  outside `D` and returns `null` if a scoped container `D` has been disconnected
  from the document (`D !== document && !D.isConnected`).
- **Dynamic insertion deduplication (cold, concurrent, and sequential):**
  - Plain host page with zero matching controls → **0** module requests.
  - Simultaneous batch or in-flight insertion of two matching controls → first
    creates `<script>` and populates `_modulePromises`; second hits
    `_modulePromises.get(name)` → **1** HTTP request total. The module executes
    once, sets `loadedModules[NAME] = true` before attaching delegated listeners
    (enforced by `treegate.TestRegisteredBehaviorsSetLoadedFlagBeforeInstalling`),
    and its initial `scan(root)` wires both controls.
  - Sequential insertion after the module is loaded → `_isModuleLoaded(name)`
    skips fetching; `_runScanners(node)` wires only the inserted subtree
    (idempotent `WeakSet`), producing zero duplicate event handling.
- **Malformed manifests and invalid CSS selectors:** `_registered` wraps JSON
  parsing in `try/catch`; `_scanForModules` wraps `matches`/`querySelector` per
  descriptor in `try/catch` so one malformed selector never blocks remaining
  behaviors.
- **Host-page global isolation:** `frag/root.js` reads only `#gofastr-root-*`
  inline JSON (ignoring `window.__gofastr_behaviors` and
  `window.__gofastr_runtime_modules`). `composeHydration` keeps `((loadPage) => {`
  shadowing so a host `window.loadPage` cannot trigger router behavior.
- **Prototype-chain and path-traversal safety:** `loadModule` gates with
  `_allowModule`, `/^[\w-]+$/`, and `own(_moduleManifest, name)`, rejecting
  `../evil`, `toString`, `constructor`, and out-of-manifest module names across
  discovery, explicit loads, internal calls, and `requires`.
- **CSP and Trusted Types (`require-trusted-types-for 'script'`):** Every script
  `src` passes `_scriptURL(url)`; HTML-mode signal writes pass `_html(value)`;
  manifests remain inert `<script type="application/json">` with `</` escaped;
  no `var`, `eval`, or inline styles (`core-ui/check` clean).

## 5. Size budgets and compression constraints

Verified baseline on `main` (`core-ui/runtime/budget_test.go` and
`framework/uihost/plain_site_e2e_test.go`):

| Entry point | Measured baseline (gzip) | Hard budget ceiling | Current headroom |
|---|---|---|---|
| `runtime.js` (`RuntimeJS`, L6) | `<= 20,094 B` | `coreGoalGZ = 20,094 B` | Tight (itemized ceiling) |
| `runtime.js` (`RuntimeJS`, L1) | `<= 23,200 B` | `coreCongestionWindowGZ = 23,200 B` | Tight (TCP cwnd guard) |
| `core + widgets` (`typical`) | `<= 24,471 B` | `typicalBudgetGZ = 24,471 B` | Tight |
| `embed-runtime.js` (`EmbedJS`, L6) | `13,542 B` | `frameBudgetGZ = 13,725 B` | **183 B** |
| `embed-loader.js` (L6) | `1,517 B` | `1,536 B` | 19 B (untouched) |
| `hydration.js` (`HydrationJS`, L6) | `11,079 B` | `12,288 B` (12 KiB) | 1,209 B |
| `hydration-root.js` (`RootJS`, L6) | `7,370 B` | `12,288 B` (12 KiB) | 4,918 B |

Because `core-ui/runtime/minify` preserves identifiers without mangling:
1. **No budget raises are planned.** All existing ceilings remain unchanged,
   and `TestCoreBudgetRejectsCliffOverflow`'s bracket must continue to pass.
2. **Engine API stays terse.** A verbose object-returning factory
   (`_createHydrator({ scope, modules, behaviors, ... })` returning a
   multi-method handle) adds ~317–542 gzip level-6 bytes due to unmangled
   property names and object literals — exceeding both `coreGoalGZ` and
   `embed-runtime.js`'s 183 B headroom.
3. **LZ77 placement + `kernel.js` compaction offset the split:** Placing
   `frag/hydrate.js` adjacent to `frag/boot.js`, collapsing the 4 inline-JSON
   seed blocks in `frag/kernel.js` into a loop, and merging the duplicate
   `gofastr:navigate` listeners in `frag/boot.js` keep every bundle within its
   existing ceiling.
4. Implementation will log exact gzip sizes for all 5 entry points
   (`runtime.js` L6 + L1, `static`, `embed-runtime.js`, `hydration.js`,
   `hydration-root.js`) in `budget_test.go` and report them in the
   implementation PR.

## 6. Tradeoffs and rejected alternatives

1. **Object-returning `_createHydrator(cfg)` factory with a multi-method handle:**
   Rejected because non-mangled identifier and property-bag overhead breaks
   `coreGoalGZ` and `embed-runtime.js`'s 183 B headroom without unlocking any
   capability needed under the single-scope-per-document rule.
2. **Placing `frag/hydrate.js` immediately after `frag/signals.js` (before `frag/nav.js`):**
   Rejected because `frag/nav.js` (~37 KiB raw) exceeds DEFLATE's 32 KiB LZ77
   window and adds ~56–67 unnecessary gzip bytes.
3. **Public `window.__gofastr.createHydrator(...)` or multi-root signal stores now:**
   Rejected — explicitly deferred in #1360. Every shipped behavior module
   (`framework/headless/*.js`, `core-ui/runtime/src/*.js`) is a singleton IIFE
   binding `NS.root || document`, `NS.loadedModules`, `NS._moduleScanners`, and
   `NS._signals`. Multi-root isolation is a separate ABI design problem.
4. **Keeping the engine inside `frag/loader.js`:**
   Rejected — conflates module transport/caching (depended on by `kernel.js`
   before `signals.js`) with DOM discovery, observation, and activation (which
   depends on `signals.js` and sits above it).
5. **Single parameterized `frag/boot.js` with host feature flags:**
   Rejected — violates `runtime.bundle/embed-omits-nav` ("code that is absent
   cannot be re-enabled by mistake") and would bloat `hydration-root.js` by
   ~3.5 KiB gzip with dead RPC/action/prefetch code.
6. **Keeping `_G.loadModule` monkey-patching in `frag/boot-root.js`:**
   Rejected — leaves internal lexical `loadModule(...)` calls inside
   `frag/loader.js` unguarded.
7. **Splitting `frag/kernel.js` to shrink `hydration-root.js` further:**
   Rejected for now — `hydration-root.js` already sits at 7,370 B against a
   12,288 B budget (~4.9 KiB headroom), and splitting `kernel.js` risks
   degrading `runtime.js` compression locality.

## 7. Open design questions for review

Before writing implementation code, reviewers should weigh in on three points:

1. **Scoped `_injectSignalAria` and `[data-cui-prefetch]` (Option A vs. Option B):**
   - **Option A (proposed default):** Keep `_injectSignalAria` and
     `[data-cui-prefetch]` in `frag/boot.js` (document hosts only). Keeps
     `hydration-root.js` minimal, avoids touching
     `TestWidget_InjectSignalAria_TextModeOnly` (which pins
     `document.querySelectorAll` inside `_injectSignalAria`), and avoids
     spending `embed-runtime.js`'s 183 B headroom.
   - **Option B:** Move both `_injectSignalAria(r = D)` (using `_each`) and
     scoped `[data-cui-prefetch]` (attached to `D` with `D.contains` guard) into
     `frag/hydrate.js` so scoped roots also get `role="status"` /
     `aria-atomic="true"` on text-mode signals and hover/focus prefetch for
     allowed scoped modules (moving `data-cui-prefetch` from `"kernel"` to
     `"hydrate"` in `fragmentAttrs` and updating
     `TestWidget_InjectSignalAria_TextModeOnly`), subject to fitting within
     `embed-runtime.js`'s 183 B headroom.
2. **Gating `data-cui-os` on `D === document` in `frag/kernel.js`:**
   Does any scoped control or consumer rely on `data-cui-os="mac|other"` being
   stamped onto the scoped container element `D`, or should scoped mode leave
   the host container's attributes untouched?
3. **Route-manifest guard in `frag/boot.js`:**
   Gating `intercept`, `preload`, and `parts` inside
   `if (typeof loadPage === 'function')` ensures `hydration.js` and
   `embed-runtime.js` never load SPA router modules when a host defines
   `window.__gofastr_routes`. Confirm no non-`nav` composition expects those
   three modules to auto-load from `window.__gofastr_routes`.

## 8. Acceptance criteria traceability and test plan

All tests extend existing `*_test.go` suites (zero new `*_test.go` files).

| #1360 acceptance criterion | Mechanism in this design | Verification suite |
|---|---|---|
| Full runtime, document hydration, and scoped hydration share one discovery & activation implementation; engine runs without nav or widgets | Single `frag/hydrate.js` composed verbatim into all 5 bundles; `composeEngineForTest` composes only `document\|root + kernel + loader + signals + hydrate` | `core-ui/runtime/fragment_composition_test.go` (`TestCompositionsShareByteIdenticalFragments`, single `new MutationObserver`, no `boot-root.js` `_G.loadModule =` monkey-patch, zero host symbols in `frag/hydrate.js`); `core-ui/runtime/modules_e2e_test.go` (standalone engine Chromium test) |
| Plain host page fetches 0 behavior modules; inserting 2 matching controls later hydrates both with 1 module request and no duplicate event handling | `_scanForModules` loads only on selector match; `_modulePromises` deduplicates concurrent/in-flight loads; `_isModuleLoaded` + `_runScanners(node)` skips refetch on sequential insertion | `core-ui/runtime/modules_e2e_test.go` and `framework/headless/behavior_e2e_test.go` across `RuntimeTag()`, `HydrationTag()`, and `HydrationTagFor(id)`: 0 fetches on plain page; batch + sequential insertion of two 3-tab strips → 1 `headless-tabs.js` request and `ArrowRight` advances 1 tab (not 2) on both strips |
| Scoped hydration keeps signals, tabs, localized numbers, conditional fields; outside markup untouched; missing/ambiguous roots skip startup; explicit out-of-manifest loads rejected | `frag/root.js` early exit before `kernel.js`; `_inScope` (`D.contains` + `D.isConnected`); single `_allowModule` gate at top of `loadModule(name)` + `own(_moduleManifest, name)`; `D === document` guards in `kernel.js`/`signals.js` | `framework/headless/behavior_e2e_test.go` (existing scoped suite + `data-cui-os` absence on `D` + `hydration.js` ignoring `window.__gofastr_routes`); `core-ui/runtime/modules_e2e_test.go` (strict allow/reject for in-manifest, out-of-manifest, `../evil`, `toString`, outside-root no-op, `_detach` on removal, `obs.disconnect()`) |
| Preserve `runtime-contract.md` and size budgets; browser tests + compressed sizes reported per entry point | Unraised ceilings in `budget_test.go`; Trusted Types + strict CSP (`middleware.SecurityHeaders`) preserved; docs & primitives updated in lockstep | `core-ui/runtime/budget_test.go` (reports gzip bytes for `runtime.js` L6+L1, `static`, `embed-runtime.js`, `hydration.js`, `hydration-root.js`); `framework/uihost` `TestPlainSite`; `core-ui/check`; `go run ./cmd/primitives check` & `lint` |

### Planned documentation and primitives updates (in the implementation PR)

- Update [`framework/docs/content/runtime-contract.md`](../../framework/docs/content/runtime-contract.md),
  [`framework/docs/content/browser-runtime.md`](../../framework/docs/content/browser-runtime.md),
  and [`framework/docs/content/runtime-minification.md`](../../framework/docs/content/runtime-minification.md)
  to document the `frag/hydrate.js` boundary, state/observer/listener/cache
  ownership, and the single-scope-per-document deferral; regenerate
  `framework/docs/content.tar.gz` (`go generate ./framework/docs`).
- Update [`primitives/runtime/bundle/primitive.yml`](../../primitives/runtime/bundle/primitive.yml)
  (document `hydration` and `root` compositions and the accepted
  engine-boundary decision) and
  [`primitives/runtime/fragmentmap/primitive.yml`](../../primitives/runtime/fragmentmap/primitive.yml)
  (add `hydrate`), without weakening any existing invariant.
- Regenerate `core-ui/runtime/assets.tar.gz` (`go generate ./core-ui/runtime`)
  and `core-ui/runtime/frag/SYMBOLS.txt`
  (`GOFASTR_UPDATE_RUNTIME_SYMBOLS=1 go test ./core-ui/runtime -run TestComposedRuntimeIsSymbolComplete`).
