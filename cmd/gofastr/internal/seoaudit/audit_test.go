package seoaudit

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
)

func TestBrowserSEO(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	var fixed atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/audit/pages", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pages":["/","/unlinked","/articles/a"],"unexpanded":1}`)
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<sitemapindex><sitemap><loc>https://www.example.org/map.xml</loc></sitemap></sitemapindex>`)
	})
	mux.HandleFunc("/map.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<urlset><url><loc>https://www.example.org/</loc></url><url><loc>https://www.example.org/articles/a</loc></url><url><loc>https://www.example.org/only-sitemap</loc></url><url><loc>https://www.example.org/gated</loc></url></urlset>`)
	})
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "User-agent: *\nDisallow: /staff\nSitemap: https://www.example.org/sitemap.xml\n")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/gated" || p == "/private" {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		if p == "/articles/a" {
			w.Header().Set("X-Robots-Tag", "noindex")
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head>`)
		if p != "/unlinked" {
			fmt.Fprintf(w, `<title>Welcome</title><link rel="canonical" href="https://www.example.org%s">`, p)
		}
		if p == "/" {
			fmt.Fprint(w, `<script>document.addEventListener("DOMContentLoaded",()=>{let tag=document.createElement("meta");tag.name="description";tag.content="hydrated";document.head.append(tag)})</script>`)
		} else if p != "/articles/a" || fixed.Load() {
			fmt.Fprint(w, `<meta name="description" content="Details">`)
		}
		fmt.Fprint(w, `</head><body><a href="/linked">Details</a><a href="/private">Dashboard</a><a href="https://external.invalid">Away</a></body></html>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("main.go", `package main
import "github.com/DonaldMurillo/gofastr/core-ui/app"
func wire(){ app.NewScreen("/unlinked",nil) }
`)
	write("gofastr.settings.yml", `contracts:
  defer:
    - rule: seo/missing-description
      route: /articles/a
      reason: Waiting for copy
`)
	cfg, err := contracts.LoadConfig(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	pass, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	run := func(p *contracts.Pass) *contracts.Report {
		t.Helper()
		r, err := contracts.Run(p, contracts.RunOptions{Analyzers: []string{"seo"}})
		if err != nil || len(r.Errors) != 0 {
			t.Fatalf("report: %+v, %v", r, err)
		}
		return r
	}
	if r := run(pass); len(r.Diagnostics) != 1 || r.Diagnostics[0].RuleID != contracts.RuleSEOCoverage || r.Deferred[0].Status != "unverified" {
		t.Fatal(r)
	}
	check := func() *contracts.Report {
		t.Helper()
		a, err := Audit(pass, srv.URL, []string{"/extra"})
		if err != nil {
			t.Fatal(err)
		}
		if len(a.Pages) != 7 || a.Unexpanded != 1 {
			t.Fatalf("discovery: %+v", a)
		}
		return run(pass)
	}
	r := check()
	if r.Deferred[0].Status != "open" {
		t.Fatal(r.Deferred)
	}
	want := map[string]bool{
		contracts.RuleSEOTitle + "/unlinked": true, contracts.RuleSEOCanonical + "/unlinked": true,
		contracts.RuleSEOSitemap + "/unlinked": true, contracts.RuleSEOSitemap + "/linked": true,
		contracts.RuleSEOSitemap + "/extra": true, contracts.RuleSEOIndexing + "/articles/a": true,
		contracts.RuleSEOUnreachable + "/gated": true,
	}
	for _, d := range r.Diagnostics {
		if d.RuleID == contracts.RuleSEOCoverage && d.Severity == contracts.SeverityInfo {
			continue
		}
		key := d.RuleID + d.Evidence["route"]
		if !want[key] {
			t.Errorf("unexpected finding %s %s", key, d.Message)
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Errorf("missing findings %v", want)
	}
	fixed.Store(true)
	if r = check(); r.PendingDeferrals() != 0 || r.Passed() {
		t.Fatal("exact page fix should only clear the deferred error")
	}
	write("main.go", "package main\nfunc wire(){}")
	stale, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r = run(stale); r.Deferred[0].Status != "unverified" {
		t.Fatal("stale audit credited")
	}
}

func TestTechnicalSEO(t *testing.T) {
	for _, bad := range []string{"ftp://example.org", "http://user:secret@example.org", "https://example.org/foo", "//example.org"} {
		if _, err := newSite(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, bad := range []string{"//away.invalid", "/../outside", "/p#heading", "https://away.invalid"} {
		if _, err := cleanPath(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	body := "User-agent: BadBot\nDisallow: /\nUser-agent: *\nDisallow: /shop*\nAllow: /shop/public$\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer server.Close()
	s, _ := newSite(server.URL)
	if !s.robots() || !s.allowed("/") || s.allowed("/shop") || !s.allowed("/shop/public") || s.allowed("/shop/public/test") {
		t.Fatal("crawler rules")
	}
	for _, invalid := range []string{"<html>fallback</html>", "User-agent: *", "User-agent: *\nDisallow: /\nSitemap: not-a-url"} {
		body = invalid
		if s.robots() {
			t.Fatal("accepted invalid robots file")
		}
	}
	body = "<html>fallback</html>"
	if s.sitemap() {
		t.Fatal("accepted invalid sitemap")
	}
	if !noIndex([]string{"FOLLOW, NOINDEX"}) || noIndex([]string{"index,follow"}) {
		t.Fatal("robots meta")
	}
	s.origin = "https://example.org"
	for _, invalid := range []string{"", "/p", "https://elsewhere.example/p", "https://example.org/wrong", "https://example.org/p#fragment"} {
		if s.canonical("/p", []string{invalid}) {
			t.Errorf("accepted %q", invalid)
		}
	}

}

func TestVerifyMountedExample(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	const public = "https://pages.example/gofastr/"
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/audit/pages", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"basePath":"/gofastr","pages":["/"]}`)
	})
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "User-agent: *\nAllow: /\nSitemap: "+public+"sitemap.xml\n")
	})
	mux.HandleFunc("/sitemap.xml", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<urlset><url><loc>"+public+"</loc></url></urlset>")
	})
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html lang="en"><head><title>Example</title>
<meta name="description" content="Example site"><link rel="canonical" href="`+public+`"></head>
<body><main><h1>Example</h1><p>Public home page</p><div><button></button></div></main></body></html>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	pass, err := contracts.NewPass(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", pass.Root)
	audit, err := Verify(pass, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.Pages) != 1 || audit.Pages[0].Path != "/" || len(audit.Pages[0].Checks) != 6 {
		t.Fatalf("incorrect mounted paths %+v", audit)
	}
	for id, ok := range audit.Pages[0].Checks {
		if !ok {
			t.Errorf("failed %s", id)
		}
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"accessibility"}})
	if err != nil || report.Only(contracts.RuleAxeViolation).Passed() {
		t.Fatalf("missing unnamed button violation: %v, %v", report, err)
	}
}
