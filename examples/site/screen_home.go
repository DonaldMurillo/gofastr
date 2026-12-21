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

// The shared-layout demo lives under /tour: two screens share the "tour"
// layout, which keeps the counter mounted while navigation swaps only the
// code sample in tree.Primary().
const (
	tourCounterPath = "/tour/counter/"
	tourLayoutPath  = "/tour/layout/"
)

const homeTitle = "Full-stack web apps in Go"
const homeDescription = "GoFastr is a web framework for one developer working with coding agents. Write the UI and server in Go and ship one binary. No separate frontend build."

// HomeScreen is the whole homepage, so GET /llm.md converts all of it.
type HomeScreen struct{}

// TourScreen is one code sample in the shared-layout demo.
type TourScreen struct{ showLayout bool }

func registerHome(site *app.App, docsLink *app.Outlet, intro render.HTML) {
	fill := app.NewStaticComponent(intro)
	site.Router.Screen(groupScreen("/", &HomeScreen{}).Fill(docsLink, fill), nil)

	frame := app.NewLayout("tour", app.LayoutSpec{}, func(_ context.Context, tree *app.LayoutTree) render.HTML {
		return tourDemo(tree.Primary())
	})
	group := app.NewScreenGroup("/tour", frame)
	for _, path := range []string{tourCounterPath, tourLayoutPath} {
		screen := groupScreen(path, &TourScreen{showLayout: path == tourLayoutPath})
		group.Screen(screen.Fill(docsLink, fill), nil)
	}
	site.Router.ScreenGroup(group)
}

func (*HomeScreen) ScreenTitle(context.Context) string       { return homeTitle }
func (*HomeScreen) ScreenDescription(context.Context) string { return homeDescription }
func (*HomeScreen) ScreenType() app.ScreenType               { return app.ScreenPage }

func (*HomeScreen) Render() render.HTML {
	body := ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadEnd},
		ui.Stack(ui.StackConfig{Gap: ui.Gap2XL},
			ui.Divider(ui.DividerConfig{}),
			tourHTML(),
			ui.Divider(ui.DividerConfig{}),
			tourHydration(),
			ui.Divider(ui.DividerConfig{}),
			tourNavigation(),
			ui.Divider(ui.DividerConfig{}),
			tourDevelopment(),
		))
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, heroSection(), body)
}

func (screen *TourScreen) ScreenTitle(context.Context) string {
	if screen.showLayout {
		return "Shared layout demo: layout.go"
	}
	return "Shared layout demo: counter.go"
}

func (*TourScreen) ScreenDescription(context.Context) string {
	return "Increment a counter inside a shared GoFastr layout, switch code samples, and watch the counter keep its value."
}
func (*TourScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (screen *TourScreen) Render() render.HTML {
	if screen.showLayout {
		return tourCode("layout.go", tourLayoutSrc)
	}
	return tourCode("counter.go", `ui.Counter(ui.CounterConfig{
    SignalName: "count",
})`)
}

const tourLayoutSrc = `frame := app.NewLayout("tour", app.LayoutSpec{},
    func(ctx context.Context, tree *app.LayoutTree) render.HTML {
        return tourDemo(tree.Primary())
    },
)`

// tourDemo is the "tour" layout: the counter and the file switch stay
// mounted; only the sample in tree.Primary() changes between screens.
func tourDemo(sample render.HTML) render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadEnd},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL},
			tourLink("← Back to home", "/"),
			ui.Section(ui.SectionConfig{ID: "tour-navigation", Label: "Shared layout demo", Compact: true}, tourStack(
				html.Heading(html.HeadingConfig{Level: 1}, render.Text("Shared layout demo")),
				hubP("Change the counter. A local signal updates its value without a request. Now switch files. The URL changes, but the counter stays right where you left it."),
				ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL, Align: ui.AlignCenter},
					ui.Counter(ui.CounterConfig{SignalName: "count"}),
					ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
						ui.LinkButton(ui.LinkButtonConfig{Label: "counter.go", Href: tourCounterPath + "#tour-navigation", Variant: ui.ButtonSecondary}),
						ui.LinkButton(ui.LinkButtonConfig{Label: "layout.go", Href: tourLayoutPath + "#tour-navigation", Variant: ui.ButtonSecondary}))),
				sample,
				html.Paragraph(html.TextConfig{}, render.Text("These two routes share a "), ui.Link(ui.LinkConfig{Text: "layout", Href: "/docs/layouts"}), render.Text(". The counter lives in that layout. Only the code sample changes. On a live server, delta navigation sends just the new sample. A static host serves a full HTML file."))))))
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

// tourNavigation is the homepage's pointer to the live demo under /tour.
func tourNavigation() render.HTML {
	return tourStep("tour-navigation", "Shared layouts",
		hubP("A shared layout keeps surrounding controls mounted while navigation swaps only the screen inside tree.Primary()."),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL},
			tourLink("Try the shared layout demo →", tourCounterPath+"#tour-navigation"),
			tourLink("Read layouts guide →", "/docs/layouts")),
		tourCode("layout.go", tourLayoutSrc),
		hubP("Open the live demo to increment a counter inside a shared layout, switch between counter.go and layout.go, and watch the counter keep its value. On a live server, delta navigation sends just the new sample. A static host serves a full HTML file."))
}

func tourDevelopment() render.HTML {
	return tourStep("tour-dev", "Working with agents",
		html.Paragraph(html.TextConfig{}, render.Text("An agent reading these docs can fetch "), ui.Link(ui.LinkConfig{Href: "/philosophy", Text: "Why GoFastr?"}), render.Text(" as "), ui.Link(ui.LinkConfig{Href: "/philosophy/llm.md", Text: "Markdown", ExtraAttrs: html.Attrs{"target": "_blank", "rel": "noopener"}}), render.Text(". An agent editing this site can inspect the routes and logs through "), codeText("gofastr dev"), render.Text(" and check its changes with "), codeText("gofastr verify"), render.Text(".")),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapXL}, tourLink("Working with coding agents →", "/docs/building-with-agents"), tourLink("Build your first app →", "/get-started")),
		ui.Collapsible(ui.CollapsibleConfig{Summary: "Go examples: core, framework, full-stack"}, heroCodeTabs()))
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
			Slot("body", app.NewStaticComponent(body)).Hidden().Pages("/"))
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
	Message string ` + "`" + `json:"message"` + "`" + `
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
}`

func heroCodeTabs() render.HTML {
	return ui.CodeTabs(
		ui.CodeTabsConfig{Name: "hero-examples", Label: "Example apps", LineNumbers: true, Scroll: true},
		ui.CodeSample{Label: "core", Language: "go", Filename: "main.go", Code: heroCoreSrc},
		ui.CodeSample{Label: "framework", Language: "go", Filename: "main.go", Code: heroFrameworkSrc},
		ui.CodeSample{Label: "full-stack", Language: "go", Filename: "main.go", Code: heroDonaldSrc},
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
			"The core runtime, measured from this running binary. Feature modules load on demand; a size-budget test fails the build when one outgrows its budget."},
		{embeddedDocCount(), "docs embedded in the CLI and docs site",
			"gofastr docs reads them offline. This site serves raw Markdown at /docs/<name>.md indexed by /llms.txt; agents query them over MCP."},
		{contractRuleCount(), "contract rules in gofastr verify",
			"Static and semantic checks covering routing, permissions, security, rendering, and accessibility—built to catch human and agent mistakes early."},
		{"2", "databases",
			"SQLite (pure Go, CGO_ENABLED=0) and Postgres. No MySQL, no Mongo."},
		{"1", "binary to deploy",
			"go build emits it. No Node, no platform, no telemetry."},
		{"0", "npm packages",
			"The framework, the CLI and the apps it scaffolds have no package.json. The only ones in the repo belong to the apps we benchmark against and the script that drives a browser at them."},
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
