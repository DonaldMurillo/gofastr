// =============================================================================
// docs_catalog.go, the docs section's single source of truth.
//
// Every entry maps a curated card (title + one-line description) to a REAL
// embedded framework doc (framework/docs/content/<slug>.md). The index page
// (/docs/) renders the catalog as a grid of links; each link resolves to
// /docs/<slug>, a DocPageScreen that renders the embedded markdown through
// framework/ui.Markdown, or to the page of its own named in ownPageDocs
// (/philosophy, /get-started). There are no dead cards and no 404 doc pages, the
// catalog and the registered routes are generated from the same slice.
// Both routes live in one screen group on the docs layer (docsGroup,
// docsLayout in layout.go).
//
// To add a doc: drop the .md under framework/docs/content/, add one line
// here, and docsGroup picks it up automatically.
// =============================================================================

package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	htmltoken "golang.org/x/net/html"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/examples/site/docpage"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// docEntry is one card / one page. Slug is the embedded doc name (the
// filename without .md) and doubles as the URL segment: /docs/<slug>.
type docEntry struct {
	Slug  string
	Title string
	Desc  string
}

// docIntent groups entries under one of the reading intents.
type docIntent struct {
	Num   string
	Slug  string
	Title string
	Lede  string
	Docs  []docEntry
}

// docIntents is the curated catalog. Each Slug below corresponds to a file
// in framework/docs/content/, verified by TestEveryDocSlugMapsToEmbeddedDoc.
var docIntents = []docIntent{
	{
		Num: "00", Slug: "start", Title: "Start here",
		Lede: "Meet the framework, run an app and see where the files go.",
		Docs: []docEntry{
			{"philosophy", "Why GoFastr?", "Why we built GoFastr for one developer to maintain a full-stack application with coding agents and run it on small hardware."},
			{"get-started", "Get started", "Create a GoFastr app with two screens, shared navigation, a local counter and a server-rendered writing prompt."},
			{"browser-runtime", "Hydration and navigation", "See when the date picker loads its JavaScript and what the server sends when you follow a link."},
			{"building-with-agents", "Building with agents", "Give a coding agent a bug in the writing room and check its fix."},
			{"project-structure", "Project structure", "Start flat; extract domain packages only when real boundaries appear."},
		},
	},
	{
		Num: "01", Slug: "ui", Title: "Building interfaces",
		Lede: "Compose screens and layouts, style components and update part of a page.",
		Docs: []docEntry{
			{"ui-getting-started", "Building screens", "Inspect components, read request data, customize the theme and compose pages."},
			{"layouts", "Screens and layouts", "Shared shells, nested screen groups, and partial navigation swaps."},
			{"ui-composition-recipes", "Composition recipes", "Real desktop and mobile page layouts built from framework/ui primitives."},
			{"ui-wiring", "Wiring UI into an app", "Mount core-ui and uihost onto a plain framework.App by hand."},
			{"ui-new-components", "UI components", "Catalog of built-in framework/ui components and live gallery links."},
			{"ui-headless", "Headless components", "Unstyled structure, roles, and behavior hooks for custom design systems."},
			{"theming", "Theming", "Light/dark palettes, semantic tokens, and owning theme/theme.go."},
			{"form-module", "Forms", "Server-validated forms, field controls, conditional sections, and wizards."},
			{"widgets", "Widgets", "Modals, drawers, popovers, and toasts via core-ui/widget."},
			{"overview", "Signals and islands", "Compare a local counter with a button that fetches new HTML from Go."},
			{"reactivity", "Reactivity model", "The four-rung ladder: client signals, RPC, polling, and SSE push."},
			{"interactive-patterns", "Interactive patterns", "data-cui-* behaviors and hand-written server islands."},
			{"optimistic-ui", "Optimistic UI", "Immediate client projection, rollback, and conflict reconciliation."},
			{"signal-store", "Signal store", "Typed, namespaced client state shared across components with SSR seeding."},
			{"live-dashboards", "Live dashboards", "Keeping dashboards fresh with polling, signals, and SSE push."},
			{"live-data", "Live data", "Regions and fields that re-render as the viewer after other people's writes."},
			{"pane-host", "Pane host", "Master-detail split-pane workspace that adapts to mobile drawers."},
			{"presence", "Presence", "Live 'who's here' rosters over SSE, with cross-replica aggregation via WithFanout."},
			{"localdb", "Browser-local databases", "IndexedDB stores declared in Go, kept in the visitor's browser."},
			{"local-entities", "Local entities", "Forms and lists over browser-local IndexedDB stores with zero server table."},
			{"local-first", "Local-first apps", "Experimental: each browser keeps a copy of the app and its person's rows, works offline and syncs with your server."},
			{"seo", "SEO", "Meta tags, Open Graph, JSON-LD, sitemaps, robots, and app icons."},
			{"pwa", "PWA", "Installable web manifest, versioned offline shell, and service worker."},
			{"accessibility", "Accessibility", "Built-in ARIA guarantees, live axe audits, and static a11y checks."},
			{"audit-ui", "Audits", "Live UI, taste, and code audits."},
			{"static-export", "Static-site export", "Render every route in-process to static HTML and assets."},
			{"site-search", "Site search", "Full-text search over rendered pages, live or in static exports."},
			{"consent", "Cookie consent", "A cookie notice or opt-in banner, and scripts that load only after consent."},
			{"image", "Image pipeline", "Pure-Go image resizing, variants, WebP, and BlurHash."},
			{"canvas", "Canvas", "Experimental: draw on an HTML canvas from Go, let readers mark an area, move marks between updates, show nodes and wires a reader rearranges, and draw the same chart as a PNG."},
			{"print", "Print documents", "Print-friendly HTML documents and optional Chromium PDF rendering."},
			{"porting", "Porting an existing frontend", "Serving an external design system or html/template pages."},
			{"compute", "Background compute", "Content-addressed, CSP-safe Web Workers and WASM off the main thread."},
			{"dictation", "On-device dictation", "Whisper speech-to-text on the compute worker with zero external requests."},
		},
	},
	{
		Num: "02", Slug: "routing", Title: "Routing and handlers",
		Lede: "Define HTTP endpoints, version your API and handle retries and rate limits.",
		Docs: []docEntry{
			{"endpoints", "Custom endpoints", "Hand-written typed HTTP routes wired into clients and SDKs."},
			{"api-versioning", "API prefix & versioning", "URL version prefixes via WithAPIPrefix, plus experimental projections and deprecation headers."},
			{"security", "Security defaults", "CSP, CSRF, CORS, headers, and safe defaults enabled out of the box."},
			{"rate-limit", "Rate limiting", "Sliding-window and lockout HTTP rate limiting."},
			{"idempotency", "Idempotency", "Safe mutation retries with Idempotency-Key headers."},
		},
	},
	{
		Num: "03", Slug: "data", Title: "Data and entities",
		Lede: "Query SQLite and Postgres, manage migrations and define entities.",
		Docs: []docEntry{
			{"entity-declarations", "Entity declarations", "Opt-in declarations that wire tables, REST CRUD, validation, OpenAPI, and MCP."},
			{"migrations", "Migrations", "Versioned, checksum-guarded SQL migrations plus dev auto-migrate."},
			{"hooks-and-transactions", "Hooks & transactions", "Before/After lifecycle hooks, TxFromContext, and App.InTx."},
			{"statement-cache", "Statement cache", "Prepared statement reuse for CRUD, typed queries and includes; on by default for SQLite."},
			{"query-dsl", "Filter DSL", "?status=published&views_gte=10&sort=-created_at parses to a typed Where."},
			{"includes", "Eager loading", "Nested ?include= preloading without N+1 queries."},
			{"cursor-pagination", "Cursor pagination", "Opt-in keyset pagination with composite cursors."},
			{"batch-endpoints", "Batch endpoints", "Atomic multi-record POST, PATCH, and DELETE in one transaction."},
			{"states", "States", "Guarded state machines enforced across REST, MCP, and Go writes."},
			{"entityui", "Entity screens", "Generated list, detail, and create screens from entity Display/States."},
			{"events", "Events & SSE", "In-process event bus, transactional outbox, and entity SSE streams."},
			{"multi-tenant", "Multi-tenant scope", "Automatic tenant_id column and request-scoped filtering."},
			{"uploads", "Uploads", "Multipart file and image uploads with automatic image renditions."},
			{"sqlite-driver", "The SQLite driver", "Pure-Go SQLite (CGO_ENABLED=0) defaults and :memory: rules."},
			{"audit-log", "Audit log", "Transactional audit rows for Create, Update, and Delete writes."},
			{"data-export", "Data export & import", "Privileged NDJSON archive export/import and user erasure helpers."},
		},
	},
	{
		Num: "04", Slug: "serving", Title: "Application services",
		Lede: "Add authentication, background jobs, storage and other services as you need them.",
		Docs: []docEntry{
			{"auth", "Auth", "Sessions, login, OAuth, magic links, 2FA, passkeys, and password resets."},
			{"agent-permissions", "Agent permissions", "Limit delegation, collect owner consent and audit agent actions."},
			{"access-control", "Access control", "Roles, wildcard scopes, permissions, and custom policies."},
			{"dotenv", "Env / .env", "Automatic .env loading via core/dotenv."},
			{"health-checks", "Health checks", "/healthz and /readyz probes with plugin readiness hooks."},
			{"cache", "Cache", "Memoize expensive reads behind a small Cache interface with TTLs."},
			{"queue", "Job queue", "Durable background jobs with retries, jitter, and dead-letter replay."},
			{"cron", "Cron", "Scheduled jobs via in-process Scheduler or restart-safe DurableScheduler."},
			{"email", "Email", "SMTP and dev log senders plus template rendering."},
			{"notifications", "Notifications", "Multi-channel notification delivery with per-channel templates."},
			{"webhooks", "Webhooks", "Signed outbound webhook delivery with backoff and dead-lettering."},
			{"search", "Full-text search", "In-memory, SQLite FTS5, and Postgres full-text search backends."},
			{"storage", "Storage backends", "Local filesystem and S3-compatible file storage."},
			{"admin", "Admin UI", "Built-in back-office screens for data, queues, and audit logs."},
			{"feature-flags", "Feature flags", "Rollout percentages, allow lists, and environment evaluators."},
			{"i18n", "i18n", "JSON catalogs, CLDR plurals/formatting, RTL, and locale negotiation."},
			{"relay", "First-party relay", "Same-origin reverse proxy for third-party scripts under strict CSP."},
			{"analytics-recipes", "Analytics recipes", "First-party PostHog and Statsig recipes over battery/relay."},
			{"embed", "Embeddable surfaces", "Embed screens on external sites with origin allowlists and handshake nonces."},
			{"rtc", "WebRTC rooms", "Experimental: signaling rooms over StateChannel with peer-to-peer media."},
			{"plugins", "Plugins", "The lifecycle interface every battery and extension implements."},
			{"modules", "Modules", "Manifest-backed modules with runtime enable/disable."},
		},
	},
	{
		Num: "05", Slug: "agents", Title: "Working with agents",
		Lede: "Dev MCP and contract checks while you build; /mcp, llm.md, and discovery endpoints once you ship.",
		Docs: []docEntry{
			{"agent-ready", "Agent-readiness", "One-call bundle for /mcp, /llms.txt, agent cards, and markdown negotiation."},
			{"mcp", "MCP server", "Registering custom tools, resources, prompts, and per-caller gates."},
			{"mobile-mcp-backend", "Mobile apps & hosted MCP", "Sharing user-scoped backend APIs and /mcp tools between native mobile apps and external MCP hosts."},
			{"contracts", "Contracts", "gofastr verify: static checks, autofixes, semantic coverage, and a report of what you write by hand and why."},
			{"a2a", "A2A task exchange", "Agent2Agent v1.0 skills, streaming tasks, and push notifications."},
			{"agent-host", "Agent host", "Chat-host surfaces and authoring MCP App HTML widgets."},
			{"web-bot-auth", "Web Bot Auth", "Publish signing JWKS and verify RFC 9421 bot signatures."},
			{"generative-ui", "Generative UI", "Why agents compose design-system primitives instead of emitting raw CSS."},
			{"semantic-search", "Semantic search", "Local hybrid vector + keyword retrieval with no external API key."},
			{"audit-deps", "Audit deps", "Find candidate global registration calls in a source tree."},
			{"local-runs", "Local run registry", "Machine-local registry of running GoFastr apps and their MCP URLs."},
		},
	},
	{
		Num: "06", Slug: "generators", Title: "Generators and tooling",
		Lede: "One-shot app scaffolding, config-driven codegen, typed Go/TS SDKs, branded CLIs, and package unmounting.",
		Docs: []docEntry{
			{"tutorial-app-spec", "Tutorial: app spec app", "Optional one-file scaffolder: gofastr.yml to plain Go you own."},
			{"app-spec", "App specs", "YAML schema reference for one-shot app scaffolding."},
			{"codegen", "Code generation", "Config-driven generators and --watch mode from gofastr.settings.yml."},
			{"sdk", "Ship your API as SDKs", "Generate typed Go and JS/TS clients plus live SDK docs."},
			{"app-cli", "Ship your API as a CLI", "Generate a branded customer CLI with scoped API-token auth."},
			{"settings", "Project settings", "gofastr.settings.yml for codegen, contracts, plugins, and isolation."},
			{"cli-plugins", "Extending gofastr with plugins", "Register external plugin executables, project trust records, hooks, and overrides."},
			{"unmount", "Unmounting a package", "Copy a GoFastr package into your repo to customize it, or remount."},
		},
	},
	{
		Num: "07", Slug: "shipping", Title: "Testing and deployment",
		Lede: "Dev loop, tests, single-binary deploys, horizontal scaling, and headless/local hosts.",
		Docs: []docEntry{
			{"upgrading", "Upgrading", "Move your app and CLI to a newer release with gofastr upgrade."},
			{"deploy", "Deployment", "Single-binary SSH deploys with systemd and automatic health rollback."},
			{"wasm", "Browser and Cloudflare builds", "Experimental: run the whole app in the browser or in a Cloudflare Durable Object, and check which packages can work there."},
			{"local-network", "Local network", "Serve an app on a home or office network: a .local name over mDNS and HTTPS from a local certificate authority."},
			{"scaling", "Horizontal scaling", "Stateless defaults, shared secrets, and multi-replica fanout."},
			{"log", "Logging", "Structured JSON logs with file/webhook sinks and MCP query tools."},
			{"observability", "Observability", "Prometheus metrics and OpenTelemetry tracing hooks."},
			{"first-run", "First-run setup", "Interactive setup wizard and headless bootstrap for empty databases."},
			{"testkit", "Testkit", "Real HTTP and isolated Postgres integration test helpers."},
			{"factories", "Factories", "Rails-style test fixtures and factories."},
			{"dev-livereload", "Dev livereload", "Rebuild-on-save, hot swap into open tabs, and dev MCP under gofastr dev."},
			{"devtools", "Browser DevTools panel", "A browser extension that shows a page's islands, signals, requests and events, and follows the server's log."},
			{"strict-mode", "Strict mode", "Fail boot on missing SEO metadata or missing per-screen axe coverage."},
			{"isolation", "Worktree isolation", "Per-worktree ports and local databases for parallel coding agents."},
			{"release", "Release downloads", "Cross-built archives, checksums.txt, and install.sh / install.ps1."},
			{"application-hosts", "Application hosts", "Run an App headless with ServicesHost or plug in custom transports."},
			{"local-apps", "Local apps", "Per-user local state directory (SQLite, secret, identity) for local hosts."},
		},
	},
	{
		Num: "08", Slug: "reference", Title: "Reference",
		Lede: "Look up packages, CLI commands, and runtime behavior.",
		Docs: []docEntry{
			{"cli", "The gofastr CLI", "Install, scaffold, dev loop, verification, migrations, deploy, and releases."},
			{"core-packages", "Core packages", "Standalone core/* building blocks you can use without framework/."},
			{"runtime-contract", "Runtime contract", "Full SSR, hydration, island, and data-cui-* reference."},
			{"runtime-minification", "Runtime minification", "How GoFastr minifies embedded JavaScript and CSS."},
			{"backend-capability-map", "Backend capability map", "Pick a backend job and jump straight to the package, check, and doc."},
			{"ui-capability-map", "UI capability map", "Pick a UI shape and see state ownership, delivery tier, and live examples."},
			{"comparison", "Comparison", "Trade-offs vs Next.js, HTMX, PocketBase, Encore, Wasp, and hand-rolled Go."},
			{"stability", "API stability", "Pre-v1 breaking-change policy, deprecation rules, and the v1 promise."},
			{"benchmarks", "Benchmarks", "Benchmark methodology and tiered suites."},
			{"perf-results", "Performance results", "Latest throughput and latency measurements."},
			{"harness-architecture", "Harness architecture", "Internal AI coding-harness design reference."},
			{"harness-e2e-testing", "Harness E2E testing", "How the harness drives end-to-end browser tests."},
		},
	},
	{
		Num: "09", Slug: "experimental", Title: "Experimental",
		Lede: "Provisional hosts, agent protocols, and isolation layers—usable today, APIs still evolving.",
		Docs: []docEntry{
			{"desktop", "Desktop host", "Experimental: run your app in the OS WebView with CGO_ENABLED=0."},
			{"ai", "AI providers", "Experimental: pick a provider explicitly, stream text and validate the finished result."},
			{"service", "OS service host", "Experimental: install your binary as a per-user launchd/systemd/Windows service."},
			{"telemetry", "Logs and traces on disk", "Experimental: zero-infra local log and trace files with CLI inspection."},
			{"kiln", "Kiln overview", "Experimental: live agent-driven app builder that freezes to plain Go."},
			{"acp", "ACP server", "Experimental: Agent Client Protocol server behind kiln acp."},
			{"webmcp", "WebMCP bridge", "Experimental: expose server tools to in-browser agents via modelContext."},
			{"needs", "Declared needs", "Experimental: hooks, pages, routes and jobs the compiler holds to what they name."},
			{"plugin-platform", "Plugin platform", "Experimental: sandboxed opaque-origin iframe host for heavy third-party JS plugins."},
			{"process-modules", "Process modules", "Experimental: out-of-process isolated third-party modules with capability brokering."},
		},
	},
}

// docCount is the total number of individual doc pages in the catalog,
// used by the index header so the headline number can't drift from the
// content again.
func docCount() int {
	n := 0
	for _, it := range docIntents {
		n += len(it.Docs)
	}
	return n
}

// ownPageDocs are the catalog docs the site serves on a page of their own
// instead of /docs/<slug>: the screen renders the same embedded markdown,
// so the doc has one URL and one source.
var ownPageDocs = map[string]string{
	"philosophy":  "/philosophy",
	"get-started": "/get-started",
}

// docPagePath is the site page a catalog doc renders on.
func docPagePath(slug string) string {
	if path, ok := ownPageDocs[slug]; ok {
		return path
	}
	return "/docs/" + slug
}

func findDocEntry(slug string) (docIntent, docEntry, bool) {
	for _, it := range docIntents {
		for _, d := range it.Docs {
			if d.Slug == slug {
				return it, d, true
			}
		}
	}
	return docIntent{}, docEntry{}, false
}

// mustDocEntry is the catalog entry a screen reads its title and
// description from.
func mustDocEntry(slug string) docEntry {
	_, entry, ok := findDocEntry(slug)
	if !ok {
		panic("docs catalog: no entry for " + slug)
	}
	return entry
}

// flatDocs returns every entry in catalog order.
func flatDocs() []docEntry {
	out := []docEntry{}
	for _, it := range docIntents {
		out = append(out, it.Docs...)
	}
	return out
}

// allDocsSection renders the flat A–Z reference: every embedded doc, sorted by
// name (docs.List already sorts), each linked to its page. This is the
// "nothing is hidden" index, it lists docs whether or not they're featured in
// one of the reading intents above. README (the docs folder's own index) is
// skipped since it isn't a page. Used at the bottom of /docs/.
func allDocsSection() render.HTML {
	topics, err := docs.List()
	if err != nil {
		return render.HTML("")
	}
	links := make([]render.HTML, 0, len(topics))
	for _, t := range topics {
		if t.Name == "README" {
			continue
		}
		links = append(links, ui.Link(ui.LinkConfig{Href: docPagePath(t.Name), Text: t.Title}))
	}
	return ui.Section(ui.SectionConfig{
		ID:          "all-az",
		Eyebrow:     "∑ · " + itoa(len(links)) + " docs",
		Heading:     "Every doc · A–Z",
		Description: "The complete embedded reference: every page, alphabetical, featured or not. It is the same content as `gofastr docs`.",
		Compact:     true,
	}, ui.Grid(ui.GridConfig{Min: "12rem", Gap: ui.GapSM}, links...))
}

// =============================================================================
// /docs/ and /docs/<slug>: one screen group on the docs layer.
// =============================================================================

type docRef struct {
	Entry docEntry
	Body  render.HTML
}

var resolvedDoc = app.NewKey[docRef]("doc")

// resolveDoc looks the catch-all remainder up in the catalog. An unknown
// slug is app.ErrNotFound: the screen's Load is the first reader, so the
// request renders the site's not-found page with status 404, the UX the
// per-slug loop had by simply not registering unknown paths.
func resolveDoc(ctx context.Context) (docRef, error) {
	m, _ := app.MatchFromContext(ctx)
	slug := m.Param("path")
	_, entry, ok := findDocEntry(slug)
	if !ok {
		return docRef{}, fmt.Errorf("docs: no catalog entry for %q: %w", slug, app.ErrNotFound)
	}
	if _, own := ownPageDocs[slug]; own {
		return docRef{}, fmt.Errorf("docs: %q is served at %s: %w", slug, docPagePath(slug), app.ErrNotFound)
	}
	body, err := renderDocCtx(ctx, slug)
	if err != nil {
		return docRef{}, err
	}
	return docRef{Entry: entry, Body: body}, nil
}

func docsGroup() (*app.ScreenGroup, docsOutlets) {
	frame, out := docsLayout()
	group := app.NewScreenGroup("/", frame)
	// The index has its own in-page rail (the reading intents); it
	// fills the layer's right column with it and leaves the crumbs and
	// the pager empty.
	group.Screen(groupScreen("/docs/", &ConceptsIndexScreen{}).
		Fill(out.Rail, &DocsIndexRail{}), nil)
	// One catch-all route serves every doc page. The resolver turns the
	// slug into its catalog entry (404 for an unknown slug), and
	// StaticPaths enumerates every page so export, sitemap, llm.md, and
	// the strict coverage gate stay in sync with the catalog.
	group.Screen(guideScreen("/docs/{path...}", &DocPageScreen{}, out).
		Resolve(resolvedDoc.From(resolveDoc)).
		Fill(out.Rail, app.NewContextComponent(func(ctx context.Context) render.HTML {
			ref, err := resolvedDoc.Get(ctx)
			if err != nil {
				return ""
			}
			return articleOutlineCtx(ctx, ref.Body)
		})), nil)
	return group, out
}

// DocPageScreen is one doc: the embedded markdown, nothing else. The
// docs layer around it brings the nav, and the crumbs and pager are its
// fills.
type DocPageScreen struct {
	Entry docEntry
	body  render.HTML
}

func (s *DocPageScreen) ScreenTitle(ctx context.Context) string       { return s.Entry.Title }
func (s *DocPageScreen) ScreenDescription(ctx context.Context) string { return s.Entry.Desc }
func (s *DocPageScreen) ScreenType() app.ScreenType                   { return app.ScreenPage }

// SetParams is empty: the slug reaches the screen through the resolver
// (resolvedDoc), but the router refuses a dynamic route whose screen has
// no SetParams, so the screen declares it has read what it needs.
func (s *DocPageScreen) SetParams(map[string]string) {}

// Load reads the resolved doc; an unknown slug fails here with
// app.ErrNotFound, before anything renders.
func (s *DocPageScreen) Load(ctx context.Context) error {
	ref, err := resolvedDoc.Get(ctx)
	if err != nil {
		return err
	}
	s.Entry, s.body = ref.Entry, ref.Body
	return nil
}

// StaticPaths enumerates every catalog doc served under /docs/ so static
// export, sitemap, llm.md, and the strict coverage gate keep producing one
// page per doc. A doc in ownPageDocs is exported from its own route.
func (s *DocPageScreen) StaticPaths(ctx context.Context) []map[string]string {
	out := make([]map[string]string, 0, len(flatDocs()))
	for _, e := range flatDocs() {
		if _, own := ownPageDocs[e.Slug]; !own {
			out = append(out, map[string]string{"path": e.Slug})
		}
	}
	return out
}

func (s *DocPageScreen) Render() render.HTML {
	if s.Entry.Slug == "benchmarks" {
		return pageBody(s.body, numbersSection())
	}
	return s.body
}

func renderDoc(slug string) (render.HTML, error) {
	return renderDocCtx(context.Background(), slug)
}

func renderDocCtx(ctx context.Context, slug string) (render.HTML, error) {
	body, err := docs.Get(slug)
	if err != nil {
		return "", err
	}
	var article render.HTML
	if slug == "browser-runtime" {
		article = browserGuideCtx(ctx, string(body))
	} else {
		article = ui.Markdown(ui.MarkdownConfig{Ctx: ctx, Source: string(body)})
	}
	return articleBookmarks(slug, render.HTML(siteDocLinks(string(article)))), nil
}

var previousHeadings = map[string]map[string][]string{
	"get-started": {
		"install-gofastr-title":       {"s1"},
		"create-an-application-title": {"s2"},
		"edit-the-home-screen-title":  {"s3"},
		"add-a-second-screen-title":   {"s4"},
		"share-a-layout-title":        {"layout"},
		"add-a-slider-title":          {"slider"},
		"count-with-a-signal-title":   {"signal"},
		"update-an-island-title":      {"island"},
		// save-data-optional is the heading's markdown slug, the anchor
		// GitHub and `gofastr docs` give "Save data (optional)".
		"save-data-title":        {"s5", "save-data-optional"},
		"verify-and-build-title": {"s6"},
	},
	"contracts": {
		"dev-loop-mcp-integration": {"dev-loop--mcp-integration"},
	},
	"auth": {
		"service-accounts-scoped-api-tokens":   {"service-accounts--scoped-api-tokens"},
		"identity-linking-security-guarantees": {"identity-linking--security-guarantees"},
	},
	"app-spec": {
		"composite-keys-primary-key": {"composite-keys-primary_key"},
		"additive-generation-add":    {"additive-generation---add"},
	},
	"browser-runtime": {
		"hydration-and-navigation": {"how-the-browser-works"},
		"updating-a-page":          {"choosing-how-to-update-a-page"},
	},
	"philosophy": {
		"start-small":                   {"progressive-complexity", "introducing-complexity-gradually", "render-driven-progressive-hydration", "optional-layers"},
		"owning-the-software-you-build": {"keeping-the-application-understandable", "agents-building-and-using-the-app"},
		"running-on-small-hardware":     {"why-go"},
	},
	"overview": {
		"counting-rounds":     {"how-an-application-fits-together", "the-major-areas", "ui-without-a-js-build-step"},
		"signals-and-islands": {"introduction", "using-the-parts-you-need", "barebones-or-full-stack", "1-barebones-core-core-ui", "2-managed-server-ui-mcp-framework-frameworkui", "3-full-stack-gofastr-init-battery", "backend-data-batteries", "shipping-growing", "working-with-agents", "agents-that-build-and-use-your-app", "where-to-go-next"},
	},
	"ui-getting-started": {
		"first-component":                    {"inspect-a-component"},
		"building-screens":                   {"ui-getting-started", "1-scaffold-and-run"},
		"build-a-screen":                     {"2-build-a-screen"},
		"customize-the-theme":                {"3-customize-the-theme"},
		"compose-pages-and-navigation":       {"4-compose-pages-and-navigation"},
		"intercepting-routes-drawers-sheets": {"intercepting-routes-drawers--sheets"},
	},
}

func articleBookmarks(slug string, article render.HTML) render.HTML {
	headings := previousHeadings[slug]
	for _, heading := range slices.Sorted(maps.Keys(headings)) {
		var anchors strings.Builder
		for _, id := range headings[heading] {
			anchors.WriteString(string(html.Span(html.TextConfig{ID: id})))
		}
		target := ` id="` + heading + `">`
		article = render.HTML(strings.Replace(string(article), target, target+anchors.String(), 1))
	}
	return article
}

var shortOutlineLabels = map[string]string{
	"owning-the-software-you-build":          "Software ownership",
	"running-on-small-hardware":              "Small hardware",
	"what-gofastr-init-creates":              "Generated files",
	"mixing-core-framework-and-plain-stdlib": "Mixing Go packages",
	"compose-pages-and-navigation":           "Pages and navigation",
	"reference-routing-path-space":           "Routing and paths",
	"reference-core-primitives-extraattrs":   "Primitives and attrs",
}

func articleOutline(body render.HTML) render.HTML {
	return articleOutlineCtx(context.Background(), body)
}

func articleOutlineCtx(ctx context.Context, body render.HTML) render.HTML {
	tokens := htmltoken.NewTokenizer(strings.NewReader(string(body)))
	var items []ui.TOCItem
	var heading ui.TOCItem
	for kind := tokens.Next(); kind != htmltoken.ErrorToken; kind = tokens.Next() {
		switch kind {
		case htmltoken.StartTagToken:
			name, more := tokens.TagName()
			if string(name) != "h2" {
				continue
			}
			for more {
				key, value, again := tokens.TagAttr()
				if string(key) == "id" {
					heading.ID = string(value)
				}
				more = again
			}
		case htmltoken.TextToken:
			if heading.ID != "" {
				heading.Label += string(tokens.Text())
			}
		case htmltoken.EndTagToken:
			name, _ := tokens.TagName()
			if string(name) == "h2" && heading.ID != "" {
				if label := shortOutlineLabels[heading.ID]; label != "" {
					heading.Label = label
				}
				items = append(items, heading)
				heading = ui.TOCItem{}
			}
		}
	}
	if len(items) < 2 {
		return ""
	}
	return contentsRailCtx(ctx, items)
}

var readingGroups = func() map[string]interactive.SectionGroup {
	groups := make(map[string]interactive.SectionGroup, len(docIntents))
	for _, intent := range docIntents {
		groups[intent.Slug] = intent.readingGroup()
	}
	return groups
}()

func (intent docIntent) readingGroup() interactive.SectionGroup {
	group := interactive.SectionGroup{Label: intent.Title, Collapsed: true}
	add := func(label, href string) {
		group.Items = append(group.Items, interactive.SectionItem{Label: label, Href: href})
	}
	switch intent.Slug {
	case "reference":
		add("Core primitives", "/primitives")
		add("Framework overview", "/framework")
	case "agents":
		add("Agent overview", "/agents")
	case "generators":
		add("Generator overview", "/generator")
	case "experimental":
		add("Kiln", "/kiln")
	}
	for _, entry := range intent.Docs {
		add(entry.Title, docPagePath(entry.Slug))
		switch entry.Slug {
		case "reactivity":
			add("Interactivity in practice", "/interactivity")
		}
	}
	return group
}

func guideScreen(path string, comp component.Component, out docsOutlets) *app.Screen {
	return groupScreen(path, comp).
		Fill(out.Crumbs, app.NewContextComponent(func(ctx context.Context) render.HTML {
			group, index, slug := readingPosition(ctx)
			if index < 0 {
				return ""
			}
			return docpage.Crumbs(ctx, "", []ui.Crumb{
				{Text: "Docs", Href: "/docs/"},
				{Text: group.Label, Href: "/docs/#" + slug},
				{Text: group.Items[index].Label, Current: true},
			})
		})).
		Fill(out.Pager, app.NewContextComponent(func(ctx context.Context) render.HTML {
			group, index, slug := readingPosition(ctx)
			if index < 0 {
				return ""
			}
			pager := docpage.PagerConfig{PrevHref: "/docs/", PrevLabel: "All docs"}
			if index > 0 {
				prev := group.Items[index-1]
				pager.PrevHref, pager.PrevLabel = prev.Href, prev.Label
			}
			if index+1 < len(group.Items) {
				next := group.Items[index+1]
				pager.NextHref, pager.NextLabel = next.Href, next.Label
			} else {
				pager.NextDir = "Explore →"
				pager.NextHref, pager.NextLabel = "/docs/", "All docs"
				if slug == "start" {
					next := readingGroups["ui"].Items[0]
					pager.NextHref, pager.NextLabel = next.Href, next.Label
				}
			}
			return docpage.Pager(pager)
		}))
}

func readingPosition(ctx context.Context) (interactive.SectionGroup, int, string) {
	match, _ := app.MatchFromContext(ctx)
	for _, intent := range docIntents {
		group := readingGroups[intent.Slug]
		for index, item := range group.Items {
			if item.Href == match.Path() {
				return group, index, intent.Slug
			}
		}
	}
	return interactive.SectionGroup{}, -1, ""
}

const docsDrawer = "docs-section-menu"

var (
	docsSectionMenuOnce sync.Once
	docsSectionMenuVal  interactive.SectionMenuConfig
)

func docsSectionMenuConfig() interactive.SectionMenuConfig {
	docsSectionMenuOnce.Do(func() {
		groups := make([]interactive.SectionGroup, 0, len(docIntents)+3)
		examples := []interactive.SectionItem{
			{Label: "Reference apps", Href: "/examples"},
			{Label: "Support workspace", Href: "/examples/workspace"},
			{Label: "Catalog", Href: "/examples/catalog"},
			{Label: "Live dashboard", Href: "/examples/live-dashboard"},
			{Label: "Live presence", Href: "/examples/presence"},
			{Label: "Canvas", Href: "/examples/canvas"},
			{Label: "Workflow editor", Href: "/examples/workflow"},
		}
		for _, route := range landingRoutes {
			examples = append(examples,
				interactive.SectionItem{Label: route.Name + " landing", Href: landingRoutePath(route.Segment)},
				interactive.SectionItem{Label: route.Name + " dashboard", Href: dashboardRoutePath(route.Segment)},
			)
		}
		plugins := []interactive.SectionItem{{Label: "All plugins", Href: "/plugins"}}
		if registry, err := pluginReg(); err == nil {
			for _, plugin := range registry.Plugins {
				plugins = append(plugins, interactive.SectionItem{Label: plugin.Name, Href: "/plugins/" + plugin.Name})
			}
		}
		for _, intent := range docIntents {
			groups = append(groups, readingGroups[intent.Slug])
			switch intent.Slug {
			case "ui":
				components, recipes := componentBranches()
				interfaces := &groups[len(groups)-1]
				interfaces.Items = append(interfaces.Items[:len(interfaces.Items):len(interfaces.Items)], recipes...)
				groups = append(groups, components, headlessBranch())
			case "shipping":
				groups = append(groups,
					interactive.SectionGroup{Label: "Examples", Items: examples, Collapsed: true},
					interactive.SectionGroup{Label: "Plugins", Items: plugins, Collapsed: true},
				)
			}
		}
		docsSectionMenuVal = interactive.SectionMenuConfig{
			AriaLabel:         "Documentation sections",
			TriggerLabel:      "Browse docs",
			DrawerName:        docsDrawer,
			Filter:            true,
			FilterPlaceholder: "Filter documentation",
			Lead:              &interactive.SectionItem{Label: "All docs", Href: "/docs/"},
			Groups:            groups,
		}
	})
	return docsSectionMenuVal
}
