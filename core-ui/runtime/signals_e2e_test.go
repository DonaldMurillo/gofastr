package runtime

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

func computedServer(t *testing.T, head, body, reducers string) string {
	t.Helper()
	base := newRuntimeSite(t,
		jsRoute("/reducers.js", "window.__gofastr = window.__gofastr || {};\nconst R = (window.__gofastr._reducers = window.__gofastr._reducers || {});\n"+reducers),
		htmlRoute("/", `<!doctype html><html><head>`+head+`</head><body>`+body+`<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script><script src="/reducers.js"></script></body></html>`),
	)
	return base + "/"
}

func TestComputedModule_NoEval(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile("src/computed.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []*regexp.Regexp{regexp.MustCompile(`\beval\s*\(`), regexp.MustCompile(`new\s+Function\b`)} {
		if bad.Match(src) {
			t.Errorf("computed.js uses dynamic-code sink matching %s", bad)
		}
	}
}

func TestComputed_RecomputesOnDepChange(t *testing.T) {
	t.Parallel()
	url := computedServer(t, `<script type="application/json" id="gofastr-signals">{"org.company":"Acme"}</script>`,
		`<span id="company" data-cui-signal="org.company">Acme</span><h1 id="greeting" data-cui-signal="org.greeting" data-cui-computed="greet" data-cui-computed-deps="org.company"></h1><button id="rename" data-cui-signal-set="org.company:Globex">rename</button>`,
		`R.greet = (v) => 'Hello ' + v['org.company'];`)
	tab := openTab(t, url, chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.getElementById('greeting').textContent === 'Hello Acme'`)
	tab.click("#rename")
	tab.waitJS(`document.getElementById('greeting').textContent === 'Hello Globex'`)
}

func TestComputed_CycleStops(t *testing.T) {
	t.Parallel()
	url := computedServer(t, `<script type="application/json" id="gofastr-signals">{"c.x":0}</script>`,
		`<span id="a" data-cui-signal="c.a" data-cui-computed="ra" data-cui-computed-deps="c.x,c.b"></span><span id="b" data-cui-signal="c.b" data-cui-computed="rb" data-cui-computed-deps="c.a"></span><button id="bump" data-cui-signal-set="c.x:1">bump</button>`,
		`window.__raCalls = 0; R.ra = (v) => { window.__raCalls++; return String(v['c.x']) + 'a'; }; R.rb = (v) => String(v['c.a']) + 'b';`)
	tab := openTab(t, url, chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`document.getElementById('b').textContent === '0ab'`)
	before := tab.evalInt(`window.__raCalls`)
	tab.click("#bump")
	tab.waitJS(`document.getElementById('b').textContent === '1ab'`)
	if after := tab.evalInt(`window.__raCalls`); after-before != 1 {
		t.Errorf("one write ran reducer ra %d times, want 1", after-before)
	}
	if a, b := tab.text("#a"), tab.text("#b"); a != "1a" || b != "1ab" {
		t.Errorf("a, b = %q, %q, want 1a, 1ab", a, b)
	}
}

func TestComputedKeepsUntrustedFromDeps(t *testing.T) {
	t.Parallel()
	url := computedServer(t, ``,
		`<div id="out" data-cui-signal="page.out" data-cui-signal-mode="html" data-cui-computed="echo" data-cui-computed-deps="page.q"></div>`,
		`R.echo = (v) => v['page.q'] == null ? '' : String(v['page.q']);`)
	tab := openTab(t, url, chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.waitJS(`!!(window.__gofastr.loadedModules || {}).computed && !!window.__gofastr._reducers.echo`, chromedp.WithPollingTimeout(10*time.Second))
	tab.eval(`window.__gofastr.setSignal('page.q', '<img id="evil" src="x">', {untrusted: true}); true`)
	if tab.evalBool(`!!document.getElementById('evil')`) || tab.evalStr(`document.getElementById('out').textContent`) != `<img id="evil" src="x">` {
		t.Fatal("untrusted dep rendered as markup")
	}
	if !tab.evalBool(`window.__gofastr.setSignal('page.q', '<b id="fine">ok</b>'); !!document.getElementById('fine')`) {
		t.Fatal("trusted dep write must render markup")
	}
}

func TestBackRestoresFirstPageSignals(t *testing.T) {
	t.Parallel()
	base := newRuntimeSite(t,
		route("/b", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Partial", "true")
			writeHTML(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":10},"g":{"cart":0}}</script><h1 id="pageB">Page B</h1><span id="bqty" data-cui-signal="quantity">10</span><a id="toa" href="/">to A</a>`)
		}),
		htmlRoute("/", htmlDoc(
			`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/b"}]</script><script type="application/json" id="gofastr-signals">{"quantity":1,"cart":0,"note":"\u003c/script\u003e\u003cb id=pwn\u003ex\u003c/b\u003e"}</script><script type="application/json" id="gofastr-signals-page">["quantity","note"]</script>`,
			`<main role="main" tabindex="-1"><h1 id="pageA">Page A</h1><span id="qty" data-cui-signal="quantity">1</span><button id="inc" data-cui-signal-inc="quantity">+</button><button id="cart" data-cui-signal-inc="cart">add</button><a id="tob" href="/b">to B</a></main><span id="ready">ready</span>`,
		)),
	)
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	tab.click("#cart")
	tab.click("#tob")
	tab.waitVisible("#pageB")
	tab.eval(`history.back()`)
	tab.waitVisible("#pageA")
	time.Sleep(200 * time.Millisecond)
	if tab.evalStr(`String(__gofastr.getSignal('quantity'))`) != "1" {
		t.Errorf("after Back quantity != 1")
	}
	if tab.evalBool(`!!document.getElementById('pwn')`) || tab.evalStr(`String(__gofastr.getSignal('note'))`) != `</script><b id=pwn>x</b>` {
		t.Errorf("replayed seed island broke out of script tag")
	}
	tab.click("#inc")
	if tab.text("#qty") != "2" || tab.evalStr(`String(__gofastr.getSignal('cart'))`) != "1" {
		t.Errorf("post-Back qty=%q cart=%q", tab.text("#qty"), tab.evalStr(`String(__gofastr.getSignal('cart'))`))
	}
}

func TestFullDocNavAppliesPageSignals(t *testing.T) {
	t.Parallel()
	doc := func(seed, body string) string {
		return htmlDoc(
			`<title>t</title><script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/c","layouts":["l:site"]},{"path":"/d"}]</script><script type="application/json" id="gofastr-signals">`+seed+`</script><script type="application/json" id="gofastr-signals-page">["quantity"]</script>`,
			body+`<span id="ready">ready</span>`,
		)
	}
	base := newRuntimeSite(t,
		htmlRoute("/c", doc(`{"quantity":7,"cart":0}`, `<div data-cui-layout="site" data-cui-layout-key="l:site"><main role="main" tabindex="-1" data-cui-layout-slot="l:site"><h1 id="pageC">Page C</h1><span data-cui-signal="quantity">7</span></main></div>`)),
		htmlRoute("/d", doc(`{"quantity":5,"cart":0}`, `<main role="main" tabindex="-1"><h1 id="pageD">Page D</h1><span data-cui-signal="quantity">5</span></main>`)),
		htmlRoute("/", doc(`{"quantity":1,"cart":0}`, `<main role="main" tabindex="-1"><h1 id="pageA">Page A</h1><span data-cui-signal="quantity">1</span><button id="cart" data-cui-signal-inc="cart">add</button><a id="toc" href="/c">to C</a><a id="tod" href="/d">to D</a></main>`)),
	)
	for _, tc := range []struct{ link, page, want string }{{"#toc", "#pageC", "7"}, {"#tod", "#pageD", "5"}} {
		t.Run(tc.page, func(t *testing.T) {
			tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
			tab.waitVisible("#ready")
			tab.eval(`window.__softMark = 1`)
			tab.click("#cart")
			tab.click(tc.link)
			tab.waitVisible(tc.page)
			time.Sleep(200 * time.Millisecond)
			if !tab.evalBool(`window.__softMark === 1`) {
				t.Fatal("navigation reloaded document")
			}
			if q, c := tab.evalStr(`String(__gofastr.getSignal('quantity'))`), tab.evalStr(`String(__gofastr.getSignal('cart'))`); q != tc.want || c != "1" {
				t.Errorf("quantity=%s cart=%s, want %s / 1", q, c, tc.want)
			}
		})
	}
}

func TestFallbackToastUsesRoleOnly(t *testing.T) {
	feedback, ok := Module("headless-feedback")
	if !ok {
		t.Fatal("headless-feedback module is not registered")
	}
	for _, blocked := range []bool{true, false} {
		name := "missing-stack"
		if blocked {
			name = "missing-module"
		}
		t.Run(name, func(t *testing.T) { fallbackToastCase(t, feedback, blocked) })
	}
}

func fallbackToastCase(t *testing.T, feedback string, blocked bool) {
	var reqs atomic.Int32
	base := newRuntimeSite(t,
		route("/__gofastr/runtime/headless-feedback.js", func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			if blocked {
				http.NotFound(w, r)
				return
			}
			writeJS(w, feedback)
		}),
		route("/notify", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Gofastr-Toast", `[{"title":"Default"},{"title":"Info","variant":"info"},{"title":"Success","variant":"success"},{"title":"Warning","variant":"warning"},{"title":"Danger","variant":"danger"},{"title":"Custom","variant":"brand"}]`)
			writeJSON(w, `{"success":true}`)
		}),
		htmlRoute("/", htmlDoc(`<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>`, `<main tabindex="-1"><button id="notify" data-cui-rpc="/notify" data-cui-rpc-method="POST">Notify</button></main>`)),
	)
	tab := openTab(t, base)
	tab.click("#notify")
	tab.waitJS(`document.querySelector('[data-cui-toast-fallback]')?.children.length === 6`)
	var rows []struct {
		Title   string `json:"title"`
		Role    string `json:"role"`
		HasLive bool   `json:"hasLive"`
	}
	tab.evalJSON(`Array.from(document.querySelector('[data-cui-toast-fallback]').children, row => ({title: row.querySelector('strong').textContent, role: row.getAttribute('role'), hasLive: row.hasAttribute('aria-live')}))`, &rows)
	if reqs.Load() == 0 || tab.evalBool(`!!window.__gofastr.loadedModules['headless-feedback']`) == blocked {
		t.Fatalf("feedback path not exercised: reqs=%d blocked=%t", reqs.Load(), blocked)
	}
	for _, row := range rows {
		want := "status"
		if row.Title == "Warning" || row.Title == "Danger" {
			want = "alert"
		}
		if row.Role != want || row.HasLive {
			t.Errorf("%s: role=%q hasLive=%t, want %q only", row.Title, row.Role, row.HasLive, want)
		}
	}
}

type signalNode struct {
	ID     string  `json:"id"`
	Role   string  `json:"role"`
	Live   *string `json:"live"`
	Atomic *string `json:"atomic"`
}

func signalNodeWant(id string) (wantRole, wantLive string) {
	wantRole = "status"
	switch id {
	case "alert":
		wantRole = "alert"
	case "group":
		wantRole, wantLive = "group", "polite"
	case "padded":
		wantRole = " alert "
	case "tokens":
		wantRole = "alert group"
	case "fallback":
		wantRole = "unsupported alert"
	case "dialog":
		wantRole, wantLive = "alertdialog", "polite"
	case "off":
		wantRole, wantLive = "group", "off"
	case "override":
		wantLive = "off"
	case "attr", "html":
		wantRole = ""
	}
	return wantRole, wantLive
}

func checkSignalNode(t *testing.T, path string, node signalNode) {
	t.Helper()
	wantRole, wantLive := signalNodeWant(node.ID)
	if node.Role != wantRole || (node.Live != nil) != (wantLive != "") || node.Live != nil && *node.Live != wantLive {
		t.Errorf("%s %s: role=%q live=%v, want %q / %q", path, node.ID, node.Role, node.Live, wantRole, wantLive)
	}
	if node.ID == "attr" || node.ID == "html" {
		if node.Atomic != nil {
			t.Errorf("%s %s: non-text binding gained aria-atomic", path, node.ID)
		}
	} else if node.Atomic == nil || *node.Atomic != "true" {
		t.Errorf("%s %s: text binding lost aria-atomic", path, node.ID)
	}
}

func TestSignalRolesAvoidDuplicateLive(t *testing.T) {
	base := newRuntimeSite(t, htmlRoute("/", htmlDoc(
		`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/next"}]</script>`,
		`<main tabindex="-1">
		<span id="plain" data-cui-signal="plain">0</span><span id="status" role="status" data-cui-signal="status">0</span>
		<span id="alert" role="alert" data-cui-signal="alert">0</span><span id="group" role="group" data-cui-signal="group">0</span>
		<span id="padded" role=" alert " data-cui-signal="padded">0</span><span id="tokens" role="alert group" data-cui-signal="tokens">0</span>
		<span id="fallback" role="unsupported alert" data-cui-signal="fallback">0</span><span id="dialog" role="alertdialog" data-cui-signal="dialog">0</span>
		<span id="off" role="group" aria-live="off" data-cui-signal="off">0</span><span id="override" role="status" aria-live="off" data-cui-signal="override">0</span>
		<span id="attr" data-cui-signal="attr" data-cui-signal-mode="attr" data-cui-signal-attr="title">0</span><span id="html" data-cui-signal="html" data-cui-signal-mode="html">0</span></main>`,
	)))
	tab := openTab(t, base)
	for _, path := range []string{"/", "/next"} {
		if path != "/" {
			tab.eval(`window.__signalBeforeNav = document.getElementById('plain'); window.__gofastr.navigate('/next')`)
			tab.waitJS(`location.pathname === '/next' && document.getElementById('plain') !== window.__signalBeforeNav`)
		}
		tab.waitJS(`document.getElementById('plain')?.getAttribute('aria-atomic') === 'true'`)
		var nodes []signalNode
		tab.evalJSON(`Array.from(document.querySelectorAll('[data-cui-signal]'), n => ({id:n.id, role:n.getAttribute('role')||'', live:n.getAttribute('aria-live'), atomic:n.getAttribute('aria-atomic')}))`, &nodes)
		if len(nodes) != 12 {
			t.Fatalf("%s: got %d signal nodes, want 12", path, len(nodes))
		}
		for _, n := range nodes {
			checkSignalNode(t, path, n)
		}
	}
}

func startSeedSite(t *testing.T, seedJSON string) string {
	t.Helper()
	return newRuntimeSite(t, htmlRoute("/", htmlDoc(
		`<script type="application/json" id="gofastr-signals">`+seedJSON+`</script>`,
		`<span id="consumer" data-cui-signal="greeting">PLACEHOLDER</span><span id="ready">ready</span>`,
	)))
}

func TestSeed_GetSignalReturnsSeededValueBeforeInteraction(t *testing.T) {
	t.Parallel()
	tab := openTab(t, startSeedSite(t, `{"greeting":"hello","count":5,"open":true}`)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if tab.evalStr(`window.__gofastr.getSignal('greeting')`) != "hello" || tab.evalInt(`window.__gofastr.getSignal('count')`) != 5 || !tab.evalBool(`window.__gofastr.getSignal('open')`) {
		t.Error("boot signal seed not applied")
	}
}

func TestSeed_NoBlockLeavesSignalsEmpty(t *testing.T) {
	t.Parallel()
	base := newRuntimeSite(t, pageRoute("/", `<span id="ready">ready</span>`))
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if typ := tab.evalStr(`typeof window.__gofastr.getSignal('nope')`); typ != "undefined" {
		t.Errorf("unset signal type = %q, want undefined", typ)
	}
}

func TestSeed_MalformedBlockIsIgnored(t *testing.T) {
	t.Parallel()
	tab := openTab(t, startSeedSite(t, `{not valid json`)+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if tab.evalStr(`document.getElementById('ready').textContent`) != "ready" {
		t.Error("boot broke on malformed seed island")
	}
}

func TestSignalAttrFalseRemovesBoolean(t *testing.T) {
	t.Parallel()
	bind := func(sig, attr string) string {
		return fmt.Sprintf(`data-cui-signal="%s" data-cui-signal-mode="attr" data-cui-signal-attr="%s"`, sig, attr)
	}
	base := newRuntimeSite(t, pageRoute("/",
		`<button id="btn" `+bind("busy", "disabled")+` disabled>save</button>`+
			`<p id="note" `+bind("gone", "hidden")+` hidden>note</p>`+
			`<details id="more" `+bind("expanded", "open")+` open><summary>s</summary>body</details>`+
			`<select id="sel"><option>a</option><option id="opt" `+bind("pick", "selected")+`>b</option></select>`+
			`<input id="box" type="checkbox" `+bind("agree", "checked")+`>`+
			`<input id="name" `+bind("name", "value")+` value="first">`+
			`<button id="tog" `+bind("exp", "aria-expanded")+` aria-expanded="true">t</button><span id="ready">ready</span>`))
	const read = `(() => { const $ = (id) => document.getElementById(id); return {btnAttr:$('btn').hasAttribute('disabled'),btnProp:$('btn').disabled,noteAttr:$('note').hasAttribute('hidden'),noteProp:$('note').hidden,moreAttr:$('more').hasAttribute('open'),moreProp:$('more').open,optProp:$('opt').selected,boxAttr:$('box').hasAttribute('checked'),boxProp:$('box').checked,name:$('name').value,aria:$('tog').getAttribute('aria-expanded')}; })()`
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	tab.do(chromedp.Click(chromedp.ID(`box`)), chromedp.SetValue(chromedp.ID(`sel`), "b"), chromedp.SetValue(chromedp.ID(`sel`), "a"), chromedp.Click(chromedp.ID(`name`)), chromedp.SendKeys(chromedp.ID(`name`), "typed"))
	tab.eval(`(() => { const G = window.__gofastr; for (const n of ['busy','gone','expanded','pick','agree','exp']) G.setSignal(n, false); G.setSignal('name', 'second'); })()`)
	var off, on map[string]any
	tab.evalJSON(read, &off)
	tab.eval(`(() => { const G = window.__gofastr; for (const n of ['busy','gone','expanded','pick','agree','exp']) G.setSignal(n, true); })()`)
	tab.evalJSON(read, &on)
	assertMapEq(t, "false", off, map[string]any{"btnAttr": false, "btnProp": false, "noteAttr": false, "noteProp": false, "moreAttr": false, "moreProp": false, "optProp": false, "boxAttr": false, "boxProp": false, "name": "second", "aria": "false"})
	assertMapEq(t, "true", on, map[string]any{"btnAttr": true, "btnProp": true, "noteAttr": true, "noteProp": true, "moreAttr": true, "moreProp": true, "optProp": true, "boxAttr": true, "boxProp": true, "name": "second", "aria": "true"})
}

func assertMapEq(t *testing.T, label string, got, want map[string]any) {
	t.Helper()
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: %s = %v, want %v", label, k, got[k], w)
		}
	}
}

func TestSignalSetBareNameSetsEmptyString(t *testing.T) {
	t.Parallel()
	srv, _, _ := busyRig(t, `<span id="out" data-cui-signal="draft">typed</span><button id="fill" data-cui-signal-set="draft:kept">fill</button><button id="clear" data-cui-signal-set="draft">clear</button><button id="colon" data-cui-signal-set="draft:">colon</button><button id="noname" data-cui-signal-set=":x">noname</button>`)
	tab := openTab(t, srv.URL)
	tab.waitReady("#clear")
	tab.waitJS(`!!(window.__gofastr && window.__gofastr.getSignal)`)
	check := func(id, want string) {
		t.Helper()
		tab.click("#" + id)
		time.Sleep(100 * time.Millisecond)
		if txt, val := tab.text("#out"), tab.evalStr(`String(window.__gofastr.getSignal('draft'))`); txt != want || val != want {
			t.Errorf("after %s: text=%q val=%q, want %q", id, txt, val, want)
		}
	}
	check("fill", "kept")
	check("noname", "kept")
	check("clear", "")
	check("fill", "kept")
	check("colon", "")
}

func TestSetSignal_EscapesSpecialCharName(t *testing.T) {
	t.Parallel()
	base := newRuntimeSite(t, pageRoute("/", `<span id="t" data-cui-signal='a"]b'>old</span><span id="ready">ready</span>`))
	tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
	tab.waitVisible("#ready")
	if threw := tab.evalStr(`(function(){try{window.__gofastr.setSignal('a"]b','hello');return '';}catch(e){return String(e);}})()`); threw != "" {
		t.Errorf("setSignal threw on metachar name: %s", threw)
	}
	if txt := tab.text("#t"); txt != "hello" {
		t.Errorf("signal node text=%q, want hello", txt)
	}
}

func TestBootSeedCreatesPrototypeNamedSignals(t *testing.T) {
	t.Parallel()
	base := newRuntimeSite(t, htmlRoute("/", htmlDoc(`<script type="application/json" id="gofastr-signals">{"toString":"seeded","valueOf":"v"}</script>`, `<span id="ready">ready</span>`)))
	tab := openTab(t, base+"/", chromedptest.Timeout(60*time.Second))
	tab.waitVisible("#ready")
	var got map[string]any
	tab.evalJSON(`(() => { const G = window.__gofastr; return {ts:G.getSignal('toString')??null, vo:G.getSignal('valueOf')??null, own:Object.prototype.hasOwnProperty.call(G._signals,'toString'), leaked:Object.prototype.toString.value!==undefined||Object.prototype.valueOf.value!==undefined}; })()`, &got)
	if got["ts"] != "seeded" || got["vo"] != "v" || got["own"] != true || got["leaked"] != false {
		t.Fatalf("prototype-named seed keys: %v", got)
	}
}

func TestSwappedGlobalBindingShowsStore(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct{ name, head string }{
		{"page list", `<script type="application/json" id="gofastr-signals">{"quantity":1,"cart":0}</script><script type="application/json" id="gofastr-signals-page">["quantity"]</script>`},
		{"globals only", `<script type="application/json" id="gofastr-signals">{"cart":0}</script>`},
	} {
		t.Run(arm.name, func(t *testing.T) {
			base := newRuntimeSite(t,
				route("/b", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Gofastr-Partial", "true")
					writeHTML(w, `<script type="application/json" id="gofastr-signals-partial">{"p":{"quantity":10},"g":{"cart":0}}</script><h1 id="pageB">Page B</h1><span id="bcart" data-cui-signal="cart">0</span><button id="badd" data-cui-signal-inc="cart">add</button>`)
				}),
				route("/c", func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Gofastr-Partial", "true")
					writeHTML(w, `<h1 id="pageC">Page C</h1><button id="cadd" data-cui-signal-inc="cart">add</button>`)
				}),
				htmlRoute("/", htmlDoc(`<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/b"},{"path":"/c"}]</script>`+arm.head,
					`<main role="main" tabindex="-1"><h1 id="pageA">Page A</h1><span id="acart" data-cui-signal="cart">0</span><button id="aadd" data-cui-signal-inc="cart">add</button><a id="tob" href="/b">to B</a><a id="toc" href="/c">to C</a></main><span id="ready">ready</span>`)),
			)
			tab := openTab(t, base+"/", chromedptest.Timeout(90*time.Second))
			tab.waitVisible("#ready")
			tab.click("#toc")
			tab.waitVisible("#pageC")
			tab.click("#cadd")
			tab.eval(`history.back()`)
			tab.waitVisible("#pageA")
			time.Sleep(200 * time.Millisecond)
			if v := tab.text("#acart"); v != "1" {
				t.Errorf("back from unseeded page = %q, want 1", v)
			}
			tab.click("#tob")
			tab.waitVisible("#pageB")
			if v := tab.text("#bcart"); v != "1" {
				t.Errorf("fresh badge on B = %q, want 1", v)
			}
			tab.click("#badd")
			tab.eval(`history.back()`)
			tab.waitVisible("#pageA")
			time.Sleep(200 * time.Millisecond)
			if v := tab.text("#acart"); v != "2" {
				t.Errorf("back on A = %q, want 2", v)
			}
			tab.click("#aadd")
			tab.eval(`history.forward()`)
			tab.waitVisible("#pageB")
			time.Sleep(200 * time.Millisecond)
			if v := tab.text("#bcart"); v != "3" {
				t.Errorf("forward on B = %q, want 3", v)
			}
		})
	}
}
