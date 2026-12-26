package runtime_test

import (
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

// nonHTMLServer: "/raw", "/rawp" and "/rawx" answer 200 text/markdown,
// the shape of a docs site's raw-markdown route under a catch-all page
// route. "/raw" shares the boot page's layout chain; "/rawx" sits on a
// chain the boot page lacks, so the cross-chain leg fetches it. envelope
// puts the boot page on a layout with an outlet, which loads the envelope
// module; "/plain" and "/rawp" declare no layouts, so a move between them
// after that module loaded takes its same-chain leg into a bare <main>.
func nonHTMLServer(t *testing.T, envelope bool) *httptest.Server {
	t.Helper()
	coreJS, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	main := `<main role="main" tabindex="-1" id="main"><p id="screen-home">HOME</p></main>`
	site := `[]`
	if envelope {
		main = `<div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<div data-cui-outlet="l:site#side" id="side">SIDE</div>` +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main"><p id="screen-home">HOME</p></main></div>`
		site = `["l:site"]`
	}
	doc := func(main string) string {
		return `<!doctype html><html lang="en"><head><title>nonhtml</title>` +
			`<script type="application/json" id="gofastr-routes">[{"path":"/","layouts":` + site + `},{"path":"/mixed","layouts":` + site + `},{"path":"/raw","layouts":` + site + `},{"path":"/plain","layouts":[]},{"path":"/rawp","layouts":[]},{"path":"/rawx","layouts":["l:other"]}]</script>` +
			`</head><body><nav><a id="goRaw" href="/raw">raw</a><a id="goRawX" href="/rawx">rawx</a><a id="goPlain" href="/plain">plain</a><a id="goRawP" href="/rawp">rawp</a><a id="goMixed" href="/mixed">mixed</a></nav>` +
			main + `<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	page, plain := doc(main), doc(`<main role="main" tabindex="-1" id="main"><p id="screen-plain">PLAIN</p></main>`)
	mixed := doc(strings.Replace(main, `<p id="screen-home">HOME</p>`, `<p id="screen-mixed">MIXED</p>`, 1))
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
		switch req.URL.Path {
		case "/mixed":
			w.Header().Set("Content-Type", "Text/HTML; Charset=UTF-8")
			fmt.Fprint(w, mixed)
			return
		case "/raw", "/rawp", "/rawx":
			w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			fmt.Fprint(w, "# Raw\n\nnot a page\n")
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if req.URL.Path == "/plain" {
			fmt.Fprint(w, plain)
			return
		}
		fmt.Fprint(w, page)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestNavAcceptsMixedCaseHTMLAnswer(t *testing.T) {
	chromedptest.Parallel(t)
	for _, envelope := range []bool{false, true} {
		t.Run(fmt.Sprintf("envelope=%v", envelope), func(t *testing.T) { navAcceptsMixedCaseHTML(t, envelope) })
	}
}

// navAcceptsMixedCaseHTML checks a Text/HTML answer swaps in softly,
// through the envelope navigator when envelope.
func navAcceptsMixedCaseHTML(t *testing.T, envelope bool) {
	srv := nonHTMLServer(t, envelope)
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	if err := chromedp.Do(ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.CSS("#screen-home"))); err != nil {
		t.Fatal(err)
	}
	if envelope {
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`void window.__gofastr.loadModule('envelope')`)); err != nil {
			t.Fatal(err)
		}
	}
	hook := fmt.Sprintf("!!window.__gofastr?._navHooks?.envelope?.nav === %t", envelope)
	if err := chromedptest.Poll(ctx, hook, 10*time.Second); err != nil {
		t.Fatalf("waiting for navigator mode: %v", err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1`),
		chromedp.Click(chromedp.CSS("#goMixed")),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedptest.Poll(ctx, `location.pathname === '/mixed' && !!document.getElementById('screen-mixed')`, 10*time.Second); err != nil {
		t.Fatalf("mixed-case HTML response did not swap in: %v", err)
	}
	var soft bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`window.__softMark === 1`, &soft)); err != nil {
		t.Fatal(err)
	}
	if !soft {
		t.Fatal("the navigation reloaded the document")
	}
}

// A 200 answer that is not HTML (2026-10-27 bug bash W4: a docs site's
// raw-markdown route under its catch-all) is refused like a non-HTML
// error status: the toast names it, the URL goes back and the page
// stays. The navigator swapped the parsed text's missing <main> in as ”
// and cached the blank screen.
func TestNavRefusesNonHTMLAnswer(t *testing.T) {
	chromedptest.Parallel(t)
	cases := []nonHTMLCase{
		{"", "#goRaw", "screen-home", "HOME", "/"},
		{"", "#goRawX", "screen-home", "HOME", "/"},
		{"#goPlain", "#goRawP", "screen-plain", "PLAIN", "/plain"},
	}
	for _, envelope := range []bool{false, true} {
		srv := nonHTMLServer(t, envelope)
		for _, c := range cases {
			t.Run(fmt.Sprintf("envelope=%v/%s%s", envelope, c.via, c.link), func(t *testing.T) { navRefusesNonHTML(t, srv, c) })
		}
	}
}

// nonHTMLCase follows link, after via when set, and wants the keep
// element still showing text at the path at.
type nonHTMLCase struct{ via, link, keep, text, at string }

func navRefusesNonHTML(t *testing.T, srv *httptest.Server, c nonHTMLCase) {
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	acts := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srv.URL + "/"),
		chromedp.WaitVisible(chromedp.ID(`screen-home`)),
	}
	if c.via != "" {
		acts = append(acts, chromedp.Click(chromedp.CSS(c.via)), chromedp.WaitVisible(chromedp.ID(`#`+c.keep)))
	}
	var kept, path string
	var soft bool
	acts = append(acts,
		chromedp.Evaluate[chromedp.Void](`window.__softMark = 1; true`),
		chromedp.Click(chromedp.CSS(c.link)),
		chromedp.Sleep(1500*time.Millisecond),
		chromedptest.EvalInto(`(document.getElementById('`+c.keep+`') || {}).textContent || ''`, &kept),
		chromedptest.EvalInto(`location.pathname`, &path),
		chromedptest.EvalInto(`window.__softMark === 1`, &soft),
	)
	if err := chromedp.Do(ctx, acts...); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !soft {
		t.Fatal("the navigation reloaded the document")
	}
	if kept != c.text || path != c.at {
		t.Fatalf("after a text/markdown answer: %s %q at %s, want the page kept at %s", c.keep, kept, path, c.at)
	}
}
