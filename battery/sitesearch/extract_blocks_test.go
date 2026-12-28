package sitesearch

import (
	"fmt"
	"strings"
	"testing"
)

func TestExtractSeparatesBlocks(t *testing.T) {
	for _, tag := range []string{"address", "fieldset", "form", "legend", "caption", "hgroup", "main", "header", "menu"} {
		t.Run(tag, func(t *testing.T) {
			content := fmt.Sprintf("<%[1]s>support@example.com</%[1]s><%[1]s>sales@example.com</%[1]s>", tag)
			if tag == "caption" {
				content = "<table>" + content + "</table>"
			}
			page := extract(t, "/contacts", "<main>"+content+"</main>")
			if len(page.Sections) != 1 || page.Sections[0].Text != "support@example.com sales@example.com" {
				t.Fatalf("block text = %+v, want separated contacts", page.Sections)
			}
			found := Build([]Page{page}).Search("sales", 10)
			if len(found) != 1 {
				t.Errorf("search for the second block found %d pages, want one", len(found))
			}
		})
	}
}

func TestExtractKeepsInlineWord(t *testing.T) {
	page := extract(t, "/inline", "<main>inter<span>oper</span><em>ability</em></main>")
	if len(page.Sections) != 1 || page.Sections[0].Text != "interoperability" {
		t.Fatalf("inline text = %+v, want one word", page.Sections)
	}
}

func TestExtractFollowsLeftOutTags(t *testing.T) {
	for name, tc := range map[string]struct{ page, want string }{
		"hidden item":         {"<main><ul><li hidden>a<li>b</ul>c</main>", "b c"},
		"hidden paragraph":    {"<main><p hidden>a<p>b</p>c</main>", "b c"},
		"paragraph then div":  {"<main><p hidden>a<div>b</div>c</main>", "b c"},
		"hidden row":          {"<main><table><tr hidden><td>a<tr><td>b</table>c</main>", "b c"},
		"head without an end": {"<head><title>T</title><p>b</p>c", "b c"},
	} {
		t.Run(name, func(t *testing.T) {
			page := extract(t, "/left-out", tc.page)
			if len(page.Sections) != 1 || page.Sections[0].Text != tc.want {
				t.Errorf("extracted %+v, want the text %q", page.Sections, tc.want)
			}
		})
	}
}

func TestSiteNoindexKeepsAPageWithoutHeadTags(t *testing.T) {
	const page = `<!doctype html><title>T</title><meta name="robots" content="noindex"><p>b</p>`
	if _, ok, err := extractHosted("/p", strings.NewReader(page)); err != nil || !ok {
		t.Errorf("indexed = %v, %v; the site-wide robots tag dropped the page", ok, err)
	}
}
