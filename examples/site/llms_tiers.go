// llms_tiers.go serves /llms.txt, /llms-full.txt, /docs/<slug>.md, and their static export.

package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/static"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func llmsSections() []uihost.LLMsTxtSection {
	sections := []uihost.LLMsTxtSection{{
		Title: "Full corpus",
		Links: []uihost.LLMsTxtLink{{
			Name:  "llms-full.txt",
			URL:   "/llms-full.txt",
			Notes: "every doc below concatenated into one markdown file",
		}},
	}}
	for _, it := range docIntents {
		links := make([]uihost.LLMsTxtLink, 0, len(it.Docs))
		for _, d := range it.Docs {
			links = append(links, uihost.LLMsTxtLink{
				Name:  d.Title,
				URL:   "/docs/" + d.Slug + ".md",
				Notes: d.Desc,
			})
		}
		sections = append(sections, uihost.LLMsTxtSection{Title: it.Title, Links: links})
	}
	sections = append(sections, uihost.LLMsTxtSection{
		Title: "Optional",
		Links: []uihost.LLMsTxtLink{{
			Name:  "Site pages",
			URL:   "/llm-pages.md",
			Notes: "markdown index of this site's screens (not the framework docs)",
		}},
	})
	return sections
}

func llmsFullText() string {
	topics, err := docs.List()
	if err != nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("# GoFastr: full documentation\n\n")
	b.WriteString("> All " + strconv.Itoa(len(topics)-1) + " embedded framework docs in one file. ")
	b.WriteString("The index tier is /llms.txt; each doc is also served alone at the /docs/<name>.md URL named before it.\n")
	served := map[string]bool{}
	for _, t := range topics {
		served[t.Name] = t.Name != "README"
	}
	for _, t := range topics {
		if t.Name == "README" {
			continue
		}
		body, err := docs.Get(t.Name)
		if err != nil {
			continue
		}
		b.WriteString("\n\n---\n\n<!-- /docs/" + t.Name + ".md -->\n\n")
		b.Write(rootRelativeLink.ReplaceAll(siblingLinksUnderDocs(repoRelativeLinksToGitHub(body), served), []byte("](${1}")))
	}
	return b.String()
}

var siblingDocLink = regexp.MustCompile(`\]\(([a-z0-9][a-z0-9-]*)\.md(#[^)\s]*)?\)`)

func siblingLinksUnderDocs(md []byte, served map[string]bool) []byte {
	return siblingDocLink.ReplaceAllFunc(md, func(m []byte) []byte {
		sub := siblingDocLink.FindSubmatch(m)
		if !served[string(sub[1])] {
			return m
		}
		return []byte("](docs/" + string(sub[1]) + ".md" + string(sub[2]) + ")")
	})
}

func registerDocMarkdownRoutes(r *router.Router) {
	topics, err := docs.List()
	if err != nil {
		return
	}
	for _, t := range topics {
		if t.Name == "README" {
			continue
		}
		name := t.Name
		r.Get("/docs/"+name+".md", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			body, err := docs.Get(name)
			if err != nil {
				http.NotFound(w, req)
				return
			}
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			w.Write(body)
		}))
	}
}

type llmsExport struct{ handler http.Handler }

func (*llmsExport) Name() string                      { return "site-llms-export" }
func (*llmsExport) Init(*framework.App) error         { return nil }
func (*llmsExport) ExportStart(context.Context) error { return nil }
func (*llmsExport) ExportPage(string, string) error   { return nil }

func (e *llmsExport) ExportFiles(ctx context.Context) (map[string][]byte, error) {
	files := map[string][]byte{}
	for _, p := range []string{"/llms.txt", "/llms-full.txt", "/.well-known/agent-card.json"} {
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		e.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			return nil, fmt.Errorf("site: GET %s answered %d", p, rec.Code)
		}
		files[p] = rec.Body.Bytes()
	}
	files["/llms.txt"] = rootRelativeLink.ReplaceAll(files["/llms.txt"], []byte("](${1}"))
	topics, err := docs.List()
	if err != nil {
		return nil, err
	}
	for _, t := range topics {
		if t.Name == "README" {
			continue
		}
		body, err := docs.Get(t.Name)
		if err != nil {
			return nil, err
		}
		files["/docs/"+t.Name+".md"] = exportedDocMarkdown(body)
	}
	return files, nil
}

// rootRelativeLink is the "](/" that opens a root-relative markdown link
// destination; a protocol-relative "](//" is left alone.
var rootRelativeLink = regexp.MustCompile(`\]\(/([^/])`)

// exportedDocMarkdown is a doc as the export writes it under docs/: its
// ../ links point at GitHub and its site links climb out of docs/, so
// they resolve under any --base.
func exportedDocMarkdown(md []byte) []byte {
	return rootRelativeLink.ReplaceAll(repoRelativeLinksToGitHub(md), []byte("](../${1}"))
}

// repoRelativeLink is a markdown link destination that climbs out of the
// docs directory: "](../" up to the closing parenthesis.
var repoRelativeLink = regexp.MustCompile(`\]\((\.\./[^)\s]*)\)`)

// repoRelativeLinksToGitHub points every ../ link in a doc at its GitHub
// page through siteDocHref, the same mapping the rendered /docs pages use.
func repoRelativeLinksToGitHub(md []byte) []byte {
	return repoRelativeLink.ReplaceAllFunc(md, func(m []byte) []byte {
		href := string(repoRelativeLink.FindSubmatch(m)[1])
		if to, ok := siteDocHref(href); ok {
			return []byte("](" + to + ")")
		}
		return m
	})
}

var _ static.Contributor = (*llmsExport)(nil)
