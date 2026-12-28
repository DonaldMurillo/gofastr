//gofastr:test-reads /framework/docs/content/audit-deps.md

package auditcmd

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/uiaudit"
)

func sitemapFixture(documents map[string]string) func(string) (uiaudit.Sitemap, error) {
	return func(path string) (uiaudit.Sitemap, error) {
		source, ok := documents[path]
		if !ok {
			return uiaudit.Sitemap{}, fmt.Errorf("%s: %w", path, uiaudit.ErrSitemapMissing)
		}
		return uiaudit.ParseSitemap([]byte(source))
	}
}

func TestA11ySitemapDiscoversURLSet(t *testing.T) {
	read := sitemapFixture(map[string]string{"/sitemap.xml": `<?xml version="1.0" encoding="UTF-8"?>
<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <url><loc>https://example.com</loc></url>
  <url><loc>http://example.com/about</loc></url>
  <url><loc> </loc></url>
  <url><loc>/docs/intro</loc></url>
</urlset>`})
	pages, err := uiaudit.DiscoverSitemapPages(read)
	want := []string{"/", "/about", "/docs/intro"}
	if err != nil || !slices.Equal(pages, want) {
		t.Fatalf("discovered %v, error %v, want %v", pages, err, want)
	}
}

func TestA11ySitemapFallsBackToRoot(t *testing.T) {
	pages, err := uiaudit.DiscoverSitemapPages(sitemapFixture(nil))
	if err != nil || !slices.Equal(pages, []string{"/"}) {
		t.Fatalf(`expected ["/"], got %v, error %v`, pages, err)
	}
}

func TestA11ySitemapRootFailuresFailDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name string
		read func(string) (uiaudit.Sitemap, error)
	}{
		{"unavailable", func(string) (uiaudit.Sitemap, error) {
			return uiaudit.Sitemap{}, fmt.Errorf("HTTP 503")
		}},
		{"malformed", sitemapFixture(map[string]string{"/sitemap.xml": "<urlset>"})},
		{"wrong document", sitemapFixture(map[string]string{"/sitemap.xml": "<html/>"})},
		{"empty", sitemapFixture(map[string]string{"/sitemap.xml": "<urlset/>"})},
		{"empty location", sitemapFixture(map[string]string{"/sitemap.xml": "<urlset><url><loc></loc></url></urlset>"})},
		{"blank location", sitemapFixture(map[string]string{"/sitemap.xml": "<urlset><url><loc> </loc></url></urlset>"})},
		{"blank location in part", sitemapFixture(map[string]string{
			"/sitemap.xml": "<sitemapindex><sitemap><loc>/part.xml</loc></sitemap></sitemapindex>",
			"/part.xml":    "<urlset><url><loc> </loc></url></urlset>",
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pages, err := uiaudit.DiscoverSitemapPages(tc.read)
			if len(pages) != 0 || err == nil || !strings.Contains(err.Error(), "/sitemap.xml") {
				t.Fatalf("discovered %v, error %v, want a failure naming the root sitemap", pages, err)
			}
		})
	}
}

func TestA11ySitemapRejectsNonPageLocations(t *testing.T) {
	for _, loc := range []string{"#help", "mailto:docs@example.test", "ftp://example.test/docs", "https:/missing-host", "//example.test/docs", "relative/path"} {
		t.Run(loc, func(t *testing.T) {
			urlSet := "<urlset><url><loc>" + loc + "</loc></url></urlset>"
			for _, read := range []func(string) (uiaudit.Sitemap, error){
				sitemapFixture(map[string]string{"/sitemap.xml": urlSet}),
				sitemapFixture(map[string]string{
					"/sitemap.xml": "<sitemapindex><sitemap><loc>/part.xml</loc></sitemap></sitemapindex>",
					"/part.xml":    urlSet,
				}),
			} {
				pages, err := uiaudit.DiscoverSitemapPages(read)
				if len(pages) != 0 || err == nil || !strings.Contains(err.Error(), "no page URLs found") {
					t.Errorf("discovered %v, error %v, want no page URLs", pages, err)
				}
			}
		})
	}
}

func TestA11ySitemapIndexDoesNotScanPartURLs(t *testing.T) {
	read := sitemapFixture(map[string]string{
		"/sitemap.xml": `<sitemapindex xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">
  <sitemap><loc>https://example.com/sitemap/1.xml</loc></sitemap>
  <sitemap><loc>https://example.com/sitemap/2.xml</loc></sitemap>
</sitemapindex>`,
		"/sitemap/1.xml": `<urlset><url><loc>#help</loc></url><url><loc>https://example.com</loc></url>
<url><loc>https://example.com/about</loc></url></urlset>`,
		"/sitemap/2.xml": `<urlset><url><loc>https://example.com/about</loc></url>
<url><loc>/docs/intro</loc></url></urlset>`,
	})
	pages, err := uiaudit.DiscoverSitemapPages(read)
	if err != nil || !slices.Equal(pages, []string{"/", "/about", "/docs/intro"}) {
		t.Fatalf("got %v, error %v, want unique application pages from both parts", pages, err)
	}
}

func TestA11ySitemapMissingPartFailsDiscovery(t *testing.T) {
	read := sitemapFixture(map[string]string{
		"/sitemap.xml": `<sitemapindex><sitemap><loc>/sitemap/1.xml</loc></sitemap></sitemapindex>`,
	})
	pages, err := uiaudit.DiscoverSitemapPages(read)
	if len(pages) != 0 || err == nil || !strings.Contains(err.Error(), "/sitemap/1.xml") {
		t.Fatalf("discovered %v, error %v, want a failure naming the missing part", pages, err)
	}
}

// TestAuditA11yURLFindsImageAltViolation drives the real headless-Chrome
// + axe-core path against a deliberately broken page. Needs Chrome.
func TestAuditA11yURLFindsImageAltViolation(t *testing.T) {
	if testing.Short() {
		t.Skip("headless-Chrome axe scan skipped in -short")
	}
	// The scan records coverage in the axe manifest, which defaults to the
	// module root: this repo's own .gofastr/. A one-page manifest there
	// makes every example's strict boot panic in the dev-loop e2e.
	covDir := t.TempDir()
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", covDir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<sitemapindex><sitemap><loc>/sitemap/1.xml</loc></sitemap></sitemapindex>`)
			return
		case "/sitemap/1.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<urlset><url><loc>/broken</loc></url></urlset>`)
			return
		case "/broken":
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html>
<html lang="en"><head><title>Broken</title></head><body>
<main><h1>Broken page</h1>
<p>one</p><p>two</p><p>three</p><p>four</p>
<img src="data:image/gif;base64,R0lGODlhAQABAAAAACH5BAEKAAEALAAAAAABAAEAAAICTAEAOw==">
</main></body></html>`))
	}))
	defer srv.Close()

	run, err := auditA11yURL(srv.URL, nil, a11yCredentials{})
	if err != nil {
		t.Fatalf("auditA11yURL: %v", err)
	}
	if !slices.Equal(run.Pages, []string{"/broken"}) {
		t.Fatalf("audit discovered %v, want [/broken]", run.Pages)
	}
	found := false
	for _, r := range run.Results {
		for _, v := range r.Violations {
			if v.ID == "image-alt" {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("expected an image-alt violation, got %+v", run.Results)
	}
	report := formatAxeReport(run)
	if !strings.Contains(report, "image-alt") {
		t.Errorf("report should name the rule, got:\n%s", report)
	}
	if !strings.Contains(report, "https://") {
		t.Errorf("report should include the axe help URL, got:\n%s", report)
	}
	if _, err := os.Stat(filepath.Join(covDir, ".gofastr", "axe-coverage.json")); err != nil {
		t.Errorf("coverage manifest not written under the test's dir: %v", err)
	}
}

func TestAxeReportShowsCoverage(t *testing.T) {
	run := axeAuditRun{
		Pages: []string{"/admin", "/settings"},
		Unreachable: []a11yUnreachable{{
			Page: "/settings", Reason: "redirected to /login",
		}},
	}
	report := formatAxeReport(run)
	if !strings.Contains(report, "Audited 1 of 2 discovered pages.") {
		t.Fatalf("missing coverage: %s", report)
	}
	if !strings.Contains(report, "/settings (redirected to /login)") {
		t.Fatalf("missing unreachable page: %s", report)
	}
	if strings.Contains(report, "Both color schemes are clean") {
		t.Fatalf("incomplete run claimed clean: %s", report)
	}
}

func TestAxeReportFlagsLoginOnly(t *testing.T) {
	report := formatAxeReport(axeAuditRun{Pages: []string{"/login"}})
	if !strings.Contains(report, "only /login was audited") {
		t.Fatalf("missing login-only warning: %s", report)
	}
	if !strings.Contains(report, "reachable") {
		t.Fatalf("login-only run claimed clean: %s", report)
	}
}

// The framework writes every <loc> with the app's production BaseURL, while the audit usually runs against a local server.
func TestA11ySitemapReadsAnotherOriginAsALocalPath(t *testing.T) {
	read := sitemapFixture(map[string]string{
		"/sitemap.xml":   `<sitemapindex><sitemap><loc>https://myapp.example/sitemap/1.xml</loc></sitemap></sitemapindex>`,
		"/sitemap/1.xml": `<urlset><url><loc>https://myapp.example/pricing</loc></url><url><loc>https://myapp.example/</loc></url></urlset>`,
	})
	pages, err := uiaudit.DiscoverSitemapPages(read)
	if want := []string{"/pricing", "/"}; err != nil || !slices.Equal(pages, want) {
		t.Fatalf("discovered %v, error %v, want %v read on the --url origin", pages, err, want)
	}
}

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

func TestAuditA11yRedPasswordEnv(t *testing.T) {
	t.Setenv("GOFASTR_AUDIT_PASSWORD", "env-secret")
	if got := resolveAuditPassword("-"); got != "env-secret" {
		t.Error("password marker did not resolve from GOFASTR_AUDIT_PASSWORD")
	}
}

func TestAuditA11yRedPasswordStdin(t *testing.T) {
	t.Setenv("GOFASTR_AUDIT_PASSWORD", "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if _, err := w.WriteString("piped-secret\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	saved := os.Stdin
	os.Stdin = r
	defer func() { os.Stdin = saved }()
	if got := resolveAuditPassword("-"); got != "piped-secret" {
		t.Error("password marker did not resolve from stdin")
	}
}

const contributeSrc = "package %s\n\nimport \"github.com/DonaldMurillo/gofastr/core-ui/style\"\n\nfunc init() { style.Contribute(nil) }\n"

func TestAuditDepsSkipsTestFiles(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "go.mod", "module example.com/a\n\ngo 1.22\n")
	mustWrite(t, dir, "p/p_test.go", fmt.Sprintf(contributeSrc, "p"))
	findings, err := auditDeps(dir)
	if err != nil || len(findings) != 0 {
		t.Fatalf("auditDeps = %v, %v; want no finding from a _test.go file", findings, err)
	}
}

func TestAuditDepsSortsByPackageKindFileLine(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "go.mod", "module example.com/a\n\ngo 1.22\n")
	mustWrite(t, dir, "zeta/z.go", fmt.Sprintf(contributeSrc, "zeta"))
	mustWrite(t, dir, "alpha/c.go", fmt.Sprintf(contributeSrc, "alpha"))
	mustWrite(t, dir, "alpha/b.go", fmt.Sprintf(contributeSrc, "alpha")+"func init() { style.Contribute(nil) }\n")
	mustWrite(t, dir, "alpha/a.go", "package alpha\n\nimport \"github.com/DonaldMurillo/gofastr/core/render\"\n\nfunc init() { render.RegisterFunc(\"x\", nil) }\n"+
		"func init() { render.RegisterComponent(nil) }\n")
	findings, err := auditDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range findings {
		got = append(got, fmt.Sprintf("%s %s %s:%d", f.Pkg, f.Kind, f.File, f.Line))
	}
	want := []string{
		"example.com/a/alpha render.RegisterComponent alpha/a.go:6",
		"example.com/a/alpha render.RegisterFunc alpha/a.go:5",
		"example.com/a/alpha style.Contribute alpha/b.go:5",
		"example.com/a/alpha style.Contribute alpha/b.go:6",
		"example.com/a/alpha style.Contribute alpha/c.go:5",
		"example.com/a/zeta style.Contribute zeta/z.go:5",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("findings out of order:\n got %q\nwant %q", got, want)
	}
}

func TestRunAuditDepsListsUnmountedCopies(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "go.mod", "module audittest\n\ngo 1.21\n")
	mustWrite(t, dir, "gofastr.settings.yml", "unmounted:\n  - source: github.com/DonaldMurillo/gofastr/core/yaml\n    version: v1.2.3\n    path: internal/yaml\n    date: 2026-11-01\n")
	out := clitest.CovT_capStdout(t, func() { RunAudit([]string{"deps", dir}) })
	if !strings.Contains(out, "github.com/DonaldMurillo/gofastr/core/yaml v1.2.3 at internal/yaml (unmounted 2026-11-01)") {
		t.Fatalf("deps report does not list the unmounted copy:\n%s", out)
	}
}

func TestA11yEmailAndPasswordComeTogether(t *testing.T) {
	for _, args := range [][]string{
		{"--url=http://127.0.0.1:1", "--email=a@example.test"},
		{"--url=http://127.0.0.1:1", "--password=-"},
	} {
		code := clitest.CovT_capExit(t, func() {
			clitest.CovT_capOutput(t, func() { runAuditA11y(args) })
		})
		if code != 2 {
			t.Errorf("runAuditA11y(%q) exit = %d, want 2", args, code)
		}
	}
}

func TestA11yLiteralPasswordWarns(t *testing.T) {
	var got string
	stderr := clitest.CovT_capStderr(t, func() { got = resolveAuditPassword("hunter2") })
	if got != "hunter2" || !strings.Contains(stderr, "visible to every local process") {
		t.Fatalf("resolveAuditPassword(literal) = %q, stderr %q; want the literal and a warning", got, stderr)
	}
}

func TestA11ySitemapIndexReadsEachPartOnce(t *testing.T) {
	reads := map[string]int{}
	inner := sitemapFixture(map[string]string{
		"/sitemap.xml":   `<sitemapindex><sitemap><loc>/s/1.xml</loc></sitemap><sitemap><loc>https://example.com/s/1.xml</loc></sitemap></sitemapindex>`,
		"/s/1.xml":       `<urlset><url><loc>/a</loc></url></urlset>`,
		"/sitemap/x.xml": `<urlset/>`,
	})
	pages, err := uiaudit.DiscoverSitemapPages(func(path string) (uiaudit.Sitemap, error) {
		reads[path]++
		return inner(path)
	})
	if err != nil || !slices.Equal(pages, []string{"/a"}) || reads["/s/1.xml"] != 1 {
		t.Fatalf("pages %v, err %v, reads %v; want /s/1.xml read once", pages, err, reads)
	}
}

func TestA11ySitemapPartMustBeAURLSet(t *testing.T) {
	read := sitemapFixture(map[string]string{
		"/sitemap.xml": `<sitemapindex><sitemap><loc>/s/1.xml</loc></sitemap></sitemapindex>`,
		"/s/1.xml":     `<sitemapindex><sitemap><loc>/s/2.xml</loc></sitemap></sitemapindex>`,
	})
	if pages, err := uiaudit.DiscoverSitemapPages(read); err == nil || !strings.Contains(err.Error(), "expected a URL set") {
		t.Fatalf("DiscoverSitemapPages = %v, %v; want a nested index refused", pages, err)
	}
}

// Chrome shows a page for an HTTP error answered with a body and an error
// of its own for one without; neither is the page the audit was asked for.
func TestAuditA11yURLCountsHTTPErrorsAsUnreachable(t *testing.T) {
	if testing.Short() {
		t.Skip("headless-Chrome axe scan skipped in -short")
	}
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/gone":
			w.WriteHeader(http.StatusNotFound)
		case "/broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "/empty":
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, `<!DOCTYPE html><html lang="en"><head><title>T</title></head><body><main><h1>T</h1><p>one</p><p>two</p><p>three</p><p>four</p></main></body></html>`)
	}))
	defer srv.Close()
	var code int
	out := clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() {
			runAuditA11y([]string{"--url", srv.URL, "--pages", "/gone,/broken,/empty,/"})
		})
	})
	if code != 1 {
		t.Errorf("a run with pages that answered 404, 500 and 502 exited %d, want 1", code)
	}
	for _, want := range []string{"Audited 1 of 4", "/gone (answered HTTP 404)", "/broken (answered HTTP 500)", "/empty (answered an HTTP error with no page)"} {
		if !strings.Contains(out, want) {
			t.Errorf("report does not say %q:\n%s", want, out)
		}
	}
}

func TestAuditA11yURLCountsRedirectsAsUnreachable(t *testing.T) {
	if testing.Short() {
		t.Skip("headless-Chrome axe scan skipped in -short")
	}
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", t.TempDir())
	page := `<!DOCTYPE html><html lang="en"><head><title>T</title></head><body><main><h1>T</h1><p>one</p><p>two</p><p>three</p><p>four</p></main></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sitemap.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<urlset><url><loc>/private</loc></url><url><loc>/login</loc></url></urlset>`)
		case "/private":
			http.Redirect(w, r, "/login", http.StatusFound)
		default:
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, page)
		}
	}))
	defer srv.Close()
	var code int
	clitest.CovT_capOutput(t, func() {
		code = clitest.CovT_capExit(t, func() { runAuditA11y([]string{"--url", srv.URL}) })
	})
	if code != 1 {
		t.Errorf("a run with a redirected page exited %d, want 1", code)
	}
	run, err := auditA11yURL(srv.URL, nil, a11yCredentials{})
	if err != nil || len(run.Unreachable) != 1 || run.Unreachable[0].Page != "/private" {
		t.Fatalf("run %+v, err %v; want /private unreachable", run, err)
	}

	moved := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sitemap.xml":
			http.Redirect(w, r, "/elsewhere.xml", http.StatusFound)
			return
		case "/elsewhere.xml":
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, `<urlset><url><loc>/</loc></url></urlset>`)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, page)
	}))
	defer moved.Close()
	if _, err := auditA11yURL(moved.URL, nil, a11yCredentials{}); err == nil || errors.Is(err, uiaudit.ErrSitemapMissing) {
		t.Fatalf("a redirected sitemap = %v, want discovery to fail", err)
	}
}

// auditDeps scans every .go file under root for calls to the init-time
// global-registration APIs that a malicious dependency could abuse
// (style.Contribute, render.RegisterComponent, etc.) and returns one
// AuditFinding per call site grouped by import path. The test fixtures
// below pin the shape that the gofastr CLI surface relies on.

func TestAuditDeps_FindsStyleContributeCallsByPackage(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "go.mod", "module example.com/audit-test\ngo 1.22\n")
	mustWrite(t, dir, "alpha/alpha.go", `package alpha

import "github.com/DonaldMurillo/gofastr/core-ui/style"

var _ = style.Contribute(func(ss *style.StyleSheet) {
	ss.Rule(".alpha").Set("color", "red").End()
})
`)
	mustWrite(t, dir, "beta/beta.go", `package beta

import "github.com/DonaldMurillo/gofastr/core-ui/style"

var _ = style.Contribute(func(ss *style.StyleSheet) {
	ss.Rule(".beta").Set("color", "blue").End()
})

var _ = style.Contribute(func(ss *style.StyleSheet) {
	ss.Rule(".beta2").Set("color", "green").End()
})
`)
	mustWrite(t, dir, "boring/boring.go", `package boring

func Add(a, b int) int { return a + b }
`)

	findings, err := auditDeps(dir)
	if err != nil {
		t.Fatal(err)
	}

	got := summariseByKind(findings, "style.Contribute")
	if got["example.com/audit-test/alpha"] != 1 {
		t.Errorf("alpha: want 1 style.Contribute, got %d", got["example.com/audit-test/alpha"])
	}
	if got["example.com/audit-test/beta"] != 2 {
		t.Errorf("beta: want 2 style.Contribute, got %d", got["example.com/audit-test/beta"])
	}
	if _, ok := got["example.com/audit-test/boring"]; ok {
		t.Error("boring package should not appear (no init-time registrations)")
	}
}

func TestAuditDeps_DetectsAllTrackedKinds(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "go.mod", "module example.com/audit-test\ngo 1.22\n")
	mustWrite(t, dir, "multi/multi.go", `package multi

import (
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/render"
)

var _ = style.Contribute(func(ss *style.StyleSheet) {})

func init() {
	render.RegisterComponent("x", func() {})
	render.RegisterLayout("y", func() {})
	render.RegisterFunc("z", func() {})
}
`)

	findings, err := auditDeps(dir)
	if err != nil {
		t.Fatal(err)
	}

	kinds := make(map[string]bool)
	for _, f := range findings {
		if f.Pkg == "example.com/audit-test/multi" {
			kinds[f.Kind] = true
		}
	}
	for _, want := range []string{"style.Contribute", "render.RegisterComponent", "render.RegisterLayout", "render.RegisterFunc"} {
		if !kinds[want] {
			t.Errorf("missing kind %q in findings: %+v", want, findings)
		}
	}
}

// The scan matched a call only when the file imported the package under
// its usual name, so a renamed import (cuistyle.Contribute) or a dot
// import (bare Contribute) hid the registration from the audit whose job
// is to surface it.
func TestAuditDeps_FindsRenamedAndDotImports(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "go.mod", "module example.com/audit-test\ngo 1.22\n")
	mustWrite(t, dir, "renamed/renamed.go", `package renamed

import (
	cuistyle "github.com/DonaldMurillo/gofastr/core-ui/style"
	r "github.com/DonaldMurillo/gofastr/core/render"
)

var _ = cuistyle.Contribute(func(ss *cuistyle.StyleSheet) {})

func init() { r.RegisterComponent("x", func() {}) }
`)
	mustWrite(t, dir, "dotted/dotted.go", `package dotted

import . "github.com/DonaldMurillo/gofastr/core-ui/style"

var _ = Contribute(func(ss *StyleSheet) {})
`)
	mustWrite(t, dir, "shadow/shadow.go", `package shadow

import style "example.com/not/gofastr/style"

var _ = style.Contribute(nil)
`)

	findings, err := auditDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range findings {
		got[f.Pkg+" "+f.Kind] = true
	}
	for _, want := range []string{
		"example.com/audit-test/renamed style.Contribute",
		"example.com/audit-test/renamed render.RegisterComponent",
		"example.com/audit-test/dotted style.Contribute",
	} {
		if !got[want] {
			t.Errorf("missing %q in findings: %+v", want, findings)
		}
	}
	if got["example.com/audit-test/shadow style.Contribute"] {
		t.Error("a package merely named style is not core-ui/style")
	}
}

func TestAuditDeps_DecodesImportLiterals(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "raw/source.go", "package raw\nimport `github.com/DonaldMurillo/gofastr/core-ui/style`\nfunc register() { style.Contribute() }\n")
	mustWrite(t, root, "escaped/source.go", `package escaped
import "github.com/DonaldMurillo/gofastr/core-ui/\x73tyle"
func register() { style.Contribute() }
`)
	findings, err := auditDeps(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 2 || findings[0].Kind != "style.Contribute" || findings[1].Kind != "style.Contribute" {
		t.Fatalf("auditDeps findings = %+v, want both import spellings", findings)
	}
}

func TestAuditDeps_HumanReportListsPackagesAndKinds(t *testing.T) {
	findings := []AuditFinding{
		{Pkg: "example.com/a", Kind: "style.Contribute", File: "a/a.go", Line: 10},
		{Pkg: "example.com/a", Kind: "style.Contribute", File: "a/a.go", Line: 20},
		{Pkg: "example.com/b", Kind: "render.RegisterComponent", File: "b/b.go", Line: 5},
	}
	out := formatAuditReport(findings)
	if !strings.Contains(out, "example.com/a") {
		t.Errorf("report missing package example.com/a:\n%s", out)
	}
	if !strings.Contains(out, "style.Contribute") {
		t.Errorf("report missing kind style.Contribute:\n%s", out)
	}
	// Counts per pkg+kind should appear.
	if !strings.Contains(out, "×2") && !strings.Contains(out, "x2") && !strings.Contains(out, "(2)") {
		t.Errorf("report missing the duplicate count for a/a.go style.Contribute:\n%s", out)
	}
}

func mustWrite(t *testing.T, root, rel, body string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := mkdirAll(filepath.Dir(full)); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(full, []byte(body)); err != nil {
		t.Fatal(err)
	}
}

func summariseByKind(findings []AuditFinding, kind string) map[string]int {
	out := make(map[string]int)
	for _, f := range findings {
		if f.Kind == kind {
			out[f.Pkg]++
		}
	}
	return out
}

// ── audit.go runAudit ─────────────────────────────────────────────────

func TestHelpOnUnknownSubcommandExits2(t *testing.T) {
	for _, tc := range []struct {
		args []string
		code int
	}{
		{[]string{"lint", "--help"}, 2},
		{[]string{"nope", "-h"}, 2},
		{[]string{"--help"}, 0},
		{[]string{"-h"}, 0},
		{[]string{"deps", "--help"}, 0},
		{[]string{"deps", ".", "-h"}, 0},
		{[]string{}, 2},
	} {
		code := clitest.CovT_capExit(t, func() {
			clitest.CovT_capStdout(t, func() { RunAudit(tc.args) })
		})
		if code != tc.code {
			t.Errorf("audit %v: exit %d, want %d", tc.args, code, tc.code)
		}
	}
}

func TestRunAuditUsageExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunAudit(nil) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunAuditUnknownExits(t *testing.T) {
	code := clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunAudit([]string{"frob"}) })
	})
	if code != 2 {
		t.Fatalf("want 2 got %d", code)
	}
}

func TestRunAuditDeps(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, dir, "go.mod", "module audittest\n\ngo 1.21\n")
	mustWrite(t, dir, "main.go", "package main\n\nimport \"github.com/DonaldMurillo/gofastr/core-ui/style\"\n\nfunc init() { style.Contribute(nil) }\n\nfunc main() {}\n")
	mustWrite(t, dir, "incomplete.go", "package main\nfunc incomplete(")
	var out string
	code := clitest.CovT_capExit(t, func() {
		out = clitest.CovT_capStdout(t, func() { RunAudit([]string{"deps", dir}) })
	})
	if code != -1 || !strings.HasPrefix(out, "Candidate global registration call sites\n") ||
		!strings.Contains(out, "audittest\n  style.Contribute ×1\n    main.go:5\n") {
		t.Fatalf("deps report: exit %d, output %q", code, out)
	}
	mustWrite(t, dir, "gofastr.settings.yml", "unmounted: invalid\n")
	code = clitest.CovT_capExit(t, func() {
		clitest.CovT_capStdout(t, func() { RunAudit([]string{"deps", dir}) })
	})
	if code != 1 {
		t.Errorf("invalid unmounted settings: exit %d, want 1", code)
	}
}

func TestDependencyAuditDocumentsSharedExclusions(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "audit.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	documents := map[string]string{}
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Name.Name == "auditDeps" && function.Doc != nil {
			documents["auditDeps comment"] = function.Doc.Text()
		}
	}
	if documents["auditDeps comment"] == "" {
		t.Fatal("auditDeps has no documentation comment")
	}
	path := filepath.Join("..", "..", "..", "..", "framework", "docs", "content", "audit-deps.md")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	documents["audit-deps reference"] = string(content)
	for name, document := range documents {
		t.Run(name, func(t *testing.T) {
			for _, exclusion := range []string{"vendor", "node_modules", "dist", "bin", "build", "tmp", "hidden", "underscore"} {
				if !strings.Contains(document, exclusion) {
					t.Errorf("shared source-discovery exclusion %q is undocumented", exclusion)
				}
			}
		})
	}
}

func TestDependencyAuditReportsUnreadableSource(t *testing.T) {
	root := t.TempDir()
	brokenLink := filepath.Join(root, "missing.go")
	if err := os.Symlink(filepath.Join(root, "missing-target"), brokenLink); err != nil {
		t.Fatal(err)
	}
	_, err := auditDeps(root)
	var pathErr *os.PathError
	if !errors.Is(err, os.ErrNotExist) || !errors.As(err, &pathErr) || pathErr.Path != brokenLink {
		t.Fatalf("auditDeps error = %v, want read failure for %s", err, brokenLink)
	}
}

func TestDependencyAuditFollowsLinkedPackages(t *testing.T) {
	root := t.TempDir()
	shared := t.TempDir()
	if err := os.WriteFile(filepath.Join(shared, "register.go"), []byte("package ui\nimport \"github.com/DonaldMurillo/gofastr/core-ui/style\"\nfunc init() { style.Contribute() }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(shared, filepath.Join(root, "ui")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root, filepath.Join(shared, "cycle")); err != nil {
		t.Fatal(err)
	}
	findings, err := auditDeps(root)
	if err != nil || len(findings) != 1 {
		t.Fatalf("linked package lost: findings=%v err=%v", findings, err)
	}
	if findings[0].File != "ui/register.go" {
		t.Fatalf("link's logical package path lost: %+v", findings[0])
	}
}
