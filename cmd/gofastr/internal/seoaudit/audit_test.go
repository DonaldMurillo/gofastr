package seoaudit

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/contracts"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
)

func TestBrowserSEO(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	var fixed atomic.Bool
	mux := browserFixture(&fixed)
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
	if r := runSEOReport(t, pass); len(r.Diagnostics) != 1 || r.Diagnostics[0].RuleID != contracts.RuleSEOCoverage || r.Deferred[0].Status != "unverified" {
		t.Fatal(r)
	}
	check := func() *contracts.Report {
		t.Helper()
		return runBrowserAudit(t, pass, srv.URL)
	}
	r := check()
	if r.Deferred[0].Status != "open" {
		t.Fatal(r.Deferred)
	}
	checkBrowserFindings(t, r)
	fixed.Store(true)
	if r = check(); r.PendingDeferrals() != 0 || r.Passed() {
		t.Fatal("exact page fix should only clear the deferred error")
	}
	write("main.go", "package main\nfunc wire(){}")
	stale, err := contracts.NewPass(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if r = runSEOReport(t, stale); r.Deferred[0].Status != "unverified" {
		t.Fatal("stale audit credited")
	}
}

func TestCrawlerEncodings(t *testing.T) {
	body := "User-agent: *\nDisallow: /café*$\nDisallow: /%7Enews\nDisallow: /a%2fb$\nDisallow: /x%2A$\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer server.Close()
	encoded, _ := newSite(server.URL)
	if !encoded.robots() {
		t.Fatal("invalid robots directives")
	}
	for path, want := range map[string]bool{"/caf%C3%A9": false, "/caf%c3%a9/menu": false, "/~news": false, "/%7enews": false, "/a%2Fb": false, "/a/b": true, "/x%2A": false, "/xy": true} {
		if got := encoded.allowed(path); got != want {
			t.Errorf("allowed(%q) = %v, want %v", path, got, want)
		}
	}
	for _, tag := range []string{"otherbot:noindex", "otherbot: noindex, nofollow", "max-image-preview:none", "max-image-preview: none"} {
		if noIndex([]string{tag}) {
			t.Errorf("misread %q as noindex", tag)
		}
	}
	for _, tag := range []string{"googlebot:noindex", "Googlebot:NONE, follow", "max-image-preview:none,noindex", "otherbot:follow\ngooglebot:noindex"} {
		if !noIndex([]string{tag}) {
			t.Errorf("missed %q", tag)
		}
	}
}

func TestTechnicalSEO(t *testing.T) {
	body := "User-agent: BadBot\nDisallow: /\nUser-agent: *\nDisallow: /shop*\nAllow: /shop/public$\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, body) }))
	defer server.Close()
	s, _ := newSite(server.URL)
	if !s.robots() || !s.allowed("/") || s.allowed("/shop") || !s.allowed("/shop/public") || s.allowed("/shop/public/test") {
		t.Fatal("crawler rules")
	}
	body = "User-agent: *\nAllow: /\nUser-agent: Googlebot\nDisallow: /hidden"
	specific, _ := newSite(server.URL)
	if !specific.robots() || specific.allowed("/hidden") || !specific.allowed("/other") {
		t.Fatal("Googlebot-specific exclusion ignored")
	}
	normalized, err := newSite("http://LOCALHOST:80")
	if err != nil || normalized.base != "http://localhost" {
		t.Fatalf("origin: %v %v", normalized, err)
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
	checkRobotsSitemapLines(t, s, &body)
}

func checkRobotsSitemapLines(t *testing.T, s *site, body *string) {
	t.Helper()
	const prod, local = "https://example.org", "http://127.0.0.1:8080"
	for _, c := range []struct {
		origin, lines string
		want          bool
	}{
		{prod, "Sitemap: https://example.org/sitemap.xml\nSitemap: https://example.org/news.xml", true},
		{prod, "Sitemap: https://cdn.example.net/maps/index.xml?site=1", true},
		{prod, "Sitemap: https://news.example.com/sitemap.xml", true},
		{prod, "Sitemap: https://news.example.com/sitemap.xml?edition=1", true},
		{prod, "Sitemap: http://localhost:8080/sitemap.xml", false},
		{prod, "Sitemap: http://localhost:8080/sitemap-index.xml", false},
		{prod, "Sitemap: http://[::1]/news.xml", false},
		{prod, "Sitemap: https://example.org/sitemap.xml?stale=1", false},
		{prod, "Sitemap: http://example.org/sitemap.xml", false},
		{prod, "Sitemap: https://EXAMPLE.org:8443/sitemap.xml", false},
		{prod, "Sitemap: https://user:pass@example.org/news.xml", false},
		{prod, "Sitemap: /news.xml", false},
		{local, "Sitemap: http://127.0.0.1:8080/sitemap.xml\nSitemap: http://127.0.0.1:8080/news.xml", true},
		{local, "Sitemap: http://127.0.0.1:9090/news.xml", false},
		{local, "Sitemap: https://127.0.0.1:8080/sitemap.xml", false},
		{"", "Sitemap: " + s.base + "/news.xml", true},
		{"", "Sitemap: http://localhost:1/news.xml", false},
	} {
		s.origin, *body = c.origin, "User-agent: *\nAllow: /\n"+c.lines
		if got := s.robots(); got != c.want {
			t.Errorf("origin %q, robots with %q valid = %v, want %v", c.origin, c.lines, got, c.want)
		}
	}
}

func browserPass(t *testing.T) *contracts.Pass {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := contracts.NewPass(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSEOAssetFingerprint(t *testing.T) {
	pass := browserPass(t)
	for _, file := range []string{"index.html", "robots.txt", "sitemap.xml"} {
		path := filepath.Join(pass.Root, file)
		source := func(content string) string {
			t.Helper()
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			p, err := contracts.NewPass(pass.Root, contracts.DefaultConfig())
			if err != nil {
				t.Fatal(err)
			}
			return p.SEOSource()
		}
		if source("first") == source("other") {
			t.Errorf("same-length edit of %s kept stale evidence", file)
		}
	}
}

func TestSEOTracksLinkedHTML(t *testing.T) {
	root := browserPass(t).Root
	target := filepath.Join(root, "index.page")
	if err := os.Symlink("index.page", filepath.Join(root, "index.html")); err != nil {
		t.Skip(err)
	}
	fingerprint := func(text string) string {
		t.Helper()
		if err := os.WriteFile(target, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		p, err := contracts.NewPass(root, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.SEOSource()
	}
	if before, after := fingerprint("first"), fingerprint("other"); before == "" || after == "" || before == after {
		t.Fatal("linked HTML must be included in audit evidence")
	}
	for _, dest := range []string{"missing.page", filepath.Join(t.TempDir(), "external.page")} {
		if err := os.Symlink(dest, filepath.Join(root, filepath.Base(dest)+".html")); err != nil {
			t.Fatal(err)
		}
		if fingerprint("valid") == "" {
			t.Errorf("unservable link to %q invalidated entire project", dest)
		}
	}
}

func TestIsolatedPublicPages(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/audit/pages", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"pages":["/","/private"]}`) })
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "session", Value: "demo", Path: "/"})
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html lang="en"><head><title>Home</title></head><body><main><h1>Home</h1><p>Public</p><div><a href="/file.zip">Download</a><a href="/archive.zip">Archive</a></div></main></body></html>`)
	})
	mux.HandleFunc("/private", func(w http.ResponseWriter, r *http.Request) {
		if _, err := r.Cookie("session"); err == nil {
			t.Error("cookie crossed page boundary")
		}
		http.Error(w, "private", 403)
	})
	mux.HandleFunc("/archive.zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/zip")
		fmt.Fprint(w, "content")
	})
	mux.HandleFunc("/file.zip", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", "attachment; filename=file.zip")
		w.Header().Set("Content-Type", "application/octet-stream")
		fmt.Fprint(w, "content")
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := browserPass(t)
	a, err := AuditInto(p, srv.URL, nil, t.TempDir())
	if err != nil || len(a.Pages) != 2 || a.Pages[1].Problem == "" {
		t.Fatalf("anonymous audit: %+v %v", a, err)
	}
}

func TestFailedPageIsAFinding(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	html := func(open, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<!doctype html>`+open+`<head><title>Page</title></head><body><main><h1>Page</h1>`+body+`</main></body></html>`)
		}
	}
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/audit/pages", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"pages":["/","/empty","/nocontent","/busy"]}`)
	})
	mux.HandleFunc("/{$}", html(`<html lang="en">`, `<p>Public</p><div><a href="/gone">Gone</a></div>`))
	mux.HandleFunc("/empty", status(http.StatusInternalServerError))
	mux.HandleFunc("/nocontent", status(http.StatusNoContent))
	mux.HandleFunc("/gone", status(http.StatusNotFound))
	mux.HandleFunc("/busy", html(`<html lang="en" aria-busy="true">`, ""))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	a, err := AuditInto(browserPass(t), srv.URL, nil, t.TempDir())
	if err != nil {
		t.Fatalf("one failed page stopped the crawl: %v", err)
	}
	got := map[string]string{}
	for _, page := range a.Pages {
		got[page.Path] = page.Problem
	}
	if len(got) != 5 || got["/"] != "" {
		t.Fatalf("pages = %q", got)
	}
	for path, want := range map[string]string{"/empty": "ERR_HTTP_RESPONSE_CODE_FAILURE", "/nocontent": "ERR_ABORTED", "/gone": "ERR_HTTP_RESPONSE_CODE_FAILURE", "/busy": "page ready not reached"} {
		if !strings.Contains(got[path], want) {
			t.Errorf("%s problem = %q, want %q", path, got[path], want)
		}
	}
	browser, lose, err := axetest.NewBrowserContext(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer lose()
	mux.HandleFunc("/lost", func(w http.ResponseWriter, r *http.Request) { lose() })
	site, _ := newSite(srv.URL)
	if page, _, err := site.visit(browser, "/lost", true); err == nil {
		t.Fatalf("a lost browser was recorded as a page problem: %+v", page)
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
	pass := browserPass(t)
	t.Setenv("GOFASTR_AXE_COVERAGE_DIR", pass.Root)
	audit, err := Audit(pass, srv.URL, nil)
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
	if _, err := Audit(pass, srv.URL, nil); err != nil {
		t.Fatal(err)
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"accessibility"}})
	if err != nil || report.Only(contracts.RuleAxeViolation).Passed() {
		t.Fatalf("missing unnamed button violation: %v, %v", report, err)
	}
}

// This signed-out page intentionally opts out of search indexing. Its
// users still experience the delayed response, jumping hero and slow key.
func TestBrowserVitals(t *testing.T) {
	if testing.Short() {
		t.Skip("requires Chrome")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(2600 * time.Millisecond)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>Demo</title>
<meta name="robots" content="noindex">
<style>body{margin:0} main{height:45vh;background:navy;color:white}</style></head>
<body><main><h1>Demo</h1><p>Try a keyboard interaction.</p><button>Example</button></main>
<script>
requestAnimationFrame(()=>requestAnimationFrame(()=>{
  document.querySelector('main').style.marginTop='40vh';
}));
document.addEventListener('keydown',e=>{
  if (e.key==='Tab') {
    const end=performance.now()+275;
    while(performance.now()<end){}
    document.body.style.background='silver';
  }
});
</script></body></html>`)
	}))
	defer server.Close()
	pass := browserPass(t)
	audit, err := Audit(pass, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.Pages) != 1 || !audit.Pages[0].Excluded {
		t.Fatalf("unexpected pages: %+v", audit.Pages)
	}
	v := audit.Pages[0].Vitals
	if v == nil || v.LCPMillis == nil || v.CLS == nil || v.INPMillis == nil {
		t.Fatalf("missing measurements: %+v", v)
	}
	t.Logf("LCP %.1f ms, CLS %.4f, INP %.1f ms", *v.LCPMillis, *v.CLS, *v.INPMillis)
	if *v.LCPMillis <= 2500 || *v.CLS <= 0.1 || *v.INPMillis <= 200 {
		t.Fatal("missed a deliberately slow or unstable interaction")
	}
	report, err := contracts.Run(pass, contracts.RunOptions{Analyzers: []string{"seo"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{contracts.RuleSEOLCP, contracts.RuleSEOCLS, contracts.RuleSEOINP} {
		only := report.Only(id)
		if only.Passed() || len(only.Diagnostics) != 1 || only.Diagnostics[0].Evidence["value"] == "" {
			t.Errorf("expected %s error with measurement, got %+v", id, only)
		}
	}
}

func browserFixture(fixed *atomic.Bool) http.Handler {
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
		fmt.Fprint(w, `</head><body><main><h1>Welcome</h1><a href="/linked">Details</a><a href="/private">Dashboard</a><a href="https://external.invalid">Away</a></main></body></html>`)
	})
	return mux
}

func checkBrowserFindings(t *testing.T, r *contracts.Report) {
	t.Helper()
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
}

func TestAuditURLs(t *testing.T) {
	t.Helper()
	q := pageQueue{required: map[string]bool{}}
	q.follow(document{Routes: []string{"/posts/:id"}, Links: []string{"/files/a:b"}}, false)
	if len(q.queue) != 1 || q.queue[0] != "/files/a:b" {
		t.Fatalf("unexpected crawl queue %v", q.queue)
	}
	for _, bad := range []string{"ftp://example.org", "http://user:secret@example.org", "https://example.org/foo", "//example.org"} {
		if _, err := newSite(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	for _, bad := range []string{"//away.invalid", "/../outside", "/p#heading", "https://away.invalid"} {
		if _, err := contracts.SEOPagePath(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

func runSEOReport(t *testing.T, p *contracts.Pass) *contracts.Report {
	t.Helper()
	r, err := contracts.Run(p, contracts.RunOptions{Analyzers: []string{"seo"}})
	if err != nil || len(r.Errors) != 0 {
		t.Fatalf("report: %+v, %v", r, err)
	}
	return r
}

func runBrowserAudit(t *testing.T, pass *contracts.Pass, base string) *contracts.Report {
	t.Helper()
	a, err := Audit(pass, base, []string{"/extra"})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Pages) != 7 || a.Unexpanded != 1 {
		t.Fatalf("discovery: %+v", a)
	}
	return runSEOReport(t, pass)
}
