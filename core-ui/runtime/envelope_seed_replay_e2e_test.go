package runtime_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// envelopeSeedServer: "/" and "/a" share the l:site layer and an
// outlet, so the envelope navigator takes every navigation. Each page's
// quantity is page-scoped (#gofastr-signals-page names it); cart is a
// global. "/c" brings a layout chain the others lack, so reaching it is
// a cross-chain whole-document swap. "/s" answers a partial request
// with a whole document, the way a static host does; "/f" does too, with
// an outlet the live page lacks.
const (
	envelopeSeedRoutes    = `[{"path":"/","layouts":["l:site"]},{"path":"/a","layouts":["l:site"]},{"path":"/prototype","layouts":["l:site"]},{"path":"/prototype-page","layouts":["l:site"]},{"path":"/s","layouts":["l:site"]},{"path":"/f","layouts":["l:site"]},{"path":"/c","layouts":["l:other"]},{"path":"/c2","layouts":["l:other"]}]`
	envelopeSeedHome      = `<p id="screen-home"><span data-cui-signal="quantity">1</span><span id="home-cart" data-cui-signal="cart">0</span></p>`
	envelopeSeedScreenA   = `<p id="screen-a"><span data-cui-signal="quantity">10</span><span id="a-cart" data-cui-signal="cart">0</span></p>`
	envelopeSeedPrototype = `<p id="screen-prototype"><span data-cui-signal="newGlobal">7</span><span data-cui-signal="toString">11</span><span data-cui-signal="valueOf">12</span></p>`
)

func envelopeSeedDoc(seed, body string) string {
	return `<!doctype html><html lang="en"><head><title>seed</title>` +
		`<script type="application/json" id="gofastr-routes">` + envelopeSeedRoutes + `</script>` +
		`<script type="application/json" id="gofastr-signals">` + seed + `</script>` +
		`<script type="application/json" id="gofastr-signals-page">["quantity"]</script>` +
		`</head><body>` + body + `<script src="/__gofastr/runtime.js"></script></body></html>`
}

func envelopeSeedSite(inner string) string {
	return `<div data-cui-layout="site" data-cui-layout-key="l:site">` +
		`<nav><a id="goA" href="/a">A</a><a id="goPrototype" href="/prototype">Prototype names</a><a id="goPrototypePage" href="/prototype-page">Prototype page</a><a id="goS" href="/s">S</a><a id="goC" href="/c">C</a><a id="goF" href="/f">F</a></nav>` +
		`<div data-cui-outlet="l:site#side" id="side">SIDE</div>` +
		`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main></div>`
}

func envelopeSeedOtherDoc(qty, inner string) string {
	return envelopeSeedDoc(`{"quantity":`+qty+`,"cart":0}`,
		`<div data-cui-layout="other" data-cui-layout-key="l:other"><nav><a id="goC2" href="/c2">C2</a></nav>`+
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:other">`+inner+`</main></div>`)
}

func envelopeSeedWholeDocRoute(path string) (string, bool) {
	switch path {
	case "/c":
		return envelopeSeedOtherDoc("7", `<p id="screen-c">C</p>`), true
	case "/c2":
		return envelopeSeedOtherDoc("8", `<p id="screen-c2">C2</p>`), true
	case "/s":
		return envelopeSeedDoc(`{"quantity":5,"cart":0}`, envelopeSeedSite(`<p id="screen-s">S</p>`)), true
	case "/f":
		// An outlet the live page lacks: the document cannot be read
		// as an envelope, so its main swaps in whole.
		body := strings.Replace(envelopeSeedSite(`<p id="screen-f">F</p>`),
			`<main`, `<div data-cui-outlet="l:site#extra">X</div><main`, 1)
		return envelopeSeedDoc(`{"quantity":6,"cart":0}`, body), true
	default:
		return "", false
	}
}

func envelopeSeedPartialBody(path string) string {
	switch path {
	case "/prototype":
		return `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":3},"g":{"newGlobal":7,"toString":11,"valueOf":12}}</script>` +
			`<template data-cui-fill="l:site">` + envelopeSeedPrototype + `</template>`
	case "/prototype-page":
		return `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":3,"toString":21,"valueOf":22},"g":{}}</script>` +
			`<template data-cui-fill="l:site"><p id="screen-prototype-page"><span data-cui-signal="toString">21</span><span data-cui-signal="valueOf">22</span></p></template>`
	case "/a":
		return `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":10},"g":{"cart":0}}</script>` +
			`<template data-cui-fill="l:site">` + envelopeSeedScreenA + `</template>`
	default:
		return `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":1},"g":{"cart":0}}</script>` +
			`<template data-cui-fill="l:site">` + envelopeSeedHome + `</template>`
	}
}

func envelopeSeedFullBody(path string) string {
	switch path {
	case "/a":
		return envelopeSeedDoc(`{"quantity":10,"cart":0}`, envelopeSeedSite(envelopeSeedScreenA))
	case "/prototype":
		return envelopeSeedDoc(`{"quantity":3,"newGlobal":7,"toString":11,"valueOf":12}`, envelopeSeedSite(envelopeSeedPrototype))
	default:
		return envelopeSeedDoc(`{"quantity":1,"cart":0}`, envelopeSeedSite(envelopeSeedHome))
	}
}

func serveEnvelopeSeedPage(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if doc, ok := envelopeSeedWholeDocRoute(req.URL.Path); ok {
		fmt.Fprint(w, doc)
		return
	}
	if req.Header.Get("X-Gofastr-Navigate") == "1" {
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		w.Header().Set("X-Gofastr-Envelope", "2")
		fmt.Fprint(w, envelopeSeedPartialBody(req.URL.Path))
		return
	}
	fmt.Fprint(w, envelopeSeedFullBody(req.URL.Path))
}

func envelopeSeedServer(t *testing.T) *httptest.Server {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(coreJS))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
	mux.HandleFunc("/", serveEnvelopeSeedPage)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A cache replay through the envelope navigator restores the page's
// page-scoped signals, not only its route.* keys (2026-10-27 bug bash
// R30). The boot entry's seed and every leave capture's seed came from
// the route-only fold of the head island, so Back to the first page
// kept the page left's quantity under the first page's markup, and a
// page re-captured on leave lost the seed its own envelope carried.
func TestEnvelopeReplayRestoresPageSignals(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	qty := func(dst *string) chromedp.Action[chromedp.Void] {
		return chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, dst)
	}
	var onA, back1, fwd, back2, cart string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(500*time.Millisecond), // the envelope module's boot capture
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; __gofastr.setSignal('cart', 3); true`),
		chromedp.Click(chromedp.ID(`goA`)),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		qty(&onA),
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(200*time.Millisecond),
		qty(&back1),
		chromedp.Evaluate[chromedp.Void](`history.forward(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(200*time.Millisecond),
		qty(&fwd),
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(200*time.Millisecond),
		qty(&back2),
		chromedptest.EvalInto(`String(__gofastr.getSignal('cart'))`, &cart),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onA != "10" {
		t.Fatalf("quantity on /a = %s, want its envelope's 10", onA)
	}
	if back1 != "1" {
		t.Errorf("Back to the boot page: quantity = %s, want its seed 1", back1)
	}
	if fwd != "10" {
		t.Errorf("Forward to /a from the cache: quantity = %s, want its envelope's 10", fwd)
	}
	if back2 != "1" {
		t.Errorf("Back to the re-captured boot page: quantity = %s, want 1", back2)
	}
	if cart != "3" {
		t.Errorf("global cart = %s after the replays, want the user's 3", cart)
	}
}

// A fill and a cache replay through the envelope navigator paint the
// stored global into the markup they bring. The store kept the cart the
// reader set while the filled /a and the replayed boot page showed the
// server's 0.
func TestEnvelopeSwapShowsStoredGlobal(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var onA, back string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; __gofastr.setSignal('cart', 3); true`),
		chromedp.Click(chromedp.ID(`goA`)),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedptest.Into(&onA, chromedp.Text(chromedp.ID(`a-cart`))),
		chromedp.Evaluate[chromedp.Void](`__gofastr.setSignal('cart', 4); history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.Into(&back, chromedp.Text(chromedp.ID(`home-cart`))),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onA != "3" {
		t.Errorf("cart badge filled into /a = %s, want the stored 3", onA)
	}
	if back != "4" {
		t.Errorf("cart badge after Back to the boot page = %s, want the stored 4", back)
	}
}

func TestEnvelopeSeedsPrototypeNamedGlobals(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	type snapshot struct {
		Name, Value, Text string
		Own, Global       bool
	}
	var seeded, replayed []snapshot
	var soft bool
	read := `['newGlobal', 'toString', 'valueOf'].map(name => ({
  name, value: String(__gofastr.getSignal(name)),
  text: document.querySelector('[data-cui-signal="' + name + '"]').textContent,
  own: Object.prototype.hasOwnProperty.call(__gofastr._signals, name),
  global: __gofastr._signals[name]?.global === true
}))`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Evaluate[chromedp.Void](`window.__prototypeNavMark = true`),
		chromedp.Click(chromedp.ID(`goPrototype`)),
		chromedp.WaitVisible(chromedp.ID(`screen-prototype`)),
		chromedp.Poll[chromedp.Void](`Boolean(window.__gofastr?._navHooks?.envelope)`),
		chromedptest.EvalInto(read, &seeded),
		chromedp.Evaluate[chromedp.Void](`__gofastr.setSignal('newGlobal', 70); __gofastr.setSignal('toString', 110); __gofastr.setSignal('valueOf', 120); history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Evaluate[chromedp.Void](`history.forward(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-prototype`)),
		chromedptest.EvalInto(read, &replayed),
		chromedptest.EvalInto(`window.__prototypeNavMark === true`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("expected envelope soft navigation without a document reload")
	}
	for _, stage := range []struct {
		name string
		rows []snapshot
		want map[string]string
	}{
		{"first envelope seed", seeded, map[string]string{"newGlobal": "7", "toString": "11", "valueOf": "12"}},
		{"cached replay", replayed, map[string]string{"newGlobal": "70", "toString": "110", "valueOf": "120"}},
	} {
		if len(stage.rows) != len(stage.want) {
			t.Fatalf("%s returned %d globals, want %d", stage.name, len(stage.rows), len(stage.want))
		}
		for _, row := range stage.rows {
			if want := stage.want[row.Name]; row.Value != want || row.Text != want || !row.Own || !row.Global {
				t.Errorf("%s %s: value=%q text=%q own=%v global=%v, want %q and an own global slot", stage.name, row.Name, row.Value, row.Text, row.Own, row.Global, want)
			}
		}
	}
	assertEnvelopePagePrototypeKeys(t, ctx, srv.URL)
}

func assertEnvelopePagePrototypeKeys(t *testing.T, ctx context.Context, baseURL string) {
	t.Helper()
	// Verify page-scoped ("p") prototype-named keys on a fresh document where
	// _signals has no own toString/valueOf slots yet: applyPartialSeed must
	// create own slots without polluting Object.prototype.
	var pageProtoClean bool
	var pageToString, pageValueOf string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(baseURL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Click(chromedp.ID(`goPrototypePage`)),
		chromedp.WaitVisible(chromedp.ID(`screen-prototype-page`)),
		chromedp.Poll[chromedp.Void](`Boolean(window.__gofastr?._navHooks?.envelope)`),
		chromedptest.EvalInto(`Object.prototype.toString.value === undefined && Object.prototype.valueOf.value === undefined`, &pageProtoClean),
		chromedptest.EvalInto(`String(__gofastr.getSignal('toString'))`, &pageToString),
		chromedptest.EvalInto(`String(__gofastr.getSignal('valueOf'))`, &pageValueOf),
	); err != nil {
		t.Fatalf("chromedp (page-scoped prototype keys): %v", err)
	}
	if !pageProtoClean {
		t.Errorf("SECURITY: [runtime] applyPartialSeed polluted Object.prototype.toString.value or Object.prototype.valueOf.value")
	}
	if pageToString != "21" || pageValueOf != "22" {
		t.Errorf("page-scoped prototype signals = (%q, %q), want (\"21\", \"22\")", pageToString, pageValueOf)
	}
}

// A page whose cache entry was invalidated while it was live still
// leaves with its own page-scoped seed. The leave capture had only the
// route.* fold to fall back on, so Forward replayed /a's markup with the
// quantity Back had restored (#614).
func TestInvalidatedPageKeepsSeed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var back, fwd string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`),
		chromedp.Click(chromedp.ID(`goA`)),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(200*time.Millisecond),
		// An RPC write on /a drops its entry, as rpc.js does.
		chromedp.Evaluate[chromedp.Void](`__gofastr.invalidate('/a'); true`),
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &back),
		chromedp.Evaluate[chromedp.Void](`history.forward(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-a`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &fwd),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if back != "1" {
		t.Fatalf("Back to the boot page: quantity = %s, want 1", back)
	}
	if fwd != "10" {
		t.Errorf("Forward to the invalidated /a: quantity = %s, want its envelope's 10", fwd)
	}
}

// A plain partial (no envelope) the envelope navigator applied keeps its
// seed when the page is re-captured on leave. Its cache entry carries the
// island inline in its bytes, and the live DOM has merged it away, so the
// leave capture took the route keys alone; and a replay of an entry with
// no fills swapped the bytes and never applied the seed field. The
// outlet sits inside the slot, which loads the envelope module and lets a
// plain partial apply.
func TestEnvelopePlainPartialKeepsSeed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := plainPartialSeedServer(t)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var onP, home1, replayP string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`),
		chromedp.Click(chromedp.ID(`goP`)),
		chromedp.WaitVisible(chromedp.ID(`screen-p`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &onP),
		// Leaving /p re-captures it; the boot entry replays home.
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &home1),
		chromedp.Evaluate[chromedp.Void](`history.forward(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-p`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &replayP),
		// A page whose entry was invalidated still leaves softly.
		chromedp.Evaluate[chromedp.Void](`__gofastr.invalidate('*'); true`),
		chromedp.Click(chromedp.ID(`goHome`)),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onP != "4" || home1 != "1" {
		t.Fatalf("quantity on /p = %s and back home = %s, want 4 and 1", onP, home1)
	}
	if replayP != "4" {
		t.Errorf("Forward to the re-captured /p: quantity = %s, want its partial's 4", replayP)
	}
}

// plainPartialSeedServer serves "/" and "/p", each with a page-scoped
// quantity, answering navigations with plain (non-envelope) partials
// whose outlet sits inside the slot.
func plainPartialSeedServer(t *testing.T) *httptest.Server {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	page := func(seed, inner string) string {
		return `<!doctype html><html lang="en"><head><title>plain</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":["l:site"]},{"path":"/p","layouts":["l:site"]}]</script>` +
			`<script type="application/json" id="gofastr-signals">` + seed + `</script>` +
			`<script type="application/json" id="gofastr-signals-page">["quantity"]</script>` +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goP" href="/p">P</a><a id="goHome" href="/">home</a></nav>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + inner + `</main>` +
			`</div><script src="/__gofastr/runtime.js"></script></body></html>`
	}
	home := `<div data-cui-outlet="l:site#in" id="in">IN</div><p id="screen-home"><span data-cui-signal="quantity">1</span></p>`
	screenP := `<div data-cui-outlet="l:site#in" id="in">IN</div><p id="screen-p"><span data-cui-signal="quantity">4</span></p>`
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(coreJS))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, req *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := runtime.Module(name)
		if !ok {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(src))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if req.Header.Get("X-Gofastr-Navigate") == "1" {
			w.Header().Set("X-Gofastr-Partial", "true")
			w.Header().Set("X-Gofastr-Swap", "l:site")
			if req.URL.Path == "/p" {
				fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":4},"g":{"cart":0}}</script>`+screenP)
			} else {
				fmt.Fprint(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":1},"g":{"cart":0}}</script>`+home)
			}
			return
		}
		if req.URL.Path == "/p" {
			fmt.Fprint(w, page(`{"quantity":4,"cart":0}`, screenP))
			return
		}
		fmt.Fprint(w, page(`{"quantity":1,"cart":0}`, home))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// A whole document the envelope navigator swaps in applies its
// page-scoped seed: the cross-chain swap (/c) folded only the head's
// route.* keys, and a static host's document answer (/s, and /f through
// the whole-main fallback) read no seed at all, so the store kept the
// boot page's quantity.
func TestEnvelopeDocSwapAppliesPageSignals(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	for _, tc := range []struct{ link, screen, want string }{
		{"#goC", "#screen-c", "7"},
		{"#goS", "#screen-s", "5"},
		{"#goF", "#screen-f", "6"},
	} {
		t.Run(tc.screen, func(t *testing.T) { docSwapAppliesSeed(t, srv, tc.link, tc.screen, tc.want) })
	}
}

// docSwapAppliesSeed follows link from the boot page to the swapped-in
// document showing screen and checks its quantity is want, live and on
// the cached replay, with the user's global cart kept.
func docSwapAppliesSeed(t *testing.T, srv *httptest.Server, link, screen, want string) {
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var qty, back, cart string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; __gofastr.setSignal('cart', 3); true`),
		chromedp.Click(chromedp.CSS(link)),
		chromedp.WaitVisible(chromedp.CSS(screen)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &qty),
		chromedptest.EvalInto(`String(__gofastr.getSignal('cart'))`, &cart),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
		// The swapped document's cache entry replays its seed too.
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Evaluate[chromedp.Void](`history.forward(); true`),
		chromedp.WaitVisible(chromedp.CSS(screen)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &back),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("the navigation reloaded the document; the test needs a soft swap")
	}
	if qty != want {
		t.Errorf("quantity = %s after the swap, want the document's %s", qty, want)
	}
	if cart != "3" {
		t.Errorf("global cart = %s, want the user's 3", cart)
	}
	if back != want {
		t.Errorf("quantity = %s on the cached replay, want %s", back, want)
	}
}

// The entry a cross-chain swap caches holds the document's seed, so a
// Back inside the new chain replays it: /c's entry replays only from a
// page that has its l:other layer, here /c2, and the leave capture
// carries /c's own seed forward.
func TestEnvelopeCrossChainEntryKeepsSeed(t *testing.T) {
	chromedptest.Parallel(t)
	srv := envelopeSeedServer(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())
	var onC2, back string
	var soft bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
		chromedp.Sleep(500*time.Millisecond),
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`),
		chromedp.Click(chromedp.ID(`goC`)),
		chromedp.WaitVisible(chromedp.ID(`screen-c`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedp.Click(chromedp.ID(`goC2`)),
		chromedp.WaitVisible(chromedp.ID(`screen-c2`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &onC2),
		chromedp.Evaluate[chromedp.Void](`history.back(); true`),
		chromedp.WaitVisible(chromedp.ID(`screen-c`)),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`String(__gofastr.getSignal('quantity'))`, &back),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("a navigation reloaded the document; the test needs soft swaps")
	}
	if onC2 != "8" {
		t.Fatalf("quantity on /c2 = %s, want its document's 8", onC2)
	}
	if back != "7" {
		t.Errorf("Back to /c replayed quantity %s, want its document's 7", back)
	}
}
