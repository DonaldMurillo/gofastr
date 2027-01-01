//gofastr:test-reads *.js
//gofastr:test-reads framework/ui/lightbox.js framework/ui/lightbox-zoom.js framework/ui/lightbox.go
package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/internal/treegate"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A browser that refuses Web Storage (blocked site data, some private modes, a sandboxed frame) makes every.
func TestColorSchemeToggleWorksWithStorageBlocked(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := ColorSchemeJS()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<!doctype html><html><head><script>
Object.defineProperty(window, 'localStorage', { configurable: true, get() { throw new DOMException('blocked', 'SecurityError'); } });
</script><script>`+js+`</script></head><body>Theme</body></html>`)
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	var scheme, got, theme, themeGot string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](`__gofastr_colorScheme.set(document.documentElement.dataset.colorScheme === 'dark' ? 'light' : 'dark'); 0`), chromedptest.EvalInto(`document.documentElement.dataset.colorScheme`, &scheme), chromedptest.EvalInto(`__gofastr_colorScheme.get()`, &got), chromedptest.EvalInto(`__gofastr_theme.set('cui-theme-abc'); [...document.documentElement.classList].join(' ')`, &theme), chromedptest.EvalInto(`__gofastr_theme.get()`, &themeGot))
	if got != scheme {
		t.Errorf("colorScheme.get() = %q after set() applied %q: a toggle reading get() is stuck", got, scheme)
	}
	if theme != "cui-theme-abc" || themeGot != "cui-theme-abc" {
		t.Errorf("theme.set with storage blocked: classes %q, get() %q; want cui-theme-abc for both", theme, themeGot)
	}
	var light string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`__gofastr_colorScheme.set('light'); __gofastr_colorScheme.set('dark'); document.documentElement.dataset.colorScheme`, &light))
	if light != "dark" {
		t.Errorf("set('dark') with storage blocked left data-color-scheme %q", light)
	}
}

func TestColorSchemeAndThemeFollowOtherTabs(t *testing.T) {
	chromedptest.Parallel(t)
	js, err := ColorSchemeJS()
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<!doctype html><html><head><script>"+js+"</script></head><body>Theme</body></html>")
	}))
	defer srv.Close()
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](`__gofastr_colorScheme.set('light')`))
	other, cancel := chromedp.NewContext(ctx)
	defer cancel()
	chromedptest.MustDo(t, other, chromedp.Navigate(srv.URL), chromedp.Evaluate[chromedp.Void](`__gofastr_colorScheme.set('dark'); __gofastr_theme.set('cui-theme-abc')`))
	chromedptest.MustDof(t, ctx, "other tab's preference did not arrive", chromedp.Poll[chromedp.Void](`document.documentElement.dataset.colorScheme === 'dark' && document.documentElement.classList.contains('cui-theme-abc')`))
	chromedptest.MustDo(t, other, chromedp.Evaluate[chromedp.Void](`localStorage.clear()`))
	chromedptest.MustDof(t, ctx, "returning to automatic mode lost OS updates", chromedp.Poll[chromedp.Void](`!document.documentElement.classList.contains('cui-theme-abc') && __gofastr_colorScheme.get() === 'auto'`), chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "dark"}}}), chromedp.Poll[chromedp.Void](`document.documentElement.dataset.colorScheme === 'dark'`), chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: "light"}}}), chromedp.Poll[chromedp.Void](`document.documentElement.dataset.colorScheme === 'light'`))
}

// desktop.available is the boolean the d.ts and the docs promise: false in a plain browser, so a truthiness guard.
func TestDesktopAvailableIsABoolean(t *testing.T) {
	chromedptest.Parallel(t)
	module, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"></head><body>
<script>%s</script>
</body></html>`, module)
	}))
	t.Cleanup(server.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp navigate", chromedp.Navigate(server.URL))
	var plain, marked string
	chromedptest.MustDof(t, ctx, "chromedp evaluate", chromedptest.EvalInto(`typeof __gofastr.desktop.available + ':' + __gofastr.desktop.available + ':' + (__gofastr.desktop.available ? 'guarded-in' : 'guarded-out')`, &plain), chromedptest.EvalInto(`window.__gofastr_desktop = {}; typeof __gofastr.desktop.available + ':' + __gofastr.desktop.available`, &marked))
	if plain != "boolean:false:guarded-out" {
		t.Errorf("plain browser available = %s, want boolean:false:guarded-out", plain)
	}
	if marked != "boolean:true" {
		t.Errorf("with the host marker available = %s, want boolean:true", marked)
	}
}

func TestDesktopStartDragUsesWebView2Channel(t *testing.T) {
	chromedptest.Parallel(t)
	module, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"></head><body>
<script>window.__dragMessages = []; window.chrome = window.chrome || {}; window.chrome.webview = {postMessage: function (message) { window.__dragMessages.push(message); }};</script>
<script>%s</script>
<script>window.__gofastr.desktop.window.startDrag();</script>
</body></html>`, module)
	}))
	t.Cleanup(server.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp navigate", chromedp.Navigate(server.URL))
	var got string
	chromedptest.MustDof(t, ctx, "chromedp evaluate", chromedptest.EvalInto(`window.__dragMessages[0]`, &got))
	if got != `{"type":"drag"}` {
		t.Fatalf("WebView2 drag message = %s, want {\"type\":\"drag\"}", got)
	}
}

// A drag region may be a whole card holding controls.
func TestWindowDragSkipsControlsAndRightClick(t *testing.T) {
	chromedptest.Parallel(t)
	module, ok := Module("desktop")
	if !ok {
		t.Fatal("desktop module not embedded")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"></head><body>
<div id="card" data-cui-window-drag style="padding:20px">
  <span id="title">Quick note</span>
  <button id="btn" type="button"><span id="btnlabel">Save</span></button>
  <input id="field">
  <a id="link" href="#x">More</a>
  <div id="nodrag" data-cui-window-no-drag><span id="nodraginner">menu</span></div>
</div>
<script>window.__dragMessages = []; window.chrome = window.chrome || {}; window.chrome.webview = {postMessage: function (message) { window.__dragMessages.push(message); }};</script>
<script>%s</script>
</body></html>`, module)
	}))
	t.Cleanup(server.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp navigate", chromedp.Navigate(server.URL))
	press := func(id string, button int) int {
		t.Helper()
		var n int
		js := fmt.Sprintf(`(() => {
  window.__dragMessages.length = 0;
  document.getElementById(%q).dispatchEvent(new MouseEvent('mousedown', { bubbles: true, button: %d }));
  return window.__dragMessages.length;
})()`, id, button)
		chromedptest.MustDof(t, ctx, "chromedp evaluate", chromedptest.EvalInto(js, &n))
		return n
	}
	if n := press("title", 0); n != 1 {
		t.Fatalf("primary press on the drag region posted %d drag messages, want 1", n)
	}
	for _, id := range []string{"btnlabel", "field", "link", "nodraginner"} {
		if n := press(id, 0); n != 0 {
			t.Errorf("primary press on #%s inside the drag region started a window drag; a control keeps its click", id)
		}
	}
	for _, b := range []int{1, 2} {
		if n := press("title", b); n != 0 {
			t.Errorf("mouse button %d on the drag region started a window drag; only the primary button drags", b)
		}
	}
}

func TestDropdownEscapeRestoresPanelFocusWithoutStealingOtherDismissals(t *testing.T) {
	chromedptest.Parallel(t)

	dropdownJS, ok := Module("dropdown")
	if !ok {
		t.Fatal("dropdown module not embedded")
	}

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/dropdown.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, dropdownJS)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>dropdown-focus</title></head><body>
  <div id="one" data-cui-dropdown-wrap data-cui-dropdown-open>
    <button id="trigger-one" data-cui-dropdown aria-expanded="true">One</button>
    <div id="panel-one" data-cui-dropdown-panel>
      <div><a id="nested-one" href="#one-action">Nested one</a></div>
    </div>
  </div>
  <div id="two" data-cui-dropdown-wrap data-cui-dropdown-open>
    <button id="trigger-two" data-cui-dropdown aria-expanded="true">Two</button>
    <div id="panel-two" data-cui-dropdown-panel>
      <div><button id="nested-two">Nested two</button></div>
    </div>
  </div>
  <button id="outside">Outside</button>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var result map[string]any
	chromedptest.MustDof(t, ctx, "modal precedence", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`nested-two`)), chromedp.Sleep(300*time.Millisecond), chromedp.Evaluate[chromedp.Void](`window.__gofastr._modalStack = ['modal']; document.getElementById('nested-two').focus()`), chromedp.KeyEvent("\x1b"), chromedp.Sleep(50*time.Millisecond), chromedptest.EvalInto(`({
			twoOpenDuringModal: !document.getElementById('panel-two').hidden,
			focusDuringModal: document.activeElement.id
		})`, &result))
	if result["twoOpenDuringModal"] != true || result["focusDuringModal"] != "nested-two" {
		t.Fatalf("modal must retain Escape precedence, got %#v", result)
	}

	chromedptest.MustDof(t, ctx, "focused dropdown Escape", chromedp.Evaluate[chromedp.Void](`window.__gofastr._modalStack = []`), chromedp.KeyEvent("\x1b"), chromedp.Sleep(50*time.Millisecond), chromedptest.EvalInto(`({
			oneOpen: !document.getElementById('panel-one').hidden,
			twoHidden: document.getElementById('panel-two').hidden,
			twoExpanded: document.getElementById('trigger-two').getAttribute('aria-expanded'),
			active: document.activeElement.id
		})`, &result))
	if result["oneOpen"] != true || result["twoHidden"] != true ||
		result["twoExpanded"] != "false" || result["active"] != "trigger-two" {
		t.Fatalf("Escape must close one dropdown and restore its trigger, got %#v", result)
	}

	chromedptest.MustDof(t, ctx, "outside dismissal", chromedp.Click(chromedp.ID(`outside`)), chromedp.Sleep(50*time.Millisecond), chromedptest.EvalInto(`({
			oneHidden: document.getElementById('panel-one').hidden,
			active: document.activeElement.id
		})`, &result))
	if result["oneHidden"] != true || result["active"] != "outside" {
		t.Fatalf("outside dismissal must not move focus, got %#v", result)
	}

	chromedptest.MustDof(t, ctx, "navigation dismissal", chromedp.Click(chromedp.ID(`trigger-one`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('outside').focus();
			window.dispatchEvent(new CustomEvent('gofastr:navigate'))`), chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`({
			oneHidden: document.getElementById('panel-one').hidden,
			oneExpanded: document.getElementById('trigger-one').getAttribute('aria-expanded'),
			active: document.activeElement.id
		})`, &result))
	if result["oneHidden"] != true || result["oneExpanded"] != "false" ||
		result["active"] != "outside" {
		t.Fatalf("navigation dismissal must not move focus, got %#v", result)
	}
}

func TestNestedDropdownKeepsAncestors(t *testing.T) {
	chromedptest.Parallel(t)
	base := startPollServer(t, `<!doctype html><html><head><title>Nested menus</title></head><body>
<div data-cui-dropdown-wrap><button id="outer" data-cui-dropdown>Outer</button><div id="outer-panel" data-cui-dropdown-panel hidden>
  <div data-cui-dropdown-wrap><button id="middle" data-cui-dropdown>Middle</button><div id="middle-panel" data-cui-dropdown-panel hidden>
    <div data-cui-dropdown-wrap><button id="inner" data-cui-dropdown><span>Inner</span></button><div id="inner-panel" data-cui-dropdown-panel hidden><button id="inner-item">Pick</button></div></div>
    <div data-cui-dropdown-wrap><button id="sibling" data-cui-dropdown>Sibling</button><div id="sibling-panel" data-cui-dropdown-panel hidden><button id="sibling-item">Pick</button></div></div>
  </div></div>
</div></div>
<button id="outside">Outside</button><script src="/__gofastr/runtime.js"></script></body></html>`, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	chromedptest.MustDo(t, ctx, chromedp.Navigate(base), chromedp.Poll[chromedp.Void](`window.__gofastr?.loadedModules?.dropdown`), chromedp.Click(chromedp.ID(`outer`)), chromedp.Click(chromedp.ID(`middle`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('inner').firstElementChild.click()`))
	var state string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`['outer','middle','inner'].map(id => document.getElementById(id).getAttribute('aria-expanded') + ':' + !document.getElementById(id+'-panel').hidden).join('|')`, &state))
	if state != "true:true|true:true|true:true" {
		t.Fatalf("nested opening hid its ancestors: %s", state)
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`sibling`)), chromedp.Focus(chromedp.ID(`sibling-item`)), chromedp.KeyEvent("\x1b"), chromedptest.EvalInto(`['outer','middle','inner','sibling'].map(id => document.getElementById(id+'-panel').hidden).join('|')+'|'+document.activeElement.id`, &state))
	if state != "false|false|true|true|sibling" {
		t.Fatalf("sibling opening or Escape dismissed an ancestor: %s", state)
	}
	// Focus on a nested trigger sits inside its ancestors' panels, not its
	// own: Escape still closes the dropdown that trigger owns.
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`sibling`)), chromedp.Focus(chromedp.ID(`sibling`)), chromedp.KeyEvent("\x1b"), chromedptest.EvalInto(`['outer','middle','sibling'].map(id => document.getElementById(id+'-panel').hidden).join('|')+'|'+document.activeElement.id`, &state))
	if state != "false|false|true|sibling" {
		t.Fatalf("Escape on a nested trigger closed the wrong dropdown: %s", state)
	}
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`outside`)), chromedptest.EvalInto(`String(document.querySelectorAll('[data-cui-dropdown-open]').length)`, &state))
	if state != "0" {
		t.Fatalf("outside click left %s dropdowns open", state)
	}
}

// TestFanout_ProducerUpdatesConsumersWithoutPerConsumerRequests is the headline proof of the store primitive: one.
func TestFanout_ProducerUpdatesConsumersWithoutPerConsumerRequests(t *testing.T) {
	chromedptest.Parallel(t)

	var renameHits, unexpectedHits int64
	var unexpectedMu sync.Mutex
	var unexpectedPaths []string

	mux := http.NewServeMux()
	mountRuntimeJS(t, mux)
	mux.HandleFunc("/rename", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&renameHits, 1)
		// The response body becomes the new signal value (data-cui-rpc-signal).
		fmt.Fprint(w, "NewCo")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			// Ignore browser-default noise (favicon, devtools probes), we
			// only care about app requests a consumer might trigger.
			p := r.URL.Path
			// Ignore browser-default noise: favicon, devtools probes,
			// sourcemap fetches, any /__gofastr asset path.
			noise := p == "/favicon.ico" ||
				strings.HasPrefix(p, "/.well-known") ||
				strings.HasPrefix(p, "/__gofastr") ||
				strings.HasSuffix(p, ".map")
			if !noise {
				atomic.AddInt64(&unexpectedHits, 1)
				unexpectedMu.Lock()
				unexpectedPaths = append(unexpectedPaths, p)
				unexpectedMu.Unlock()
			}
			http.NotFound(w, r)
			return
		}
		writeHTML(w, `<!doctype html><html><head>
  <script type="application/json" id="gofastr-signals">{"org.company":"Acme"}</script>
</head><body>
  <span id="c1" data-cui-signal="org.company">Acme</span>
  <strong id="c2" data-cui-signal="org.company">Acme</strong>
  <button id="producer" data-cui-rpc="/rename" data-cui-rpc-method="POST" data-cui-rpc-signal="org.company">Rename</button>
  <span id="ready">ready</span>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var c1Before, c2Before, c1After, c2After string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.Into(&c1Before, chromedp.Text(chromedp.ID(`c1`))), chromedptest.Into(&c2Before, chromedp.Text(chromedp.ID(`c2`))), chromedp.Click(chromedp.ID(`producer`)), chromedp.Poll[chromedp.Void](`document.getElementById('c1').textContent === 'NewCo'`), chromedptest.Into(&c1After, chromedp.Text(chromedp.ID(`c1`))), chromedptest.Into(&c2After, chromedp.Text(chromedp.ID(`c2`))))

	if c1Before != "Acme" || c2Before != "Acme" {
		t.Errorf("seed not stamped before interaction: c1=%q c2=%q", c1Before, c2Before)
	}
	if c1After != "NewCo" || c2After != "NewCo" {
		t.Errorf("fan-out failed: c1=%q c2=%q, want both NewCo", c1After, c2After)
	}
	if n := atomic.LoadInt64(&renameHits); n != 1 {
		t.Errorf("producer RPC hit %d times, want exactly 1", n)
	}
	if n := atomic.LoadInt64(&unexpectedHits); n != 0 {
		unexpectedMu.Lock()
		paths := unexpectedPaths
		unexpectedMu.Unlock()
		t.Errorf("a consumer triggered %d unexpected server request(s) %v — fan-out should be pure client-side", n, paths)
	}
}

func TestHelpersLoadWithoutWidgets(t *testing.T) {
	chromedptest.Parallel(t)
	cases := map[string]string{
		"fill":                   `<input id="target"><button data-cui-fill-input="#target">Fill</button>`,
		"elapsed":                `<span data-cui-tick-elapsed="1"></span>`,
		"persist":                `<textarea data-cui-persist-storage="probe"></textarea>`,
		"count":                  `<input id="source"><span data-cui-charcount-source="#source"></span>`,
		"clear":                  `<textarea data-cui-clear-on-esc></textarea>`,
		"enter":                  `<form data-cui-submit-on-enter><textarea></textarea></form>`,
		"invalid":                `<form data-cui-disable-when-invalid><input required><button>Save</button></form>`,
		"invalid-button":         `<form><input required><button data-cui-disable-when-invalid>Save</button><button type="submit">Other</button></form>`,
		"invalid-external":       `<form id="save"><input required></form><button form="save" data-cui-disable-when-invalid>Save</button>`,
		"invalid-image":          `<form data-cui-disable-when-invalid><input required><input type="image" alt="Save"></form>`,
		"invalid-image-marker":   `<form><input required><input type="image" data-cui-disable-when-invalid alt="Save"></form>`,
		"invalid-external-image": `<form id="save" data-cui-disable-when-invalid><input required></form><input type="image" form="save" alt="Save">`,
		"invalid-external-field": `<form id="save" data-cui-disable-when-invalid><button>Save</button></form><input form="save" required>`,
	}
	for name, markup := range cases {
		for _, inserted := range []bool{false, true} {
			mode := "boot"
			body := markup
			if inserted {
				mode, body = "insert", ""
			}
			t.Run(name+"/"+mode, func(t *testing.T) { helpersLoadOnDemand(t, name, markup, body, inserted) })
		}
	}
}

// helpersLoadOnDemand loads a page with body, inserts markup after boot when inserted, and checks the helper module.
func helpersLoadOnDemand(t *testing.T, name, markup, body string, inserted bool) {
	if !slices.Contains(NeededModules(markup), "widgethelpers") {
		t.Error("server preloads omit the helper module")
	}
	url := widgetHelpersServer(t, body)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(url),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?.loadModule === 'function'`),
	)
	if inserted {
		insertHelperMarkup(t, ctx, markup)
	}
	chromedptest.MustDof(t, ctx, markup+" did not demand-load helpers", chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.widgethelpers`,
		chromedp.WithPollingTimeout(2*time.Second)))
	if strings.HasPrefix(name, "invalid") {
		helpersFollowValidity(t, ctx, name)
	}
}

// insertHelperMarkup checks the helpers have not loaded yet and inserts
// markup into main.
func insertHelperMarkup(t *testing.T, ctx context.Context, markup string) {
	t.Helper()
	var loaded bool
	encoded, _ := json.Marshal(markup)
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules?.widgethelpers`, &loaded),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', `+string(encoded)+`)`),
	)
	if loaded {
		t.Fatal("helpers loaded without any helper marker")
	}
}

// helpersFollowValidity checks the page's submitter is disabled exactly
// while its form is invalid, through input, change and reset.
func helpersFollowValidity(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	if name == "invalid-button" {
		var disabled bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelectorAll('button')[1].disabled`, &disabled)); err != nil || disabled {
			t.Fatalf("unmarked sibling disabled=%v, err=%v", disabled, err)
		}
	}
	chromedptest.MustDof(t, ctx, "invalid-state helper did not follow form validity",
		chromedp.Poll[chromedp.Void](`document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(() => { const field = document.querySelector('input:not([type="image"])'); field.value = 'valid'; field.dispatchEvent(new Event('input', {bubbles:true})); })()`),
		chromedp.Poll[chromedp.Void](`!document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(() => { const field = document.querySelector('input:not([type="image"])'); field.value = ''; field.dispatchEvent(new Event('change', {bubbles:true})); })()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(() => { const field = document.querySelector('input:not([type="image"])'); field.value = 'valid'; field.dispatchEvent(new Event('change', {bubbles:true})); })()`),
		chromedp.Poll[chromedp.Void](`!document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('form').reset()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
	)
}

// An unmarked control inserted into a form the helper already wired takes part at once: a submitter starts disabled.
func TestValidityTracksInsertedControls(t *testing.T) {
	chromedptest.Parallel(t)
	cases := map[string]struct{ body, insert, want string }{
		"submitter":          {`<form id="vf" data-cui-disable-when-invalid><input required><button>Save</button></form>`, `document.getElementById('vf').insertAdjacentHTML('beforeend', '<button id="late">Again</button>')`, `document.getElementById('late').disabled`},
		"external-submitter": {`<form id="vf" data-cui-disable-when-invalid><input required><button>Save</button></form>`, `document.querySelector('main').insertAdjacentHTML('beforeend', '<input id="late" type="image" form="vf" alt="Again">')`, `document.getElementById('late').disabled`},
		"field":              {`<form id="vf" data-cui-disable-when-invalid><input value="ok"><button id="late">Save</button></form>`, `document.getElementById('vf').insertAdjacentHTML('afterbegin', '<p><input required></p>')`, `document.getElementById('late').disabled`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Reusable())
			chromedptest.MustDof(t, ctx, "inserted control did not follow form validity", chromedp.Navigate(widgetHelpersServer(t, tc.body)), chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.widgethelpers`, chromedp.WithPollingTimeout(2*time.Second)), chromedp.Sleep(100*time.Millisecond), chromedp.Evaluate[chromedp.Void](tc.insert), chromedp.Poll[chromedp.Void](tc.want, chromedp.WithPollingTimeout(2*time.Second)))
		})
	}
}

// TestHostTransportCarriesRequests: a transport installed after boot carries the client navigation and the RPC form.
func TestHostTransportCarriesRequests(t *testing.T) {
	chromedptest.Parallel(t)

	var (
		mu   sync.Mutex
		seen []string
	)
	record := func(r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, fmt.Sprintf("%s %s via=%s", r.Method, r.URL.Path, r.Header.Get("X-Via-Transport")))
	}
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, r *http.Request) {
		record(r)
		writeJSON(w, `{"ok":true}`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Gofastr-Navigate") == "1" {
			record(r)
		}
		body := `<h1 id="screen-a">A</h1><a id="next" href="/b">Next</a>`
		if r.URL.Path == "/b" {
			body = `<h1 id="screen-b">B</h1>
<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST"><input name="title" value="x"><button type="submit">Save</button></form>`
		}
		writeHTML(w, `<!doctype html><html><head><title>T</title><script type="application/json" id="gofastr-routes">[{"path":"/a","layouts":["l:site"]},{"path":"/b","layouts":["l:site"]}]</script></head><body><div data-cui-layout="site" data-cui-layout-key="l:site"><main id="main-content" data-cui-layout-slot="l:site">`+body+`</main></div>
<script src="/__gofastr/runtime.js"></script>
<script>
window.__gofastr_transport = (input, init) => {
  const req = new Request(input, init);
  req.headers.set('X-Via-Transport', '1');
  return fetch(req);
};
</script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second))
	var ok bool
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/a"), chromedp.WaitVisible(chromedp.ID(`screen-a`)), chromedp.Evaluate[chromedp.Void](`window.stamp = 'kept'; window.__results = [];
document.addEventListener('gofastr:formresult', (e) => window.__results.push(e.detail.ok));`), chromedp.Click(chromedp.ID(`next`)), chromedp.WaitVisible(chromedp.ID(`screen-b`)), chromedp.Evaluate[chromedp.Void](`document.getElementById('f').requestSubmit()`), chromedp.Poll[chromedp.Void](`window.__results.length === 1`), chromedptest.EvalInto(`window.stamp === 'kept' && window.__results[0] === true && window.__gofastr.fetch !== undefined`, &ok))
	if !ok {
		t.Error("the navigation reloaded the document, or the form did not report ok")
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"GET /b via=1", "POST /rpc/save via=1"}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Errorf("requests the server saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

// globalFetch matches a use of the global fetch: a call, the bare name handed on as a value (assigned at the end of.
var globalFetch = regexp.MustCompile(`(^|[^\w.$'"` + "`" + `])fetch\s*([(;,)}\]]|$)|\?\s*fetch\b|\b(window|globalThis|self)\s*(\?\.|\.)\s*fetch\b|\b(window|globalThis|self)\s*(\?\.)?\s*\[\s*["'` + "`" + `]fetch["'` + "`" + `]\s*\]`)

// The guard's pattern, case by case: every shape that reaches the
// global fetch matches, and the spellings that do not reach it stay quiet.
func TestGlobalFetchPattern(t *testing.T) {
	t.Parallel()
	for line, want := range map[string]bool{
		`fetch(url)`:                        true,
		`await fetch(url, init);`:           true,
		`const f = fetch`:                   true,
		`const f = fetch;`:                  true,
		`run(fetch)`:                        true,
		`const o = { go: fetch }`:           true,
		`const a = [fetch]`:                 true,
		`const g = cond ? fetch : null`:     true,
		`const g = cond ? null : fetch;`:    true,
		`window.fetch(url)`:                 true,
		`globalThis?.fetch`:                 true,
		`self.fetch.bind(self)`:             true,
		`globalThis["fetch"](url)`:          true,
		`window['fetch'](url)`:              true,
		"self[`fetch`]":                     true,
		`_fetch(url)`:                       false,
		`NS.fetch(url)`:                     false,
		`window.__gofastr.fetch(url)`:       false,
		`prefetch(url)`:                     false,
		`$fetch(url)`:                       false,
		`fetch: _fetch,`:                    false,
		`console.warn('refused fetch:', u)`: false,
		`const msg = "fetch";`:              false,
		`fetchAll(url)`:                     false,
	} {
		if got := globalFetch.MatchString(line); got != want {
			t.Errorf("globalFetch.MatchString(%q) = %v, want %v", line, got, want)
		}
	}
}

// fetchExempt holds the JavaScript that runs where no host transport exists or that is built from checked sources:.
var fetchExempt = map[string]bool{
	"core-ui/runtime/frag/boot-embed.js": true,
	"internal/wasmhost/js/browser.js":    true,
	"internal/wasmhost/js/cloudflare.js": true,
}

// TestJSFetchesThroughHost: every request page JavaScript makes goes through the host transport, so a shipped script.

func TestJSFetchesThroughHost(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	skipDir := map[string]bool{".git": true, ".claude": true, "kiln": true, "examples": true, "internal/testapps": true, "testdata": true,
		"node_modules": true, "dist": true, ".gofastr": true, "framework/experimental": true, "benchmarks/compare": true}
	bad, scanned, err := scanTreeForGlobalFetch(root, skipDir)
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 50 {
		t.Fatalf("scanned %d JavaScript files from %s; the walk lost the tree", scanned, root)
	}
	if len(bad) > 0 {
		t.Errorf("global fetch in page JavaScript; call _fetch (kernel fragments), NS.fetch (modules, behaviours) or window.__gofastr.fetch (battery scripts):\n%s", strings.Join(bad, "\n"))
	}
}

func scanTreeForGlobalFetch(root string, skipDir map[string]bool) ([]string, int, error) {
	var bad []string
	scanned := 0
	prefix := root + string(filepath.Separator)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, prefix))
		if d.IsDir() {
			if skipDir[rel] || skipDir[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".js") || fetchExempt[rel] {
			return nil
		}
		hits, readErr := scanJSFileForGlobalFetch(path, rel)
		if readErr != nil {
			return readErr
		}
		scanned++
		bad = append(bad, hits...)
		return nil
	})
	return bad, scanned, err
}

func scanJSFileForGlobalFetch(path, rel string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var bad []string
	for i, line := range strings.Split(string(b), "\n") {
		if isDisallowedGlobalFetchLine(rel, line) {
			bad = append(bad, fmt.Sprintf("%s:%d: %s", rel, i+1, strings.TrimSpace(line)))
		}
	}
	return bad, nil
}

func isDisallowedGlobalFetchLine(rel, line string) bool {
	trim := strings.TrimSpace(line)
	if strings.HasPrefix(trim, "//") || strings.HasPrefix(trim, "*") {
		return false
	}
	// The two fallbacks: the kernel's _fetch, and the hostFetch
	// helper a battery script uses on a page with no runtime.
	if rel == "core-ui/runtime/frag/kernel.js" && strings.Contains(trim, "t(input, init) : fetch(input, init)") {
		return false
	}
	if strings.HasPrefix(trim, "const hostFetch = ") && strings.Contains(trim, "window.__gofastr.fetch) || fetch)(u, i)") {
		return false
	}
	return globalFetch.MatchString(line)
}

// The lightbox module lives in framework/ui now, a registered behaviour this package cannot import (core-ui/runtime sits below it).

// lightboxModuleSource returns a lightbox module's source as shipped beside its Go.
//

func lightboxModuleSource(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "framework", "ui", name+".js"))
	if err != nil {
		t.Fatalf("read framework/ui/%s.js: %v", name, err)
	}
	return string(raw)
}

// registerFrameworkLightbox isolates the registry and registers the lightbox behaviour exactly as.
func registerFrameworkLightbox(t *testing.T) {
	t.Helper()
	goSrc, err := os.ReadFile(filepath.Join("..", "..", "framework", "ui", "lightbox.go"))
	if err != nil {
		t.Fatalf("read framework/ui/lightbox.go: %v", err)
	}
	markers, non := treegate.MarkerSelectors(string(goSrc))
	if len(markers) == 0 || len(non) != 0 {
		t.Fatalf("could not read the lightbox registration's markers from framework/ui/lightbox.go: %v / unreadable %v", markers, non)
	}
	interactions, non := treegate.Interactions(string(goSrc))
	if len(interactions) == 0 || len(non) != 0 {
		t.Fatalf("could not read the lightbox registration's interactions from framework/ui/lightbox.go: unreadable %v", non)
	}
	requires, non := treegate.Requires(string(goSrc))
	if len(non) != 0 {
		t.Fatalf("could not read the lightbox registration's requirements: %v", non)
	}
	opts := []registry.BehaviorOption{registry.Markers(markers...)}
	if len(requires) > 0 {
		opts = append(opts, registry.Requires(requires...))
	}
	if len(interactions) > 0 {
		opts = append(opts, registry.Interactions(interactions...))
	}
	registry.IsolateForTest(t)
	registry.RegisterBehavior("lightbox-zoom", lightboxModuleSource(t, "lightbox-zoom"), registry.OnRequest())
	registry.RegisterBehavior("lightbox", lightboxModuleSource(t, "lightbox"), opts...)
}

// TestLightboxClickBeforeModuleLoadIsReplayed covers the cold-cache gap in issue #161.
func TestLightboxClickBeforeModuleLoadIsReplayed(t *testing.T) {
	registerFrameworkLightbox(t)
	core, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	lightbox, ok := Module("lightbox")
	if !ok {
		t.Fatal("lightbox module not served after registration")
	}
	block := inlineBehaviorsBlock(t)

	moduleRequested := make(chan struct{})
	requestOnce := sync.Once{}
	moduleGate := make(chan struct{})
	var releaseOnce sync.Once
	releaseModule := func() { releaseOnce.Do(func() { close(moduleGate) }) }
	defer releaseModule()

	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		writeJS(w, core)
	})
	mux.HandleFunc("/__gofastr/runtime/lightbox.js", func(w http.ResponseWriter, _ *http.Request) {
		requestOnce.Do(func() { close(moduleRequested) })
		<-moduleGate
		writeJS(w, lightbox)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html><head>`+block+`</head><body>
<div id="viewer" data-cui-widget="viewer"></div>
<a data-fui-lightbox-group="photos" data-cui-deeplink="src=one.jpg&group=photos">one</a>
<a data-fui-lightbox-group="photos" data-cui-deeplink="src=two.jpg&group=photos">two</a>
<script src="/__gofastr/runtime.js"></script>
<script>
window.__gofastr.loadedModules.widgets = true;
window.__gofastr._signals = {
  group: { value: 'photos' },
  src: { value: 'one.jpg' }
};
  window.__lbCall = '';
  window.__lbCallCount = 0;
  window.__gofastr.openWidget = function (name, opts) {
    window.__lbCallCount++;
    window.__lbCall = name + ':' + ((((opts || {}).params || {}).src) || '');
  };
  window.__nextDefaultPrevented = false;
document.addEventListener('click', function (e) {
  if (e.target && e.target.closest && e.target.closest('#next')) {
    window.__nextDefaultPrevented = e.defaultPrevented;
  }
});
document.getElementById('viewer').innerHTML =
  '<div data-cui-comp="ui-lightbox" data-fui-lightbox="viewer" data-fui-lightbox-nav="true">' +
  '<div id="zoom-viewport" data-fui-lightbox-viewport tabindex="0">' +
  '<img id="zoom-image" data-fui-lightbox-image width="200" height="200" src="data:image/gif;base64,R0lGODlhAQABAAAAACw="></div>' +
  '<button id="next" type="button" data-fui-lightbox-next>Next</button></div>';
</script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	chromedptest.MustDof(t, ctx, "chromedp setup", chromedp.Evaluate[chromedp.Void](fmt.Sprintf("location.href = %q", srv.URL+"/")), chromedp.WaitVisible(chromedp.ID(`next`)))

	select {
	case <-moduleRequested:
	case <-time.After(5 * time.Second):
		t.Fatal("lightbox module request did not start")
	}

	var prevented bool
	chromedptest.MustDof(t, ctx, "chromedp cold-cache click", chromedp.Click(chromedp.ID(`next`)), chromedptest.EvalInto(`window.__nextDefaultPrevented`, &prevented))
	if !prevented {
		t.Fatal("lightbox navigation click was not prevented synchronously while the module was loading")
	}
	var enterPrevention []bool
	chromedptest.MustDof(t, ctx, "chromedp cold-cache Enter", chromedptest.EvalInto(`['next', 'zoom-viewport'].map(id => {
		const target = document.getElementById(id);
		target.focus();
		const event = new KeyboardEvent('keydown', {key: 'Enter', bubbles: true, cancelable: true});
		target.dispatchEvent(event);
		return event.defaultPrevented;
	})`, &enterPrevention))
	if len(enterPrevention) != 2 || enterPrevention[0] || !enterPrevention[1] {
		t.Fatalf("cold-cache Enter prevented = %v for Next and viewport, want [false true]", enterPrevention)
	}

	releaseModule()
	chromedptest.MustDof(t, ctx, "chromedp replay", chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr.loadedModules&&window.__gofastr.loadedModules.lightbox)`,
		chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)), chromedp.Poll[chromedp.Void](`window.__lbCall === 'viewer:two.jpg'`,
		chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)), chromedp.Poll[chromedp.Void](`document.getElementById('zoom-image').hasAttribute('data-fui-zoomed')`,
		chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`document.getElementById('next').click()`), chromedp.Poll[chromedp.Void](`window.__lbCallCount === 2`,
		chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(25*time.Millisecond)))
}

// TestLightbox_MultiInstanceNoCrossTalk pins fix #6: two Lightbox widgets on one page must not cross-talk.
func TestLightbox_MultiInstanceNoCrossTalk(t *testing.T) {
	// The behaviour is a registered module now (framework/ui's); the kernel learns its marker from the behaviours block,.
	registerFrameworkLightbox(t)
	block := inlineBehaviorsBlock(t)
	// A is CLOSED (hidden) and first in DOM order, exactly the case where the old first-match findViewer() picked the wrong viewer.
	page := fmt.Sprintf(`<!doctype html><html><head>%s</head><body>
<div id="lbA" data-cui-widget="lbA" hidden>
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lbA" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>A-prev</button><button data-fui-lightbox-next>A-next</button>
  </div>
</div>
<div id="lbB" data-cui-widget="lbB">
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lbB" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>B-prev</button><button id="bNext" data-fui-lightbox-next>B-next</button>
  </div>
</div>
<a data-fui-lightbox-group="grpB" data-cui-deeplink="src=img1.jpg&group=grpB">1</a>
<a data-fui-lightbox-group="grpB" data-cui-deeplink="src=img2.jpg&group=grpB">2</a>
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, block)
	base := startPollServer(t, page, nil)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var lbCall string
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr._signals=window.__gofastr._signals||{}; window.__gofastr._signals.group={value:'grpB'}; window.__gofastr._signals.src={value:'img1.jpg'};`), chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr.lightbox&&window.__gofastr.lightbox.rescan)`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)), chromedp.Poll[chromedp.Void](`!!(window.__gofastr&&window.__gofastr.loadedModules&&window.__gofastr.loadedModules.widgets)`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)), chromedp.Evaluate[chromedp.Void](`window.__lbCall='';window.__gofastr.openWidget=function(name,opts){window.__lbCall=name+':'+(((opts&&opts.params)||{}).src||'');};`), chromedp.Click(chromedp.ID(`bNext`)), chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`window.__lbCall`, &lbCall))
	if lbCall != "lbB:img2.jpg" {
		t.Errorf("lightbox cross-talk: clicking B's Next produced openWidget(%q), want \"lbB:img2.jpg\" — the click resolved to the wrong lightbox (single module-scoped state + first-match findViewer picked lightbox A, leaving B's nav dead)", lbCall)
	}

	var insertedWatched bool
	chromedptest.MustDof(t, ctx, "chromedp dynamic lightbox scan", chromedp.Evaluate[chromedp.Void](`document.body.insertAdjacentHTML('beforeend', '<div id="lbC" data-cui-widget="lbC" hidden><div data-cui-comp="ui-lightbox" data-fui-lightbox="lbC"></div></div>')`), chromedptest.PollInto(`document.getElementById('lbC').dataset.cuiLightboxWatched === '1'`, &insertedWatched,
		chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(50*time.Millisecond)))
	if !insertedWatched {
		t.Fatalf("dynamically inserted lightbox was not rescanned")
	}
}

// The module-demand rig (the Opt-in spec's per-module rows): one page per trigger, each carrying ONLY its own.
type demandSite struct {
	srv *httptest.Server

	mu         sync.Mutex
	moduleReqs map[string]int
	navHdrs    []map[string]string // one map per X-Gofastr-Navigate request
	pageHold   chan struct{}       // non-nil: /a navigate answers wait for its close
}

// holdPages arms the in-flight window: every gated page answer waits until releasePages, so a test can observe the.
func (s *demandSite) holdPages() {
	s.mu.Lock()
	s.pageHold = make(chan struct{})
	s.mu.Unlock()
}

func (s *demandSite) releasePages() {
	s.mu.Lock()
	if s.pageHold != nil {
		close(s.pageHold)
		s.pageHold = nil
	}
	s.mu.Unlock()
}

func (s *demandSite) bumpModule(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moduleReqs[name]++
}

func (s *demandSite) moduleCount(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.moduleReqs[name]
}

func (s *demandSite) navs() []map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]string, len(s.navHdrs))
	copy(out, s.navHdrs)
	return out
}

type demandVariant struct {
	deferred, outlet, loadingTpl, vtKinds, deferNote string
}

func demandVariantSpec(variant string) demandVariant {
	const (
		outletHTML  = `<div data-cui-outlet="l:site#aside" id="aside">OLD-ASIDE</div>`
		loadingHTML = `<template data-cui-loading="l:site#aside" data-cui-after="0" data-cui-min="0"><span id="skeleton">CLIENT-SKELETON</span></template>`
		deferField  = `,"deferred":["l:site#aside"]`
	)
	switch variant {
	case "outlet":
		return demandVariant{outlet: outletHTML}
	case "loading":
		return demandVariant{loadingTpl: loadingHTML}
	case "outlet+defer":
		return demandVariant{deferred: deferField, outlet: outletHTML}
	case "outlet+loading":
		return demandVariant{outlet: outletHTML, loadingTpl: loadingHTML}
	case "parts":
		return demandVariant{deferred: deferField, deferNote: `<!-- deferred lives in the manifest only -->`}
	case "vt":
		return demandVariant{vtKinds: ` data-cui-vt-kinds="fade"`}
	default:
		return demandVariant{}
	}
}

func (s *demandSite) servePage(w http.ResponseWriter, r *http.Request, shell func(string, string) string) {
	if r.Header.Get("X-Gofastr-Navigate") == "1" {
		s.mu.Lock()
		s.navHdrs = append(s.navHdrs, map[string]string{
			"fills": r.Header.Get("X-Gofastr-Fills"),
			"defer": r.Header.Get("X-Gofastr-Defer"),
		})
		hold := s.pageHold
		s.mu.Unlock()
		if hold != nil {
			<-hold
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Gofastr-Partial", "true")
		w.Header().Set("X-Gofastr-Title", "A")
		w.Header().Set("X-Gofastr-Swap", "l:site")
		if r.Header.Get("X-Gofastr-Fills") == "2" {
			w.Header().Set("X-Gofastr-Envelope", "2")
			fmt.Fprint(w, `<template data-cui-fill="l:site">A-CONTENT</template><template data-cui-fill="l:site#aside">ENVELOPE-ASIDE</template>`)
			return
		}
		fmt.Fprint(w, `<p>A-CONTENT</p>`)
		return
	}
	if r.URL.Path == "/a" {
		fmt.Fprint(w, shell(`<p>A-CONTENT</p>`, `ENVELOPE-ASIDE`))
		return
	}
	fmt.Fprint(w, shell("HOME", ""))
}

// newDemandSite builds the rig. variant selects the boot page's markers: "outlet", "loading", "parts", or "vt".
func newDemandSite(t *testing.T, variant string) *demandSite {
	t.Helper()
	s := &demandSite{moduleReqs: map[string]int{}}
	v := demandVariantSpec(variant)
	routes := `<script type="application/json" id="gofastr-routes">[{"path":"/"},{"path":"/a","layouts":["l:site"]` + v.deferred + `}]</script>`
	shell := func(mainInner, aside string) string {
		out := v.outlet
		if aside != "" {
			out = `<div data-cui-outlet="l:site#aside" id="aside">` + aside + `</div>`
		}
		return `<!doctype html><html lang="en"` + v.vtKinds + `><head><title>demand</title>` + routes +
			`</head><body><div data-cui-layout="site" data-cui-layout-key="l:site">` +
			`<nav><a id="goA" href="/a">A</a></nav>` + out +
			`<main role="main" tabindex="-1" data-cui-layout-slot="l:site" id="main">` + mainInner + `</main>` +
			`</div>` + v.loadingTpl + v.deferNote + `<script src="/__gofastr/runtime.js"></script></body></html>`
	}
	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		s.bumpModule(name)
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { s.servePage(w, r, shell) })
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// blockModule arms CDP Fetch to fail one module's request (the spec's before-load probe).
func blockModule(ctx context.Context, t *testing.T, name string) {
	t.Helper()
	chromedp.Listen(ctx, func(ev interface{}) {
		fs, ok := ev.(*fetch.EventRequestPaused)
		if !ok {
			return
		}
		go func() {
			_ = chromedp.Do(ctx, chromedptest.Send(fetch.FailRequest, fetch.FailRequestParams{RequestID: fs.RequestID, ErrorReason: network.ErrorReasonConnectionFailed}))
		}()
	})
	chromedptest.MustDof(t, ctx, "fetch.enable", chromedptest.Send(fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{
		{RequestStage: fetch.RequestStageRequest, URLPattern: `*__gofastr/runtime/` + name + `.js*`},
	}}))
}

// TestDemandModuleTriggers pins the Opt-in table's trigger rows.
func TestDemandModuleTriggers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		variant string
		want    string
	}{
		{"parts", "parts"},
		{"vt", "transition"},
	} {
		t.Run(tc.variant, func(t *testing.T) { demandTriggerLoads(t, tc.variant, tc.want) })
	}
	t.Run("loading", demandLoadingNotAtBoot)
	t.Run("outlet+loading", demandOutletLoadingOnNav)
	t.Run("outlet", demandOutletOnNav)
}

// demandOutletOnNav checks an outlet page loads the envelope module on its first navigation,
// not at boot.
func demandOutletOnNav(t *testing.T) {
	s := newDemandSite(t, "outlet")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	// First paint requests NO layout module: the outlet marker is not a boot trigger.
	if n := s.moduleCount("envelope"); n != 0 {
		t.Errorf("envelope requested %d times at boot on an outlet page, want 0 (the outlet costs nothing until the first navigation)", n)
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`goA`)),
		chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["envelope"]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.PollInto(`document.getElementById('aside').textContent === 'ENVELOPE-ASIDE'`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("first click loads the envelope module and applies the fills: %v (requests: %v)", err, s.moduleReqs)
	}
	if n := s.moduleCount("envelope"); n != 1 {
		t.Errorf("envelope requested %d times, want exactly 1", n)
	}
}

// demandOutletLoadingOnNav checks an outlet page with a loading template loads the loading module
// with the envelope module on its first navigation, not at boot.
func demandOutletLoadingOnNav(t *testing.T) {
	s := newDemandSite(t, "outlet+loading")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedp.Sleep(300*time.Millisecond),
	)
	if n := s.moduleCount("loading"); n != 0 {
		t.Errorf("loading requested %d times at BOOT on a marker page, want 0 (the envelope module brings it at its evaluation)", n)
	}
	if err := chromedp.Do(ctx,
		chromedp.Click(chromedp.ID(`goA`)),
		chromedptest.PollInto(`window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["loading"] && !!window.__gofastr.loadedModules["envelope"]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("the first navigation loads the envelope module and, at its evaluation, the loading module: %v (requests: %v)", err, s.moduleReqs)
	}
	if n := s.moduleCount("loading"); n != 1 {
		t.Errorf("loading requested %d times, want exactly 1", n)
	}
}

// demandLoadingNotAtBoot checks a template-only page loads no layout module at boot.
func demandLoadingNotAtBoot(t *testing.T) {
	s := newDemandSite(t, "loading")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedp.Sleep(300*time.Millisecond),
	)
	// The loading module's scheduler is the ENVELOPE navigator's; a template without an outlet marker is a page that can.
	if n := s.moduleCount("loading"); n != 0 {
		t.Errorf("loading requested %d times at boot on a template-only page, want 0 (the scheduler is the envelope navigator's)", n)
	}
	for _, other := range []string{"envelope", "parts", "transition"} {
		if n := s.moduleCount(other); n != 0 {
			t.Errorf("module %s requested %d times on a template-only page, want 0", other, n)
		}
	}
}

// demandTriggerLoads checks a navigation on a variant page loads the
// want module once and no other.
func demandTriggerLoads(t *testing.T, variant, want string) {
	s := newDemandSite(t, variant)
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules[`+fmt.Sprintf("%q", want)+`]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("module %s never loaded (requests: %v)", want, s.moduleReqs)
	}
	// Exactly one request for it, none for the others.
	if n := s.moduleCount(want); n != 1 {
		t.Errorf("module %s requested %d times, want exactly 1", want, n)
	}
	for _, other := range []string{"envelope", "loading", "parts", "transition"} {
		if other == want {
			continue
		}
		if n := s.moduleCount(other); n != 0 {
			t.Errorf("module %s requested %d times on a %s page, want 0", other, n, variant)
		}
	}
}

// TestDemandModuleBeforeLoad pins the Opt-in table's before-load columns, per module, with the module's request.
func TestDemandModuleBeforeLoad(t *testing.T) {
	t.Parallel()
	t.Run("envelope", demandEnvelopeBlocked)
	t.Run("parts", demandPartsBlocked)
	t.Run("transition", demandTransitionBlocked)
	t.Run("loading", demandLoadingBlocked)
}

// demandLoadingBlocked checks a navigation with the loading module blocked dims the region but
// parks no skeleton.
func demandLoadingBlocked(t *testing.T) {
	s := newDemandSite(t, "outlet+loading")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	blockModule(ctx, t, "loading")
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	// Hold the page answer in flight: since the opt-in handoff the marks arm when the envelope module lands beside the.
	s.holdPages()
	chromedptest.MustDof(t, ctx, "click", chromedp.Click(chromedp.ID(`goA`)))
	if err := chromedp.Do(ctx,
		chromedptest.PollInto(`document.getElementById('aside').getAttribute('aria-busy') === 'true'`, new(bool), chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		s.releasePages()
		t.Fatal("the busy dim never showed while in flight")
	}
	s.releasePages()
	var skeleton string
	chromedptest.MustDof(t, ctx, "navigation never landed",
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('A-CONTENT')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	)
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`(document.getElementById('skeleton') !== null) ? 'SKELETON-APPEARED' : 'no-skeleton'`, &skeleton))
	if skeleton != "no-skeleton" {
		t.Errorf("loading content appeared with the loading module unavailable: %s", skeleton)
	}
}

// demandTransitionBlocked checks a navigation with the transition module blocked runs no view
// transition.
func demandTransitionBlocked(t *testing.T) {
	s := newDemandSite(t, "vt")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	blockModule(ctx, t, "transition")
	chromedptest.MustDof(t, ctx, "navigate",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
	)
	// Arm on the REAL page, before the click.
	chromedptest.MustDof(t, ctx, "arm transition probes", chromedp.Evaluate[chromedp.Void](`(() => {
		window.__vtEvents = 0;
		document.addEventListener('gofastr:transition', () => window.__vtEvents++);
		window.__svtCalls = 0;
		const orig = document.startViewTransition;
		if (orig) document.startViewTransition = function (cb) { window.__svtCalls++; return orig.call(this, cb); };
		return true;
	})()`))
	chromedptest.MustDof(t, ctx, "navigation with transition blocked",
		chromedp.Click(chromedp.ID(`goA`)),
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('A-CONTENT')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	)
	var counts []float64
	chromedptest.MustDof(t, ctx, "read transition probes", chromedptest.EvalInto(`[window.__vtEvents, window.__svtCalls]`, &counts))
	if len(counts) != 2 || counts[0] != 0 {
		t.Errorf("gofastr:transition fired %v times with the transition module unavailable", counts[0])
	}
	if len(counts) != 2 || counts[1] != 0 {
		t.Errorf("document.startViewTransition called %v times with the transition module unavailable — before the module loads the swap applies directly", counts[1])
	}
}

// demandPartsBlocked checks a navigation with the parts module blocked asks for no deferred parts.
func demandPartsBlocked(t *testing.T) {
	s := newDemandSite(t, "outlet+defer")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	blockModule(ctx, t, "parts")
	chromedptest.MustDof(t, ctx, "navigation with parts blocked",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedp.Click(chromedp.ID(`goA`)),
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('A-CONTENT')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	)
	for i, n := range s.navs() {
		if n["defer"] != "" {
			t.Errorf("navigation %d sent X-Gofastr-Defer=%q with the parts module unavailable", i, n["defer"])
		}
	}
}

// demandEnvelopeBlocked checks a navigation with the envelope module blocked falls back to a bare
// whole-document fetch.
func demandEnvelopeBlocked(t *testing.T) {
	s := newDemandSite(t, "outlet")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	blockModule(ctx, t, "envelope")
	chromedptest.MustDof(t, ctx, "whole-document fallback with envelope blocked",
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedp.Click(chromedp.ID(`goA`)),
		chromedptest.PollInto(`document.getElementById('main').textContent.includes('A-CONTENT')`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	)
	if navs := s.navs(); len(navs) != 0 {
		t.Errorf("%d navigation requests reached the server with the envelope module unavailable (the stand-down owns the negotiation; the fallback is a bare whole-document fetch)", len(navs))
	}
	var aside string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('aside').textContent`, &aside))
	if aside != "ENVELOPE-ASIDE" {
		t.Errorf("outlet content = %q after the whole-document fallback, want the fresh document's ENVELOPE-ASIDE", aside)
	}
}

// TestDeferredMarkerPageBootLoadsEnvelope pins the deferred trigger's module-side half (the address walk at the.
func TestDeferredMarkerPageBootLoadsEnvelope(t *testing.T) {
	t.Parallel()
	s := newDemandSite(t, "outlet+defer")
	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second))
	if err := chromedp.Do(ctx,
		chromedp.Navigate(s.srv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`goA`)),
		chromedptest.PollInto(`window.__gofastr && window.__gofastr.loadedModules && !!window.__gofastr.loadedModules["envelope"]`, new(bool), chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("envelope never boot-loaded on a deferred marker page (requests: %v)", s.moduleReqs)
	}
	if n := s.moduleCount("envelope"); n != 1 {
		t.Errorf("envelope requested %d times at boot, want exactly 1", n)
	}
	if n := s.moduleCount("parts"); n != 1 {
		t.Errorf("parts requested %d times at boot, want exactly 1", n)
	}
}

// A lazily-mounted widget's chrome is appended to <body> as a single root element that itself carries the module marker (e.g.
func TestModuleLoadsForRootMarkerNode(t *testing.T) {
	chromedptest.Parallel(t)

	mod, ok := Module("dragdismiss")
	if !ok {
		t.Fatal("dragdismiss module not embedded")
	}

	var modHits atomic.Int32
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/dragdismiss.js", func(w http.ResponseWriter, r *http.Request) {
		modHits.Add(1)
		writeJS(w, mod)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>root-marker</title></head><body>
  <main role="main"><span id="ready">ready</span></main>
  <script src="/__gofastr/runtime.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	var loaded bool
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`(() => {
            const el = document.createElement('div');
            el.className = 'cui-widget cui-pos-bottom';
            el.setAttribute('data-cui-widget', 'probe-sheet');
            el.setAttribute('data-cui-drag-dismiss', 'true');
            el.innerHTML = '<div class="cui-widget-drag-handle" data-cui-drag-handle="true"></div>';
            document.body.appendChild(el);
        })()`), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`!!(window.__gofastr.loadedModules && window.__gofastr.loadedModules.dragdismiss)`, &loaded))

	if modHits.Load() == 0 || !loaded {
		t.Fatalf("dragdismiss never loaded for a root-marker node (fetches=%d loaded=%v) — _scanForModules must match the scope node itself", modHits.Load(), loaded)
	}
}

// The reveal module loads after first paint (it is demand-loaded off its marker once the document has parsed).
func TestRevealDoesNotHidePaintedContent(t *testing.T) {
	chromedptest.Parallel(t)
	page := `<!doctype html><html><head><script>
window.__hid = [];
// A record whose OLD class list held cui-hidden proves the element was
// hidden at some point, whatever its classes are by the time we look.
new MutationObserver((ms) => { for (const m of ms) if ((m.oldValue || '').split(' ').includes('cui-hidden')) window.__hid.push(m.target.id); })
  .observe(document.documentElement, { attributes: true, attributeFilter: ['class'], attributeOldValue: true, subtree: true });
</script></head><body style="margin:0">
<h1 id="hero" data-cui-reveal="fade-up">Hero</h1>
<div style="height:3000px"></div>
<p id="below" data-cui-reveal="fade-in">Below</p>
<script src="/__gofastr/runtime.js"></script>
</body></html>`
	url := startPollServer(t, page, nil)
	ctx := chromedptest.Context(t, chromedptest.Timeout(45*time.Second), chromedptest.Reusable())
	var hid []string
	var heroClass, belowClass, insertedClass string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url+"/"), chromedp.Poll[chromedp.Void](`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.reveal)`), chromedptest.EvalInto(`window.__hid`, &hid), chromedptest.EvalInto(`document.getElementById('hero').className`, &heroClass), chromedptest.EvalInto(`document.getElementById('below').className`, &belowClass))
	for _, id := range hid {
		if id == "hero" {
			t.Errorf("the on-screen hero was hidden after it painted (classes now %q): a blink on every load", heroClass)
		}
	}
	if belowClass != "cui-hidden" {
		t.Errorf("below-the-fold element classes = %q, want cui-hidden until it scrolls in", belowClass)
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('below').scrollIntoView(); 0`),
		chromedp.Poll[chromedp.Void](`document.getElementById('below').classList.contains('cui-revealed')`),
		// Inserted content is scanned before it paints, so it keeps the
		// entrance even when it lands in the viewport.
		chromedp.Evaluate[chromedp.Void](`window.__hid = []; const n = document.createElement('p'); n.id = 'late'; n.setAttribute('data-cui-reveal', 'fade-in'); n.textContent = 'late'; document.getElementById('below').before(n); 0`),
		chromedp.Poll[chromedp.Void](`window.__hid.includes('late')`),
		chromedp.Poll[chromedp.Void](`document.getElementById('late').classList.contains('cui-revealed')`),
		chromedptest.EvalInto(`document.getElementById('late').className`, &insertedClass),
	); err != nil {
		var dbg string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({hid: window.__hid, below: document.getElementById('below').className, late: (document.getElementById('late')||{}).className, y: scrollY})`, &dbg))
		t.Fatalf("scroll-in / inserted reveal: %v (%s)", err, dbg)
	}
}

// A reveal section captured before it scrolled into view comes back from the live-DOM cache as a copy of its hidden markup.
func TestRevealReplayedSectionReveals(t *testing.T) {
	chromedptest.Parallel(t)

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Path[len("/__gofastr/runtime/"):]
		name = name[:len(name)-len(".js")]
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeHTML(w, `<!doctype html><html><head><title>reveal</title></head><body>
  <main role="main" id="main"><span id="ready">ready</span>
    <div style="height:3000px"></div>
    <section id="sec" data-cui-reveal="fade-up">below the fold</section>
  </main>
  <script src="/__gofastr/runtime.js"></script>
  <script>window.__gofastr.loadModule('reveal').then(function () { window.__ready = true; });</script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)))
	if !pollTrue(ctx, `window.__ready === true && document.getElementById('sec').classList.contains('cui-hidden')`) {
		t.Fatal("the reveal module never hid the below-the-fold section")
	}
	// The cache round trip: capture the markup while the section is still hidden, put a copy back, and announce the.
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Evaluate[chromedp.Void](`(() => {
  const main = document.getElementById('main');
  const html = main.innerHTML;
  main.innerHTML = '';
  main.innerHTML = html;
  window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { root: main } }));
  document.getElementById('sec').scrollIntoView();
})()`))
	if !pollTrue(ctx, `document.getElementById('sec').classList.contains('cui-revealed') && !document.getElementById('sec').classList.contains('cui-hidden')`) {
		var cls string
		chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('sec').className`, &cls))
		t.Fatalf("the replayed section never revealed after scrolling to it (class %q)", cls)
	}
}

var (
	sayFillCanonical = i18n.Define("runtimetest.say_canonical", "Hello, {{name}}!")
	sayFillSpaced    = i18n.Define("runtimetest.say_spaced", "Hello, {{ name }}!")
	sayFillHyphen    = i18n.Define("runtimetest.say_hyphen", "Hello, {{user-name}}!")
	sayFillEnglish   = i18n.Define("runtimetest.say_english", "Bye, {{ user-name }}.")
)

// A phrase the catalog check accepts must read the same from the browser's say() as from Phrase.Text: i18n.Fill.
func TestRuntimeSayFillsLikeGo(t *testing.T) {
	chromedptest.Parallel(t)
	catalog := i18n.NewMapCatalog()
	catalog.Set("fr", sayFillCanonical.Key(), i18n.Message{Text: "Bonjour, {{name}} !"})
	catalog.Set("fr", sayFillSpaced.Key(), i18n.Message{Text: "Bonjour, {{ name }} !"})
	catalog.Set("fr", sayFillHyphen.Key(), i18n.Message{Text: "Bonjour, {{user-name}} !"})
	if issues := i18n.CheckCatalog(catalog, "fr"); len(issues) != 0 {
		t.Fatalf("catalog check = %+v, want none", issues)
	}
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"}), i18n.NewTranslator(catalog, "en"))
	phrases := []i18n.Phrase{sayFillCanonical, sayFillSpaced, sayFillHyphen, sayFillEnglish}
	RegisterStrings(phrases...)
	params := map[string]any{"name": "Ada", "user-name": "Bo"}
	var want []string
	var calls []map[string]string
	for _, phrase := range phrases {
		want = append(want, phrase.Text(ctx, params))
		calls = append(calls, map[string]string{"key": phrase.Key(), "en": phrase.English()})
	}
	callJSON, err := json.Marshal(calls)
	if err != nil {
		t.Fatal(err)
	}
	paramJSON, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeHTML(w, `<!doctype html><html lang="fr"><head>`+
			`<script type="application/json" id="gofastr-routes">[{"path":"/"}]</script>`+
			`<script type="application/json" id="gofastr-strings">`+string(StringsJSON(ctx))+`</script>`+
			`</head><body><main role="main" tabindex="-1" id="m">m</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	browser := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var got []string
	chromedptest.MustDof(t, browser, "chromedp", chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`m`)), chromedptest.EvalInto(`(`+string(callJSON)+`).map((call) => __gofastr.say(call.key, call.en, `+string(paramJSON)+`))`, &got))
	if len(got) != len(want) {
		t.Fatalf("say() answered %q, want %q", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Errorf("%s: say() = %q, Phrase.Text = %q", phrases[index].Key(), got[index], want[index])
		}
	}
}

// A demand module's re-scan after SPA navigation must bind swapped-in elements before the user can click them.
func TestNavSwappedElementsBindWithoutAFrame(t *testing.T) {
	srv := invalidationSrv(t)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second), chromedptest.Reusable())

	steps := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srv.URL + "/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`window.__gofastr && typeof window.__gofastr.navigate === 'function'`, chromedp.WithPollingTimeout(8*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
		// Load the toggleaction module and prove the toggle works at all (this also seeds one committed→untoggle is not.
		chromedp.WaitVisible(chromedp.ID("tog")),
		// Starve rAF: every callback lands 3s late, far beyond a click.
		chromedp.Evaluate[chromedp.Void](`window.requestAnimationFrame = (cb) => setTimeout(() => cb(performance.now()), 3000);`),
	}
	// Navigate away and back: #tog is now a freshly swapped-in element
	// whose binding must not wait for a frame.
	steps = append(steps,
		chromedp.Click(chromedp.ID("open")),
		waitText("#v", "items-open 1"),
		chromedp.Click(chromedp.ID("home")),
		chromedp.WaitVisible(chromedp.ID("tog")),
		chromedp.Click(chromedp.ID("tog")),
		chromedp.Poll[chromedp.Void](`document.querySelector('#tog')?.getAttribute('data-state') === 'committed'`, chromedp.WithPollingTimeout(5*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)),
	)

	chromedptest.MustDof(t, ctx, "chromedp (first click after nav was dropped — scan waited for a frame?)", steps...)
}

// This file pins the shared-dispatch extraction (fix #2): the widget-scoped RPC path must honor every primitive the.

// widgetConfirmerCatalog is a non-hidden widget whose chrome carries a
// data-cui-confirm RPC button.
func widgetConfirmerCatalog() string {
	b, _ := json.Marshal([]map[string]any{{
		"hidden": false,
		"cfg": map[string]any{
			"name": "confirmer", "position": "bottom-right",
			"backdrop": false, "closeOnEscape": false, "closeOnClick": false,
			"stylePath":  "/core-ui/widget/confirmer/style.css",
			"chromePath": "/core-ui/widget/confirmer/chrome",
		},
	}})
	return string(b)
}

// TestWidgetRPC_ConfirmHonored: inside a widget, a data-cui-confirm button MUST call window.confirm and ABORT on cancel.
func TestWidgetRPC_ConfirmHonored(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	delHits := 0

	base := startPollServer(t, `<!doctype html><html><head></head><body>
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/__gofastr/widgets": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, widgetConfirmerCatalog())
		},
		"/core-ui/widget/confirmer/chrome": func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="confirmer"><button id="del" data-cui-rpc="/rpc/del" data-cui-confirm="Delete this?">Delete</button></div>`)
		},
		"/core-ui/widget/confirmer/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/rpc/del": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			delHits++
			mu.Unlock()
			writeJSON(w, `{"ok":true}`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var confirmCalls int

	// --- cancel: confirm returns false → RPC MUST NOT fire ---
	chromedptest.MustDof(t, ctx, "chromedp (cancel)", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`del`)), chromedp.Evaluate[chromedp.Void](`window.__confirmCalls=0; window.confirm=function(){window.__confirmCalls++;return false;};`), chromedp.Click(chromedp.ID(`del`)), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`window.__confirmCalls`, &confirmCalls))
	mu.Lock()
	h := delHits
	mu.Unlock()
	if confirmCalls != 1 {
		t.Errorf("cancel: window.confirm called %d time(s), want 1 — data-cui-confirm not consulted inside widget", confirmCalls)
	}
	if h != 0 {
		t.Errorf("cancel: destructive /rpc/del fired (%d hit(s)) despite confirm returning false — confirm ignored inside widget", h)
	}

	// --- accept: confirm returns true → RPC fires ---
	chromedptest.MustDof(t, ctx, "chromedp (accept)", chromedp.Evaluate[chromedp.Void](`window.confirm=function(){window.__confirmCalls++;return true;};`), chromedp.Click(chromedp.ID(`del`)), chromedp.Sleep(600*time.Millisecond), chromedptest.EvalInto(`window.__confirmCalls`, &confirmCalls))
	mu.Lock()
	h = delHits
	mu.Unlock()
	if h != 1 {
		t.Errorf("accept: /rpc/del hit %d time(s), want 1 after confirm=true", h)
	}
}

// TestWidgetRPC_GetFormEncodesToQuery: inside a widget, a GET-method form RPC MUST encode its fields as the query string.
func TestWidgetRPC_GetFormEncodesToQuery(t *testing.T) {
	chromedptest.Parallel(t)
	var mu sync.Mutex
	var gotMethod, gotQuery string
	var gotBodyLen int
	getHits := 0

	cat, _ := json.Marshal([]map[string]any{{
		"hidden": false,
		"cfg": map[string]any{
			"name": "getter", "position": "bottom-right",
			"backdrop": false, "closeOnEscape": false, "closeOnClick": false,
			"stylePath":  "/core-ui/widget/getter/style.css",
			"chromePath": "/core-ui/widget/getter/chrome",
		},
	}})

	base := startPollServer(t, `<!doctype html><html><head></head><body>
<script src="/__gofastr/runtime.js"></script></body></html>`, map[string]http.HandlerFunc{
		"/__gofastr/widgets": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write(cat)
		},
		"/core-ui/widget/getter/chrome": func(w http.ResponseWriter, r *http.Request) {
			writeHTML(w, `<div class="cui-widget cui-pos-bottom-right" data-cui-widget="getter"><form id="gf" data-cui-rpc="/rpc/get" data-cui-rpc-method="GET"><input name="q" value="hello"><button type="submit" id="go">Go</button></form></div>`)
		},
		"/core-ui/widget/getter/style.css": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/css")
		},
		"/rpc/get": func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			getHits++
			gotMethod = r.Method
			gotQuery = r.URL.RawQuery
			gotBodyLen = int(r.ContentLength)
			mu.Unlock()
			writeJSON(w, `{"ok":true}`)
		},
	})

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`go`)), chromedp.Click(chromedp.ID(`go`)), chromedp.Sleep(800*time.Millisecond))
	mu.Lock()
	h := getHits
	m := gotMethod
	q := gotQuery
	bl := gotBodyLen
	mu.Unlock()

	if h != 1 {
		t.Fatalf("GET-form-in-widget: /rpc/get hit %d time(s), want 1 — fetch(GET, body) threw and the server was never reached", h)
	}
	if m != http.MethodGet {
		t.Errorf("GET-form-in-widget: method=%q, want GET", m)
	}
	if q != "q=hello" {
		t.Errorf("GET-form-in-widget: query=%q, want q=hello (form fields must encode to the query string)", q)
	}
	if bl > 0 {
		t.Errorf("GET-form-in-widget: request carried a body of %d bytes — a GET RPC must have no body", bl)
	}
}

// This file pins fix #5: computed + animate tear down their signal listeners when their node is detached by a.

func detachPage(body string) string {
	return fmt.Sprintf(`<!doctype html><html><head></head><body>
%s
<span id="ready">ready</span>
<script src="/__gofastr/runtime.js"></script>
</body></html>`, body)
}

// TestAnimate_TearsDownOnNonNavigateDetach: removing an animate node
// without navigating MUST splice its listener out of the signal slot.
func TestAnimate_TearsDownOnNonNavigateDetach(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<div id="host"><div id="t" data-cui-animate-signal="a" data-cui-animate-class="on">x</div></div>`
	base := startPollServer(t, detachPage(body), nil)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var before, after float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Poll[chromedp.Void](`(window.__gofastr?._signals?.["a"]?.listeners?.length ?? -1) >= 1`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)), chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &before), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML='<span>swapped</span>'`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &after))
	if before < 1 {
		t.Fatalf("test is vacuous: animate node never wired (listeners=%v)", before)
	}
	if after != before-1 {
		t.Errorf("non-navigate detach leaked the animate listener: listeners %v → %v, want %v (the apply closure must be spliced out when its node leaves the DOM without a navigate)", before, after, before-1)
	}
}

// TestComputed_TearsDownOnNonNavigateDetach: same shape for a computed node, its recompute closure must leave the.
func TestComputed_TearsDownOnNonNavigateDetach(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<div id="host"><div id="c" data-cui-computed="echo" data-cui-computed-deps="a" data-cui-signal="total">0</div></div>`
	base := startPollServer(t, detachPage(body), nil)

	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var before, after float64
	chromedptest.MustDof(t, ctx, "chromedp", chromedp.Navigate(base+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr._reducers={echo:function(v){return v.a}}; window.__gofastr.loadModule && window.__gofastr.loadModule('computed');`), chromedp.Poll[chromedp.Void](`(window.__gofastr?._signals?.["a"]?.listeners?.length ?? -1) >= 1`, chromedp.WithPollingTimeout(10*time.Second), chromedp.WithPollingInterval(100*time.Millisecond)), chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &before), chromedp.Evaluate[chromedp.Void](`document.getElementById('host').innerHTML='<span>swapped</span>'`), chromedp.Sleep(400*time.Millisecond), chromedptest.EvalInto(`window.__gofastr._signals["a"].listeners.length`, &after))
	if before < 1 {
		t.Fatalf("test is vacuous: computed node never wired (listeners=%v)", before)
	}
	if after != before-1 {
		t.Errorf("non-navigate detach leaked the computed recompute closure: listeners %v → %v, want %v", before, after, before-1)
	}
}

// The scrollHeight fallback: the engine is told it cannot size a field
// to its content, so the module measures.
func TestHiddenTextareaGrowsOnReveal(t *testing.T) {
	t.Parallel()
	for _, container := range []string{"section", "details"} {
		t.Run(container, func(t *testing.T) {
			attributes := ` hidden`
			if container == "details" {
				attributes = ""
			}
			markup := `<` + container + ` id="container"` + attributes + `><summary>Show</summary><textarea id="draft" data-cui-autogrow>` + strings.Repeat("prefilled text\n", 12) + `</textarea></` + container + `>`
			server := widgetHelpersServer(t, markup)
			ctx := chromedptest.Context(t)
			chromedptest.MustDo(t, ctx,
				chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
					_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
const nativeSupports = CSS.supports.bind(CSS);
CSS.supports = function (a, b) { return String(a).includes('field-sizing') ? false : nativeSupports(...arguments); };
window.__observedTextareas = new Set();
const NativeResizeObserver = window.ResizeObserver;
window.ResizeObserver = class extends NativeResizeObserver {
  observe(target) { if (target.matches('textarea')) window.__observedTextareas.add(target); super.observe(target); }
  unobserve(target) { window.__observedTextareas.delete(target); super.unobserve(target); }
};`})
					return err
				}),
				chromedp.Navigate(server),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.textarea`),
				chromedp.Sleep(100*time.Millisecond),
			)
			var height string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`document.getElementById('draft').style.height`, &height))
			if height == "0px" {
				t.Error("hidden autogrow textarea was collapsed to zero height")
			}
			chromedptest.MustDof(t, ctx, "revealed textarea clipped its prefilled value",
				chromedp.Evaluate[chromedp.Void](`(() => { const container = document.getElementById('container'); container.hidden = false; container.open = true; })()`),
				chromedp.Poll[chromedp.Void](`(() => { const textarea = document.getElementById('draft'); return textarea.clientHeight >= textarea.scrollHeight && textarea.clientHeight > 100; })()`, chromedp.WithPollingTimeout(time.Second)),
			)
			if directory := os.Getenv("GOFASTR_GROUP14_VISUAL_DIR"); directory != "" {
				var screenshot []byte
				chromedptest.MustDo(t, ctx, chromedptest.Into(&screenshot, chromedp.FullScreenshot(90)))
				if err := os.WriteFile(filepath.Join(directory, "textarea-"+container+".png"), screenshot, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			chromedptest.MustDof(t, ctx, "textarea resize or observer lifecycle failed",
				chromedp.Evaluate[chromedp.Void](`(() => { const textarea = document.getElementById('draft'); window.__previousHeight = textarea.clientHeight; textarea.cols = 8; })()`),
				chromedp.Poll[chromedp.Void](`(() => { const textarea = document.getElementById('draft'); return textarea.clientHeight > window.__previousHeight && textarea.clientHeight >= textarea.scrollHeight; })()`, chromedp.WithPollingTimeout(time.Second)),
				chromedp.Evaluate[chromedp.Void](`window.__detachedTextarea = document.getElementById('draft'); window.__detachedTextarea.remove()`),
				chromedp.Poll[chromedp.Void](`window.__observedTextareas.size === 0`, chromedp.WithPollingTimeout(time.Second)),
				chromedp.Evaluate[chromedp.Void](`document.getElementById('container').appendChild(window.__detachedTextarea)`),
				chromedp.Poll[chromedp.Void](`window.__observedTextareas.size === 1`, chromedp.WithPollingTimeout(time.Second)),
			)
		})
	}
}

// Where the engine sizes a field to its content, the module hands the textarea to field-sizing: content and measures.
func TestAutogrowUsesFieldSizing(t *testing.T) {
	t.Parallel()
	markup := `<section id="container" hidden><textarea id="draft" data-cui-autogrow>` + strings.Repeat("prefilled text\n", 12) + `</textarea></section>` +
		`<textarea id="empty" rows="5" data-cui-autogrow style="padding:8px;border:1px solid;box-sizing:border-box"></textarea>` +
		`<div style="width:90px"><textarea id="narrow" data-cui-autogrow style="width:100%;box-sizing:border-box"></textarea></div>` +
		`<textarea id="plain" rows="5" style="padding:8px;border:1px solid;box-sizing:border-box"></textarea>`
	server := widgetHelpersServer(t, markup)
	ctx := chromedptest.Context(t)
	var supported bool
	chromedptest.MustDo(t, ctx, chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{Source: `
window.__observedTextareas = 0;
const NativeResizeObserver = window.ResizeObserver;
window.ResizeObserver = class extends NativeResizeObserver {
  observe(target) { if (target.matches('textarea')) window.__observedTextareas++; super.observe(target); }
};`})
		return err
	}), chromedp.Navigate(server), chromedptest.EvalInto(`CSS.supports('field-sizing', 'content')`, &supported))
	if !supported {
		t.Skip("this browser has no field-sizing: the fallback test covers it")
	}
	var got struct {
		Sizing   string `json:"sizing"`
		Height   string `json:"height"`
		Observed int    `json:"observed"`
		Fits     bool   `json:"fits"`
		Grew     bool   `json:"grew"`
		Empty    [2]int `json:"empty"`
		Plain    [2]int `json:"plain"`
		Narrow   [2]int `json:"narrow"`
	}
	chromedptest.MustDo(t, ctx, chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.textarea`), chromedp.Evaluate[chromedp.Void](`document.getElementById('container').hidden = false`), chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`(() => {
			const ta = document.getElementById('draft');
			const before = ta.clientHeight;
			const fits = ta.clientHeight >= ta.scrollHeight && ta.clientHeight > 100;
			ta.value += 'one more line\nand another\n';
			const box = (id) => { const r = document.getElementById(id).getBoundingClientRect(); return [Math.round(r.width), Math.round(r.height)]; };
			return { sizing: ta.style.fieldSizing, height: ta.style.height, observed: window.__observedTextareas, fits, grew: ta.clientHeight > before, empty: box('empty'), plain: box('plain'), narrow: box('narrow') };
		})()`, &got))
	if got.Sizing != "content" || got.Height != "" || got.Observed != 0 {
		t.Errorf("the module measured instead of handing the textarea to field-sizing: %+v", got)
	}
	// Height exact; width within the scrollbar gutter Chrome adds to a
	// cols-sized box, which a ch floor does not carry.
	if got.Empty[1] != got.Plain[1] || got.Empty[0] < got.Plain[0]*4/5 {
		t.Errorf("an empty autogrow textarea is %v, want about the %v its rows and cols render: field-sizing ignores both, so they must stay the floor", got.Empty, got.Plain)
	}
	if got.Narrow[0] != 90 {
		t.Errorf("in a 90px container the textarea is %dpx wide: its cols floor must give way", got.Narrow[0])
	}
	if !got.Fits || !got.Grew {
		t.Errorf("the revealed textarea does not fit or follow its value: %+v", got)
	}
}

// widgetHelpersServer serves body on a French page whose strings block
// carries the reader's words, with the runtime and its modules.
func widgetHelpersServer(t *testing.T, body string) string {
	t.Helper()

	mux := http.NewServeMux()
	mountCoreJS(t, mux)
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		src, ok := Module(name)
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJS(w, src)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html lang="fr"><head><meta charset="utf-8"><title>helpers</title>
<script type="application/json" id="gofastr-strings">{"runtime.charcount":"{{n}} caractères","runtime.elapsed_s":"{{n}} s"}</script>
<script>window.__cleared = 0; const ci = window.clearInterval; window.clearInterval = function (id) { window.__cleared++; return ci(id); };</script>
</head><body><main role="main">%s</main><script src="/__gofastr/runtime.js"></script></body></html>`, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL
}

// loadWidgetHelpers makes the call widgets.js makes when a mounted widget
// holds a helper marker: the module scans the document once it registers.
func loadWidgetHelpers() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		if err := chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`typeof window.__gofastr?.loadModule === 'function'`, chromedp.WithPollingTimeout(10*time.Second))); err != nil {
			return err
		}
		return chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.loadModule('widgethelpers')`, chromedp.EvalAwaitPromise))
	})
}

// The character counter and the elapsed ticker wrote "1234 chars" and "2.4s" on every locale (2026-10-27 R4): both.
func TestHelpersSayCountsInPageLocale(t *testing.T) {
	chromedptest.Parallel(t)
	start := time.Now().Add(-2300 * time.Millisecond).UnixMilli()
	url := widgetHelpersServer(t, fmt.Sprintf(`<textarea id="src">%s</textarea>
<span id="count" data-cui-charcount-source="#src"></span>
<span id="tick" data-cui-tick-elapsed="%d"></span>`, strings.Repeat("a", 1234), start))
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	var count, want, tick string
	chromedptest.MustDo(t, ctx, chromedp.Navigate(url), loadWidgetHelpers(), chromedp.Poll[chromedp.Void](`document.getElementById('count').textContent !== ''`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`document.getElementById('count').textContent`, &count), chromedptest.EvalInto(`(1234).toLocaleString('fr') + ' caractères'`, &want), chromedp.Poll[chromedp.Void](`document.getElementById('tick').textContent !== ''`, chromedp.WithPollingTimeout(10*time.Second)), chromedptest.EvalInto(`document.getElementById('tick').textContent`, &tick))
	if count != want {
		t.Errorf("charcount = %q, want %q", count, want)
	}
	// "2,4 s", or "3 s" on a slow load that rounds to a whole second:
	// the catalog's unit, and never the English "2.4s".
	if !strings.HasSuffix(tick, " s") || strings.Contains(tick, ".") {
		t.Errorf("elapsed = %q, want the catalog's unit and a French decimal (2,4 s)", tick)
	}
}

// The elapsed ticker ran querySelectorAll five times a second for the life of the page, after a navigation removed.
func TestTickerStopsWithNoNodes(t *testing.T) {
	chromedptest.Parallel(t)
	url := widgetHelpersServer(t, fmt.Sprintf(`<span id="tick" data-cui-tick-elapsed="%d"></span>`, time.Now().UnixMilli()))
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "ticker kept running after its last node left", chromedp.Navigate(url), loadWidgetHelpers(), chromedp.Poll[chromedp.Void](`document.getElementById('tick').textContent !== ''`, chromedp.WithPollingTimeout(10*time.Second)), chromedp.Evaluate[chromedp.Void](`document.getElementById('tick').remove()`), chromedp.Poll[chromedp.Void](`window.__cleared > 0`, chromedp.WithPollingTimeout(3*time.Second)))
	// A ticker that arrives later (the next navigation's page) starts it
	// again when the module's scanner sees it.
	chromedptest.MustDof(t, ctx, "a ticker added after the stop never started", chromedp.Evaluate[chromedp.Void](`(() => { const s = document.createElement('span'); s.id = 'tick2'; s.setAttribute('data-cui-tick-elapsed', String(Date.now())); document.body.appendChild(s); window.__gofastr._moduleScanners.widgethelpers(document); })()`), chromedp.Poll[chromedp.Void](`document.getElementById('tick2').textContent !== ''`, chromedp.WithPollingTimeout(3*time.Second)))
}

// TestRouterModulesRequireNavFragment verifies #1400 PR 2: a page that defines
// both a host loadPage global and window.__gofastr_routes loads all four router
// modules under runtime.js, and loads none of them under hydration.js or
// embed-runtime.js where nav.js is absent.
func TestRouterModulesRequireNavFragment(t *testing.T) {
	chromedptest.Parallel(t)
	wantRouter := []string{"activelink", "intercept", "parts", "preload"}
	for _, tc := range []struct {
		name     string
		source   func() (string, error)
		wantMods []string
	}{
		{"hydration", HydrationJS, nil},
		{"embed", EmbedJS, nil},
		{"runtime", RuntimeJS, wantRouter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkRouterModuleRequests(t, tc.source, tc.wantMods)
		})
	}
}

func checkRouterModuleRequests(t *testing.T, source func() (string, error), wantMods []string) {
	t.Helper()
	js, err := source()
	if err != nil {
		t.Fatalf("compose bundle: %v", err)
	}
	var mu sync.Mutex
	seen := map[string]bool{}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/bundle.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		mu.Lock()
		seen[name] = true
		mu.Unlock()
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprintf(w, "window.__gofastr.loadedModules[%q] = true;\n", name)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><head><meta charset="utf-8"></head><body>
<script>
window.loadPage = function () {};
window.__gofastr_routes = [{path: '/items', intercept: true, preload: 'hover', deferred: ['body']}];
</script>
<script defer src="/__gofastr/bundle.js"></script>
</body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	chromedptest.MustDof(t, ctx, "boot bundle", chromedp.Navigate(srv.URL),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second)))
	if len(wantMods) > 0 {
		chromedptest.MustDof(t, ctx, "router modules did not load",
			chromedp.Poll[chromedp.Void](`['activelink','intercept','parts','preload'].every(m => window.__gofastr.loadedModules[m])`, chromedp.WithPollingTimeout(10*time.Second)))
		return
	}
	chromedptest.MustDof(t, ctx, "idle window",
		chromedp.Evaluate[chromedp.Void](`new Promise(r => setTimeout(r, 250))`, chromedp.EvalAwaitPromise))
	mu.Lock()
	defer mu.Unlock()
	for _, m := range []string{"activelink", "intercept", "parts", "preload"} {
		if seen[m] {
			t.Errorf("nav-less bundle requested router module %q despite omitting nav.js", m)
		}
	}
}

// TestScopedRootOmitsDataCuiOS verifies #1400 PR 2: frag/kernel.js stamps
// data-cui-os onto <html> in document bundles and leaves a scoped container's
// attributes untouched in hydration-root.js.
func TestScopedRootOmitsDataCuiOS(t *testing.T) {
	chromedptest.Parallel(t)
	rootJS, err := RootJS()
	if err != nil {
		t.Fatalf("RootJS: %v", err)
	}
	hydJS, err := HydrationJS()
	if err != nil {
		t.Fatalf("HydrationJS: %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/root.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(rootJS))
	})
	mux.HandleFunc("/__gofastr/hydration.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte(hydJS))
	})
	mux.HandleFunc("/scoped", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><body><main id="area"></main>
<script id="gofastr-root-runtime-modules" type="application/json">{}</script>
<script id="gofastr-root-behaviors" type="application/json">{}</script>
<script src="/__gofastr/root.js" data-cui-hydration-root="area"></script></body></html>`)
	})
	mux.HandleFunc("/doc", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<!doctype html><html><body><script defer src="/__gofastr/hydration.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	ctx := chromedptest.Context(t, chromedptest.Timeout(30*time.Second), chromedptest.Reusable())
	var rootAttr, htmlAttr string
	chromedptest.MustDof(t, ctx, "scoped data-cui-os check", chromedp.Navigate(srv.URL+"/scoped"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.root`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.querySelector('#area').getAttribute('data-cui-os') || ''`, &rootAttr),
		chromedptest.EvalInto(`document.documentElement.getAttribute('data-cui-os') || ''`, &htmlAttr))
	if rootAttr != "" || htmlAttr != "" {
		t.Errorf("scoped root set data-cui-os (container=%q, html=%q), want empty", rootAttr, htmlAttr)
	}
	var docAttr string
	chromedptest.MustDof(t, ctx, "document data-cui-os check", chromedp.Navigate(srv.URL+"/doc"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadModule`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedptest.EvalInto(`document.documentElement.getAttribute('data-cui-os') || ''`, &docAttr))
	if docAttr != "mac" && docAttr != "other" {
		t.Errorf("document bundle data-cui-os = %q, want mac or other", docAttr)
	}
}
