package runtime

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

const (
	navLanded        = `location.pathname === '/settings' && !!(window.__gofastr && window.__gofastr._navigated)`
	activelinkLoaded = `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.activelink)`
)

func ariaCurrent(id string) string {
	return fmt.Sprintf(`document.getElementById(%q).getAttribute('aria-current') || ''`, id)
}

func activelinkSite(t *testing.T, body string) string {
	t.Helper()
	return newRuntimeSite(t, pageRoute("/", body))
}

func assertActiveLinkMarks(t *testing.T, body string, ids []string, paths []string, want map[string]string) {
	t.Helper()
	tab := openTab(t, activelinkSite(t, body)+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(`window.__gofastr && window.__gofastr._updateActiveLink`)
	idsJS, _ := json.Marshal(ids)
	pathsJS, _ := json.Marshal(paths)
	var got map[string]string
	tab.evalJSON(`(() => {
		const u = window.__gofastr._updateActiveLink, out = {};
		for (const p of `+string(pathsJS)+`) {
			u(p, true);
			out[p] = `+string(idsJS)+`.map((id) => document.getElementById(id).getAttribute('aria-current') || '-').join(' ');
		}
		return out;
	})()`, &got)
	for p, w := range want {
		if got[p] != w {
			t.Errorf("at %s: %v marks = %q, want %q", p, ids, got[p], w)
		}
	}
}

func mountHeldActiveLink(mux *http.ServeMux, hold <-chan struct{}) {
	mux.HandleFunc("/__gofastr/runtime/activelink.js", func(w http.ResponseWriter, r *http.Request) {
		if hold != nil {
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
		}
		src, _ := Module("activelink")
		writeJS(w, src)
	})
}

func activelinkSweepURL(t *testing.T, hold <-chan struct{}) string {
	t.Helper()
	return newRuntimeServer(t, func(mux *http.ServeMux) {
		mountHeldActiveLink(mux, hold)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", r.URL.Path)
				body := r.URL.Path
				if r.URL.Path == "/settings" {
					body += `<nav aria-label="Settings"><a id="fresh" href="/settings/profile" data-cui-activelink aria-current="page">Profile</a></nav>`
				}
				writeHTML(w, body)
				return
			}
			orders, settings := "", ""
			if r.URL.Path == "/orders" {
				orders = ` aria-current="page"`
			} else if r.URL.Path == "/settings" {
				settings = ` aria-current="page"`
			}
			writeHTML(w, htmlDoc("<title>"+r.URL.Path+"</title>", fmt.Sprintf(`
  <nav aria-label="Sidebar">
    <a id="orders" href="/orders"%s data-cui-activelink>Orders</a>
    <a id="settings" href="/settings"%s data-cui-activelink>Settings</a>
  </nav>
  <main id="main"><a id="go-settings" href="/settings">Go to settings</a> %s</main>
  <script>window.__gofastr_routes = [{path: "/orders"}, {path: "/settings"}];</script>`, orders, settings, r.URL.Path)))
		})
	})
}

func activelinkSkipURL(t *testing.T) string {
	t.Helper()
	page := htmlDoc(`<title>activelink</title><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/other"}]</script>`, `
  <nav aria-label="Primary">
    <a id="home" href="/">Home</a>
    <a id="other" href="/other">Other</a>
    <a id="pinned" href="/somewhere" data-cui-activelink-skip aria-current="location" class="active">Pinned</a>
    <a id="bare" href="/elsewhere" data-cui-activelink-skip>Bare</a>
  </nav>
  <div data-hui-rail data-hui-rail-observe="main">
    <nav aria-label="On this page">
      <a id="rail1" href="#s1" aria-current="true" class="is-active">Section one</a>
      <a id="rail2" href="#s2">Section two</a>
    </nav>
  </div>
  <nav aria-label="pagination">
    <a id="page1" href="?page=1" aria-current="page">1</a>
    <a id="page2" href="?page=2">2</a>
  </nav>
  <main>home screen <span id="ready">ready</span></main>`)
	return newRuntimeSite(t, route("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", "other")
			writeHTML(w, `<p>other screen</p>`)
			return
		}
		writeHTML(w, page)
	}))
}

func TestActiveLinkClearsHandedOverMarks(t *testing.T) {
	t.Parallel()
	url := activelinkSite(t, `
  <nav aria-label="Primary">
    <a id="home" href="/" data-cui-match-prefix="/">Home</a>
    <a id="other" href="/other" aria-current="page" data-cui-match-prefix="/other">Other</a>
    <a id="owned" href="/owned" aria-current="page">Owned</a>
    <a id="leaf" href="/leaf" aria-current="page" data-cui-activelink>Leaf</a>
  </nav><main id="main">ready</main>`)
	tab := openTab(t, url+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	time.Sleep(600 * time.Millisecond)

	var marks map[string]string
	tab.evalJSON(`(() => {
		const g = (id) => document.getElementById(id).getAttribute('aria-current') || '';
		return { home: g('home'), other: g('other'), owned: g('owned'), leaf: g('leaf') };
	})()`, &marks)
	if marks["home"] != "page" {
		t.Errorf("the current link's mark = %q, want page", marks["home"])
	}
	if marks["other"] != "" {
		t.Errorf("the handed-over STALE mark survived on /other (aria-current=%q)", marks["other"])
	}
	if marks["owned"] != "page" {
		t.Errorf("the host-owned mark was stripped (aria-current=%q)", marks["owned"])
	}
	if marks["leaf"] != "page" {
		t.Errorf("the load-time sweep cleared a data-cui-activelink leaf with no navigation (aria-current=%q)", marks["leaf"])
	}
}

func TestActiveLinkTrimsHrefEnds(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="sec" href=" #sec" data-cui-activelink>s</a><a id="orders" href=" /orders" data-cui-activelink>o</a></nav><main id="main">ready</main>`,
		[]string{"sec", "orders"}, []string{"/", "/orders"},
		map[string]string{"/": "- -", "/orders": "- page"})
}

func TestActiveLinkTrimsAsTheURLParser(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="ctl" href="`+"\x1f"+`#sec" data-cui-activelink>c</a><a id="nbsp" href="`+"\u00a0"+`#sec" data-cui-activelink>n</a></nav><main id="main">ready</main>`,
		[]string{"ctl", "nbsp"}, []string{"/", "/orders", "/%C2%A0"},
		map[string]string{"/": "- -", "/orders": "- -", "/%C2%A0": "- page"})
}

func TestActiveLinkOptInOutsideNav(t *testing.T) {
	t.Parallel()
	url := newRuntimeSite(t, route("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, htmlPage(`<header>
			<a id="issues" href="/issues" data-cui-match-prefix="">Issues</a>
			<a id="board" href="/board" data-cui-activelink>Board</a>
			<a id="plain" href="/issues/42">Plain</a>
		</header><main>`+r.URL.Path+`</main>`))
	}))
	tab := openTab(t, url+"/issues/42")
	tab.waitVisible("#issues")
	tab.waitJS(`document.getElementById('issues').getAttribute('aria-current') === 'page'`)
	if got := tab.evalStr(ariaCurrent("plain")); got == "page" {
		t.Errorf("plain link outside nav must stay untouched, got aria-current=%q", got)
	}
	tab.navigate(url + "/board")
	tab.waitVisible("#board")
	tab.waitJS(`document.getElementById('board').getAttribute('aria-current') === 'page'`)
}

func TestActiveLinkIgnoresScreenQuery(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="ask" href="/ask" data-cui-activelink>ask</a><a id="all" href="/orders">all</a><a id="open" href="/orders?status=open" data-cui-activelink>open</a></nav><main id="main">ready</main>`,
		[]string{"ask", "all", "open"},
		[]string{"/ask?page=2", "/orders", "/orders?status=closed", "/orders?status=open", "/orders?status=open&page=2"},
		map[string]string{
			"/ask?page=2":                "page - -",
			"/orders":                    "- page -",
			"/orders?status=closed":      "- - -",
			"/orders?status=open":        "- - page",
			"/orders?status=open&page=2": "- - -",
		})
}

func TestActiveLinkIgnoresTrailingSlash(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="root" href="/">home</a><a id="about" href="/about/">about</a><a id="docs" href="/docs">docs</a></nav>`+
			`<nav><a id="all" href="/orders/">all</a><a id="open" href="/orders/?status=open">open</a></nav><main id="main">ready</main>`,
		[]string{"root", "about", "docs", "all", "open"},
		[]string{"/about", "/about/", "/docs/", "/", "/about/team", "/orders", "/orders?status=open", "/orders/?status=open"},
		map[string]string{
			"/about":               "- page - - -",
			"/about/":              "- page - - -",
			"/docs/":               "- - page - -",
			"/":                    "page - - - -",
			"/about/team":          "- - - - -",
			"/orders":              "- - - page -",
			"/orders?status=open":  "- - - - page",
			"/orders/?status=open": "- - - - page",
		})
}

func TestActiveLinkClearsAllTabOnPagedView(t *testing.T) {
	t.Parallel()
	url := activelinkSite(t, `<main id="main"><nav aria-label="Orders">
		<a id="all" href="/orders" data-cui-activelink aria-current="page" class="is-active">all</a>
		<a id="open" href="/orders?status=open" data-cui-activelink>open</a>
	</nav></main>`)
	tab := openTab(t, url+"/orders?page=2", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if atLoad := tab.evalStr(`document.getElementById('all').getAttribute('aria-current') || '-'`); atLoad != "-" {
		t.Errorf("load sweep on /orders?page=2 left All marked %q, want none", atLoad)
	}
	afterSwap := tab.evalStr(`(() => {
		const all = document.getElementById('all');
		all.setAttribute('aria-current', 'page');
		window.__gofastr._updateActiveLink('/orders?page=2', true, null, document.getElementById('main'));
		return all.getAttribute('aria-current') || '-';
	})()`)
	if afterSwap != "-" {
		t.Errorf("navigation fresh markup kept All marked %q on /orders?page=2, want none", afterSwap)
	}
}

func TestActiveLinkIgnoresFragment(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="all" href="/orders#list">all</a><a id="open" href="/orders?status=open#details">open</a></nav><main id="main">ready</main>`,
		[]string{"all", "open"}, []string{"/orders", "/orders?status=open", "/orders?page=2"},
		map[string]string{"/orders": "page -", "/orders?status=open": "- page", "/orders?page=2": "- -"})
}

func TestActiveLinkFragmentQuestionIsNoQuery(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="details" href="/orders#details?spec">details</a><a id="ask" href="/ask">ask</a></nav><main id="main">ready</main>`,
		[]string{"details", "ask"}, []string{"/orders?page=2", "/orders", "/ask"},
		map[string]string{"/orders?page=2": "page -", "/orders": "page -", "/ask": "- page"})
}

func TestActiveLinkResolvesHrefsLikeTheBrowser(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="open" href="?status=open">open</a><a id="all" href="/orders">all</a><a id="cafe" href="/search?q=café">café</a><a id="here" href="/docs/../here">here</a></nav><main id="main">ready</main>`,
		[]string{"open", "all", "cafe", "here"}, []string{"/orders?status=open", "/orders", "/search?q=caf%C3%A9", "/here"},
		map[string]string{
			"/orders?status=open": "page - - -",
			"/orders":             "- page - -",
			"/search?q=caf%C3%A9": "- - page -",
			"/here":               "- - - page",
		})
}

func TestActiveLinkKeysTheParsedURL(t *testing.T) {
	t.Parallel()
	assertActiveLinkMarks(t,
		`<nav><a id="dbl" href="/orders//">orders</a></nav><nav><a id="open" href="/orders?status=open">open</a><a id="spaced" href="/orders?status=open #x">spaced</a></nav><main id="main">ready</main>`,
		[]string{"dbl", "open", "spaced"}, []string{"/orders?page=2", "/orders?status=open", "/orders?status=open%20"},
		map[string]string{"/orders?page=2": "- - -", "/orders?status=open": "- page -", "/orders?status=open%20": "- - page"})
}

func activelinkRollbackURL(t *testing.T, hold <-chan struct{}, outlet, script string) string {
	t.Helper()
	return newRuntimeServer(t, func(mux *http.ServeMux) {
		mountHeldActiveLink(mux, hold)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			orders, settings := ` aria-current="page"`, ""
			if r.URL.Path == "/settings" {
				orders, settings = "", ` aria-current="page"`
			}
			head := `<title>rollback</title>
<script type="application/json" id="gofastr-routes">[{"path":"/orders","layouts":["l:site"]},{"path":"/settings","layouts":["l:site"]}]</script>
<script>window.__gofastr_transport=(i,n)=>{const u=String((i&&i.url)||i);return u.endsWith('/settings')?new Promise((_,j)=>{window.__failNav=()=>j(new TypeError('offline'));}):fetch(i,n);};</script>`
			body := fmt.Sprintf(`<div data-cui-layout="site" data-cui-layout-key="l:site">%s
<nav aria-label="Sections" data-cui-comp="cui-section-menu">
  <a id="orders" href="/orders"%s data-cui-activelink>Orders</a>
  <a id="settings" href="/settings"%s data-cui-activelink>Settings</a>
</nav><main role="main" tabindex="-1" data-cui-layout-slot="l:site"><a id="to-settings" href="/settings">to settings</a></main></div>%s`, outlet, orders, settings, script)
			writeHTML(w, htmlDoc(head, body))
		})
	})
}

func TestFailedNavigationKeepsTheShownPageCurrent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, outlet, script, pending string
		wantEnvelope                  bool
	}{
		{"plain navigator", "", "", `!!window.__failNav && location.pathname === '/settings'`, false},
		{"envelope navigator", `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`, `<script src="/__gofastr/runtime/envelope.js"></script>`, `!!window.__failNav && location.pathname === '/settings'`, true},
		{"cold envelope navigator", `<div data-cui-outlet="l:site#side" id="side">SIDE</div>`, "", `location.pathname === '/settings'`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hold := make(chan struct{})
			url := activelinkRollbackURL(t, hold, tc.outlet, tc.script)
			tab := openTab(t, url+"/orders", chromedptest.Timeout(60*time.Second))
			tab.waitVisible("#to-settings")
			tab.waitJS(`document.readyState === 'complete'`, chromedp.WithPollingTimeout(10*time.Second))
			tab.eval(`window.__soft = 1`)
			tab.click("#to-settings")
			tab.waitJS(tc.pending, chromedp.WithPollingTimeout(10*time.Second))
			if tab.evalBool(activelinkLoaded) {
				t.Fatal("fixture: activelink loaded before held response was released")
			}
			close(hold)
			tab.waitJS(activelinkLoaded+` && !!window.__failNav`, chromedp.WithPollingTimeout(10*time.Second))
			time.Sleep(100 * time.Millisecond)
			tab.eval(`window.__failNav()`)
			tab.waitJS(`location.pathname === '/orders' && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(10*time.Second))
			time.Sleep(200 * time.Millisecond)
			if !tab.evalBool(`window.__soft === 1`) || tab.evalBool(`!!window.__gofastr._navHooks.envelope`) != tc.wantEnvelope || tab.evalStr(`location.pathname`) != "/orders" {
				t.Fatalf("fixture mismatch after rollback")
			}
			if o, s := tab.evalStr(ariaCurrent("orders")), tab.evalStr(ariaCurrent("settings")); o != "page" || s != "" {
				t.Errorf("after rollback Orders=%q Settings=%q; want page / empty", o, s)
			}
		})
	}
}

func TestSidebarActiveLinkContracts(t *testing.T) {
	t.Parallel()
	cases := []struct{ name, path, markup, check string }{
		{"nested groups", "/docs/start", `<nav><details id="outer"><summary>Outer</summary><details id="inner"><summary>Inner</summary><a href="/docs/start" data-cui-activelink>Start</a></details></details></nav>`, `document.getElementById('outer').open && document.getElementById('inner').open`},
		{"button groups", "/docs/start", `<nav><ul><li><button id="toggle" data-hui-sidebar-group-toggle aria-controls="children" aria-expanded="false">Group</button><ul id="children" hidden><li><a href="/docs/start" data-cui-activelink>Start</a></li></ul></li></ul></nav>`, `!document.getElementById('children').hidden && document.getElementById('toggle').getAttribute('aria-expanded') === 'true'`},
		{"Unicode path", "/gu%C3%ADa", `<nav><a id="current" href="/guía" data-cui-activelink>Guía</a></nav>`, `document.getElementById('current').getAttribute('aria-current') === 'page'`},
		{"encoded separator remains distinct", "/docs/a%2Fb", `<nav><a id="different" href="/docs/a/b" data-cui-activelink>Different route</a></nav>`, `!document.getElementById('different').hasAttribute('aria-current')`},
		{"external link remains distinct", "/docs/start", `<nav><a id="external" href="https://external.invalid/docs/start" data-cui-activelink>External</a></nav>`, `!document.getElementById('external').hasAttribute('aria-current')`},
		{"stale drawer selection", "/blog/archive", `<nav><a id="stale" href="/blog" data-cui-activelink aria-current="page">All posts</a><a id="current" href="/blog/archive" data-cui-activelink>Archive</a></nav>`, `!document.getElementById('stale').hasAttribute('aria-current') && document.getElementById('current').getAttribute('aria-current') === 'page'`},
		{"outer menu stays closed", "/docs/start", `<details id="menu"><summary>Menu</summary><nav><a href="/docs/start" data-cui-activelink>Start</a></nav></details>`, `!document.getElementById('menu').open`},
		{"scroll spy retains ownership", "/", `<nav data-hui-toc><a id="fragment" href="#title" aria-current="true">Title</a></nav>`, `document.getElementById('fragment').getAttribute('aria-current') === 'true'`},
	}
	url := activelinkSweepURL(t, nil)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tab := openTab(t, url+tc.path, chromedptest.Timeout(30*time.Second))
			tab.waitJS(activelinkLoaded)
			markup, _ := json.Marshal(tc.markup)
			if !tab.evalBool(`(() => { const root = document.createElement('div'); root.innerHTML = ` + string(markup) + `; document.body.appendChild(root); document.dispatchEvent(new CustomEvent('fui:widget-open', {detail: {name: 'sidebar', root}})); return ` + tc.check + `; })()`) {
				t.Fatalf("sidebar contract failed: %s", tc.name)
			}
		})
	}
}

func TestActiveLinkKeepsUnmanagedAriaCurrent(t *testing.T) {
	t.Parallel()
	tab := openTab(t, activelinkSkipURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	time.Sleep(700 * time.Millisecond)
	if cur := tab.evalStr(ariaCurrent("page1")); cur != "page" {
		t.Fatalf("host-rendered pagination aria-current = %q, want page", cur)
	}
}

func TestActiveLinkSkipKeepsAuthorState(t *testing.T) {
	t.Parallel()
	tab := openTab(t, activelinkSkipURL(t)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	time.Sleep(500 * time.Millisecond)
	tab.click("#other")
	time.Sleep(700 * time.Millisecond)
	var got map[string]any
	tab.evalJSON(`({
		path: location.pathname,
		pinned: document.getElementById('pinned').getAttribute('aria-current'),
		pinnedActive: document.getElementById('pinned').classList.contains('active'),
		bare: document.getElementById('bare').getAttribute('aria-current'),
		bareActive: document.getElementById('bare').classList.contains('active'),
		rail1: document.getElementById('rail1').getAttribute('aria-current'),
		rail1Active: document.getElementById('rail1').classList.contains('is-active'),
		rail1Swept: document.getElementById('rail1').classList.contains('active'),
		other: document.getElementById('other').getAttribute('aria-current'),
		otherActive: document.getElementById('other').classList.contains('active'),
		home: document.getElementById('home').getAttribute('aria-current'),
		homeActive: document.getElementById('home').classList.contains('active'),
	})`, &got)
	if got["path"] != "/other" {
		t.Fatalf("SPA navigation did not reach /other, at %v", got["path"])
	}
	assertActiveLinkSkipState(t, got)
}

func assertActiveLinkSkipState(t *testing.T, got map[string]any) {
	t.Helper()
	if got["pinned"] != "location" || got["pinnedActive"] != true {
		t.Errorf("skip link lost author state: aria-current=%v active=%v", got["pinned"], got["pinnedActive"])
	}
	if got["bare"] != nil || got["bareActive"] != false {
		t.Errorf("activelink stamped bare skip link: %v / active=%v", got["bare"], got["bareActive"])
	}
	if got["rail1"] != "true" || got["rail1Active"] != true || got["rail1Swept"] != false {
		t.Errorf("rail link corrupted: aria-current=%v is-active=%v active=%v", got["rail1"], got["rail1Active"], got["rail1Swept"])
	}
	if got["other"] != "page" || got["otherActive"] != true {
		t.Errorf("exact-match link not marked: %v / active=%v", got["other"], got["otherActive"])
	}
	if got["home"] != nil || got["homeActive"] != false {
		t.Errorf("previous link kept mark: %v / active=%v", got["home"], got["homeActive"])
	}
}

func TestActiveLeafKeepsMarkOnQueryLoad(t *testing.T) {
	t.Parallel()
	tab := openTab(t, activelinkSweepURL(t, nil)+"/orders?page=2", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if o := tab.evalStr(ariaCurrent("orders")); o != "page" {
		t.Fatalf("server mark on /orders cleared at load with no nav (aria-current=%q)", o)
	}
	tab.eval(`window.__softNav = 1`)
	tab.click("#go-settings")
	tab.waitJS(navLanded, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(300 * time.Millisecond)
	if p := tab.evalStr(`window.__softNav === 1 ? location.pathname : 'full load'`); p != "/settings" {
		t.Fatalf("click did not soft-navigate to /settings (got %q)", p)
	}
	if o := tab.evalStr(ariaCurrent("orders")); o != "" {
		t.Errorf("stale mark on /orders survived nav (aria-current=%q)", o)
	}
	if s := tab.evalStr(ariaCurrent("settings")); s != "page" {
		t.Errorf("/settings not marked after nav (aria-current=%q)", s)
	}
}

func TestLeafMarkClearedIfNavBeforeLoad(t *testing.T) {
	t.Parallel()
	hold := make(chan struct{})
	tab := openTab(t, activelinkSweepURL(t, hold)+"/orders", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(`document.readyState === 'complete'`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__softNav = 1`)
	tab.click("#go-settings")
	tab.waitJS(navLanded, chromedp.WithPollingTimeout(10*time.Second))
	if !tab.evalBool(`window.__softNav === 1`) || tab.evalBool(activelinkLoaded) || tab.evalStr(ariaCurrent("orders")) != "page" {
		t.Fatal("fixture did not isolate late activelink sweep")
	}
	close(hold)
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if o, s := tab.evalStr(ariaCurrent("orders")), tab.evalStr(ariaCurrent("settings")); o != "" || s != "page" {
		t.Errorf("after late load orders=%q settings=%q; want empty / page", o, s)
	}
	if f := tab.evalStr(ariaCurrent("fresh")); f != "page" {
		t.Errorf("server mark in swapped nav cleared by late load (%q)", f)
	}
	if tab.evalBool(`window.__gofastr._navRoot != null`) {
		t.Error("module left _navRoot on namespace after taking it")
	}
}

func TestTabStripKeepsOneCurrentTab(t *testing.T) {
	t.Parallel()
	const strip = `<nav aria-label="Tabs"><a id="all" href="/orders" data-cui-activelink aria-current="page">All</a><a id="open" href="/orders?status=open" data-cui-activelink>Open</a></nav>`
	url := newRuntimeSite(t, route("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Title", r.URL.Path)
			writeHTML(w, `<span id="landed">`+r.URL.String()+`</span>`+strip)
			return
		}
		writeHTML(w, htmlDoc("<title>orders</title>", `<main id="main"><a id="go-open" href="/orders?status=open">Open orders</a>`+strip+`</main><script>window.__gofastr_routes=[{path:"/orders"},{path:"/home"}];</script>`))
	}))
	tab := openTab(t, url+"/orders?status=open", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	if a, o := tab.evalStr(ariaCurrent("all")), tab.evalStr(ariaCurrent("open")); a != "" || o != "page" {
		t.Errorf("at load: All=%q Open=%q; want only Open", a, o)
	}
	tab.navigate(url + "/home")
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__softNav = 1`)
	tab.click("#go-open")
	tab.waitJS(`!!document.getElementById('landed')`, chromedp.WithPollingTimeout(10*time.Second))
	time.Sleep(200 * time.Millisecond)
	if !tab.evalBool(`window.__softNav === 1`) {
		t.Fatal("click was full document load, not client navigation")
	}
	var marked []string
	tab.evalJSON(`[...document.querySelectorAll('[aria-current="page"]')].map((a) => a.id)`, &marked)
	if len(marked) != 1 || marked[0] != "open" {
		t.Errorf("after nav to /orders?status=open current tabs = %v, want [open]", marked)
	}
}

func TestWidgetOpenMarksCurrentLink(t *testing.T) {
	t.Parallel()
	tab := openTab(t, activelinkSweepURL(t, nil)+"/settings/profile", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#main")
	tab.waitJS(activelinkLoaded, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`(() => {
		const root = document.createElement('div');
		root.setAttribute('data-cui-widget', 'ui-sidebar-drawer');
		root.innerHTML = '<nav aria-label="Primary"><a id="d-orders" href="/orders" data-cui-activelink>Orders</a><a id="d-sub" href="/settings" data-cui-activelink data-cui-match-prefix="/settings">Settings</a></nav>';
		document.body.appendChild(root);
		document.dispatchEvent(new CustomEvent('fui:widget-open', {detail: {name: 'ui-sidebar-drawer', root, hydrated: false, reinserted: false}}));
	})()`)
	if s := tab.evalStr(ariaCurrent("d-sub")); s != "page" {
		t.Errorf("drawer current section aria-current=%q, want page", s)
	}
	if o := tab.evalStr(ariaCurrent("d-orders")); o != "" {
		t.Errorf("drawer other page aria-current=%q, want none", o)
	}
}
