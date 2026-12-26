package runtime

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
)

const heldClickScript = `(() => {
	if (!document.startViewTransition || !('activeViewTransition' in document)) return false;
	document.startViewTransition({ update: () => new Promise((r) => { window.__release = r; }) });
	const b = document.querySelector('#goA').getBoundingClientRect();
	document.documentElement.dispatchEvent(new MouseEvent('click', {
		bubbles: true, cancelable: true, detail: 1,
		clientX: b.x + b.width / 2, clientY: b.y + b.height / 2,
	}));
	return true;
})()`

func vtDoc(title, routesJSON, navHTML, mainInner string) string {
	return htmlDoc(
		`<title>`+title+`</title><script type="application/json" id="gofastr-routes">`+routesJSON+`</script>`,
		`<div data-cui-layout="site" data-cui-layout-key="l:site"><nav>`+navHTML+`</nav>`+
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main" data-cui-vt="main">`+mainInner+`</main></div>`,
	)
}

func heldClickURL(t *testing.T) string {
	t.Helper()
	const routesJSON = `[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]`
	doc := func(inner string) string {
		return vtDoc("order", routesJSON, `<a id="goA" href="/a">A</a> <a id="goB" href="/b">B</a>`, inner)
	}
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", body)
				w.Header().Set("X-Gofastr-Swap", "l:site")
				writeHTML(w, `<span id="page">`+body+`</span>`)
				return
			}
			writeHTML(w, doc(`<span id="page">`+body+`</span>`))
		}
	}
	return newRuntimeSite(t,
		route("/a", page("PAGE-A")),
		route("/b", page("PAGE-B")),
		route("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			writeHTML(w, doc(`HOME`))
		}),
	)
}

func TestHeldClickNeverLandsAfterALaterClick(t *testing.T) {
	base := heldClickURL(t)
	for _, tc := range []struct{ name, between, wantPath, wantText string }{
		{"held click alone is delivered", ``, "/a", "PAGE-A"},
		{"later click wins", `document.querySelector('#goB').dispatchEvent(new MouseEvent('click', {bubbles: true, cancelable: true, detail: 1}));`, "/b", "PAGE-B"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tab := openTab(t, base+"/")
			if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
				t.Fatal("transition module never loaded")
			}
			if !tab.evalBool(heldClickScript) {
				t.Skip("browser lacks view transitions with document.activeViewTransition")
			}
			if !pollTrue(tab.ctx, `typeof window.__release === 'function'`) {
				t.Fatal("held transition update never ran")
			}
			tab.eval(tc.between + ` 1`)
			tab.eval(`window.__release(); 1`)
			waitTextContent(t, tab.ctx, `#main`, tc.wantText)
			time.Sleep(500 * time.Millisecond)
			if p, txt := tab.evalStr(`window.__gofastr.currentPath`), tab.evalStr(`document.querySelector('#main').textContent`); p != tc.wantPath || txt != tc.wantText {
				t.Fatalf("landed on %s showing %q, want %s showing %q", p, txt, tc.wantPath, tc.wantText)
			}
		})
	}
}

func TestHeldClickKeepsPointerModality(t *testing.T) {
	base := heldClickURL(t)
	t.Run("held pointer click lands without a ring", func(t *testing.T) {
		tab := openTab(t, base+"/")
		if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
			t.Fatal("transition module never loaded")
		}
		var at struct {
			Armed bool    `json:"armed"`
			X     float64 `json:"x"`
			Y     float64 `json:"y"`
		}
		tab.evalJSON(`(() => {
			if (!document.startViewTransition || !('activeViewTransition' in document)) return {armed: false};
			document.startViewTransition({ update: () => new Promise((r) => { window.__release = r; }) });
			const b = document.querySelector('#goA').getBoundingClientRect();
			return {armed: true, x: b.x + b.width / 2, y: b.y + b.height / 2};
		})()`, &at)
		if !at.Armed {
			t.Skip("browser lacks view transitions with document.activeViewTransition")
		}
		if !pollTrue(tab.ctx, `typeof window.__release === 'function'`) {
			t.Fatal("held transition update never ran")
		}
		for _, typ := range []input.DispatchMouseEventType{input.DispatchMouseEventTypeMousePressed, input.DispatchMouseEventTypeMouseReleased} {
			tab.do(chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
				Type: typ, X: at.X, Y: at.Y, Button: input.MouseButtonLeft, ClickCount: 1,
			}))
		}
		tab.eval(`window.__release(); 1`)
		waitTextContent(t, tab.ctx, `#main`, "PAGE-A")
		if heldClickRing(t, tab.ctx) {
			t.Error("held pointer click landed with focus ring")
		}
	})
	t.Run("Enter paints the ring", func(t *testing.T) {
		tab := openTab(t, base+"/")
		if !pollTrue(tab.ctx, `!!(window.__gofastr && window.__gofastr.navigate)`) {
			t.Fatal("runtime never booted")
		}
		tab.do(chromedp.Evaluate[chromedp.Void](`document.querySelector('#goA').focus(); 1`), chromedptest.PressEnter())
		waitTextContent(t, tab.ctx, `#main`, "PAGE-A")
		if !heldClickRing(t, tab.ctx) {
			t.Error("Enter on link landed without focus ring")
		}
	})
}

func heldClickRing(t *testing.T, ctx context.Context) bool {
	t.Helper()
	if !pollTrue(ctx, `document.activeElement && document.activeElement.id === 'main'`) {
		t.Fatalf("navigation never focused #main; focus is on %s", wrapTab(t, ctx).evalStr(`document.activeElement ? document.activeElement.outerHTML.slice(0, 80) : 'none'`))
	}
	return wrapTab(t, ctx).evalBool(`document.activeElement.matches(':focus-visible')`)
}

func TestTransitionFailureRestoresURL(t *testing.T) {
	for _, navigator := range []string{"plain", "envelope", "envelope after primary"} {
		t.Run(navigator, func(t *testing.T) {
			base := transitionFailureURL(t, navigator)
			tab := openTab(t, base)
			if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
				t.Fatal("transition module did not load")
			}
			failureTarget, want := "main", "HOME"
			if navigator == "envelope after primary" {
				failureTarget, want = "aside", "NEXT"
			}
			tab.eval(fmt.Sprintf(`(() => {
				if (!document.startViewTransition) throw new Error('view transitions unavailable');
				const d = Object.getOwnPropertyDescriptor(Element.prototype, 'innerHTML');
				Object.defineProperty(document.getElementById(%q), 'innerHTML', {
					get() { return d.get.call(this); },
					set() { window.__applyThrew = true; throw new Error('apply failed'); }
				});
			})()`, failureTarget))
			tab.click("#go")
			tab.waitJS(`window.__applyThrew === true`, chromedp.WithPollingTimeout(3*time.Second))
			tab.waitJS(`location.pathname === '/' && !!document.getElementById('cui-nav-toast') && !document.documentElement.hasAttribute('aria-busy')`, chromedp.WithPollingTimeout(3*time.Second))
			if got := tab.evalStr(`document.getElementById('main').textContent`); !strings.Contains(got, want) {
				t.Fatalf("primary content after failure = %q, want %s", got, want)
			}
		})
	}
}

func transitionFailureURL(t *testing.T, navigator string) string {
	t.Helper()
	outlet := ""
	if navigator != "plain" {
		outlet = `<aside id="aside" data-cui-outlet="l:site#aside">Old aside</aside>`
	}
	return newRuntimeSite(t,
		route("/next", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if navigator != "plain" {
				w.Header().Set("X-Gofastr-Envelope", "2")
				writeHTML(w, `<template data-cui-fill="l:site"><p>NEXT</p></template><template data-cui-fill="l:site#aside">Updated aside</template>`)
				return
			}
			writeHTML(w, `<p>NEXT</p>`)
		}),
		htmlRoute("/", htmlDoc(
			`<title>Home</title><script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/next","layouts":["l:site"]}]</script>`,
			`<div data-cui-layout-key="l:site"><main id="main" data-cui-layout-slot="l:site" data-cui-vt="main"><p>HOME</p><a href="/next" id="go">Next</a></main>`+outlet+`</div>`,
		)),
	)
}

func TestReducedMotionRetainsCachedTransitionPick(t *testing.T) {
	t.Parallel()
	for _, envelope := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "envelope"}[envelope], func(t *testing.T) {
			site := newResolveSite(t, envelope)
			site.pickOf["/a"], site.pickOf["/b"] = "slide", "fade"
			tab := openTab(t, "")
			tab.do(
				chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "reduce"}}}),
				chromedp.Navigate(site.srv.URL),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.transition`),
			)
			readTypes := captureTypes(tab.ctx)
			for _, dst := range []struct{ sel, text, pick string }{{"#goA", "A", "slide"}, {"#goB", "B", "fade"}} {
				tab.click(dst.sel)
				waitTextContent(t, tab.ctx, "#main", dst.text)
				if pick := tab.evalStr(`history.state.vt || ''`); pick != dst.pick {
					t.Errorf("reduced-motion history pick = %q, want %q", pick, dst.pick)
				}
			}
			if types := readTypes(); len(types) != 0 {
				t.Fatalf("reduced motion animated: %v", types)
			}
			tab.do(
				chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-reduced-motion", Value: "no-preference"}}}),
				chromedp.Evaluate[chromedp.Void](`addEventListener('gofastr:navigate', e => window.__replayed = e.detail.cached)`),
				chromedp.Click(chromedp.CSS("#goA")),
				chromedp.WaitVisible(chromedp.ID("page-a")),
				chromedp.Poll[chromedp.Void](`!document.documentElement.hasAttribute('aria-busy')`),
			)
			if types := readTypes(); !tab.evalBool(`window.__replayed`) || len(types) != 1 || strings.Join(types[0], ",") != "forward,slide" {
				t.Fatalf("cached replay transition types=%v, want forward,slide", types)
			}
		})
	}
}

func TestSkippedTransitionRaisesNoUnhandledRejection(t *testing.T) {
	const routesJSON = `[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]}]`
	doc := func(inner string) string { return vtDoc("skip", routesJSON, `<a id="goA" href="/a">A</a>`, inner) }
	base := newRuntimeSite(t,
		route("/a", spaPartial(nil, "A", "l:site", `<span id="page-a">A</span>`, doc(`<span id="page-a">A</span>`))),
		route("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			writeHTML(w, doc(`HOME`))
		}),
	)
	tab := openTab(t, base+"/")
	if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
		t.Fatal("transition module never loaded")
	}
	if !tab.evalBool(`(() => {
		window.__rejections = []; window.__started = 0;
		window.addEventListener('unhandledrejection', (e) => window.__rejections.push(String(e.reason && (e.reason.message || e.reason))));
		const sVT = document.startViewTransition;
		if (!sVT || !('activeViewTransition' in document)) return false;
		document.startViewTransition = function (opts) {
			const vt = sVT.call(document, opts); window.__started++;
			document.documentElement.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true, clientX: 1, clientY: 1 }));
			return vt;
		};
		return true;
	})()`) {
		t.Skip("browser lacks view transitions with document.activeViewTransition")
	}
	tab.click("#goA")
	waitTextContent(t, tab.ctx, `#main`, "A")
	if !pollTrue(tab.ctx, `window.__started >= 1`) {
		t.Fatal("navigation never started a view transition")
	}
	time.Sleep(300 * time.Millisecond)
	var rejections []string
	tab.evalJSON(`window.__rejections`, &rejections)
	if len(rejections) != 0 {
		t.Fatalf("skipped view transition raised unhandled rejections: %q", rejections)
	}
}

func TestTransitionPickUsesIncomingVocab(t *testing.T) {
	const routesJSON = `[{"path":"/"},{"path":"/a","layouts":["l:site"]}]`
	doc := func(inner string) string {
		return vtDoc("vocab", routesJSON, `<a id="goA" href="/a">A</a>`, `<aside data-cui-outlet="l:site#aside"></aside>`+inner)
	}
	base := newRuntimeSite(t,
		route("/a", func(w http.ResponseWriter, r *http.Request) {
			const body = `<div data-cui-vt-kinds="slide"><span id="page-a">A</span></div>`
			if r.Header.Get("X-Gofastr-Navigate") == "1" {
				w.Header().Set("X-Gofastr-Partial", "true")
				w.Header().Set("X-Gofastr-Title", "A")
				w.Header().Set("X-Gofastr-Swap", "l:site")
				w.Header().Set("X-Gofastr-Transition", "slide")
				writeHTML(w, body)
				return
			}
			writeHTML(w, doc(body))
		}),
		route("/", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/" {
				http.NotFound(w, r)
				return
			}
			writeHTML(w, doc(`HOME`))
		}),
	)
	tab := openTab(t, base+"/")
	if !pollTrue(tab.ctx, `!!window.__gofastr.loadedModules?.transition`) {
		t.Fatal("transition module never loaded")
	}
	read := captureTypes(tab.ctx)
	tab.click("#goA")
	waitTextContent(t, tab.ctx, `#main`, "A")
	if got := read(); len(got) != 1 || strings.Join(got[0], ",") != "forward,slide" {
		t.Fatalf("transition types = %v, want [[forward slide]]", got)
	}
	if vt := tab.evalStr(`(history.state && history.state.vt) || ''`); vt != "slide" {
		t.Fatalf("entry recorded vt %q, want slide", vt)
	}
	tab.eval(`window.__gofastr.navigate('/'); true`)
	waitTextExact(t, tab.ctx, `#main`, "HOME")
	tab.eval(`window.__gofastr.navigate('/a'); true`)
	waitTextExact(t, tab.ctx, `#main`, "A")
	if got := read(); len(got) < 3 || strings.Join(got[len(got)-1], ",") != "forward,slide" {
		t.Fatalf("cached transition types = %v, want forward,slide", got)
	}
}
