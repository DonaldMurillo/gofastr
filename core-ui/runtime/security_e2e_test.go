package runtime

import (
	"context"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOverlayRollsSessionAndCache(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNotFound, http.StatusForbidden} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			testOverlaySession(t, status)
		})
	}
}

func testOverlaySession(t *testing.T, status int) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	var pages atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(writer, js)
	})
	mux.HandleFunc("/__gofastr/runtime/", func(writer http.ResponseWriter, request *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(request.URL.Path, "/__gofastr/runtime/"), ".js")
		writer.Header().Set("Content-Type", "application/javascript")
		module, _ := Module(name)
		fmt.Fprint(writer, module)
	})
	mux.HandleFunc("/", func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "text/html")
		if request.Header.Get("X-Gofastr-Intercept") == "1" {
			writer.Header().Set("X-Gofastr-Overlay", "drawer")
			writer.Header().Set("X-Gofastr-Session", "new-token")
			writer.WriteHeader(status)
			fmt.Fprint(writer, `<button id="pane">Pane</button>`)
			return
		}
		if request.URL.Path == "/plain" {
			pages.Add(1)
		}
		fmt.Fprintf(writer, `<!doctype html><html><head><title>Session</title>
			<script type="application/json" id="gofastr-routes">[{"path":"/list"},{"path":"/plain"},{"path":"/rec/:id","intercept":{"from":"/list","as":"drawer"}}]</script>
			</head><body><main tabindex="-1"><span id="path">%s</span><a id="open" href="/rec/a">Open</a></main>
			<script src="/__gofastr/runtime.js"></script></body></html>`, request.URL.Path)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	ctx := chromedptest.Context(t)
	settled := `document.getElementById('pane') !== null`
	if status >= http.StatusBadRequest {
		settled = `document.getElementById('path').textContent === '/rec/a'`
	}
	chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+"/list"), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.intercept`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/plain')`), chromedp.Poll[chromedp.Void](`document.getElementById('path').textContent === '/plain'`), chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/list')`), chromedp.Poll[chromedp.Void](`document.getElementById('path').textContent === '/list'`), chromedp.Evaluate[chromedp.Void](`(() => {
			const meta = document.createElement('meta');
			meta.name = 'gofastr-sse'; meta.content = '/__gofastr/sse?session=dead-token&lane=events';
			document.head.appendChild(meta);
		})()`), chromedp.Click(chromedp.ID(`open`)), chromedp.Poll[chromedp.Void](settled))
	var session string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &session))
	if !strings.Contains(session, "session=new-token&lane=events") {
		t.Errorf("overlay retained stale session: %s", session)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('/plain')`), chromedp.Poll[chromedp.Void](`document.getElementById('path').textContent === '/plain'`))
	if got := pages.Load(); got != 2 {
		t.Errorf("canonical screen fetched %d times, want 2 after session rollover", got)
	}
}

// An overlay answer names the viewer it was rendered for. One that a newer
// move overtook may be for the viewer before, so the page keeps its own.
func TestInterceptLateAnswerNamesNoViewer(t *testing.T) {
	for name, late := range map[string]string{
		"a navigation": `window.__gofastr.navigate('/other')`,
		"another pane": `document.getElementById('pg-2').click()`,
		"none":         ``,
	} {
		t.Run(name, func(t *testing.T) {
			s := startInterceptStackServer(t)
			site := s.srv.Config.Handler
			s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RawQuery == "page=slow" {
					w.Header().Set("X-Gofastr-Tab", "alice")
				}
				site.ServeHTTP(w, r)
			})
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			chromedptest.MustDo(t, ctx, chromedp.Navigate(s.srv.URL+"/list"), chromedp.WaitVisible(chromedp.ID(`ready`)),
				chromedp.Evaluate[chromedp.Void](`document.head.appendChild(Object.assign(document.createElement('meta'), {name: 'gofastr-sse', content: '/__gofastr/sse?session=s&tab=bob'}))`))
			stackStep(t, ctx, 0)
			if !interceptWait(ctx, `!!document.getElementById('pg-slow')`) {
				t.Fatalf("the drawer never opened: %+v", readStack(ctx))
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.getElementById('pg-slow').click()`))
			time.Sleep(200 * time.Millisecond)
			want := "/__gofastr/sse?session=s&tab=bob"
			if late == "" {
				want = "/__gofastr/sse?session=s&tab=alice"
			}
			chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](late))
			time.Sleep(1200 * time.Millisecond)
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &got))
			if got != want {
				t.Errorf("SECURITY: stream address = %q, want %q", got, want)
			}
		})
	}
}

// fedNote is the value a channel writer put in the fed slice app.note.
const fedNote = `<img id="evil" src="x">`

// fedFeed is the template live.Feed renders for slice app.note.
const fedFeed = `<template data-cui-live-feed='{"a":"doc/1","k":"note","s":"app.note","v":"1"}' data-cui-live-ch="doc/1"></template>`

// fedBinds binds app.note as html and the computed app.preview, which
// reads it, as html.
const fedBinds = `<div id="raw" data-cui-signal="app.note" data-cui-signal-mode="html"></div>` +
	`<div id="out" data-cui-signal="app.preview" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="app.note"></div>`

// fedMux serves the runtime, its modules and /reducers.js, which
// registers the reducer echo the computed app.preview runs.
func fedMux(t *testing.T) *http.ServeMux {
	t.Helper()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/reducers.js", func(w http.ResponseWriter, r *http.Request) {
		writeJS(w, "window.__gofastr = window.__gofastr || {};\n(window.__gofastr._reducers = window.__gofastr._reducers || {}).echo = (v) => v['app.note'] == null ? '' : String(v['app.note']);")
	})
	return mux
}

func fedServer(t *testing.T) string {
	t.Helper()
	mux := fedMux(t)
	seed := func(v string) string {
		return fmt.Sprintf(`<script type="application/json" id="gofastr-signals">{"app.note":%q}</script>`+
			`<script type="application/json" id="gofastr-signals-page">["app.note"]</script>`, v)
	}
	page := func(head, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<!doctype html><html><head>
  <script type="application/json" id="gofastr-routes">[{"path":"/ssr"},{"path":"/a"},{"path":"/b"},{"path":"/c"},{"path":"/d"},{"path":"/e"},{"path":"/f"},{"path":"/h"}]</script>
  %s
</head><body><main role="main" tabindex="-1">%s</main>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
  <script src="/reducers.js"></script>
</body></html>`, head, body)
		}
	}
	partial := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("X-Gofastr-Partial", "true")
			fmt.Fprint(w, body)
		}
	}
	navSeed := fmt.Sprintf(`<script type="application/json" id="gofastr-signals-partial">{"p":{"app.note":%q}}</script>`, fedNote)
	// The boot seed of a page that feeds app.note.
	mux.HandleFunc("/ssr", page(seed(fedNote), fedFeed+fedBinds))
	// A page with no feed navigates to one that feeds app.note.
	mux.HandleFunc("/a", page("", `<a id="go" href="/b">b</a>`))
	mux.HandleFunc("/b", partial(navSeed+`<h1 id="dest">B</h1>`+fedFeed+fedBinds))
	// Two pages feed app.note from the same address.
	mux.HandleFunc("/c", page(seed("hello"), fedFeed+fedBinds+`<a id="go" href="/d">d</a>`))
	mux.HandleFunc("/d", partial(navSeed+`<h1 id="dest">D</h1>`+fedFeed+fedBinds))
	// A navigation's seed carries the fed slice as a global, which lands
	// in the store without a setSignal.
	mux.HandleFunc("/e", page("", `<a id="go" href="/f">f</a>`))
	mux.HandleFunc("/f", partial(fmt.Sprintf(`<script type="application/json" id="gofastr-signals-partial">{"g":{"app.note":%q}}</script>`, fedNote)+
		`<h1 id="dest">F</h1>`+fedFeed+fedBinds+`<a id="go2" href="/h">h</a>`))
	// The next page feeds nothing but binds the kept global as html.
	mux.HandleFunc("/h", partial(`<h1 id="dest2">H</h1>`+fedBinds))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// A slice a live feed fills holds a value other people wrote, and the page learns that from the feed's template: the.
func TestFedSignalIsUntrustedOnEverySeedPath(t *testing.T) {
	base := fedServer(t)
	// The computed ran once its node shows the value, as text or markup.
	computed := chromedp.Poll[chromedp.Void](`(() => { const o = document.getElementById('out'); return !!o && (o.textContent !== '' || o.childElementCount > 0); })()`, chromedp.WithPollingTimeout(10*time.Second))
	for name, steps := range map[string][]chromedp.Action[chromedp.Void]{
		"ssr seed":          {chromedp.Navigate(base + "/ssr"), chromedp.WaitVisible(chromedp.ID(`ready`)), computed},
		"spa nav seed":      {chromedp.Navigate(base + "/a"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed},
		"same-address nav":  {chromedp.Navigate(base + "/c"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed},
		"global nav seed":   {chromedp.Navigate(base + "/e"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed},
		"left behind":       {chromedp.Navigate(base + "/e"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Click(chromedp.ID(`go`)), chromedp.WaitVisible(chromedp.ID(`dest`)), computed, chromedp.Click(chromedp.ID(`go2`)), chromedp.WaitVisible(chromedp.ID(`dest2`)), computed},
		"client write, ssr": {chromedp.Navigate(base + "/ssr"), chromedp.WaitVisible(chromedp.ID(`ready`)), computed, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('app.note', '<img id="evil" src="y">'); true`)},
	} {
		t.Run(name, func(t *testing.T) { fedStepsShowText(t, steps) })
	}
}

// fedStepsShowText runs steps in a new tab, then fails when an html binding of app.note, or of the computed over it,.
func fedStepsShowText(t *testing.T, steps []chromedp.Action[chromedp.Void]) {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var evil bool
	var raw, out string
	steps = append(steps,
		chromedptest.EvalInto(`!!document.getElementById('evil')`, &evil),
		chromedptest.EvalInto(`document.getElementById('raw').textContent`, &raw),
		chromedptest.EvalInto(`document.getElementById('out').textContent`, &out),
	)
	chromedptest.MustDof(t, ctx, "chromedp", steps...)
	if evil {
		t.Fatalf("a fed value reached an html binding as markup: raw=%q out=%q", raw, out)
	}
	if out == "" {
		t.Fatal("the computed over the fed slice showed nothing")
	}
}

// fedLayoutServer serves a shell with an outlet, l:site#aside, beside its main slot.
func fedLayoutServer(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	mux := fedMux(t)
	parts := &atomic.Int32{}
	routes := `[{"path":"/"},{"path":"/fill","layouts":["l:site"]},{"path":"/fill-bare","layouts":["l:site"]}`
	for _, p := range []string{"/part", "/part-early", "/part-bare"} {
		routes += fmt.Sprintf(`,{"path":%q,"layouts":["l:site"],"deferred":["l:site#aside"]}`, p)
	}
	shell := `<!doctype html><html><head><title>fed</title><script type="application/json" id="gofastr-routes">` + routes + `]</script>` +
		`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
		`<div data-cui-outlet="l:site#aside" id="aside">OLD-ASIDE</div>` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">HOME</main>` +
		`</div><span id="ready">ready</span><script src="/__gofastr/runtime.js"></script><script src="/reducers.js"></script></body></html>`
	navSeed := fmt.Sprintf(`<script type="application/json" id="gofastr-signals-partial">{"p":{"app.note":%q}}</script>`, fedNote)
	aside := func(body string) string { return `<template data-cui-fill="l:site#aside">` + body + `</template>` }
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		seed := navSeed
		if strings.HasSuffix(r.URL.Path, "-bare") {
			seed = ""
		}
		if r.Header.Get("X-Gofastr-Navigate") != "1" {
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, shell)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("X-Gofastr-Part") != "" {
			parts.Add(1)
			if r.URL.Path == "/part" {
				time.Sleep(600 * time.Millisecond)
			}
			fmt.Fprint(w, aside(fedFeed)+seed)
			return
		}
		if r.URL.Path == "/part-early" {
			time.Sleep(600 * time.Millisecond)
		}
		fill := aside(fedFeed) + seed
		if r.Header.Get("X-Gofastr-Defer") == "1" {
			fill = aside("LOADING")
		}
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", "Fed")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		w.Header().Set("X-Gofastr-Envelope", "2")
		fmt.Fprint(w, `<template data-cui-fill="l:site"><h1 id="dest">D</h1>`+fedBinds+`</template>`+fill)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, parts
}

// A feed template that reaches the page in a navigation envelope's secondary fill, or in a deferred part (landing.
func TestFedTemplateInAFillOrPartIsText(t *testing.T) {
	base, parts := fedLayoutServer(t)
	computed := chromedp.Poll[chromedp.Void](`(() => { const o = document.getElementById('out'); return !!o && (o.textContent !== '' || o.childElementCount > 0); })()`, chromedp.WithPollingTimeout(10*time.Second))
	landed := chromedp.Poll[chromedp.Void](`!!document.querySelector('#aside template[data-cui-live-feed]')`, chromedp.WithPollingTimeout(10*time.Second))
	write := chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('app.note', '<img id="evil" src="y">'); true`)
	visit := func(path string) []chromedp.Action[chromedp.Void] {
		return []chromedp.Action[chromedp.Void]{
			chromedp.Navigate(base + "/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.navigate('` + path + `'); true`),
			chromedp.WaitVisible(chromedp.ID(`dest`)), landed,
		}
	}
	for name, steps := range map[string][]chromedp.Action[chromedp.Void]{
		"secondary fill":           append(visit("/fill"), computed),
		"secondary fill, no seed":  append(visit("/fill-bare"), write, computed),
		"part after the commit":    append(visit("/part"), computed),
		"part before the commit":   append(visit("/part-early"), computed),
		"part with no seed, write": append(visit("/part-bare"), write, computed),
	} {
		t.Run(name, func(t *testing.T) {
			before := parts.Load()
			fedStepsShowText(t, steps)
			if strings.HasPrefix(name, "part") && parts.Load() == before {
				t.Fatal("the feed arrived without a part request: the deferred path never ran")
			}
		})
	}
}

func TestNavigationRefreshesCSRFToken(t *testing.T) {
	for _, options := range []csrfNavOptions{
		{}, {partial: true}, {missing: true}, {partial: true, missing: true},
		{marked: true}, {partial: true, marked: true},
		{marked: true, envelope: true}, {partial: true, marked: true, envelope: true},
		{cached: true}, {partial: true, cached: true},
		{cached: true, envelope: true}, {partial: true, cached: true, envelope: true},
	} {
		t.Run(fmt.Sprint(options), func(t *testing.T) { navigationRefreshesCSRF(t, options) })
	}
}

type csrfNavOptions struct{ partial, missing, marked, cached, envelope bool }

// navigationRefreshesCSRF rotates the CSRF key after the first page and
// checks a form write succeeds after each navigation the options pick.
func navigationRefreshesCSRF(t *testing.T, options csrfNavOptions) {
	var rotated atomic.Bool
	base := csrfNavPage(t, options, &rotated)
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base), chromedp.WaitVisible(`#go`),
		chromedp.Evaluate[chromedp.Void](`window.stamp=1;window.naved='';
window.addEventListener('gofastr:navigate',event=>{
  window.naved=location.pathname;
  window.wasCached=event.detail.cached;
  document.querySelector('#f').requestSubmit();
});
document.addEventListener('gofastr:formresult',event=>window.writeOK=event.detail.ok)`))
	rotated.Store(true)
	csrfCheckBackgroundIsolated(t, ctx)
	steps := []string{"#next", "#without"}
	if options.cached {
		steps = []string{"#next", "back", "forward", "#without"}
	}
	for _, link := range steps {
		csrfNavStep(t, ctx, link)
	}
}

// csrfNavPage serves the form page, /next and /without through a CSRF
// middleware whose key changes once rotated is set.
func csrfNavPage(t *testing.T, options csrfNavOptions, rotated *atomic.Bool) string {
	t.Helper()
	body := `<form id="f" action="/submit" method="POST" enctype="application/json"><button id="go">Write</button></form><a id="next" href="/next">Next</a><a id="without" href="/without">Without token</a>`
	head := `<meta name="csrf-token" content="{{tok}}">`
	if options.envelope {
		body += `<aside data-cui-outlet="l:shell#aside"></aside>`
	}
	if options.marked {
		head = `<meta data-cui-page-meta name="csrf-token" content="{{tok}}">`
	}
	if options.missing {
		head = ""
	}
	return plainFormPage(t, head+`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"},{"path":"/without"}]</script>`, `<main role="main">`+body+`</main>`,
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }),
		func(next http.Handler) http.Handler {
			return csrfRotating(csrfNavPageHandler(options, body, next), rotated)
		})
}

// csrfNavPageHandler answers navigations with the current token in the head: a whole document for a missing-token.
func csrfNavPageHandler(options csrfNavOptions, body string, next http.Handler) http.Handler {
	partial := options.partial
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta := `<meta name="csrf-token" content="` + middleware.MaskCSRFToken(middleware.TokenFromContext(r.Context())) + `">`
		if options.marked {
			meta = strings.Replace(meta, `<meta `, `<meta data-cui-page-meta `, 1)
		}
		if options.missing && !partial && r.URL.Path == "/next" {
			writeHTML(w, `<html><head>`+meta+`</head><body><main role="main">`+body+`</main></body></html>`)
			return
		}
		if r.URL.Path != "/submit" && ((partial && r.Header.Get("X-Gofastr-Navigate") == "1") || r.URL.Path == "/without") {
			if r.URL.Path == "/without" {
				meta = ""
			}
			head := `<template data-cui-page-head="` + html.EscapeString(meta) + `"></template>`
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, head+body)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// csrfRotating serves page through a CSRF middleware keyed by the first
// key, and by the second once rotated is set.
func csrfRotating(page http.Handler, rotated *atomic.Bool) http.Handler {
	first := middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("first-test-key")})(page)
	second := middleware.CSRF(middleware.CSRFConfig{SecretKey: []byte("second-test-key")})(page)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only the fixture's own routes pass the rotating CSRF middleware.
		switch r.URL.Path {
		case "/", "/next", "/without", "/submit":
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if rotated.Load() {
			second.ServeHTTP(w, r)
		} else {
			first.ServeHTTP(w, r)
		}
	})
}

// csrfCheckBackgroundIsolated checks background fetches outside the
// fixture's routes leave the CSRF cookie alone.
func csrfCheckBackgroundIsolated(t *testing.T, ctx context.Context) {
	t.Helper()
	var backgroundIsolated bool
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.backgroundCheck=null;
const before=document.cookie;
Promise.all(['/favicon.ico','/__gofastr/widgets'].map(path=>fetch(path).then(response=>response.status)))
  .then(statuses=>{window.backgroundCheck=statuses.every(status=>status===404)&&document.cookie===before})`),
		chromedp.Poll[chromedp.Void](`window.backgroundCheck!==null`),
		chromedptest.EvalInto(`window.backgroundCheck`, &backgroundIsolated)); err != nil || !backgroundIsolated {
		t.Fatalf("background requests changed CSRF state: isolated=%v, err=%v", backgroundIsolated, err)
	}
}

// csrfNavStep follows link, or Back or Forward, and checks the form write the navigation fires succeeds, from the.
func csrfNavStep(t *testing.T, ctx context.Context, link string) {
	t.Helper()
	var navigate chromedp.Action[chromedp.Void] = chromedp.Click(link)
	path := "/" + strings.TrimPrefix(link, "#")
	if link == "back" || link == "forward" {
		navigate = chromedp.Evaluate[chromedp.Void](`history.` + link + `()`)
		path = "/"
		if link == "forward" {
			path = "/next"
		}
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.writeOK=null`), navigate,
		chromedp.Poll[chromedp.Void](`window.naved===`+fmt.Sprintf("%q", path)),
		chromedp.Poll[chromedp.Void](`window.writeOK===true && window.stamp===1`, chromedp.WithPollingTimeout(3*time.Second))); err != nil {
		var state string
		chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({nav:window.naved,ok:window.writeOK,stamp:window.stamp})`, &state))
		t.Fatalf("%s: %v (%s)", link, err, state)
	}
	if link == "back" || link == "forward" {
		var cached bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.wasCached`, &cached)); err != nil || !cached {
			t.Fatalf("%s did not replay the page cache: cached=%v, err=%v", link, cached, err)
		}
	}
}

func TestPrefetchReplayKeepsRotatedCSRFToken(t *testing.T) {
	for _, navigator := range []string{"frag", "envelope"} {
		t.Run(navigator, func(t *testing.T) { prefetchReplayKeepsCSRF(t, navigator) })
	}
}

// prefetchReplayKeepsCSRF hovers /next to prefetch it, rotates the page's token, then follows the link and checks.
func prefetchReplayKeepsCSRF(t *testing.T, navigator string) {
	var requests, prefetches atomic.Int32
	body := `<div data-cui-layout="shell" data-cui-layout-key="l:shell"><main role="main" data-cui-layout-slot="l:shell"><a id="next" href="/next">Next</a></main>`
	if navigator == "envelope" {
		body += `<aside data-cui-outlet="l:shell#aside"></aside>`
	}
	body += `</div>`
	head := `<meta data-cui-page-meta name="csrf-token" content="prefetched-token"><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:shell"]},{"path":"/next","layouts":["l:shell"],"preload":"hover"}]</script>`
	base := plainFormPage(t, head, body, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), prefetchCSRFAnswer(navigator, &requests, &prefetches))
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(base), chromedp.WaitVisible(`#next`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-outlet]') && window.__gofastr.loadModule('envelope')`),
		chromedp.Poll[chromedp.Void](fmt.Sprintf(`window.__gofastr.loadedModules?.preload && Boolean(window.__gofastr._navHooks?.envelope) === %t`, navigator == "envelope")),
		chromedp.Evaluate[chromedp.Void](`(() => {
const runtime = window.__gofastr;
const scan = runtime.scanAndLoadCSS;
runtime.scanAndLoadCSS = root => {
  if (root.querySelector('#prefetched-screen')) window.prefetchReady = true;
  return scan(root);
};
window.addEventListener('gofastr:navigate', event => {
  window.prefetchNavigation = {cached:event.detail.cached, token:document.querySelector('meta[name="csrf-token"]').content};
});
document.querySelector('#next').dispatchEvent(new PointerEvent('pointerover', {bubbles:true}));
})()`),
		chromedp.Poll[chromedp.Void](`window.prefetchReady === true`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('meta[name="csrf-token"]').content = 'rotated-token'`),
		chromedp.Click(`#next`), chromedp.WaitVisible(`#prefetched-screen`),
		chromedp.Poll[chromedp.Void](`window.prefetchNavigation !== undefined`))
	var state struct {
		Token       string `json:"token"`
		AtNavigate  string `json:"atNavigate"`
		Description string `json:"description"`
		Cached      bool   `json:"cached"`
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`({token:document.querySelector('meta[name="csrf-token"]').content, atNavigate:window.prefetchNavigation.token, cached:window.prefetchNavigation.cached, description:document.querySelector('meta[name="description"]')?.content})`, &state))
	if state.Token != "rotated-token" || state.AtNavigate != "rotated-token" {
		t.Errorf("prefetch replay restored stale CSRF state: meta=%q, navigate=%q", state.Token, state.AtNavigate)
	}
	if state.Cached || state.Description != "prefetched page" {
		t.Errorf("prefetch replay changed navigation metadata: %+v", state)
	}
	if requests.Load() != 1 || prefetches.Load() != 1 {
		t.Errorf("/next requests=%d, prefetches=%d; want one prefetch and no click fetch", requests.Load(), prefetches.Load())
	}
}

// prefetchCSRFAnswer answers /next with a partial carrying the token
// the page was rendered with, counting its requests and prefetches.
func prefetchCSRFAnswer(navigator string, requests, prefetches *atomic.Int32) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/next" {
				next.ServeHTTP(w, r)
				return
			}
			requests.Add(1)
			if r.Header.Get("X-Gofastr-Prefetch") == "1" {
				prefetches.Add(1)
			}
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:shell")
			meta := `<meta data-cui-page-meta name="csrf-token" content="prefetched-token"><meta data-cui-page-meta name="description" content="prefetched page">`
			partial := `<template data-cui-page-head="` + html.EscapeString(meta) + `"></template><h1 id="prefetched-screen">Prefetched page</h1>`
			if navigator == "envelope" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				partial = `<template data-cui-fill="l:shell">` + partial + `</template><template data-cui-fill="l:shell#aside">Prefetched aside</template>`
			}
			fmt.Fprint(w, partial)
		})
	}
}

func TestFullNavSessionClearsCache(t *testing.T) {
	for name, marker := range map[string]string{"plain": "", "envelope": `<div data-cui-outlet="side"></div>`} {
		for _, changed := range []bool{false, true} {
			suffix, session := "same", "old-id"
			if changed {
				suffix, session = "changed", "rotated%2Bidentity"
			}
			t.Run(name+"/"+suffix, func(t *testing.T) { fullNavSessionClearsCache(t, marker, session, changed) })
		}
	}
}

// fullNavSessionClearsCache crosses a full navigation that brings the session id session, an outlet page when marker.
func fullNavSessionClearsCache(t *testing.T, marker, session string, changed bool) {
	routes := `[{"path":"/"},{"path":"/a"},{"path":"/bridge","layouts":["l:site"]},{"path":"/b"}]`
	oldStream := "/__gofastr/sse?session=old-id&locale=en"
	newStream := "/__gofastr/sse?locale=fr&session=" + session
	site := newNavGapSite(t, routes, map[string]navGapPage{
		"/":       {stream: oldStream, inner: okPage(`<a id="to-a" href="/a">A</a>` + marker)},
		"/a":      {stream: oldStream, inner: okPage(`<a id="to-bridge" href="/bridge">Bridge</a>` + marker)},
		"/bridge": {shell: true, stream: oldStream, inner: okPage(`<a id="to-b" href="/b">B</a>`)},
		"/b":      {stream: newStream, inner: okPage(`<p id="new-page">New identity</p>`)},
	})
	ctx := chromedptest.Context(t)
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(site.srv.URL+"/"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.navigate`),
	)
	if marker != "" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('envelope')`),
			chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.envelope`),
		)
	}
	var stream string
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-a').click()`),
		chromedp.WaitVisible(chromedp.ID(`to-bridge`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-bridge').click()`),
		chromedp.WaitVisible(chromedp.ID(`to-b`)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('to-b').click()`),
		chromedp.WaitVisible(chromedp.ID(`new-page`)),
		chromedptest.EvalInto(`document.querySelector('meta[name="gofastr-sse"]').content`, &stream),
		chromedp.Evaluate[chromedp.Void](`history.go(-2)`),
		chromedp.WaitVisible(chromedp.ID(`to-bridge`)),
		chromedp.Poll[chromedp.Void](`location.pathname === '/a'`, chromedp.WithPollingTimeout(5*time.Second)),
	)
	if stream != newStream {
		t.Errorf("stream metadata = %q, want %q", stream, newStream)
	}
	want := 1
	if changed {
		want = 2
	}
	if got := site.count("/a"); got != want {
		t.Errorf("Back fetched the old page %d times, want %d for session changed=%v", got, want, changed)
	}
}

func TestPageHeadRejectsUnsafeMetadata(t *testing.T) {
	base := widgetHelpersServer(t, `<meta name="csrf-token" content="old">`)
	ctx := chromedptest.Context(t)
	var safe bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base), chromedp.Poll[chromedp.Void](`!!window.__gofastr?._applyDocShell`), chromedptest.EvalInto(`(()=>{
const carrier=document.createElement('template');
carrier.setAttribute('data-cui-page-head', '<meta data-cui-page-meta name="description" content="new" onclick="bad()"><meta data-cui-page-meta property="og:title" content="safe"><meta data-cui-page-meta content="unnamed"><meta data-cui-page-meta name="refresh" http-equiv="refresh" content="0;url=/bad"><link data-cui-page-meta rel="alternate" href="javascript:bad()"><link data-cui-page-meta rel="invalid" href="http://["><link data-cui-page-meta rel="canonical" href="/safe" onload="bad()"><meta name="csrf-token" content="new" onclick="bad()">');
window.__gofastr._applyDocShell(carrier);
return document.head.querySelector('meta[name="description"]')?.content==='new' && document.head.querySelector('meta[property="og:title"]')?.content==='safe' && !document.head.querySelector('meta[content="unnamed"],meta[http-equiv],link[rel="alternate"],link[rel="invalid"],[data-cui-page-meta][onclick],[data-cui-page-meta][onload],meta[name="csrf-token"][onclick]') && document.head.querySelector('link[rel="canonical"]')?.getAttribute('href')==='/safe' && document.head.querySelector('meta[name="csrf-token"]')?.content==='new' && document.head.querySelectorAll('meta[name="csrf-token"]').length===1;
})()`, &safe))
	if !safe {
		t.Fatal("navigation copied unsafe head metadata or lost safe metadata")
	}
}

// Pins the attribute-borne storage-key namespace, found by the 2026-09-04 red-probe round; fixed in sidebar.js.

// The sidebar storage-key encoding contract moved with the module: framework/headless.
func TestPersistStorageKeyIsEncoded(t *testing.T) {
	g := startGadgetServer(t, `[]`, `<div id="host"></div>`)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))

	var foreign, namespaced string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(g.Srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('widgethelpers'); true`), chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.widgethelpers)`,
		chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML =
			'<div id="wrap"><textarea id="draft" data-cui-persist-storage="kiln-input-draft"></textarea></div>'; true`), chromedp.Sleep(150*time.Millisecond), chromedp.Evaluate[chromedp.Void](`document.getElementById('draft').value = 'planted draft';`+
		`document.getElementById('draft').dispatchEvent(new Event('input', { bubbles: true })); true`), chromedp.Sleep(150*time.Millisecond), chromedptest.EvalInto(`String(localStorage.getItem('kiln-input-draft'))`, &foreign), chromedptest.EvalInto(`String(localStorage.getItem('gofastr.persist.' + encodeURIComponent('kiln-input-draft')))`, &namespaced))
	if foreign != "null" && foreign != "" {
		t.Errorf("SECURITY: an attribute-borne data-cui-persist-storage value wrote "+
			"localStorage['kiln-input-draft']=%q — the key must be namespaced and encoded "+
			"so injected markup cannot clobber any localStorage key on the origin", foreign)
	}
	if namespaced != "planted draft" {
		t.Errorf("the draft must still persist inside the persist namespace: "+
			"localStorage['gofastr.persist.kiln-input-draft']=%q, want \"planted draft\"", namespaced)
	}
}
