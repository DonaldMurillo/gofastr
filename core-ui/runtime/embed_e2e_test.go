package runtime

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func TestEmbedContentPaintsStyled(t *testing.T) {
	t.Parallel()
	embedJS, err := EmbedJS()
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]http.HandlerFunc{
		"/e.js": func(w http.ResponseWriter, _ *http.Request) { writeJS(w, embedJS) },
		"/emb.css": func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(500 * time.Millisecond)
			writeCSS(w, `#probe{display:block;width:7px}`)
		},
		"/x": raJSON(`{}`),
		"/c": raHTML(`<div data-cui-comp="emb" id="probe">content</div>`),
		"/frame": raHTML(`<!doctype html><html><head>` +
			`<meta name="gofastr-embed" content='{"surface":"s","exchange":"/x","content":"/c"}'>` +
			`<script>window.__gofastr_catalog={"emb":{"stylePath":"/emb.css","version":"1"}};</script></head>` +
			`<body><div id="gofastr-embed-root" data-cui-embed-state="loading"></div>` +
			`<script>new MutationObserver(() => { const p = document.getElementById('probe');` +
			` if (p && window.__probeW === undefined) window.__probeW = p.getBoundingClientRect().width; })` +
			`.observe(document.body, { childList: true, subtree: true });</script>` +
			`<script src="/e.js"></script></body></html>`),
	}
	s := newRASite(t, raFullJS(t), `<!doctype html><html><body><iframe id="fr" src="/frame" style="width:600px"></iframe></body></html>`, routes)
	tab := openTab(t, "", chromedptest.Timeout(60*time.Second))
	tab.do(
		embedTokenGiven(s.srv.URL),
		chromedp.Poll[chromedp.Void](`document.getElementById('fr').contentWindow.__probeW !== undefined`, chromedp.WithPollingTimeout(20*time.Second)),
	)
	if w := tab.evalFloat(`document.getElementById('fr').contentWindow.__probeW`); w != 7 {
		t.Errorf("embedded component was %vpx wide on DOM entry, want 7", w)
	}
}

func TestEmbedLoaderDestroyStopsWatchdog(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser test")
	}
	base := newRuntimeSite(t,
		jsRoute("/loader.js", MustEmbedLoaderJS()),
		htmlRoute("/{$}", `<!doctype html><html><head><title>host</title></head><body>
<div id="kept"></div><div id="gone"></div>
<script>window.__errors = []; const realST = window.setTimeout; window.setTimeout = (fn, ms, ...r) => realST(fn, ms === 20000 ? 100 : ms, ...r);</script>
<script src="/loader.js" data-target="#none"></script></body></html>`),
	)
	tab := openTab(t, base+"/")
	tab.waitJS(`!!window.GoFastrEmbed`)
	tab.eval(`(() => {
		const mount = (name) => GoFastrEmbed.mount({
			origin: location.origin, surface: name, token: 't', target: '#' + name,
			onError: (d) => window.__errors.push(name + ':' + d.code),
		});
		mount('kept'); mount('gone').destroy();
	})()`)
	tab.waitJS(`window.__errors.includes('kept:no-ready')`)
	time.Sleep(300 * time.Millisecond)
	var errs []string
	tab.evalJSON(`window.__errors`, &errs)
	for _, e := range errs {
		if strings.HasPrefix(e, "gone:") {
			t.Fatalf("destroyed embed reported %q; errors = %v", e, errs)
		}
	}
}
