# Dev-mode livereload and inspector

When you run `gofastr dev`, GoFastr watches your source files, rebuilds and restarts on save, swaps the new build into open browser tabs without reloading them, enables the visual layout inspector (`Alt+Shift+L`), and activates dev-mode MCP tools automatically — zero app code required.

## Environment gates

| Variable | Default | Effect |
| --- | --- | --- |
| `GOFASTR_DEV` | unset | Set to `1` by `gofastr dev`; activates livereload, dev MCP, and uncached static assets |
| `GOFASTR_ENV` | unset | `production`, `prod`, `live`, or `staging` acts as a hard kill switch disabling dev features even if `GOFASTR_DEV=1` |
| `GOFASTR_DEV_LIVERELOAD` | unset (on) | Set to `0` to leave open tabs alone while keeping rebuild-on-save |
| `GOFASTR_DEV_SWAP` | unset (on) | Set to `0` to reload open tabs on every rebuild instead of swapping the new build in |
| `GOFASTR_DEV_LAYOUT` | unset (on) | Set to `0` to disable the layout overlay script |
| `GOFASTR_DEV_MCP` | unset (on) | Set to `0` to disable dev-mode `/mcp` auto-mount |

## How livereload works

- `framework.NewApp()` registers `GET /__livereload` (SSE stream sending a build ID on connect) and `GET /__livereload.js` (CSP-safe external script injected automatically into `uihost` and full HTML responses).
- Open tabs change only when a reconnect reports a **new** build ID; a dropped connection alone changes nothing. A tab asks again every 150 ms for the first three seconds, then less and less often, up to every two seconds. After an error answer it waits two seconds, and after 20 in a row it stops. If the server refuses the very first request for the stream, the tab does not ask again.
- Every response carries the build ID in a `Server-Timing: gofastr-build` header, so a tab knows which build rendered it. A handler that replaces that header with `Header().Set` hides the build ID, and its page reloads on every build. Use `Header().Add`.
- **Hold page while building/failing:** during builds or compile/a11y failures, `gofastr dev` holds the port and answers `503` with compiler/lint output (localhost only; the output and the hold's `/__livereload` stream answer only the bind's own loopback host names). A tab that was open before the failure keeps its page and shows the output in a panel at the bottom, above any open dialog. **Tab** reaches the panel, **Escape** or **Hide** closes it, and it goes away when your fix compiles. A page without the GoFastr runtime, or any page with `GOFASTR_DEV_SWAP=0`, reloads into the hold page instead. A tab opened during the failure shows the hold page and reloads once the app is back.
- **Loopback-only by default:** if you bind a non-loopback address (`0.0.0.0:8080`), livereload and dev MCP turn off unless you opt in with `GOFASTR_DEV_LIVERELOAD_EXPOSE=1` or `GOFASTR_DEV_MCP_EXPOSE=1` (exposing dev MCP grants unauthenticated remote access). `dev.LiveReloadKept(loopback)` is that rule for livereload, and the `gofastr dev` hold page applies it too.
- **One connection per tab:** each open tab holds its `/__livereload` stream. Over HTTP/1.1 a browser opens six connections to one host, so a seventh tab waits until you close one.
- **Uncached project assets:** static files serve with `Cache-Control: no-store` in dev mode so CSS/JS edits never stick in browser cache.

## Hot swap

On a new build the tab asks for its own address again, compares that HTML with what the last build rendered, and changes only what differs. Typed text, focus, scroll position, signals and open dialogs stay. An edit inside an open modal or panel shows up in it. Changed stylesheets load before the old ones are dropped, and if you save again while they load, the tab keeps the old ones until the next build is up.

When an edit replaces a form field, for example because you wrapped its form in a `<div>`, what you typed moves to the field that took its place: the same tag, type, `name` and `id`, in a row with the same text. If the new build has no such field, or the number of fields that match differs, the console names the field whose text it dropped.

What you typed stays only while its form sends it to the same place. When the edit changes an address in the form (`action`, `formaction`, `data-cui-rpc`), its method, a `data-param-*` value or a hidden field, the tab resets the form and the console names the fields. A hidden field with a new value on every render, such as a CSRF token, does not count. Without this, a reply typed for record 7 could be sent to record 8.

A field in a row, a card or any other repeated part is also cleared, and named in the console, when the edit gives that part another record: the part no longer has the words that told it from the ones beside it, or the field has another `name`.

```bash
gofastr dev                      # swap, with a full reload as the fallback
GOFASTR_DEV_SWAP=0 gofastr dev   # always a full reload
```

The browser console says which one happened, and why:

```text
[gofastr] swapped the new build in, 48 ms
[gofastr] reloaded the page: the routes, actions or runtime modules changed
```

A tab does a full reload when:

- a script changed: the runtime, one of its modules, or a file you serve from `WithExtraScripts`, or an attribute on its tag such as `type="module"`
- an image, a font or a file behind a CSS `@import` changed at the same address, or the page got it just before the restart and the tab could not check it in time
- a security header of the page changed (`Content-Security-Policy`, `Permissions-Policy`, `Referrer-Policy`, `Cross-Origin-Opener-Policy`, `Cross-Origin-Embedder-Policy`), or a `<meta http-equiv>`
- a screen, server action or runtime module was added, renamed or removed
- the page has changed the text or attribute your edit touches since it loaded, or [something around it](#what-counts-as-around-an-edit)
- the server's data changed between the page load and the tab's second request for it
- your edit replaces or removes an element, and the page has changed or added something inside it, or a dialog or popover inside it is open
- CSS changed for a component the page only got through a client navigation, or a `<style>` block changed
- the page links another stylesheet than before
- an inline event handler (`onclick`) or a shadow root changed
- an open widget's own configuration changed, or it is gone from the new build
- a page is open over another one (`app.InterceptFrom`)
- a changed stylesheet fails to load, or takes more than 10 seconds
- the new build redirects the page or answers it with an error
- the page does not run the GoFastr runtime, such as a static HTML file

`gofastr dev` rebuilds when a `.go`, `.js`, `.css`, `.html` or `.md` file changes. An edited image shows with the next rebuild.

### What counts as around an edit

An edit is made for the record the server rendered there. If your script, a server action or a poll has put another record in its place, a new Delete link would point at the wrong one. So the tab checks everything in the same `<main>`, or everything outside `<main>` for an edit to the layout, and reloads if any of this differs from what the server sent:

- the text, and the order of the elements
- an element the page added that has text, or that took the place of another
- an `id`, `href`, `src`, `alt`, `title`, `action`, `method`, `data-cui-rpc` or `data-param-*` attribute

A part the page removed does not count, nor does a class or any other attribute. Two kinds of element may show something else, as long as your edit is not inside them:

- **A region that changes on its own:** `data-cui-poll`, `data-island`, `data-cui-live`, an outlet or area of a layout, a widget, and an element that shows a signal's value.
- **A readout:** `<output>`, and an element with `aria-live` or `role="status"`, `"alert"`, `"log"` or `"timer"`.

A clock that your own script writes into a plain `<p>` makes every edit to that page a full reload. Give it `role="timer"`, or write it through a signal. The console names the element:

```text
[gofastr] reloaded the page: the page has changed p#clock
```

An edit inside a polled region that has polled since takes the new build's content for the whole region, as the next poll would.

### What the tab does not swap

A region that a server action filled after the page loaded is not part of the page's own render. The tab leaves it as the last build rendered it and names it in the console:

```text
[gofastr] still from the last build, until the server sends it again: div#results
```

Only HTML and CSS are swapped. Your Go process restarts on every build, so anything it held in memory is gone. Keep state in the database or in signals ([reactivity](reactivity.md)).

### Extra requests in dev

To have something to compare with, the tab requests each page a second time, right after it loads and after each client navigation. If the two answers differ, it asks a third time about a second later, to tell what every render changes, such as a clock, from data that changed on the server. In dev, a screen's `Load` therefore runs two or three times per visit. After a rebuild it requests the new page once, or twice when the page has hidden form fields. Nothing is requested twice with `GOFASTR_DEV_SWAP=0` or in production.

## Layout inspector (`Alt+Shift+L` / `Option+Shift+L`)

Press **Alt+Shift+L** on any dev page to toggle an overlay outlining `data-cui-layout` (purple), `data-cui-layout-slot` (blue), outlets/areas (teal), style scopes (amber), islands/widgets (green/pink), scroll boxes (grey), and **horizontal viewport overflows** (red, with pixel count). Resize to mobile widths to spot layout overflow instantly. Programmatic API: `window.__gofastrDevLayout` (`show()`, `hide()`, `toggle()`, `findings`).

`framework.NewApp` and `uihost` wire both dev scripts for you. On a bare `core/router.Router` with no uihost, call `dev.MaybeRegisterLiveReload(router)` and `dev.MaybeRegisterLayoutLayer(router)` (`framework/dev`): both check `dev.Enabled()` so nothing is mounted in production, are idempotent, and step aside when the router already has a route at their URL. (The unconditional `dev.RegisterLiveReload` and `dev.RegisterLayoutLayer` helpers assume the caller already checked `dev.Enabled()`.)

## Dev loop + agents

Under `gofastr dev`, GoFastr mounts `/mcp` automatically with introspection tools (`app_routes`, `app_readiness`, `app_config`), module toggles, all CRUD entity data tools, and—when `battery/log` is mounted—debug log tools (`log_recent`, `log_filter`, `log_metrics`, `log_set_level`). See [Agent-ready](agent-ready.md).

## Common mistakes

- **Counting visits, writing to the database or using up a one-time token in a screen's `Load`:** the [extra requests](#extra-requests-in-dev) of the hot swap do it two or three times in dev, and they count against a rate limit. Set `GOFASTR_DEV_SWAP=0` when you need one request per visit.
- **Expecting an edit to an initial signal value to leave the page's value alone:** when the value the server seeds changes, the swap sets the signal to the new one.
- **Setting `GOFASTR_ENV=production` (or `prod`/`live`/`staging`) locally and wondering why livereload stopped:** those values override `GOFASTR_DEV=1`.
- **Registering `/__livereload` or adding `/__livereload.js` to `WithExtraScripts` manually:** already wired automatically in dev mode; doing it by hand causes route collisions or duplicate script tags.
- **Using `GOFASTR_DEV_MCP_EXPOSE=1` on a shared network:** exposes unauthenticated dev MCP tools to anyone who can reach the port.
