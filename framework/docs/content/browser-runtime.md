# Hydration and navigation

You can watch GoFastr load a component’s JavaScript as you move between pages in these docs.

Open the [Date picker range example](/components/datepicker#range), select two days in the displayed month, then use **Back** to return to this article. Open the picker again and try another range.

<!-- browser-inspector -->

Go rendered the calendar. Selecting dates happened in your browser. The JavaScript responsible for that interaction only needed to load once.

## Server rendering

On a direct visit, GoFastr renders the requested screen inside its layout. The initial HTML contains the article, navigation, headings and code samples. You can read the page before JavaScript runs.

## Progressive hydration

Interactive components include markers in their HTML. The date picker emits `data-hui-datepicker`. The browser runtime recognizes that marker and attaches behavior to the elements the server already rendered.

We call this **render-driven progressive hydration**. The same process runs when new HTML arrives through navigation or an in-page update.

## Runtime tree shaking

The application may contain dozens of interactive components. That doesn’t mean every page needs their JavaScript.

GoFastr uses a shared runtime core and loads additional behavior modules according to the HTML it encounters. This guide has no calendar, so it doesn’t need `headless-datepicker.js`. Once loaded, that module can handle subsequent calendars.

To check, open the Network panel and filter for `headless-datepicker.js`. Start with a fresh load of this guide. You should see one request on the first trip to the picker and no additional request on the second.

There’s no separate frontend build to configure.

## Hydrate a control in an existing Go page

Keep your HTTP server, templates and CSS. Mount `widget.HydrationHandler()` once on your mux and put `widget.HydrationTag()` near the end of each page that uses GoFastr controls. This example adds two tabs with the unstyled `framework/headless` package.

<!-- gofastr:compile
-->
```go
package main

import (
	"html/template"
	"log"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/headless"
)

func main() {
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", widget.HydrationHandler())

	page := template.Must(template.New("account").Parse(
		`<!doctype html><title>Account</title><main>{{.Tabs}}</main>{{.Runtime}}`))
	mux.HandleFunc("GET /account", func(w http.ResponseWriter, r *http.Request) {
		tabs := headless.Tabs(headless.TabsProps{
			Name: "account",
			Tabs: []headless.Tab{
				{Label: "Profile", Panel: render.Text("Your profile")},
				{Label: "Settings", Panel: render.Text("Your settings")},
			},
		}, nil)
		if err := page.Execute(w, struct{ Tabs, Runtime template.HTML }{
			template.HTML(tabs), template.HTML(widget.HydrationTag()),
		}); err != nil {
			log.Print(err)
		}
	})
	log.Fatal(http.ListenAndServe("localhost:8080", mux))
}
```

Open `/account`, focus the first tab and press **Right Arrow**. The browser loads `headless-tabs.js` for the control. You can also start with an empty `main` and insert the tabs later from an HTML response. Send only the control in each fragment. The runtime watches the document for new markers and reuses the module.

Keep the full `/__gofastr/` path when mounting the handler. Stripping the prefix breaks script requests. Only mark trusted component and runtime output as `template.HTML`. Pass user text through `render.Text` or let `html/template` escape it.

Choose one pair for a page and its server. All three serve behavior modules on demand and leave application routes and stylesheets to the host.

| What you need | Mount on the mux | Include once per document |
| --- | --- | --- |
| Signals and supported controls inside one container | `widget.HydrationHandler()` | `widget.HydrationTagFor("account")` |
| Lazy hydration inside one container (e.g. below the fold) | `widget.HydrationHandler()` | `widget.HydrationTagForLazy("account", "visible")` |
| Controls across an existing page | `widget.HydrationHandler()` | `widget.HydrationTag()` |
| Lazy hydration across an existing page | `widget.HydrationHandler()` | `widget.HydrationTagLazy("interaction")` |
| GoFastr navigation and widget discovery | `widget.RuntimeHandler()` | `widget.RuntimeTag()` |

The document-wide hydration tag loads `hydration.js` and the modules for your controls. There is no widget catalog request or idle active-link download. The full runtime also discovers widgets registered in the process. See [Widgets](widgets.md) to mount their endpoints. Mixing handlers and tags causes a 404 for the startup script.

### Defer runtime JavaScript until needed

When visitors mostly read, scroll, or follow links without touching interactive controls, defer GoFastr's runtime with a trigger mode:

- **Full GoFastr screens (`core-ui/app`)**: pass `app.LazyJS(mode)` as a screen option alongside `app.Shared(...)` or `app.AsArticle()`:
  - `app.LazyInteraction` (`"interaction"`): download `manifest.js` and `runtime.js` only when the user interacts with a GoFastr control.
  - `app.LazyHover` (`"hover"`): warm on `pointerover` / `focusin` of an interactive control.
  - `app.LazyVisible` (`"visible"`): load via `IntersectionObserver` (`200px` rootMargin) when an interactive control nears the viewport.
  - `app.LazyIdle` (`"idle"`): load on `requestIdleCallback` (with a 2 s timeout fallback).
  - `app.LazyNever` (`"never"`): emit **0 B** of GoFastr runtime JS (no `manifest.js`, `runtime.js`, `lazy.js`, or module preloads; shared pages without native POST forms also omit `visitor.js`, while shared pages with a native POST form keep a minimal `visitor.js` so CSRF submission still works). Screens carrying `data-cui-confirm`, `data-cui-spa`, or `data-hui-leave-guard` automatically promote to `idle` (with `rpc`/`confirm` preloads) so confirmation dialogs and offline form handling never drop silently.
  - A screen with a control that must work without, or before, an action `lazy.js` captures loads at `idle` instead of `interaction`, `hover` or `visible`. Examples are a saved draft, a growing textarea, a scroll effect, a drag handle and a registered behaviour with a `keydown` interaction. `never` stays `never`. Polls and live updates do not change the mode, so they start at the trigger you asked for. 
  - A screen with a record picker (`data-hui-combobox-pick`) does not use `app.LazyJS`: it gets the normal eager runtime, also when it asks for `idle`, because a name cleared before the JS is in would send the old record. `never` stays `never`. [The full rules](runtime-contract.md) name the option for your own behaviours, `registry.LazyLoad`.
- **Standalone Go servers (`core-ui/widget`)**: call `widget.HydrationTagLazy(mode)` or `widget.HydrationTagForLazy(rootID, mode)` with `"interaction"`, `"hover"`, `"visible"`, or `"idle"`. These keep the mode you pass, so use `"idle"` around a control that cannot wait for that action, and the normal `widget.HydrationTag()` or `widget.HydrationTagFor(rootID)` around a record picker. `widget.HydrationHandler()` and `widget.MountRuntime` serve `/__gofastr/lazy.js` automatically.

When a screen has an active script registered with `RegisterExternalScript`, `RegisterDocumentScript` (in scope for that route), or `WithExtraScripts` (such as `battery/desktop` or `battery/localfirst`), `uihost` logs a one-time warning and serves the eager `runtime.js` before those scripts so their post-runtime ordering contract holds; out-of-scope routes keep their `app.LazyJS` mode.

`/__gofastr/lazy.js` runs as a deferred external script (strict CSP and Trusted Types compatible), captures pre-hydration clicks, the keys each control acts on, GoFastr form submits, and reactive inputs in FIFO order, awaits any matching demand modules after loading, removes its own listeners, and replays the captured events without dropping the first interaction. A replayed Save sends what the form held when the user pressed it, plus what earlier queued actions filled in, and later edits stay on screen. The one exception is a file input: if the chosen file changed after Save, that Save is not sent and the user must press it again. Plain `<a href>` links, native text selection, and native `<input>` typing stay unblocked, and so do keys and clicks the live control would ignore, such as Alt+Left on a tab or a Ctrl click on a link.

### Keep hydration inside one container

If another part of the page already uses matching markup, give the GoFastr controls a stable parent. In the example above, use `<main id="account">{{.Tabs}}</main>` and replace `widget.HydrationTag()` with `widget.HydrationTagFor("account")`. Pass the element ID without a leading `#`. Keep the script after the container. A missing or duplicate ID leaves the page alone.

The browser loads `hydration-root.js`. Signals, tabs, counters, number inputs, sliders, range sliders, JSON checks, conditional fields, validation and copy buttons work inside the container, including on fragments inserted later. The host can replace the contents while keeping the parent in place. A tab strip elsewhere on the page neither requests the module nor responds to its handlers. Use the document-wide tag if you need other built-in controls, RPC forms or GoFastr actions.

For a live count, put both elements inside the container. The number module loads when the output appears. It uses the nearest `lang` on the container or its ancestors when the signal changes. A matching output elsewhere on the page keeps its own text.

```html
<button type="button" data-cui-signal-inc="orders">Add order</button>
<output data-cui-signal="orders" data-cui-signal-mode="number">0</output>
```

For a [conditional field](runtime-contract.md), put the form, the watched control and the `headless.ConditionalField` region inside the container. The form itself can be the root. For example, a region with `When: "plan", Value: "pro"` follows the plan selected in that form on input, change and reset. An input outside the container cannot drive it, even with a matching `form` attribute. Without JavaScript, all fields stay visible.

Keep a complete control inside the root, including the copy source for a copy button. A successful copy updates its local status. Page-wide copy toasts require document hydration. Live validation summaries list errors from fields inside the container. The browser still checks every associated field on submit, including any outside the root.

Use a single hydration root and a single runtime tag per document. The runtime still publishes `window.__gofastr`. Custom behaviors opt in with [`registry.RootScoped()`](runtime-contract.md) and must keep their listeners and DOM changes inside the root.

Host integration rules:

- **Put one runtime tag on a page.** Nothing enforces this. A second tag replaces `window.__gofastr` under modules that already hold the first one.
- **Place `HydrationTagFor` after its container.** It looks the container up once, while the script runs.
- **Replace what is inside the container, or inside `<body>`, not the element itself.** The hydration engine stays attached to the element it started with.
- **Scoped containers are minimal.** A scoped container gets signals and the `RootScoped` behaviors. It does not get live-region roles on signals, `data-cui-prefetch`, toasts or component CSS. Use `<output>`, or set `role="status"`, for a value that should be announced.
- **Trusted Types.** A site that enforces Trusted Types must allow the `gofastr` policy.

With `widget.HydrationTag()`, the browser submits a `data-cui-spa` search form with `method="get"` directly to its action. No navigation listener is needed for that form.

If a control specifies `data-cui-rpc-navigate`, connect your router to [`gofastr:requestnavigate`](runtime-contract.md) on `window`. Acknowledge the event with `preventDefault()` and route to `event.detail.href`. Without a listener, the runtime warns and leaves the current page in place.

### Style a control without a GoFastr layout

Use `framework/ui` when you want the kit's styles on a page your server renders. This example serves the theme variables and just the component sheets selected by the rendered field. It keeps the host's layout and serves CSS from its own URL.

<!-- gofastr:compile
-->
```go
package main

import (
	"fmt"
	"log"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
)

func main() {
	field := ui.NumberInput(ui.NumberInputConfig{
		Name: "seats", Label: "Seats", Min: 1, Max: 10, Value: 2,
	})
	th := theme.Default()
	css := th.CSSCustomProperties() + "\n" + ui.ComponentCSS(field, th)
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", widget.HydrationHandler())
	mux.HandleFunc("GET /seats.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		fmt.Fprint(w, css)
	})
	mux.HandleFunc("GET /seats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html lang="en"><head><title>Seats</title>
<link rel="stylesheet" href="/seats.css"></head><body>
<main id="booking">%s</main>%s</body></html>`, field, widget.HydrationTagFor("booking"))
	})
	log.Fatal(http.ListenAndServe("localhost:8080", mux))
}
```

Open `/seats` and click **+**. The stepper loads `headless-controls.js` and moves from 2 to 3. A carousel sheet and its behavior are absent. The hydration boundary limits JavaScript. Theme variables and color scheme apply to the document, so reuse your existing theme if the host already emits them. Use `framework/headless` for complete control over styling.

The CSS scan uses the HTML you pass to `ui.ComponentCSS`. Include any additional components you plan to insert later in that scan or serve their styles with the fragment. The hydration runtime discovers their JavaScript automatically.

### Refresh an island from a host endpoint

Keep the host's request code and bind the result to a signal inside the hydration root. For example, render this region inside `#booking` and have `GET /booking/options` return just its contents as HTML. The server can render a tab strip or a number input with the same Go functions as the initial page.

```html
<section data-island="booking-options" data-cui-signal="options" data-cui-signal-mode="html"></section>
```

In the host's JavaScript, call this function after the scoped runtime has loaded. Pass the host's abort signal so it can cancel a superseded request.

```js
async function refreshOptions(signal) {
  const runtime = window.__gofastr;
  const response = await runtime.fetch("/booking/options", {
    mode: "same-origin", redirect: "error", signal
  });
  const type = response.headers.get("Content-Type") || "";
  if (!response.ok || type.split(";")[0].trim().toLowerCase() !== "text/html") {
    throw new Error("Could not load booking options");
  }
  const html = await response.text();
  if (!signal.aborted && runtime.root.isConnected) runtime.setSignal("options", html);
}
```

Use HTML mode only with trusted server markup. Escape user values at render time. Use a text binding for plain text. The host handles authentication, errors and styles. The scoped runtime hydrates the returned controls and leaves matching signals elsewhere alone. No widget catalog or SSE subscription is needed. For automatic `data-cui-rpc` form handling, use document hydration.

## Delta navigation

These guides share a [persistent layout](layouts.md) defined with `app.NewLayout`. The sidebar belongs to the layout. The article occupies its primary slot. Breadcrumbs, the page outline and the Previous and Next links occupy named **outlets**.

On a live GoFastr server, the server finds the deepest layout both screens share and returns HTML for the changing regions. The sidebar stays mounted. The layout defines those regions, so the browser doesn’t need to compare two entire DOM trees.

Try [Shared layouts](/tour/counter/#tour-navigation) in the tour. Increment the counter, switch from **counter.go** to **layout.go**, then go Back. The counter belongs to the layout, so it keeps its value. Only the code sample occupies `tree.Primary()`.

The offline docs that `gofastr docs serve` downloads are a [static export](static-export.md). The browser fetches a complete HTML file on an uncached visit and can replace the sidebar too. It still reuses the date picker module. Selecting dates works locally; requesting another month needs a live Go handler.

<!-- browser-response -->

### Inspect the response

In the docs layout, `tree.Primary()` marks the article and `tree.Place` reserves each outlet. On an uncached trip to the picker, the browser sends the previous path and asks for outlet fills. A live GoFastr server names the shared slot in `X-Gofastr-Swap`.

```text wrap
GET /components/datepicker
X-Gofastr-Navigate: 1
X-Gofastr-From: /docs/browser-runtime
X-Gofastr-Fills: 2

Response
X-Gofastr-Swap: g:/:docs
```

The response contains `data-cui-fill` templates. The primary slot gets the gallery article, the breadcrumbs get a new path, and the outline gets the picker’s page sections. The picker has no pager, so that fill is empty and clears the guide’s pager. The sidebar isn’t in the response. **Back** restores the guide’s article, breadcrumbs, outline and pager.

<!-- browser-example -->

### Try a shared layout

Here’s a smaller version of the docs layout. It has two articles, a shared sidebar, and one outlet for a related link. In an empty directory, run `go mod init example.com/guide` and put this in `main.go`:

<!-- gofastr:compile
-->
```go
package main

import (
	"context"
	"log"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func main() {
	pages := app.NewApp("Guide")
	related := app.NewOutlet("related")
	intro := ui.Link(ui.LinkConfig{Href: "/docs/intro", Text: "Introduction"})
	layouts := ui.Link(ui.LinkConfig{Href: "/docs/layouts", Text: "Layouts"})
	frame := app.NewLayout("docs", app.LayoutSpec{
		Outlets: []*app.Outlet{related},
	}, func(_ context.Context, tree *app.LayoutTree) render.HTML {
		return ui.ContentRow(ui.ContentRowConfig{
			Sidebar:    ui.Stack(ui.StackConfig{}, intro, layouts),
			Aside:      tree.Place(related),
			AsideLabel: "Related article",
		}, tree.Primary())
	})

	group := app.NewScreenGroup("/docs", frame)
	article := func(path, title string, other render.HTML) {
		heading := html.Heading(html.HeadingConfig{Level: 1}, render.Text(title))
		screen := app.NewScreen(path, app.NewStaticComponent(heading)).WithTitle(title)
		group.Screen(screen.Fill(related, app.NewStaticComponent(other)), nil)
	}
	article("/docs/intro", "Introduction", layouts)
	article("/docs/layouts", "Layouts", intro)
	pages.Router.ScreenGroup(group)
	server := framework.NewApp()
	server.Mount(uihost.New(pages))
	if err := server.Start("localhost:8080"); err != nil {
		log.Fatal(err)
	}
}
```

Run `go mod tidy`, then `gofastr dev`. Open the browser’s Network panel, visit `/docs/intro` on the local server, and follow **Layouts**. Compare the initial document with the response for `/docs/layouts`. Look for two `data-cui-fill` templates: one holds the new heading, the other the related link. The sidebar is missing from that response by design.

| Part of the example | What happens on a sibling navigation |
|---|---|
| `app.NewScreenGroup` and `app.NewLayout` | Both routes share the docs frame, so its sidebar stays in place. |
| `tree.Primary()` | The new screen supplies the article heading. |
| `tree.Place(related)` and `screen.Fill` | The layout reserves the space and the destination supplies the related link. |

See [Screens and layouts](layouts.md) for nested groups, defaults, and route-dependent content. The [runtime contract](runtime-contract.md) covers the markers and navigation protocol.

<!-- browser-updates -->

## Updating a page

For interactions that stay on the current page, choose based on where the data lives and how soon it needs to update:

| What you need | Use |
|---|---|
| Toggle something already on screen | [Signals](signal-store.md) |
| Submit a form and receive updated HTML | [Island RPC](interactive-patterns.md) |
| Check whether a background job finished | [Polling](live-dashboards.md) |
| Receive live updates from other users | [Server-sent events](presence.md) |
| Navigate to a different screen | [Delta navigation](#delta-navigation) |

If the change should have a shareable URL, use a link instead. For example, put a list’s page and sort order in the query string and let the server render the result. See the [reactivity guide](reactivity.md) for working examples of each update mechanism.

## Common mistakes

- **Putting the article title in the shared sidebar as ordinary text.** It will still show the first title after a sibling navigation. Put changing content in the screen, an outlet, or a route area.
- **Waiting for an event to confirm a save.** Return success or validation errors in the RPC response. Reserve the event stream for changes the browser didn’t request.
