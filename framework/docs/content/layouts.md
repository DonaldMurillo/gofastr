# Screens, layouts, outlets, and the layout chain

A **screen** is one route's content. A **layout** is the shared chrome around it—the app shell with a sidebar, header and footer, breadcrumbs, and a docs table of contents. GoFastr has one layout primitive—`core-ui/app.NewLayout`—with outlets, fills, route areas, and nested `ScreenGroup` layers composed from standard `framework/ui` building blocks (`ui.Stack`, `ui.ContentRow`, `ui.Sidebar`, `ui.Container`). On client-side navigation, GoFastr diffs the layout chain and swaps only the layers and slots that changed.

See [UI composition recipes](ui-composition-recipes.md) for complete page shapes.

## The primitive: `app.NewLayout`

`NewLayout(name, spec, build)` renders static chrome around three kinds of dynamic cell: `l.Primary()` (the screen), `l.Place(outlet)` (screen/group-filled slot), and `l.RouteArea(name, fn)` (URL-derived chrome refreshed on every navigation):

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core/render"
type HomeScreen struct{}
func (h *HomeScreen) Render() render.HTML { return render.Text("Home") }
func buildSite(ctx context.Context, l *app.LayoutTree) render.HTML {
	return render.Text("chrome") // replaced below
}
-->
```go
site := app.NewApp("myapp")

shell := app.NewLayout("shell", app.LayoutSpec{}, buildSite)
site.SetDefaultLayout(shell)

site.RegisterScreen(app.NewScreen("/", &HomeScreen{}).WithTitle("Home"), nil)
```

Layer 0's `l.Primary()` renders the page's single `<main id="main-content">`; inner group layers render swap targets inside their parent.

| Need | Tool | Re-renders when |
|---|---|---|
| Route's main content | `l.Primary()` | Every navigation |
| Per-route slot (toolbar actions, context aside, TOC) | `l.Place(outlet)` + `Screen.Fill` / `ScreenGroup.Fill` | Every navigation |
| URL-derived chrome (breadcrumbs, current counts) | `l.RouteArea(name, fn)` | Every navigation |
| Static chrome (header, footer, sidebar) | Plain components in `build` | Only when the layer changes |
| Persistent pane across sibling routes (list/detail) | `ScreenGroup` with its own layout | Only when the group prefix changes |

Do not read route params or query state in static chrome outside a `RouteArea` closure: the value goes stale after the first navigation. `gofastr verify` reports it (the `layoutfunc` analyzer), including a read that only goes to a log. Where the read never reaches the markup, put `//gofastr:allow(layoutfunc) <reason>` on that line or the line above.

## Outlets, fills & route areas

### Outlets (`app.NewOutlet`)

Declare typed outlet handles on `LayoutSpec.Outlets`, place them with `l.Place(o)`, and fill them from screens or groups:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core/render"
var site *app.App
type InboxScreen struct{}
func (i *InboxScreen) Render() render.HTML { return render.Text("Inbox") }
type InboxToolbar struct{}
func (t *InboxToolbar) Render() render.HTML { return render.Text("Toolbar") }
type HelpPanel struct{}
func (h *HelpPanel) Render() render.HTML { return render.Text("Help") }
var build func(ctx context.Context, l *app.LayoutTree) render.HTML
-->
```go
toolbar := app.NewOutlet("toolbar")
aside := app.NewOutlet("aside", app.OutletOptions{
	Default: &HelpPanel{},
})

shell := app.NewLayout("shell", app.LayoutSpec{
	Outlets: []*app.Outlet{toolbar, aside},
}, build)
site.SetDefaultLayout(shell)

site.RegisterScreen(app.NewScreen("/inbox", &InboxScreen{}).
	Fill(toolbar, &InboxToolbar{}), nil)
```

- **Resolution order:** screen `Fill` → innermost-to-outermost `ScreenGroup.Fill` → outlet `Default` → fallback (`FallbackNothing` or `FallbackNotFound`).
- **Declining & containment:** A fill whose `Load` returns `app.ErrNoFill` falls through to the next candidate. Other errors or panics in a fill are logged and contained to that outlet (falling back to `component.ErrorBoundary`, `Default`, or empty) without breaking the page.
- **404 outlet:** Use `FallbackNotFound` (mutually exclusive with `Default`) when an unfilled outlet should turn the request into a 404:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core-ui/app"
stmt: _ = issue
-->
```go
issue := app.NewOutlet("issue", app.OutletOptions{Fallback: app.FallbackNotFound})
```

### Route areas (`l.RouteArea`)

Use a route area for chrome computed uniformly from the current `app.Match` (such as breadcrumbs or sidebar record counts; set `AreaSpec{Inline: true}` for a `<span>` wrapper):

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core/render"
func crumbsArea(ctx context.Context, m app.Match) render.HTML {
	return render.Text(m.Path())
}
var build func(ctx context.Context, l *app.LayoutTree) render.HTML
stmt: _ = shell
-->
```go
shell := app.NewLayout("shell", app.LayoutSpec{
	Areas: []app.AreaSpec{{Name: "crumbs"}},
}, build)
// inside build: l.RouteArea("crumbs", crumbsArea)
```

### Client route signals (`app.Route`)

Static chrome can react to route changes client-side with zero server round-trip via reserved `route.*` text signals (`route.path`, `route.pattern`, `route.title`, `route.params.<name>`, `route.query.<key>`):

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
var ctx context.Context
-->
```go
app.Route.Title.Bind(ctx, "span", nil)
app.Route.Param("id").BindAttr(ctx, "div", "data-issue", nil)
```

Note: active nav links need neither route areas nor signals—the runtime automatically sets `aria-current="page"` on matching `nav a` links (with `data-cui-match-prefix` for prefix matches) and opens parent `<details>` groups.

## Nesting layouts with `ScreenGroup`

`ScreenGroup` nests a layout under a URL prefix (inside the app's default layout unless `.Standalone()` is set):

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core/render"
type IntroScreen struct{}
func (i *IntroScreen) Render() render.HTML { return render.Text("Intro") }
type DeployScreen struct{}
func (d *DeployScreen) Render() render.HTML { return render.Text("Deploy") }
var docsNav *app.Layout
var guidesNav *app.Layout
var application *app.App
-->
```go
docs := app.NewScreenGroup("/docs", docsNav)
docs.Screen(app.NewScreen("/docs/intro", &IntroScreen{}), nil)
guides := docs.SubGroup("guides", guidesNav)
guides.Screen(app.NewScreen("/docs/guides/deploy", &DeployScreen{}), nil)
application.Router.ScreenGroup(docs)
```

- **Parameterized prefixes (master/detail):** Prefix params become part of the layer key so sibling routes inside one project keep the outer list pane and scroll position, while switching projects re-renders it:

<!-- gofastr:compile
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core/render"
type IssueScreen struct{}
func (i *IssueScreen) Render() render.HTML { return render.Text("Issue") }
var projectLayer *app.Layout
var site *app.App
-->
```go
group := app.NewScreenGroup("/projects/{project}", projectLayer)
group.Screen(app.NewScreen("/projects/{project}/issues/{n}", &IssueScreen{}), nil)
site.Router.ScreenGroup(group)
```

Typed prefixes such as `/projects/{project:int}` also use the captured parameter value in the layer key.

- Pass `nil` layout to `SubGroup` to inherit the parent layout, attach group-wide policies as extra args to `NewScreenGroup`, and use `Layout.WithKey(...)` when one layout shape needs a distinct cache identity per context (e.g., per locale).
- **Document-lifetime scripts:** Switching between pages whose `uihost.RegisterDocumentScript` sets differ triggers a real document navigation rather than a partial swap so removed scripts don't linger.

## Shared resolvers & region guards

### Resolvers (`app.NewKey[T]`)

When a screen, its fills, and its guards all need the same looked-up record, declare a typed resolver once per request:

<!-- gofastr:compile
import "context"
import "fmt"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
type Project struct{ Slug string }
func projectBySlug(slug string) (Project, bool) { return Project{}, true }
var group *app.ScreenGroup
var ctx context.Context
stmt: _ = p
stmt: _ = err
-->
```go
var ProjectKey = app.NewKey[Project]("project")

group.Resolve(ProjectKey.From(func(ctx context.Context) (Project, error) {
	m, _ := app.MatchFromContext(ctx)
	p, ok := projectBySlug(m.Param("project"))
	if !ok {
		return Project{}, fmt.Errorf("%s: %w", m.Param("project"), app.ErrNotFound)
	}
	return p, nil
}))
group.Requires(ProjectKey) // runs eagerly before Load; ErrNotFound -> 404 page

p, err := ProjectKey.Get(ctx)
```

Errors read during policies, `Requires`, or screen `Load` become whole-page outcomes (`app.ErrNotFound` → 404, other errors → 500 via `uihost.WithErrorScreen`); errors read only inside a fill or area stay contained to that region.

A resolver can read other keys with `Get(ctx)`, but not its own, and two resolvers cannot read each other: that read returns an error that names them (`project -> team -> project`). A screen's resolver replaces its group's for the same key, so it cannot read the group's value either; give the group's a key of its own.

The screen's `ScreenTitle`, `ScreenDescription` and `ScreenSEO` can read the same key with `Get(ctx)`. They get the value the page already resolved, on a full load and on in-app navigation.

### Region guards

Attach a policy to a single outlet (`OutletOptions.Policy`), area (`AreaSpec.Policy`), or fill (`app.FillPolicy`):

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core-ui/app/decide"
import "github.com/DonaldMurillo/gofastr/core-ui/component"
import "github.com/DonaldMurillo/gofastr/core/render"
type ArchivedNotice struct{}
func (a *ArchivedNotice) Render() render.HTML { return render.Text("Read only") }
func archivedGuard(ctx context.Context) app.Decision {
	return decide.RenderAlt(func() component.Component { return &ArchivedNotice{} })
}
var issue *app.Screen
var aside *app.Outlet
var activity component.Component
-->
```go
issue.Fill(aside, activity, app.FillPolicy(app.PolicyFunc(archivedGuard)))
```

`RenderAlt` and `Block` apply to that region alone; `Redirect` and `decide.NotFound()` apply to the whole page.
A blocked outlet loads only its `Default`, when present. `ErrNoFill` leaves the outlet empty, and a default load error goes through the outlet's usual error handling.

## Deferred outlets, loading states, transitions & owned styles

### Deferred outlets

Slow, read-only fills (activity feeds, recommendations) can stream in parallel after the main page paints on client navigations (first loads and static exports still render inline):

<!-- gofastr:compile
import "time"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/framework/ui"
stmt: _ = aside
-->
```go
aside := app.NewOutlet("aside", app.OutletOptions{
	Deferred: true,
	Loading: &app.Loading{
		Show:  app.LoadingComponent(ui.SkeletonTimeline(ui.SkeletonTimelineConfig{Rows: 3})),
		After: 150 * time.Millisecond,
	},
})
```

### Loading placeholders

Show a skeleton during slow navigations on a screen (`Screen.WithLoading`), group (`ScreenGroup.WithLoading`), outlet, or route area. Use `app.NewContextComponent` when the placeholder needs the reader's locale:

<!-- gofastr:compile
import "context"
import "time"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core-ui/component"
import "github.com/DonaldMurillo/gofastr/core/render"
import "github.com/DonaldMurillo/gofastr/framework/ui"
type ReportsScreen struct{ component.Component }
var reports *app.Screen
-->
```go
reports.WithLoading(&app.Loading{
	Show: app.NewContextComponent(func(ctx context.Context) render.HTML {
		return ui.SkeletonCard(ui.SkeletonCardConfig{Ctx: ctx})
	}),
	After: 150 * time.Millisecond,
	Min:   300 * time.Millisecond,
})
```

### View transitions

Set `Transitions` and `TransitionFor` on a primary or secondary outlet to pick a transition from a named set using the request context. An empty or unknown pick leaves that outlet without a transition.

Declare typed transitions on `Primary` or outlets (`app.Slide(app.Right, d)`, `app.Crossfade(d)`, `app.FadeThrough(d)`, `app.Instant()`, or root `app.ViewTransitionPresetCSS("fade")`). A slide plays mirrored when the visitor goes back. Animations respect `prefers-reduced-motion` and are skipped gracefully if unsupported:

<!-- gofastr:compile
import "context"
import "time"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core/render"
import "github.com/DonaldMurillo/gofastr/framework"
import "github.com/DonaldMurillo/gofastr/framework/uihost"
func build(ctx context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
var site *app.App
var fwApp *framework.App
-->
```go
layout := app.NewLayout("shell", app.LayoutSpec{
	Primary: app.PrimaryConfig{Transition: app.Transition{Name: "page"}},
	Outlets: []*app.Outlet{
		app.NewOutlet("detail", app.OutletOptions{Transition: app.FadeThrough(150 * time.Millisecond)}),
	},
}, build)
site.SetDefaultLayout(layout)
fwApp.Mount(uihost.New(site))
```

### Owned styles (`*.style.css`)

Attach generated CSS handles from `gofastr generate styles` to a layout, screen, or the whole app:

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core/render"
type BoardScreen struct{}
func (b *BoardScreen) Render() render.HTML { return render.Text("Board") }
func build(ctx context.Context, l *app.LayoutTree) render.HTML { return l.Primary() }
var site *app.App
var ShellStyle, BoardStyle, AppStyle app.OwnedStyle
-->
```go
shell := app.NewLayout("shell", app.LayoutSpec{Style: ShellStyle}, build)
site.SetDefaultLayout(shell)
site.RegisterScreen(app.NewScreen("/board", &BoardScreen{}).WithStyle(BoardStyle), nil)
site.WithStyle(AppStyle)
```

Scoped sheets stop at nested owners and load automatically when their owner renders.

## Sidebar, header & shell building blocks (`ui.Stack`, `ui.ContentRow`, phone sheets)

Compose page frames from `framework/ui` structural components:

- **`ui.Stack{Screen: true, StickyHeader: true}`:** Put the `<header>` first inside the stack. The stack fills at least the viewport, pins the header, and publishes `--ui-sticky-top` for rails and toolbars. It also reserves room above focused controls and fragment targets so the header doesn’t cover them when you tab or follow a link.
- **`ui.ContentRow`:** Combines `Sidebar`, `Toolbar`, `Aside`, and `l.Primary()`. Pick one scroll model (mutually exclusive):
  - `Viewport: true` — desktop panes scroll independently (good for full-screen workspaces and `ui.ListDetail`).
  - `Sticky: true` — window stays the scroller while sidebar and toolbar stick below `--ui-sticky-top` (good for docs and admin consoles).
  - `Dense: true` — applies compact density (36px controls) on fine pointers (mouse/trackpad) while keeping 44px touch targets on phones.
  - `PhoneNavFlush: true` / `PhoneAsideFlush: true` — removes mobile column separators when navigation/TOC uses a floating `PhoneSheet` or header drawer trigger (`ui.SidebarDrawerTrigger`).
- **Mobile navigation & TOC sheets:** `interactive.SectionMenu` (`FillColumn: true`, `Filter: true`, `SwapAt: interactive.SwapMD`/`SwapLG`, paired with `SectionMenuDrawer`/`SectionMenuDrawerFunc`) and `ui.TableOfContents` / `ui.AnchoredRail` (`PhoneSheet: true`, or `PhoneSheetTop: true` when a page already has a bottom pill) fold smoothly into native mobile sheets. In the `SectionMenuDrawer` sheet only the list scrolls; the title, close button and filter stay put (see [Widgets](widgets.md)).
- **Phone outline:** Wrap a custom rail in `interactive.PhoneSheet` with `Top: true` to pin its trigger below the sticky header. The trigger shows the active heading as you scroll. On desktop the same rail renders beside the article.
- **Long navigation trees:** Set `SectionMenuConfig.Filter` to `true` so readers can narrow the list. Desktop groups stay expanded. When `CurrentPath` is omitted, `interactive.SectionMenu` reads `render.RequestURI(cfg.Ctx)` and `render.RequestOrigin(cfg.Ctx)` (`app.WithRequest` populates `render.RequestPath(ctx)`, `render.RequestQuery(ctx)`, `render.RequestURI(ctx)`, and `render.RequestOrigin(ctx)` automatically; manual callers outside `app.WithRequest` can attach `render.WithRequestPath`, `render.WithRequestEscapedPath` — paired with `WithRequestPath` so the escaped path matches the decoded path — `render.WithRequestQuery`, and `render.WithRequestOrigin` so `%3F`/`%2F` and same-origin absolute URLs match browser navigation), while `ui.Sidebar` reads `render.RequestPath(ctx)` from `RenderCtx(ctx)`. Both mark the current link (`aria-current="page"`) and open its ancestor subgroups during SSR so reloads never flicker. On phones, `SectionGroup.Collapsed` starts a group closed unless it contains the current page. The drawer’s search field uses `--text-base` (16px by default) to avoid zooming the page on focus in iOS Safari.
- **Subgroups & reload persistence:** Give consecutive `interactive.SectionItem` links the same `Subgroup` label (for example, `"Dates and time"`) to put them under one disclosure in the rail and the phone sheet. Desktop rail subgroups emit `data-hui-disclosure-persist` and the scrolling rail body emits `data-cui-scroll-persist` by default (set `SectionMenuConfig.NoPersist: true` to opt out). The core runtime restores persisted disclosures, `[data-cui-scroll-persist]` scroll offsets, and window scroll synchronously at runtime boot (usually before first paint) on a reload or a Back/Forward into the entry, while keeping the current page's branch open. A fresh load of a page (a link, a typed URL) restores no rail offset, so the rail scrolls its current link into view. Searching expands matching branches until you clear the field. Leave `Subgroup` empty for a direct link.
- **Group landing pages:** Set `SectionGroup.Href` to link the group name directly to its index. For example, `SectionGroup{Label: "Components", Href: "/components/", Items: controls}` lists only the individual controls. On phones, the chevron beside the link expands or collapses the list without navigating.
- **Heading links:** `ui.Markdown` headings with an ID use the same scroll margin as `ui.Section`. A jump from the outline leaves the heading below the sticky header and phone bar. Set `--ui-section-scroll-margin` to override the combined offset.

## Pooled-buffer streaming (`render.Node` & `StreamComponent`)

Standard `render.HTML` builders evaluate children bottom-up as strings, which is simple and fast for most pages. For data-heavy SSR routes (such as 20+ row tables), use lazy **`render.Node`** trees so GoFastr streams subtrees directly into pooled `*render.Buf` buffers instead of concatenating per-child strings:

- **Layouts:** declare `app.NewNodeLayout` using `l.PrimaryNode()` and `l.RouteAreaNode(...)`. Full-page single-buffer streaming activates automatically for single-layer `ScreenPage` layouts with zero declared outlets and no `screen.WithStyle(...)` owned stylesheet: layout chrome, `RouteAreaNode`, and the primary screen stream top-down into one pooled `*render.Buf`, with retained chrome and route areas isolated in dedicated ID namespaces so generated IDs match partial navigation and never collide. Nested layouts, layouts with outlets, `WithStyle` screens, `WrapCtx`, and partial navigations share the exact same `NodeLayoutFunc` through pooled `*render.Buf` buffers.
- **Screens:** implement `component.NodeComponent` (`RenderNode(ctx context.Context) render.Node`, embedding `component.ContextOnly`). Every `render.HTML` fragment implements `render.Node`, so existing `ui.*` components compose directly inside `ui.StackNode`, `ui.ContainerNode`, `ui.ClusterNode`, `ui.GridNode`, and `ui.DataTableNode` (using ordered `ui.NodeRow` slices instead of per-row `map[string]render.HTML` maps). Individual node builders may delegate niche options (such as `ui.ButtonNode` with `Icon`, `IconOnly`, or `Shortcut`) to their standard `render.HTML` builder while streaming the common path directly.
- **Typed actions without map allocations:** attach `Action: interactive.Post(...)` directly on `ui.ButtonConfig` so `ui.ButtonNode` streams RPC and confirm attributes straight into `*render.Buf`.

<!-- gofastr:compile
import "context"
import "github.com/DonaldMurillo/gofastr/core-ui/app"
import "github.com/DonaldMurillo/gofastr/core-ui/component"
import "github.com/DonaldMurillo/gofastr/core-ui/html"
import "github.com/DonaldMurillo/gofastr/core/render"
import "github.com/DonaldMurillo/gofastr/framework/ui"
type CatalogScreen struct{ component.ContextOnly }
func (s *CatalogScreen) RenderNode(ctx context.Context) render.Node {
	return ui.StackNode(ui.StackConfig{Gap: "md"},
		html.HeadingNode(html.HeadingConfig{Level: 1}, "Catalog"),
		ui.DataTableNode(ui.DataTableNodeConfig{
			Ctx:     ctx,
			Caption: "Services",
			Columns: []ui.Column{{Key: "name", Header: "Service", RowHeader: true}},
			Rows:    []ui.NodeRow{{ID: "svc-1", Cells: []render.Node{render.TextNode("API")}}},
		}),
	)
}
var site *app.App
-->
```go
shell := app.NewNodeLayout("shell", app.LayoutSpec{}, func(ctx context.Context, l *app.LayoutTree) render.Node {
	return ui.ContainerNode(ui.ContainerConfig{}, l.PrimaryNode())
})
site.SetDefaultLayout(shell)
site.RegisterScreen(app.NewScreen("/catalog", &CatalogScreen{}), nil)
```

### Extreme-speed escape hatch (`StreamComponent` & `render.Func`)

When a hot route renders hundreds of rows and you want zero intermediate node or slice allocations, drop down to direct `*render.Buf` streaming without giving up layout streaming, panic rollback, or `ErrorBoundary` semantics:

- Implement **`component.StreamComponent`** (`RenderTo(ctx context.Context, w *render.Buf)`) on a screen,
- Embed **`render.Func(func(w *render.Buf) { ... })`** inside any `render.Node` tree, or
- Set **`RowCount` + `RenderRow`** on `ui.DataTableNodeConfig` to stream each row directly via `*ui.DataTableRowWriter`.

All `w.WriteAttr` / `w.WriteAttrs` / `w.WriteEscaped` calls enforce the same `render.SafeAttrName` allow-list and HTML escaping as `render.Tag`.

## Prefetch, scroll & history

- **Prefetch:** Pass `app.Preload(mode)` (choosing one of `app.PreloadHover`, `app.PreloadVisible`, or `app.PreloadEager`) to `Register` for cheap, frequently visited read routes (30s cache, evicted by `ui.InvalidateScreens`, expires with the session).
- **Scroll & history:** Back/Forward restores scroll per history entry (anchor-first on pages with outlets) and replays in-page pane/widget deep links without refetching. On a reload, or a Back/Forward that loads a document, the core runtime synchronously restores persisted disclosures (`details[data-hui-disclosure-persist]`), and the entry's keyed scrolling containers (`[data-cui-scroll-persist]`) and window scroll, at runtime boot (usually before first paint). A fresh load restores only the disclosures. Custom JS that pushes URLs must call `__gofastr._pushURL(url)` instead of raw `history.pushState`.

## Common mistakes

- **Hand-rolling page shells in every screen.** Declare one `NewLayout` + `SetDefaultLayout` so sibling navigations never re-render shared chrome.
- **Reading route state in static chrome.** `gofastr verify` reports it, because partials don't re-run static chrome and the value goes stale; use `RouteArea`, `app.Route.*`, or an outlet.
- **Putting persistent panes in an outlet.** Outlets re-render every navigation; persistent panes (like a kept project list) belong in a `ScreenGroup` layer.
- **Filling an outlet outside the screen's layout chain, or overriding a group's layout on a screen that relies on group fills.** Both fail validation at render time.
- **Setting both `FallbackNotFound` and `Default` on an outlet.** Refused by `NewLayout`.
- **Running mutations in a deferred outlet loader or prefetching expensive/mutating routes.** Both are for read-only loads.
- **Reusing one layout name for two distinct shapes.** Layer keys embed the name—use distinct names for distinct shapes, or `WithKey` for context variants of the same shape.
- **Calling raw `history.pushState`.** Always use `__gofastr._pushURL(url)` so scroll restoration and router state stay in sync.
