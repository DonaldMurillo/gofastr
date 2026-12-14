package main

// =============================================================================
// The pages share helpers from screen_home.go (container) and from
// code_block.go (codeBlock, kw, fn_, str_, pn, ty, com).
// =============================================================================

import (
	"context"
	"fmt"
	"strings"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// codeText, the shared inline code span used by most pages: the kit's
// ui.InlineCode, so it carries the themed mono chip.
func codeText(s string) render.HTML { return ui.InlineCode(s) }

// cardCopy keeps dense index-card summaries scannable. Canonical docs may use
// em dashes for long-form prose; the index uses lighter sentence punctuation.
func cardCopy(s string) string { return strings.ReplaceAll(s, " — ", ": ") }

// tagAccent, the version pill used in multiple page heroes. Thin adapter
// over the framework's ui.StatusPill (accent tone + dot).
func tagAccent(label string) render.HTML {
	return ui.StatusPill(ui.StatusPillConfig{Label: label, Tone: ui.StatusPillAccent, Dot: true})
}

// experimentalPill is the sitewide "this is experimental" marker for
// Kiln surfaces. Neutral tone + dot so it reads as a status without
// competing with the accent pills. Kiln is the framework's most
// provisional surface: its in-memory IR, journal-freeze format, and
// app spec graduation flow may still change. Used on the Kiln hero;
// list/index entries (footer, palette, docs catalog) carry the word inline instead.
func experimentalPill() render.HTML {
	return ui.StatusPill(ui.StatusPillConfig{Label: "Experimental", Dot: true})
}

// pageBody is the vertical rhythm every page below shares: a stack whose
// gap, not the sections' own margins, spaces the blocks.
func pageBody(children ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, children...)
}

// =============================================================================
// /get-started
// =============================================================================

type GetStartedScreen struct{}

func (s *GetStartedScreen) ScreenTitle(ctx context.Context) string { return "Get started" }
func (s *GetStartedScreen) ScreenDescription(ctx context.Context) string {
	return "Create a GoFastr app with two screens, shared navigation, a local counter and a server-rendered writing prompt."
}
func (s *GetStartedScreen) ScreenType() app.ScreenType { return app.ScreenPage }

// Render is a tutorial article: the step rail beside it, the steps in the
// reading column, and where to go next under them.
func (s *GetStartedScreen) Render() render.HTML {
	return pageBody(gsHero(), articleBookmarks("get-started", gsBody()), gsNext())
}

// gsPath is the tutorial's steps in order, the anchor and the heading
// of each: the rail and the step sections both read it, so a rail entry
// always names the section it scrolls to.
var gsPath = []ui.TOCItem{
	{ID: "install-gofastr", Label: "Install GoFastr"},
	{ID: "create-an-application", Label: "Create an application"},
	{ID: "edit-the-home-screen", Label: "Edit the home screen"},
	{ID: "add-a-second-screen", Label: "Add a second screen"},
	{ID: "share-a-layout", Label: "Share a layout"},
	{ID: "add-a-slider", Label: "Add a slider"},
	{ID: "count-with-a-signal", Label: "Count with a signal"},
	{ID: "update-an-island", Label: "Update an island"},
	{ID: "save-data", Label: "Save data (optional)"},
	{ID: "verify-and-build", Label: "Verify and build"},
}

func gsHero() render.HTML {
	return ui.Hero(ui.HeroConfig{
		Title:    "Get started",
		Subtitle: "You'll create a GoFastr application, change its home screen, add a second page and give both pages a shared layout.",
		Footer:   html.Paragraph(html.TextConfig{}, render.Text("You'll need Go 1.27.5 or newer and Git.")),
	})
}

func gsBody() render.HTML {
	step := func(number int, body ...render.HTML) render.HTML {
		return ui.Section(ui.SectionConfig{
			ID:         gsPath[number-1].ID,
			Heading:    gsPath[number-1].Label,
			Compact:    true,
			ExtraAttrs: html.Attrs{"tabindex": "-1"},
		}, body...)
	}
	paragraph := func(parts ...render.HTML) render.HTML { return html.Paragraph(html.TextConfig{}, parts...) }
	text := render.Text
	shell := func(commands string) render.HTML {
		return ui.CodeBlock(ui.CodeBlockConfig{Filename: "terminal", Code: commands, Language: "shell", ShowCopy: true, Wrap: true})
	}
	snippet := func(file, source string) render.HTML {
		return codeBlock(file, ui.HighlightLines(source, "go"))
	}
	return ui.Stack(ui.StackConfig{ID: "gs-steps", Gap: ui.Gap2XL},
		step(1,
			shell("go install github.com/DonaldMurillo/gofastr/cmd/gofastr@latest"),
			paragraph(text("Run "), codeText("gofastr --version"), text(" to check the installation. If your shell can't find the command, add Go's binary directory to your PATH.")),
		),
		step(2,
			shell(`gofastr init myapp --no-entity
cd myapp
go mod tidy
gofastr dev`),
			paragraph(text("Open the address printed by the development server.")),
			paragraph(text("The "), codeText("--no-entity"), text(" option leaves out the sample entity, database and authentication screens. We'll start with the UI.")),
		),
		step(3,
			paragraph(text("Open "), codeText("screens.go"), text(". The "), codeText("HomeScreen"), text(" type describes the page you're looking at.")),
			paragraph(text("Find "), codeText("ui.PageHeaderConfig"), text(", change its title and save the file. The development server rebuilds the application and refreshes your browser.")),
			snippet("screens.go", `Title: "Writing room",`),
			paragraph(text("You should see Writing room where the page used to say myapp.")),
		),
		step(4,
			paragraph(text("Give writers a place to plan a session. Replace the contents of "), codeText("screens.go"), text(" with these two screens. Each "), codeText("Render"), text(" method returns the HTML for one page.")),
			snippet("screens.go", `package main

import (
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

type HomeScreen struct{}

func (*HomeScreen) Render() render.HTML {
	return ui.Stack(ui.StackConfig{},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Writing room"}),
		ui.Link(ui.LinkConfig{Href: "/session", Text: "Start writing"}),
	)
}

type SessionScreen struct{}

func (*SessionScreen) Render() render.HTML {
	return ui.Stack(ui.StackConfig{},
		ui.PageHeader(ui.PageHeaderConfig{Title: "Writing session"}),
	)
}`),
			paragraph(text("In "), codeText("main.go"), text(", add this line immediately after the existing "), codeText("site.Register"), text(" call for the home screen:")),
			snippet("main.go", `site.Register("/session", &SessionScreen{}, nil)`),
			paragraph(text("Click Start writing. The link takes you to "), codeText("/session"), text(", where you should see Writing session. Open that address directly and GoFastr serves the same page.")),
		),
		step(5,
			paragraph(text("Add navigation once so you can get back home from either screen. Create "), codeText("layout.go"), text(" beside "), codeText("screens.go"), text(":")),
			snippet("layout.go", `package main

import (
	"context"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func writingLayout(_ context.Context, layout *app.LayoutTree) render.HTML {
	nav := html.Nav(html.NavConfig{Label: "Main"},
		ui.Cluster(ui.ClusterConfig{},
			ui.Link(ui.LinkConfig{Href: "/", Text: "Home"}),
			ui.Link(ui.LinkConfig{Href: "/session", Text: "Session"}),
		),
	)
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerNarrow},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL}, nav, layout.Primary()),
	)
}`),
			paragraph(text("In "), codeText("main.go"), text(", put this before the first "), codeText("site.Register"), text(" call:")),
			snippet("main.go", `site.SetDefaultLayout(app.NewLayout("writing", app.LayoutSpec{}, writingLayout))`),
			paragraph(text("Follow the Home and Session links. The navigation stays in place. GoFastr replaces the content at "), codeText("layout.Primary()"), text(" with the screen for the new address.")),
		),
		step(6,
			paragraph(text("In "), codeText("screens.go"), text(", add this as the next child of "), codeText("ui.Stack"), text(" after the Writing session header in "), codeText("SessionScreen.Render"), text(":")),
			snippet("screens.go", `ui.Slider(ui.SliderConfig{
	Name: "minutes", Label: "Minutes per round",
	Min: 5, Max: 60, Step: 5, Value: 15, ShowValue: true,
}),`),
			paragraph(text("Open your browser's Network panel and reload the home page. Filter for "), codeText("headless-controls"), text(", then click Session. The browser loads that module when the slider appears. Drag the thumb and watch the number change.")),
			paragraph(text("That's progressive hydration: Go renders the slider and its initial value. The browser adds the behavior to that HTML.")),
		),
		step(7,
			paragraph(text("A signal is a value the browser can update without asking the server. Add a counter after the slider in the same stack:")),
			snippet("screens.go", `ui.Section(ui.SectionConfig{Heading: "Rounds completed"},
	ui.Counter(ui.CounterConfig{SignalName: "rounds"}),
),`),
			paragraph(text("Clear the Network filter and press + twice. The counter displays 2. Both clicks changed the "), codeText("rounds"), text(" signal without sending a request. A full reload resets it to 0.")),
		),
		step(8,
			paragraph(text("Now let the server suggest what to write. An island is a region of the page that can receive new HTML without replacing the rest of the screen. Create "), codeText("prompt.go"), text(":")),
			snippet("prompt.go", `package main

import (
	"math/rand/v2"
	"net/http"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const promptPath = "/islands/prompt"

var nextPrompt = render.HTMLHandler(func(_ *http.Request) render.HTML {
	prompts := []string{
		"A stranger returns a key you lost years ago.",
		"The last train arrives with no passengers.",
		"A postcard arrives from your future self.",
	}
	return render.Text(prompts[rand.IntN(len(prompts))])
})

func writingPrompt() render.HTML {
	return ui.Stack(ui.StackConfig{},
		interactive.BindHTML(
			html.Paragraph(html.TextConfig{}, render.Text("The power goes out at noon.")),
			"prompt",
		),
		ui.Button(ui.ButtonConfig{
			Label: "New prompt",
			ExtraAttrs: interactive.Get(promptPath).
				OnSuccess(interactive.SetSignal("prompt")).Attrs(),
		}),
	)
}`),
			paragraph(text("In "), codeText("main.go"), text(", register the handler immediately before "), codeText("fwApp.Mount(uihost.New(site))"), text(":")),
			snippet("main.go", `fwApp.Router().Get(promptPath, nextPrompt)`),
			paragraph(text("In "), codeText("screens.go"), text(", add one more child after the counter section in "), codeText("SessionScreen.Render"), text(":")),
			snippet("screens.go", `writingPrompt(),`),
			paragraph(text("Move the slider, change the count and click New prompt. Look for "), codeText("GET /islands/prompt"), text(" in Network. The response replaces only the text bound to "), codeText("prompt"), text(". Your minutes and round count stay put.")),
		),
		step(9,
			paragraph(text("To keep a history of writing sessions, continue in "), codeText("myapp"), text(". Follow the "), ui.Link(ui.LinkConfig{Href: "/docs/sqlite-driver", Text: "SQLite driver guide"}), text(" to open a database in "), codeText("buildApp"), text(". Pass "), codeText("framework.WithDB(db)"), text(" to the existing "), codeText("framework.NewApp"), text(" call.")),
			paragraph(text("Follow the "), ui.Link(ui.LinkConfig{Href: "/docs/entity-declarations", Text: "entity guide"}), text(" to declare a "), codeText("writing_sessions"), text(" entity with minutes and rounds using "), codeText("fwApp.Entity"), text(". Use "), ui.Link(ui.LinkConfig{Href: "/docs/migrations", Text: "migrations"}), text(" to create its table. You'll need a save action, too: the slider and counter don't write to the database on their own.")),
		),
		step(10,
			paragraph(text("Stop the development server with Ctrl+C. From "), codeText("myapp"), text(", check the project and build the application:")),
			shell("gofastr verify\ngofastr build"),
			paragraph(text("The first command checks your code against GoFastr's rules. The second produces a deployable binary. Run "), codeText("./bin/server"), text(" and open the address it prints to try both screens without the development server.")),
		),
	)
}

func gsNext() render.HTML {
	return ui.Section(ui.SectionConfig{ID: "next", Heading: "Where next", Compact: true},
		ui.Grid(ui.GridConfig{Min: "16rem"},
			ui.Card(ui.CardConfig{Href: "/docs/building-with-agents", Heading: "Building with agents", Description: "Ask an agent to fix repeating prompts in your writing room.", Variant: ui.CardOutlined}),
			ui.Card(ui.CardConfig{Href: "/docs/project-structure", Heading: "Project structure", Description: "Decide when to move code out of the main package.", Variant: ui.CardOutlined}),
			ui.Card(ui.CardConfig{Href: "/docs/deploy", Heading: "Deployment", Description: "Run the binary on a server and check its health.", Variant: ui.CardOutlined}),
		),
	)
}

// =============================================================================
// /docs/  (concepts index)
// =============================================================================

type ConceptsIndexScreen struct{}

func (s *ConceptsIndexScreen) ScreenTitle(ctx context.Context) string { return "Docs" }
func (s *ConceptsIndexScreen) ScreenDescription(ctx context.Context) string {
	return "Every feature, grouped by what you're trying to do, not alphabetically."
}
func (s *ConceptsIndexScreen) ScreenType() app.ScreenType { return app.ScreenPage }

// Render is the docs index's article: the hero and the intent groups. It
// renders in the docs layer (docsLayout), which brings the docs nav; the
// intent rail is this screen's fill of the layer's rail outlet
// (DocsIndexRail).
func (s *ConceptsIndexScreen) Render() render.HTML {
	return pageBody(cxHero(), cxBody())
}

// DocsIndexRail fills the docs layer's rail outlet on /docs/ with the
// intent rail; the doc pages leave the outlet empty.
type DocsIndexRail struct{}

func (r *DocsIndexRail) Render() render.HTML { return cxRail() }

func cxHero() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.Hero(ui.HeroConfig{
			Eyebrow:   "Docs · " + versionLabel(),
			Title:     "All docs",
			Subtitle:  "Browse by topic or jump to the alphabetical index.",
			AriaLabel: "Docs",
		}),
		html.Paragraph(html.TextConfig{},
			ui.Muted(render.Text(fmt.Sprintf("%d docs · %d topics", docCount(), len(docIntents))))),
	)
}

// cxRail is the intent rail: ui.AnchoredRail, which bundles the links and
// the scrollspy. Driven by the shared docIntents catalog so the rail, the
// sections, and the per-doc pages can never disagree about what exists.
func cxRail() render.HTML {
	items := make([]ui.RailItem, len(docIntents))
	for i, it := range docIntents {
		items[i] = ui.RailItem{
			Eyebrow: it.Num,
			Text:    it.Title,
			Anchor:  it.Slug,
			Count:   len(it.Docs),
		}
	}
	// Trailing rail entry for the flat A–Z reference section.
	items = append(items, ui.RailItem{Eyebrow: "∑", Text: "A–Z", Anchor: "all-az", Count: docCount()})
	return outlineSheet(ui.AnchoredRail(ui.AnchoredRailConfig{
		Label:           "On this page",
		Items:           items,
		ObserveSelector: "#docs-sections",
	}))
}

func cxBody() render.HTML {
	sections := make([]render.HTML, 0, len(docIntents)+1)
	for _, it := range docIntents {
		sections = append(sections, intentSection(it))
	}
	// Flat A–Z reference at the bottom, every embedded doc, nothing hidden.
	sections = append(sections, allDocsSection())
	return ui.Stack(ui.StackConfig{ID: "docs-sections", Gap: ui.Gap2XL}, sections...)
}

// intentSection renders one intent group: a grid of linked cards, one per
// doc (no dead cards), then the intent's recommended reading path.
func intentSection(it docIntent) render.HTML {
	cards := make([]render.HTML, 0, len(it.Docs))
	for _, d := range it.Docs {
		var bookmark string
		if d.Slug == "browser-runtime" {
			bookmark = "browser"
		}
		cards = append(cards, ui.Card(ui.CardConfig{
			ID:          bookmark,
			Href:        "/docs/" + d.Slug,
			Heading:     d.Title,
			Description: cardCopy(d.Desc),
			Variant:     ui.CardOutlined,
		}))
	}
	path := []render.HTML{ui.Muted(render.Text("Recommended path:"))}
	items := readingGroups[it.Slug].Items
	for index, item := range items[:min(4, len(items))] {
		if index > 0 {
			path = append(path, ui.Muted(render.Text("→")))
		}
		path = append(path, ui.Link(ui.LinkConfig{Href: item.Href, Text: item.Label}))
	}
	return ui.Section(ui.SectionConfig{
		ID:          it.Slug,
		Eyebrow:     fmt.Sprintf("%s · %d docs", it.Num, len(it.Docs)),
		Heading:     it.Title,
		Description: cardCopy(it.Lede),
		Compact:     true,
	},
		ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD}, cards...),
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, path...),
	)
}

// =============================================================================
// /examples
// =============================================================================

type ExamplesScreen struct{}

func (s *ExamplesScreen) ScreenTitle(ctx context.Context) string { return "Examples" }
func (s *ExamplesScreen) ScreenDescription(ctx context.Context) string {
	return fmt.Sprintf("%d reference apps. Each runs in one command.", len(exRowItems()))
}
func (s *ExamplesScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *ExamplesScreen) Render() render.HTML {
	return pageBody(exHero(), exRows())
}

func exHero() render.HTML {
	return ui.Hero(ui.HeroConfig{
		Eyebrow: fmt.Sprintf("Examples · %d apps", len(exRowItems())),
		Title:   fmt.Sprintf("%d reference apps. Each runs in one command.", len(exRowItems())),
		Lede: render.Join(
			render.Text("Each app’s full source is under "),
			ui.InlineCode("examples/"),
			render.Text(" in the repo. Run it with "),
			ui.InlineCode("gofastr dev"),
			render.Text(" for rebuild-on-save, livereload, and the dev MCP tools; plain "),
			ui.InlineCode("go run ."),
			render.Text(" works too. The in-site demo apps and the theme-layer showcases are in the menu."),
		),
		AriaLabel: "Examples",
	})
}

// exampleLoC is the non-test Go line count each row's badge cites, keyed
// by the example directory and rounded to two significant figures.
// TestExampleLoCBadgesMatchTree measures examples/<slug> and fails when a
// badge is more than 20% off, so the numbers are re-measured instead of
// remembered.
var exampleLoC = map[string]int{
	"site": 22000,
}

// locBadge renders the "~N LoC" badge for one example row; suffix adds a
// qualifier such as " server" for apps whose client lives elsewhere.
func locBadge(slug, suffix string) string {
	return fmt.Sprintf("~%d LoC%s", exampleLoC[slug], suffix)
}

// exRowItems builds every example row. Copy that cites an app count
// (the hero pill, the H1, the get-started card, the meta description)
// derives it from len() of this slice, so the number can't drift from
// the content again.
func exRowItems() []render.HTML {
	return []render.HTML{
		exRow("01", "examples/meridian", "Meridian: SaaS console", "flagship", "seeded + hand-evolved",
			"A billing & revenue console (customers, subscriptions, invoices, MRR + charts) plus its marketing site, auth, RBAC, and an admin back-office, seeded from one gofastr.yml and hand-evolved since, with writable screens (add/edit/delete).",
			[]string{"One app spec seeded marketing + app + auth + admin", "Server-rendered DataTable / charts / forms, island RPCs", "Writable CRUD + RBAC, with a generated end-to-end test suite"},
			"cd examples/meridian && gofastr dev",
			// The exact, full app spec that generates the app, embedded at
			// build time, shown verbatim in a scrolling block. Drift-guarded by
			// TestEmbeddedAppSpecsMatchSource.
			codeBlockScroll("examples/meridian/gofastr.yml", meridianAppSpecYAML, "yaml")),
		exRow("02", "examples/site", "This site (UI showcase)", "largest", locBadge("site", ""),
			"Every core-ui pattern + framework/ui component, one page each, plus the docs, SEO, multi-step wizard, and print-battery demos. The site you're reading right now.",
			[]string{"Every core-ui pattern + framework/ui component", "Docs, philosophy, examples, Kiln pages", "SEO interfaces, sitemap/robots, wizard, print"},
			"cd examples/site && gofastr dev",
			codeBlock("examples/site/main.go", []render.HTML{
				ln(render.Text("host "), pn(":="), render.Text(" uihost."), fn_("New"), pn("("), render.Text("site"), pn(", …)")),
				ln(render.Text("app "), pn(":="), render.Text(" framework."), fn_("NewUIHostApp"), pn("("), render.Text("host"), pn(")")),
				ln(render.Text("app."), fn_("Start"), pn("("), str_(`":8083"`), pn(")")),
			})),
	}
}

func exRows() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, exRowItems()...)
}

// exRowBodyConfig is the left column of one example row. Points are
// pre-built <li>s so a row can decide whether a point is text or a link.
type exRowBodyConfig struct {
	Tag, LoC, Desc, Command string
	Points                  []render.HTML
	Source                  string      // "View source" href; empty hides the link
	Extra                   render.HTML // optional trailing block (the app spec row's source links)
}

// exSourceLink is an off-site link to an example's source tree.
func exSourceLink(href, text string) render.HTML {
	return ui.Link(ui.LinkConfig{Href: href, Text: text, ExtraAttrs: html.Attrs{"rel": "external"}})
}

// exRowBody renders the left column: the tag and size, the description,
// the points, the run command, and the optional source link.
func exRowBody(c exRowBodyConfig) render.HTML {
	parts := []render.HTML{
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
			tagAccent(c.Tag),
			ui.Muted(render.Text(c.LoC)),
		),
		html.Paragraph(html.TextConfig{}, render.Text(c.Desc)),
		html.UnorderedList(html.ListConfig{}, c.Points...),
		ui.CodeBlock(ui.CodeBlockConfig{Filename: "run", Code: c.Command, Language: "shell", ShowCopy: true}),
	}
	if c.Extra != "" {
		parts = append(parts, c.Extra)
	}
	if c.Source != "" {
		parts = append(parts, exSourceLink(c.Source, "View source ↗"))
	}
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD, TrimMargins: true}, parts...)
}

// exRowShell is the section every example row sits in: the number and
// path as the eyebrow, the title as the heading, then the body column
// beside the code sample (stacked on narrow screens).
func exRowShell(num, id, path, title string, body, code render.HTML) render.HTML {
	return ui.Section(ui.SectionConfig{
		ID:      id,
		Eyebrow: num + " · " + path,
		Heading: title,
		Compact: true,
	},
		// The code column is a stack so the sample keeps its own height
		// instead of stretching to the grid row's.
		ui.Grid(ui.GridConfig{Min: "22rem", Gap: ui.GapXL}, body, ui.Stack(ui.StackConfig{}, code)),
	)
}

// exRow renders one runnable example. code is the pre-built code sample (a
// snippet for most rows; the full embedded app spec for Meridian); path
// names the directory for the "View source" link.
func exRow(num, path, title, tag, loc, desc string, points []string, cmd string, code render.HTML) render.HTML {
	slug := strings.TrimPrefix(path, "examples/")
	pointLis := make([]render.HTML, 0, len(points))
	for _, p := range points {
		pointLis = append(pointLis, html.ListItem(html.ListItemConfig{}, render.Text(p)))
	}
	body := exRowBody(exRowBodyConfig{
		Tag: tag, LoC: loc, Desc: desc,
		Points:  pointLis,
		Command: cmd,
		Source:  "https://github.com/DonaldMurillo/gofastr/tree/main/" + path,
	})
	return exRowShell(num, slug, path, title, body, code)
}

// =============================================================================
// /kiln
// =============================================================================

type KilnScreen struct{}

func (s *KilnScreen) ScreenTitle(ctx context.Context) string { return "Kiln" }
func (s *KilnScreen) ScreenDescription(ctx context.Context) string {
	return "Build a GoFastr app live by chatting with an agent."
}
func (s *KilnScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *KilnScreen) Render() render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerWide, Pad: ui.ContainerPadPage},
		pageBody(kHero(), kTimeline(), kCaps(), kCli()))
}

// kInstallCmd is the one-line install shown in the hero and the CLI section.
const kInstallCmd = "go install github.com/DonaldMurillo/gofastr/cmd/kiln@latest"

func kHero() render.HTML {
	// The demo panel fills the hero's Media slot; the install command
	// sits under the actions in the hero's Footer, scrolling inside its
	// own frame on a phone, and the copy button carries it intact.
	install := ui.CodeBlock(ui.CodeBlockConfig{
		Filename: "install",
		Language: "shell",
		Lines:    []render.HTML{ln(pn("$ "), render.Text(kInstallCmd))},
		ShowCopy: true,
	})
	return ui.Hero(ui.HeroConfig{
		Eyebrow:   "kiln: agent build mode",
		Title:     "Talk an app into being.",
		Subtitle:  "Kiln is experimental: a separate binary that mounts a chat panel on your running GoFastr app. The agent calls typed tools; the in-memory IR mutates; the schema migrates; the app re-renders, all in-process. Freeze the journal when done to emit the canonical entity files you commit.",
		AriaLabel: "Kiln",
		Media:     kDemo(),
		Actions: []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{Label: "Read the docs", Href: "/docs/kiln", Variant: ui.ButtonPrimary, Size: ui.ButtonSizeLarge}),
			experimentalPill(),
		},
		Footer: install,
	})
}

// kMessage is one turn in the demo chat: who spoke, what they said, and
// the typed tool an agent turn called.
func kMessage(who, body, tool string) render.HTML {
	head := []render.HTML{html.Strong(html.TextConfig{}, render.Text(who))}
	if tool != "" {
		head = append(head, ui.Tag(ui.TagConfig{Label: "tool: " + tool, Variant: ui.StatusInfo}))
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignStart, NoWrap: true},
		ui.Avatar(ui.AvatarConfig{Name: who, Size: ui.AvatarSm}),
		ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true},
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, head...),
			html.Paragraph(html.TextConfig{}, render.Text(body)),
		),
	)
}

func kDemo() render.HTML {
	// Left: the app under construction. An illustration, not a live
	// load, and the description says so.
	appCard := ui.Card(ui.CardConfig{
		Heading:      "Your app, being authored live",
		HeadingLevel: 2,
		Description:  "Illustration: your real app renders here as the agent edits it.",
		Action:       ui.Tag(ui.TagConfig{Label: "localhost:8765"}),
	})

	plan := ui.CodeBlock(ui.CodeBlockConfig{
		Filename: "Plan #4 · 3 ops",
		Lines: []render.HTML{
			ln(pn("+ "), fn_("add_entity"), render.Text("("), str_(`"posts"`), render.Text(")")),
			ln(pn("+ "), fn_("add_field"), render.Text("("), str_(`"posts"`), render.Text(", title)")),
			ln(pn("+ "), fn_("add_field"), render.Text("("), str_(`"posts"`), render.Text(", status)")),
		},
	})
	// Real OptimisticAction buttons: the framework's runtime fires the
	// POST, swaps the label to SuccessLabel on click, and rolls back if
	// the endpoint returns non-2xx. Endpoints are no-op handlers
	// registered in main.go.
	actions := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.OptimisticAction(ui.OptimisticActionConfig{
			Endpoint:     "/__site/kiln/approve",
			IdleLabel:    "approve",
			SuccessLabel: "applying…",
			Variant:      ui.ButtonPrimary,
		}),
		ui.OptimisticAction(ui.OptimisticActionConfig{
			Endpoint:     "/__site/kiln/reject",
			IdleLabel:    "reject",
			SuccessLabel: "rejected",
			Variant:      ui.ButtonGhost,
		}),
	)
	ask := ui.TextField(ui.TextFieldConfig{
		Name:        "ask",
		ID:          "kiln-demo-ask",
		Label:       "Ask the agent (demo)",
		LabelHidden: true,
		Placeholder: "Ask the agent…",
		Disabled:    true,
	})

	panel := ui.Card(ui.CardConfig{
		Header: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Justify: ui.JustifyBetween},
			ui.StatusPill(ui.StatusPillConfig{Label: "kiln", Tone: ui.StatusPillAccent, Dot: true}),
			ui.Muted(render.Text("session #a1b3")),
		),
		Footer: ask,
	},
		ui.Stack(ui.StackConfig{Gap: ui.GapLG},
			kMessage("you", "add a posts entity with title, body, status enum", ""),
			kMessage("claude-code", "Reading your existing schema. Three new tools required, no destructive changes.", "add_entity"),
			kMessage("you", "looks good, ship it", ""),
			kMessage("claude-code", "Proposing a plan. Approve below to apply.", "propose_plan"),
			plan,
			actions,
		),
	)

	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, appCard, panel)
}

func kTimeline() render.HTML {
	evt := func(t string, v ui.TimelineEventVariant, title, body string) ui.TimelineEvent {
		return ui.TimelineEvent{Title: title, Meta: t, Variant: v, Body: render.Text(body)}
	}
	return ui.Section(ui.SectionConfig{
		Eyebrow: "Anatomy of a session",
		Heading: "Seven events from prompt to commit",
		Compact: true,
	},
		ui.Timeline(ui.TimelineConfig{Events: []ui.TimelineEvent{
			evt("0s", ui.TimelineNeutral, "Agent connects", "kiln subscribes to its own SSE bus and spawns the configured CLI."),
			evt("3s", ui.TimelineInfo, "Agent calls world_get", "Reads the in-memory IR: current entities, fields, hooks, routes."),
			evt("8s", ui.TimelineInfo, "Agent calls add_entity", "Mutates the IR: posts(title, body, status). No DB write yet."),
			evt("12s", ui.TimelineInfo, "Agent calls propose_plan", "Lists destructive targets (none) and the three add_* operations."),
			evt("18s", ui.TimelineSuccess, "You click Approve", "Plan id is stamped onto the agent's retry call."),
			evt("19s", ui.TimelineNeutral, "Schema auto-migrates", "The plan applies and the schema auto-migrates in-process; the posts table is live."),
			evt("25s", ui.TimelineNeutral, "Journal freezable", "kiln freeze --dir build/ snapshots the world; graduate to Go via a gofastr.yml app spec."),
		}}),
	)
}

func kCaps() render.HTML {
	list := func(items ...string) render.HTML {
		lis := make([]render.HTML, len(items))
		for i, it := range items {
			lis[i] = html.ListItem(html.ListItemConfig{}, render.Text(it))
		}
		return html.UnorderedList(html.ListConfig{}, lis...)
	}
	can := ui.Card(ui.CardConfig{
		Heading: "What the agent can do",
		Action:  ui.StatusBadge(ui.StatusBadgeConfig{Label: "Allowed", Variant: ui.StatusSuccess, Dot: true}),
	}, list(
		"Add entities, fields, hooks, routes",
		"Migrate up + seed data",
		"Edit pages and screens (non-destructively)",
		"Inspect logs, run queries, browse docs",
	))
	cant := ui.Card(ui.CardConfig{
		Heading: "Without an approved plan",
		Action:  ui.StatusBadge(ui.StatusBadgeConfig{Label: "Blocked", Variant: ui.StatusDanger, Dot: true}),
	}, list(
		"Drop entities, fields, hooks, routes",
		"Migrate down",
		"Touch credentials, secrets, .env",
		"Spawn external processes you didn't allow",
	))
	return ui.Section(ui.SectionConfig{
		Eyebrow: "Plan-gated destructive ops",
		Heading: "The agent acts within explicit limits",
		Compact: true,
	},
		ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapLG}, can, cant),
	)
}

func kCli() render.HTML {
	return ui.Section(ui.SectionConfig{
		Eyebrow:     "Setup",
		Heading:     "Two binaries. Two commands of setup.",
		Description: "Install the kiln binary alongside the gofastr CLI. Pick the agent CLI you already use; kiln spawns it as a subprocess with KILN_URL injected.",
		Compact:     true,
	},
		ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapLG},
			ui.TerminalBlock(ui.TerminalBlockConfig{Label: "install"},
				render.Text("$ "+kInstallCmd+"\n"),
				ui.TerminalOK("→ installed kiln v"+siteVersion+"\n"),
			),
			ui.TerminalBlock(ui.TerminalBlockConfig{Label: "serve"},
				render.Text("$ kiln serve --agent claude-code\n"),
				ui.TerminalOut("→ panel floats on http://localhost:8765\n"),
				ui.TerminalOut("→ MCP server live at /mcp\n"),
				ui.TerminalOK("→ ready · waiting for the agent.\n"),
			),
		),
	)
}

// =============================================================================
// /philosophy
// =============================================================================

type PhilosophyScreen struct{}

func (s *PhilosophyScreen) ScreenTitle(ctx context.Context) string { return "Why GoFastr?" }
func (s *PhilosophyScreen) ScreenDescription(ctx context.Context) string {
	return "Why we built GoFastr for one developer to maintain a full-stack application with coding agents and run it on small hardware."
}
func (s *PhilosophyScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *PhilosophyScreen) Render() render.HTML { return phArticle }

func phTOC() render.HTML { return articleOutline(phArticle) }

const phEssay = `# Why GoFastr?

We built GoFastr because coding agents can now write more software than one person can afford to understand, verify, operate and maintain.

**[Get started → Build your first app](/get-started)**

We wanted one developer to have the productivity of a low-code platform and the convenience of a managed backend, while still owning an ordinary Go application. Whether you write every line yourself or work with an agent, you should be able to come back months later and understand how to change it.

## Progressive complexity

We wanted the complexity and cost of an application to grow in proportion to the capabilities it uses. The browser is a good example.

Two people visiting the same URL can see different controls depending on their permissions and the data available to them. A bundler can’t know at build time which controls either person will see. By the time the server has rendered the HTML, we know exactly what’s on the page.

GoFastr’s shared JavaScript core looks for markers in that HTML, loads the corresponding behavior modules and attaches them to the existing elements. As new HTML arrives, the core discovers new behaviors and reuses the modules it’s already loaded.

We call this **render-driven progressive hydration**, with runtime tree shaking and no separate frontend build.

Through the [Layout API](/docs/layouts), GoFastr knows which parts of the interface two screens share. On a live server, delta navigation sends only the regions that change. The sidebar on these docs, for instance, stays mounted as you move between articles.

[Explore hydration and navigation →](/docs/browser-runtime)

## Building applications

One thing we liked about managed backends was how little work it took to go from describing a record to having a working API. We wanted that built into the framework.

With a database configured, a single [entity declaration](/docs/entity-declarations) in Go gives you a database schema, automatic additive migrations, a REST API and OpenAPI documentation. The [entity screen builders](/docs/entityui) use that same definition to build forms, record views and lists with filters and pagination.

You define relationships, validation and access control on the entity. For example, if you declare that each record belongs to an individual user, the generated HTTP endpoints enforce that restriction. Enable the corresponding MCP tools and they use the same handlers, with the same restriction.

## Owning the software you build

You shouldn’t need the conversation that produced an application to understand how to change it.

GoFastr writes ordinary Go files into your project. You and your [coding agents](/docs/building-with-agents) can inspect the running application’s routes, configuration and logs with ` + "`gofastr dev`" + ` and check changes against the [framework’s contracts](/docs/contracts) with ` + "`gofastr verify`" + `.

If you need to change how a framework package works, [gofastr unmount](/docs/unmount) copies an eligible package into your project and rewrites the imports to use your copy. From then on, you’re responsible for maintaining it, including bringing over fixes from upstream.

## Running on small hardware

A personal application, an internal tool or a small business system might spend most of its life waiting for someone to use it. Its idle memory consumption matters, particularly when you want to run several applications on the same machine.

We wanted to be able to serve those apps from a spare computer, a Raspberry Pi or a small virtual machine. That’s a big part of why we chose Go. It gives us a small memory footprint, reasonable build times and a straightforward way to cross-compile on a laptop for the machine that will run the app.

With SQLite, the database, web interface, authentication and background jobs can all run in one process. You can [deploy a single executable](/docs/deploy) to a Linux server, including an [ARM machine on your local network](/docs/local-network).

## The trade-offs

Writing interfaces in Go means you can’t drop in most components built for JavaScript frameworks. You can [register your own JavaScript behavior](/docs/runtime-contract#registered-behaviours) for a component. That’s how the request counter in our hydration guide works. For a larger feature like an interactive map, you can [build a sandboxed UI plugin](/docs/plugin-platform#building-a-custom-ui-plugin). The plugin platform is experimental.

If most of your application runs in the browser, a dedicated frontend framework may be a better fit.

GoFastr also has a substantial API surface. Making those capabilities optional doesn’t automatically make them easy to discover. That’s one of the reasons the framework includes searchable documentation, application introspection and automated contract checks.`

var phArticle = articleBookmarks("philosophy", ui.Markdown(ui.MarkdownConfig{Source: phEssay, ID: "philosophy-essay"}))

// =============================================================================
// /404  (registered as the custom NotFound handler, see main.go)
// =============================================================================

type NotFoundScreen struct{}

func (s *NotFoundScreen) ScreenTitle(ctx context.Context) string       { return "404: Not found" }
func (s *NotFoundScreen) ScreenDescription(ctx context.Context) string { return "" }
func (s *NotFoundScreen) ScreenType() app.ScreenType                   { return app.ScreenPage }

// Render is the component.Component fallback (path unknown). The uihost
// calls RenderNotFound with the real path via the NotFoundRenderer
// interface, so this is only hit if that path changes.
func (s *NotFoundScreen) Render() render.HTML { return s.renderFor("/…") }

// RenderNotFound implements uihost.NotFoundRenderer, it receives the
// unmatched request path so the page echoes the real URL, not a canned
// placeholder.
func (s *NotFoundScreen) RenderNotFound(path string) render.HTML {
	if path == "" {
		path = "/…"
	}
	return s.renderFor(path)
}

// renderFor composes the 404: the kit's empty state names the miss and
// offers the way out, the requested path echoes back as inline code
// (render.Text escapes it, so a hostile URL can't inject markup), and a
// terminal block replays what the router tried.
func (s *NotFoundScreen) renderFor(path string) render.HTML {
	o := ui.TerminalOut
	miss := ui.TerminalErr
	ok := ui.TerminalOK

	suggest := func(href, text string) render.HTML {
		return ui.Link(ui.LinkConfig{Href: href, Text: text, Variant: ui.LinkAction})
	}

	head := ui.EmptyState(ui.EmptyStateConfig{
		Title:        "404 · Router didn't match.",
		Description:  "The requested path didn't map to any registered screen. Below: what the router tried, and a few places you might've meant.",
		HeadingLevel: 1,
		Action: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Justify: ui.JustifyCenter},
			ui.LinkButton(ui.LinkButtonConfig{Label: "Home", Href: "/"}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "All docs", Href: "/docs/", Variant: ui.ButtonSecondary}),
		),
	})

	requested := html.Paragraph(html.TextConfig{},
		render.Text("Requested: "), codeText(path),
		render.Text(". Press "), html.Kbd(html.TextConfig{}, render.Text("⌘K")), render.Text(" to search."),
	)

	trace := ui.TerminalBlock(ui.TerminalBlockConfig{Label: "router trace"},
		render.Text("$ router.Match\n"),
		o("→ trying  "+path+"\n"),
		miss("→ miss   no exact match\n"),
		o("→ trying  "+path+"/*\n"),
		miss("→ miss   no prefix subtree\n"),
		o("→ fallback handler:\n"),
		ok("→ 404 screen + suggestions\n"),
	)

	didYouMean := ui.Card(ui.CardConfig{Heading: "Did you mean", HeadingLevel: 2, Variant: ui.CardOutlined},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			suggest("/get-started", "Get started →"),
			suggest("/docs/", "All docs →"),
			suggest("/examples", "Examples →"),
			suggest("/", "Home →"),
		),
	)

	return ui.Container(ui.ContainerConfig{Pad: ui.ContainerPadPage},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL},
			head,
			requested,
			ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapLG}, ui.Stack(ui.StackConfig{}, trace), didYouMean),
		),
	)
}
