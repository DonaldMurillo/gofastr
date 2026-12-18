package gallery

import (
	"os"
	"path/filepath"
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
