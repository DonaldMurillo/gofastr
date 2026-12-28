package main

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/lazyre"
	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

func codeText(s string) render.HTML { return ui.InlineCode(s) }
func cardCopy(s string) string      { return strings.ReplaceAll(s, " — ", ": ") }
func tagAccent(l string) render.HTML {
	return ui.StatusPill(ui.StatusPillConfig{Label: l, Tone: ui.StatusPillAccent, Dot: true})
}
func experimentalPill() render.HTML {
	return ui.StatusPill(ui.StatusPillConfig{Label: "Experimental", Dot: true})
}
func pageBody(c ...render.HTML) render.HTML { return ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, c...) }

func textList(items ...string) render.HTML {
	lis := make([]render.HTML, len(items))
	for i, it := range items {
		lis[i] = html.ListItem(html.ListItemConfig{}, render.Text(it))
	}
	return html.UnorderedList(html.ListConfig{}, lis...)
}

type GetStartedScreen struct{}

func (*GetStartedScreen) ScreenTitle(context.Context) string {
	return mustDocEntry("get-started").Title
}
func (*GetStartedScreen) ScreenDescription(context.Context) string {
	return mustDocEntry("get-started").Desc
}
func (*GetStartedScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (*GetStartedScreen) Render() render.HTML {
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

var (
	gsDoc  = parseGetStarted(mustDoc("get-started"))
	gsPath = func() []ui.TOCItem {
		items := make([]ui.TOCItem, len(gsDoc.Steps))
		for i, step := range gsDoc.Steps {
			items[i] = step.TOCItem
		}
		return items
	}()
)

func mustDoc(name string) string {
	body, err := docs.Get(name)
	if err != nil {
		panic(err)
	}
	return string(body)
}

func flushGetStartedSection(doc *gsTutorial, heading string, body []string) {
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
}

func parseGetStarted(source string) gsTutorial {
	var doc gsTutorial
	var heading string
	var body []string
	fenced := false
	for line := range strings.SplitSeq(source, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		switch {
		case !fenced && doc.Title == "" && heading == "" && strings.HasPrefix(line, "# "):
			doc.Title = strings.TrimPrefix(line, "# ")
		case !fenced && strings.HasPrefix(line, "## "):
			flushGetStartedSection(&doc, heading, body)
			heading, body = strings.TrimSpace(strings.TrimPrefix(line, "## ")), nil
		default:
			body = append(body, line)
		}
	}
	flushGetStartedSection(&doc, heading, body)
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

func gsFenceInfo(body string) string {
	lines := strings.Split(body, "\n")
	fenced := false
	for i, line := range lines {
		if !strings.HasPrefix(line, "```") {
			continue
		}
		fenced = !fenced
		if !fenced {
			continue
		}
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
			ID: step.ID, Heading: step.Label, Compact: true, ExtraAttrs: html.Attrs{"tabindex": "-1"},
		}, gsMarkdown(step.Body))
	}
	return ui.Stack(ui.StackConfig{ID: "gs-steps", Gap: ui.Gap2XL}, steps...)
}

var gsNextItem = lazyre.Pattern{Expr: `^- \[([^\]]+)\]\(([^)\s]+)\):\s*(.+)$`}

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
		cards = append(cards, ui.Card(ui.CardConfig{Href: href, Heading: m[1], Description: strings.ToUpper(desc[:1]) + desc[1:], Variant: ui.CardOutlined}))
	}
	content := gsMarkdown(gsDoc.Next)
	if cards != nil {
		content = ui.Grid(ui.GridConfig{Min: "16rem"}, cards...)
	}
	return ui.Section(ui.SectionConfig{ID: "next", Heading: gsNextHeading, Compact: true}, content)
}

// /docs/

type ConceptsIndexScreen struct{}

func (*ConceptsIndexScreen) ScreenTitle(context.Context) string { return "Docs" }
func (*ConceptsIndexScreen) ScreenDescription(context.Context) string {
	return "Every feature, grouped by what you're trying to do, not alphabetically."
}
func (*ConceptsIndexScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (*ConceptsIndexScreen) Render() render.HTML        { return pageBody(cxHero(), cxBody()) }

type DocsIndexRail struct{}

func (*DocsIndexRail) Render() render.HTML {
	items := make([]ui.RailItem, len(docIntents), len(docIntents)+1)
	for i, it := range docIntents {
		items[i] = ui.RailItem{Eyebrow: it.Num, Text: it.Title, Anchor: it.Slug, Count: len(it.Docs)}
	}
	items = append(items, ui.RailItem{Eyebrow: "∑", Text: "A–Z", Anchor: "all-az", Count: docCount()})
	return outlineSheet(ui.AnchoredRail(ui.AnchoredRailConfig{Label: "On this page", Items: items, ObserveSelector: "#docs-sections"}))
}

func cxHero() render.HTML {
	return ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		ui.Hero(ui.HeroConfig{Eyebrow: "Docs · " + versionLabel(), Title: "All docs", Subtitle: "Browse by topic or jump to the alphabetical index.", AriaLabel: "Docs"}),
		html.Paragraph(html.TextConfig{}, ui.Muted(render.Text(fmt.Sprintf("%d docs · %d topics", docCount(), len(docIntents))))),
	)
}

func cxBody() render.HTML {
	sections := make([]render.HTML, 0, len(docIntents)+1)
	for _, it := range docIntents {
		sections = append(sections, intentSection(it))
	}
	return ui.Stack(ui.StackConfig{ID: "docs-sections", Gap: ui.Gap2XL}, append(sections, allDocsSection())...)
}

func intentSection(it docIntent) render.HTML {
	cards := make([]render.HTML, len(it.Docs))
	for i, d := range it.Docs {
		var bookmark string
		if d.Slug == "browser-runtime" {
			bookmark = "browser"
		}
		cards[i] = ui.Card(ui.CardConfig{ID: bookmark, Href: docPagePath(d.Slug), Heading: d.Title, Description: cardCopy(d.Desc), Variant: ui.CardOutlined})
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
		ID: it.Slug, Eyebrow: fmt.Sprintf("%s · %d docs", it.Num, len(it.Docs)),
		Heading: it.Title, Description: cardCopy(it.Lede), Compact: true,
	}, ui.Grid(ui.GridConfig{Min: "14rem", Gap: ui.GapMD}, cards...), ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, path...))
}

// /examples

type ExamplesScreen struct{}

func (*ExamplesScreen) ScreenTitle(context.Context) string { return "Examples" }
func (*ExamplesScreen) ScreenDescription(context.Context) string {
	return fmt.Sprintf("%d reference apps. Each runs in one command.", len(exRowItems()))
}
func (*ExamplesScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (*ExamplesScreen) Render() render.HTML {
	return pageBody(exHero(), ui.Stack(ui.StackConfig{Gap: ui.Gap2XL}, exRowItems()...), builtWithBody())
}

func exHero() render.HTML {
	return ui.Hero(ui.HeroConfig{
		Eyebrow: fmt.Sprintf("Examples · %d apps", len(exRowItems())),
		Title:   fmt.Sprintf("%d reference apps. Each runs in one command.", len(exRowItems())),
		Lede: render.Join(
			render.Text("Each app’s full source is under "), ui.InlineCode("examples/"),
			render.Text(" in the repo. Run it with "), ui.InlineCode("gofastr dev"),
			render.Text(" for rebuild-on-save, livereload, and the dev MCP tools; plain "), ui.InlineCode("go run ."),
			render.Text(" works too. Before pushing, run "), ui.InlineCode("gofastr verify"), render.Text(" in the app directory to check tests, permissions and public pages."),
		),
		AriaLabel: "Examples",
	})
}

var exampleLoC = map[string]int{"site": 25500}

func locBadge(slug, suffix string) string { return fmt.Sprintf("~%d LoC%s", exampleLoC[slug], suffix) }

func exRowItems() []render.HTML {
	return []render.HTML{
		exRow("01", "examples/meridian", "Meridian: SaaS console", "flagship", "seeded + hand-evolved",
			"A billing & revenue console (customers, subscriptions, invoices, MRR + charts) plus its marketing site, auth, RBAC, and an admin back-office, seeded from one gofastr.yml and hand-evolved since, with writable screens (add/edit/delete).",
			[]string{"One app spec seeded marketing + app + auth + admin", "Server-rendered DataTable / charts / forms, island RPCs", "Writable CRUD + RBAC, with a generated end-to-end test suite"},
			"cd examples/meridian && gofastr dev",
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

func exRow(num, path, title, tag, loc, desc string, points []string, cmd string, code render.HTML) render.HTML {
	body := ui.Stack(ui.StackConfig{Gap: ui.GapMD, TrimMargins: true},
		ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, tagAccent(tag), ui.Muted(render.Text(loc))),
		html.Paragraph(html.TextConfig{}, render.Text(desc)),
		textList(points...),
		ui.CodeBlock(ui.CodeBlockConfig{Filename: "run", Code: cmd, Language: "shell", ShowCopy: true}),
		ui.Link(ui.LinkConfig{Href: repoTreeURL + path, Text: "View source ↗", ExtraAttrs: html.Attrs{"rel": "external"}}),
	)
	return ui.Section(ui.SectionConfig{ID: strings.TrimPrefix(path, "examples/"), Eyebrow: num + " · " + path, Heading: title, Compact: true},
		ui.Grid(ui.GridConfig{Min: "22rem", Gap: ui.GapXL}, body, ui.Stack(ui.StackConfig{}, code)))
}

// /kiln

type KilnScreen struct{}

func (*KilnScreen) ScreenTitle(context.Context) string { return "Kiln" }
func (*KilnScreen) ScreenDescription(context.Context) string {
	return "Build a GoFastr app live by chatting with an agent."
}
func (*KilnScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (*KilnScreen) Render() render.HTML {
	return ui.Container(ui.ContainerConfig{Width: ui.ContainerWide, Pad: ui.ContainerPadPage},
		pageBody(kHero(), kTimeline(), kCaps(), kCli()))
}

const kInstallCmd = "go install github.com/DonaldMurillo/gofastr/cmd/kiln@latest"

func kHero() render.HTML {
	return ui.Hero(ui.HeroConfig{
		Eyebrow: "kiln: agent build mode", Title: "Talk an app into being.", AriaLabel: "Kiln", Media: kDemo(),
		Subtitle: "Kiln is experimental: a separate binary that mounts a chat panel on your running GoFastr app. The agent calls typed tools; the in-memory IR mutates; the schema migrates; the app re-renders, all in-process. Freeze the journal when done to emit gofastr.yml and world.json, then generate owned Go when you graduate.",
		Actions: []render.HTML{
			ui.LinkButton(ui.LinkButtonConfig{Label: "Read the docs", Href: "/docs/kiln", Variant: ui.ButtonPrimary, Size: ui.ButtonSizeLarge}),
			experimentalPill(),
		},
		Footer: ui.CodeBlock(ui.CodeBlockConfig{Code: kInstallCmd, Filename: "install", Language: "shell", ShowCopy: true, Wrap: true}),
	})
}

func kMessage(who, body, tool string) render.HTML {
	head := []render.HTML{html.Strong(html.TextConfig{}, render.Text(who))}
	if tool != "" {
		head = append(head, ui.Tag(ui.TagConfig{Label: "tool: " + tool, Variant: ui.StatusInfo}))
	}
	return ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Align: ui.AlignStart, NoWrap: true},
		ui.Avatar(ui.AvatarConfig{Name: who, Size: ui.AvatarSm}),
		ui.Stack(ui.StackConfig{Gap: ui.GapXS, TrimMargins: true}, ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM}, head...), html.Paragraph(html.TextConfig{}, render.Text(body))),
	)
}

func kDemo() render.HTML {
	appCard := ui.Card(ui.CardConfig{
		Heading: "Your app, being authored live", HeadingLevel: 2,
		Description: "Illustration: your real app renders here as the agent edits it.", Action: ui.Tag(ui.TagConfig{Label: "localhost:8765"}),
	})
	plan := ui.CodeBlock(ui.CodeBlockConfig{
		Filename: "Plan #4 · 1 destructive op",
		Lines:    []render.HTML{ln(pn("- "), fn_("delete_entity"), render.Text("("), str_(`"notes"`), render.Text(")"))},
	})
	actions := ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
		ui.OptimisticAction(ui.OptimisticActionConfig{Endpoint: "/__site/kiln/approve", IdleLabel: "approve", SuccessLabel: "applying…", Variant: ui.ButtonPrimary}),
		ui.OptimisticAction(ui.OptimisticActionConfig{Endpoint: "/__site/kiln/reject", IdleLabel: "reject", SuccessLabel: "rejected", Variant: ui.ButtonGhost}),
	)
	panel := ui.Card(ui.CardConfig{
		Header: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Justify: ui.JustifyBetween}, tagAccent("kiln"), ui.Muted(render.Text("session #a1b3"))),
		Footer: ui.TextField(ui.TextFieldConfig{Name: "ask", ID: "kiln-demo-ask", Label: "Ask the agent (demo)", LabelHidden: true, Placeholder: "Ask the agent…", Disabled: true}),
	}, ui.Stack(ui.StackConfig{Gap: ui.GapLG},
		kMessage("you", "add a posts entity with title, body, status enum, and drop the old notes table", ""),
		kMessage("claude-code", "Added posts(title, body, status) directly—additive changes need no plan.", "add_entity"),
		kMessage("claude-code", "Dropping notes is destructive, so Kiln requires an approved plan. Approve below to apply.", "propose_plan"),
		plan, actions,
	))
	return ui.Stack(ui.StackConfig{Gap: ui.GapMD}, appCard, panel)
}

func kTimeline() render.HTML {
	evt := func(t string, v ui.TimelineEventVariant, title, body string) ui.TimelineEvent {
		return ui.TimelineEvent{Title: title, Meta: t, Variant: v, Body: render.Text(body)}
	}
	return ui.Section(ui.SectionConfig{Eyebrow: "Anatomy of a session", Heading: "Seven events from prompt to commit", Compact: true},
		ui.Timeline(ui.TimelineConfig{Events: []ui.TimelineEvent{
			evt("0s", ui.TimelineNeutral, "Agent connects", "kiln subscribes to its own SSE bus and spawns the configured CLI."),
			evt("3s", ui.TimelineInfo, "Agent calls world_get", "Reads the in-memory IR: current entities, fields, hooks, routes."),
			evt("8s", ui.TimelineInfo, "Agent calls add_entity", "Adds posts(title, body, status) to the IR and migrates up; additive ops need no plan."),
			evt("12s", ui.TimelineInfo, "Agent calls propose_plan", "Lists destructive targets (delete_entity \"notes\"), which Kiln blocks until approved."),
			evt("18s", ui.TimelineSuccess, "You click Approve", "Plan id is stamped onto the agent's retry call."),
			evt("19s", ui.TimelineNeutral, "Plan applies in-process", "The approved destructive change runs and the live app re-renders."),
			evt("25s", ui.TimelineNeutral, "Journal freezable", "kiln freeze --dir build/ writes gofastr.yml and world.json; graduate to owned Go with gofastr generate app."),
		}}))
}

func kCaps() render.HTML {
	can := ui.Card(ui.CardConfig{Heading: "What the agent can do", Action: ui.StatusBadge(ui.StatusBadgeConfig{Label: "Allowed", Variant: ui.StatusSuccess, Dot: true})},
		textList("Add entities, fields, hooks, routes", "Migrate up + seed data", "Edit pages and screens (non-destructively)", "Inspect logs, run queries, browse docs"))
	cant := ui.Card(ui.CardConfig{Heading: "Without an approved plan", Action: ui.StatusBadge(ui.StatusBadgeConfig{Label: "Blocked", Variant: ui.StatusDanger, Dot: true})},
		textList("Delete entities, fields, pages, hooks, or routes", "Update an existing entity schema destructively", "Read raw secrets from world_get (values are masked)", "Replay an already-used plan id (plans are single-use)"))
	return ui.Section(ui.SectionConfig{
		Eyebrow: "Plan-gated destructive ops", Heading: "The agent acts within explicit IR limits", Compact: true,
		Description: "Kiln plans gate destructive authoring tools and redact secrets in world_get. Kiln is a local dev tool bound to loopback—not an OS sandbox for the spawned agent CLI.",
	}, ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapLG}, can, cant))
}

func kCli() render.HTML {
	return ui.Section(ui.SectionConfig{
		Eyebrow: "Setup", Heading: "Two binaries. Two commands of setup.", Compact: true,
		Description: "Install the kiln binary alongside the gofastr CLI. Pick the agent CLI you already use; kiln spawns it as a subprocess with KILN_URL injected.",
	}, ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapLG},
		ui.TerminalBlock(ui.TerminalBlockConfig{Label: "install"}, render.Text("$ "+kInstallCmd+"\n"), ui.TerminalOK("→ installed kiln v"+siteVersion+"\n")),
		ui.TerminalBlock(ui.TerminalBlockConfig{Label: "serve"},
			render.Text("$ kiln serve --agent claude-code\n"),
			ui.TerminalOut("→ panel floats on http://localhost:8765\n"),
			ui.TerminalOut("→ MCP server live at /mcp\n"),
			ui.TerminalOK("→ ready · waiting for the agent.\n"),
		),
	))
}

// /philosophy

type PhilosophyScreen struct{}

func (*PhilosophyScreen) ScreenTitle(context.Context) string { return mustDocEntry("philosophy").Title }
func (*PhilosophyScreen) ScreenDescription(context.Context) string {
	return mustDocEntry("philosophy").Desc
}
func (*PhilosophyScreen) ScreenType() app.ScreenType { return app.ScreenPage }
func (*PhilosophyScreen) Render() render.HTML        { return phArticle() }

func phTOC() render.HTML { return articleOutline(phArticle()) }

var phArticle = sync.OnceValue(func() render.HTML {
	return articleBookmarks("philosophy", render.HTML(siteDocLinks(string(
		ui.Markdown(ui.MarkdownConfig{Source: mustDoc("philosophy"), ID: "philosophy-essay"})))))
})

// /404

type NotFoundScreen struct{}

func (*NotFoundScreen) ScreenTitle(context.Context) string       { return "404: Not found" }
func (*NotFoundScreen) ScreenDescription(context.Context) string { return "" }
func (*NotFoundScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *NotFoundScreen) Render() render.HTML                    { return s.renderFor("/…") }

func (s *NotFoundScreen) RenderNotFound(path string) render.HTML {
	if path == "" {
		path = "/…"
	}
	return s.renderFor(path)
}

func (*NotFoundScreen) renderFor(path string) render.HTML {
	head := ui.EmptyState(ui.EmptyStateConfig{
		Title: "404 · Router didn't match.", HeadingLevel: 1,
		Description: "The requested path didn't map to any registered screen. Below: what the router tried, and a few places you might've meant.",
		Action: ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM, Justify: ui.JustifyCenter},
			ui.LinkButton(ui.LinkButtonConfig{Label: "Home", Href: "/"}),
			ui.LinkButton(ui.LinkButtonConfig{Label: "All docs", Href: "/docs/", Variant: ui.ButtonSecondary}),
		),
	})
	requested := html.Paragraph(html.TextConfig{}, render.Text("Requested: "), codeText(path), render.Text(". Press "), html.Kbd(html.TextConfig{}, render.Text("⌘K")), render.Text(" to search."))
	trace := ui.TerminalBlock(ui.TerminalBlockConfig{Label: "router trace"},
		render.Text("$ router.Match\n"),
		ui.TerminalOut("→ trying  "+path+"\n"), ui.TerminalErr("→ miss   no exact match\n"),
		ui.TerminalOut("→ trying  "+path+"/*\n"), ui.TerminalErr("→ miss   no prefix subtree\n"),
		ui.TerminalOut("→ fallback handler:\n"), ui.TerminalOK("→ 404 screen + suggestions\n"),
	)
	didYouMean := ui.Card(ui.CardConfig{Heading: "Did you mean", HeadingLevel: 2, Variant: ui.CardOutlined},
		ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			tourLink("Get started →", "/get-started"),
			tourLink("All docs →", "/docs/"),
			tourLink("Examples →", "/examples"),
			tourLink("Home →", "/"),
		))
	return ui.Container(ui.ContainerConfig{Pad: ui.ContainerPadPage},
		ui.Stack(ui.StackConfig{Gap: ui.GapXL}, head, requested, ui.Grid(ui.GridConfig{Min: "20rem", Gap: ui.GapLG}, ui.Stack(ui.StackConfig{}, trace), didYouMean)))
}
