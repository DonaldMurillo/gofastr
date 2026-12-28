package main

// =============================================================================
// The pages share helpers from screen_home.go (container) and from
// code_block.go (codeBlock, kw, fn_, str_, pn, ty, com).
// =============================================================================

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/lazyre"
)

func codeText(s string) render.HTML { return ui.InlineCode(s) }

func cardCopy(s string) string { return strings.ReplaceAll(s, " — ", ": ") }

func tagAccent(label string) render.HTML {
	return ui.StatusPill(ui.StatusPillConfig{Label: label, Tone: ui.StatusPillAccent, Dot: true})
}

func experimentalPill() render.HTML {
	return ui.StatusPill(ui.StatusPillConfig{Label: "Experimental", Dot: true})
}

func pageBody(children ...render.HTML) render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, children...)
}

type GetStartedScreen struct{}

func (s *GetStartedScreen) ScreenTitle(ctx context.Context) string {
	return mustDocEntry("get-started").Title
}
func (s *GetStartedScreen) ScreenDescription(ctx context.Context) string {
	return mustDocEntry("get-started").Desc
}
func (s *GetStartedScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *GetStartedScreen) Render() render.HTML {
	return pageBody(gsHero(), articleBookmarks("get-started", gsBody()), gsNext())
}

type gsTutorial struct {
	Title string
	Intro []string
	Steps []gsStep
	Next  string
}

type gsStep struct {
	ui.TOCItem
	Body string
}

const gsNextHeading = "Where next"

var gsDoc = parseGetStarted(mustDoc("get-started"))

var gsPath = func() []ui.TOCItem {
	items := make([]ui.TOCItem, len(gsDoc.Steps))
	for i, step := range gsDoc.Steps {
		items[i] = step.TOCItem
	}
	return items
}()

func mustDoc(name string) string {
	body, err := docs.Get(name)
	if err != nil {
		panic(err)
	}
	return string(body)
}

func parseGetStarted(source string) gsTutorial {
	var doc gsTutorial
	var heading string
	var body []string
	flush := func() {
		text := strings.TrimSpace(strings.Join(body, "\n"))
		switch heading {
		case "":
			for para := range strings.SplitSeq(text, "\n\n") {
				if para = strings.TrimSpace(para); para != "" {
					doc.Intro = append(doc.Intro, para)
				}
			}
		case gsNextHeading:
			doc.Next = text
		default:
			doc.Steps = append(doc.Steps, gsStep{TOCItem: ui.TOCItem{ID: gsStepID(heading), Label: heading}, Body: text})
		}
		body = nil
	}
	fenced := false
	for line := range strings.SplitSeq(source, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		switch {
		case !fenced && doc.Title == "" && heading == "" && strings.HasPrefix(line, "# "):
			doc.Title = strings.TrimPrefix(line, "# ")
		case !fenced && strings.HasPrefix(line, "## "):
			flush()
			heading = strings.TrimSpace(strings.TrimPrefix(line, "## "))
		default:
			body = append(body, line)
		}
	}
	flush()
	return doc
}

func gsStepID(heading string) string {
	if i := strings.Index(heading, " ("); i > 0 {
		heading = heading[:i]
	}
	var id strings.Builder
	dash := false
	for _, r := range strings.ToLower(heading) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			if dash && id.Len() > 0 {
				id.WriteByte('-')
			}
			dash = false
			id.WriteRune(r)
		case r == ' ', r == '-':
			dash = true
		}
	}
	return id.String()
}

// gsFenceInfo turns the tutorial's fence info strings, which name the
// file after the language (```go screens.go, ```shell terminal), into the
// options ui.Markdown frames a block with: the name as its title, line
// numbers for Go, soft wrapping for commands.
func gsFenceInfo(body string) string {
	lines := strings.Split(body, "\n")
	fenced := false
	for i, line := range lines {
		if !strings.HasPrefix(line, "```") {
			continue
		}
		if fenced {
			fenced = false
			continue
		}
		fenced = true
		info := markdown.ParseFenceInfo(strings.TrimPrefix(line, "```"))
		if info.Meta == "" || strings.Contains(info.Meta, "=") {
			continue
		}
		option := "showLineNumbers"
		if info.Lang == "shell" {
			option = "wrap"
		}
		lines[i] = "```" + info.Lang + " title=" + info.Meta + " " + option
	}
	return strings.Join(lines, "\n")
}

// gsMarkdown renders tutorial markdown with the site's links.
func gsMarkdown(source string) render.HTML {
	return render.HTML(siteDocLinks(string(ui.Markdown(ui.MarkdownConfig{Source: gsFenceInfo(source)}))))
}

func gsHero() render.HTML {
	hero := ui.HeroConfig{Title: gsDoc.Title}
	if len(gsDoc.Intro) > 0 {
		hero.Subtitle = gsDoc.Intro[0]
	}
	if len(gsDoc.Intro) > 1 {
		hero.Footer = render.HTML(siteDocLinks(string(markdown.RenderHTML(strings.Join(gsDoc.Intro[1:], "\n\n")))))
	}
	return ui.Hero(hero)
}

func gsBody() render.HTML {
	steps := make([]render.HTML, len(gsDoc.Steps))
	for i, step := range gsDoc.Steps {
		steps[i] = ui.Section(ui.SectionConfig{
			ID:         step.ID,
			Heading:    step.Label,
			Compact:    true,
			ExtraAttrs: html.Attrs{"tabindex": "-1"},
		}, gsMarkdown(step.Body))
	}
	return ui.Stack(ui.StackConfig{ID: "gs-steps", Gap: ui.Gap2XL}, steps...)
}

// gsNextItem is one Where next entry: "- [Title](doc.md): what it covers."
var gsNextItem = lazyre.Pattern{Expr: `^- \[([^\]]+)\]\(([^)\s]+)\):\s*(.+)$`}

// gsNext renders the Where next list as cards, or as prose when a line
// is not a card entry.
func gsNext() render.HTML {
	var cards []render.HTML
	for line := range strings.SplitSeq(gsDoc.Next, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := gsNextItem.FindStringSubmatch(line)
		if m == nil {
			cards = nil
			break
		}
		href := m[2]
		if to, ok := siteDocHref(href); ok {
			href = to
		}
		desc := strings.ReplaceAll(m[3], "`", "")
		cards = append(cards, ui.Card(ui.CardConfig{
			Href:        href,
			Heading:     m[1],
			Description: strings.ToUpper(desc[:1]) + desc[1:],
			Variant:     ui.CardOutlined,
		}))
	}
	content := gsMarkdown(gsDoc.Next)
	if cards != nil {
		content = ui.Grid(ui.GridConfig{Min: "16rem"}, cards...)
	}
	return ui.Section(ui.SectionConfig{ID: "next", Heading: gsNextHeading, Compact: true}, content)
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
			Href:        docPagePath(d.Slug),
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
	return pageBody(exHero(), exRows(), getBuiltWithBody())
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
	"site": 29000,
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
		Source:  repoTreeURL + path,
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
		Code:     kInstallCmd,
		Filename: "install",
		Language: "shell",
		ShowCopy: true,
		Wrap:     true,
	})
	return ui.Hero(ui.HeroConfig{
		Eyebrow:   "kiln: agent build mode",
		Title:     "Talk an app into being.",
		Subtitle:  "Kiln is experimental: a separate binary that mounts a chat panel on your running GoFastr app. The agent calls typed tools; the in-memory IR mutates; the schema migrates; the app re-renders, all in-process. Freeze the journal when done to emit gofastr.yml and world.json, then generate owned Go when you graduate.",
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
		Filename: "Plan #4 · 1 destructive op",
		Lines: []render.HTML{
			ln(pn("- "), fn_("delete_entity"), render.Text("("), str_(`"notes"`), render.Text(")")),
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
			kMessage("you", "add a posts entity with title, body, status enum, and drop the old notes table", ""),
			kMessage("claude-code", "Added posts(title, body, status) directly—additive changes need no plan.", "add_entity"),
			kMessage("claude-code", "Dropping notes is destructive, so Kiln requires an approved plan. Approve below to apply.", "propose_plan"),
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
			evt("8s", ui.TimelineInfo, "Agent calls add_entity", "Adds posts(title, body, status) to the IR and migrates up; additive ops need no plan."),
			evt("12s", ui.TimelineInfo, "Agent calls propose_plan", "Lists destructive targets (delete_entity \"notes\"), which Kiln blocks until approved."),
			evt("18s", ui.TimelineSuccess, "You click Approve", "Plan id is stamped onto the agent's retry call."),
			evt("19s", ui.TimelineNeutral, "Plan applies in-process", "The approved destructive change runs and the live app re-renders."),
			evt("25s", ui.TimelineNeutral, "Journal freezable", "kiln freeze --dir build/ writes gofastr.yml and world.json; graduate to owned Go with gofastr generate app."),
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
		"Delete entities, fields, pages, hooks, or routes",
		"Update an existing entity schema destructively",
		"Read raw secrets from world_get (values are masked)",
		"Replay an already-used plan id (plans are single-use)",
	))
	return ui.Section(ui.SectionConfig{
		Eyebrow:     "Plan-gated destructive ops",
		Heading:     "The agent acts within explicit IR limits",
		Description: "Kiln plans gate destructive authoring tools and redact secrets in world_get. Kiln is a local dev tool bound to loopback—not an OS sandbox for the spawned agent CLI.",
		Compact:     true,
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

// PhilosophyScreen renders framework/docs/content/philosophy.md, the
// essay `gofastr docs` and /docs/philosophy.md serve.
type PhilosophyScreen struct{}

func (s *PhilosophyScreen) ScreenTitle(ctx context.Context) string {
	return mustDocEntry("philosophy").Title
}
func (s *PhilosophyScreen) ScreenDescription(ctx context.Context) string {
	return mustDocEntry("philosophy").Desc
}
func (s *PhilosophyScreen) ScreenType() app.ScreenType { return app.ScreenPage }

func (s *PhilosophyScreen) Render() render.HTML { return getPhArticle() }

func phTOC() render.HTML { return articleOutline(getPhArticle()) }

var (
	phArticleOnce sync.Once
	phArticleVal  render.HTML
)

func getPhArticle() render.HTML {
	phArticleOnce.Do(func() {
		phArticleVal = articleBookmarks("philosophy", render.HTML(siteDocLinks(string(
			ui.Markdown(ui.MarkdownConfig{Source: mustDoc("philosophy"), ID: "philosophy-essay"})))))
	})
	return phArticleVal
}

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
