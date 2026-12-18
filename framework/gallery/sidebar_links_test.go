package gallery

import (
	stdhtml "html"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/markdown"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// The sidebar demo linked to /docs/entities, /docs/fields, /docs/router
// and /docs/middleware, none of which is a docs page, so the drawer on
// examples/site led to four 404s.
func TestSidebarDemoLinksNameDocPages(t *testing.T) {
	var walk func([]ui.SidebarItem)
	walk = func(items []ui.SidebarItem) {
		for _, it := range items {
			walk(it.Children)
			if it.Href != "" {
				checkDocLink(t, it.Href)
			}
		}
	}
	walk(SidebarShowcaseConfig.Items)
}

func checkDocLink(t *testing.T, href string) {
	t.Helper()
	page, anchor, _ := strings.Cut(href, "#")
	slug, ok := strings.CutPrefix(page, "/docs/")
	if !ok {
		t.Errorf("%s: not a /docs/ link", href)
		return
	}
	src, err := os.ReadFile(filepath.Join("..", "docs", "content", slug+".md"))
	if err != nil {
		t.Errorf("%s: no docs page: %v", href, err)
		return
	}
	if anchor != "" && !strings.Contains(string(markdown.RenderHTML(string(src))), `id="`+anchor+`"`) {
		t.Errorf("%s: page has no heading #%s", href, anchor)
	}
}

var docHref = regexp.MustCompile(`href="(/docs/[^"]*)"`)

// The search results demo linked to /docs/forms, which is no docs page;
// every showcase's /docs/ link must name a page and heading that exist.
// The Code snippet a showcase prints is held to the same rule.
func TestShowcaseDocLinksNameDocPages(t *testing.T) {
	for _, e := range Catalog {
		var hrefs []string
		for _, m := range docHref.FindAllStringSubmatch(string(e.Demo()), -1) {
			hrefs = append(hrefs, stdhtml.UnescapeString(m[1]))
		}
		for _, m := range codeDocHref.FindAllStringSubmatch(CodeSnippet(e.Slug), -1) {
			hrefs = append(hrefs, m[1])
		}
		for _, href := range hrefs {
			if href == "/docs/" || strings.HasPrefix(href, "/docs/#") {
				continue
			}
			t.Run(e.Slug, func(t *testing.T) { checkDocLink(t, href) })
		}
	}
}

var codeDocHref = regexp.MustCompile(`"(/docs/[^"\s]*)"`)
