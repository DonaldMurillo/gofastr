package main

import (
	"context"
	_ "embed"
	"strings"
	"sync"

	gofastr "github.com/DonaldMurillo/gofastr"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// The project's own documents, rendered from the same files GitHub shows
// (gofastr.ProjectDocs), plus the site's own pages: the FAQ and the
// cookie list.

//go:embed pages/faq.md
var faqSource string

//go:embed pages/cookies.md
var cookiesSource string

// builtWithBody lists the apps running on GoFastr, on /examples.
//
//go:embed pages/built-with.md
var builtWithSource string

var (
	builtWithOnce sync.Once
	builtWithHTML render.HTML
)

func getBuiltWithBody() render.HTML {
	builtWithOnce.Do(func() {
		builtWithHTML = ui.Markdown(ui.MarkdownConfig{Source: builtWithSource, ID: "built-with"})
	})
	return builtWithHTML
}

// projectPage is one page that renders a project document.
type projectPage struct {
	Path, File, Title, Desc string
	// source turns the file into the page's Markdown; nil renders it whole.
	source func(file string) string
}

var projectPages = []projectPage{
	{Path: "/changelog", File: "CHANGELOG.md", Title: "Changelog",
		Desc:   "Changes in each GoFastr release, including breaking changes and the upgrade step for each.",
		source: changelogSource},
	{Path: "/roadmap", File: "ROADMAP.md", Title: "Roadmap",
		Desc: "Features not built yet, work in progress, and what GoFastr needs before v1.0."},
	{Path: "/security", File: "SECURITY.md", Title: "Security policy",
		Desc: "How to report a GoFastr security bug privately, what response to expect, and which versions get fixes."},
	{Path: "/contributing", File: "CONTRIBUTING.md", Title: "Contributing",
		Desc: "How to build GoFastr from source, run its tests, and send a pull request."},
	{Path: "/license", File: "LICENSE", Title: "License",
		Desc:   "GoFastr is MIT licensed. Read the full license text and notices for included code.",
		source: licenseSource},
}

// projectPagePath is the site page that renders the repo file file.
func projectPagePath(file string) (string, bool) {
	for _, p := range projectPages {
		if p.File == file {
			return p.Path, true
		}
	}
	return "", false
}

func mustProjectDoc(file string) string {
	b, err := gofastr.ProjectDocs.ReadFile(file)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// changelogSource drops the file's maintainer notes on how it is kept,
// starting the page at its first release section.
func changelogSource(file string) string {
	doc := mustProjectDoc(file)
	_, releases, ok := strings.Cut(doc, "\n## ")
	if !ok {
		panic("site: " + file + " has no release section")
	}
	return "# Changelog\n\nReleases before the current ten are in the [archive](changelog/).\n\n## " + releases
}

func licenseSource(file string) string {
	return "# License\n\n" + mustProjectDoc(file) +
		"\nCode GoFastr includes from other projects keeps its own license: see the [third-party notices](THIRD_PARTY_NOTICES.md).\n"
}

// ProjectDocScreen renders one project document from the repo root.
type ProjectDocScreen struct {
	Page projectPage
	body func() render.HTML
}

func newProjectDocScreen(p projectPage) *ProjectDocScreen {
	src := mustProjectDoc
	if p.source != nil {
		src = p.source
	}
	return &ProjectDocScreen{Page: p, body: projectBody(strings.TrimPrefix(p.Path, "/")+"-doc", func() string { return src(p.File) })}
}

// projectBody renders source's Markdown on the first call and keeps it.
func projectBody(id string, source func() string) func() render.HTML {
	return sync.OnceValue(func() render.HTML {
		return render.HTML(siteLinksFrom(".", string(ui.Markdown(ui.MarkdownConfig{Source: source(), ID: id}))))
	})
}

func (s *ProjectDocScreen) ScreenTitle(context.Context) string       { return s.Page.Title }
func (s *ProjectDocScreen) ScreenDescription(context.Context) string { return s.Page.Desc }
func (s *ProjectDocScreen) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *ProjectDocScreen) Render() render.HTML                      { return s.body() }
func (s *ProjectDocScreen) TOC() render.HTML                         { return articleOutline(s.body()) }

// sitePage is one page written for the site itself, from a file in pages/.
type sitePage struct {
	Path, Title, Desc string
	body              func() render.HTML
}

func newSitePage(path, title, desc, source string) *sitePage {
	return &sitePage{Path: path, Title: title, Desc: desc, body: projectBody(strings.TrimPrefix(path, "/"), func() string { return source })}
}

// sitePages answers what visitors ask before trying GoFastr, and lists
// what the site stores in their browser.
var sitePages = []*sitePage{
	newSitePage("/faq", "FAQ",
		"Answers to common questions about GoFastr, including production use, cost, databases, hosting, and upgrades.", faqSource),
	newSitePage("/cookies", "Cookies",
		"Every cookie gofastr.dev sets, what each one does, and how long it lasts. No analytics, ads or tracking.", cookiesSource),
}

func (s *sitePage) ScreenTitle(context.Context) string       { return s.Title }
func (s *sitePage) ScreenDescription(context.Context) string { return s.Desc }
func (s *sitePage) ScreenType() app.ScreenType               { return app.ScreenPage }
func (s *sitePage) Render() render.HTML                      { return s.body() }
func (s *sitePage) TOC() render.HTML                         { return articleOutline(s.body()) }
