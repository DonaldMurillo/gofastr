# GoFastr

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/brand/gofastr-logo-dark.svg">
  <source media="(prefers-color-scheme: light)" srcset="assets/brand/gofastr-logo-light.svg">
  <img src="assets/brand/gofastr-logo-light.svg" alt="GoFastr" width="240">
</picture>

**Full-stack web apps in Go.**

A web framework for one developer working with coding agents. Write the UI and server in plain Go, keep what you build understandable, and ship one binary (`CGO_ENABLED=0`)—no separate frontend build.

[![CI](https://github.com/DonaldMurillo/gofastr/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/DonaldMurillo/gofastr/actions/workflows/ci.yml)
[![Coverage](https://codecov.io/gh/DonaldMurillo/gofastr/branch/main/graph/badge.svg)](https://app.codecov.io/gh/DonaldMurillo/gofastr)
[![Release](https://img.shields.io/github/v/release/DonaldMurillo/gofastr)](https://github.com/DonaldMurillo/gofastr/releases)
[![Go version](https://img.shields.io/github/go-mod/go-version/DonaldMurillo/gofastr)](go.mod)
[![Go Reference](https://pkg.go.dev/badge/github.com/DonaldMurillo/gofastr.svg)](https://pkg.go.dev/github.com/DonaldMurillo/gofastr)
[![Mentioned in Awesome Go](https://awesome.re/mentioned-badge.svg)](https://github.com/avelino/awesome-go#web-frameworks)
[![License: MIT](https://img.shields.io/github/license/DonaldMurillo/gofastr)](LICENSE)

**[Docs & component gallery →](https://gofastr.dev/)**
&nbsp;·&nbsp; [Why GoFastr?](framework/docs/content/philosophy.md)
&nbsp;·&nbsp; [Get started](framework/docs/content/get-started.md)
&nbsp;·&nbsp; [Live app in production](https://barcode.donaldmurillo.com/)

---

Coding agents can write more code than one person can afford to read, verify, and maintain. GoFastr keeps an entire web app—HTML, CSS, interactive behavior, database, auth, and MCP tools—in ordinary Go files you own. You can start small, run everything on a spare machine or small VM with SQLite, or add Postgres and optional packages only when you need them.

Already have a Go service? [Add one route to your existing mux](examples/README.md#add-reads-to-an-existing-service) while keeping your login, database and writes. Run `go test -v ./examples/adoption` from a clone to try it.

## Quickstart

Requires Go 1.27.5+ and Git. Install the CLI:

```bash
go install github.com/DonaldMurillo/gofastr/cmd/gofastr@latest
```

Prebuilt binaries and install scripts are also attached to [GitHub Releases](https://github.com/DonaldMurillo/gofastr/releases) (see [cli](framework/docs/content/cli.md)). GoFastr is pre-1.0, so APIs can change between minor releases; pin a tag in `go.mod` and use `gofastr upgrade` when moving forward ([stability](framework/docs/content/stability.md)).

```bash
gofastr init myapp
cd myapp
go mod tidy
gofastr dev
```

`gofastr init` scaffolds plain Go you own—a shared layout, server-rendered screens with progressive hydration, a local signal, a server island, SQLite, login/registration, a sample `posts` entity, and onboarding files for coding agents (`AGENTS.md`, a `CLAUDE.md` that imports it, and the host skill).

Every starter has its own [project rules](framework/docs/content/building-with-agents.md#project-rules) in `primitives/`. Try `gofastr primitives for main.go` before your first edit. A local Git hook checks the staged rules, agent guide, Markdown count and Go comment budget before each commit. You can also [use the checker and Go API in an existing module](framework/docs/content/building-with-agents.md#using-primitives-in-another-go-module).

Pick a different starting point with `--template`:

- `gofastr init myapp` (`--template=fullstack`, default) — the full starter above: layout, progressive hydration, island, SQLite (or `--db=postgres`), sample entity, auth, and MCP.
- `gofastr init myapp --template=ui` — shared layout, progressive hydration, signal, and server island without a database, entities, or auth.
- `gofastr init myapp --template=minimal` (or `--no-entity`) — a single empty UI screen with no database or layout, used in the step-by-step [Get started](framework/docs/content/get-started.md) tutorial.
- `gofastr init myapp --template=barebones` (alias `core`) — standalone `core/` router, typed JSON handler, and HTML rendering in one `main.go`.

Prefer declaring an app in one YAML file first? Run `gofastr generate app gofastr.yml` ([app spec tutorial](framework/docs/content/tutorial-app-spec.md)), then keep and edit the generated Go.

## How it stays small: render-driven progressive hydration

Most web stacks make you choose between a build-time JS/CSS bundler (Vite, Next, Astro) and a zero-build HTML template stack that ships one global stylesheet and script upfront.

Because GoFastr renders UI from typed Go components (`core-ui/` and `framework/ui/`), each component registers its own scoped CSS and small JavaScript behavior module right beside its Go code. By the time the server renders a page, it knows every control on that page:

1. **Runtime tree shaking with zero bundler.**
   On first load, the server scans the rendered HTML and ships only the scoped CSS used on that page (combining active component CSS into one content-hashed stylesheet, or inlining it into `<head>` when it fits the 16 KiB compressed first-paint budget with CSP SHA-256 hashes). Pages without interactive controls load only the shared browser core (~20 KB gzipped, size-budgeted in CI) and zero optional behavior modules.
2. **Progressive hydration and delta navigation.**
   The shared JavaScript core scans HTML markers (`data-cui-*` / `data-hui-*`), loads only the behavior modules the current page uses, and reuses modules already in memory across navigations. On a live GoFastr server, clicking a link fetches only the changing regions plus any missing CSS or JS deltas; a static export fetches full HTML files while keeping loaded behavior modules in memory.
3. **Shared layouts with `Layout` and `RouteArea`.**
   With `app.NewLayout`, shared chrome (header, sidebar, footer) stays in the DOM while only `l.Primary()`, named outlets (`l.Place`), and URL-derived areas (`l.RouteArea`) swap. Nested `ScreenGroup` layers keep outer panes mounted across sibling routes, and `gofastr verify` reports route reads inside static chrome.
4. **Static export from the same screens.**
   For pages without per-user state, `gofastr export` renders every eligible static route—and any dynamic route that lists its `StaticPaths`—to static HTML with content-hashed per-component CSS and minimal JS for a CDN or GitHub Pages.

| | JS Bundlers (Vite / Next / Astro) | HTML Templates + HTMX | GoFastr |
|---|---|---|---|
| **Build step** | Compile-time JS/CSS bundler | Template codegen (`templ`) or none | `go build` only — zero bundler |
| **CSS per page** | Split at build time | Developer-managed (often global upfront) | Scoped and tree-shaken at runtime per page |
| **JS & CSS on navigation** | Pre-built route chunks | Upfront bundle or manual OOB tags | Missing CSS & JS deltas loaded on demand |
| **Shared layouts** | Client router / component tree | Full swaps or manual targets | Shared shells (`Layout` + `RouteArea`) |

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

Read [Hydration and navigation](framework/docs/content/browser-runtime.md), [layouts](framework/docs/content/layouts.md), [reactivity](framework/docs/content/reactivity.md), [runtime contract](framework/docs/content/runtime-contract.md), [static export](framework/docs/content/static-export.md), and [how GoFastr compares to Next.js, HTMX, PocketBase, Encore, Wasp, and hand-rolled Go](framework/docs/content/comparison.md).

## Start at any layer, own the Go

GoFastr is split into layers so you pay only for what you import and can drop down to `net/http` or `database/sql` on any route:

- **One layer or the whole stack.** Import `core/` standalone for routing, typed JSON handlers, HTML rendering, SQL queries, migrations, and MCP; add `framework/` for managed UI, layouts, entities, and contracts; add `battery/` packages (auth, admin, queues, search, storage, email, webhooks, and more) backed by pure-Go SQLite or Postgres.
- **Built for working with coding agents.** `gofastr dev` exposes live routes, config, and readiness over MCP (plus `log_*` tools when `battery/log` is mounted, and embedded framework docs when `framework.WithMCPTools(mcptools.Register)` is wired, as `gofastr init` does); `gofastr verify` checks your app against 122 contract rules covering routing, layouts, permissions, security, rendering, accessibility, SEO, Core Web Vitals, and code quality (`gofastr verify --list`; [contracts](framework/docs/content/contracts.md)).
- **Copyable component starters and headless primitives.** Run `gofastr new component` to list [component starters](framework/docs/content/ui-new-components.md#component-starters) (for example, `gofastr new component datatable` writes a [typed invoice table](framework/docs/content/ui-new-components.md#tables-from-go-structs) into your current package), or compose `framework/headless` with your own stylesheet ([headless components](framework/docs/content/ui-headless.md)).
- **Own the code if you outgrow a package.** If you need to modify an eligible framework package directly, `gofastr unmount <package>` copies it into your repo and rewrites imports to your copy—from then on you maintain that copy and pull upstream security fixes yourself ([unmount](framework/docs/content/unmount.md)). Read the honest trade-offs in [Why GoFastr?](framework/docs/content/philosophy.md#the-trade-offs).

<details>
<summary>Runnable example: Core only (stdlib router, HTML helper, typed JSON)</summary>

### Core only

Stay barebones with standalone `core/` packages (router, typed handlers, HTML rendering, SQL query builder, migrations, MCP):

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

Add `framework` for a managed server, styled UI components, typed routes, and MCP tools—no database or entities needed until you want them:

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
	site := app.NewApp("Demo")
	site.Register("/", &HomeScreen{}, nil)

	fwApp := framework.NewApp(
		framework.WithMCP(),
		framework.WithMCPTools(func(s *mcp.Server) error {
			return s.RegisterTool("greet", "Return a greeting", nil, func(ctx context.Context, _ map[string]any) (any, error) {
				return Greeting{Message: "hello from mcp"}, nil
			})
		}),
	)
	fwApp.Mount(uihost.New(site))

	fwApp.Router().Get("/api/hello", handler.HandlerAdapter(func(ctx context.Context, _ struct{}) (Greeting, error) {
		return Greeting{Message: "hello from go"}, nil
	}))

	log.Fatal(fwApp.Start(":8080")) // HTML at /, JSON at /api/hello, MCP at /mcp
}
```

</details>

<details>
<summary>Runnable example: Full stack (screens, SEO, llm.md, scoped CRUD, MCP, auth)</summary>

### Full stack

Run the full stack in one binary: server-rendered screens with SEO and per-screen `llm.md`, an owner-scoped API, MCP tools for user agents, and login + sessions:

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
	site := app.NewApp("Notes")
	site.Register("/", &HomeScreen{}, nil)

	// SEO and per-screen llm.md for those pages.
	host := uihost.New(site,
		uihost.WithPublicLLMMD(),
		uihost.WithDescription("A tiny notes app."),
		uihost.WithOpenGraph(uihost.OG{Title: "Notes", Type: "website"}),
		uihost.WithSitemap(uihost.SitemapConfig{BaseURL: "https://notes.example"}),
	)

	// MCP for agents.
	fwApp := framework.NewApp(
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
		DevMode:      true, // local demo only: in production use DevMode: dev.Enabled() + JWTSecret
		UserStore:    auth.NewEntityUserStore(db, "auth_users"),
		SessionStore: auth.NewEntitySessionStore(db, "auth_sessions"),
	})
	authMgr.Use(auth.NewCorePlugin())
	if err := authMgr.Init(fwApp); err != nil {
		log.Fatal(err)
	}
	fwApp.Use(auth.SessionMiddleware(authMgr))
	fwApp.Mount(host)

	log.Fatal(fwApp.Start(":8080"))
}
```

`GET /` renders HTML, anonymous `GET /api/notes` returns `401`, `/auth/register` and `/auth/login` work with no extra wiring, and `/mcp` enforces the same per-user scope as the HTTP API.

</details>

### Catching mistakes

Ordinary Go compiles cleanly even when accessibility, routing, or security details slip through. `gofastr verify` checks those rules on your source and prints the file, reason, and fix so you—or a coding agent—can inspect a finding and correct it in the same loop.

For example, leaving `Alt` off an `html.Image` compiles and passes `go vet`, then fails `gofastr verify accessibility`:

```go
func avatar() render.HTML {
	return html.Image(html.ImageConfig{Src: "/avatar.png"})
}
```

```text
  → Running go vet...
  ✓ go vet passed

✗ error GOFASTR1201  Image without alt text
  accessibility · accessibility/missing-alt

  avatar.go:9
    html.Image: missing required field "Alt" in ImageConfig
    │ return html.Image(html.ImageConfig{Src: "/avatar.png"})

  why: A screen reader announces an image with no alt by reading its filename, or
       skips it silently. Either way the user gets nothing. Omission is also
       ambiguous: the linter cannot tell a forgotten alt from a decorative image.
  fix: Set Alt. Informative image → describe what it shows ("Team photo at
       launch"). Decorative → explicit empty Alt: "" so it is skipped
       deliberately.
  docs: gofastr docs accessibility
```

Adding `Alt` clears the finding:

```go
func avatar() render.HTML {
	return html.Image(html.ImageConfig{Src: "/avatar.png", Alt: "Profile photo"})
}
```

```text
  → Running go vet...
  ✓ go vet passed
  ✓ Contracts verified: no findings.
  · only checked: accessibility

  ✓ Contracts verified.
```

See [Contracts & `gofastr verify`](framework/docs/content/contracts.md) for the rule catalog and [Building with agents](framework/docs/content/building-with-agents.md) for how hooks and MCP tools pair with it.

## What's in the repo

| Directory | Role |
|---|---|
| `core/` | Stdlib-first building blocks: router, typed handlers, HTML render, SQL query builder, schema, migrate, OpenAPI, MCP, [cache](framework/docs/content/cache.md). Usable standalone. |
| `core-ui/` | Server-driven UI kernel: HTML builders, layouts (`NewLayout`, `RouteArea`), owned styles (`ownstyle`), islands, widgets, signals, and the vanilla JS runtime. |
| `framework/` | Full-stack layer (`App`, UI host, styled component kit, headless primitives, CRUD/hooks/migrations, access control, contracts). |
| `battery/` | Opt-in infrastructure: experimental AI, auth, admin, agentpermissions, cache, cdn, consent, email, log, mdns, notify, print, queue, relay, search, semantic, setup, sitesearch, storage, webhook, plus experimental desktop/localfirst/rtc/service/telemetry packages. |
| `cmd/gofastr` | CLI for scaffolding (`init`, `new`, `generate`), project rules and hooks (`primitives`), dev server (`dev`), a browser DevTools panel (`devtools`), verification and a report of what a project writes by hand and why (`verify`, `verify --report`), migrations, SDK/CLI generation, releases, WebAssembly builds for the browser and Cloudflare (`build --target`, experimental, not supported yet), CLI plugins (`plugin`), and offline docs (`docs`). |
| `examples/` | [`adoption`](examples/adoption) (add routes to an existing service), [`meridian`](examples/meridian) (SaaS app) and [`site`](examples/site) (docs site and component gallery). |

## Live examples

- **[Barcode & QR Code Maker](https://barcode.donaldmurillo.com/)** — production app built on GoFastr with web UI, batch exports, REST API, and an MCP server.
- **[Docs & component gallery](https://gofastr.dev/)** (`examples/site`) — live docs and interactive UI gallery running on GoFastr.
- **[Meridian](examples/meridian)** — SaaS billing console and marketing site built end-to-end with GoFastr. Run it locally with `go run ./examples/meridian`.

## Documentation

Browse online at **[gofastr.dev](https://gofastr.dev/)**, offline in your terminal with `gofastr docs`, or start here in the repo ([full index](framework/docs/content/README.md)):

- [Why GoFastr?](framework/docs/content/philosophy.md), [Get started](framework/docs/content/get-started.md), and [Comparison](framework/docs/content/comparison.md)
- [Hydration and navigation](framework/docs/content/browser-runtime.md), [Building with agents](framework/docs/content/building-with-agents.md), and [Project structure](framework/docs/content/project-structure.md)
- [Building screens](framework/docs/content/ui-getting-started.md), [layouts](framework/docs/content/layouts.md), and [reactivity](framework/docs/content/reactivity.md)
- [UI components](framework/docs/content/ui-new-components.md), [headless components](framework/docs/content/ui-headless.md), and [static export](framework/docs/content/static-export.md)
- [CLI reference](framework/docs/content/cli.md), [entity declarations](framework/docs/content/entity-declarations.md), and [app spec tutorial](framework/docs/content/tutorial-app-spec.md)
- [Auth](framework/docs/content/auth.md), [access control](framework/docs/content/access-control.md), and [agent-ready apps & MCP](framework/docs/content/agent-ready.md)
- [Contracts & `gofastr verify`](framework/docs/content/contracts.md) and [deployment & scaling](framework/docs/content/deploy.md)

## Status & contributing

GoFastr is **pre-1.0**: APIs can still change between minor releases. Pin a release version and use `gofastr upgrade` to see migration notes and affected lines when upgrading ([stability](framework/docs/content/stability.md), [upgrading](framework/docs/content/upgrading.md)).

To run tests or examples from a clone:

```bash
git clone https://github.com/DonaldMurillo/gofastr.git
cd gofastr
go test ./...              # SQLite suite (fast)
go run ./examples/meridian # run the SaaS example locally
```

Postgres tests (`make test-pg`), race detection (`make test-race`), and git hooks live in [CONTRIBUTING.md](CONTRIBUTING.md); contributor process rules, analyzers, and architecture conventions live in [docs/contributing.md](docs/contributing.md).

## Inspirations & credits

Ideas and design patterns from open-source projects that shaped parts of GoFastr:

- **[Astro](https://github.com/withastro/astro)** (MIT) — HTML-first, zero-JS-by-default rendering, islands architecture, and static export (`core-ui/island`, `framework/uihost`).
- **[Angular](https://github.com/angular/angular)** (MIT) — batteries-included structure, fine-grained signals, dependency injection, and first-class CLI workflows (`core-ui/store`, `core-ui/di`, `cmd/gofastr`).
- **[Payload CMS](https://github.com/payloadcms/payload)** (MIT) — code-first entity declarations that drive CRUD APIs, access control, lifecycle hooks, and an integrated admin panel (`framework/entity`, `framework/crud`, `battery/admin`).
- **[Tauri](https://github.com/tauri-apps/tauri)** (MIT / Apache-2.0) — lightweight native desktop apps pairing a compiled backend with the OS webview and scoped capabilities (`battery/desktop`).
- **[Bombadil](https://github.com/antithesishq/bombadil)** (Antithesis, MIT) — autonomous linear temporal logic (LTL) property testing, weighted action trees, media-query viewport exploration, and trace shrinking that inspired [`framework/testkit/temporal`](framework/testkit/temporal) and [`framework/testkit/temporal/browser`](framework/testkit/temporal/browser).

## License

[MIT](LICENSE)
