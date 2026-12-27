package auditcmd

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
)

const builtinSkipLink = `<a class="skip-link" data-skip-link="" href="#main-content">Skip to main content</a>`

func TestAuditA11yURLReportsASecondSkipLink(t *testing.T) {
	if testing.Short() {
		t.Skip("headless-Chrome axe scan skipped in -short")
	}
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", t.TempDir())
	const own = `<a class="mine" href="#main-content">skip to content</a>`
	pages := map[string]struct {
		before, inside, after string
		want                  []string
	}{
		"/second":       {before: builtinSkipLink + own, want: []string{`a.mine[href="#main-content"] "skip to content"`, "App.WithSkipLabel"}},
		"/second-first": {before: own + builtinSkipLink, want: []string{`a.mine[href="#main-content"] "skip to content"`}},
		"/absolute":     {before: builtinSkipLink + `<a id="abs" href="/absolute#main-content">skip</a>`, want: []string{`a#abs[href="/absolute#main-content"]`}},
		"/no-builtin":   {before: `<a href="#main-content">skip</a>` + own, want: []string{"a.mine", "keep the first"}},
		"/one":          {before: builtinSkipLink},
		"/other-target": {before: builtinSkipLink + `<a href="#article">Skip to article</a>`, inside: `<section id="article" tabindex="-1"><h2>Article</h2></section>`},
		"/other-page":   {before: builtinSkipLink + `<a href="/one#main-content">One</a>`},
		"/after": {before: builtinSkipLink, inside: `<p><a href="#main-content">Top of the article</a></p>`,
			after: `<footer><a href="#main-content">Back to the content</a></footer>`},
		"/no-tab-stop": {before: builtinSkipLink + `<a href="#main-content" hidden>a</a><a href="#main-content" style="visibility:hidden">b</a><a href="#main-content" tabindex="-1">c</a><div inert><a href="#main-content">d</a></div>` +
			`<a href="#main-content" data-hui-back-to-top="">Back to top</a>`},
		"/light-only": {before: builtinSkipLink + `<a class="light-only" href="#main-content">skip in light</a>`,
			want: []string{`a.light-only[href="#main-content"] "skip in light"`, "App.WithSkipLabel"}},
		"/mixed": {before: builtinSkipLink + own + `<a class="light-only" href="#main-content">skip in light</a>`,
			want: []string{"a.mine", "a.light-only", "counted across the color schemes scanned"}},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><head><title>Page</title><style>html[data-color-scheme="dark"] .light-only{display:none}</style></head><body>%s
<main id="main-content" tabindex="-1"><h1>Page</h1><p>one</p><p>two</p><p>three</p><p>four</p>%s</main>%s</body></html>`, p.before, p.inside, p.after)
	}))
	defer srv.Close()

	paths := make([]string, 0, len(pages))
	for path := range pages {
		paths = append(paths, path)
	}
	run, err := auditA11yURL(srv.URL, paths, a11yCredentials{})
	if err != nil {
		t.Fatalf("auditA11yURL: %v", err)
	}
	reports := skipLinkReports(t, run)
	for path, p := range pages {
		checkSkipLinkReport(t, path, reports[path], p.want)
	}
}

func skipLinkReports(t *testing.T, run axeAuditRun) map[string]string {
	t.Helper()
	reports := map[string]string{}
	for _, r := range run.Results {
		if slices.ContainsFunc(r.Violations, func(v axetest.Violation) bool { return v.ID == duplicateSkipLinkID }) {
			if _, dup := reports[r.Page]; dup {
				t.Errorf("%s: %s reported more than once across color schemes", r.Page, duplicateSkipLinkID)
			}
			reports[r.Page] = formatAxeReport(axeAuditRun{Pages: []string{r.Page}, Results: []AxePageResult{r}})
		}
	}
	return reports
}

func checkSkipLinkReport(t *testing.T, path, report string, want []string) {
	t.Helper()
	if reported := report != ""; reported != (len(want) > 0) {
		t.Errorf("%s: %s reported = %v, want %v\n%s", path, duplicateSkipLinkID, reported, len(want) > 0, report)
		return
	}
	for _, part := range want {
		if !strings.Contains(report, part) {
			t.Errorf("%s: report lacks %q:\n%s", path, part, report)
		}
	}
}

func TestAxeReportNotesSchemesOnlyForSkipLinks(t *testing.T) {
	report := func(id string) string {
		return formatAxeReport(axeAuditRun{Pages: []string{"/"}, Results: []AxePageResult{
			{Page: "/", Scheme: "dark", Violations: []axetest.Violation{{ID: id, Impact: "serious"}}},
		}})
	}
	const note = "counted across the color schemes scanned"
	if got := report(duplicateSkipLinkID); !strings.Contains(got, note) {
		t.Errorf("skip link report lacks %q:\n%s", note, got)
	}
	if got := report("color-contrast"); !strings.Contains(got, "color-contrast") || strings.Contains(got, note) {
		t.Errorf("ordinary violation: want it reported without %q, got:\n%s", note, got)
	}
}
