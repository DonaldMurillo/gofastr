package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// The project's documents (CHANGELOG.md, ROADMAP.md, SECURITY.md,
// CONTRIBUTING.md, LICENSE) and the FAQ are site pages, each with its own
// title and description, and every relative link in them reaches a page:
// a corpus doc its /docs page, a project document its page, anything else
// its GitHub page.
func TestProjectPagesRender(t *testing.T) {
	srv := httptest.NewServer(newTestApp(t).Router())
	t.Cleanup(srv.Close)
	href := regexp.MustCompile(`href="([^"]*)"`)
	pages := map[string]string{
		"/changelog":    "Unreleased",
		"/roadmap":      "v1.0.0",
		"/security":     "Reporting a vulnerability",
		"/contributing": "Before sending a PR",
		"/license":      "Permission is hereby granted",
		"/faq":          "Which databases does it support?",
		"/examples":     "Built with GoFastr",
	}
	for path, want := range pages {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		doc := string(b)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s: %d", path, resp.StatusCode)
			continue
		}
		if !strings.Contains(doc, want) {
			t.Errorf("GET %s: page lacks %q", path, want)
		}
		if !strings.Contains(doc, `property="og:description"`) {
			t.Errorf("GET %s: no og:description", path)
		}
		main := doc[strings.Index(doc, "<main"):]
		for _, m := range href.FindAllStringSubmatch(main, -1) {
			h := m[1]
			if h != "" && !strings.HasPrefix(h, "/") && !strings.HasPrefix(h, "#") && !strings.Contains(h, ":") {
				t.Errorf("GET %s: relative link %q left for the browser to resolve", path, h)
			}
		}
	}
	for file, page := range map[string]string{"ROADMAP.md": "/roadmap", "LICENSE": "/license", "framework/docs/content/seo.md": "/docs/seo"} {
		if got, _ := siteHrefFrom(".", file); got != page {
			t.Errorf("a link to %s goes to %q, want %q", file, got, page)
		}
	}
}
