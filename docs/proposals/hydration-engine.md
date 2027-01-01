# Proposal: one hydration engine for every runtime bundle

**Status: proposed for [#1360](https://github.com/DonaldMurillo/gofastr/issues/1360), revised after review. Nothing here is implemented.**

GoFastr ships five browser bundles. Four of them find markers, load modules
and watch the page through `frag/boot.js`. The fifth, `hydration-root.js`,
hydrates one container inside a host's page and does the same work with its own
copy in `frag/boot-root.js`. This proposal moves that work into one fragment,
`frag/hydrate.js`, which all five bundles include.

It lands in two pull requests. The first moves code. The second fixes two
places where a bundle without the router still acts as if it had one.

The Go API does not change: `widget.RuntimeHandler`, `widget.HydrationHandler`,
their tags, `runtime.RootManifests`, `registry.RegisterBehavior` and
`registry.RootScoped` keep their signatures. There is no new endpoint, no new
`data-cui-*` attribute and no public JavaScript factory. One runtime and one
hydration scope per document stays the rule, as #1360 asks.

## 1. What is wrong today

- `boot-root.js` has its own `MutationObserver`. It has already drifted from the
  one in `boot.js`: it does not rescan a signal element whose update left it
  empty.
- `boot-root.js` limits which modules may load by replacing
  `__gofastr.loadModule` after the loader has been built. Calls inside
  `loader.js` do not go through the replacement. No module gets past the limit
  today, because a `RootScoped` behavior cannot declare `Requires`
  (`core-ui/registry/behavior.go`) and discovery reads only the scoped manifest.
  The check still belongs in the loader.
- `loader.js` reads `_moduleMarkers`, which a later fragment has to define.
  `boot-root.js` declares an empty one only to satisfy it.
- `hydration.js` and `embed-runtime.js` have no router, but they load the
  router's modules when the page defines `window.__gofastr_routes`. In a browser
  test, `hydration.js` requested three of them and `embed-runtime.js` four.
- `kernel.js` stamps `data-cui-os` on the host's own container in scoped mode.

## 2. The design

```
document.js | root.js          which part of the page, which manifest
kernel.js, loader.js,          state, module loading, signals
signals.js
nav, toast, widgets, rpc-stub  optional host features
hydrate.js                     discovery, scanners, the observer   (new)
boot.js | boot-root.js         what this host adds, then start
```

`hydrate.js` goes directly before `boot` or `boot-root` in every fragment order
in `core-ui/runtime/runtime.go`. In `fragments.go` it depends on `kernel` and
`loader`, and `boot-root` depends on `root` and `hydrate`.

### `loader.js` keeps the behavior list and checks the scope

`_registered` stays in `loader.js`, because `loadModule` reads it to find a
module's requirements. Moving it to `hydrate.js` would make the loader depend on
a fragment that runs later. A host transport that calls `loadModule` while the
bundle is starting would then hit an uninitialized constant, and the loader
would cache that failure for the life of the page.

`loadModule` gets one check, before anything else:

```js
if (D !== document && !_registered.some((m) => m.name === name))
  return Promise.reject(new Error('module outside hydration root'));
```

Discovery, explicit calls and calls from other fragments all pass through it.
`_runScanners` and `_scanForModules` move out to `hydrate.js`.

### `hydrate.js` is the engine

```js
let _markers = _registered;
const _detach = new Set();

function _runScanners(root) {
  for (const name in _G._moduleScanners) {
    if (_isModuleLoaded(name)) try { _G._moduleScanners[name](root); } catch (_) {}
  }
}

function _scanForModules(root) {
  const scope = root?.querySelectorAll ? root : D;
  for (const { name, selector, idle } of _markers) {
    if (_isModuleLoaded(name)) continue;
    if (!(scope.matches?.(selector) || scope.querySelector(selector))) continue;
    const load = () => loadModule(name).catch(() => {});
    idle ? (window.requestIdleCallback || setTimeout)(load) : load();
  }
}

function _startHydration(onNode, onAttr, attributeFilter) {
  if (window.MutationObserver) new MutationObserver((mutations) => {
    let rm;
    for (const m of mutations) {
      if (m.attributeName) onAttr(m.target);
      else if (!m.addedNodes.length && m.target.hasAttribute?.('data-cui-signal')) _runScanners(m.target);
      if (m.removedNodes.length) rm = 1;
      for (const node of m.addedNodes) {
        if (node.nodeType !== 1 || !D.contains(node)) continue;
        _scanForModules(node);
        onNode?.(node);
        _runScanners(node);
      }
    }
    if (rm) for (const fn of _detach) fn();
  }).observe(D === document ? D.body : D, { childList: true, subtree: true, attributeFilter });
  _scanForModules(D);
}
```

It names no host feature. The one that exists today, the rule that a static
export never loads `rpc`, moves to `boot.js`.

There is deliberately no check that a scoped container is still attached to the
page. A host can take the container out, fill it and put it back. Nothing would
rescan it on return, so its controls would stay dead.

### `boot-root.js` is the scoped host

```js
// The host owns its stylesheets, so signal updates load none.
const _noCSS = () => {};
_G.root = D;
_G.scanAndLoadCSS = _noCSS;
_startHydration();
```

### `boot.js` is the document host

- It sets the full marker list as soon as it runs, not at `DOMContentLoaded`.
  Other deferred scripts run in between and can trigger a scan:

  ```js
  _markers = _moduleMarkers.concat(_registered)
    .filter((m) => m.name !== 'rpc' || !document.__fuiStaticDispatch);
  ```

- `_initialPass` still calls `_bootstrapComponentCSS()` first, so bundled sheets
  are known before the observer starts. It then calls `_startHydration` with the
  component and CSS work for inserted nodes, the `sse` attribute handler and the
  two attributes to watch.
- The two `gofastr:navigate` listeners become one, in the same order.

## 3. How it lands

### First pull request: the move

Everything in section 2. Three differences are visible from outside. Each gets a
test:

- A scoped container rescans a signal element whose update left it empty, as the
  other bundles do.
- A node that was added and removed in the same batch is no longer scanned in
  the document bundles.
- Explicit loads in scoped mode are checked before the module cache.

### Second pull request: no router, no router modules

- `nav.js` gets `__gofastr._routeModules()`, which loads `intercept`, `preload`,
  `parts` and `activelink` by today's rules. `boot.js` calls
  `_G._routeModules?.()` when the DOM is ready. The `typeof loadPage` check goes
  away. That check can be fooled by a page that defines its own global
  `loadPage`, and `embed-runtime.js` has no protection against it.
  `composeHydration` then no longer needs its `loadPage` parameter.
- `kernel.js` sets `data-cui-os` only when the scope is the document. Its only
  reader is `framework/ui/styles/shortcutHint.css`, which matches `html`.

Each of the two has its own test and CHANGELOG entry.

### Left out on purpose

- **Ignoring `#gofastr-signals` in a scoped container.** An earlier draft did
  this. A counter the server painted as 7 went to 1 on the first click instead
  of 8. A scoped page has one runtime, so the only starting values it can find
  are ones its host wrote.
- **Ignoring the routes, catalog and locales blocks in a scoped container.** It
  adds bytes to every bundle and fixes nothing a host can see.
- **Swallowing an invalid selector for each behavior.** Registration already
  rejects them.
- **Disabling `loadComponentCSS` in scoped mode.** Nothing calls it there.

## 4. Size

Measured on a working build of this design with the repository's own minifier
and gzip helpers. Bytes, gzip level 6 unless marked.

| Bundle | Today | First PR | Both PRs | Limit today | Limit needed |
|---|---:|---:|---:|---:|---:|
| `runtime.js` | 20,090 | 20,177 | 20,190 | 20,094 | 20,198 |
| `runtime.js`, level 1 | 23,135 | 23,231 | 23,246 | 23,200 | 23,248 |
| `runtime.js` + `widgets` | 24,463 | 24,550 | 24,563 | 24,471 | 24,571 |
| `embed-runtime.js` | 13,542 | 13,633 | 13,557 | 13,725 | no change |
| `hydration.js` | 11,079 | 11,182 | 11,099 | 12,288 | no change |
| `hydration-root.js` | 7,370 | 7,472 | 7,480 | 12,288 | no change |
| `static` | 20,103 | 20,172 | 20,180 | none | none |

Three limits move, by about 100 bytes at level 6 and 48 at level 1. The owner
approved a raise on 2027-01-01. It is an exception to the accepted decision
`carve-demand-modules-never-raise-core-budget`, which stays in force. The
implementation records the exception in `primitives/runtime/primitive.yml` and
adds named entries in `core-ui/runtime/budget_test.go`, plus the matching
`coreLineGZ` in `framework/uihost/plain_site_e2e_test.go`.
`TestCoreBudgetRejectsCliffOverflow` still passes with the raised lines.

The limits exist for first loads on poor mobile connections. A new connection
usually sends about 14.6 KB before it waits for a reply. `runtime.js` is already
past that point and 100 bytes adds no round trip. `embed-runtime.js` is still
under it, so its limit does not move.

Two options cost more. Five separate builds of the previous draft of this
document added 277 to 302 bytes to `runtime.js` and broke the embed limit.
Placing `hydrate.js` before `nav.js` adds another 28 bytes to `runtime.js`.

## 5. Rules for hosts

The implementation adds these to
`framework/docs/content/browser-runtime.md`:

- Put one runtime tag on a page. Nothing enforces this. A second tag replaces
  `window.__gofastr` under modules that already hold the first one.
- Place `HydrationTagFor` after its container. It looks the container up once,
  while the script runs.
- Replace what is inside the container, or inside `<body>`, not the element
  itself. The engine stays attached to the element it started with.
- A scoped container gets signals and the `RootScoped` behaviors. It does not
  get live-region roles on signals, `data-cui-prefetch`, toasts or component
  CSS. Use `<output>`, or set `role="status"`, for a value that should be
  announced.
- A site that enforces Trusted Types must allow the `gofastr` policy.

## 6. Decisions on the earlier open questions

1. **Live-region roles and prefetch in scoped containers: not included.** The
   host owns its markup, and a scoped behavior loads when its marker appears, so
   there is nothing to prefetch.
2. **`data-cui-os` on a container: removed**, in the second pull request.
3. **Router modules without a router: never loaded**, in the second pull
   request, through `_routeModules`.

## 7. Alternatives rejected

- **Leave the engine in `loader.js`.** Loading a module and deciding when to look
  for one change for different reasons, and the observer needs hooks that only
  the host fragments can supply.
- **One `boot.js` with a flag per host.** Code that is absent cannot be turned
  back on by mistake, which is why the embed bundle omits `nav.js`
  (`runtime.bundle/embed-omits-nav`).
- **A factory that returns an object.** Property names are not shortened by the
  minifier, and nothing needs more than one engine per page.
- **A public factory or several containers per page.** #1360 defers both. Every
  behavior module keeps one set of state per document.
- **A test-only bundle for the engine.** `hydration-root.js` is the engine plus
  five lines, with no navigation and no widget discovery, so the tests use it
  and `hydration.js` directly.

## 8. Tests

All of these extend existing files. Those marked "prototype" already pass on the
working build described in section 4.

| #1360 criterion | Proof |
|---|---|
| One implementation, usable without navigation or widgets | `fragment_composition_test.go`: all five bundles contain `hydrate.js` unchanged, only `hydrate.js` creates a `MutationObserver`, it names no host feature, and every fragment follows the ones it depends on. That last check needs `boot` and `rpc-stub` declared in `fragments.go`. |
| No matching control, no module. Two inserted controls, one request, no doubled events | `behavior_e2e_test.go`, `checkTabInsertions` (prototype). Extend it to count exactly one click per key press and to check that both panels switch. Pressing an arrow key and reading the selected tab does not notice a doubled handler. Add a case that inserts the second control while the first request is open. |
| Scoped signals, tabs, numbers and conditional fields work; outside markup is untouched; bad roots do nothing; other modules are refused | The existing `TestE2E_Hydration*` tests (prototype). Add a container that starts with a seeded counter, one that is filled while detached, and refusals for `poll`, `toString` and `../evil` (prototype). |
| Contract and sizes hold | `budget_test.go` with the limits in section 4, reporting all five bundles. |

Also needed:

- A host transport that calls `loadModule` during startup gets its module
  (prototype).
- A page that defines both `loadPage` and `window.__gofastr_routes` requests no
  router module from `hydration.js` or `embed-runtime.js`, and all four from
  `runtime.js` (prototype). This replaces `TestBootToleratesAMissingNav`, which
  looks for the text of the check being removed.
- `frag/SYMBOLS.txt` and `assets.tar.gz` are regenerated.

The implementation updates `runtime-contract.md`, `browser-runtime.md` and
`runtime-minification.md`, and adds `hydrate` to
`primitives/runtime/bundle/primitive.yml` and
`primitives/runtime/fragmentmap/primitive.yml`.

## 9. Known problems this does not fix

- A scoped copy button with a toast falls back to a toast in the host's
  `<body>`.
- `transition.js` wraps `__gofastr.refresh`, which does not exist without the
  router, so calling it there throws.
- `fragments.go` lists `data-cui-prefetch` under `kernel`, but its handler is in
  `boot.js`.
