package runtime

// A query-less href names a screen, and the URL's query is that
// screen's in-page state (sort, page, filter live in the query string),
// so /ask stays current on /ask?page=2. The server marks it that way;
// a client navigation must not clear it. An href that carries its own
// query still needs the exact URL. A nav that holds query-carrying links
// to the same path is a tab strip whose current tab the server picks,
// so its query-less "All" tab also needs the exact URL: it stays dark
// on every filtered or paged view.

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

const activelinkQueryPage = `<!doctype html><html><head><title>activelink query</title>
  <nav aria-label="Sections">
    <a id="ask" href="/ask" data-cui-activelink>ask</a>
    <a id="all" href="/orders">all</a>
    <a id="open" href="/orders?status=open" data-cui-activelink>open</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`

func TestActiveLinkIgnoresScreenQuery(t *testing.T) {
	chromedptest.Parallel(t)
	got := activelinkMarks(t, activelinkQueryPage, []string{"ask", "all", "open"},
		[]string{"/ask?page=2", "/orders", "/orders?status=closed", "/orders?status=open", "/orders?status=open&page=2"})
	want := map[string]string{
		"/ask?page=2":                "page - -",
		"/orders":                    "- page -",
		"/orders?status=closed":      "- - -",
		"/orders?status=open":        "- - page",
		"/orders?status=open&page=2": "- - -",
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: ask/all/open marks = %q, want %q", p, got[p], w)
		}
	}
}

// activelinkMarks loads page, runs the active-link update for each
// path, and reports the aria-current of each id at that path, joined
// by spaces ("-" for none).
func activelinkMarks(t *testing.T, page string, ids, paths []string) map[string]string {
	t.Helper()
	srv := activelinkServer(t, page)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr._updateActiveLink)`),
	); err != nil {
		t.Fatalf("navigate: %v", err)
	}
	idsJS, _ := json.Marshal(ids)
	pathsJS, _ := json.Marshal(paths)
	var got map[string]string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => {
		const u = window.__gofastr._updateActiveLink;
		const out = {};
		for (const p of `+string(pathsJS)+`) {
			u(p, true);
			out[p] = `+string(idsJS)+`.map((id) => document.getElementById(id).getAttribute('aria-current') || '-').join(' ');
		}
		return out;
	})()`, &got)); err != nil {
		t.Fatal(err)
	}
	return got
}

// A static export links its pages as /about/ (the form the host serves
// without a redirect), while a link it did not rewrite (a search result,
// a widget's chrome) lands on /about. Both name one page, so either URL
// marks either link; "/" stays the root alone.
const activelinkSlashPage = `<!doctype html><html><head><title>activelink slash</title>
  <nav aria-label="Sections">
    <a id="root" href="/">home</a>
    <a id="about" href="/about/">about</a>
    <a id="docs" href="/docs">docs</a>
  </nav>
  <nav aria-label="Filters">
    <a id="all" href="/orders/">all</a>
    <a id="open" href="/orders/?status=open">open</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`

func TestActiveLinkIgnoresTrailingSlash(t *testing.T) {
	chromedptest.Parallel(t)
	got := activelinkMarks(t, activelinkSlashPage, []string{"root", "about", "docs", "all", "open"},
		[]string{"/about", "/about/", "/docs/", "/", "/about/team", "/orders", "/orders?status=open", "/orders/?status=open"})
	want := map[string]string{
		"/about":      "- page - - -",
		"/about/":     "- page - - -",
		"/docs/":      "- - page - -",
		"/":           "page - - - -",
		"/about/team": "- - - - -",
		// A tab strip keeps its rule across the slash: the query tab is
		// current, never its query-less sibling.
		"/orders":              "- - - page -",
		"/orders?status=open":  "- - - - page",
		"/orders/?status=open": "- - - - page",
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: root/about/docs/all/open marks = %q, want %q", p, got[p], w)
		}
	}
}

// The server marked the query-less "All" tab current on a paged view
// (/orders?page=2: a host that resolved its menu from the path alone).
// In a tab strip "All" is current only at its exact URL, so the sweep
// clears that mark even though no other tab names the URL: at load, and
// in markup a navigation just swapped in. Before the fix the mark stayed,
// since the sweep cleared a tab only when another tab matched.
const activelinkPagedPage = `<!doctype html><html><head><title>activelink paged</title>
  <main id="main"><nav aria-label="Orders">
    <a id="all" href="/orders" data-cui-activelink aria-current="page" class="is-active">all</a>
    <a id="open" href="/orders?status=open" data-cui-activelink>open</a>
  </nav></main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`

func TestActiveLinkClearsAllTabOnPagedView(t *testing.T) {
	chromedptest.Parallel(t)
	srv := activelinkServer(t, activelinkPagedPage)
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var atLoad, afterSwap string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/orders?page=2"),
		chromedp.WaitVisible(chromedp.ID(`main`)),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.activelink`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.getElementById('all').getAttribute('aria-current') || '-'`, &atLoad),
		chromedptest.EvalInto(`(() => {
			const all = document.getElementById('all');
			all.setAttribute('aria-current', 'page');
			window.__gofastr._updateActiveLink('/orders?page=2', true, null, document.getElementById('main'));
			return all.getAttribute('aria-current') || '-';
		})()`, &afterSwap),
	); err != nil {
		t.Fatal(err)
	}
	if atLoad != "-" {
		t.Errorf("load sweep on /orders?page=2 left the All tab marked %q, want none", atLoad)
	}
	if afterSwap != "-" {
		t.Errorf("a navigation's fresh markup kept the All tab marked %q on /orders?page=2, want none", afterSwap)
	}
}

// The fragment is no part of a link's page: a tab linking
// /orders?status=open#details is current on /orders?status=open. Before
// the fix its key kept #details and no tab was ever current.
const activelinkFragmentPage = `<!doctype html><html><head><title>activelink fragment</title>
  <nav aria-label="Orders">
    <a id="all" href="/orders#list">all</a>
    <a id="open" href="/orders?status=open#details">open</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`

func TestActiveLinkIgnoresFragment(t *testing.T) {
	chromedptest.Parallel(t)
	got := activelinkMarks(t, activelinkFragmentPage, []string{"all", "open"},
		[]string{"/orders", "/orders?status=open", "/orders?page=2"})
	want := map[string]string{
		"/orders":             "page -",
		"/orders?status=open": "- page",
		"/orders?page=2":      "- -",
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: all/open marks = %q, want %q", p, got[p], w)
		}
	}
}

// A ? inside the fragment is no query: /orders#details?spec names the
// /orders screen, so it is current on /orders?page=2 like /orders.
// Before the fix the screen test read the whole href and its ? kept the
// link dark on every paged view.
const activelinkFragmentQueryPage = `<!doctype html><html><head><title>activelink fragment query</title>
  <nav aria-label="Sections">
    <a id="details" href="/orders#details?spec">details</a>
    <a id="ask" href="/ask">ask</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`

func TestActiveLinkFragmentQuestionIsNoQuery(t *testing.T) {
	chromedptest.Parallel(t)
	got := activelinkMarks(t, activelinkFragmentQueryPage, []string{"details", "ask"},
		[]string{"/orders?page=2", "/orders", "/ask"})
	want := map[string]string{
		"/orders?page=2": "page -",
		"/orders":        "page -",
		"/ask":           "- page",
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: details/ask marks = %q, want %q", p, got[p], w)
		}
	}
}

// A link resolves against the page being matched, as the browser follows
// it: a query-only href keeps the page's path, a dot segment collapses,
// and the query is spelled as URL.search spells it. ?status=open was
// resolved against the origin root and /search?q=café kept its raw é,
// so neither was ever current.
const activelinkResolvePage = `<!doctype html><html><head><meta charset="utf-8"><title>activelink resolve</title>
  <nav aria-label="Sections">
    <a id="open" href="?status=open">open</a>
    <a id="all" href="/orders">all</a>
    <a id="cafe" href="/search?q=café">café</a>
    <a id="here" href="/docs/../here">here</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`

func TestActiveLinkResolvesHrefsLikeTheBrowser(t *testing.T) {
	chromedptest.Parallel(t)
	got := activelinkMarks(t, activelinkResolvePage, []string{"open", "all", "cafe", "here"},
		[]string{"/orders?status=open", "/orders", "/search?q=caf%C3%A9", "/here"})
	want := map[string]string{
		"/orders?status=open": "page - - -",
		"/orders":             "- page - -",
		"/search?q=caf%C3%A9": "- - page -",
		"/here":               "- - - page",
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: open/all/cafe/here marks = %q, want %q", p, got[p], w)
		}
	}
}

// A link's key is its URL as the browser parses it: /orders// is not
// /orders, and a space before the #fragment is part of the query
// (?status=open%20), not trimmed off. Before the fix the key dropped the
// fragment before parsing, so the parser trimmed the space and the
// spaced tab shared the open tab's URL, and the path went through the
// slash rule twice, so /orders// lost both slashes and matched /orders.
const activelinkKeyPage = `<!doctype html><html><head><title>activelink key</title>
  <nav aria-label="Sections">
    <a id="dbl" href="/orders//">orders</a>
  </nav>
  <nav aria-label="Filters">
    <a id="open" href="/orders?status=open">open</a>
    <a id="spaced" href="/orders?status=open #x">spaced</a>
  </nav>
  <main id="main">ready</main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`

func TestActiveLinkKeysTheParsedURL(t *testing.T) {
	chromedptest.Parallel(t)
	got := activelinkMarks(t, activelinkKeyPage, []string{"dbl", "open", "spaced"},
		[]string{"/orders?page=2", "/orders?status=open", "/orders?status=open%20"})
	want := map[string]string{
		"/orders?page=2":         "- - -",
		"/orders?status=open":    "- page -",
		"/orders?status=open%20": "- - page",
	}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: dbl/open/spaced marks = %q, want %q", p, got[p], w)
		}
	}
}
