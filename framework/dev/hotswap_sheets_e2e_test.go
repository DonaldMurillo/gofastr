package dev_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func sheetFiles(head string, files map[string]string) func(*swapBuild) {
	return func(b *swapBuild) { b.head, b.files = head, files }
}

// missing answers for an image with an error page that names the build.
func missing(build string) func(*router.Router) {
	return func(rt *router.Router) {
		rt.Get("/pic.svg", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, build, http.StatusNotFound) }))
	}
}

// drawing serves an image as a file whose size and time say nothing new.
func drawing(class string) func(*router.Router) {
	return func(rt *router.Router) {
		rt.Get("/pic.svg", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			http.ServeContent(w, r, "pic.svg", time.Unix(1, 0), strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" class="`+class+`"/>`))
		}))
	}
}

// The tab's first look at a file can reach the build that replaced the file.
func TestHotSwapDoesNotTakeANewFileForTheOldOne(t *testing.T) {
	t.Parallel()
	// late adds el to the page and holds the tab's own request for its file.
	late := func(s *swapSite, el string) {
		s.do("add "+el, chromedp.Evaluate[chromedp.Void](`(() => {
			const G = window.__gofastr, get = G.fetch || window.fetch;
			G.fetch = (url, init) => (/\/(pic|late)\./.test(url) && !window.__send ? new Promise((done) => { window.__send = () => done(get(url, init)); }) : get(url, init));
			document.body.insertAdjacentHTML('beforeend', '`+el+`');
		})()`))
		s.wait(`window.__send`)
	}
	send := func(s *swapSite) {
		s.do("send it", chromedp.Sleep(400*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__send()`))
	}
	t.Run("an image", func(t *testing.T) {
		b := firstBuild()
		b.mount = drawing("a")
		s := newSwapSite(t, b)
		late(s, `<img alt="" src="/pic.svg">`)
		b.mount = drawing("b")
		s.serve(b.handler(t))
		send(s)
		s.wait(`document.readyState === 'complete' && !window.__kept`)
		s.want(`window.__gofastrLiveReload.reason`, "/pic.svg may have changed")
	})
	t.Run("a stylesheet", func(t *testing.T) {
		b := firstBuild()
		sheet := func(px string) func(*router.Router) {
			return func(rt *router.Router) {
				rt.Get("/late.css", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/css")
					_, _ = fmt.Fprint(w, `#greeting { margin-top: `+px+` }`)
				}))
			}
		}
		b.mount = sheet("1px")
		s := newSwapSite(t, b)
		late(s, `<link rel="stylesheet" href="/late.css">`)
		b.mount = sheet("2px")
		s.serve(b.handler(t))
		send(s)
		s.wait(top("#greeting") + ` === '2px'`)
		s.want(`window.__kept`, "true")
	})
	t.Run("an image the page has from the new build", func(t *testing.T) {
		b := firstBuild()
		b.mount = drawing("a")
		s := newSwapSite(t, b)
		s.do("show the image before the swap reads the page", chromedp.Evaluate[chromedp.Void](`(() => {
			const G = window.__gofastr, get = G.fetch || window.fetch;
			G.fetch = async (url, init) => {
				if (new URL(url, location.href).pathname !== location.pathname || window.__asked) return get(url, init);
				window.__asked = true;
				document.body.insertAdjacentHTML('beforeend', '<img alt="" src="/pic.svg">');
				while (!performance.getEntriesByName(location.origin + '/pic.svg').length) await new Promise((done) => setTimeout(done, 20));
				await new Promise((done) => setTimeout(done, 100));
				return get(url, init);
			};
		})()`))
		b.greeting = "edited"
		s.swapTo(b)
		s.want(`window.__asked`, "true")
	})
}

func top(id string) string {
	return `getComputedStyle(document.querySelector('` + id + `')).marginTop`
}

func TestHotSwapSheets(t *testing.T) {
	t.Parallel()
	const site = `<link rel="stylesheet" href="/site.css?v=3">`
	rule := func(sel, px string) string { return sel + ` { margin-top: ` + px + ` }` }
	const greeting, clock = "#greeting", "#clock"
	links := func(attr string) string {
		return `[...document.querySelectorAll('link[href*="/site.css"]')].map((l) => l.getAttribute('` + attr + `')).join()`
	}
	twice := `<link rel="stylesheet" href="/site.css"><link rel="stylesheet" href="/site.css" media="screen">`
	var drawn atomic.Int64
	for name, markup := range map[string]string{
		"a preloaded image": `<link rel="preload" as="image" href="/pic.svg"><p>x</p>`,
		"a drawing by part": `<svg width="10" height="10"><use href="/pic.svg#i"></use></svg>`,
		"a poster":          `<video poster="/pic.svg"></video>`,
		"an object":         `<object data="/pic.svg"></object>`,
		"an image button":   `<form><input type="image" alt="Go" src="/pic.svg"></form>`,
	} {
		runSwapCases(t, []swapCase{{name: name, first: func(b *swapBuild) { b.raw, b.mount = fixed(markup), drawing("a") }, next: func(b *swapBuild) { b.mount = drawing("b") }, reload: "/pic.svg changed"}})
	}
	runSwapCases(t, []swapCase{
		{name: "an image drawn for each request", first: func(b *swapBuild) {
			b.raw = fixed(`<img id="pic" alt="" src="/chart.svg">`)
			b.mount = func(rt *router.Router) {
				rt.Get("/chart.svg", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "image/svg+xml")
					_, _ = fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" id="n%d"/>`, drawn.Add(1))
				}))
			}
		}, next: func(b *swapBuild) { b.greeting = "edited" }, want: map[string]string{`document.querySelector('#greeting').textContent`: "edited"}},
		{name: "an image that is missing in both", first: func(b *swapBuild) { b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), missing("one") }, next: func(b *swapBuild) { b.greeting, b.mount = "new", missing("two") }},
		{name: "an image of the same size and time", first: func(b *swapBuild) { b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), drawing("ab") }, next: func(b *swapBuild) { b.mount = drawing("ba") }, reload: "/pic.svg changed"},
		{name: "a file whose address says a version by hand", first: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), next: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "2px")}),
			want: map[string]string{top(greeting): "2px", `document.querySelectorAll('link[href*="/site.css"]').length`: "1"}},
		{name: "a file another one imports", first: sheetFiles(site, map[string]string{"/site.css": `@import "/in.css";`, "/in.css": rule(greeting, "1px")}), next: sheetFiles(site, map[string]string{"/site.css": `@import "/in.css";`, "/in.css": rule(greeting, "2px")}),
			reload: "/in.css changed", want: map[string]string{top(greeting): "2px"}},
		{name: "two addresses of one path", first: sheetFiles(`<link rel="stylesheet" href="/part.css?a"><link rel="stylesheet" href="/part.css?b">`, map[string]string{"/part.css": ""}), next: sheetFiles(`<link rel="stylesheet" href="/part.css?a"><link rel="stylesheet" href="/part.css?c">`, map[string]string{"/part.css": ""}),
			want: map[string]string{`[...document.querySelectorAll('link[href*="/part.css"]')].map((l) => l.getAttribute('href')).join()`: "/part.css?a,/part.css?c"}},
		{name: "one file linked twice", first: sheetFiles(twice, map[string]string{"/site.css": rule(greeting, "1px")}), next: sheetFiles(twice, map[string]string{"/site.css": rule(greeting, "2px")}),
			want: map[string]string{`[...document.styleSheets].filter((s) => s.href?.includes('/site.css')).map((s) => s.cssRules[0].style.marginTop).join()`: "2px,2px", links("media"): ",screen"}},
		{name: "an attribute of a link", first: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), next: sheetFiles(`<link rel="stylesheet" href="/site.css?v=3" media="print">`, map[string]string{"/site.css": rule(greeting, "1px")}),
			want: map[string]string{links("media"): "print", top(greeting) + ` === ` + top("#open-none, "+greeting): "true"}},
		{name: "a link the page turned off", first: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), script: `document.querySelector('link[href*="/site.css"]').disabled = true;`, next: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "7px")}),
			want: map[string]string{top(greeting) + ` !== '7px'`: "true", `document.querySelector('link[href*="/site.css"]').disabled`: "true"}},
		{name: "an alternate stylesheet", first: sheetFiles(`<link rel="alternate stylesheet" title="Dark" href="/site.css">`, map[string]string{"/site.css": rule(greeting, "1px")}), next: sheetFiles(`<link rel="alternate stylesheet" title="Dark" href="/site.css">`, map[string]string{"/site.css": rule(greeting, "7px")}),
			want: map[string]string{top(greeting) + ` !== '7px'`: "true", links("rel") + ` + ` + links("title"): "alternate stylesheetDark"}},
		{name: "a stylesheet the page turned off", first: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), script: `document.querySelector('link[href*="/site.css"]').sheet.disabled = true;`, next: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "7px")}),
			want: map[string]string{top(greeting) + ` !== '7px'`: "true"}},
		{name: "app.css without its link", first: func(*swapBuild) {}, script: `document.querySelector('#cui-app-css').remove();`, next: func(b *swapBuild) { b.primary = "#b00020" }, reload: "app.css changed and the page has no link to it"},
		{name: "another file linked", first: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), next: sheetFiles(site+`<link rel="stylesheet" href="/more.css">`, map[string]string{"/site.css": rule(greeting, "1px"), "/more.css": rule(clock, "2px")}),
			reload: "the page links other stylesheets", want: map[string]string{top(clock): "2px"}},
		{name: "a link the page removed", first: sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), script: `document.querySelector('link[href*="/site.css"]').remove();`, next: sheetFiles(`<link rel="stylesheet" href="/site.css?v=4">`, map[string]string{"/site.css": rule(greeting, "2px")}),
			reload: "the page has changed its stylesheet links", want: map[string]string{top(greeting): "2px"}},
		{name: "a script whose address says a version by hand", first: sheetFiles(`<script defer src="/more.js?v=3"></script>`, map[string]string{"/more.js": "window.__more = 1;"}), next: sheetFiles(`<script defer src="/more.js?v=3"></script>`, map[string]string{"/more.js": "window.__more = 2;"}),
			reload: "/more.js changed", want: map[string]string{`window.__more`: "2"}},
		{name: "an image", first: func(b *swapBuild) {
			b.raw, b.files = fixed(`<img id="pic" alt="" src="/pic.svg">`), map[string]string{"/pic.svg": `<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`}
		}, next: func(b *swapBuild) {
			b.files = map[string]string{"/pic.svg": `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="10"/>`}
		}, reload: "/pic.svg changed", want: map[string]string{`document.querySelector('#pic').naturalWidth`: "20"}},
	})
}

// Each swap links an edited file again, and the address it had is let go.
func TestHotSwapEditsOneSheetTwice(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	file := func(px string) { b.files = map[string]string{"/site.css": `#greeting { margin-top: ` + px + ` }`} }
	b.head = `<link rel="stylesheet" href="/site.css">`
	file("1px")
	s := newSwapSite(t, b)
	for _, px := range []string{"2px", "3px"} {
		file(px)
		s.swapTo(b)
		s.want(top("#greeting"), px)
		s.want(`document.querySelectorAll('link[href*="/site.css"]').length`, "1")
	}
	s.want(`document.querySelector('link[href*="/site.css"]').getAttribute('href').split('dev=').length`, "2")
	const href = `document.querySelector('link[href*="/site.css"]').getAttribute('href')`
	was := s.eval(href)
	s.swapTo(b)
	s.want(href, was)
	b.head = `<link rel="stylesheet" href="/site.css?v=2">`
	file("4px")
	s.swapTo(b)
	s.want(top("#greeting"), "4px")
	next := b.handler(t)
	var asked atomic.Int32
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/site.css" && r.URL.RawQuery != "v=2" {
			asked.Add(1)
		}
		next.ServeHTTP(w, r)
	}))
	build := s.eval(`window.__gofastrLiveReload.build`)
	s.wait(`window.__gofastrLiveReload.ready && window.__gofastrLiveReload.build !== '` + build + `'`)
	if n := asked.Load(); n != 0 {
		t.Errorf("the address the page no longer links was read %d times", n)
	}
}

func TestHotSwapWithAScriptFromElsewhere(t *testing.T) {
	t.Parallel()
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = fmt.Fprint(w, `window.__away = 1;`)
	}))
	t.Cleanup(away.Close)
	b := firstBuild()
	b.head = `<script defer src="` + away.URL + `/x.js"></script>`
	s := newSwapSite(t, b)
	s.wait(`window.__away`)
	b.greeting = "edited"
	s.swapTo(b)
	s.want(`document.querySelector('#greeting').textContent`, "edited")
}

// Markup that brings its own stylesheet is not shown before it.
func TestHotSwapStylesNewMarkupFirst(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("the sheet fails %v", fails), func(t *testing.T) {
			b := firstBuild()
			s := newSwapSite(t, b)
			s.do("watch for the card", chromedp.Evaluate[chromedp.Void](`new MutationObserver(() => {
				const card = document.querySelector('[data-cui-comp="ui-card"]');
				if (card) window.__first ??= getComputedStyle(card).borderTopStyle;
			}).observe(document.body, { childList: true, subtree: true })`))
			b.card = "Card"
			next := b.handler(t)
			var asked atomic.Bool
			s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/__gofastr/comp/ui-card.css" && !asked.Swap(true) {
					time.Sleep(200 * time.Millisecond)
					if fails {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
				}
				next.ServeHTTP(w, r)
			}))
			if fails {
				s.wait(`document.readyState === 'complete' && !window.__kept`)
				s.want(`window.__gofastrLiveReload.reason`, "a stylesheet of the new build did not load")
				return
			}
			s.wait(`window.__first`)
			s.want(`window.__first + window.__kept`, "solidtrue")
		})
	}
}

// A stylesheet that fails says so, and one that never answers is not waited
// for without end.
func TestHotSwapDoesNotWaitForASheet(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]func(http.ResponseWriter, *http.Request){
		"refused":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"never answers": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			if name == "never answers" {
				b.patience = "300"
			}
			s := newSwapSite(t, b)
			b.primary = "#b00020"
			next := b.handler(t)
			var asked atomic.Bool
			start := time.Now()
			s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/__gofastr/app.css" && !asked.Swap(true) {
					refuse(w, r)
					return
				}
				next.ServeHTTP(w, r)
			}))
			s.wait(`document.readyState === 'complete' && !window.__kept`)
			if d := time.Since(start); d > 6*time.Second {
				t.Errorf("the reload took %v", d)
			}
			s.want(`window.__gofastrLiveReload.reason`, "a stylesheet of the new build did not load")
		})
	}
}

const manifest = "/__gofastr/manifest.js"

// serveEdited answers as next does, with each old text replaced by its new.
func serveEdited(w http.ResponseWriter, r *http.Request, next http.Handler, oldNew ...string) {
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, r)
	rec.Header().Del("Content-Length")
	maps.Copy(w.Header(), rec.Header())
	_, _ = fmt.Fprint(w, strings.NewReplacer(oldNew...).Replace(rec.Body.String()))
}

// An edit to one component's CSS changes its version alone. The registry keeps
// a sheet for as long as the test runs, so the new one is written here.
func TestHotSwapReplacesOneComponentsSheet(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("open the modal", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
	const pad = `getComputedStyle(document.querySelector('#quick-panel').closest('[data-cui-comp]')).paddingLeft`
	s.wait(pad + ` === '11px'`)
	was := s.eval(`window.__gofastr_catalog['swap-panel'].version`)
	next := b.handler(t)
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/__gofastr/comp/swap-panel.css" && r.URL.Query().Get("v") == "edited":
			w.Header().Set("Content-Type", "text/css")
			_, _ = fmt.Fprint(w, `[data-cui-comp="swap-panel"] { padding-left: 55px }`)
		case r.URL.Path == "/" || r.URL.Path == manifest:
			serveEdited(w, r, next, manifest+"?", manifest+"?edited&amp;", was, "edited")
		default:
			next.ServeHTTP(w, r)
		}
	}))
	s.wait(pad + ` === '55px'`)
	s.want(`window.__kept + '/' + document.querySelectorAll('[data-cui-style="swap-panel"]').length`, "true/1")
}

// Someone may answer the browser's leave-page prompt with Stay. The tab then
// shows the old build in the old build's CSS, and the next build swaps in.
func TestHotSwapGivesTheSheetsBackWhenTheReloadIsRefused(t *testing.T) {
	b := firstBuild()
	b.head, b.files = `<link rel="stylesheet" href="/site.css">`, map[string]string{"/site.css": `#greeting { margin-top: 1px }`}
	b.raw = fixed(`<p id="said">one</p>`)
	s := newSwapSite(t, b)
	s.do("open the other page", chromedp.Navigate(s.srv.URL+"/other"), chromedp.WaitVisible(chromedp.CSS("#panel")))
	s.mark()
	asked := make(chan struct{}, 4)
	if err := chromedp.Listen(s.ctx, func(ev any) {
		if _, ok := ev.(*page.EventJavascriptDialogOpening); ok {
			go func() {
				_ = chromedp.Do(s.ctx, chromedptest.Send(page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{}))
				asked <- struct{}{}
			}()
		}
	}); err != nil {
		t.Fatal(err)
	}
	s.do("use the page, then hold it", chromedp.Click(chromedp.CSS("#note")), chromedp.Evaluate[chromedp.Void](`(() => {
		window.__hold = (e) => e.preventDefault();
		window.addEventListener('beforeunload', window.__hold);
		document.querySelector('#greeting').firstChild.data = 'mine';
	})()`))
	const sheets = `JSON.stringify([...document.querySelectorAll('link[rel~=stylesheet]')].map((l) => [l.id, l.getAttribute('href'), l.dataset.cuiStyle, l.dataset.cuiBundle])) + JSON.stringify(window.__gofastr_catalog) + [...window.__gofastr._sheetLinks || []].length + [...window.__gofastr._pendingLinks].sort()`
	was := s.eval(sheets)
	first := b
	b.greeting, b.primary, b.pad = "edited", "#b00020", "33px"
	s.serve(b.handler(t))
	select {
	case <-asked:
	case <-time.After(15 * time.Second):
		t.Fatal("the page never asked to leave")
	}
	s.want(`window.__kept`, "true")
	if got := s.eval(sheets); got != was {
		t.Errorf("the page's sheets are\n%s\nwant\n%s", got, was)
	}
	s.do("let go", chromedp.Evaluate[chromedp.Void](`window.removeEventListener('beforeunload', window.__hold); document.querySelector('#greeting').firstChild.data = 'hello'`))
	first.greeting, first.primary, first.pad = "third", "#b00023", "44px"
	s.swapTo(first)
	s.want(`document.querySelector('#greeting').textContent + getComputedStyle(document.querySelector('#panel').closest('[data-cui-comp]')).paddingLeft`, "third44px")
}
