// llms_tiers.go serves /llms.txt, /llms-full.txt, /docs/<slug>.md, and their static export.

package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/docs"
	"github.com/DonaldMurillo/gofastr/framework/static"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/lazyre"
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
	b.WriteString("The index tier is llms.txt; each doc is also served alone at the docs/<name>.md path named before it.\n")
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
		b.Write(rewriteOutsideFences(body, func(seg []byte) []byte {
			return rewriteRootRelativeLinks(siblingLinksUnderDocs(repoRelativeLinksToGitHubRaw(seg), served), "", "./")
		}))
	}
	return b.String()
}

var siblingDocLink = lazyre.Pattern{Expr: `\]\(([a-z0-9][a-z0-9-]*)\.md(#[^)\s]*)?\)`}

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
			w.Write(repoRelativeLinksToGitHub(body))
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
	files["/llms.txt"] = rewriteRootRelativeLinks(files["/llms.txt"], "", "./")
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

var rootRelativeLink = lazyre.Pattern{Expr: `\]\((/[^)\s]*)\)`}

func rewriteRootRelativeLinks(md []byte, prefix, rootDest string) []byte {
	return rootRelativeLink.ReplaceAllFunc(md, func(m []byte) []byte {
		dest := string(rootRelativeLink.FindSubmatch(m)[1])
		if strings.HasPrefix(dest, "//") {
			return m
		}
		if dest == "/" {
			return []byte("](" + rootDest + ")")
		}
		return []byte("](" + prefix + dest[1:] + ")")
	})
}

func exportedDocMarkdown(md []byte) []byte {
	return rewriteOutsideFences(md, func(seg []byte) []byte {
		return rewriteRootRelativeLinks(repoRelativeLinksToGitHubRaw(seg), "../", "../")
	})
}

var repoRelativeLink = lazyre.Pattern{Expr: `\]\((\.\./[^)\s]*)\)`}

func repoRelativeLinksToGitHub(md []byte) []byte {
	return rewriteOutsideFences(md, repoRelativeLinksToGitHubRaw)
}

func repoRelativeLinksToGitHubRaw(md []byte) []byte {
	return repoRelativeLink.ReplaceAllFunc(md, func(m []byte) []byte {
		href := string(repoRelativeLink.FindSubmatch(m)[1])
		if to, ok := siteDocHref(href); ok {
			return []byte("](" + to + ")")
		}
		return m
	})
}

func rewriteOutsideFences(md []byte, fn func([]byte) []byte) []byte {
	lines := bytes.SplitAfter(md, []byte("\n"))
	var out, prose bytes.Buffer
	var fence byte
	fenceLen := 0
	flush := func() {
		if prose.Len() > 0 {
			out.Write(fn(prose.Bytes()))
			prose.Reset()
		}
	}
	for _, line := range lines {
		marker, n, rest := parseFenceLine(line)
		if fence == 0 && marker != 0 && (marker != '`' || bytes.IndexByte(rest, '`') < 0) {
			flush()
			fence, fenceLen = marker, n
			out.Write(line)
			continue
		}
		if fence != 0 {
			out.Write(line)
			if marker == fence && n >= fenceLen && len(bytes.TrimSpace(rest)) == 0 {
				fence, fenceLen = 0, 0
			}
			continue
		}
		prose.Write(line)
	}
	flush()
	return out.Bytes()
}

func parseFenceLine(line []byte) (byte, int, []byte) {
	spaces := 0
	for spaces < len(line) && line[spaces] == ' ' {
		spaces++
	}
	if spaces > 3 || spaces >= len(line) {
		return 0, 0, nil
	}
	rest := line[spaces:]
	if rest[0] != '`' && rest[0] != '~' {
		return 0, 0, nil
	}
	ch := rest[0]
	n := 0
	for n < len(rest) && rest[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, nil
	}
	return ch, n, rest[n:]
}

var _ static.Contributor = (*llmsExport)(nil)
