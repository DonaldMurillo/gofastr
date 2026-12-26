package main

import (
	"regexp"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// Every link a rendered doc page carries reaches a page: a sibling doc
// is its /docs/<slug> page in the catalog, and nothing relative is left
// for the browser to resolve against /docs/ (2026-10-27 bug bash W4: the
// corpus's a2a.md -> entity-declarations.md link landed on the raw
// markdown route live and on a 404 in the static export).
func TestDocPagesLinkSiblingPages(t *testing.T) {
	t.Parallel()
	href := regexp.MustCompile(`href="([^"]*)"`)
	pages := make(map[string]string)
	fragments := make(map[string][]string)
	rewrote := 0
	// A doc with a page of its own is checked on that page, the one its
	// links land on.
	ownPages := map[string]func() render.HTML{
		"/philosophy":  (&PhilosophyScreen{}).Render,
		"/get-started": (&GetStartedScreen{}).Render,
	}
	if len(ownPages) != len(ownPageDocs) {
		t.Fatalf("ownPageDocs has %d pages, the scan renders %d", len(ownPageDocs), len(ownPages))
	}
	for _, e := range flatDocs() {
		var out string
		if page, own := ownPages[docPagePath(e.Slug)]; own {
			out = string(page())
		} else {
			body, err := renderDoc(e.Slug)
			if err != nil {
				t.Fatal(err)
			}
			out = string((&DocPageScreen{Entry: e, body: body}).Render())
		}
		pages[e.Slug] = out
		for _, m := range href.FindAllStringSubmatch(out, -1) {
			h := m[1]
			path, fragment, _ := strings.Cut(h, "#")
			if slug, own := ownPageSlug(path); own {
				if fragment != "" {
					fragments[slug] = append(fragments[slug], fragment)
				}
				rewrote++
				continue
			}
			switch {
			case strings.HasPrefix(h, "/docs/"):
				slug, fragment, _ := strings.Cut(strings.TrimPrefix(h, "/docs/"), "#")
				if slug != "" && fragment != "" {
					fragments[slug] = append(fragments[slug], fragment)
				}
				// "" is the docs index.
				if _, _, ok := findDocEntry(slug); slug != "" && (!ok || docPagePath(slug) != "/docs/"+slug) {
					t.Errorf("%s links %s, which is no catalog page", e.Slug, h)
				}
				rewrote++
			case strings.HasPrefix(h, repoBlobURL):
				rewrote++
			case strings.HasPrefix(h, "#") && len(h) > 1:
				fragments[e.Slug] = append(fragments[e.Slug], h[1:])
			case strings.HasPrefix(h, "/"), h == "#", strings.Contains(h, ":"):
			default:
				t.Errorf("%s keeps the relative link %q", e.Slug, h)
			}
		}
	}
	for slug, targets := range fragments {
		for _, target := range targets {
			if !strings.Contains(pages[slug], ` id="`+target+`"`) {
				t.Errorf("unresolved guide link: %s#%s", docPagePath(slug), target)
			}
		}
	}
	if rewrote == 0 {
		t.Fatal("no doc page carried a sibling or repo link; the corpus scan read nothing")
	}
}

// ownPageSlug is the catalog doc served at path, when the doc has a page
// of its own.
func ownPageSlug(path string) (string, bool) {
	for slug, page := range ownPageDocs {
		if page == path {
			return slug, true
		}
	}
	return "", false
}

func TestSiteDocHref(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"entity-declarations.md", "/docs/entity-declarations"},
		{"a2a.md#tasks", "/docs/a2a#tasks"},
		// Docs with a page of their own link there, anchor kept.
		{"philosophy.md", "/philosophy"},
		{"philosophy.md#start-small", "/philosophy#start-small"},
		{"get-started.md", "/get-started"},
		{"get-started.md#update-an-island", "/get-started#update-an-island"},
		// A project document is its own page.
		{"../../../ROADMAP.md", "/roadmap"},
		{"../../../CHANGELOG.md#unreleased", "/changelog#unreleased"},
		{"../../uihost/uinoderender", repoBlobURL + "framework/uihost/uinoderender"},
		{"../../../battery/admin/", repoTreeURL + "battery/admin"},
		{"../../../changelog/", repoTreeURL + "changelog"},
		{"../../../core-ui/ARCHITECTURE.md#islands", repoBlobURL + "core-ui/ARCHITECTURE.md#islands"},
		{"helpers.go", repoBlobURL + "framework/docs/content/helpers.go"},
		// Left as written: no page to rewrite it to.
		{"../../../../outside.md", ""},
		{"/docs/a2a", ""},
		{"#tasks", ""},
		{"https://example.com/a.md", ""},
		{"mailto:a@b.c", ""},
		{"", ""},
	} {
		got, ok := siteDocHref(tc.in)
		if !ok {
			got = ""
		}
		if got != tc.want {
			t.Errorf("siteDocHref(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// Markup quoted in a doc's code is escaped by the renderer, so only
	// real attributes are rewritten.
	md := string(ui.Markdown(ui.MarkdownConfig{Source: "[A](a2a.md) and `<a href=\"a2a.md\">`"}))
	got := siteDocLinks(md)
	if !strings.Contains(got, `href="/docs/a2a"`) || strings.Count(got, "/docs/a2a") != 1 {
		t.Errorf("rewrite touched quoted code or missed the link:\n%s", got)
	}
}
