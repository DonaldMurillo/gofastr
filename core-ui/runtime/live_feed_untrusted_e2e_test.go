package runtime

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

// fedNote is the value a channel writer put in the fed slice app.note.
const fedNote = `<img id="evil" src="x">`

// fedFeed is the template live.Feed renders for slice app.note.
const fedFeed = `<template data-cui-live-feed='{"a":"doc/1","k":"note","s":"app.note","v":"1"}' data-cui-live-ch="doc/1"></template>`

// fedBinds binds app.note as html and the computed app.preview, which
// reads it, as html.
const fedBinds = `<div id="raw" data-cui-signal="app.note" data-cui-signal-mode="html"></div>` +
	`<div id="out" data-cui-signal="app.preview" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="app.note"></div>`

func fedServer(t *testing.T) string {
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
	mux.HandleFunc("/reducers.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, "window.__gofastr = window.__gofastr || {};\n(window.__gofastr._reducers = window.__gofastr._reducers || {}).echo = (v) => v['app.note'] == null ? '' : String(v['app.note']);")
	})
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

// A slice a live feed fills holds a value other people wrote, and the
// page learns that from the feed's template: the boot seed, a client
// navigation's seed, a navigation between two pages that feed it from
// the same address, a navigation's global seed, a later page that feeds
// nothing and a client write never set it as markup, nor a computed that
// reads it.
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
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
			var evil bool
			var raw, out string
			steps = append(steps,
				chromedptest.EvalInto(`!!document.getElementById('evil')`, &evil),
				chromedptest.EvalInto(`document.getElementById('raw').textContent`, &raw),
				chromedptest.EvalInto(`document.getElementById('out').textContent`, &out),
			)
			if err := chromedp.Do(ctx, steps...); err != nil {
				t.Fatalf("chromedp: %v", err)
			}
			if evil {
				t.Fatalf("a fed value reached an html binding as markup: raw=%q out=%q", raw, out)
			}
			if out == "" {
				t.Fatal("the computed over the fed slice showed nothing")
			}
		})
	}
}
