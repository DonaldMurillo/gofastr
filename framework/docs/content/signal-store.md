# Signal store (shared client state)

`core-ui/store` adds Go typing, namespacing, SSR seeding, and CSP-safe computed values on top of the runtime's signal bus. One producer (a screen `Load` or island RPC) updates a slice; every bound consumer on the page updates client-side with zero extra server round-trips.

## Producer → signal → consumers

```go
var Org = store.New("org")
var CompanyName = Org.String("companyName", "Acme Corp").Global()

// Producer: seed per-request value in Load(ctx) and publish updates from RPCs.
func (s *SettingsScreen) Load(ctx context.Context) error {
    CompanyName.Seed(ctx, s.tenant.Name)
    return nil
}
editBtn := interactive.OnClick(ui.Button(ui.ButtonConfig{Label: "Rename"}),
    CompanyName.Publish(interactive.Post("/island/org/rename")))

// Consumers: bind inside RenderCtx(ctx) so SSR stamps the seeded value.
header := CompanyName.Bind(ctx, "span", map[string]string{"class": "site-name"})
title  := CompanyName.BindAttr(ctx, "a", "title", map[string]string{"href": "/"})
```

## Declaring slices & scope

```go
s := store.New("cart")
count := s.Int("count", 0)                   // cart.count
label := s.String("label", "")               // cart.label
open  := s.Bool("open", false)               // cart.open
items := store.JSON[[]Item](s, "items", nil) // generic free function

count.Global() // preserve across SPA navigations
```

- Names allow letters, digits, `.`, `_`, `-`. Re-declaring a name with a different default panics; identical re-declaration is idempotent. The check is `reflect.DeepEqual` between the value you pass and the value first passed (not the `store.JSON` snapshot): passing the same pointer, map or slice again always matches, while two separate non-nil funcs never do, even closures over the same data. The check reads the first value as it is when you re-declare, so editing it in place changes what a later declaration must match: treat a declared default as read-only. An accepted re-declaration shares the first snapshot, so every handle keeps the same default and seed.
- **Page-scoped (default):** Seeded only on pages that reference the slice; resets on navigation and restores on Back/Forward.
- **App-global (`.Global()`):** Seeded on every page and preserved across client-side navigations (for cart counts, org name, UI state).

The host emits seeds in an inert `<script type="application/json" id="gofastr-signals">` block (and `#gofastr-signals-partial` on SPA swaps) before hydration so SSR DOM and client signals never drift.

## Using slices with components & attributes

`ui.Counter`, `ui.Tabs`, `ui.SignalToggle` and `ui.StatusPill` accept a `Slice` field alongside `Ctx` so SSR renders the seeded value:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/framework/ui"
import "github.com/DonaldMurillo/gofastr/core-ui/store"
var ctx context.Context
-->
```go
var cartCount = store.New("cart").Int("count", 0)

cartCount.Seed(ctx, 7) // in the screen's Load(ctx)
ui.Counter(ui.CounterConfig{Slice: cartCount, Ctx: ctx}) // renders 7
```

`ui.StatusPill` takes a `*store.Slice[string]`, computed or not, and makes `Label` optional. It binds a label span inside the pill, so the dot stays when the text changes. Seed a computed slice with the reducer's output for the same inputs, or the label changes on hydration. `ExtraAttrs` still drops `data-cui-*`, so bind through `Slice`, not by copying the pill's classes onto `slice.Bind`:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/framework/ui"
import "github.com/DonaldMurillo/gofastr/core-ui/html"
import "github.com/DonaldMurillo/gofastr/core-ui/store"
var ctx context.Context
var dash = store.New("dash")
-->
```go
var status = store.Computed[string](dash, "status", "dash.status", "dash.incidentsOpen")

status.Seed(ctx, "All systems operational") // the reducer's label for the SSR counts
ui.StatusPill(ui.StatusPillConfig{
	Slice:      status,
	Ctx:        ctx,
	Tone:       ui.StatusPillAccent,
	ExtraAttrs: html.Attrs{"aria-live": "polite", "aria-atomic": "true"},
})
```

Read the resolved per-request value in custom components with `slice.Value(ctx)` (not `Default()`).

`store.JSON` snapshots its default at declaration without changing its Go type.
`Default()`, the default fallback of `Value(ctx)`, and seed resolution each
copy that snapshot. The copy follows maps, slices, arrays, pointers, interfaces
and exported struct fields, including fields promoted from an embedded
unexported struct. A struct embedded by pointer (`*inner`) stays shared with
the original when its type is unexported. Map keys retain their identity; keep
any state reachable only through keys, unexported fields, closures, an
unexported struct embedded by pointer or custom marshalers immutable.
A copied slice keeps its length but not its spare capacity, so a custom
`MarshalJSON` that reads past `len` may encode differently; give such a value
to each request with `Seed(ctx, value)`.
To set a value for a request, use `Seed(ctx, value)` instead of editing the default.

For `BindAttr`: boolean HTML attributes (`disabled`, `hidden`, `checked`, `open`, `selected`) are omitted/removed for falsy values (`false`, `null`, `""`, `0`, `"false"`) and set with live DOM property sync for `checked`, `selected`, and `value`. URL-bearing attributes enforce `javascript:`/`data:` scheme blocking.

## Computed (derived) values

Derive client-side values from other slices with `store.Computed` (cycles panic at declaration time):

```go
var Greeting = store.Computed[string](Org, "greeting", "greet", "org.companyName")
greetEl := Greeting.Bind(ctx, "h1", nil)
```

If you pass dependencies as `deps...`, later edits to that slice do not change
which dependencies the binding uses.
Redeclaring the same computed name panics if the reducer or the ordered list
of dependencies differs from the first declaration.
A computed may read a `route.*` signal, but its value then comes from the
URL, so `BindHTML` on it panics, as it does on the route signal itself.
That holds through another computed too: `BindHTML` on a computed over a
computed over `route.query.q` panics. Use `Bind`.

Register the reducer as a real JS function (**no `eval`, CSP-safe**) via `WithExtraScripts` so it loads **after** `runtime.js`:

```js
(window.__gofastr._reducers = window.__gofastr._reducers || {}).greet =
    (v) => 'Hello ' + v['org.companyName'];
```

## Slices fed from a live channel

`live.Feed(ctx, channel, params, key, slice)` seeds a slice from one key
of a live channel's value, read as the viewer through the channel's
join, and keeps it current while the page is open: a patch sent on the
SSE bus updates it, and a lost frame or a reconnect reads it again. It
returns an inert `<template>` to put on the page; show the slice with
its own `Bind`, `BindAttr` or `Computed`. Key `""` feeds the channel's
bump counter into an `int` or `float64` slice. Feed values arrive as
untrusted text, so `BindHTML` never renders them as markup: on a page
where `Feed` fills a slice, the slice's `BindHTML` panics, and a `Feed`
into a slice `BindHTML` already rendered there panics too. The same goes
for a `Computed` that reads the fed slice, directly or through another
computed, and in the browser an html-mode binding of either shows the
value as text, also when the `Feed` template arrives later, in a deferred
outlet, a navigation's outlet fill or a live region's update. One slice
takes one channel address per page: a second address panics. See
[Live data](live-data.md).

## XSS safety

- Seed JSON is double-escaped inside inert `application/json` script tags.
- `Bind` (text mode) HTML-escapes values automatically.
- `BindHTML` writes `innerHTML`—use **only** for trusted server-rendered markup, never user input.

## Common mistakes

- **Re-declaring a slice name with a different default.** Declare shared slices once in a common package and import them.
- **Expecting page-scoped slices to survive navigation.** Call `.Global()` for state that persists across routes.
- **Loading computed reducers before `runtime.js`.** `runtime.js` initializes `window.__gofastr` on boot and overwrites earlier `_reducers` maps; ship reducers via `WithExtraScripts`.
- **Calling `Bind(ctx, ...)` outside `RenderCtx(ctx)`.** Passing `context.Background()` stamps the default instead of the seeded request value.
- **Using `BindHTML` with user-controlled strings.** Always use `Bind` (text mode) unless you control every byte of the HTML.
- **Feeding one slice from two channel addresses on a page.** `live.Feed` panics; declare a slice per address.
