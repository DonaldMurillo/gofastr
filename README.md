# GoFastr

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/brand/gofastr-logo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/brand/gofastr-logo-light.svg">
  <img src="assets/brand/gofastr-logo-light.svg" alt="GoFastr" width="240">
</picture>

**Full-stack Go with runtime tree-shaking across HTML, CSS, and JS—zero bundler.**

Server-rendered UI that ships only what each page uses and loads only what's missing on navigation. Plain Go you own, built for humans and coding agents alike.

[![CI](https://github.com/DonaldMurillo/gofastr/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/DonaldMurillo/gofastr/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/DonaldMurillo/gofastr)](https://github.com/DonaldMurillo/gofastr/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/DonaldMurillo/gofastr)](go.mod)
[![Go Reference](https://pkg.go.dev/badge/github.com/DonaldMurillo/gofastr.svg)](https://pkg.go.dev/github.com/DonaldMurillo/gofastr)
[![License: MIT](https://img.shields.io/github/license/DonaldMurillo/gofastr)](LICENSE)

**[Docs & live component gallery →](https://donaldmurillo.github.io/gofastr/)**
&nbsp;·&nbsp; [Quickstart](#quickstart)
&nbsp;·&nbsp; [Live app in production](https://barcode.donaldmurillo.com/)

---

GoFastr is a full-stack Go framework built around **runtime tree-shaking and progressive hydration** across HTML, CSS, and JavaScript—with zero bundler. Every page ships only the markup, scoped styles, and scripts it actually uses, computed at runtime from one Go binary, and navigation or updates fetch only the HTML delta plus any CSS and JS the browser doesn't already have.

It is built for **flexibility** from day one: everything stays plain Go you own in one binary (`CGO_ENABLED=0`), so you can use a single barebones package, drop down to `net/http` or `database/sql` on any route, or turn on the full stack (auth, SQLite or Postgres, MCP, and opt-in batteries) only when you want it.

## What GoFastr does differently: runtime tree-shaking & progressive hydration

Most web stacks make you pick a side: add a build-time bundler (Vite, Webpack, esbuild) to get code splitting and CSS tree-shaking, or go zero-build with HTML templates and HTMX and ship one global stylesheet and script upfront.

GoFastr skips that trade-off by writing UI as typed Go components (`core-ui/` and `framework/ui/`) instead of plain HTML string templates. Each component registers its own scoped CSS and small JS behavior modules right beside its Go code, so GoFastr knows the exact HTML, CSS, and JS dependencies of every render—and can check your layouts statically.

1. **Runtime tree-shaking on first load (CSS + JS + HTML, zero bundler).**
   Components own their scoped styles (`core-ui/ownstyle`, `registry.RegisterStyle`) and small JS behavior modules (`registry.RegisterBehavior`). On the first request, the server scans the rendered page and tree-shakes away everything unused—combining active component CSS into one content-hashed stylesheet, or inlining it into `<head>` when it fits the 16 KiB compressed first-paint budget (automatically pruning unused component classes and adding CSP SHA-256 hashes). Static HTML ships zero optional component behavior modules (only the small base runtime when served through UIHost).
2. **Delta navigation and on-demand island hydration.**
   Clicking a link or updating an island fetches only the changed HTML fragment—no full-page reload. Before painting, the small client runtime scans the incoming markup, fetches only the missing CSS and JS deltas the browser hasn't loaded yet (deduped for the session and cached by content hash, preventing any unstyled flash), and hydrates only newly mounted interactive islands and `data-cui-*` / `data-hui-*` behaviors on demand.
3. **Enforced static shells with `Layout` and `RouteArea`.**
   With `app.NewLayout`, shared chrome (header, sidebar, footer) renders once and stays in the DOM while only the changing parts swap: `l.Primary()` (the route's screen), named outlets (`l.Place`), and `l.RouteArea` (URL-derived chrome like breadcrumbs). Nested `ScreenGroup` layers keep outer panes intact across sibling routes. GoFastr's `layoutfunc` static analyzer flags reads of route or query state inside static layout chrome outside a `RouteArea`, catching stale-shell bugs before they ship.
4. **Static export and runtime deltas working together.**
   For pages that don't depend on per-user state, `gofastr export` renders the same screens to static HTML with content-hashed per-component CSS and minimal JS ready for a CDN. In live interactive apps, browser and CDN caching handle fixed stylesheets and modules while runtime deltas pull in only the new pieces a user triggers.

| | JS Bundlers (Vite / Next / Astro) | HTML Templates + HTMX | GoFastr |
|---|---|---|---|
| **Build step** | Compile-time JS/CSS bundler | Template codegen (`templ`) or none | `go build` only — zero bundler |
| **CSS per page** | Split at build time | Global stylesheet upfront | Scoped and tree-shaken at runtime per page |
| **JS & CSS on navigation** | Pre-built route chunks | Upfront bundle or manual OOB tags | Missing CSS & JS deltas loaded on demand |
| **Shared layouts** | Client router / component tree | Full swaps or manual targets | Enforced static shells (`Layout` + `RouteArea`) |

```go
toolbar := app.NewOutlet("toolbar")

shell := app.NewLayout("shell", app.LayoutSpec{
	Outlets: []*app.Outlet{toolbar},
	Areas:   []app.AreaSpec{{Name: "crumbs"}},
}, func(ctx context.Context, l *app.LayoutTree) render.HTML {
	return ui.Stack(ui.StackConfig{},
		headerChrome(),                    // static: stays put across navigations
		l.RouteArea("crumbs", crumbsArea), // refreshed when the URL changes
		l.Place(toolbar),                  // per-screen slot
		l.Primary(),                       // active screen's <main>
	)
})
```

Read more in [layouts](framework/docs/content/layouts.md), [reactivity](framework/docs/content/reactivity.md), [runtime contract](framework/docs/content/runtime-contract.md), and [static export](framework/docs/content/static-export.md).

## Built for flexibility

GoFastr is layered so you never have to buy the whole framework to start, and you never get trapped by it:

- **Use one layer or the whole stack.** Pull in `core/` standalone as a stdlib-first router, HTML helper, and typed handler kit; step up to `framework/` for managed UI, layouts, and MCP; or opt into `battery/` packages (auth, queues, search, storage, admin UI, webhooks, and more) backed by pure-Go SQLite or Postgres.
- **Plain Go you own, easy to drop down.** No reflection discovery, no Node toolchain, no split frontend/backend repo. Drop down to `net/http` or `database/sql` on any route whenever custom logic is simpler.
- **Built to work smoothly with coding agents too.** `gofastr dev` exposes live routes, config, docs, and logs over MCP, and `gofastr verify` checks your app against 86 contract rules covering routing, layouts, permissions, security, rendering, and accessibility ([contracts](framework/docs/content/contracts.md)).

Run `gofastr new component` to list [component starters](framework/docs/content/codegen.md#component-starters). For example, `gofastr new component datatable` adds a [typed invoice table](framework/docs/content/ui-new-components.md#tables-from-go-structs) to the current Go package.

<details>
<summary>Runnable example: Core only (stdlib router, HTML helper, typed JSON)</summary>

### Core only

Want to stay barebones? `core/` is a set of stdlib-first building blocks (router, typed handlers, HTML rendering, SQL query builder, migrations, MCP) that work without the framework:

```go
package main

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
)

type Pong struct {
	Status string `json:"status"`
}

func main() {
	r := router.New()

	// A server-rendered page.
	r.Get("/", render.HTMLHandler(func(req *http.Request) render.HTML {
		return render.Tag("h1", nil, render.Text("Hello from core."))
	}))

	// A typed JSON route: the adapter binds input and serializes output.
	r.Get("/api/ping", handler.HandlerAdapter(func(ctx context.Context, _ struct{}) (Pong, error) {
		return Pong{Status: "ok"}, nil
	}))

	http.ListenAndServe(":8080", r)
}
```

</details>

<details>
<summary>Runnable example: Framework (managed server, styled UI, typed routes, MCP)</summary>

### Framework

Step up to `framework` for a managed server, styled UI components, typed routes, and MCP tools—no database or entities needed until you want them:

```go
package main

import (
	"context"
	"log"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type HomeScreen struct{}

func (s *HomeScreen) ScreenTitle(context.Context) string { return "Hello" }
func (s *HomeScreen) Render() render.HTML {
	return ui.Card(ui.CardConfig{Heading: "Ship faster"},
		html.Paragraph(html.TextConfig{}, render.Text("Server-rendered HTML in Go, zero JS build step.")),
	)
}

type Greeting struct {
	Message string `json:"message"`
}

func main() {
	pages := app.NewApp("Demo")
	pages.Register("/", &HomeScreen{}, nil)

	fw := framework.NewUIHostApp(uihost.New(pages),
		framework.WithMCP(),
		framework.WithMCPTools(func(s *mcp.Server) error {
			return s.RegisterTool("greet", "Return a greeting", nil, func(ctx context.Context, _ map[string]any) (any, error) {
				return Greeting{Message: "hello from mcp"}, nil
			})
		}),
	)

	fw.Router().Get("/api/hello", handler.HandlerAdapter(func(ctx context.Context, _ struct{}) (Greeting, error) {
		return Greeting{Message: "hello from go"}, nil
	}))

	log.Fatal(fw.Start(":8080")) // HTML at /, JSON at /api/hello, MCP at /mcp
}
```

</details>

<details>
<summary>Runnable example: Full stack (screens, SEO, llm.md, scoped CRUD, MCP, auth)</summary>

### Full stack

Turn on the full stack in one binary: server-rendered screens with SEO and per-screen `llm.md`, an owner-scoped API, MCP tools for user agents, and login + sessions:

```go
package main

import (
	"context"
	"database/sql"
	"log"

	"github.com/DonaldMurillo/gofastr/battery/auth"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

// A screen is plain Go: Render returns server-rendered HTML.
type HomeScreen struct{}

func (s *HomeScreen) ScreenTitle(ctx context.Context) string { return "Notes" }
func (s *HomeScreen) Render() render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text("My notes"))
}

func main() {
	db, _ := sql.Open("sqlite3", "notes.db")

	// Server-rendered screens.
	ui := app.NewApp("Notes")
	ui.Register("/", &HomeScreen{}, nil)

	// SEO and per-screen llm.md for those pages.
	host := uihost.New(ui,
		uihost.WithPublicLLMMD(),
		uihost.WithDescription("A tiny notes app."),
		uihost.WithOpenGraph(uihost.OG{Title: "Notes", Type: "website"}),
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://notes.example"}),
	)

	// MCP for agents.
	fwApp := framework.NewUIHostApp(host,
		framework.WithDB(db),
		framework.WithAPIPrefix("/api"),
		framework.WithMCP(),
	)

	// Scope.OwnerField scopes rows per user: anonymous → 401, cross-user → 404.
	fwApp.Entity("notes", framework.EntityConfig{
		Scope:    &framework.ScopeConfig{OwnerField: "user_id"},
		Exposure: &framework.ExposureConfig{MCP: true},
		Fields:   []schema.Field{{Name: "title", Type: schema.String, Required: true}},
	})

	// Login + sessions.
	authMgr := auth.New(auth.AuthConfig{
		DevMode:      true, // dev only: mints a per-process JWT secret; set JWTSecret in prod
		UserStore:    auth.NewEntityUserStore(db, "auth_users"),
		SessionStore: auth.NewEntitySessionStore(db, "auth_sessions"),
	})
	authMgr.Use(auth.NewCorePlugin())
	if err := authMgr.Init(fwApp); err != nil {
		log.Fatal(err)
	}
	fwApp.Use(auth.SessionMiddleware(authMgr))

	log.Fatal(fwApp.Start(":8080"))
}
```

`GET /` renders HTML, anonymous `GET /api/notes` returns `401`, `/auth/register` and `/auth/login` work out of the box, and `/mcp` enforces the exact same per-user scope as the HTTP API.

</details>

## Quickstart

Requires Go 1.27.5+. Install the CLI:

```bash
go install github.com/DonaldMurillo/gofastr/cmd/gofastr@latest
```

Prebuilt binaries and install scripts are also attached to [GitHub Releases](https://github.com/DonaldMurillo/gofastr/releases) (see [cli](framework/docs/content/cli.md)).

```bash
gofastr init myapp
cd myapp
gofastr dev
```

`gofastr init` scaffolds plain Go you own—server-rendered screens, auth, SQLite, hot reload, and onboarding files for coding agents. Prefer declaring an app in one file first? Scaffold it with `gofastr generate app gofastr.yml` ([app spec tutorial](framework/docs/content/tutorial-app-spec.md)), then keep and edit the generated Go.

## What's in the repo

| Directory | Role |
|---|---|
| `core/` | Stdlib-first primitives: router, typed handlers, HTML render, SQL query builder, schema, migrate, OpenAPI, MCP. Usable standalone. |
| `core-ui/` | Server-driven UI kernel: HTML primitives, layouts (`NewLayout`, `RouteArea`), owned styles (`ownstyle`), islands, widgets, signals, and the vanilla JS runtime. |
| `framework/` | Opinionated full-stack layer (`App`, UI host, component kit, CRUD/hooks/migrations, access control, contracts). |
| `battery/` | Opt-in infrastructure: experimental AI, auth, admin, cache, email, log, mdns, notify, print, queue, relay, rtc, search, semantic, setup, sitesearch, storage, webhook, plus experimental desktop/service/telemetry hosts. |
| `cmd/gofastr` | CLI for scaffolding (`init`, `generate`), dev server (`dev`), verification (`verify`), migrations, SDK/CLI generation, releases, extensible CLI plugins (`plugin`), and offline docs (`docs`). |
| `examples/` | Reference apps: [`meridian`](examples/meridian) (flagship SaaS app) and [`site`](examples/site) (docs site and component gallery). |

## Live examples

- **[Barcode & QR Code Maker](https://barcode.donaldmurillo.com/)** — production app built on GoFastr with web UI, batch exports, REST API, and an MCP server.
- **[Docs & component gallery](https://donaldmurillo.github.io/gofastr/)** (`examples/site`) — live docs and interactive UI gallery running on GoFastr.
- **[Meridian](examples/meridian)** — SaaS billing console and marketing site built end-to-end with GoFastr. Run it locally with `go run ./examples/meridian`.

## Documentation

Browse online at **[donaldmurillo.github.io/gofastr](https://donaldmurillo.github.io/gofastr/)**, offline in your terminal with `gofastr docs`, or start here in the repo ([full index](framework/docs/content/README.md)):

- [UI getting started](framework/docs/content/ui-getting-started.md), [layouts](framework/docs/content/layouts.md), and [reactivity](framework/docs/content/reactivity.md)
- [Static export](framework/docs/content/static-export.md) and [components](framework/docs/content/ui-new-components.md)
- [CLI reference](framework/docs/content/cli.md)
- [Entity declarations](framework/docs/content/entity-declarations.md) and [app spec tutorial](framework/docs/content/tutorial-app-spec.md)
- [Auth](framework/docs/content/auth.md) and [access control](framework/docs/content/access-control.md)
- [Agent-ready apps & MCP](framework/docs/content/agent-ready.md)
- [Contracts & `gofastr verify`](framework/docs/content/contracts.md)
- [Deployment & scaling](framework/docs/content/deploy.md)

## Status & contributing

GoFastr is **pre-1.0**: APIs can still change between minor releases. Pin a release version and use `gofastr upgrade` to see migration notes and affected lines when upgrading ([stability](framework/docs/content/stability.md), [upgrading](framework/docs/content/upgrading.md)).

To run tests or examples from a clone:

```bash
git clone https://github.com/DonaldMurillo/gofastr.git
cd gofastr
go test ./...              # SQLite suite (fast)
go run ./examples/meridian # run the flagship SaaS app locally
```

Postgres tests (`make test-pg`), race detection (`make test-race`), and git hooks live in [CONTRIBUTING.md](CONTRIBUTING.md); contributor process rules, analyzers, and architecture conventions live in [docs/contributing.md](docs/contributing.md).

## License

[MIT](LICENSE)
