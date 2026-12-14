package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"fmt"
	"strconv"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/contracts"
	_ "github.com/DonaldMurillo/gofastr/framework/contracts/analyzers"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

//go:embed flight.svg
var homeAssets embed.FS

const homeLayoutPath = "/tour/layout/"
const homeTitle = "Full-stack web apps in Go"
const homeDescription = "GoFastr is a web framework for one developer working with coding agents. Write the UI and server in Go and ship one binary. No separate frontend build."

type HomeScreen struct{ showLayout bool }

func registerHome(site *app.App, docsLink *app.Outlet, intro render.HTML) {
	frame := app.NewLayout("tour", app.LayoutSpec{}, func(_ context.Context, tree *app.LayoutTree) render.HTML {
		return homeTour(tree.Primary())
	})
	group := app.NewScreenGroup("/", frame)
	for _, path := range []string{"/", homeLayoutPath} {
		screen := groupScreen(path, &HomeScreen{showLayout: path == homeLayoutPath})
		group.Screen(screen.Fill(docsLink, app.NewStaticComponent(intro)), nil)
	}
	site.Router.ScreenGroup(group)
}

func (screen *HomeScreen) ScreenTitle(context.Context) string {
	if screen.showLayout {
		return "Shared layout example"
	}
	return homeTitle
}

func (*HomeScreen) ScreenDescription(context.Context) string { return homeDescription }
func (*HomeScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func homeTour(sample render.HTML) render.HTML {
	body := ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadEnd},
		ui.Stack(ui.StackConfig{Gap: ui.Gap2XL},
			ui.Divider(ui.DividerConfig{}),
			tourHTML(),
			ui.Divider(ui.DividerConfig{}),
			tourHydration(),
			ui.Divider(ui.DividerConfig{}),
			tourNavigation(sample),
			ui.Divider(ui.DividerConfig{}),
			tourDevelopment(),
		))
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, heroSection(), body)
}

// container is the site's max-width wrapper: ui.Container at the theme's
// wide width (the stock Layout.WideWidth).
func container(children ...render.HTML) render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerWide}, children...)
}

// installCommand is the hero's one-line install, pinned to this build's
// release tag (or main on a development build).
func installCommand() string {
	return "go install github.com/DonaldMurillo/gofastr/cmd/gofastr@" + siteInstallTarget()
}

func installBlock() render.HTML {
	return ui.CodeBlock(ui.CodeBlockConfig{
		Code:     installCommand(),
		Language: "shell",
		Filename: "terminal",
		ShowCopy: true,
		Wrap:     true,
	})
}

func heroSection() render.HTML {
	return ui.Hero(ui.HeroConfig{
		Centered: true,
		Title:    homeTitle,
		Subtitle: homeDescription,
		Actions: []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{Label: "Get started", Href: "/get-started"}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "Why GoFastr?", Href: "/philosophy", Variant: ui.ButtonGhost}),
		},
		Footer:    installBlock(),
		Media:     html.Image(html.ImageConfig{Src: "/flight.svg", Alt: "", ExtraAttrs: html.Attrs{"width": "1200", "height": "200"}}),
		AriaLabel: "Hero",
	})
}

func tourCode(file, source string) render.HTML {
	return ui.CodeBlock(ui.CodeBlockConfig{Filename: file, Lines: ui.HighlightLines(source, "go"), Wrap: true, ShowCopy: true})
}

func tourLink(text, path string) render.HTML {
	return ui.Link(ui.LinkConfig{Href: path, Text: text, Variant: ui.LinkAction})
}

func tourStep(id, title string, body ...render.HTML) render.HTML {
	return ui.Section(ui.SectionConfig{ID: id, Heading: title, Compact: true, Band: true}, tourStack(body...))
}

func tourStack(body ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG, TrimMargins: true}, body...)
}

func tourHTML() render.HTML {
	count := fmt.Sprintf("Browse %d components →", len(gallery.Catalog))
	return tourStep("tour-html", "A tour of GoFastr",
		hubP("This site is built with GoFastr. Take the link below. Go counts the components in our gallery when it renders this page. View the page source and you’ll see the number in the HTML."),
		tourCode("gallery.go", `total := len(gallery.Catalog)
label := fmt.Sprintf("Browse %d components →", total)
return ui.Link(ui.LinkConfig{Text: label, Href: "/components/"})`),
		ui.Cluster(ui.ClusterConfig{}, ui.Link(ui.LinkConfig{Text: count, Href: "/components/"})))
}

func tourHydration() render.HTML {
	return tourStep("tour-hydration", "Progressive hydration",
		hubP("Open the slider, then the stepper. Watch the same JavaScript module load once and get reused for the second control."),
		homeRuntimeDemo(),
		html.Paragraph(html.TextConfig{}, render.Text("The shared runtime reads markers in the HTML and attaches behavior to the controls Go rendered. Only the modules those controls need get downloaded. We call this "), ui.Link(ui.LinkConfig{Text: "runtime tree shaking", Href: "/docs/browser-runtime"}), render.Text(".")))
}

func tourNavigation(example render.HTML) render.HTML {
	return tourStep("tour-navigation", "Shared layouts",
		hubP("Change the counter. A local signal updates its value without a request. Now switch files. The URL changes, but the counter stays right where you left it."),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL, Align: ui.AlignCenter},
			ui.Counter(ui.CounterConfig{SignalName: "count"}),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.LinkButton(ui.LinkButtonConfig{Label: "counter.go", Href: "/#tour-navigation", Variant: ui.ButtonSecondary}),
				ui.LinkButton(ui.LinkButtonConfig{Label: "layout.go", Href: homeLayoutPath + "#tour-navigation", Variant: ui.ButtonSecondary}))),
		example,
		html.Paragraph(html.TextConfig{}, render.Text("These two routes share a "), ui.Link(ui.LinkConfig{Text: "layout", Href: "/docs/layouts"}), render.Text(". The counter lives in that layout. Only the code sample changes. On a live server, delta navigation sends just the new sample. A static host serves a full HTML file.")))
}

func (screen *HomeScreen) Render() render.HTML {
	if screen.showLayout {
		return tourCode("layout.go", `frame := app.NewLayout("tour", app.LayoutSpec{},
    func(ctx context.Context, tree *app.LayoutTree) render.HTML {
        return tourNavigation(tree.Primary())
    },
)`)
	}
	return tourCode("counter.go", `ui.Counter(ui.CounterConfig{
    SignalName: "count",
})`)
}

func tourDevelopment() render.HTML {
	return tourStep("tour-dev", "Working with agents",
		html.Paragraph(html.TextConfig{}, render.Text("An agent reading these docs can fetch "), ui.Link(ui.LinkConfig{Href: "/philosophy", Text: "Why GoFastr?"}), render.Text(" as "), ui.Link(ui.LinkConfig{Href: "/philosophy/llm.md", Text: "Markdown", ExtraAttrs: html.Attrs{"target": "_blank", "rel": "noopener"}}), render.Text(". An agent editing this site can inspect the routes and logs through "), codeText("gofastr dev"), render.Text(" and check its changes with "), codeText("gofastr verify"), render.Text(".")),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL}, tourLink("Working with coding agents →", "/agents"), tourLink("Build your first app →", "/get-started")),
		ui.Collapsible(ui.CollapsibleConfig{Summary: "Go examples: core only, framework, full-stack app"}, heroCodeTabs()))
}

//go:embed behavior_runtime_demo.js
var runtimeDemoJS string

var _ = registry.RegisterBehavior("site-runtime-demo", runtimeDemoJS, registry.Markers("[data-site-runtime-demo]"))

func homeRuntimeRow(label, value render.HTML) render.HTML {
	return ui.Grid(ui.GridConfig{Min: "12rem", Gap: ui.GapXS}, ui.Cluster(ui.ClusterConfig{}, label), value)
}

func homeModuleStatus() render.HTML {
	return homeRuntimeRow(codeText(headless.ControlsBehaviorName+".js"),
		html.Span(html.TextConfig{ExtraAttrs: html.Attrs{"role": "status", "data-site-runtime-demo": headless.ControlsBehaviorName}}, render.Text("…")))
}

func homeRuntimeDemo() render.HTML {
	return ui.Box(ui.BoxConfig{Pad: ui.BoxPadLG, Surface: true, Outlined: true},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG, TrimMargins: true},
			homeRuntimeRow(html.Strong(html.TextConfig{}, render.Text("Shared core")), ui.Muted(render.Text(measuredRuntimeGz()+" gzip"))),
			ui.Divider(ui.DividerConfig{}),
			homeModuleStatus(),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapMD},
				interactive.OpenOnClick(ui.Button(ui.ButtonConfig{Label: "Open slider", Variant: ui.ButtonSecondary}), "home-slider"),
				interactive.OpenOnClick(ui.Button(ui.ButtonConfig{Label: "Open stepper", Variant: ui.ButtonSecondary}), "home-stepper"),
			),
		),
	)
}

func mountHomeDemo(routes *router.Router) {
	mount := func(name, title string, control render.HTML) {
		heading := name + "-heading"
		body := ui.Stack(ui.StackConfig{Gap: ui.GapXL, TrimMargins: true},
			html.Heading(html.HeadingConfig{Level: 2, ID: heading}, render.Text(title)),
			control, homeModuleStatus(),
			ui.Button(ui.ButtonConfig{Label: "Close", ExtraAttrs: html.Attrs{"data-cui-action": "close"}}),
		)
		widget.MountBuilder(routes, preset.Modal(name).LabelledBy(heading).
			Slot("body", app.NewStaticComponent(body)).Hidden().Pages("/", homeLayoutPath))
	}
	mount("home-slider", "Slider", ui.Slider(ui.SliderConfig{ID: "home-volume", Name: "volume", Label: "Volume", Value: 40, ShowValue: true}))
	mount("home-stepper", "Stepper", ui.NumberInput(ui.NumberInputConfig{ID: "home-quantity", Name: "quantity", Label: "Quantity", Value: 1, Min: 1}))
}

// The three hero programs: core-only (stdlib primitives), framework (UI +
// typed route + MCP), and full-stack (screens + SEO + llm.md + MCP + auth).
// All three are byte-identical to the README Quickstart programs, which
// CI extracts, compiles, boots, and curls
// (cmd/gofastr/readme_quickstart_test.go), so the homepage never teaches
// an API that doesn't exist or a program that doesn't run.
// TestHeroTabsMatchReadmeQuickstart pins the identity.
var heroCoreSrc = `package main

import (
	"context"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
)

type Pong struct {
	Status string ` + "`json:\"status\"`" + `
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
}`

var heroFrameworkSrc = `package main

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
	Message string ` + "`json:\"message\"`" + `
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
}`

var heroDonaldSrc = `package main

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
}`

func heroCodeTabs() render.HTML {
	return ui.CodeTabs(
		ui.CodeTabsConfig{Name: "hero-examples", Label: "Example apps", LineNumbers: true, Scroll: true},
		ui.CodeSample{Label: "core only", Language: "go", Filename: "main.go", Code: heroCoreSrc},
		ui.CodeSample{Label: "framework", Language: "go", Filename: "main.go", Code: heroFrameworkSrc},
		ui.CodeSample{Label: "full-stack app", Language: "go", Filename: "main.go", Code: heroDonaldSrc},
	)
}

// -----------------------------------------------------------------------------
// §01: The numbers. A strip of countable claims, each one either measured by
// this running binary (runtime size, doc count) or pinned by a test in the
// repo (numbers_gate_test.go). No adjectives, a skeptical reader can verify
// every value.
// -----------------------------------------------------------------------------

// measuredRuntimeGz is the gzipped size of the core client runtime,
// measured at first render from the same embedded source this site
// serves, e.g. "12.0 KB". DefaultCompression matches the size-budget
// test (core-ui/runtime/budget_test.go), so the page and the gate report
// the same number.
var runtimeGzBytes = sync.OnceValue(func() int {
	src, err := runtime.RuntimeJS()
	if err != nil {
		return 0
	}
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.DefaultCompression)
	if err != nil {
		return 0
	}
	if _, err := zw.Write([]byte(src)); err != nil {
		return 0
	}
	if err := zw.Close(); err != nil {
		return 0
	}
	return buf.Len()
})

// The byte count is kept separate from its rendering because the two levels
// this could be measured at differ by only 30 bytes, and both round to
// "12.0 KB", so a parity test written against the STRING cannot tell them
// apart. numbers_gate_test.go compares runtimeGzBytes directly.
var measuredRuntimeGz = sync.OnceValue(func() string {
	n := runtimeGzBytes()
	if n == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1024)
})

// embeddedDocCount counts the docs corpus this binary carries, minus the
// folder's own README (not a page). Same source as /docs and /llms.txt.
var embeddedDocCount = sync.OnceValue(func() string {
	topics, err := docs.List()
	if err != nil {
		return "n/a"
	}
	n := 0
	for _, t := range topics {
		if t.Name != "README" {
			n++
		}
	}
	return strconv.Itoa(n)
})

// contractRuleCount counts the registered contract rules checked by
// `gofastr verify`, measured live from the catalog this binary links.
var contractRuleCount = sync.OnceValue(func() string {
	return strconv.Itoa(len(contracts.AllRules()))
})

// numberClaim is one countable claim: the value, what it counts, and how a
// reader can check it.
type numberClaim struct{ value, label, check string }

func numberClaims() []numberClaim {
	return []numberClaim{
		{measuredRuntimeGz(), "of client JavaScript, gzipped",
			"The core runtime, measured from this running binary. Feature modules load on demand; a size-budget test fails the build if any of them grows."},
		{embeddedDocCount(), "docs embedded in the CLI and docs site",
			"gofastr docs reads them offline. This site serves raw Markdown at /docs/<name>.md indexed by /llms.txt; agents query them over MCP."},
		{contractRuleCount(), "contract rules in gofastr verify",
			"Static and semantic checks covering routing, permissions, security, rendering, and accessibility—built to catch human and agent mistakes early."},
		{"2", "databases",
			"SQLite (pure Go, CGO_ENABLED=0) and Postgres. No MySQL, no Mongo."},
		{"1", "binary to deploy",
			"go build emits it. No Node, no platform, no telemetry."},
		{"0", "npm packages",
			"There is no package.json in the repo. The client runtime is checked-in JS the binary serves."},
	}
}

// numbersSection: the six claims as three ui.MetricBands of two, each
// signal a label, its value, and the sentence that says how to check it.
// Pairs keep every band even: one row on a desktop, two columns on a
// phone, no odd signal spanning a row.
func numbersSection() render.HTML {
	claims := numberClaims()
	band := func(label string, cs []numberClaim) render.HTML {
		items := make([]ui.MetricBandItem, 0, len(cs))
		for _, c := range cs {
			items = append(items, ui.MetricBandItem{Label: c.label, Value: c.value, Hint: c.check})
		}
		return ui.MetricBand(ui.MetricBandConfig{Label: label, Items: items})
	}
	bands := ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		band("Measured by this binary", claims[:2]),
		band("Guardrails and databases", claims[2:4]),
		band("Deploy and dependencies", claims[4:]),
	)

	head := sectionHead(
		"Numbers you can check.",
		render.Text("Each value is measured by this running binary or enforced by a test in the repo. Nothing here is an adjective."),
	)

	return sectionWrap("01 / the numbers", "The numbers", head, bands)
}

// -----------------------------------------------------------------------------
// Shared section helpers.
// -----------------------------------------------------------------------------

// sectionHead is a section's h2 over its lede, stacked with the kit's
// small gap. Base typography styles both; the lede reads muted.
func sectionHead(title string, lede render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapSM, TrimMargins: true},
		html.Heading(html.HeadingConfig{Level: 2}, render.Text(title)),
		html.Paragraph(html.TextConfig{}, ui.Muted(lede)),
	)
}

// sectionWrap is a compact ui.Section: it owns the <section> landmark
// (named by ariaLabel), the decorative numeric eyebrow, and the scroll
// margin that keeps an anchored section clear of the sticky header. The
// caller's page container and Stack own the column and the spacing
// between sections.
func sectionWrap(num, ariaLabel string, head, body render.HTML) render.HTML {
	return ui.Section(ui.SectionConfig{
		Eyebrow: num,
		Label:   ariaLabel,
		Compact: true,
	}, head, body)
}
