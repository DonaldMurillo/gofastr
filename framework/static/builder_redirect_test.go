package static

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	coreapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func TestExportNormalizesBasePath(t *testing.T) {
	site := coreapp.NewApp("Redirect base path")
	site.Register("/about", &homeScreen{}, nil)
	site.Redirect("/old", "/about")
	for _, tc := range []struct{ name, base, prefix string }{
		{"apex", "", ""},
		{"root-slash", "/", ""},
		{"subpath-trailing-slash", "/docs/v1/", "/docs/v1"},
		{"subpath", "/docs/v1", "/docs/v1"},
		{"dollar-in-segment", "/docs$2026", "/docs$2026"},
		{"unicode-segment", "/café", "/café"},
		{"escaped-segment", "/caf%C3%A9", "/caf%C3%A9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := t.TempDir()
			b := &Builder{Host: uihost.New(site), OutDir: out, BasePath: tc.base}
			if _, err := b.Build(context.Background()); err != nil {
				t.Fatalf("Build: %v", err)
			}
			want := tc.prefix + "/old " + tc.prefix + "/about/ 308\n"
			if got := readOut(t, out, "_redirects"); got != want {
				t.Errorf("_redirects = %q, want %q", got, want)
			}
			if got := readOut(t, out, "old/index.html"); !strings.Contains(got, `href="`+tc.prefix+`/about/"`) {
				t.Error("redirect fallback did not use the normalized base path")
			}
			if got := readOut(t, out, "about/index.html"); !strings.Contains(got, `"`+tc.prefix+`/__gofastr/`) {
				t.Error("page assets did not use the normalized base path")
			}
			if b.BasePath != tc.base {
				t.Errorf("Build changed BasePath to %q", b.BasePath)
			}
		})
	}
}

func TestExportRefusesInvalidBasePath(t *testing.T) {
	site := coreapp.NewApp("Redirect base path")
	site.Register("/about", &homeScreen{}, nil)
	site.Redirect("/old", "/about")
	for _, tc := range []struct{ name, base string }{
		{"relative", "docs"},
		{"absolute-url", "https://example.test/docs"},
		{"authority", "//docs"},
		{"two-slashes", "//"},
		{"empty-interior-segment", "/docs//v1"},
		{"extra-trailing-slash", "/docs//"},
		{"dot-segment", "/docs/./v1"},
		{"parent-segment", "/docs/../v1"},
		{"escaped-dot-segment", "/docs/%2e/v1"},
		{"escaped-parent-segment", "/docs/%2e%2e/v1"},
		{"escaped-slash", "/docs%2Fv1"},
		{"backslash", `/docs\v1`},
		{"escaped-backslash", "/docs%5cv1"},
		{"control", "/docs\x1fv1"},
		{"escaped-control", "/docs%7fv1"},
		{"space", "/my docs"},
		{"unicode-space", "/my\u00a0docs"},
		{"query", "/docs?lang=en"},
		{"fragment", "/docs#start"},
		{"attribute-delimiter", `/my"docs`},
		{"script-delimiter", "/my'docs"},
		{"srcset-delimiter", "/my,docs"},
		{"html-reference", "/docs&amp;more"},
		{"redirect-wildcard", "/docs/*"},
		{"redirect-placeholder", "/docs/:section"},
		{"bad-escape", "/docs%xy"},
		{"invalid-utf8", "/docs%ff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := filepath.Join(t.TempDir(), "site")
			_, err := (&Builder{Host: uihost.New(site), OutDir: out, BasePath: tc.base}).Build(context.Background())
			want := fmt.Sprintf(invalidBasePath, tc.base)
			if err == nil || err.Error() != want {
				t.Fatalf("Build error = %v, want %q", err, want)
			}
			if _, err := os.Stat(out); !os.IsNotExist(err) {
				t.Errorf("output directory must not be created: stat returned %v", err)
			}
		})
	}
}

// TestExportWritesRedirectPages: a static host has no Redirect route to
// answer /old, so an inbound link to it would land on 404.html. Each
// exact redirect gets a page at its path that sends the browser on with
// a meta refresh and a plain link, under the export's own CSP (no
// script, no style), and a _redirects line for the hosts that read one
// (Netlify, Cloudflare Pages: the ones _headers already targets) to
// answer with a real 308. A pattern redirect has no single path to
// write; it is logged as skipped.
func TestExportWritesRedirectPages(t *testing.T) {
	buf := captureSlog(t)
	a := coreapp.NewApp("Redirects")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Register("/products/:slug", &productScreen{}, nil)
	a.Redirect("/old", "/about")
	a.Redirect("/older", "/old")              // a chain resolves to its end
	a.Redirect("/api-doc", "/api/v1?x=1&y=2") // not an exported page
	a.Redirect("/products/alpha", "/about")   // shadows one StaticPaths page, as live
	a.RedirectPattern("/legacy/:id", "/products/:id")

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: "/site"}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, from := range []string{"old", "older", "products/alpha"} {
		page := readOut(t, out, from+"/index.html")
		for _, want := range []string{
			`<meta http-equiv="refresh" content="0; url=/site/about/">`,
			`href="/site/about/"`,
			`http-equiv="Content-Security-Policy"`,
			`<meta name="robots" content="noindex">`,
			`<html lang="`,
			"<title>",
		} {
			if !strings.Contains(page, want) {
				t.Errorf("%s/index.html lacks %s:\n%s", from, want, page)
			}
		}
		for _, banned := range []string{"<script", "<style", "style="} {
			if strings.Contains(page, banned) {
				t.Errorf("%s/index.html carries %s, which the export's CSP refuses:\n%s", from, banned, page)
			}
		}
	}
	if page := readOut(t, out, "api-doc/index.html"); !strings.Contains(page, `url=/site/api/v1?x=1&amp;y=2"`) {
		t.Errorf("the redirect to a non-page target lost its path or query:\n%s", page)
	}
	if slices.Contains(res.Pages, "/products/alpha") || slices.Contains(res.Pages, "/old") {
		t.Errorf("Result.Pages lists a redirected path: %v", res.Pages)
	}
	if _, err := os.Stat(filepath.Join(out, "products", "alpha", "llm.md")); !os.IsNotExist(err) {
		t.Error("llm.md written for a path a redirect takes")
	}
	if page := readOut(t, out, "products/beta/index.html"); strings.Contains(page, `http-equiv="refresh"`) {
		t.Error("the unshadowed StaticPaths page became a redirect")
	}
	rules := readOut(t, out, "_redirects")
	for _, want := range []string{
		"/site/old /site/about/ 308\n",
		"/site/older /site/about/ 308\n",
		"/site/products/alpha /site/about/ 308\n",
	} {
		if !strings.Contains(rules, want) {
			t.Errorf("_redirects lacks %q:\n%s", want, rules)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "legacy")); !os.IsNotExist(err) {
		t.Error("a pattern redirect wrote a file")
	}
	if logged := buf.String(); !strings.Contains(logged, "/legacy/:id") {
		t.Errorf("the skipped pattern redirect was not logged:\n%s", logged)
	}
}

func TestExportWritesEscapedRedirectAtRequestPath(t *testing.T) {
	a := coreapp.NewApp("EscapedRedirect")
	a.Register("/new", &homeScreen{}, nil)
	a.Register("/:id", &keyedScreen{paths: []map[string]string{{"id": "café"}}}, nil)
	a.Redirect("/caf%C3%A9", "/new")

	out := t.TempDir()
	res, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if slices.Contains(res.Pages, "/café") {
		t.Errorf("Result.Pages lists the redirected path: %v", res.Pages)
	}
	if page := readOut(t, out, "café/index.html"); !strings.Contains(page, `<meta http-equiv="refresh" content="0; url=/new/">`) {
		t.Error("the file a static host serves for /caf%C3%A9/ is not the redirect stub")
	}
	if _, err := os.Stat(filepath.Join(out, "caf%C3%A9")); !os.IsNotExist(err) {
		t.Errorf("an escaped redirect should not leave a stub at the literal escaped filename; stat: %v", err)
	}
	if rules := readOut(t, out, "_redirects"); rules != "/caf%C3%A9 /new/ 308\n" {
		t.Errorf("_redirects = %q", rules)
	}
}

func TestExportSkipsRedirectToDecodedUnsafeTarget(t *testing.T) {
	a := coreapp.NewApp("UnsafeRedirect")
	a.Register("/", &homeScreen{}, nil)
	a.RedirectPattern("/out/{rest...}", "/{rest...}")
	a.Redirect("/via-pattern", "/out/%2F%2Fevil.com")
	a.Redirect("/loop", "/loop?x=1")

	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if rules := readOut(t, out, "_redirects"); rules != "/via-pattern /out/%2F%2Fevil.com 308\n" {
		t.Errorf("SECURITY: [static] _redirects = %q; a redirect whose target decodes to //evil.com must stop "+
			"at the last safe hop, the same as the live server", rules)
	}
	if _, err := os.Stat(filepath.Join(out, "loop")); !os.IsNotExist(err) {
		t.Errorf("SECURITY: [static] a stub was written for a redirect ResolveRedirect refused; stat: %v", err)
	}
}

// TestExportNoRedirectsNoRulesFile: an app without redirects leaves no
// _redirects, not even an earlier build's in a reused OutDir, whose
// rules would keep redirecting on the host.
func TestExportNoRedirectsNoRulesFile(t *testing.T) {
	a := coreapp.NewApp("NoRedirects")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "_redirects"), []byte("/ /gone 308\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Builder{Host: uihost.New(a), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "_redirects")); !os.IsNotExist(err) {
		t.Error("_redirects written for an app with no redirects")
	}
}

// TestStaticSourceIndexHTMLCopied: an index.html in the static source
// is a file like any other unless the build rendered a page at that
// path; only that one is refused, and the refusal is logged.
func TestStaticSourceIndexHTMLCopied(t *testing.T) {
	for _, viaFS := range []bool{false, true} {
		name := "dir"
		if viaFS {
			name = "fs"
		}
		t.Run(name, func(t *testing.T) {
			src := t.TempDir()
			for rel, body := range map[string]string{
				"index.html":            "user root",
				"guide/index.html":      "user guide",
				"about/index.html":      "user about",
				"guide/deep/index.html": "user deep",
			} {
				if err := os.MkdirAll(filepath.Dir(filepath.Join(src, rel)), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(src, rel), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a := coreapp.NewApp("StaticIndex")
			a.Register("/", &homeScreen{}, nil)
			a.Register("/about", &homeScreen{}, nil)
			var host *uihost.UIHost
			if viaFS {
				host = uihost.New(a)
				host.SetStaticFS(os.DirFS(src))
			} else {
				host = uihost.New(a, uihost.WithStaticDir(src))
			}
			var lines strings.Builder
			out := t.TempDir()
			b := &Builder{Host: host, OutDir: out, Logger: func(f string, args ...any) {
				fmt.Fprintf(&lines, f+"\n", args...)
			}}
			if _, err := b.Build(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := readOut(t, out, "guide/index.html"); got != "user guide" {
				t.Errorf("guide/index.html = %q, want the static source's copy", got)
			}
			if got := readOut(t, out, "guide/deep/index.html"); got != "user deep" {
				t.Errorf("guide/deep/index.html = %q, want the static source's copy", got)
			}
			for _, rel := range []string{"index.html", "about/index.html"} {
				if got := readOut(t, out, rel); strings.HasPrefix(got, "user ") {
					t.Errorf("the static source's %s replaced the rendered page", rel)
				}
			}
			if !strings.Contains(lines.String(), "/about/index.html (static source copy refused)") {
				t.Errorf("the refused index.html was not logged:\n%s", lines.String())
			}
		})
	}
}

// TestExtraDirsKeepGeneratedHostRules: an extra dir's _headers or
// _redirects at the root does not replace the files the build wrote.
// _headers carries frame-ancestors, which the page meta cannot.
func TestExtraDirsKeepGeneratedHostRules(t *testing.T) {
	a := coreapp.NewApp("HostRules")
	a.Register("/", &homeScreen{}, nil)
	a.Register("/about", &homeScreen{}, nil)
	a.Redirect("/old", "/about")
	out := t.TempDir()
	b := &Builder{Host: uihost.New(a), OutDir: out, ExtraDirs: map[string]fs.FS{
		"/": fstest.MapFS{"_headers": {Data: []byte("/*\n  X-Extra: 1\n")}, "_redirects": {Data: []byte("/x /y 301\n")}},
	}}
	if _, err := b.Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := readOut(t, out, "_headers"); !strings.Contains(got, "Content-Security-Policy:") {
		t.Errorf("an extra dir replaced the generated _headers:\n%s", got)
	}
	if got := readOut(t, out, "_redirects"); !strings.Contains(got, "/old /about/ 308") {
		t.Errorf("an extra dir replaced the generated _redirects:\n%s", got)
	}
}

// TestStaticSourceHostRulesAppend: a static-dir (or static FS) _headers
// or _redirects reaches the export, appended after the rules the build
// wrote. It was refused as a "rendered page", so an app's Cache-Control,
// HSTS or legacy redirect rules never applied (2026-10-27 bug bash
// U64). Appending keeps the generated frame-ancestors guard.
func TestStaticSourceHostRulesAppend(t *testing.T) {
	for _, viaFS := range []bool{false, true} {
		name := "dir"
		if viaFS {
			name = "fs"
		}
		t.Run(name, func(t *testing.T) {
			src := t.TempDir()
			for rel, body := range map[string]string{
				"_headers":   "/assets/*\n  Cache-Control: max-age=31536000\n",
				"_redirects": "/legacy /about 301\n",
			} {
				if err := os.WriteFile(filepath.Join(src, rel), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			a := coreapp.NewApp("HostRulesStatic")
			a.Register("/", &homeScreen{}, nil)
			a.Register("/about", &homeScreen{}, nil)
			a.Redirect("/old", "/about")
			var host *uihost.UIHost
			if viaFS {
				host = uihost.New(a)
				host.SetStaticFS(os.DirFS(src))
			} else {
				host = uihost.New(a, uihost.WithStaticDir(src))
			}
			out := t.TempDir()
			res, err := (&Builder{Host: host, OutDir: out}).Build(context.Background())
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			headers := readOut(t, out, "_headers")
			csp := strings.Index(headers, "Content-Security-Policy:")
			cache := strings.Index(headers, "Cache-Control: max-age=31536000")
			if csp < 0 || cache < csp {
				t.Errorf("_headers wants the generated block, then the app's rules:\n%s", headers)
			}
			redirects := readOut(t, out, "_redirects")
			old := strings.Index(redirects, "/old /about/ 308")
			legacy := strings.Index(redirects, "/legacy /about 301")
			if old < 0 || legacy < old {
				t.Errorf("_redirects wants the generated rules, then the app's:\n%s", redirects)
			}
			for _, asset := range res.Assets {
				if asset == "/_headers" || asset == "/_redirects" {
					t.Errorf("host rule file %s listed as a precached asset", asset)
				}
			}
		})
	}
}

// TestStaticRedirectsWithoutAppRedirects: with no app.Redirect the build
// writes no _redirects, and the static source's copies as it is.
func TestStaticRedirectsWithoutAppRedirects(t *testing.T) {
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "_redirects"), []byte("/legacy / 301\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := coreapp.NewApp("HostRulesPlain")
	a.Register("/", &homeScreen{}, nil)
	out := t.TempDir()
	if _, err := (&Builder{Host: uihost.New(a, uihost.WithStaticDir(src)), OutDir: out}).Build(context.Background()); err != nil {
		t.Fatalf("Build: %v", err)
	}
	if got := readOut(t, out, "_redirects"); got != "/legacy / 301\n" {
		t.Errorf("_redirects = %q, want the static source's file", got)
	}
}

// TestExportRouteGraphNormalizesRedirectTargets ensures gofastr-routes redirect
// fields carry the same BasePath + trailing-slash normalization as page links
// when targeting an exported page, while leaving non-page targets untouched.
func TestExportRouteGraphNormalizesRedirectTargets(t *testing.T) {
	for _, base := range []string{"", "/docs"} {
		t.Run("base="+base, func(t *testing.T) {
			a := coreapp.NewApp("RedirectGraph")
			a.Register("/", &homeScreen{}, nil)
			a.Register("/about", &homeScreen{}, nil)
			a.Redirect("/old", "/about")
			a.Redirect("/old-qs", "/about?tab=2#team")
			a.Redirect("/older", "/old")
			a.Redirect("/api-doc", "/api/v1?x=1")

			out := t.TempDir()
			if _, err := (&Builder{Host: uihost.New(a), OutDir: out, BasePath: base}).Build(context.Background()); err != nil {
				t.Fatalf("Build: %v", err)
			}
			got := readRouteGraphRedirects(t, readOut(t, out, "index.html"))
			want := map[string]string{
				base + "/old":     base + "/about/",
				base + "/old-qs":  base + "/about/?tab=2#team",
				base + "/older":   base + "/old",
				base + "/api-doc": base + "/api/v1?x=1",
			}
			for k, w := range want {
				if got[k] != w {
					t.Errorf("route %q redirect = %q, want %q (all=%v)", k, got[k], w, got)
				}
			}
		})
	}
}

func readRouteGraphRedirects(t *testing.T, page string) map[string]string {
	t.Helper()
	_, rest, ok := strings.Cut(page, `<script type="application/json" id="gofastr-routes">`)
	if !ok {
		t.Fatalf("page missing gofastr-routes block")
	}
	rawJSON, _, _ := strings.Cut(rest, `</script>`)
	var entries []struct {
		Path     string `json:"path"`
		Redirect string `json:"redirect"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &entries); err != nil {
		t.Fatalf("unmarshal gofastr-routes: %v\n%s", err, rawJSON)
	}
	got := map[string]string{}
	for _, e := range entries {
		if e.Redirect != "" {
			got[e.Path] = e.Redirect
		}
	}
	return got
}
