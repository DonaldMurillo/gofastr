package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type hubRoute struct {
	Path   string
	Screen *TeachHubScreen
}

func hubScreens() []hubRoute {
	return []hubRoute{
		{"/primitives", primitivesHub()},
		{"/framework", frameworkHub()},
		{"/agents", agentsHub()},
		{"/interactivity", interactivityHub()},
		{"/generator", generatorHub()},
	}
}

type hubConcept struct {
	Title, Code, CodeLang, CodeFile, RefSlug, RefHref, RefText string
	Body                                                       []render.HTML
}

func (c hubConcept) refLink() (string, string) {
	href := c.RefHref
	if href == "" {
		href = docPagePath(c.RefSlug)
	}
	label := c.RefText
	if label == "" {
		label = href + " →"
	}
	return href, label
}

func (c hubConcept) anchor() string { return hubAnchor(c.Title) }

func hubAnchor(title string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimSuffix(b.String(), "-")
}

type hubNextLink struct{ Title, Href, Hint string }

func quickstartLink() hubNextLink {
	return hubNextLink{"Get started", "/get-started", "Install the CLI, run your app, and add a page."}
}

type TeachHubScreen struct {
	Name, Title, Desc, Lede string
	Concepts                []hubConcept
	Next                    []hubNextLink
}

func (h *TeachHubScreen) ScreenTitle(context.Context) string       { return h.Name }
func (h *TeachHubScreen) ScreenDescription(context.Context) string { return h.Desc }
func (*TeachHubScreen) ScreenType() app.ScreenType                 { return app.ScreenPage }

func (h *TeachHubScreen) Render() render.HTML {
	blocks := []render.HTML{ui.Stack(ui.StackConfig{Gap: ui.GapMD, TrimMargins: true}, html.Heading(html.HeadingConfig{Level: 1}, render.Text(h.Title)), hubP(h.Lede))}
	for i, c := range h.Concepts {
		blocks = append(blocks, renderHubConcept(fmt.Sprintf("%02d", i+1), c))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, append(blocks, hubNext(h.Next))...)
}

func (h *TeachHubScreen) TOC() *hubTOCFill {
	items := make([]ui.TOCItem, 0, len(h.Concepts)+1)
	for _, c := range h.Concepts {
		items = append(items, ui.TOCItem{ID: c.anchor(), Label: c.Title, Level: 2})
	}
	return &hubTOCFill{items: append(items, ui.TOCItem{ID: hubNextID, Label: "Where next", Level: 2})}
}

type hubTOCFill struct{ items []ui.TOCItem }

func (f *hubTOCFill) Render() render.HTML { return contentsRail(f.items) }

func contentsRail(items []ui.TOCItem) render.HTML {
	return contentsRailCtx(context.Background(), items)
}

func contentsRailCtx(ctx context.Context, items []ui.TOCItem) render.HTML {
	toc := ui.TableOfContents(ui.TOCConfig{Ctx: ctx, Label: "On this page", Items: items, Target: "main", Sticky: true})
	if toc == "" {
		return ""
	}
	return outlineSheet(toc)
}

func outlineSheet(body render.HTML) render.HTML {
	return interactive.PhoneSheet(interactive.PhoneSheetConfig{ID: "doc-outline", Title: "On this page", Top: true}, body)
}

const hubNextID = "where-next"

func renderHubConcept(num string, c hubConcept) render.HTML {
	kids := append([]render.HTML{}, c.Body...)
	if c.Code != "" {
		kids = append(kids, ui.CodeBlock(ui.CodeBlockConfig{
			Lines: ui.HighlightLines(c.Code, c.CodeLang), Language: c.CodeLang, Filename: c.CodeFile, ShowCopy: true,
		}))
	}
	href, label := c.refLink()
	kids = append(kids, html.Paragraph(html.TextConfig{}, ui.Link(ui.LinkConfig{Href: href, Text: label})))
	return ui.Section(ui.SectionConfig{ID: c.anchor(), Eyebrow: num, Heading: c.Title, Compact: true}, ui.Stack(ui.StackConfig{Gap: ui.GapMD}, kids...))
}

func hubNext(links []hubNextLink) render.HTML {
	items := make([]render.HTML, len(links))
	for i, link := range links {
		items[i] = html.Paragraph(html.TextConfig{}, ui.Link(ui.LinkConfig{Href: link.Href, Text: link.Title}), render.Text(": "+link.Hint))
	}
	return ui.Section(ui.SectionConfig{ID: hubNextID, Eyebrow: "Next", Heading: "Where next", Compact: true}, ui.Stack(ui.StackConfig{Gap: ui.GapMD}, items...))
}

func hubP(s string) render.HTML    { return html.Paragraph(html.TextConfig{}, render.Text(s)) }
func hubCode(s string) render.HTML { return html.Code(html.TextConfig{}, render.Text(s)) }

func goConcept(title, body, file, code, refSlug string) hubConcept {
	return hubConcept{Title: title, Body: []render.HTML{hubP(body)}, CodeFile: file, CodeLang: "go", Code: code, RefSlug: refSlug}
}

func interactivityHub() *TeachHubScreen {
	return &TeachHubScreen{
		Name: "Interactivity", Title: "The server drives the UI",
		Desc: "The server-driven UI model in GoFastr: islands, signals, server push over SSE, server-validated forms, and optimistic actions. No client framework to ship.",
		Lede: "Start with the interaction. Does it need the server, or can the browser handle it locally?",
		Concepts: []hubConcept{
			goConcept("Islands", "A click changes one part of the page. The click calls the server, the server returns new HTML for that part, and the runtime swaps it in. Use it for sort, paginate, expand, add a row, anything that isn't a whole new page.",
				"customers.go", `// A sort header keeps its href and carries the RPC contract beside
// it: without script it navigates, with it the runtime swaps this
// island in place and writes the URL after the swap.
ui.DataTable(ui.DataTableConfig{
    Island: headless.Island{
        Signal:   "customers",
        Endpoint: "/customers/table",
    },
}, customers,
    ui.TextColumn(ui.Column{Key: "name", Header: "Name", Sortable: true}, func(row Customer) string { return row.Name }),
    ui.TextColumn(ui.Column{Header: "Email"}, func(row Customer) string { return row.Email }),
)`, "interactive-patterns"),
			goConcept("Signals", "Typed client state you declare once. Many parts of the page read the same value; change it in one place and every reader updates. Use it for a cart count, a selected row, a filter shared across widgets.",
				"signals.go", `// One declaration: namespaced, typed, seeded into the client store.
company := store.New("app").String("company", "Acme Corp")

// Any number of readers; change it once and every binding updates.
company.Bind(ctx, "span", map[string]string{"id": "co-name"})`, "signal-store"),
			goConcept("Polling & Push (SSE)", "For passive freshness—a job that finished or a dashboard counter—poll on an interval with data-cui-poll instead of holding a stream open. Reserve Server-Sent Events (on the single /__gofastr/sse bus) for sub-second background pushes like a live who's-here roster or shared editing, never for user clicks.",
				"presence.go", `// On a background change, re-render and push to each open session.
host.Islands.SetOnPresenceChange(func(topic string) {
    roster := renderRoster(host.Islands.PresenceRoster(topic))
    for _, sid := range host.Islands.PresenceSessions(topic) {
        host.Islands.PushUpdate(island.IslandUpdate{
            IslandID: "roster-" + topic,
            HTML:     string(roster),
        }, sid)
    }
})`, "reactivity"),
			goConcept("Forms", "The server validates. On error it returns the form with the messages already in place, swapped like any island: no full reload, and no client-side validation to keep in sync with the server's.",
				"login.go", `// errs is the server's validation result (ui.FieldErrors). On error
// the form comes back with each message in place, swapped like an island.
ui.Form(ui.FormConfig{Method: "POST", Action: "/login", ID: "login", SubmitLabel: "Sign in", Errors: errs},
    ui.FormFieldFor(errs, "email", ui.FormFieldConfig{Label: "Email", For: "email",
        Input: func(c headless.FieldControl) render.HTML {
            return ui.Control(ui.ControlConfig{Field: c, Type: "email", Name: "email"})
        }}),
)`, "form-module"),
			goConcept("Optimistic actions", "The button updates before the server answers. The runtime fires the request, shows the success label right away, and rolls back if the server returns an error. Use it for approve, archive, like: actions that almost always succeed.",
				"actions.go", `ui.OptimisticAction(ui.OptimisticActionConfig{
    Endpoint:     "/posts/42/archive",
    IdleLabel:    "Archive",
    SuccessLabel: "Archived",
    Variant:      ui.ButtonPrimary,
})`, "interactive-patterns"),
		},
		Next: []hubNextLink{quickstartLink(), {"Next area: Framework", "/framework", "framework/ui components, theming, auth, migrations, and optional entities."}},
	}
}

func primitivesHub() *TeachHubScreen {
	const pkg = "https://pkg.go.dev/github.com/DonaldMurillo/gofastr/"
	pkgConcept := func(title, body, file, code, sub string) hubConcept {
		c := goConcept(title, body, file, code, "")
		c.RefHref, c.RefText = pkg+sub, "pkg.go.dev · "+sub+" →"
		return c
	}
	return &TeachHubScreen{
		Name: "Primitives", Title: "Stdlib-first building blocks",
		Desc: "The core layer of GoFastr: router, typed handlers, render, schema, the MCP server, and a client store, plain stdlib-first Go you can use on their own.",
		Lede: "core and core-ui are small Go packages, each usable on its own, no framework required. When you want more, the framework composes them for you.",
		Concepts: []hubConcept{
			pkgConcept("Router", "Built on net/http. Make a router and register routes with path patterns, the same shapes as the standard library.",
				"main.go", `r := router.New()
r.Get("/", render.HTMLHandler(func(req *http.Request) render.HTML {
    return render.Tag("h1", nil, render.Text("Hello from core."))
}))
http.ListenAndServe(":8080", r)`, "core/router"),
			pkgConcept("Typed handlers", "A handler that takes a typed input struct and returns a typed output struct. HandlerAdapter does the JSON binding, panic recovery, and response encoding for you.",
				"main.go", `type Pong struct{ Status string }

r.Get("/api/ping", handler.HandlerAdapter(
    func(ctx context.Context, _ struct{}) (Pong, error) {
        return Pong{Status: "ok"}, nil
    }))`, "core/handler"),
			goConcept("Render HTML from Go", "Return HTML from a Go function. The html primitives map one-to-one to tags, and render.Text escapes text for you. No template language.",
				"screen.go", `render.HTMLHandler(func(req *http.Request) render.HTML {
    return html.Div(html.DivConfig{Class: "card"},
        html.Heading(html.HeadingConfig{Level: 2}, render.Text("Every doc · A–Z")),
    )
})`, "ui-getting-started"),
			goConcept("Schema", "Describe a field once: name, type, required, unique, enum values, default. The same []schema.Field drives the table, the validation, and the API.",
				"schema.go", `Fields: []schema.Field{
    {Name: "title", Type: schema.String, Required: true},
    {Name: "status", Type: schema.Enum,
        Values: []string{"draft", "published"}, Default: "draft"},
}`, "entity-declarations"),
			pkgConcept("MCP server", "The MCP server is a core package too, not something only entities produce. Register a tool with a name, a JSON schema, a Go function, and the hints that tell a client whether it changes anything.",
				"mcp.go", `s := mcp.NewServer()
s.RegisterTool("greet", "Say hello", map[string]any{
    "type":       "object",
    "properties": map[string]any{"name": map[string]any{"type": "string"}},
}, func(ctx context.Context, p map[string]any) (any, error) {
    return "hello " + p["name"].(string), nil
}, mcp.WithAnnotations(mcp.Annotations{
    ReadOnlyHint:    mcp.Bool(true),
    DestructiveHint: mcp.Bool(false),
    OpenWorldHint:   mcp.Bool(false),
}))`, "core/mcp"),
			goConcept("Client store", "Typed client state, declared in Go and namespaced so two features don't collide. This is the same store the interactivity signals read from.",
				"store.go", `company := store.New("org").String("company", "Acme Corp")

cart := store.New("cart")
count := cart.Int("count", 0)`, "signal-store"),
		},
		Next: []hubNextLink{
			{"Next area: Framework", "/framework", "The opinionated layer built on these primitives."},
			{"Next area: Interactivity", "/interactivity", "How the client store powers server-driven UI."},
		},
	}
}

func frameworkHub() *TeachHubScreen {
	comp := goConcept("Components", "A PageHeader has the title and the main action.",
		"screen.go", `ui.PageHeader(ui.PageHeaderConfig{
    Eyebrow: "Settings",
    Title:   "Workspace settings",
    Actions: ui.Button(ui.ButtonConfig{Label: "Save", Variant: ui.ButtonPrimary}),
})`, "")
	comp.RefHref, comp.RefText = "/components", "/components →"
	return &TeachHubScreen{
		Name: "Framework", Title: "Building an application",
		Desc: "Screens, themes, auth, access control, migrations and entities.",
		Lede: "Build screens, apply your theme and control access.",
		Concepts: []hubConcept{
			comp,
			goConcept("Theming", "Primary colors every component, light and dark.",
				"theme.go", `t := theme.Default(theme.Overrides{
    Primary:  "oklch(0.82 0.155 78)",
    Dark:     &theme.Overrides{Primary: "oklch(0.82 0.155 78)"},
    RadiusMd: 6,
})
site.WithTheme(t)`, "theming"),
			goConcept("Auth", "SessionMiddleware identifies the user.",
				"auth.go", `authMgr := auth.New(auth.AuthConfig{
    DevMode:      dev.Enabled(),
    JWTSecret:    os.Getenv("JWT_SECRET"),
    UserStore:    auth.NewEntityUserStore(db, "auth_users"),
    SessionStore: auth.NewEntitySessionStore(db, "auth_sessions"),
})
authMgr.Use(auth.NewCorePlugin())
if err := authMgr.Init(app); err != nil {
    log.Fatal(err)
}
app.Use(auth.SessionMiddleware(authMgr))`, "auth"),
			goConcept("Access control", "Limit access by role and owner.",
				"entities.go", `app.Entity("notes", framework.EntityConfig{
    Scope: &framework.ScopeConfig{OwnerField: "user_id"},
    Exposure: &framework.ExposureConfig{
        Access: framework.AccessControl{
            Read: "notes:read", Create: "notes:write",
            Update: "notes:write", Delete: "notes:admin",
        },
    },
})`, "access-control"),
			goConcept("Migrations", "Auto-migrate in dev; run ordered migrations in prod.",
				"main.go", `if err := framework.AutoMigrate(db, app.Registry); err != nil {
    log.Fatal(err)
}`, "migrations"),
			goConcept("Entities", "One declaration makes the table, REST routes, validation, OpenAPI and MCP tools.",
				"main.go", `app.Entity("posts", framework.EntityConfig{
    Exposure: &framework.ExposureConfig{Public: true},
    Fields: []schema.Field{
        {Name: "title", Type: schema.String, Required: true},
        {Name: "status", Type: schema.Enum,
            Values: []string{"draft", "published"}, Default: "draft"},
    },
})`, "entity-declarations"),
		},
		Next: []hubNextLink{
			{"Agents", "/agents", "MCP tools and discovery endpoints."},
			{"Interactivity", "/interactivity", "Islands, signals, and forms."},
		},
	}
}

func agentsHub() *TeachHubScreen {
	return &TeachHubScreen{
		Name: "Agents", Title: "Agents that build and use your app",
		Desc: "GoFastr's agent surface: dev MCP and contract verification while you build, plus /mcp tools and discovery endpoints once you ship.",
		Lede: "One MCP surface for coding agents while you build, and one for user agents once you ship. Under gofastr dev, your coding agent reads live routes, config, readiness (plus logs when battery/log is mounted), and contract checks; in production, user agents call /mcp under the same login and permissions as your HTTP API.",
		Concepts: []hubConcept{
			goConcept("Production MCP tools", "Turn on MCP to serve custom core/mcp tools and optional entity CRUD tools at /mcp. Entity tools run through the same router as your HTTP API, so an agent passes the same login, role, and owner checks a user does.",
				"main.go", `fwApp := framework.NewApp(
    framework.WithConfig(framework.AppConfig{Name: "app"}),
    framework.WithMCP(),              // mounts /mcp for custom and entity tools
    framework.WithMCPIntrospection(),
    framework.WithMCPTools(mcptools.Register), // framework_docs_* over the embedded docs
)
fwApp.Mount(host)`, "agent-ready"),
			{
				Title: "Dev MCP", CodeLang: "shell", RefSlug: "dev-livereload",
				Body: []render.HTML{html.Paragraph(html.TextConfig{},
					hubCode("gofastr dev"),
					render.Text(" hands the running app to your coding agent, whether Claude Code or Codex, over MCP: it reads routes, config, readiness (plus recent logs when battery/log is mounted), the framework docs when the app registers them (generated apps do), and it can write app data through the same entity tools your API serves. It's livereload for agents; opt out with "),
					hubCode("GOFASTR_DEV_MCP=0"), render.Text("."))},
				Code: `# GOFASTR_DEV=1 mounts the dev MCP tools for your coding agent:
#   app_routes, app_config, app_readiness (+ log_recent when battery/log is mounted)
#   + every CRUD entity's data tools (posts_list, posts_create, …)
#   + framework_docs_* when main.go has WithMCPTools(mcptools.Register)
gofastr dev`,
			},
			{
				Title: "Per-screen llm.md", RefSlug: "agent-ready",
				Body: []render.HTML{html.Paragraph(html.TextConfig{},
					render.Text("Add "), hubCode("uihost.WithPublicLLMMD()"), render.Text(" to serve a plain-text "), hubCode("llm.md"),
					render.Text(" view beside every screen. Entities also serve "), hubCode("/{table}/llm.md"), render.Text(" by default (opt out with "), hubCode("NoLLMMD"), render.Text(")."))},
			},
			{
				Title: "Discovery endpoints", RefSlug: "agent-ready",
				Body: []render.HTML{hubP("Turn on the agent-ready host options and your app serves the files agent scanners look for, an llms.txt and the .well-known endpoints, so an agent can find what your app does.")},
				Code: "GET /llms.txt\nGET /.well-known/agent-card.json",
			},
			goConcept("Local semantic search", "battery/semantic indexes a corpus locally and answers similarity queries. No external API key, works offline.",
				"search.go", `idx, _ := semantic.Open(semantic.Options{
    Embedder: semantic.NewStubEmbedder(128),
    Keyword:  semantic.NewMemoryKeyword(),
})
idx.Add(ctx, docs...)
hits, _ := idx.Query(ctx, semantic.Query{Text: "how do hooks work", K: 5, Hybrid: true})`, "semantic-search"),
		},
		Next: []hubNextLink{{"Next area: Primitives", "/primitives", "The core/mcp package the tools are built on."}, quickstartLink()},
	}
}

func generatorHub() *TeachHubScreen {
	return &TeachHubScreen{
		Name: "Generator", Title: "Scaffold plain Go from a declaration",
		Desc: "GoFastr's code generators: app code from an app spec, client SDKs, and a customer CLI. Each writes plain Go you own and edit, not a runtime you configure.",
		Lede: "Generate a starting point for a service, SDK or command-line client, then edit the Go files directly.",
		Concepts: []hubConcept{
			{
				Title: "Code generation", CodeLang: "shell", RefSlug: "codegen",
				Body: []render.HTML{hubP("gofastr generate turns a declaration into Go on disk. Config-driven generators write under gen/; every run is reproducible, and --dry-run shows you the plan first.")},
				Code: `# preview without writing
gofastr generate --config gofastr.settings.yml --dry-run --json

# write the generated Go
gofastr generate --config gofastr.settings.yml`,
			},
			{
				Title: "SDKs", CodeLang: "shell", RefSlug: "sdk",
				Body: []render.HTML{hubP("Generate a client for your API: a standalone Go module and a JS/TS ESM client. The app can host them behind a live docs page for your customers.")},
				Code: `gofastr generate sdk --target=go,js --out=gen/sdk`,
			},
			{
				Title: "Customer CLI", CodeLang: "shell", RefSlug: "app-cli",
				Body: []render.HTML{hubP("Generate a branded terminal client for your API, with scoped API-token auth. Your customers get a real CLI; you own the generated code under cmd/.")},
				Code: `gofastr generate cli --binary=billing --only=customers,invoices

# customers sign in with a scoped token, read from stdin
echo "$TOKEN" | ./billing login --url https://app.example.com --with-token`,
			},
			{
				Title: "App specs", CodeFile: "gofastr.yml", CodeLang: "yaml", RefSlug: "app-spec",
				Body: []render.HTML{html.Paragraph(html.TextConfig{},
					render.Text("A "), hubCode("gofastr.yml"), render.Text(" is a bundle of entities and screens. "),
					hubCode("gofastr generate app gofastr.yml"),
					render.Text(" writes the app as plain package main to your module root: a one-shot scaffold you then own, not a tree you keep regenerating."))},
				Code: `entities:
  - name: plans
    crud: true
    fields:
      - name: name
        type: string
        required: true
      - name: slug
        type: string
        unique: true`,
			},
		},
		Next: []hubNextLink{{"Next area: Framework", "/framework", "What the generated code is built from."}, quickstartLink()},
	}
}
