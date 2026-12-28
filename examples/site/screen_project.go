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

//go:embed pages/faq.md
var faqSource string

//go:embed pages/cookies.md
var cookiesSource string

//go:embed pages/built-with.md
var builtWithSource string

var builtWithBody = sync.OnceValue(func() render.HTML {
	return ui.Markdown(ui.MarkdownConfig{Source: builtWithSource, ID: "built-with"})
})

type projectPage struct {
	Path, File, Title, Desc string
	source                  func(file string) string
}

var projectPages = []projectPage{
	{"/changelog", "CHANGELOG.md", "Changelog", "Changes in each GoFastr release, including breaking changes and the upgrade step for each.", changelogSource},
	{"/roadmap", "ROADMAP.md", "Roadmap", "Features not built yet, work in progress, and what GoFastr needs before v1.0.", nil},
	{"/security", "SECURITY.md", "Security policy", "How to report a GoFastr security bug privately, what response to expect, and which versions get fixes.", nil},
	{"/contributing", "CONTRIBUTING.md", "Contributing", "How to build GoFastr from source, run its tests, and send a pull request.", nil},
	{"/license", "LICENSE", "License", "GoFastr is MIT licensed. Read the full license text and notices for included code.", licenseSource},
}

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

func changelogSource(file string) string {
	_, releases, ok := strings.Cut(mustProjectDoc(file), "\n## ")
	if !ok {
		panic("site: " + file + " has no release section")
	}
	return "# Changelog\n\nReleases before the current ten are in the [archive](changelog/).\n\n## " + releases
}

func licenseSource(file string) string {
	return "# License\n\n" + mustProjectDoc(file) +
		"\nCode GoFastr includes from other projects keeps its own license: see the [third-party notices](THIRD_PARTY_NOTICES.md).\n"
}

type sitePage struct {
	Path, Title, Desc string
	body              func() render.HTML
}

// newSitePage renders source's Markdown on the first view and keeps it.
func newSitePage(path, title, desc, id string, source func() string) *sitePage {
	return &sitePage{Path: path, Title: title, Desc: desc, body: sync.OnceValue(func() render.HTML {
		return render.HTML(siteLinksFrom(".", string(ui.Markdown(ui.MarkdownConfig{Source: source(), ID: id}))))
	})}
}

func newProjectDocScreen(p projectPage) *sitePage {
	src := mustProjectDoc
	if p.source != nil {
		src = p.source
	}
	return newSitePage(p.Path, p.Title, p.Desc, strings.TrimPrefix(p.Path, "/")+"-doc", func() string { return src(p.File) })
}

var sitePages = []*sitePage{
	newSitePage("/faq", "FAQ", "Answers to common questions about GoFastr, including production use, cost, databases, hosting, and upgrades.", "faq", func() string { return faqSource }),
	newSitePage("/cookies", "Cookies", "Every cookie gofastr.dev sets, what each one does, and how long it lasts. No analytics, ads or tracking.", "cookies", func() string { return cookiesSource }),
}

func (s *sitePage) ScreenTitle(context.Context) string       { return s.Title }
func (s *sitePage) ScreenDescription(context.Context) string { return s.Desc }
func (*sitePage) ScreenType() app.ScreenType                 { return app.ScreenPage }
func (s *sitePage) Render() render.HTML                      { return s.body() }
func (s *sitePage) TOC() render.HTML                         { return articleOutline(s.body()) }
