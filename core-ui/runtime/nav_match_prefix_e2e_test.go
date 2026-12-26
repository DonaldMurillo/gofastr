package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// navPrefixPage renders a header whose links all opt into prefix matching.
// "/docs" is the canonical no-trailing-slash form most apps register;
// "/blog/" is the trailing-slash form; "/docs-old" shares a text prefix
// with /docs but is a different section and must never light up.
func navPrefixPage(path, js string) string {
	return fmt.Sprintf(`<!doctype html><html><head><title>%s</title>
  <script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/docs/getting-started"}]</script>
  </head><body>
  <nav aria-label="Primary">
    <a id="home" href="/" data-cui-match-prefix="">Home</a>
    <a id="docs" href="/docs" data-cui-match-prefix="">Documentation</a>
    <a id="blog" href="/blog/" data-cui-match-prefix="">Blog</a>
    <a id="docsold" href="/docs-old" data-cui-match-prefix="">Archive</a>
    <!-- The sidebar shape (framework/ui.SidebarItem.MatchPath): the
         attribute's VALUE names the section the link owns, and it can
         differ from the href — an overview entry linking deep into a
         section while owning the whole section prefix. -->
    <a id="ov" href="/projects/billing/overview" data-cui-match-prefix="/projects/billing">Billing</a>
    <a id="other" href="/elsewhere" data-cui-match-prefix="/nope">Elsewhere</a>
    <a id="flag" href="/guides" data-cui-match-prefix="true">Guides</a>
  </nav>
  <main><a id="deep" href="/docs/getting-started">Getting started</a> %s</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`, path, path)
}

func navPrefixServer(t *testing.T) *httptest.Server {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	// Highlighting lives in the idle-loaded activelink module now.
	mux.HandleFunc("/__gofastr/runtime/activelink.js", func(w http.ResponseWriter, _ *http.Request) {
		src, _ := Module("activelink")
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			fmt.Fprint(w, r.URL.Path)
			return
		}
		fmt.Fprint(w, navPrefixPage(r.URL.Path, js))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A canonical href with no trailing slash must light up on descendant
// routes. Apps register "/docs", not "/docs/", so requiring the trailing
// slash made MatchPrefix silently useless for the ordinary case.
func TestMatchPrefixCanonicalHrefOnDescendant(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, blog, old, home string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/docs/getting-started"),
		chromedp.WaitVisible(chromedp.ID(`docs`)),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
		chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs),
		chromedptest.EvalInto(`document.getElementById('blog').getAttribute('aria-current')`, &blog),
		chromedptest.EvalInto(`document.getElementById('docsold').getAttribute('aria-current')`, &old),
		chromedptest.EvalInto(`document.getElementById('home').getAttribute('aria-current')`, &home),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}

	if docs != "page" {
		t.Errorf(`href="/docs" must be active on /docs/getting-started, got aria-current=%q`, docs)
	}
	if old == "page" {
		t.Errorf(`href="/docs-old" must not match /docs/getting-started — prefix matching is on path segments`)
	}
	if blog == "page" {
		t.Errorf(`href="/blog/" must not match /docs/getting-started, got aria-current=%q`, blog)
	}
	if home == "page" {
		t.Errorf(`href="/" must never be a prefix match, got aria-current=%q`, home)
	}
}

// The href's own page counts as a match, with or without the trailing
// slash on the href. Before, "/blog/" went dark on exactly /blog.
func TestMatchPrefixMatchesOwnPage(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, blog string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/docs"),
		chromedp.WaitVisible(chromedp.ID(`docs`)),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
		chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs),
	); err != nil {
		t.Fatalf("chromedp /docs: %v", err)
	}
	if docs != "page" {
		t.Errorf(`href="/docs" must be active on /docs, got aria-current=%q`, docs)
	}

	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/blog"),
		chromedp.WaitVisible(chromedp.ID(`blog`)),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
		chromedptest.EvalInto(`document.getElementById('blog').getAttribute('aria-current')`, &blog),
	); err != nil {
		t.Fatalf("chromedp /blog: %v", err)
	}
	if blog != "page" {
		t.Errorf(`href="/blog/" must be active on /blog (its own canonical page), got aria-current=%q`, blog)
	}
}

// The other half of the slash mismatch: a trailing slash on the PATH
// against a slashless href. Servers that canonicalise the other way
// (redirecting /docs to /docs/) put the runtime in exactly this state.
func TestMatchPrefixTrailingSlashPath(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, old string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/docs/"),
		chromedp.WaitVisible(chromedp.ID(`docs`)),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
		chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs),
		chromedptest.EvalInto(`document.getElementById('docsold').getAttribute('aria-current')`, &old),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if docs != "page" {
		t.Errorf(`href="/docs" must be active on /docs/, got aria-current=%q`, docs)
	}
	if old == "page" {
		t.Errorf(`href="/docs-old" must not match /docs/`)
	}
}

// Client-side navigation runs the same matcher, so a descendant reached
// without a page load has to land in the same state as a cold load.
func TestMatchPrefixAfterClientNav(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var docs, path string
	var sameDocument bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`deep`)),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
		chromedp.Evaluate[chromedp.Void](`window.__prefixNavSentinel = true`),
		// #deep points at a descendant of /docs and is NOT itself a nav
		// item, so only the prefix rule can light #docs up.
		chromedp.Click(chromedp.ID(`deep`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/docs/getting-started' && document.getElementById('docs')?.getAttribute('aria-current') === 'page'`),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`document.getElementById('docs').getAttribute('aria-current')`, &docs),
		chromedptest.EvalInto(`window.__prefixNavSentinel === true`, &sameDocument),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if path != "/docs/getting-started" {
		t.Fatalf("client nav did not reach the descendant route, at %q", path)
	}
	if !sameDocument {
		t.Fatal("the link performed a full reload instead of client navigation")
	}
	if docs != "page" {
		t.Errorf(`href="/docs" must be active after client nav to /docs/getting-started, got aria-current=%q`, docs)
	}
}

// The attribute's VALUE is the prefix when non-empty: ui.Sidebar emits
// MatchPath there, and the value can differ from the href (an overview
// link that owns a whole section). The href stays the fallback for the
func TestMatchPrefixAttributeValueWinsOverHref(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	var state map[string]any
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/projects/billing/issues/42"),
		chromedp.WaitVisible(chromedp.ID(`ov`)),
		// The idle-loaded activelink module's initial pass.
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
		chromedptest.EvalInto(`(() => ({
			ov: document.getElementById('ov').getAttribute('aria-current'),
			ovActive: document.getElementById('ov').classList.contains('active'),
			other: document.getElementById('other').getAttribute('aria-current'),
		}))()`, &state),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if state["ov"] != "page" || state["ovActive"] != true {
		t.Errorf("value-bearing match-prefix link did not light up on its section (aria-current=%v active=%v); the module must use the attribute's value as the prefix", state["ov"], state["ovActive"])
	}
	if state["other"] != nil {
		t.Errorf("link whose prefix value does not match must stay dark, got aria-current=%v", state["other"])
	}
}

func TestMatchPrefixTrueReadsAsTheBareFlag(t *testing.T) {
	chromedptest.Parallel(t)
	srv := navPrefixServer(t)
	ctx := chromedptest.Context(t, chromedptest.Reusable())

	for _, c := range []struct{ path, want string }{
		{"/guides", "page"},
		{"/guides/first-steps", "page"},
		{"/guides-old", ""},
		{"/true", ""},
	} {
		var flag string
		if err := chromedp.Do(ctx,
			chromedp.Navigate(srv.URL+c.path),
			chromedp.WaitVisible(chromedp.ID(`flag`)),
			chromedp.Poll[chromedp.Void](`typeof window.__gofastr?._updateActiveLink === 'function'`),
			chromedptest.EvalInto(`document.getElementById('flag').getAttribute('aria-current') || ''`, &flag),
		); err != nil {
			t.Fatalf("chromedp %s: %v", c.path, err)
		}
		if flag != c.want {
			t.Errorf(`href="/guides" with data-cui-match-prefix="true" on %s: aria-current=%q, want %q`, c.path, flag, c.want)
		}
	}
}
