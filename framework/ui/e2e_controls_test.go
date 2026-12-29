package ui_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/compute"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/store"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/headless"
	"github.com/DonaldMurillo/gofastr/framework/i18nui"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/icons"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

func TestE2E_SearchInputWiresAsSwapRoot(t *testing.T) {
	chromedptest.Parallel(t)
	first := ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "first", Placeholder: "Filter"})
	second := ui.SearchInput(ui.SearchInputConfig{Name: "q2", ID: "second", Placeholder: "Filter"})
	ctx := moduleTestCtx(t, string(first)+`<template id="tpl">`+string(second)+`</template><div id="slot"></div>`)
	mustPollJS(t, ctx, moduleLoaded("searchinput"), "the SearchInput marker never loaded the searchinput module")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(function(){ var w = document.getElementById('tpl').content.firstElementChild.cloneNode(true); document.getElementById('slot').appendChild(w); })()`))
	mustPollJS(t, ctx, `document.getElementById('second').__searchWired === true`, "a SearchInput whose wrapper was the inserted node was never wired")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(function(){ var i = document.getElementById('second'); i.value = 'abc'; i.dispatchEvent(new KeyboardEvent('keydown', {key:'Escape', bubbles:true, cancelable:true})); })()`))
	mustPollJS(t, ctx, `document.getElementById('second').value === ''`, "Escape did not clear the swapped-in SearchInput")
}

func TestE2E_DropzonePreviewsAsSwapRoot(t *testing.T) {
	chromedptest.Parallel(t)
	zone := ui.FileDropzone(ui.FileDropzoneConfig{Name: "a", Label: "Images", ShowPreview: true})
	ctx := moduleTestCtx(t, string(zone)+`<div data-fui-dropzone-preview-for="late"></div><div id="slot"></div>`)
	mustPollJS(t, ctx, moduleLoaded("filedropzone"), "the preview marker never loaded the filedropzone module")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(function(){ var i = document.createElement('input'); i.type = 'file'; i.id = 'late'; i.setAttribute('data-fui-dropzone-preview', ''); var dt = new DataTransfer(); dt.items.add(new File([new Uint8Array([137,80,78,71])], 'a.png', {type:'image/png'})); i.files = dt.files; document.getElementById('slot').appendChild(i); })()`))
	mustPollJS(t, ctx, `document.querySelectorAll('[data-fui-dropzone-preview-for="late"] img').length === 1`, "a preview input that was the inserted node rendered no thumbnail")
}

func TestE2E_LightboxArrowsDeferToTopModal(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, `<div data-cui-widget="lb">
  <div data-cui-comp="ui-lightbox" data-fui-lightbox="lb" data-fui-lightbox-nav="true">
    <button data-fui-lightbox-prev>prev</button><button data-fui-lightbox-next>next</button>
  </div>
</div>
<div data-cui-widget="palette"><input id="search" aria-label="Search"></div>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=1.jpg&group=g">1</a>
<a data-fui-lightbox-group="g" data-cui-deeplink="src=2.jpg&group=g">2</a>`)
	mustPollJS(t, ctx, `!!(window.__gofastr && window.__gofastr.lightbox && window.__gofastr.lightbox.rescan)`, "the lightbox marker never loaded the lightbox module")
	mustPollJS(t, ctx, moduleLoaded("widgets"), "the widgets module never loaded")
	var prevented bool
	var calls string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`		(function(){ var G = window.__gofastr; G._signals = G._signals || {}; G._signals.group = {value: 'g'}; G._signals.src = {value: '1.jpg'}; window.__lbCalls = [];
		G.openWidget = function(name, o){ window.__lbCalls.push(name + ':' + ((o && o.params) || {}).src); }; G._modalStack.length = 0; G._modalStack.push('lb', 'palette'); var s = document.getElementById('search'); s.focus();
		var e = new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true, cancelable:true}); s.dispatchEvent(e); return e.defaultPrevented; })()`, &prevented),
		chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`window.__lbCalls.join(',')`, &calls),
	)
	fatalIf(t, calls != "" || prevented, "ArrowRight under a newer modal drove the lightbox: calls %q, prevented %v", calls, prevented)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`(function(){ var G = window.__gofastr; G._modalStack.length = 0; G._modalStack.push('lb'); document.body.dispatchEvent(new KeyboardEvent('keydown', {key:'ArrowRight', bubbles:true, cancelable:true})); })()`),
		chromedp.Sleep(100*time.Millisecond), chromedptest.EvalInto(`window.__lbCalls.join(',')`, &calls),
	)
	fatalIf(t, calls != "lb:2.jpg", "ArrowRight with the lightbox on top: calls %q, want lb:2.jpg", calls)
}

func TestE2E_SearchInputClearResubmitsAGetForm(t *testing.T) {
	chromedptest.Parallel(t)
	box := func(id, name, value string) string {
		return string(ui.SearchInput(ui.SearchInputConfig{Name: name, ID: id, ExtraAttrs: map[string]string{"value": value}}))
	}
	ctx := moduleTestCtx(t, `<form id="searched" method="GET">`+box("a", "q", "sku")+`</form>`+
		`<form id="fresh" method="get">`+box("b", "other", "")+`</form>`+
		`<form id="posted" method="post">`+box("c", "q", "sku")+`</form>`+
		`<form id="nomethod">`+box("d", "q", "sku")+`<input name="title" value="draft"></form>`+
		`<form id="rpc" method="get" data-cui-rpc="/x">`+box("e", "q", "sku")+`</form>`+
		`<form id="stale" method="get">`+box("f", "elsewhere", "old")+`</form>`)
	mustPollJS(t, ctx, moduleLoaded("searchinput"), "the SearchInput marker never loaded the searchinput module")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`		(function(){ history.replaceState(null, '', location.pathname + '?q=sku&page=2'); window.__sent = []; for (const f of document.forms) f.addEventListener('submit', function(e){ e.preventDefault();
		e.stopImmediatePropagation(); window.__sent.push(f.id); }, true); document.getElementById('b').value = 'typed'; document.getElementById('b').dispatchEvent(new Event('input', {bubbles:true}));
		for (const b of document.querySelectorAll('.fui-search__clear')) b.click(); })()`))
	mustPollJS(t, ctx, `document.getElementById('f').value === ''`, "the clear buttons did not clear")
	mustEq(t, evalString(ctx, `window.__sent.join(',')`), "searched")
	mustEq(t, evalString(ctx, `document.getElementById('a').value`), "")
}

func TestBellRequestLocaleLiveCount(t *testing.T) {
	chromedptest.Parallel(t)
	catalog := i18n.NewMapCatalog()
	catalog.Set("fr", i18nui.HuiNotificationCount.Key(), i18n.Message{Text: "{{n}} notifications non lues"})
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "fr"})
	french := i18n.WithTranslator(ctx, i18n.NewTranslator(catalog, "en"))
	cfg := ui.NotificationBellConfig{Name: "bell", Href: "/inbox", Label: "Inbox {{n}} & news", UnreadCount: 2, SignalUnread: "inbox.unread", ID: "bell", Ctx: french}
	for _, request := range []struct {
		name   string
		ctx    context.Context
		suffix string
	}{
		{"English", context.Background(), "unread notifications"},
		{"French", french, "notifications non lues"},
	} {
		t.Run(request.name, func(t *testing.T) {
			browser := moduleTestCtx(t, string(ui.NotificationBellTrigger(request.ctx, cfg)))
			mustPollJS(t, browser, moduleLoaded("headless-bell"), "bell behavior did not load")
			if got, want := evalString(browser, `document.getElementById('bell').getAttribute('aria-label')`), "Inbox {{n}} & news: 2 "+request.suffix; got != want {
				t.Fatalf("SSR label = %q, want %q", got, want)
			}
			for _, count := range []int{23, 0, 7} {
				chromedptest.MustDo(t, browser, chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`window.__gofastr.setSignal('inbox.unread', %d)`, count)))
				want := fmt.Sprintf("Inbox {{n}} & news: %d %s", count, request.suffix)
				if !pollJS(browser, fmt.Sprintf(`document.getElementById('bell').getAttribute('aria-label') === %q && document.querySelector('#bell [data-hui-notification-count]').textContent === %q`, want, fmt.Sprint(count))) {
					t.Fatalf("signal %d lost the request locale or caller label: %s", count, evalString(browser, `document.getElementById('bell').outerHTML`))
				}
			}
		})
	}
}

func TestButtonShortcutSkipsInertLayers(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
	}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css.String() + "</style>"
	layer := func(id string) string {
		return `<form onsubmit="return false">` +
			`<input name="n" id="` + id + `-in">` +
			string(ui.Button(ui.ButtonConfig{Label: "Save", ID: id + "-save", Shortcut: "Mod+S"})) +
			`</form>`
	}
	body := `<div inert>` + layer("under") + `</div>` + layer("top") +
		`<script>document.addEventListener('click', (e) => { const b = e.target.closest('button'); if (b) window.__clicked = b.id; });</script>`
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL)
	var got struct {
		Clicked string
		Name    string
		Keys    string
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Focus(chromedp.CSS(`#top-in`)), chromedp.KeyEvent("s", chromedp.KeyModifiers(chromedp.ModifierCtrl)),
		chromedptest.EvalInto(`({ clicked: window.__clicked || "", name: document.querySelector("#top-save").getAttribute("aria-label") || "", keys: document.querySelector("#top-save").getAttribute("aria-keyshortcuts") || "", })`, &got),
	)
	mustTrue(t, got.Clicked == "top-save", "Ctrl+S clicked %q, want the top layer's top-save", got.Clicked)
	failIf(t, got.Name != "Save" || got.Keys != "Meta+S Control+S", "name %q, keyshortcuts %q; want Save and Meta+S Control+S", got.Name, got.Keys)
}

func TestCollapsibleOpensOnFieldError(t *testing.T) {
	chromedptest.Parallel(t)
	section := ui.Collapsible(ui.CollapsibleConfig{Summary: "Advanced", ID: "outer"},
		ui.Collapsible(ui.CollapsibleConfig{Summary: "Billing", ID: "sec"},
			ui.TextField(ui.TextFieldConfig{Name: "estimate", Label: "Estimate", ID: "f-estimate"})))
	body := `<form id="f" data-cui-rpc="/rpc/save" data-cui-rpc-method="POST">` + string(section) +
		`<button type="submit" id="go">Save</button></form><p id="ready">ready</p>`
	ctx := moduleTestCtxMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/rpc/save", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"error":"validation failed","fields":{"estimate":["must be an integer"]},"success":false}`)
		})
	})
	mustPollJS(t, ctx, moduleLoaded("headless-disclosure"), "the collapsible never loaded headless-disclosure")
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.ID(`go`)))
	mustPollJS(t, ctx, `document.querySelector('#f-estimate').getAttribute('aria-invalid')==='true'`, "the 422 never marked the field invalid")
	state := `(function(){var out=[];['outer','sec'].forEach(function(id){var d=document.getElementById(id);` +
		`out.push(d.open, d.querySelector(':scope > summary').getAttribute('aria-expanded'));});` +
		`out.push(document.querySelector('#f-estimate').checkVisibility());return JSON.stringify(out);})()`
	if !pollJS(ctx, state+`==='[true,"true",true,"true",true]'`) {
		t.Fatalf("[outer open, expanded, inner open, expanded, visible] = %s, want all open", evalString(ctx, state))
	}
}

var counterRequestSeedQty = store.New("reqseed").Int("qty", 0)

func counterRequestSeedPage(t *testing.T) string {
	t.Helper()
	ctx := store.WithValues(context.Background())
	counterRequestSeedQty.Seed(ctx, 7)
	c := render.SettleIDs(ctx, string(ui.Counter(ui.CounterConfig{Slice: counterRequestSeedQty, Ctx: ctx})))
	seed, err := json.Marshal(store.SeedFor(ctx, c))
	mustNoErr(t, err)
	return `<script type="application/json" id="gofastr-signals">` + string(seed) + `</script>` + c
}

func TestE2E_CounterSliceRequestSeedIsTheFirstPaint(t *testing.T) {
	chromedptest.Parallel(t)
	body := counterRequestSeedPage(t)
	read := `document.querySelector('[data-cui-signal="reqseed.qty"]').textContent`
	nojs := moduleTestCtx(t, body, chromedptest.Send(emulation.SetScriptExecutionDisabled, emulation.SetScriptExecutionDisabledParams{Value: true}))
	if got := evalString(nojs, read); got != "7" {
		t.Fatalf("without script a request that seeds 7 shows %q, want 7: the server painted the slice default", got)
	}
	ctx := moduleTestCtx(t, body)
	pollJS(ctx, `document.readyState === 'complete'`)
	time.Sleep(300 * time.Millisecond) // the boot pass and any module the markers load
	if got := evalString(ctx, read); got != "7" {
		t.Fatalf("after boot the counter shows %q, want the seeded 7", got)
	}
	mustExecJS(t, ctx, `document.querySelector('[data-cui-signal-inc="reqseed.qty"]').click()`)
	if !pollJS(ctx, read+` === '8'`) {
		t.Fatalf("one + over the seeded 7 shows %q, want 8", evalString(ctx, read))
	}
}

var counterSeedQty = store.New("seedtest").Int("qty", 0)

func TestE2E_CounterSliceSeedWinsOverTheMarkup(t *testing.T) {
	chromedptest.Parallel(t)
	c := string(ui.Counter(ui.CounterConfig{Slice: counterSeedQty}))
	body := `<script type="application/json" id="gofastr-signals">{"seedtest.qty":7}</script>` +
		`<div id="isl">` + c + `</div>` +
		`<template id="next"><script type="application/json" id="gofastr-signals-partial">{"p":{"seedtest.qty":12}}</script>` + c + `</template>`
	ctx := moduleTestCtx(t, body)
	read := `document.querySelector('[data-cui-signal="seedtest.qty"]').textContent`
	inc := `document.querySelector('[data-cui-signal-inc="seedtest.qty"]').click()`
	pollJS(ctx, `document.readyState === 'complete'`)
	time.Sleep(300 * time.Millisecond)
	mustExecJS(t, ctx, inc)
	if !pollJS(ctx, read+` === '8'`) {
		t.Fatalf("one + over the page's seed of 7 shows %q, want 8: the counter's markup default raced the page's seed", evalString(ctx, read))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(() => { const isl = document.getElementById('isl'); isl.innerHTML = document.getElementById('next').innerHTML; window.__gofastr._mergeSeed(isl); })()`))
	if !pollJS(ctx, `window.__gofastr.getSignal('seedtest.qty') === 12`) {
		t.Fatalf("after the swap's partial seed of 12 the signal holds %s", evalString(ctx, `String(window.__gofastr.getSignal('seedtest.qty'))`))
	}
	time.Sleep(300 * time.Millisecond) // the arrival scan of the swapped markup
	mustExecJS(t, ctx, inc)
	if !pollJS(ctx, read+` === '13'`) {
		t.Fatalf("one + after the swap's seed of 12 shows %q, want 13", evalString(ctx, read))
	}
}

const stubDictateWorkerJS = `		self.onmessage = async (event) => { const { id, fn, payload } = event.data; if (fn !== 'transcribe') { self.postMessage({ id, ok: false, error: 'unexpected fn' }); return; } if (payload.model === 'broken-model') {
		self.postMessage({ id, progress: { status: 'download', file: 'config.json', progress: 10 } }); await new Promise((r) => setTimeout(r, 25)); self.postMessage({ id, ok: false, error: 'model failed to load: 404' }); return;
		} self.postMessage({ id, progress: { status: 'download', file: 'model.onnx', progress: 50 } }); await new Promise((r) => setTimeout(r, 30)); self.postMessage({ id, progress: { status: 'transcribing' } });
		await new Promise((r) => setTimeout(r, 30)); const samples = payload.audio instanceof ArrayBuffer ? new Float32Array(payload.audio) : null; if (!samples || samples.length === 0) {
		self.postMessage({ id, ok: false, error: 'empty audio buffer' }); return; } let suffix = ''; if (payload.config && payload.config.modelsBase) {
		const res = await fetch(payload.config.modelsBase + payload.model + '/config.json'); if (!res.ok) { self.postMessage({ id, ok: false, error: 'model config missing: ' + res.status }); return; }
		const cfg = await res.json(); suffix = cfg.tag ? ' ' + cfg.tag : ''; } self.postMessage({ id, ok: true, result: { text: 'spoken words' + suffix } }); };`

var (
	dictateTestDataBlock atomic.Pointer[[]byte]
	dictateStubModelsFS  = fstest.MapFS{"demo-model/config.json": {Data: []byte(`{"tag":"ok"}`)}}
)

func init() {
	registry.RegisterDataBlock("gofastr-dictate", func() []byte {
		p := dictateTestDataBlock.Load()
		if p == nil {
			return nil
		}
		return *p
	})
}

type dictateScreen struct {
	body func() render.HTML
}

func (s dictateScreen) Render() render.HTML {
	return html.Main(html.MainConfig{}, s.body())
}

var _ component.Component = dictateScreen{}

func useFakeMicrophone() chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`		(async () => { const media = navigator.mediaDevices; const open = media.getUserMedia.bind(media); const mic = (await media.enumerateDevices()).find((d) => d.kind === 'audioinput' && d.label === 'Fake Audio Input 1');
		if (!mic) throw new Error('Chrome has no fake microphone'); media.getUserMedia = (want) => open({ ...want, audio: want.audio === true ? { deviceId: { exact: mic.deviceId } } : want.audio }); })()`, chromedp.EvalAwaitPromise)
}

func TestDictatePreloadsComputeAndDictate(t *testing.T) {
	got := runtime.NeededModules(`<textarea data-cui-dictate></textarea>`)
	if want := []string{"compute", "dictate", "dictate-audio", "dictate-ui"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("NeededModules=%v want %v", got, want)
	}
}

func TestDictateBehaviorAndPluginSeamE2E(t *testing.T) {
	compute.RegisterWorkerWithOptions("dictate-stub", []byte(stubDictateWorkerJS), compute.WorkerOptions{Module: true, Timeout: compute.NoTimeout})
	compute.RegisterFS("dictate-stub-models", dictateStubModelsFS)

	block := []byte(`{"worker":"dictate-stub","model":"demo-model","config":{"modelsBase":"/__gofastr/compute/dictate-stub-models/"}}`)
	dictateTestDataBlock.Store(&block)
	t.Cleanup(func() { dictateTestDataBlock.Store(nil) })
	coreApp := app.NewApp("DictateTest")
	coreApp.RegisterScreen(app.NewScreen("/", dictateScreen{body: func() render.HTML {
		return render.Join(
			html.Div(html.DivConfig{},
				html.TextArea(html.TextAreaConfig{ID: "note", Name: "note", Content: "Hello world", ExtraAttrs: html.Attrs{"data-cui-dictate": ""}}),
			),
			html.Div(html.DivConfig{},
				ui.TextField(ui.TextFieldConfig{ID: "explicit-input", Name: "explicit", Label: "Explicit field", Dictate: true}),
				ui.Button(ui.ButtonConfig{
					ID: "explicit-btn", Label: "Dictate explicit", Icon: icons.Mic, IconOnly: true, Variant: ui.ButtonGhost,
					ExtraAttrs: html.Attrs{"data-cui-dictate-trigger": "explicit-input"},
				}),
			),
			html.Div(html.DivConfig{},
				html.Input(html.InputConfig{
					ID: "broken", Name: "broken", Type: "text",
					ExtraAttrs: html.Attrs{"data-cui-dictate": "broken-model", "data-cui-dictate-worker": "dictate-stub"},
				}),
			),
		)
	}}).WithTitle("Dictate"), nil)
	host := uihost.New(coreApp)
	r := router.New()
	host.Mount(r)
	handler := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{PermissionsPolicy: "geolocation=(), microphone=(self), camera=()"})(r)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(
		chromedp.Flag("use-fake-ui-for-media-stream", true), chromedp.Flag("use-fake-device-for-media-stream", true),
		chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
	))
	var raw string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.dictate`),
		useFakeMicrophone(),
		chromedp.Evaluate[chromedp.Void](`		window.__dictateResult = 'pending'; (async () => { const sleep = (ms) => new Promise((r) => setTimeout(r, ms)); const waitFor = async (pred, tries = 120, ms = 50) => { for (let i = 0; i < tries; i++) {
		if (pred()) return; await sleep(ms); } if (!pred()) throw new Error('waitFor timed out'); }; const liveText = () => (document.getElementById('cui-dictate-status') || {}).textContent || '';
		const field = document.getElementById('note'); const btn = document.querySelector('[data-cui-dictate-trigger="note"]');
		const explicitCount = document.querySelectorAll('[data-cui-dictate-trigger="explicit-input"]').length; const tplButtonComp = btn ? btn.getAttribute('data-cui-comp') : ''; let inputFired = 0;
		field.addEventListener('input', () => { inputFired++; }); field.focus(); field.setSelectionRange(5, 5); const states = []; const busies = [];
		const obs = new MutationObserver(() => {states.push(field.getAttribute('data-state')); busies.push(field.getAttribute('aria-busy'));});
		obs.observe(field, { attributes: true, attributeFilter: ['data-state', 'aria-busy'] }); const initialState = field.getAttribute('data-state'); btn.click();
		await waitFor(() => field.getAttribute('data-state') === 'recording'); const recState = field.getAttribute('data-state'); const recPressed = btn.getAttribute('aria-pressed'); await sleep(200); btn.click();
		await waitFor(() => field.getAttribute('data-state') === 'idle' || field.getAttribute('data-state') === 'error'); await waitFor(() => liveText().includes('spoken words')); const okValue = field.value;
		const okLive = liveText(); const liveRole = (document.getElementById('cui-dictate-status') || {}).getAttribute('role') || '';
		const livePolite = (document.getElementById('cui-dictate-status') || {}).getAttribute('aria-live') || ''; obs.disconnect(); const broken = document.getElementById('broken');
		const brokenBtn = document.querySelector('[data-cui-dictate-trigger="broken"]'); brokenBtn.click(); await waitFor(() => broken.getAttribute('data-state') === 'recording'); await sleep(200); brokenBtn.click();
		await waitFor(() => broken.getAttribute('data-state') === 'error'); await waitFor(() => liveText().includes('model failed to load')); const brokenState = broken.getAttribute('data-state');
		const brokenBusy = broken.getAttribute('aria-busy'); const brokenLive = liveText(); const origGUM = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices); navigator.mediaDevices.getUserMedia = async () => {
		const e = new Error('Permission denied'); e.name = 'NotAllowedError'; throw e; }; btn.click(); await waitFor(() => field.getAttribute('data-state') === 'error');
		await waitFor(() => liveText().includes('permission denied')); const deniedState = field.getAttribute('data-state'); const deniedLive = liveText(); navigator.mediaDevices.getUserMedia = async () => {
		const e = new Error('Device not found'); e.name = 'NotFoundError'; throw e; }; btn.click(); await waitFor(() => liveText().includes('No microphone')); const noMicState = field.getAttribute('data-state');
		const noMicLive = liveText(); navigator.mediaDevices.getUserMedia = origGUM; return JSON.stringify({ explicitCount, tplButtonComp, initialState, recState, recPressed,
		states, busies, inputFired, okValue, okLive, liveRole, livePolite, brokenState, brokenBusy, brokenLive, deniedState, deniedLive, noMicState, noMicLive, });
		})().then((r) => { window.__dictateResult = r; }, (e) => { window.__dictateResult = 'ERROR:' + e.message; });`),
		chromedp.Poll[chromedp.Void](`window.__dictateResult !== 'pending'`), chromedptest.EvalInto(`window.__dictateResult`, &raw),
	)
	var got dictateE2EResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("result JSON %q: %v", raw, err)
	}
	assertDictateE2EResult(t, got)
}

type dictateE2EResult struct {
	ExplicitCount int      `json:"explicitCount"`
	TplButtonComp string   `json:"tplButtonComp"`
	InitialState  string   `json:"initialState"`
	RecState      string   `json:"recState"`
	RecPressed    string   `json:"recPressed"`
	States        []string `json:"states"`
	Busies        []string `json:"busies"`
	InputFired    int      `json:"inputFired"`
	OkValue       string   `json:"okValue"`
	OkLive        string   `json:"okLive"`
	LiveRole      string   `json:"liveRole"`
	LivePolite    string   `json:"livePolite"`
	BrokenState   string   `json:"brokenState"`
	BrokenBusy    string   `json:"brokenBusy"`
	BrokenLive    string   `json:"brokenLive"`
	DeniedState   string   `json:"deniedState"`
	DeniedLive    string   `json:"deniedLive"`
	NoMicState    string   `json:"noMicState"`
	NoMicLive     string   `json:"noMicLive"`
}

func assertDictateE2EResult(t *testing.T, got dictateE2EResult) {
	t.Helper()
	fatalIf(t, got.ExplicitCount != 1, "explicit button duplicated: count=%d want 1", got.ExplicitCount)
	fatalIf(t, got.TplButtonComp != "ui-button", "cloned mic button data-cui-comp=%q want ui-button", got.TplButtonComp)
	fatalIf(t, got.InitialState != "idle" || got.RecState != "recording" || got.RecPressed != "true", "states initial=%q rec=%q pressed=%q", got.InitialState, got.RecState, got.RecPressed)
	fatalIf(t, !strings.Contains(strings.Join(got.States, ","), "transcribing") || !strings.Contains(strings.Join(got.Busies, ","), "true"), "missing transcribing/busy states: states=%v busies=%v", got.States, got.Busies)
	fatalIf(t, got.OkValue != "Hello spoken words ok world" || got.InputFired != 1, "value=%q inputFired=%d live=%q states=%v", got.OkValue, got.InputFired, got.OkLive, got.States)
	fatalIf(t, got.LiveRole != "status" || got.LivePolite != "polite" || !strings.Contains(got.OkLive, "spoken words ok"), "live region role=%q polite=%q text=%q", got.LiveRole, got.LivePolite, got.OkLive)
	assertDictateE2EErrors(t, got)
}

func assertDictateE2EErrors(t *testing.T, got dictateE2EResult) {
	t.Helper()
	fatalIf(t, got.BrokenState != "error" || got.BrokenBusy != "false" || !strings.Contains(got.BrokenLive, "model failed to load"), "broken state=%q busy=%q live=%q", got.BrokenState, got.BrokenBusy, got.BrokenLive)
	fatalIf(t, got.DeniedState != "error" || !strings.Contains(got.DeniedLive, "permission denied"), "denied state=%q live=%q", got.DeniedState, got.DeniedLive)
	fatalIf(t, got.NoMicState != "error" || !strings.Contains(got.NoMicLive, "No microphone"), "noMic state=%q live=%q", got.NoMicState, got.NoMicLive)
}

func TestDictateConcurrencyNavigationAndTemplateE2E(t *testing.T) {
	compute.RegisterWorkerWithOptions("dictate-stub", []byte(stubDictateWorkerJS), compute.WorkerOptions{Module: true, Timeout: compute.NoTimeout})
	compute.RegisterFS("dictate-stub-models", dictateStubModelsFS)

	block := []byte(`{"worker":"dictate-stub","model":"demo-model","config":{"modelsBase":"/__gofastr/compute/dictate-stub-models/"}}`)
	dictateTestDataBlock.Store(&block)
	t.Cleanup(func() { dictateTestDataBlock.Store(nil) })
	coreApp := app.NewApp("DictateNavTest")
	coreApp.RegisterScreen(app.NewScreen("/", dictateScreen{body: func() render.HTML { return html.Link(html.LinkConfig{ID: "go-dictate", Href: "/write", Text: "Write"}) }}).WithTitle("Home"), nil)
	coreApp.RegisterScreen(app.NewScreen("/write", dictateScreen{body: func() render.HTML {
		return ui.TextArea(ui.TextAreaConfig{ID: "nav-note", Name: "note", Label: "Note", Dictate: true})
	}}).WithTitle("Write"), nil)
	host := uihost.New(coreApp)
	r := router.New()
	host.Mount(r)
	handler := middleware.SecurityHeaders(middleware.SecurityHeadersConfig{PermissionsPolicy: "geolocation=(), microphone=(self), camera=()"})(r)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.AllocatorOptions(
		chromedp.Flag("use-fake-ui-for-media-stream", true), chromedp.Flag("use-fake-device-for-media-stream", true),
		chromedp.Flag("autoplay-policy", "no-user-gesture-required"),
	))
	var raw string
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.Poll[chromedp.Void](`!!document.getElementById('go-dictate')`),
		chromedp.Evaluate[chromedp.Void](`window.__dictateHomeLoaded = !!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.dictate); document.getElementById('go-dictate').click();`),
		chromedp.Poll[chromedp.Void](`window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules.dictate && !!document.querySelector('[data-cui-dictate-trigger="nav-note"]')`),
		useFakeMicrophone(),
		chromedp.Evaluate[chromedp.Void](`		window.__dictateEdge = 'pending'; (async () => { const sleep = (ms) => new Promise((r) => setTimeout(r, ms)); const waitFor = async (pred, tries = 120, ms = 50) => { for (let i = 0; i < tries; i++) { if (pred()) return;
		await sleep(ms); } if (!pred()) throw new Error('waitFor timed out'); }; const field = document.getElementById('nav-note'); const btn = document.querySelector('[data-cui-dictate-trigger="nav-note"]');
		const spaBtnComp = btn ? btn.getAttribute('data-cui-comp') : ''; const origGUM = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices); const OrigMR = window.MediaRecorder; let gumCalls = 0; let resolveGUM;
		navigator.mediaDevices.getUserMedia = () => { gumCalls++; return new Promise((r) => { resolveGUM = r; }); }; btn.click(); btn.click(); await waitFor(() => gumCalls > 0); await sleep(30); const reentrantCalls = gumCalls;
		let stoppedPending = 0; window.dispatchEvent(new CustomEvent('gofastr:navigate')); resolveGUM({ getTracks: () => [{ stop: () => { stoppedPending++; } }] }); await waitFor(() => stoppedPending > 0);
		const afterPendingNavState = field.getAttribute('data-state'); let stoppedOnMRFail = 0; navigator.mediaDevices.getUserMedia = async () => ({ getTracks: () => [{ stop: () => { stoppedOnMRFail++; } }] });
		window.MediaRecorder = function() { throw new Error('recorder unsupported'); }; btn.click(); await waitFor(() => stoppedOnMRFail > 0 && field.getAttribute('data-state') === 'error');
		const mrFailState = field.getAttribute('data-state'); window.MediaRecorder = OrigMR; navigator.mediaDevices.getUserMedia = origGUM; btn.click(); await waitFor(() => field.getAttribute('data-state') === 'recording');
		const beforeNavState = field.getAttribute('data-state'); window.dispatchEvent(new CustomEvent('gofastr:navigate')); await waitFor(() => field.getAttribute('data-state') === 'idle');
		const afterRecNavState = field.getAttribute('data-state'); const afterRecNavPressed = btn.getAttribute('aria-pressed'); btn.click(); await waitFor(() => field.getAttribute('data-state') === 'recording');
		const freshRecState = field.getAttribute('data-state'); await sleep(200); btn.click(); await waitFor(() => field.getAttribute('data-state') === 'idle' || field.getAttribute('data-state') === 'error');
		const freshVal = field.value; let stoppedOnDetach = 0; navigator.mediaDevices.getUserMedia = async () => { const s = await origGUM({ audio: true }); for (const tr of s.getTracks()) { const origStop = tr.stop.bind(tr);
		tr.stop = () => { stoppedOnDetach++; origStop(); }; } return s; }; const detachWrap = document.createElement('div'); const detachInput = document.createElement('input'); detachInput.setAttribute('data-cui-dictate', '');
		detachWrap.append(detachInput); document.body.append(detachWrap); window.__gofastr._moduleScanners.dictate(detachWrap); window.__gofastr._moduleScanners.dictate(detachWrap);
		const idlessAutoCount = detachWrap.querySelectorAll('[data-cui-dictate-auto]').length; detachWrap.querySelector('[data-cui-dictate-auto]').click();
		await waitFor(() => detachInput.getAttribute('data-state') === 'recording'); if (stoppedOnDetach !== 0) stoppedOnDetach = -100; detachWrap.remove(); await waitFor(() => stoppedOnDetach > 0); let rebindCalls = 0;
		navigator.mediaDevices.getUserMedia = async () => { rebindCalls++; return { getTracks: () => [{ stop: () => {} }] }; }; const expWrap = document.createElement('div'); const expBtn = document.createElement('button');
		expBtn.type = 'button'; expBtn.setAttribute('data-cui-dictate-trigger', 'rebind-field'); const expA = document.createElement('input'); expA.id = 'rebind-field'; expA.setAttribute('data-cui-dictate', '');
		expWrap.append(expA, expBtn); document.body.append(expWrap); window.__gofastr._moduleScanners.dictate(expWrap); expA.remove(); const expB = document.createElement('input'); expB.id = 'rebind-field';
		expB.setAttribute('data-cui-dictate', ''); expWrap.prepend(expB); window.__gofastr._moduleScanners.dictate(expWrap); expBtn.click(); await waitFor(() => rebindCalls > 0); await sleep(30);
		window.dispatchEvent(new CustomEvent('gofastr:navigate')); expWrap.remove(); const spyStream = async (counter) => { const s = await origGUM({ audio: true }); for (const tr of s.getTracks()) {
		const origStop = tr.stop.bind(tr); tr.stop = () => { counter.n++; origStop(); }; } return s; }; const lockFS = document.createElement('fieldset'); lockFS.disabled = true;
		const lockInput = document.createElement('input'); lockInput.setAttribute('data-cui-dictate', ''); lockFS.append(lockInput); document.body.append(lockFS); window.__gofastr._moduleScanners.dictate(lockFS);
		const lockBtn = lockFS.querySelector('[data-cui-dictate-auto]'); lockFS.disabled = false; if (lockBtn.disabled) throw new Error('auto button retained inherited fieldset disabled'); const roStop = { n: 0 };
		navigator.mediaDevices.getUserMedia = () => spyStream(roStop); lockBtn.click(); await waitFor(() => lockInput.getAttribute('data-state') === 'recording'); lockInput.readOnly = true;
		await waitFor(() => roStop.n > 0 && lockInput.getAttribute('data-state') === 'idle'); await sleep(40); if (((document.getElementById('cui-dictate-status') || {}).textContent || '') !== '') {
		throw new Error('aborted recording still announced status'); } const roLocked = roStop.n > 0 && lockBtn.disabled && lockInput.getAttribute('data-state') === 'idle'; lockInput.readOnly = false;
		await waitFor(() => !lockBtn.disabled); const maxInput = document.createElement('input'); maxInput.maxLength = 5; window.__gofastr._dictateUI.insertText(maxInput, 'spoken words');
		if (maxInput.value !== 'spoke') throw new Error('maxLength not enforced: ' + maxInput.value); const fsStop = { n: 0 }; navigator.mediaDevices.getUserMedia = () => spyStream(fsStop); lockBtn.click();
		await waitFor(() => lockInput.getAttribute('data-state') === 'recording'); lockFS.disabled = true; await waitFor(() => fsStop.n > 0 && lockInput.getAttribute('data-state') === 'idle');
		const fsLocked = fsStop.n > 0 && lockInput.getAttribute('data-state') === 'idle'; lockFS.disabled = false; let pendLockStopped = 0; let resolvePendLock;
		navigator.mediaDevices.getUserMedia = () => new Promise((r) => { resolvePendLock = r; }); lockBtn.click(); await waitFor(() => !!resolvePendLock); lockInput.disabled = true;
		resolvePendLock({ getTracks: () => [{ stop: () => { pendLockStopped++; } }] }); await waitFor(() => pendLockStopped > 0 && lockInput.getAttribute('data-state') === 'idle');
		const pendingLocked = pendLockStopped === 1 && lockInput.getAttribute('data-state') === 'idle'; lockFS.remove(); const trigStop = { n: 0 }; navigator.mediaDevices.getUserMedia = () => spyStream(trigStop);
		const trigWrap = document.createElement('div'); const trigField = document.createElement('input'); trigField.id = 'swap-trig-field'; trigField.setAttribute('data-cui-dictate', '');
		const trigBtn1 = document.createElement('button'); trigBtn1.type = 'button'; trigBtn1.setAttribute('data-cui-dictate-trigger', 'swap-trig-field'); trigWrap.append(trigField, trigBtn1); document.body.append(trigWrap);
		window.__gofastr._moduleScanners.dictate(trigWrap); trigBtn1.remove(); const trigBtn2 = document.createElement('button'); trigBtn2.type = 'button'; trigBtn2.setAttribute('data-cui-dictate-trigger', 'swap-trig-field');
		trigWrap.append(trigBtn2); window.__gofastr._moduleScanners.dictate(trigBtn2); trigBtn2.click(); await waitFor(() => trigField.getAttribute('data-state') === 'recording');
		const triggerSwapIdleWorked = trigField.getAttribute('data-state') === 'recording'; trigBtn2.remove(); await waitFor(() => trigStop.n > 0 && trigField.getAttribute('data-state') === 'idle');
		const trigBtn3 = document.createElement('button'); trigBtn3.type = 'button'; trigBtn3.setAttribute('data-cui-dictate-trigger', 'swap-trig-field'); trigWrap.append(trigBtn3);
		window.__gofastr._moduleScanners.dictate(trigBtn3); trigBtn3.click(); await waitFor(() => trigField.getAttribute('data-state') === 'recording');
		const triggerSwapActiveWorked = trigStop.n > 0 && trigField.getAttribute('data-state') === 'recording'; window.dispatchEvent(new CustomEvent('gofastr:navigate')); trigWrap.remove();
		const ownWrap = document.createElement('div'); const fieldA = document.createElement('input'); fieldA.id = 'own-a'; fieldA.setAttribute('data-cui-dictate', ''); ownWrap.append(fieldA); document.body.append(ownWrap);
		window.__gofastr._moduleScanners.dictate(ownWrap); const btnA = fieldA.nextElementSibling; const fieldB = document.createElement('input'); fieldB.id = 'own-b'; fieldB.setAttribute('data-cui-dictate', '');
		fieldA.insertAdjacentElement('afterend', fieldB); window.__gofastr._moduleScanners.dictate(ownWrap); const btnB = fieldB.nextElementSibling;
		if (!btnA || !btnB || btnA === btnB || btnA.getAttribute('data-cui-dictate-trigger') !== 'own-a' || btnB.getAttribute('data-cui-dictate-trigger') !== 'own-b') { throw new Error('auto button ownership violated'); }
		fieldA.remove(); fieldA.disabled = true; await sleep(20); ownWrap.prepend(fieldA); window.__gofastr._moduleScanners.dictate(ownWrap); fieldA.disabled = false; await waitFor(() => !btnA.disabled); fieldA.disabled = true;
		await waitFor(() => btnA.disabled); ownWrap.remove(); const custWrap = document.createElement('div'); const custField = document.createElement('input'); custField.id = 'cust-none';
		custField.setAttribute('data-cui-dictate', ''); custField.setAttribute('data-cui-dictate-status', 'none'); const custBtn = document.createElement('button'); custBtn.type = 'button';
		custBtn.setAttribute('data-cui-dictate-trigger', 'cust-none'); const slotHost = document.createElement('div'); slotHost.id = 'cust-slot-host'; const slotField = document.createElement('input');
		slotField.id = 'cust-slot'; slotField.setAttribute('data-cui-dictate', ''); slotField.setAttribute('data-cui-dictate-status', 'cust-slot-host'); custWrap.append(custField, custBtn, slotHost, slotField);
		document.body.append(custWrap); window.__gofastr._moduleScanners.dictate(custWrap); const evStates = []; let sawTrigger = false; let sawProgressProp = ''; let intercepted = '';
		custField.addEventListener('gofastr:dictate', (e) => { evStates.push(e.detail.state); if (e.detail.trigger === custBtn) sawTrigger = true;
		if (e.detail.state === 'loading') sawProgressProp = custField.style.getPropertyValue('--fui-dictate-progress'); if (e.detail.text) { e.preventDefault(); intercepted = '[custom] ' + e.detail.text; } });
		navigator.mediaDevices.getUserMedia = origGUM; custBtn.click(); await waitFor(() => custField.getAttribute('data-state') === 'recording');
		if (custWrap.querySelector('.fui-dictate-status')) throw new Error('status pill created despite status=none'); await sleep(200); custBtn.click();
		await waitFor(() => custField.getAttribute('data-state') === 'idle' && intercepted !== ''); await sleep(40);
		const preventSkippedAnnounce = !((document.getElementById('cui-dictate-status') || {}).textContent || '').includes('Dictated:'); const customOptOutWorked = !custWrap.querySelector('.fui-dictate-status') &&
		custField.value === '' &&
		intercepted === '[custom] spoken words ok' &&
		preventSkippedAnnounce &&
		sawTrigger &&
		sawProgressProp === '50%' &&
		evStates.includes('recording') &&
		evStates.includes('loading'); const slotBtn = slotField.nextElementSibling; const slotField2 = document.createElement('input'); slotField2.id = 'cust-slot-2'; slotField2.setAttribute('data-cui-dictate', '');
		slotField2.setAttribute('data-cui-dictate-status', 'cust-slot-host'); const missingSlotField = document.createElement('input'); missingSlotField.id = 'cust-slot-missing';
		missingSlotField.setAttribute('data-cui-dictate', ''); missingSlotField.setAttribute('data-cui-dictate-status', 'does-not-exist'); custWrap.append(slotField2, missingSlotField);
		window.__gofastr._moduleScanners.dictate(custWrap); const slotBtn2 = slotField2.nextElementSibling; const missingBtn = missingSlotField.nextElementSibling;
		navigator.mediaDevices.getUserMedia = () => Promise.reject(Object.assign(new Error('denied'), { name: 'NotAllowedError' })); slotBtn.click(); await waitFor(() => slotField.getAttribute('data-state') === 'error');
		navigator.mediaDevices.getUserMedia = origGUM; slotBtn2.click(); await waitFor(() => slotField2.getAttribute('data-state') === 'recording');
		const visibleInSlot = [...slotHost.querySelectorAll('.fui-dictate-status')].filter((n) => !n.hidden).length;
		navigator.mediaDevices.getUserMedia = () => Promise.reject(Object.assign(new Error('denied'), { name: 'NotAllowedError' })); slotBtn.click(); await waitFor(() => slotField.getAttribute('data-state') === 'error');
		slotField.remove(); slotBtn.remove(); window.dispatchEvent(new CustomEvent('gofastr:navigate')); const detachedErrCleaned = !slotHost.querySelector('.fui-dictate-status[data-state="error"]');
		navigator.mediaDevices.getUserMedia = origGUM; missingBtn.click(); await waitFor(() => missingSlotField.getAttribute('data-state') === 'recording');
		const missingSlotClean = !missingBtn.nextElementSibling || !missingBtn.nextElementSibling.classList.contains('fui-dictate-status'); const customSlotWorked = visibleInSlot === 1 && detachedErrCleaned && missingSlotClean;
		const spaWrap = document.createElement('div'); const spaField = document.createElement('input'); spaField.id = 'spa-cached-field'; spaField.setAttribute('data-cui-dictate', '');
		const spaBtn = document.createElement('button'); spaBtn.type = 'button'; spaBtn.setAttribute('data-cui-dictate-trigger', 'spa-cached-field'); const stalePill = document.createElement('span');
		stalePill.className = 'fui-dictate-status'; stalePill.setAttribute('data-state', 'recording'); spaWrap.append(spaField, spaBtn, stalePill); document.body.append(spaWrap);
		window.__gofastr._moduleScanners.dictate(spaWrap); const cachedPillCleaned = !stalePill.isConnected; const reWrap = document.createElement('div'); const reA = document.createElement('input'); reA.id = 're-a';
		reA.setAttribute('data-cui-dictate', ''); const reB = document.createElement('input'); reB.id = 're-b'; reB.setAttribute('data-cui-dictate', ''); reWrap.append(reA, reB); document.body.append(reWrap);
		window.__gofastr._moduleScanners.dictate(reWrap); const reBtnA = reA.nextElementSibling; const reBtnB = reB.nextElementSibling;
		reA.addEventListener('gofastr:dictate', (e) => {if (e.detail.state === 'recording' && e.detail.level === 0) reBtnB.click();}, {once: true}); reBtnA.click();
		await waitFor(() => reB.getAttribute('data-state') === 'recording'); const reAPill = reBtnA.nextElementSibling;
		const reentrantClean = reA.getAttribute('data-state') === 'idle' && (!reAPill || !reAPill.classList.contains('fui-dictate-status') || reAPill.hidden); let levelAborted = false; let readsAfterStop = 0;
		const origGetByte = AnalyserNode.prototype.getByteTimeDomainData; AnalyserNode.prototype.getByteTimeDomainData = function(arr) { if (levelAborted) readsAfterStop++; return origGetByte.call(this, arr); };
		reB.addEventListener('gofastr:dictate', (e) => { if (e.detail.state === 'recording' && typeof e.detail.level === 'number' && !levelAborted) { levelAborted = true;
		window.dispatchEvent(new CustomEvent('gofastr:navigate')); } }); await waitFor(() => levelAborted && reB.getAttribute('data-state') === 'idle'); await sleep(100);
		AnalyserNode.prototype.getByteTimeDomainData = origGetByte; let syncRestarted = false;
		reA.addEventListener('gofastr:dictate', (e) => {if (e.detail.state === 'idle' && e.detail.text && !syncRestarted) {syncRestarted = true; reBtnA.click();}}); reBtnA.click();
		await waitFor(() => reA.getAttribute('data-state') === 'recording'); await sleep(200); reBtnA.click(); await waitFor(() => syncRestarted && reA.getAttribute('data-state') === 'recording');
		const levelStopClean = readsAfterStop === 0 && reA.value === 'spoken words ok'; window.dispatchEvent(new CustomEvent('gofastr:navigate')); custWrap.remove(); spaWrap.remove(); reWrap.remove();
		navigator.mediaDevices.getUserMedia = origGUM; return JSON.stringify({ homeLoaded: window.__dictateHomeLoaded, spaBtnComp, reentrantCalls, stoppedPending, afterPendingNavState,
		stoppedOnMRFail, mrFailState, beforeNavState, afterRecNavState, afterRecNavPressed, freshRecState, freshVal, stoppedOnDetach, idlessAutoCount, rebindCalls,
		roLocked, fsLocked, pendingLocked, triggerSwapIdleWorked, triggerSwapActiveWorked, customOptOutWorked, customSlotWorked, cachedPillCleaned, reentrantClean, levelStopClean, });
		})().then((r) => { window.__dictateEdge = r; }, (e) => { window.__dictateEdge = 'ERROR:' + e.message; });`),
		chromedp.Poll[chromedp.Void](`window.__dictateEdge !== 'pending'`), chromedptest.EvalInto(`window.__dictateEdge`, &raw),
	)
	var got dictateEdgeResult
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("edge JSON %q: %v", raw, err)
	}
	assertDictateEdgeResult(t, got)
}

type dictateEdgeResult struct {
	HomeLoaded              bool   `json:"homeLoaded"`
	SpaBtnComp              string `json:"spaBtnComp"`
	ReentrantCalls          int    `json:"reentrantCalls"`
	StoppedPending          int    `json:"stoppedPending"`
	AfterPendingNavState    string `json:"afterPendingNavState"`
	StoppedOnMRFail         int    `json:"stoppedOnMRFail"`
	MRFailState             string `json:"mrFailState"`
	BeforeNavState          string `json:"beforeNavState"`
	AfterRecNavState        string `json:"afterRecNavState"`
	AfterRecNavPressed      string `json:"afterRecNavPressed"`
	FreshRecState           string `json:"freshRecState"`
	FreshVal                string `json:"freshVal"`
	StoppedOnDetach         int    `json:"stoppedOnDetach"`
	IDLessAutoCount         int    `json:"idlessAutoCount"`
	RebindCalls             int    `json:"rebindCalls"`
	RoLocked                bool   `json:"roLocked"`
	FsLocked                bool   `json:"fsLocked"`
	PendingLocked           bool   `json:"pendingLocked"`
	TriggerSwapIdleWorked   bool   `json:"triggerSwapIdleWorked"`
	TriggerSwapActiveWorked bool   `json:"triggerSwapActiveWorked"`
	CustomOptOutWorked      bool   `json:"customOptOutWorked"`
	CustomSlotWorked        bool   `json:"customSlotWorked"`
	CachedPillCleaned       bool   `json:"cachedPillCleaned"`
	ReentrantClean          bool   `json:"reentrantClean"`
	LevelStopClean          bool   `json:"levelStopClean"`
}

func assertDictateEdgeResult(t *testing.T, got dictateEdgeResult) {
	t.Helper()
	fatalIf(t, got.HomeLoaded || got.SpaBtnComp != "ui-button", "SPA template check failed: homeLoaded=%v spaBtnComp=%q", got.HomeLoaded, got.SpaBtnComp)
	fatalIf(t, got.ReentrantCalls != 1 || got.StoppedPending != 1 || got.AfterPendingNavState != "idle", "reentrant/pending-nav failed: %+v", got)
	fatalIf(t, got.StoppedOnMRFail != 1 || got.MRFailState != "error", "MediaRecorder failure cleanup failed: %+v", got)
	fatalIf(t, got.BeforeNavState != "recording" || got.AfterRecNavState != "idle" || got.AfterRecNavPressed != "false", "recording nav reset failed: %+v", got)
	fatalIf(t, got.FreshRecState != "recording" || got.FreshVal != "spoken words ok", "fresh capture after nav failed: %+v", got)
	fatalIf(t, got.StoppedOnDetach != 1 || got.IDLessAutoCount != 1 || got.RebindCalls != 1, "detach/idless/rebind failed: %+v", got)
	assertDictateLockAndTriggerSwap(t, got)
}

func assertDictateLockAndTriggerSwap(t *testing.T, got dictateEdgeResult) {
	t.Helper()
	fatalIf(t, !got.RoLocked || !got.FsLocked || !got.PendingLocked, "lock abort failed: ro=%v fs=%v pending=%v", got.RoLocked, got.FsLocked, got.PendingLocked)
	fatalIf(t, !got.TriggerSwapIdleWorked || !got.TriggerSwapActiveWorked, "trigger swap failed: idle=%v active=%v", got.TriggerSwapIdleWorked, got.TriggerSwapActiveWorked)
	fatalIf(t, !got.CustomOptOutWorked || !got.CustomSlotWorked, "custom status/event hook failed: optOut=%v slot=%v", got.CustomOptOutWorked, got.CustomSlotWorked)
	assertDictateLifecycleGuards(t, got)
}

func assertDictateLifecycleGuards(t *testing.T, got dictateEdgeResult) {
	t.Helper()
	fatalIf(t, !got.CachedPillCleaned || !got.ReentrantClean || !got.LevelStopClean, "lifecycle guards failed: cached=%v reentrant=%v levelStop=%v", got.CachedPillCleaned, got.ReentrantClean, got.LevelStopClean)
}

func TestFileFieldsStyleALiveRefusal(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	body := `<form id="f">` + string(ui.FileDropzone(ui.FileDropzoneConfig{Name: "drop", Label: "Files", MaxSizeMB: 1, ShowPreview: true})) +
		string(ui.FileUpload(ui.FileUploadConfig{Name: "upload", ID: "upload", Label: "File", MaxSizeMB: 1})) + `</form><span id="danger" style="color: var(--color-danger)"></span>`
	srv := themeTestPageWithHead(t, "<style>"+th.CSSCustomProperties()+"\n"+css.String()+"</style>", body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(800, 600))
	var got string
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`['drop', 'upload'].map((id) => {
		const p = document.createElement('p');
		p.setAttribute('data-hui-field-error', 'live');
		p.textContent = 'Too large';
		document.getElementById(id).closest('[data-hui-field]').append(p);
		const cs = getComputedStyle(p);
		return [cs.color === getComputedStyle(document.getElementById('danger')).color, cs.fontSize, cs.marginTop].join(' ');
	}).join(', ')`, &got))
	if want := "true 14px 0px, true 14px 0px"; got != want {
		t.Errorf("[danger, size, margin] of the dropzone's and the upload's error: %s, want %s", got, want)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.filedropzone`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Evaluate[chromedp.Void](`{ const dt = new DataTransfer(), input = document.getElementById('drop'); dt.items.add(new File(['x'], 'a.png', {type: 'image/png'})); input.files = dt.files; input.dispatchEvent(new Event('change', {bubbles: true})); }`),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('.fui-drop__preview').length === 1`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('f').reset()`),
		chromedp.Poll[chromedp.Void](`document.querySelectorAll('.fui-drop__preview').length === 0`, chromedp.WithPollingTimeout(5*time.Second)))
}

func TestFilterToolbarScopesControlIDs(t *testing.T) {
	chromedptest.Parallel(t)
	for _, mode := range []string{"inline", "dropdown", "request scope"} {
		t.Run(mode, func(t *testing.T) { filterToolbarScopesControlIDs(t, mode) })
	}
}

func filterToolbarScopesControlIDs(t *testing.T, mode string) {
	toolbars := filterToolbarsFor(mode)
	server := themeTestPageWithHead(t, "", string(render.Join(toolbars...)))
	browser := moduleTestCtxURL(t, server.URL)
	duplicates := evalInto[[]string](t, browser, `(() => { const seen = new Set(); return [...document.querySelectorAll('[id]')].map(node => node.id).filter(id => seen.has(id) || !seen.add(id)); })()`)
	fatalIf(t, len(duplicates) > 0, "toolbar controls share IDs: %q", duplicates)
	var labelFocus, submitted bool
	chromedptest.MustDo(t, browser, chromedptest.EvalInto(`(() => { const form = document.querySelectorAll('form')[1]; const input = form.querySelector('input[type="search"]'); form.querySelector('label[for="' + input.id + '"]').click(); return document.activeElement === input; })()`, &labelFocus), chromedptest.EvalInto(`(() => { const data = new FormData(document.querySelectorAll('form')[1]); return data.get('q') === 'client' && data.get('status') === 'open' && data.get('plan') === 'pro' && data.get('sort') === 'newest'; })()`, &submitted), chromedp.Evaluate[chromedp.Void](`document.activeElement.blur()`), chromedp.KeyEvent("/"))
	fatalIf(t, !labelFocus || !submitted, "second search label focuses own input: %v; unchanged native form names: %v", labelFocus, submitted)
	mustPollJS(t, browser, `document.activeElement === document.querySelectorAll('form')[1].querySelector('input[type="search"]')`, "second toolbar's shortcut targets another search input")
}

func filterToolbarsFor(mode string) []render.HTML {
	ctx := context.Background()
	if mode == "request scope" {
		ctx = render.WithIDScope(ctx)
	}
	var toolbars []render.HTML
	for index, id := range []string{"primary-filters", "secondary-filters"} {
		shortcut := ""
		if index == 1 {
			shortcut = "/"
		}
		if mode == "request scope" {
			id = ""
		}
		toolbars = append(toolbars, ui.FilterToolbar(ui.FilterToolbarConfig{
			Ctx: ctx, ID: id, Action: "/records", Dropdown: mode == "dropdown",
			Search: &ui.FilterSearch{Name: "q", Value: "client", Shortcut: shortcut},
			Facets: []ui.Facet{
				{Name: "status", Label: "Status", Kind: ui.FacetPills, Value: "open", Options: []ui.FacetOption{{Label: "Open", Value: "open"}, {Label: "Closed", Value: "closed"}}},
				{Name: "plan", Label: "Plan", Value: "pro", Options: []ui.FacetOption{{Label: "Pro", Value: "pro"}}},
			},
			Sort: []ui.SortOption{{Label: "Newest", Value: "newest"}}, SortValue: "newest",
		}))
	}
	return toolbars
}

const offlineForms = `<main><h1>Page</h1><a id="away" href="/other">Other</a>
<form id="plain" method="post" action="/save" data-cui-spa><input id="words" name="words"><button id="send">Send</button></form>
<form id="asks" method="post" action="/save" data-cui-spa data-cui-confirm="Approve it?"><button id="approve">Approve</button></form>
<form id="kept" method="post" action="/save" data-cui-spa data-hui-leave-guard><input id="draft" name="draft"><button>Save</button></form></main>`

func TestFormsAnswerOffline(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	site := app.NewApp("Offline forms")
	site.RegisterScreen(app.NewScreen("/", app.NewStaticComponent(render.HTML(offlineForms))), nil)
	site.RegisterScreen(app.NewScreen("/other", app.NewStaticComponent(render.HTML(`<main><h1>Other</h1></main>`))), nil)
	host := uihost.New(site)
	fw := framework.NewApp()
	fw.Use(host.RouteMatchMiddleware())
	fw.Mount(host)
	mustNoErr(t, fw.InitPlugins())
	host.ValidateBoot()
	srv := httptest.NewServer(fw.Router())
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	poll := func(what, js string) {
		t.Helper()
		if err := chromedptest.Poll(ctx, js, 15*time.Second); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	run := func(js string) { t.Helper(); chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](js)) }
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("main")))
	poll("the scripts forms need", `['rpc', 'confirm', 'headless-leaveguard'].every((m) => window.__gofastr?.loadedModules?.[m])`)
	chromedptest.MustDo(t, ctx, chromedptest.Send(network.Enable, network.EnableParams{}), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		_, err := chromedp.Call(ctx, network.EmulateNetworkConditionsByRule, network.EmulateNetworkConditionsByRuleParams{MatchedNetworkConditions: []*network.Conditions{{URLPattern: "", Offline: true}}})
		return err
	}))
	run(`Object.defineProperty(navigator, 'onLine', { configurable: true, get: () => false })`)
	const said = `[...document.querySelectorAll('[data-cui-toast-stack] [data-hui-toast-id]')].some((n) => n.textContent.includes('You are offline, so nothing was sent.'))`
	run(`document.getElementById('words').value = 'mine'; document.getElementById('send').click()`)
	poll("the send says it did not go", said)
	const dialog = `document.querySelector('dialog[open]')`
	const says = `(document.querySelector('dialog[open]')?.textContent || '')`
	run(`document.querySelectorAll('[data-hui-toast-dismiss]').forEach((b) => b.click()); document.getElementById('approve').click()`)
	poll("the approval is asked about", says+`.includes('Approve it?')`)
	poll("the first message is gone", `!`+said)
	run(dialog + `.querySelector('[data-cui-confirm-part="accept"]').click()`)
	poll("the approval says it did not go", said)
	run(`const d = document.getElementById('draft'); d.value = 'half'; d.dispatchEvent(new Event('input', { bubbles: true })); document.getElementById('away').click()`)
	poll("leaving an edit is asked about", says+`.includes('You have unsaved changes.')`)
	state := evalStr(t, ctx, `[location.pathname, document.getElementById('words').value, document.getElementById('draft').value].join()`)
	failIf(t, !strings.HasSuffix(state, "/,mine,half"), "path and words = %q; the page and what was typed must stay", state)
}

func TestFieldInstancesKeepOwnLabels(t *testing.T) {
	chromedptest.Parallel(t)
	fields := map[string]func(context.Context) render.HTML{
		"text": func(ctx context.Context) render.HTML {
			return ui.TextField(ui.TextFieldConfig{Ctx: ctx, Name: "shared", Label: "Text", Help: "Hint", Error: "Error"})
		},
		"number": func(ctx context.Context) render.HTML {
			return ui.NumberField(ui.NumberFieldConfig{Ctx: ctx, Name: "shared", Label: "Number", Help: "Hint", Error: "Error"})
		},
		"date": func(ctx context.Context) render.HTML {
			return ui.DateField(ui.DateFieldConfig{Ctx: ctx, Name: "shared", Label: "Date", Help: "Hint", Error: "Error"})
		},
		"datetime": func(ctx context.Context) render.HTML {
			return ui.DateTimeField(ui.DateTimeFieldConfig{Ctx: ctx, Name: "shared", Label: "Time", Help: "Hint", Error: "Error"})
		},
		"select": func(ctx context.Context) render.HTML {
			return ui.Select(ui.SelectConfig{Ctx: ctx, Name: "shared", Label: "Select", Help: "Hint", Error: "Error", Options: []ui.SelectOption{{Value: "one", Text: "One"}}})
		},
	}
	for name, field := range fields {
		t.Run(name, func(t *testing.T) {
			ctx := render.WithIDScope(context.Background())
			body := `<section id="first">` + string(field(ctx)) + `</section><section id="second">` + string(field(ctx)) + `</section>`
			server := menuTriggerAxeServer(t, body)
			browser := axetest.NewBrowser(t)
			page, cancel := axetest.NewTab(t, browser)
			defer cancel()
			var valid bool
			chromedptest.MustDo(t, page, chromedp.Navigate(server.URL+"/"), chromedptest.EvalInto(`		(() => { const section = document.getElementById('second'); const control = section.querySelector('input,select'); section.querySelector('label').click();
		const ids = [...document.querySelectorAll('[id]')].map(node => node.id); return document.activeElement === control && new Set(ids).size === ids.length &&
		control.getAttribute('aria-describedby').split(' ').every(id => section.contains(document.getElementById(id))); })()`, &valid))
			fatalIf(t, !valid, "second field shares a label or description target with the first")
		})
	}
}

func TestFormRepeatersHaveScopedIDs(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := render.WithIDScope(context.Background())
	config := ui.FormRepeaterConfig{Name: "rows", Ctx: ctx}
	server := menuTriggerAxeServer(t, string(ui.FormRepeater(config))+string(ui.FormRepeater(config)))
	browser := axetest.NewBrowser(t)
	page, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var unique bool
	chromedptest.MustDo(t, page, chromedp.Navigate(server.URL+"/"), chromedptest.EvalInto(`(() => { const ids = [...document.querySelectorAll('[id]')].map(node => node.id); return new Set(ids).size === ids.length; })()`, &unique))
	fatalIf(t, !unique, "same-named repeaters share DOM ids")
}

func TestFieldIDFamiliesStayReserved(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := render.WithIDScope(context.Background())
	body := ui.TextField(ui.TextFieldConfig{Ctx: ctx, ID: "shared", Name: "first", Label: "First", Help: "Hint", Error: "Error"}) +
		ui.NumberField(ui.NumberFieldConfig{Ctx: ctx, Name: "shared", Label: "Second", Help: "Hint", Error: "Error"}) +
		ui.Select(ui.SelectConfig{Ctx: ctx, Name: "shared-hint", Label: "Select", Options: []ui.SelectOption{{Value: "one", Text: "One"}}}) +
		ui.FormRepeater(ui.FormRepeaterConfig{Ctx: ctx, ID: "rows", Name: "first_rows"}) +
		ui.FormRepeater(ui.FormRepeaterConfig{Ctx: ctx, Name: "rows"})
	server := menuTriggerAxeServer(t, string(body))
	browser := axetest.NewBrowser(t)
	page, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var valid bool
	chromedptest.MustDo(t, page, chromedp.Navigate(server.URL+"/"), chromedptest.EvalInto(`		(() => { const ids = [...document.querySelectorAll('[id]')].map(node => node.id); return new Set(ids).size === ids.length && document.querySelector('input[name="first"]').id === 'shared' &&
		document.querySelector('[data-hui-repeater]').id === 'rows'; })()`, &valid))
	fatalIf(t, !valid, "explicit control IDs or their description families were reused")
}

const clipboardOK = `Object.defineProperty(navigator, 'clipboard', {configurable: true, value: {writeText: () => Promise.resolve()}})`

func TestCopyButtonToastOnCopyShowsAToast(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<pre id="snippet">go get gofastr</pre>` +
		string(ui.CopyButton(ui.CopyButtonConfig{Target: "snippet", ToastOnCopy: true, ToastTitle: "Copied it"})) +
		string(preset.ToastSlotHTML(context.Background(), "toasts"))
	ctx := moduleTestCtx(t, body)
	mustPollJS(t, ctx, moduleLoaded("headless-copy"), "the copy marker never loaded headless-copy")
	mustExecJS(t, ctx, clipboardOK+`; document.querySelector('[data-hui-copy] button').click()`)
	if !pollJS(ctx, `(function(){var t=document.querySelector('[data-cui-toast-stack] [data-hui-toast-id] [data-hui-toast-title]');`+
		`return !!t && t.textContent==='Copied it';})()`) {
		t.Fatalf("no toast after a ToastOnCopy click; the stack holds:\n%s",
			evalString(ctx, `(document.querySelector('[data-cui-toast-stack]')||{}).innerHTML||''`))
	}
}

func TestMenuCopyRowShowsAToast(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<span id="row-url">/notes/n1</span>` +
		string(ui.Menu(ui.MenuConfig{Label: "Row", Items: []ui.MenuItem{{Label: "Copy link", Copy: &ui.MenuCopy{Target: "row-url", Toast: "Link copied"}}}})) +
		string(preset.ToastSlotHTML(context.Background(), "toasts"))
	ctx := moduleTestCtx(t, body)
	mustPollJS(t, ctx, moduleLoaded("headless-copy"), "the copy row never loaded headless-copy")
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-cui-comp="ui-menu"] > summary').click()`),
		chromedp.Evaluate[chromedp.Void](clipboardOK+`; document.querySelector('[data-hui-copy]').click()`),
	)
	if !pollJS(ctx, `(function(){var t=document.querySelector('[data-cui-toast-stack] [data-hui-toast-id] [data-hui-toast-title]');`+
		`return !!t && t.textContent==='Link copied';})()`) {
		t.Fatalf("no toast after a copy row click; the stack holds:\n%s", evalString(ctx, `(document.querySelector('[data-cui-toast-stack]')||{}).innerHTML||''`))
	}
}

func colorSchemeScript(t *testing.T) string {
	t.Helper()
	js, err := runtime.ColorSchemeJS()
	mustNoErr(t, err)
	return "<script>" + js + "</script>"
}

const schemeState = `document.documentElement.getAttribute('data-color-scheme')+'|'+` +
	`(document.querySelector('meta[name="color-scheme"]')||{content:'<none>'}).content`

func TestThemeChoiceSetsSchemeAndMeta(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, colorSchemeScript(t)+string(ui.ThemeToggle(ui.ThemeToggleConfig{ID: "tt", Variant: ui.ThemeTogglePill})), prefersScheme("light"))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the theme toggle never loaded headless-navigation")
	if got := evalString(ctx, schemeState); got != "light|light dark" {
		t.Fatalf("on a light OS the page booted as %q, want \"light|light dark\"", got)
	}
	click := func(opt string) {
		mustExecJS(t, ctx, `document.querySelector('[data-hui-theme-option="`+opt+`"]').click()`)
	}
	click("dark")
	mustEq(t, evalString(ctx, schemeState), "dark|dark")
	click("auto")
	mustEq(t, evalString(ctx, schemeState), "light|light dark")
}

func TestThemeAutoWithoutBootstrapResolves(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, string(ui.ThemeToggle(ui.ThemeToggleConfig{ID: "tt", Variant: ui.ThemeTogglePill})), prefersScheme("light"))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the theme toggle never loaded headless-navigation")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-theme-option="dark"]').click();`+
		`document.querySelector('[data-hui-theme-option="auto"]').click()`))
	mustEq(t, evalString(ctx, `document.documentElement.getAttribute('data-color-scheme')`), "light")
}

func TestThemeCycleFirstClickChangesScheme(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, colorSchemeScript(t)+string(ui.ThemeToggle(ui.ThemeToggleConfig{ID: "tt", Variant: ui.ThemeToggleIcon})), prefersScheme("dark"))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the theme toggle never loaded headless-navigation")
	if got := evalString(ctx, schemeState); got != "dark|light dark" {
		t.Fatalf("on a dark OS the page booted as %q, want \"dark|light dark\"", got)
	}
	seen := []string{}
	for range 3 {
		mustExecJS(t, ctx, `document.getElementById('tt').click()`)
		seen = append(seen, evalString(ctx, schemeState))
	}
	prev := "dark|light dark"
	for i, s := range seen {
		fatalIf(t, s == prev, "click %d left the page at %q (states after each click: %v)", i+1, s, seen)
		prev = s
	}
}

func TestThemeCycleStoresNoChoiceTheOSShows(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, colorSchemeScript(t)+string(ui.ThemeToggle(ui.ThemeToggleConfig{ID: "tt", Variant: ui.ThemeToggleIcon})), prefersScheme("light"))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the theme toggle never loaded headless-navigation")
	stored := `String(localStorage.getItem('gofastr.colorScheme'))`
	click := func() {
		mustExecJS(t, ctx, `document.getElementById('tt').click()`)
	}
	click()
	if got := evalString(ctx, schemeState) + "|" + evalString(ctx, stored); got != "dark|dark|dark" {
		t.Fatalf("first click on a light OS: scheme|meta|stored = %q, want \"dark|dark|dark\"", got)
	}
	click()
	mustEq(t, evalString(ctx, schemeState)+"|"+evalString(ctx, stored), "light|light dark|null")
}

func TestIslandComboboxAnnouncesResults(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.Combobox(ui.ComboboxConfig{ID: "q", Name: "q", Label: "Search",
		Island: &headless.Island{Endpoint: "/__test/search", Signal: "search"}, NoScriptAction: "/search", DebounceMs: 50}))
	ctx := moduleTestCtxMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/__test/search", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if strings.Contains(string(b), "zz") {
				return
			}
			fmt.Fprint(w, `<li role="option" id="q-o1">Alpha</li><li role="option" id="q-o2">Alps</li>`)
		})
	})
	mustPollJS(t, ctx, moduleLoaded("headless-combobox"), "the combobox marker never loaded headless-combobox")
	const status = `document.querySelector('[data-hui-combobox-status]').textContent`
	want := evalString(ctx, `document.getElementById('q-listbox').getAttribute('data-hui-combobox-count').replace('{{n}}','2')`)
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID(`q`), "al"))
	mustPollJS(t, ctx, `document.querySelectorAll('#q-listbox [role="option"]').length === 2`, "the RPC rows never landed in the listbox")
	if !pollJS(ctx, status+` === '`+want+`'`) {
		t.Fatalf("after two rows landed the status reads %q, want %q", evalString(ctx, status), want)
	}
	none := evalString(ctx, `document.querySelector('[data-hui-combobox-status]').getAttribute('data-hui-combobox-no-results')`)
	chromedptest.MustDo(t, ctx, chromedp.SendKeys(chromedp.ID(`q`), "zz"))
	if !pollJS(ctx, status+` === '`+none+`'`) {
		t.Fatalf("after an empty swap the status reads %q, want %q", evalString(ctx, status), none)
	}
}

func TestBellLabelFollowsUnreadSignal(t *testing.T) {
	chromedptest.Parallel(t)
	trigger, _ := ui.NotificationBell(ui.NotificationBellConfig{Name: "bell", Href: "/notifications", Label: "Notifications", UnreadCount: 2, SignalUnread: "unread", ID: "bell"})
	ctx := moduleTestCtx(t, string(trigger))
	mustPollJS(t, ctx, moduleLoaded("headless-bell"), "the bell marker never loaded headless-bell")
	if got := evalString(ctx, `document.getElementById('bell').getAttribute('aria-label')`); got != "Notifications: 2 unread notifications" {
		t.Fatalf("SSR aria-label = %q, want \"Notifications: 2 unread notifications\"", got)
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('unread', '7')`))
	mustPollJS(t, ctx, `document.querySelector('#bell [data-hui-notification-count]').textContent === '7'`, "the kernel never wrote 7 into the badge")
	if !pollJS(ctx, `document.getElementById('bell').getAttribute('aria-label') === 'Notifications: 7 unread notifications'`) {
		t.Fatalf("after setSignal('unread','7') the bell says %q, want \"Notifications: 7 unread notifications\"",
			evalString(ctx, `document.getElementById('bell').getAttribute('aria-label')`))
	}
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('unread', '12x')`))
	mustPollJS(t, ctx, `document.querySelector('#bell [data-hui-notification-count]').textContent === '12x'`, "the kernel never wrote 12x into the badge")
	chromedptest.MustDo(t, ctx, chromedp.Sleep(150*time.Millisecond))
	mustEq(t, evalString(ctx, `document.getElementById('bell').getAttribute('aria-label')`), "Notifications: 7 unread notifications")
	mustEq(t, evalString(ctx, `document.querySelector('#bell [data-hui-notification-count]').getAttribute('data-hui-notification-count')`), "7")
}

const innerTabsState = `[0,1,2].map(function(i){var t=document.getElementById('inner-tab-'+i);` +
	`return (t.getAttribute('aria-selected')==='true'?'s':'u')+t.getAttribute('tabindex');}).join(',')`

func TestNestedTabsKeepTheirOwnState(t *testing.T) {
	chromedptest.Parallel(t)
	inner := ui.Tabs(ui.TabsConfig{SignalName: "inner", ID: "inner", Tabs: []ui.TabItem{{Label: "One", Content: "1"}, {Label: "Two", Content: "2"}, {Label: "Three", Content: "3"}}})
	outer := ui.Tabs(ui.TabsConfig{SignalName: "outer", ID: "outer", Tabs: []ui.TabItem{{Label: "A", Content: inner}, {Label: "B", Content: "b"}, {Label: "C", Content: "c"}}})
	ctx := moduleTestCtx(t, string(outer))
	mustPollJS(t, ctx, moduleLoaded("headless-tabs"), "the tabs marker never loaded headless-tabs")
	const want = "s0,u-1,u-1"
	if got := evalString(ctx, innerTabsState); got != want {
		t.Fatalf("inner strip at boot = %q, want %q", got, want)
	}
	mustExecJS(t, ctx, `document.getElementById('outer-tab-1').click()`)
	mustEq(t, evalString(ctx, innerTabsState), want)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(function(){var t=document.getElementById('outer-tab-0'); t.focus();`+
		`t.dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowLeft',bubbles:true,cancelable:true}));})()`))
	mustEq(t, evalString(ctx, `document.activeElement.id`), "outer-tab-2")
	mustEq(t, evalString(ctx, innerTabsState), want)
}

func TestTabsSignalMovesRovingTabindex(t *testing.T) {
	chromedptest.Parallel(t)
	strip := ui.Tabs(ui.TabsConfig{SignalName: "tb", ID: "tb", Tabs: []ui.TabItem{{Label: "A", Content: "a"}, {Label: "B", Content: "b"}, {Label: "C", Content: "c"}}})
	ctx := moduleTestCtx(t, string(strip))
	mustPollJS(t, ctx, moduleLoaded("headless-tabs"), "the tabs marker never loaded headless-tabs")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal('tb', '2')`))
	const state = `[0,1,2].map(function(i){var t=document.getElementById('tb-tab-'+i);` +
		`return (t.getAttribute('aria-selected')==='true'?'s':'u')+t.getAttribute('tabindex');}).join(',')`
	mustPollJS(t, ctx, `document.querySelector('[data-hui-tabs]').getAttribute('data-active') === '2'`, "setSignal('tb','2') never reached data-active")
	const want = "u-1,u-1,s0"
	if !pollJS(ctx, state+` === '`+want+`'`) {
		t.Fatalf("after setSignal('tb','2') the strip reads %q, want %q", evalString(ctx, state), want)
	}
}

var toastProbeStatus = ui.RegisterStatusVariant("toastprobe", ui.StatusVariantCSS{Color: "{colors.primary}", Icon: "γ"})

func TestRuntimeToastKeepsItsVariant(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := moduleTestCtx(t, string(preset.ToastSlotHTML(context.Background(), "toasts")))
	mustPollJS(t, ctx, moduleLoaded("headless-feedback"), "the stack marker never loaded headless-feedback")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`(function(){var T=window.__gofastr.toast;`+
		`T({variant:'neutral', title:'N'}); T({variant:'error', title:'E'}); T({variant:'`+string(toastProbeStatus)+`', title:'G'});})()`))
	mustPollJS(t, ctx, `document.querySelectorAll('[data-cui-toast-stack] [data-hui-toast-id]').length === 3`, "three runtime toasts did not render")
	row := func(title string) string {
		return `(function(){var r=[].slice.call(document.querySelectorAll('[data-cui-toast-stack] [data-hui-toast]'))` +
			`.filter(function(x){return x.querySelector('[data-hui-toast-title]').textContent==='` + title + `'})[0];` +
			`var tw=r.querySelector('[data-hui-toast-tone]'), ic=r.querySelector('[data-hui-toast-icon]');` +
			`return r.className+'|'+(tw?tw.textContent:'<none>')+'|'+(ic?ic.textContent:'<none>')+'|'+r.getAttribute('role');})()`
	}
	for _, c := range []struct{ title, want string }{
		{"N", "fui-notification fui-notification--neutral|<none>|•|status"},
		{"E", "fui-notification fui-notification--danger|Error: |✕|alert"},
		{"G", "fui-notification fui-notification--toastprobe|<none>|γ|status"},
	} {
		mustEq(t, evalString(ctx, row(c.title)), c.want)
	}
}

func TestInsertedMultiSelectRendersChips(t *testing.T) {
	chromedptest.Parallel(t)
	first := ui.MultiSelect(ui.MultiSelectConfig{Name: "a", Label: "A", ID: "ms-a", Options: []ui.MultiSelectOption{{Value: "x", Label: "X"}}})
	later := ui.MultiSelect(ui.MultiSelectConfig{Name: "b", Label: "B", ID: "ms-b",
		Options: []ui.MultiSelectOption{{Value: "red", Label: "Red", Selected: true}, {Value: "blue", Label: "Blue", Selected: true}, {Value: "green", Label: "Green"}}})
	ctx := moduleTestCtx(t, string(first)+`<template id="later">`+string(later)+`</template>`)
	mustPollJS(t, ctx, moduleLoaded("headless-multiselect"), "the multiselect marker never loaded headless-multiselect")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.body.appendChild(`+
		`document.getElementById('later').content.firstElementChild.cloneNode(true))`))
	const chips = `document.querySelectorAll('#ms-b [data-hui-multiselect-chip-text]')`
	if !pollJS(ctx, chips+`.length === 2`) {
		t.Fatalf("the inserted MultiSelect shows %s chips, want 2 (Red, Blue)", evalString(ctx, `String(`+chips+`.length)`))
	}
	mustEq(t, evalString(ctx, `Array.from(`+chips+`).map(function(c){return c.textContent}).join(',')`), "Red,Blue")
}

func TestDismissedBannerCookieIsTheOneBannerReads(t *testing.T) {
	chromedptest.Parallel(t)
	cfg := ui.BannerConfig{Title: "Sale", Dismissible: true, DismissID: "promo 2026/é(1)!'*;x=y"}
	ctx := moduleTestCtx(t, string(ui.Banner(cfg)))
	chromedptest.MustDo(t, ctx, chromedp.Click(chromedp.CSS(`.fui-banner__dismiss`)))
	mustPollJS(t, ctx, `document.cookie.includes('gofastr.banner-dismiss.')`, "dismissing never wrote the dismissal cookie")
	r, _ := http.NewRequest("GET", "/", nil)
	r.Header.Set("Cookie", evalString(ctx, `document.cookie`))
	cfg.Ctx = app.WithRequest(r.Context(), r)
	mustEq(t, ui.Banner(cfg), "")
}

func TestInputGroupInvalidMarksTheGroup(t *testing.T) {
	chromedptest.Parallel(t)
	field := func(id, errText string) render.HTML {
		return ui.FormField(ui.FormFieldConfig{
			Label: "Amount", For: id, Error: errText,
			Input: func(c headless.FieldControl) render.HTML {
				return ui.InputGroup(ui.InputGroupConfig{Prepend: render.Text("$"), Input: ui.Control(ui.ControlConfig{Field: c, Type: "number", Name: id})})
			},
		})
	}
	body := `<div style="padding: 24px; max-inline-size: 30rem">` +
		string(field("bad", "must be at least 0")) + string(field("good", "")) +
		`<span id="danger" style="color: var(--color-danger)"></span></div>`
	for _, scheme := range []string{"light", "dark"} {
		ctx := openKitPage(t, body, 800, 600, prefersScheme(scheme))
		var got map[string]string
		probe := `		(() => { const g = id => document.getElementById(id).closest(".fui-input-group"); const cs = (el, pseudo) => getComputedStyle(el, pseudo);
		return { danger: cs(document.getElementById("danger")).color, badBorder: cs(g("bad")).borderTopColor, goodBorder: cs(g("good")).borderTopColor, badInputShadow: cs(document.getElementById("bad")).boxShadow, invalid: document.getElementById("bad").getAttribute("aria-invalid") || "", errorCase: cs(document.getElementById("bad").closest(".fui-field").querySelector(".fui-field__error"), "::first-letter").textTransform, };
		})()`
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
		fatalIf(t, got["invalid"] != "true", "the fixture's control is not invalid: %v", got)
		mustTrue(t, got["badBorder"] == got["danger"], "%s: the invalid group's border is %s, want danger %s", scheme, got["badBorder"], got["danger"])
		mustTrue(t, got["goodBorder"] != got["danger"], "%s: a valid group drew the danger border", scheme)
		mustTrue(t, got["errorCase"] == "uppercase", "%s: the error message keeps its lowercase start: %v", scheme, got)
		mustTrue(t, got["badInputShadow"] == "none", "%s: the input inside the group draws its own ring: %s", scheme, got["badInputShadow"])
	}
}

func narrowColumn(t *testing.T, body render.HTML) string {
	t.Helper()
	th := theme.Default()
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th) + "\n")
	}
	return themeTestPageWithHead(t, "<style>"+th.CSSCustomProperties()+"\n"+css.String()+"</style>", `<div id="narrow" style="width:288px">`+string(body)+`</div>`).URL
}

func TestSearchInputSizeStaysInsideItsColumn(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	page := narrowColumn(t, ui.SearchInput(ui.SearchInputConfig{ID: "q", Name: "q", Label: "Search", Action: "/search", ExtraAttrs: map[string]string{"size": "64"}}))
	var got float64
	chromedptest.MustDo(t, moduleTestCtxURL(t, page), chromedptest.EvalInto(`document.querySelector('.fui-search').getBoundingClientRect().width`, &got))
	mustTrue(t, got == 288, "a 64-character search box is %vpx wide in a 288px column, want 288", got)
}

func TestOneTimeCodeStaysOnOneLine(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	field := ui.FormField(ui.FormFieldConfig{Label: "Code", For: "code", Input: func(f headless.FieldControl) render.HTML {
		return ui.OneTimeCode(ui.OneTimeCodeConfig{Field: f, Name: "code", Digits: 8, GroupSize: 4})
	}})
	var got struct {
		Cells, Lines int
		Fits         bool
	}
	chromedptest.MustDo(t, moduleTestCtxURL(t, narrowColumn(t, field)), chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-hui-otp-ready]')`),
		chromedptest.EvalInto(`(() => { const cells = [...document.querySelectorAll('.fui-otp__cell')].map(c => c.getBoundingClientRect()), box = document.querySelector('#narrow').getBoundingClientRect(); return { Cells: cells.length, Lines: new Set(cells.map(c => Math.round(c.top))).size, Fits: cells.every(c => c.right <= box.right + 1 && c.width >= 24) }; })()`, &got))
	failIf(t, got.Cells != 8 || got.Lines != 1 || !got.Fits, "%+v, want eight cells on one line inside a 288px column", got)
}

func TestPasswordInvalidAfterSubmitMarksShell(t *testing.T) {
	chromedptest.Parallel(t)
	field := func(id, errText string) render.HTML {
		return ui.FormField(ui.FormFieldConfig{
			Label: "Password", For: id, Error: errText,
			Input: func(c headless.FieldControl) render.HTML {
				return ui.PasswordInput(ui.PasswordInputConfig{Name: id, ID: id, Field: c})
			},
		})
	}
	body := `<div style="padding: 24px; max-inline-size: 30rem">` +
		string(field("ssr", "is required")) + string(field("late", "")) + string(field("good", "")) +
		`<span id="danger" style="color: var(--color-danger)"></span></div>`
	for _, scheme := range []string{"light", "dark"} {
		ctx := openKitPage(t, body, 800, 600, prefersScheme(scheme))
		var got map[string]string
		probe := `(() => { document.getElementById("late").setAttribute("aria-invalid", "true"); const shell = id => getComputedStyle(document.getElementById(id).closest(".fui-password")).borderTopColor; return { danger: getComputedStyle(document.getElementById("danger")).color, ssr: shell("ssr"), late: shell("late"), good: shell("good"), }; })()`
		chromedptest.MustDo(t, ctx, chromedptest.EvalInto(probe, &got))
		mustTrue(t, got["ssr"] == got["danger"], "%s: a field rendered with its error is not red: %v", scheme, got)
		mustTrue(t, got["late"] == got["danger"], "%s: a field the runtime marked invalid keeps a %s border, want %s", scheme, got["late"], got["danger"])
		mustTrue(t, got["good"] != got["danger"], "%s: a valid field drew the danger border", scheme)
	}
}

func TestSearchClearTracksFormReset(t *testing.T) {
	chromedptest.Parallel(t)
	for _, initial := range []string{"server search", ""} {
		t.Run(initial, func(t *testing.T) {
			input := ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "query", ExtraAttrs: map[string]string{"value": initial}})
			ctx := moduleTestCtx(t, `<form id="search-form">`+string(input)+`</form>`)
			mustPollJS(t, ctx, moduleLoaded("searchinput"), "searchinput did not load")
			chromedptest.MustDo(t, ctx,
				chromedp.Evaluate[chromedp.Void](`(() => { const input = document.getElementById('query'); input.value = input.defaultValue ? '' : 'new search'; input.dispatchEvent(new Event('input', {bubbles:true})); document.getElementById('search-form').reset(); })()`),
				chromedp.Poll[chromedp.Void](`document.querySelector('.fui-search__clear').hidden === (document.getElementById('query').value === '')`, chromedp.WithPollingTimeout(time.Second)),
			)
		})
	}
}

func TestSearchClearWithNamedFormControl(t *testing.T) {
	chromedptest.Parallel(t)
	for _, tc := range []struct{ name, control, clear, legacy string }{
		{name: "click", control: "requestSubmit", clear: `document.querySelector('.fui-search__clear').click()`},
		{name: "Escape with legacy submit", control: "submit",
			clear: `input.dispatchEvent(new KeyboardEvent('keydown', {key: 'Escape', bubbles: true, cancelable: true}))`,
			legacy: `HTMLFormElement.prototype.requestSubmit = undefined;
				HTMLFormElement.prototype.submit = function () { record(this); };`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := ui.SearchInput(ui.SearchInputConfig{Name: tc.control, ID: "query", Action: "/search", ExtraAttrs: map[string]string{"value": "books"}})
			ctx := moduleTestCtx(t, string(input))
			mustPollJS(t, ctx, moduleLoaded("searchinput"), "searchinput did not load")
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(() => { const input = document.getElementById('query'); history.replaceState(null, '', '?' + input.name + '=books'); let submitted = 'missing'; const record = form => { submitted = JSON.stringify(Array.from(new FormData(form))); }; input.form.addEventListener('submit', event => { event.preventDefault(); record(event.target); });`+tc.legacy+`
				`+tc.clear+`;
				return submitted;
			})()`, &got))
			want := `[["` + tc.control + `",""]]`
			fatalIf(t, got != want, "clear submitted %s, want %s", got, want)
		})
	}
}

func TestSearchAutofocusAfterArrival(t *testing.T) {
	chromedptest.Parallel(t)
	field := func(id, value string) string {
		return string(ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: id, Value: value, Autofocus: true}))
	}
	ctx := moduleTestCtx(t, `<button id="busy">Busy</button><div id="cell" tabindex="-1"></div>`+string(ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "first"})))
	mustPollJS(t, ctx, moduleLoaded("searchinput"), "searchinput did not load")
	for _, tc := range []struct{ name, from, value, want string }{
		{"from the page", "cell", "", "query"},
		{"not from a control", "busy", "", "busy"},
		{"not with words in it", "cell", "pooling", "cell"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`(async () => { const cell = document.getElementById('cell'); document.getElementById('`+tc.from+`').focus();
				cell.innerHTML = `+strconv.Quote(field("query", tc.value))+`;
				window.__gofastr._moduleScanners.searchinput(cell);
				await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
				return document.activeElement.id;
			})()`, &got, chromedp.EvalAwaitPromise))
			mustTrue(t, got == tc.want, "focus is on %q, want %q", got, tc.want)
		})
	}
}

func segmentedDays(n int) []ui.SegmentedOption {
	days := []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun", "Hol"}
	opts := make([]ui.SegmentedOption, n)
	for i := range n {
		opts[i] = ui.SegmentedOption{Label: days[i], Value: days[i]}
	}
	return opts
}

func TestSegmentedPillOnAnySegment(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<div style="width:900px;padding:16px">` +
		string(ui.SegmentedControl(ui.SegmentedControlConfig{Name: "a", ID: "seven", Label: "A", Selected: "Sun", Options: segmentedDays(7)})) +
		`<br>` +
		string(ui.SegmentedControl(ui.SegmentedControlConfig{Name: "b", ID: "eight", Label: "B", Selected: "Wed", Options: segmentedDays(8)})) +
		`<div dir="rtl">` +
		string(ui.SegmentedControl(ui.SegmentedControlConfig{Name: "c", ID: "rtl", Label: "C", Selected: "Fri", Options: segmentedDays(7)})) +
		`</div></div>`
	ctx := openKitPage(t, body, 1000, 400)
	probe := func(id string) map[string]float64 {
		t.Helper()
		var got map[string]float64
		js := fmt.Sprintf(`		(() => { const root = document.getElementById(%q); const pill = root.querySelector(".fui-segmented__indicator").getBoundingClientRect();
		const opt = root.querySelector(".fui-segmented__input:checked").closest(".fui-segmented__option").getBoundingClientRect();
		return {pl: pill.left, pr: pill.right, pt: pill.top, pb: pill.bottom, ol: opt.left, or: opt.right, ot: opt.top, ob: opt.bottom}; })()`, id)
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &got)); err != nil {
			t.Fatalf("probe %s: %v", id, err)
		}
		return got
	}
	onChecked := func(id string) {
		t.Helper()
		g := probe(id)
		failIf(t, math.Abs(g["pl"]-g["ol"]) > 1 || math.Abs(g["pr"]-g["or"]) > 1, "%s: pill spans [%.1f, %.1f], checked segment spans [%.1f, %.1f]", id, g["pl"], g["pr"], g["ol"], g["or"])
		failIf(t, math.Abs(g["pt"]-g["ot"]) > 1 || math.Abs(g["pb"]-g["ob"]) > 1, "%s: pill rows [%.1f, %.1f], checked segment rows [%.1f, %.1f]", id, g["pt"], g["pb"], g["ot"], g["ob"])
	}
	for _, id := range []string{"seven", "eight", "rtl"} {
		onChecked(id)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#seven label[for="a--1"]').click()`), chromedp.Sleep(600*time.Millisecond),
	)
	onChecked("seven")
}

func TestSegmentedCSSHasNoPerCountRules(t *testing.T) {
	t.Parallel()
	var css string
	for _, e := range registry.All() {
		if e.Name == "ui-segmented" {
			css = e.CSSFor(theme.Default())
		}
	}
	fatalIf(t, css == "", "ui-segmented sheet not registered")
	for _, re := range []string{`\[data-count="\d+"\] \.fui-segmented__indicator`, `data-position="\d+"`, `--fui-segmented-dir`, `translateX`} {
		mustTrue(t, !regexp.MustCompile(re).MatchString(css), "segmented CSS still matches %s", re)
	}
	mustContainS(t, css, "anchor-scope", "anchor-name", "@supports not (anchor-name: --x)", "--ui-segmented-min-width-6")
}

func TestSegmentLabelsChooseOwnValue(t *testing.T) {
	chromedptest.Parallel(t)
	body := `<form>` + string(ui.SegmentedControl(ui.SegmentedControlConfig{Name: "language", Label: "Language", Options: []ui.SegmentedOption{{Label: "C++", Value: "C++"}, {Label: "C#", Value: "C#"}}})) + `</form>`
	server := themeTestPageWithHead(t, "", body)
	ctx := moduleTestCtxURL(t, server.URL)
	var selected, label string
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`document.querySelector('[role="radiogroup"]').getAttribute('aria-label') || ''`, &label),
		chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('label')[1].click()`),
		chromedptest.EvalInto(`new FormData(document.querySelector('form')).get('language')`, &selected),
	)
	fatalIf(t, selected != "C#", "second label submitted %q, want C#", selected)
	fatalIf(t, label != "Language", "radiogroup label = %q, want Language", label)
}

func TestSegmentedUncheckedHidesPill(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	opts := []ui.SegmentedOption{{Label: "Day", Value: "day"}, {Label: "Week", Value: "week"}}
	head := "<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	body := `<div style="width:320px;padding:16px">` +
		string(ui.SegmentedControl(ui.SegmentedControlConfig{Name: "a", ID: "unlisted", Label: "A", Selected: "month", Options: opts})) +
		`<br>` +
		string(ui.SegmentedControl(ui.SegmentedControlConfig{Name: "b", ID: "listed", Label: "B", Selected: "week", Options: opts})) +
		`</div>`
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(400, 200))
	got := evalInto[map[string]any](t, ctx, `(() => { const vis = id => getComputedStyle(document.querySelector("#" + id + " .fui-segmented__indicator")).visibility; return {unlisted: vis("unlisted"), listed: vis("listed")}; })()`)
	mustTrue(t, got["unlisted"] == "hidden", "the pill shows with no segment checked: %v", got)
	mustTrue(t, got["listed"] == "visible", "the pill is hidden on a checked group: %v", got)
}

func TestSelectKeepsRetiredValue(t *testing.T) {
	chromedptest.Parallel(t)
	for _, placeholder := range []string{"", "Choose a plan"} {
		t.Run(placeholder, func(t *testing.T) {
			selectHTML := ui.Select(ui.SelectConfig{
				Name: "plan", Label: "Plan", Selected: "enterprise", Placeholder: placeholder,
				Options: []ui.SelectOption{{Value: "pro", Text: "Pro", Selected: true}, {Value: "", Text: "None"}},
			})
			server := menuTriggerAxeServer(t, `<form id="edit">`+string(selectHTML)+`</form>`)
			browser := axetest.NewBrowser(t)
			ctx, cancel := axetest.NewTab(t, browser)
			defer cancel()
			var value string
			chromedptest.MustDo(t, ctx, chromedp.Navigate(server.URL+"/"), chromedptest.EvalInto(`new FormData(document.getElementById('edit')).get('plan')`, &value))
			fatalIf(t, value != "enterprise", "saved plan = %q, want enterprise", value)
		})
	}
}

func TestE2E_SelectionBarFollowsTheChecks(t *testing.T) {
	chromedptest.Parallel(t)
	sel := ui.Selection(ui.SelectionConfig{ID: "s",
		Bar:  render.HTML(`<p id="bar">2 actions</p>`),
		Body: render.HTML(`<label><input type="checkbox" id="r1"> one</label>` + `<label><input type="checkbox" id="r2"> two</label>`),
	})
	srv := menuTriggerAxeServer(t, string(sel))
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	shown := `getComputedStyle(document.getElementById('bar')).display !== 'none' && document.getElementById('bar').offsetParent !== null`
	var atRest, oneChecked, twoChecked, oneCleared, allCleared bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('style[data-cui-style="ui-selection"], link[data-cui-style="ui-selection"]')`,
			chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(shown, &atRest), chromedp.Click(chromedp.ID(`r1`)), chromedptest.EvalInto(shown, &oneChecked),
		chromedp.Click(chromedp.ID(`r2`)), chromedptest.EvalInto(shown, &twoChecked), chromedp.Click(chromedp.ID(`r1`)), chromedptest.EvalInto(shown, &oneCleared),
		chromedp.Click(chromedp.ID(`r2`)), chromedptest.EvalInto(shown, &allCleared),
	)
	mustTrue(t, !atRest, "the bar shows with nothing checked")
	failIf(t, !oneChecked || !twoChecked || !oneCleared, "the bar hid while a row was checked: one %v, two %v, one cleared %v", oneChecked, twoChecked, oneCleared)
	mustTrue(t, !allCleared, "the bar stayed after the last check was cleared")
}

func TestE2E_FloatingSelectionCountsAndClears(t *testing.T) {
	chromedptest.Parallel(t)
	sel := ui.Selection(ui.SelectionConfig{ID: "s", Floating: true, Form: "bulk",
		Bar: render.HTML(`<form id="bulk"><button>Apply</button></form>`),
		Body: render.HTML(`<div data-hui-table><label><input type="checkbox" id="all" data-hui-table-select-all="ids"> all</label>` +
			`<label><input type="checkbox" name="ids" form="bulk" id="r1"> one</label>` +
			`<label><input type="checkbox" name="ids" form="bulk" id="r2"> two</label></div>`),
	})
	srv := menuTriggerAxeServer(t, string(sel))
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var two, pos string
	var shownAfter bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('style[data-cui-style="ui-selection"], link[data-cui-style="ui-selection"]')`,
			chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Click(chromedp.ID(`all`)), chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners.headless(document)`),
		chromedptest.EvalInto(`document.querySelector('.fui-selection__count').textContent.trim()`, &two),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.fui-selection__bar')).position`, &pos),
		chromedp.Click(chromedp.CSS(`.fui-selection__clear`)), chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('.fui-selection__bar').offsetParent !== null`, &shownAfter),
	)
	mustTrue(t, two == "2 selected", "the count reads %q, want \"2 selected\" (two rows, the select-all box not counted)", two)
	mustTrue(t, pos == "sticky", "the bar is %s, not held to the screen", pos)
	mustTrue(t, !shownAfter, "the bar stayed after Clear unchecked the rows")
}

func TestE2E_SelectionIgnoresABodyFormsCheckbox(t *testing.T) {
	chromedptest.Parallel(t)
	sel := ui.Selection(ui.SelectionConfig{ID: "s", Floating: true, Form: "bulk",
		Bar: render.HTML(`<form id="bulk"><button>Apply</button></form>`),
		Body: render.HTML(`<label><input type="checkbox" name="ids" form="bulk" id="r1"> one</label>` +
			`<form id="edit"><label><input type="checkbox" name="active" checked> Active</label></form>`),
	})
	srv := menuTriggerAxeServer(t, string(sel))
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var count string
	var shown, shownWithRow bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('style[data-cui-style="ui-selection"], link[data-cui-style="ui-selection"]')`,
			chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr._moduleScanners.headless(document)`),
		chromedptest.EvalInto(`document.querySelector('.fui-selection__count').textContent.trim()`, &count),
		chromedptest.EvalInto(`document.querySelector('.fui-selection__bar').offsetParent !== null`, &shown), chromedp.Click(chromedp.ID(`r1`)),
		chromedptest.EvalInto(`document.querySelector('.fui-selection__bar').offsetParent !== null`, &shownWithRow),
	)
	mustTrue(t, !shown, "the bar shows for a checked box in the body's own form")
	mustTrue(t, count == "0 selected", "the count reads %q, want \"0 selected\"", count)
	mustTrue(t, shownWithRow, "the bar stayed hidden with a row checked")
}

func TestE2E_SelectionCopiesCheckedRows(t *testing.T) {
	chromedptest.Parallel(t)
	sel := ui.Selection(ui.SelectionConfig{ID: "s", Floating: true, Form: "bulk", Copy: "/api/apps/_export.csv",
		Bar: render.HTML(`<form id="bulk"><button>Apply</button></form>`),
		Body: render.HTML(`<div data-hui-table><label><input type="checkbox" id="all" data-hui-table-select-all="ids"> all</label>` +
			`<label><input type="checkbox" name="ids" value="r1" form="bulk" id="r1"> one</label>` +
			`<label><input type="checkbox" name="ids" value="r2" form="bulk" id="r2"> two</label>` +
			`<form><input type="checkbox" name="active" value="edit" checked></form></div>`),
	})
	srv := menuTriggerAxeServer(t, string(sel))
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTabContext(browser, 90*time.Second)
	defer cancel()
	chromedptest.MustDo(t, ctx)
	stub := `		(() => { window.__fetched = []; window.__clip = null; window.__toasts = []; window.fetch = (u) => { window.__fetched.push(String(u)); return Promise.resolve(new Response('id,name\nr2,two\n', {status: 200})); };
		Object.defineProperty(navigator, 'clipboard', {configurable: true, value: { write: (items) => items[0].getType('text/plain').then((b) => b.text()).then((t) => { window.__clip = t; }),
		writeText: (t) => { window.__clip = t; return Promise.resolve(); }, }}); window.__gofastr.toast = (cfg) => { window.__toasts.push(cfg); return 't'; }; })()`
	var fetched []string
	var clip, toast string
	var crossFetched int
	step := func(name string, actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		began := time.Now()
		sctx, scancel := context.WithTimeout(ctx, 15*time.Second)
		defer scancel()
		err := chromedp.Do(sctx, actions...)
		t.Logf("step %s: %v", name, time.Since(began).Round(time.Millisecond))
		if err != nil {
			var state string
			_ = chromedp.Do(ctx, chromedptest.EvalInto(`JSON.stringify({mods: Object.keys((window.__gofastr||{}).loadedModules||{}), bar: !!document.querySelector('.fui-selection__bar') && document.querySelector('.fui-selection__bar').offsetParent !== null, copy: (document.querySelector('[data-hui-selection-copy]')||{}).outerHTML, fetched: window.__fetched, toasts: window.__toasts})`, &state))
			t.Fatalf("%s: %v\npage: %s", name, err, state)
		}
	}
	interval := chromedp.WithPollingInterval(50 * time.Millisecond)
	step("load",
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('style[data-cui-style="ui-selection"], link[data-cui-style="ui-selection"]')`,
			chromedp.WithPollingTimeout(5*time.Second), interval))
	step("modules bound",
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules || {})['headless'] && !!(window.__gofastr.loadedModules || {})['headless-selection-copy']`,
			chromedp.WithPollingTimeout(10*time.Second), interval),
		chromedp.Evaluate[chromedp.Void](stub))
	step("check a row",
		chromedp.Evaluate[chromedp.Void](`document.getElementById('r2').click()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('[data-hui-selection-copy]').offsetParent !== null`,
			chromedp.WithPollingTimeout(5*time.Second), interval))
	step("copy",
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-selection-copy]').click()`),
		chromedp.Poll[chromedp.Void](`window.__toasts.length > 0`, chromedp.WithPollingTimeout(5*time.Second), interval))
	step("read the copy",
		chromedptest.EvalInto(`window.__fetched`, &fetched), chromedptest.EvalInto(`window.__clip`, &clip),
		chromedptest.EvalInto(`window.__toasts[0].title`, &toast))
	step("copy from another origin",
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-selection-copy]').setAttribute('data-hui-selection-copy', 'https://evil.example/x.csv'); window.__fetched = []`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-selection-copy]').click()`), chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`window.__fetched.length`, &crossFetched))
	failIf(t, len(fetched) != 1 || !strings.HasSuffix(fetched[0], "/api/apps/_export.csv?_id=r2"), "fetched %v, want the export route with _id=r2 alone", fetched)
	mustTrue(t, clip == "id,name\nr2,two\n", "the clipboard holds %q", clip)
	mustTrue(t, toast == "Copied 1 rows as CSV", "toast %q", toast)
	mustTrue(t, crossFetched == 0, "SECURITY: a Copy URL on another origin was fetched")
}

func TestE2E_SelectionSignalCustomBarAndEvent(t *testing.T) {
	chromedptest.Parallel(t)
	sel := ui.SelectionConfig{ID: "custom-sel", Floating: true, CustomBar: true, Form: "custom-bulk", Name: "ids", SignalName: "picked-count"}
	sel.Bar = html.Form(html.FormConfig{ID: sel.Form, Method: "GET"},
		interactive.BindText(html.Span(html.TextConfig{ID: "bar-count"}, render.Text("0")), sel.SignalName),
		ui.Button(ui.ButtonConfig{Label: "Reset picks", Type: "reset", Variant: ui.ButtonSecondary, Size: ui.ButtonSizeSmall}),
	)
	sel.Body = ui.Stack(ui.StackConfig{}, sel.Checkbox("inv-1", "Invoice 1"), sel.Checkbox("inv-2", "Invoice 2"))
	page := render.Join(interactive.BindText(html.Span(html.TextConfig{ID: "outside-count"}, render.Text("0")), sel.SignalName), ui.Selection(sel))
	srv := menuTriggerAxeServer(t, string(page))
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var events string
	var outside, barCount string
	var barVisibleAfterReset bool
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`!!(window.__gofastr.loadedModules || {})['headless']`,
			chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`window.__selEvents = []; document.getElementById('custom-sel').addEventListener('selection:change', (e) => window.__selEvents.push(e.detail));`),
		chromedp.Click(chromedp.ID(`custom-bulk--ids--cb--inv-1`)), chromedp.Click(chromedp.ID(`custom-bulk--ids--cb--inv-2`)),
		chromedptest.EvalInto(`document.getElementById('outside-count').textContent.trim()`, &outside),
		chromedptest.EvalInto(`document.getElementById('bar-count').textContent.trim()`, &barCount),
		chromedp.Click(chromedp.CSS(`#custom-bulk button[type="reset"]`)), chromedp.Sleep(100*time.Millisecond),
		chromedptest.EvalInto(`JSON.stringify(window.__selEvents)`, &events),
		chromedptest.EvalInto(`document.querySelector('#custom-sel .fui-selection__bar').offsetParent !== null`, &barVisibleAfterReset),
	)
	failIf(t, outside != "2" || barCount != "2", "signal counts: outside=%q bar=%q, want 2 and 2", outside, barCount)
	wantEvents := `[{"count":1,"values":["inv-1"]},{"count":2,"values":["inv-1","inv-2"]},{"count":0,"values":[]}]`
	mustTrue(t, events == wantEvents, "selection:change events = %s, want %s", events, wantEvents)
	mustTrue(t, !barVisibleAfterReset, "custom floating bar stayed visible after custom reset")
}

func skipLinkHTMLServer(t *testing.T, doc string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func buildSkipLinkTestPage(dir string) string {
	skip := ui.SkipLink(ui.SkipLinkConfig{ID: "skip-main", Target: "main-content", Text: "Skip to main content"})
	body := render.Join(
		skip,
		render.Raw(`<header style="position:fixed;top:0;left:0;right:0;height:56px;z-index:100;background:#fff;">`+
			`<a id="nav-1" href="#n1">Home</a> <a id="nav-2" href="#n2">Pricing</a> <a id="nav-3" href="#n3">Docs</a>`+
			`</header>`),
		render.Raw(`<main id="main-content" tabindex="-1" style="margin-top:80px;min-height:1200px;">`+
			`<h1>Article</h1><button id="first-in-main" type="button">Primary action</button>`+
			`</main>`),
	)
	th := theme.Default()
	css := th.CSSCustomProperties() + ui.ComponentCSS(body, th)
	return `<!doctype html><html lang="en" dir="` + dir + `"><head><meta charset="utf-8"><style>` + css + `</style></head><body>` + string(body) + `<span id="ready">ok</span></body></html>`
}

func TestSkipLinkKeyboardAndScreenReaderContract(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	t.Run("ltr-zero-js-bypass-flow", assertSkipLinkLTRBypassFlow)
	t.Run("rtl-reveals-at-top-right", assertSkipLinkRTLReveal)
	t.Run("locale-and-extra-attrs-safety", assertSkipLinkLocaleAndAttrs)
}

func assertSkipLinkLTRBypassFlow(t *testing.T) {
	srv := skipLinkHTMLServer(t, buildSkipLinkTestPage("ltr"))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 900),
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	assertSkipLinkAtRest(t, ctx)
	assertSkipLinkRevealedOnTab(t, ctx)
	assertSkipLinkEnterBypassesNav(t, ctx)
}

func assertSkipLinkAtRest(t *testing.T, ctx context.Context) {
	t.Helper()
	var rest struct {
		Tag, Href, Text, Display, Visibility, AriaHidden string
		OffScreen                                        bool
	}
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const el = document.getElementById('skip-main'); const cs = getComputedStyle(el); const r = el.getBoundingClientRect();
		return { Tag: el.tagName.toLowerCase(), Href: el.getAttribute('href') || '', Text: (el.textContent || '').trim(), Display: cs.display, Visibility: cs.visibility, AriaHidden: el.getAttribute('aria-hidden') || '', OffScreen: r.left < -100 || (r.width <= 1 && r.height <= 1), };
		})()`, &rest))
	fatalIf(t, rest.Tag != "a" || rest.Href != "#main-content" || rest.Text != "Skip to main content", "unexpected semantics at rest: %+v", rest)
	fatalIf(t, rest.Display == "none" || rest.Visibility == "hidden" || rest.AriaHidden == "true", "SkipLink must remain accessible to screen readers at rest, got %+v", rest)
	fatalIf(t, !rest.OffScreen, "SkipLink must stay visually off-screen before focus: %+v", rest)
}

func assertSkipLinkRevealedOnTab(t *testing.T, ctx context.Context) {
	t.Helper()
	var revealed struct {
		ActiveID                 string
		Top, Left, Width, Height float64
		OnTop, HasOutline        bool
	}
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`		(() => { const el = document.getElementById('skip-main'); const r = el.getBoundingClientRect(); const cs = getComputedStyle(el); const hit = document.elementFromPoint(r.left + r.width/2, r.top + r.height/2);
		return { ActiveID: document.activeElement?.id || '', Top: r.top, Left: r.left, Width: r.width, Height: r.height, OnTop: hit === el || el.contains(hit), HasOutline: cs.outlineStyle !== 'none' && parseFloat(cs.outlineWidth) > 0, };
		})()`, &revealed),
	)
	fatalIf(t, revealed.ActiveID != "skip-main", "first Tab focused %q, want \"skip-main\"", revealed.ActiveID)
	fatalIf(t, revealed.Left < 0 || revealed.Top < 0 || revealed.Width < 80 || revealed.Height < 30, "focused SkipLink not visibly revealed inside viewport: %+v", revealed)
	fatalIf(t, !revealed.OnTop, "focused SkipLink is obscured by header or another element: %+v", revealed)
	mustTrue(t, revealed.HasOutline, "focused SkipLink missing :focus-visible outline: %+v", revealed)
}

func assertSkipLinkEnterBypassesNav(t *testing.T, ctx context.Context) {
	t.Helper()
	var afterEnter struct {
		Hash, AfterEnterID, NextTabID string
		SkipOffScreen                 bool
	}
	chromedptest.MustDo(t, ctx,
		chromedptest.PressEnter(),
		chromedptest.EvalInto(`document.activeElement?.id || ''`, &afterEnter.AfterEnterID), chromedptest.EvalInto(`location.hash`, &afterEnter.Hash),
		chromedp.KeyEvent(kb.Tab), chromedptest.EvalInto(`document.activeElement?.id || ''`, &afterEnter.NextTabID),
		chromedptest.EvalInto(`(() => { const r = document.getElementById('skip-main').getBoundingClientRect(); return r.left < -100 || (r.width <= 1 && r.height <= 1); })()`, &afterEnter.SkipOffScreen),
	)
	mustTrue(t, afterEnter.Hash == "#main-content", "Enter hash = %q, want \"#main-content\"", afterEnter.Hash)
	mustTrue(t, afterEnter.AfterEnterID == "main-content", "Enter did not move focus to target landmark: got %q, want \"main-content\"", afterEnter.AfterEnterID)
	mustTrue(t, afterEnter.NextTabID == "first-in-main", "Tab after skip landed on %q (did not bypass nav links), want \"first-in-main\"", afterEnter.NextTabID)
	mustTrue(t, afterEnter.SkipOffScreen, "SkipLink stayed visible after focus moved away")
}

func assertSkipLinkRTLReveal(t *testing.T) {
	srv := skipLinkHTMLServer(t, buildSkipLinkTestPage("rtl"))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(1280, 900),
		chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	var rect struct{ Left, Right, Top float64 }
	chromedptest.MustDo(t, ctx,
		chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(`(() => { const r = document.getElementById('skip-main').getBoundingClientRect(); return {Left: r.left, Right: r.right, Top: r.top}; })()`, &rect),
	)
	failIf(t, rect.Left < 900 || rect.Right > 1280 || rect.Top < 0, "in RTL, focused SkipLink should reveal at top-right (inline-start); got %+v", rect)
}

func assertSkipLinkLocaleAndAttrs(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("es", i18nui.SkipToMain.Key(), i18n.Message{Text: "Saltar al contenido principal"})
	ctx := i18n.WithTranslator(i18n.WithContext(context.Background(), i18n.Locale{Tag: "es"}), i18n.NewTranslator(cat, "en"))
	out := string(ui.SkipLink(ui.SkipLinkConfig{Ctx: ctx, Target: "#main-content", ExtraAttrs: html.Attrs{"href": "javascript:alert(1)", "onclick": "evil()", "data-test": "ok"}}))
	mustContainS(t, out, `href="#main-content"`)
	mustNotContainS(t, out, "javascript:", "onclick")
	mustContainS(t, out, `data-test="ok"`, "Saltar al contenido principal")
}

func interactiveSortableCards() []ui.SortableItem {
	card := func(key, label string) ui.SortableItem {
		return ui.SortableItem{Key: key, Label: label, Content: render.Join(ui.Link(ui.LinkConfig{Href: "#" + key, Text: label}), ui.Button(ui.ButtonConfig{Label: "Assign"}))}
	}
	return []ui.SortableItem{card("a", "Fix login"), card("b", "Ship docs")}
}

func sortableAxeViolations(t *testing.T, browser context.Context, srvURL, scheme string, grab bool) []string {
	t.Helper()
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	acts := []chromedp.Action[chromedp.Void]{
		chromedp.Navigate(srvURL + "/"), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedp.Sleep(700 * time.Millisecond),
		axetest.Prepare(scheme),
	}
	if grab {
		acts = append(acts,
			chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] [data-hui-sortable-grip]').focus()`), chromedp.KeyEvent(" "),
			chromedp.Sleep(150*time.Millisecond),
		)
	}
	if err := chromedp.Do(ctx, acts...); err != nil {
		t.Fatalf("axe setup (%s): %v", scheme, err)
	}
	vs, err := axetest.Scan(ctx, scheme, nil, axetest.WithEnabledRules("target-size"))
	fatalIf(t, err != nil, "axe scan (%s): %v", scheme, err)
	ids := make([]string, 0, len(vs))
	for _, v := range vs {
		id := v.ID + ": " + v.Help
		for _, n := range v.Nodes {
			id += "\n    " + n.HTML + "\n    " + n.FailureSummary
		}
		ids = append(ids, id)
	}
	return ids
}

func TestSortableInteractiveItemsAxeClean(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.SortableList(ui.SortableListConfig{Label: "Backlog", RPCPath: "/commit", InteractiveItems: true, Items: interactiveSortableCards()}))
	srv := menuTriggerAxeServer(t, body)
	browser := axetest.NewBrowser(t)
	for _, scheme := range axetest.Schemes {
		for _, grab := range []bool{false, true} {
			for _, v := range sortableAxeViolations(t, browser, srv.URL, scheme, grab) {
				t.Errorf("(%s, grabbed=%v) %s", scheme, grab, v)
			}
		}
	}
}

func TestSortableListboxAroundCardsFailsAxe(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.SortableList(ui.SortableListConfig{Label: "Backlog", RPCPath: "/commit", Items: interactiveSortableCards()}))
	srv := menuTriggerAxeServer(t, body)
	for _, v := range sortableAxeViolations(t, axetest.NewBrowser(t), srv.URL, axetest.Schemes[0], false) {
		if len(v) >= len("nested-interactive") && v[:len("nested-interactive")] == "nested-interactive" {
			return
		}
	}
	t.Error("a listbox of cards holding links and buttons produced no nested-interactive violation: the axe gate is blind to the rule InteractiveItems exists to satisfy")
}

func sortableBoardCards() []ui.SortableItem {
	card := func(key, title, status string) ui.SortableItem {
		return ui.SortableItem{Key: key, Label: title, Content: ui.Stack(ui.StackConfig{Gap: ui.GapXS},
			ui.Link(ui.LinkConfig{Href: "#" + key, Text: title, ID: "link-" + key}),
			ui.Cluster(ui.ClusterConfig{Gap: ui.GapSM},
				ui.StatusBadge(ui.StatusBadgeConfig{Label: status}),
				ui.Button(ui.ButtonConfig{Label: "Assign", Variant: ui.ButtonGhost, Size: ui.ButtonSizeSmall, ID: "assign-" + key}),
			),
		)}
	}
	return []ui.SortableItem{
		card("a", "Fix the login redirect loop on expired sessions", "In progress"),
		card("b", "Ship the billing docs", "Todo"),
		card("c", "Audit focus rings in the settings drawer", "Review"),
	}
}

const sortableCardsGeom = `		(() => { const g = document.querySelector('[data-hui-sort-key="a"] > [data-hui-sortable-grip]').getBoundingClientRect(); const row = document.querySelector('[data-hui-sort-key="a"]').getBoundingClientRect();
		const btn = document.getElementById('assign-a').getBoundingClientRect(); return { overflow: document.documentElement.scrollWidth - document.documentElement.clientWidth,
		gripH: g.height, gripInRow: g.left >= row.left && g.right <= row.right, btnInRow: btn.right <= row.right + 0.5, }; })()`

type sortableShot struct {
	mode, viewport, scheme string
	w, h                   int64
}

func TestSortableInteractiveCardsLayout(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	for _, mode := range []string{"listbox", "interactive"} {
		body := string(ui.SortableList(ui.SortableListConfig{Label: "In progress", RPCPath: "/commit", InteractiveItems: mode == "interactive", Items: sortableBoardCards()}))
		srv := themeTestPageWithHead(t, head, `<div id="board">`+body+`</div>`)
		for _, shot := range []sortableShot{
			{mode, "desktop", "light", 1280, 800}, {mode, "desktop", "dark", 1280, 800},
			{mode, "phone", "light", 375, 812}, {mode, "phone", "dark", 375, 812},
		} {
			checkSortableCardsShot(t, srv.URL, shot)
		}
	}
}

func checkSortableCardsShot(t *testing.T, url string, s sortableShot) {
	t.Helper()
	ctx := moduleTestCtxURL(t, url, chromedp.EmulateViewport(s.w, s.h), prefersScheme(s.scheme))
	if s.mode == "interactive" && s.scheme == "light" {
		chromedptest.MustDo(t, ctx,
			chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"] > button[data-hui-sortable-grip]').focus()`), chromedp.KeyEvent(" "),
			chromedp.Sleep(150*time.Millisecond),
		)
	}
	var png []byte
	if err := chromedp.Do(ctx, chromedptest.Into(&png, chromedp.FullScreenshot(100))); err == nil {
		_ = os.WriteFile(filepath.Join(t.ArtifactDir(), fmt.Sprintf("sortable-%s-%s-%s.png", s.mode, s.viewport, s.scheme)), png, 0o600)
	}
	var got map[string]any
	chromedptest.MustDof(t, ctx, "geometry", chromedptest.EvalInto(sortableCardsGeom, &got))
	where := s.mode + "/" + s.viewport + "/" + s.scheme
	mustTrue(t, got["overflow"].(float64) <= 0, "%s: the page scrolls sideways by %vpx", where, got["overflow"])
	failIf(t, got["gripInRow"] != true || got["btnInRow"] != true, "%s: the grip or the card's button spills out of the row: %v", where, got)
	failIf(t, s.mode == "interactive" && got["gripH"].(float64) < 44, "%s: the grip button is %vpx tall, under the 44px touch floor", where, got["gripH"])
}

func TestE2E_TabNavStyledInBothShapes(t *testing.T) {
	chromedptest.Parallel(t)
	items := []ui.TabNavItem{{Text: "All", Href: "/", Current: true}, {Text: "Open", Href: "/?v=open"}}
	plain := ui.TabNav(ui.TabNavConfig{ID: "plain", Label: "Plain", Items: items})
	row := ui.TabNav(ui.TabNavConfig{ID: "inrow", Label: "Row", Items: items, End: render.HTML(`<a href="/save">Save</a>`)})
	srv := menuTriggerAxeServer(t, string(plain)+string(row))
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var got struct{ Plain, InRow, Row []string }
	probe := `(() => { const s = el => { const c = getComputedStyle(el); return [c.display, c.borderBottomWidth]; }; return {Plain: s(document.getElementById('plain')), InRow: s(document.getElementById('inrow')), Row: s(document.getElementById('inrow').parentElement)}; })()`
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`getComputedStyle(document.getElementById('plain')).display === 'flex'`,
			chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(probe, &got),
	); err != nil {
		t.Fatalf("the root <nav> never took the strip's display: %v (got %+v)", err, got)
	}
	want := struct{ Plain, InRow, Row []string }{
		Plain: []string{"flex", "1px"},
		InRow: []string{"flex", "0px"},
		Row:   []string{"flex", "1px"},
	}
	for name, pair := range map[string][2][]string{"root nav": {got.Plain, want.Plain}, "nav in a row": {got.InRow, want.InRow}, "the row": {got.Row, want.Row}} {
		failIf(t, len(pair[0]) != 2 || pair[0][0] != pair[1][0] || pair[0][1] != pair[1][1], "%s: display and bottom border = %v, want %v", name, pair[0], pair[1])
	}
}

// A strip wider than its place opens slid to the current tab, or at its start in a browser without scroll-initial-target.
func TestE2E_TabNavOpensOnTheCurrentTab(t *testing.T) {
	chromedptest.Parallel(t)
	items := []ui.TabNavItem{{Text: "What you get", Href: "/a"}, {Text: "Plan and invoices", Href: "/b"}, {Text: "Agreements", Href: "/c"}, {Text: "People", Href: "/d", Current: true}, {Text: "You", Href: "/e"}}
	srv := menuTriggerAxeServer(t, `<div style="inline-size:240px">`+string(ui.TabNav(ui.TabNavConfig{ID: "strip", Label: "Account", Items: items}))+`</div>`)
	browser := axetest.NewBrowser(t)
	ctx, cancel := axetest.NewTab(t, browser)
	defer cancel()
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL+"/"), chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Poll[chromedp.Void](`(() => { const s = document.getElementById('strip'), t = s.querySelector('[aria-current]').getBoundingClientRect(), r = s.getBoundingClientRect(); if (!CSS.supports('scroll-initial-target', 'nearest')) return s.scrollLeft === 0; return s.scrollLeft > 0 && t.left >= r.left - 1 && t.right <= r.right + 1; })()`,
			chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("the current tab is out of view: %v", err)
	}
}

func TestNestedTabsKeepTheirOwnPanel(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	css := allKitCSS(th)
	inner := ui.Tabs(ui.TabsConfig{SignalName: "inner", Tabs: []ui.TabItem{{Label: "One", Content: `<p id="in0">inner one</p>`}, {Label: "Two", Content: `<p id="in1">inner two</p>`}}})
	custom := render.HTML(`<div id="custom-tabs"><div role="tablist"><button id="custom-tab-0" role="tab" aria-selected="true">Custom</button></div><div id="custom-panel-0" role="tabpanel">custom body</div></div>`)
	outer := ui.Tabs(ui.TabsConfig{SignalName: "outer", Tabs: []ui.TabItem{{Label: "A", Content: `<p>outer a</p>`}, {Label: "B", Content: inner + custom}}})
	head := "<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	srv := themeTestPageWithHead(t, head, string(outer))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(800, 600))
	mustPollJS(t, ctx, `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['headless-tabs'])`, "headless-tabs never loaded")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`window.__gofastr.setSignal("outer", "1")`))
	mustPollJS(t, ctx, `document.querySelector("#in0").checkVisibility()`, "the outer strip's second panel never showed")
	var got map[string]any
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`		(() => { const shown = el => el.checkVisibility(); const tab = document.querySelectorAll('[data-cui-signal="inner"] .fui-tab');
		return {in0: shown(document.querySelector("#in0")), in1: shown(document.querySelector("#in1")), raised0: getComputedStyle(tab[0]).boxShadow !== "none", raised1: getComputedStyle(tab[1]).boxShadow !== "none", customSelected: document.querySelector("#custom-tab-0").getAttribute("aria-selected"), customPanelShown: shown(document.querySelector("#custom-panel-0"))};
		})()`, &got))
	failIf(t, got["in0"] != true || got["in1"] != false, "the outer strip's index chose the inner panel: %v", got)
	failIf(t, got["raised0"] != true || got["raised1"] != false, "the outer strip's index raised an inner tab: %v", got)
	mustTrue(t, got["customSelected"] == "true", "the outer strip's signal clobbered a custom descendant [role=tab]: %v", got)
	mustTrue(t, got["customPanelShown"] == true, "the outer strip hid a custom descendant [role=tabpanel]: %v", got)
}

func TestTagInputAddedChipMatchesSSRChip(t *testing.T) {
	chromedptest.Parallel(t)
	th := theme.Default()
	e, ok := registry.Lookup("ui-tag-input")
	fatalIf(t, !ok, "ui-tag-input is not registered")
	body := `<style>` + th.CSSCustomProperties() + e.CSSFor(th) + `</style>` +
		string(ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags", Values: []string{"go"}}))
	ctx := moduleTestCtx(t, body)
	mustPollJS(t, ctx, moduleLoaded("headless-collections"), "the tag field marker never loaded headless-collections")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](
		`(function(){const f=document.querySelector('[data-hui-tag-input-field]');f.value='css';f.dispatchEvent(new KeyboardEvent('keydown',{key:'Enter',bubbles:true,cancelable:true}));})()`))
	mustPollJS(t, ctx, `document.querySelectorAll('[data-hui-tag-input-remove]').length === 2`, "Enter did not commit the draft as a chip")
	const look = `(function(i){const c=document.querySelectorAll('li[data-hui-tag-input-remove]')[i];` +
		`const b=c.querySelector('button');const cs=getComputedStyle(c),bs=getComputedStyle(b);` +
		`return [cs.backgroundColor,cs.borderRadius,cs.display,bs.width,bs.borderTopWidth].join('|');})`
	ssr := evalString(ctx, look+`(0)`)
	added := evalString(ctx, look+`(1)`)
	failIf(t, ssr == "" || added != ssr, "the added chip does not wear the SSR chip's style:\n  ssr   %s\n  added %s", ssr, added)
}

const textEntry = `input:not([type=checkbox]):not([type=radio]):not([type=range]):not([type=color]):not([type=file]):not([type=hidden]):not([type=submit]):not([type=button]):not([type=reset]):not([type=image]), textarea, select`

func textControlPage(t *testing.T) string {
	t.Helper()
	_, palette := ui.CommandPalette(ui.CommandPaletteConfig{Commands: []ui.PaletteCommand{{Label: "Invoices", Href: "/invoices"}}, FallbackHref: "/commands"})
	var paletteBody render.HTML
	for _, s := range palette.Definition().Slots {
		if s.Name == "body" {
			paletteBody = s.Component.Render()
		}
	}
	fatalIf(t, paletteBody == "", "the command palette has no body slot")
	controls := []struct {
		name string
		html render.HTML
	}{
		{"Field", ui.TextField(ui.TextFieldConfig{Name: "number", Label: "Number", ID: "number", Value: "INV-1010"})},
		{"Textarea", ui.TextArea(ui.TextAreaConfig{Name: "notes", Label: "Notes"})},
		{"Select", ui.Select(ui.SelectConfig{Name: "status", Label: "Status", Options: []ui.SelectOption{{Value: "open", Text: "Open"}}})},
		{"Combobox", ui.Combobox(ui.ComboboxConfig{ID: "cb", Name: "cb", Label: "Customer", Options: []ui.ComboboxOption{{Value: "a", Label: "Acme"}}})},
		{"InputGroup", ui.InputGroup(ui.InputGroupConfig{Prepend: render.Text("$"), Input: render.HTML(`<input name="amount" aria-label="Amount">`), Append: render.Text("USD")})},
		{"InputGroupSelect", ui.InputGroup(ui.InputGroupConfig{Prepend: render.Text("Unit"), Input: render.HTML(`<select name="unit" aria-label="Unit"><option>kg</option></select>`)})},
		{"NumberInput", ui.NumberInput(ui.NumberInputConfig{Name: "qty", Label: "Quantity", Min: 0, Max: 99, Value: 1})},
		{"TagInput", ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags", Values: []string{"go"}})},
		{"TimePicker", ui.TimePicker(ui.TimePickerConfig{Name: "at", Label: "Time"})},
		{"PasswordInput", ui.PasswordInput(ui.PasswordInputConfig{Name: "pw", ID: "pw"})},
		{"SearchInput", ui.SearchInput(ui.SearchInputConfig{Name: "q", ID: "q"})},
		{"DatePicker", ui.DatePicker(ui.DatePickerConfig{ID: "due", Label: "Due date", Name: "due_on", Value: "2026-11-05", Endpoint: "/island/due"})},
		{"GlobalSearch", ui.GlobalSearch(ui.GlobalSearchConfig{ID: "gs", Name: "gq", Label: "Search", RPCPath: "/search", SignalName: "results", NoScriptAction: "/search"})},
		{"CommandPalette", render.HTML(`<div data-cui-comp="ui-cmd-palette">` + string(paletteBody) + `</div>`)},
		{"OneTimeCode", ui.OneTimeCode(ui.OneTimeCodeConfig{Field: headless.FieldControl{ID: "otp"}})},
		{"ColorField", ui.ColorField(ui.ColorFieldConfig{Name: "tint", Value: "#38bdf8", SwatchLabel: "Tint"})},
		{"SectionMenuFilter", interactive.SectionMenu(interactive.SectionMenuConfig{Filter: true, Groups: []interactive.SectionGroup{{Label: "Docs", Items: []interactive.SectionItem{{Label: "Intro", Href: "/intro"}}}}})},
	}
	var b strings.Builder
	for _, c := range controls {
		fmt.Fprintf(&b, `<section data-control=%q>%s</section>`, c.name, c.html)
	}
	return b.String()
}

type textControlSize struct {
	Control string  `json:"control"`
	Tag     string  `json:"tag"`
	Size    float64 `json:"size"`
}

type textControlProbe struct {
	Coarse  bool              `json:"coarse"`
	Fine    bool              `json:"fine"`
	Empty   []string          `json:"empty"`
	Sizes   []textControlSize `json:"sizes"`
	Visited int               `json:"visited"`
}

const textControlProbeJS = `(() => { const sizes = [], empty = []; let visited = 0; for (const box of document.querySelectorAll('section[data-control]')) { const els = box.querySelectorAll(` + "`" + textEntry + "`" + `);
		if (els.length === 0) empty.push(box.dataset.control);
		for (const el of els) {
			visited++;
			sizes.push({control: box.dataset.control + (el.className ? " ." + String(el.className).split(" ")[0] : ""), tag: el.tagName.toLowerCase() + (el.type ? "[" + el.type + "]" : ""), size: parseFloat(getComputedStyle(el).fontSize)});
		}
	}
	return {coarse: matchMedia("(pointer: coarse)").matches, fine: matchMedia("(pointer: fine)").matches, empty, sizes, visited};
})()`

func serveTextControlPage(t *testing.T, th style.Theme, body string) string {
	t.Helper()
	css := allKitCSS(th)
	head := "<style>" + th.CSSCustomProperties() + "\n" + css + "</style>"
	return themeTestPageWithHead(t, head, body).URL
}

func measureTextControls(t *testing.T, url string, browser []chromedptest.Option, opts ...chromedp.Action[chromedp.Void]) textControlProbe {
	t.Helper()
	var got textControlProbe
	ctx := chromedptest.Context(t, browser...)
	acts := append(append([]chromedp.Action[chromedp.Void]{}, opts...),
		chromedp.Navigate(url), chromedp.WaitVisible(chromedp.ID(`ready`)), chromedptest.EvalInto(textControlProbeJS, &got))
	chromedptest.MustDo(t, ctx, acts...)
	fatalIf(t, len(got.Empty) > 0, "these controls rendered no text-entry element, so the check proves nothing for them: %v", got.Empty)
	return got
}

func assertTouchFloorSizes(t *testing.T, got textControlProbe, width, height int64) {
	t.Helper()
	fatalIf(t, !got.Coarse, "the touch context reports no coarse pointer, so the check proves nothing: %+v", got)
	for _, s := range got.Sizes {
		mustTrue(t, s.Size >= 16, "%s %s is %vpx at %dx%d on touch, want at least 16px or iOS zooms on focus", s.Control, s.Tag, s.Size, width, height)
	}
	t.Logf("%d text-entry elements checked", got.Visited)
}

func assertDesktopMouseSizes(t *testing.T, got textControlProbe) {
	t.Helper()
	fatalIf(t, !got.Fine, "the desktop context reports no fine pointer, so the check proves nothing: %+v", got)
	large := map[string]bool{"CommandPalette": true, "OneTimeCode": true}
	for _, s := range got.Sizes {
		name, _, _ := strings.Cut(s.Control, " ")
		if large[name] {
			mustTrue(t, s.Size >= 16, "%s %s is %vpx on a desktop mouse, want its 16px floor", s.Control, s.Tag, s.Size)
			continue
		}
		mustTrue(t, s.Size == 14, "%s %s is %vpx on a desktop mouse, want the dense 14px", s.Control, s.Tag, s.Size)
	}
}

func TestTextControlsFloorAt16pxInChrome(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	body := textControlPage(t)
	standard := serveTextControlPage(t, theme.Default(), body)
	compactTheme := theme.Default()
	compactTheme.Typography.Base.Value = "0.8125rem"
	compactTheme.Typography.SM.Value = "0.75rem"
	compact := serveTextControlPage(t, compactTheme, body)
	touch := chromedptest.Send(emulation.SetTouchEmulationEnabled, emulation.SetTouchEmulationEnabledParams{Enabled: true, MaxTouchPoints: 5})
	coarseMedia := chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{{Name: "pointer", Value: "coarse"}}}))
	})
	mouseBrowser := []chromedptest.Option{chromedptest.AllocatorOptions(chromedp.Flag("blink-settings", "primaryPointerType=4,availablePointerTypes=4,primaryHoverType=2,availableHoverTypes=2"))}
	for _, tc := range []struct {
		name          string
		url           string
		width, height int64
	}{
		{"iPhone portrait", standard, 390, 844},
		{"iPhone landscape", standard, 932, 430},
		{"iPad", standard, 820, 1180},
		{"compact theme, iPhone landscape", compact, 932, 430},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := measureTextControls(t, tc.url, nil, chromedp.EmulateViewport(tc.width, tc.height), touch, coarseMedia)
			assertTouchFloorSizes(t, got, tc.width, tc.height)
		})
	}
	t.Run("desktop mouse", func(t *testing.T) {
		got := measureTextControls(t, standard, mouseBrowser, chromedp.EmulateViewport(1280, 800))
		assertDesktopMouseSizes(t, got)
	})
}

func TestAutogrowStopsAtMostOfTheScreen(t *testing.T) {
	chromedptest.Parallel(t)
	box := func(id string, lines int) string {
		return string(ui.TextArea(ui.TextAreaConfig{Name: id, Label: id, ID: id, Autogrow: true, Value: strings.Repeat("a line of the log\n", lines)}))
	}
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	ctx := moduleTestCtxURL(t, themeTestPageWithHead(t, kitSheets(), box("short", 6)+box("long", 400)).URL)
	mustPollJS(t, ctx, moduleLoaded("textarea"), "the textarea module never loaded")
	state := `(function(){var s=document.getElementById('short'),l=document.getElementById('long');` +
		`return [s.scrollHeight<=s.clientHeight, s.clientHeight>100, l.scrollHeight>l.clientHeight, l.offsetHeight<=Math.ceil(innerHeight*0.6)].join();})()`
	if !pollJS(ctx, state+`==='true,true,true,true'`) {
		t.Errorf("[short shows whole, has grown, long scrolls, stops at 60vh] = %s", evalString(ctx, state))
	}
}

func TestUploadStatusIsOutOfSight(t *testing.T) {
	chromedptest.Parallel(t)
	body := string(ui.FileUpload(ui.FileUploadConfig{Name: "one", Label: "One"})) + string(ui.FileDropzone(ui.FileDropzoneConfig{Name: "two", Label: "Two"}))
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	ctx := moduleTestCtxURL(t, themeTestPageWithHead(t, kitSheets(), body).URL)
	state := `(function(){return [...document.querySelectorAll('[data-hui-drop-status]')].map(function(s){s.textContent='1 file chosen: plan.pdf';` +
		`return s.offsetWidth+'x'+s.offsetHeight+getComputedStyle(s).display;}).join();})()`
	if !pollJS(ctx, state+`==='1x1block,1x1block'`) {
		t.Errorf("the status sentences measure %s, want one hidden pixel each that is still read", evalString(ctx, state))
	}
}

const pickerState = `		(() => { const cls = [...document.documentElement.classList].filter(c => c.startsWith('cui-theme-')).join(' ');
		const primary = getComputedStyle(document.documentElement).getPropertyValue('--color-primary').trim().toLowerCase(); const on = document.querySelector('[data-hui-theme-pick][aria-checked="true"]');
		return cls + '|' + primary + '|' + (on ? on.getAttribute('data-hui-theme-pick') : '<none>'); })()`

func TestThemePickerSwitchesThePage(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	base := style.DefaultTheme()
	base.Colors.Primary = style.Color{Name: "primary", Value: "#111111"}
	base.DarkColors = map[string]string{"primary": "#eeeeee"}
	alt := style.DefaultTheme()
	alt.Colors.Primary = style.Color{Name: "primary", Value: "#00aa00"}
	alt.DarkColors = map[string]string{"primary": "#aaffaa"}
	ref := style.RegisterThemeOverride(alt)
	cls := ref.Class()
	lite := style.DefaultTheme()
	lite.Colors.Primary = style.Color{Name: "primary", Value: "#0000aa"}
	liteRef := style.RegisterThemeOverride(lite)
	liteCls := liteRef.Class()
	head := "<style>" + base.CSSCustomProperties() + "\n" + style.ThemeOverrideCSS(ref.Hash(), alt) + "\n" +
		style.ThemeOverrideCSS(liteRef.Hash(), lite) + "</style>" +
		colorSchemeScript(t)
	body := `<script>window.__boot = document.documentElement.className;</script>` +
		string(ui.ThemePicker(ui.ThemePickerConfig{ID: "tp", Themes: []ui.ThemeChoice{{Label: testPhrase("Alt"), Theme: ref}, {Label: testPhrase("Lite"), Theme: liteRef}}}))
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, prefersScheme("light"))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the picker never loaded headless-navigation")
	want := func(step, state string) {
		t.Helper()
		if !pollJS(ctx, pickerState+` === `+strconv.Quote(state)) {
			t.Fatalf("%s: class|primary|checked = %q, want %q", step, evalString(ctx, pickerState), state)
		}
	}
	run := func(js string) {
		t.Helper()
		mustExecJS(t, ctx, js)
	}
	reload := func() {
		t.Helper()
		chromedptest.MustDo(t, ctx, chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`ready`)))
	}
	want("fresh profile", "|#111111|")
	run(`document.querySelector('[data-hui-theme-pick="` + cls + `"]').click()`)
	want("after picking Alt", cls+"|#00aa00|"+cls)
	run(`window.__gofastr_colorScheme.set('dark')`)
	want("Alt in dark mode", cls+"|#aaffaa|"+cls)
	reload()
	mustEq(t, evalString(ctx, `window.__boot`), cls)
	want("Alt after reload", cls+"|#aaffaa|"+cls)

	run(`document.querySelector('[data-hui-theme-pick="` + liteCls + `"]').click()`)
	want("light-only Lite in dark mode", liteCls+"|#0000aa|"+liteCls)

	run(`document.querySelector('[data-hui-theme-pick=""]').click()`)
	want("back to Default", "|#eeeeee|")
	mustEq(t, evalString(ctx, `String(localStorage.getItem('gofastr.theme'))`), "null")
	run(`localStorage.setItem('gofastr.theme', 'evil')`)
	reload()
	mustEq(t, evalString(ctx, `document.documentElement.className`), "")
}

func TestThemePickerStaleStoreShowsDefault(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	base := style.DefaultTheme()
	alt := style.DefaultTheme()
	alt.Colors.Primary = style.Color{Name: "primary", Value: "#00aa00"}
	ref := style.RegisterThemeOverride(alt)
	head := "<style>" + base.CSSCustomProperties() + "\n" + style.ThemeOverrideCSS(ref.Hash(), alt) + "</style>" +
		colorSchemeScript(t)
	body := string(ui.ThemePicker(ui.ThemePickerConfig{ID: "tp", Themes: []ui.ThemeChoice{{Label: testPhrase("Alt"), Theme: ref}}}))
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, prefersScheme("light"))
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`localStorage.setItem('gofastr.theme', 'cui-theme-0123abcd')`),
		chromedp.Reload(), chromedp.WaitVisible(chromedp.ID(`ready`)))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the picker never loaded headless-navigation")
	const state = `		(() => { const on = [...document.querySelectorAll('[data-hui-theme-pick][aria-checked="true"]')]; return on.map(o => JSON.stringify(o.getAttribute('data-hui-theme-pick')) + ':' + o.getAttribute('tabindex')).join(',');
		})()`
	if !pollJS(ctx, state+` === '"":0'`) {
		t.Fatalf("stale stored theme: checked options = %s, want only Default, as the Tab stop", evalString(ctx, state))
	}
}

func TestThemePickerArrowKeysPick(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	base := style.DefaultTheme()
	alt := style.DefaultTheme()
	alt.Colors.Primary = style.Color{Name: "primary", Value: "#00aa00"}
	ref := style.RegisterThemeOverride(alt)
	cls := ref.Class()
	head := "<style>" + base.CSSCustomProperties() + "\n" + style.ThemeOverrideCSS(ref.Hash(), alt) + "</style>" +
		colorSchemeScript(t)
	body := string(ui.ThemePicker(ui.ThemePickerConfig{ID: "tp", Themes: []ui.ThemeChoice{{Label: testPhrase("Alt"), Theme: ref}}}))
	srv := themeTestPageWithHead(t, head, body)
	ctx := moduleTestCtxURL(t, srv.URL, prefersScheme("light"))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the picker never loaded headless-navigation")
	const state = `		(() => { const on = document.querySelector('[data-hui-theme-pick][aria-checked="true"]'); const f = document.activeElement; return (on ? on.getAttribute('data-hui-theme-pick') : '<none>') + '|' +
		(f && f.hasAttribute('data-hui-theme-pick') ? f.getAttribute('data-hui-theme-pick') : '<none>'); })()`
	press := func(key, want string) {
		t.Helper()
		chromedptest.MustDo(t, ctx, chromedp.KeyEvent(key))
		if !pollJS(ctx, state+` === `+strconv.Quote(want)) {
			t.Fatalf("after %q: checked|focused = %q, want %q", key, evalString(ctx, state), want)
		}
	}
	chromedptest.MustDo(t, ctx, chromedp.Focus(chromedp.CSS(`[data-hui-theme-pick=""]`)))
	press(kb.ArrowRight, cls+"|"+cls)
	press(kb.ArrowRight, "|") // wraps to Default
	press(kb.ArrowLeft, cls+"|"+cls)
	press(kb.Home, "|")
	press(kb.End, cls+"|"+cls)
}

func TestThemePickerFitsANarrowRow(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	th := theme.Default()
	var choices []ui.ThemeChoice
	var overrides strings.Builder
	for i, label := range []string{"Brutalist high contrast", "Solarized evening", "Paper", "Midnight ocean", "Forest canopy"} {
		alt := style.DefaultTheme()
		alt.Colors.Primary = style.Color{Name: "primary", Value: fmt.Sprintf("#0%d6a3%d", i, i)}
		ref := style.RegisterThemeOverride(alt)
		overrides.WriteString(style.ThemeOverrideCSS(ref.Hash(), alt))
		choices = append(choices, ui.ThemeChoice{Label: testPhrase(label), Theme: ref})
	}
	css := allKitCSS(th)
	head := `<meta name="viewport" content="width=device-width, initial-scale=1">` +
		"<style>" + th.CSSCustomProperties() + "\n" + overrides.String() + "\n" + css + "</style>" + colorSchemeScript(t)
	srv := themeTestPageWithHead(t, head, string(ui.ThemePicker(ui.ThemePickerConfig{ID: "tp", Themes: choices})))
	ctx := moduleTestCtxURL(t, srv.URL, chromedp.EmulateViewport(360, 640), prefersScheme("light"))
	mustPollJS(t, ctx, moduleLoaded("headless-navigation"), "the picker never loaded headless-navigation")
	shot := func(name string) {
		t.Helper()
		var png []byte
		chromedptest.MustDo(t, ctx, chromedp.Sleep(400*time.Millisecond), chromedptest.Into(&png, chromedp.FullScreenshot(100)))
		mustNoErr(t, os.WriteFile(filepath.Join(t.ArtifactDir(), name), png, 0o600))
	}
	geom := `(() => { const tp = document.getElementById('tp').getBoundingClientRect(); const el = document.getElementById('tp'); return [document.documentElement.scrollWidth <= window.innerWidth, tp.right <= window.innerWidth, el.scrollWidth > el.clientWidth].join(','); })()`
	if got := evalString(ctx, geom); got != "true,true,true" {
		t.Fatalf("page fits, picker fits, track scrolls = %s, want true,true,true", got)
	}
	shot("picker-narrow-light.png")
	mustExecJS(t, ctx, `window.__gofastr_colorScheme.set('dark')`)
	shot("picker-narrow-dark.png")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('#tp [aria-checked="true"]').focus()`), chromedp.KeyEvent(kb.End))
	inView := `		(() => { const tp = document.getElementById('tp').getBoundingClientRect(); const opts = document.querySelectorAll('#tp [role="radio"]'); const last = opts[opts.length - 1]; const r = last.getBoundingClientRect();
		return document.activeElement === last && r.left >= tp.left - 1 && r.right <= tp.right + 1; })()`
	fatalIf(t, !pollJS(ctx, inView), "End left the last option out of the track's view")
	shot("picker-narrow-end.png")
}

func TestThemeToggleIconVariantCyclesScheme(t *testing.T) {
	chromedptest.Parallel(t)
	srv := themeToggleTestPage(t, string(ui.ThemeToggle(ui.ThemeToggleConfig{Variant: ui.ThemeToggleIcon, ID: "tt-icon"})))
	ctx := chromedptest.Context(t)
	var before, after string
	chromedptest.MustDo(t, ctx,
		prefersScheme("light"),
		chromedp.Navigate(srv.URL), chromedp.WaitVisible(chromedp.ID(`tt-icon`)),
		chromedptest.EvalInto(`String(document.documentElement.getAttribute('data-color-scheme'))`, &before), chromedp.Click(chromedp.ID(`tt-icon`)),
		chromedp.Sleep(300*time.Millisecond), chromedptest.EvalInto(`String(document.documentElement.getAttribute('data-color-scheme'))`, &after),
	)
	mustTrue(t, after == "dark", "clicking the icon toggle set data-color-scheme=%q (was %q), want \"dark\": the cycle click did nothing — the button lacks the marker that loads the module which handles it", after, before)
}

func TestChoiceIDsSurviveSlugClashes(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := render.WithIDScope(context.Background())
	markup := ui.RadioGroup(ui.RadioGroupConfig{Name: "language", Legend: "Radio language", Help: "Choose one", Options: []ui.RadioGroupOption{{Value: "C", Label: "C"}, {Value: "C++", Label: "C++"}, {Value: "C#", Label: "C#"}}}) + ui.CheckboxGroup(ui.CheckboxGroupConfig{Name: "languages", Legend: "Checkbox languages", Help: "Choose some", Options: []ui.CheckboxGroupOption{{Value: "C", Label: "C"}, {Value: "C++", Label: "C++"}, {Value: "C#", Label: "C#"}}})
	for _, value := range []string{"C", "C++", "C#"} {
		markup += ui.Radio(ui.ToggleConfig{Ctx: ctx, Name: "standalone", Value: value, Label: value, Help: "Own hint"})
	}
	server := menuTriggerAxeServer(t, string(markup))
	browser := axetest.NewBrowser(t)
	page, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var valid bool
	chromedptest.MustDo(t, page, chromedp.Navigate(server.URL+"/"), chromedptest.EvalInto(`		(() => { const controls = [...document.querySelectorAll('input')]; const ids = [...document.querySelectorAll('[id]')].map(node => node.id);
		return controls.length === 9 && new Set(ids).size === ids.length && controls.every(control => { const label = control.closest('label'); label.click();
		const descriptions = (control.getAttribute('aria-describedby') || '').split(' ').filter(Boolean); return document.getElementById(control.id) === control && document.activeElement === control &&
		descriptions.every(id => label.contains(document.getElementById(id))); }); })()`, &valid))
	fatalIf(t, !valid, "punctuation-equivalent choices share IDs or description targets")
}

func TestChoiceFamiliesStayScoped(t *testing.T) {
	chromedptest.Parallel(t)
	ctx := render.WithIDScope(context.Background())
	group := ui.RadioGroupConfig{Ctx: ctx, ID: "language-group", Name: "language", Legend: "Languages", Help: "Choose one", Options: []ui.RadioGroupOption{{Value: "C", Label: "C"}, {Value: "C++", Label: "C++"}}}
	markup := ui.RadioGroup(group)
	group.ID = ""
	markup += ui.RadioGroup(group)
	markup += ui.Checkbox(ui.ToggleConfig{Ctx: ctx, Name: "language-group-0", Label: "Other"})
	markup += ui.Switch(ui.ToggleConfig{Ctx: ctx, Name: "toggle", Label: "First switch", Help: "First hint"})
	markup += ui.Switch(ui.ToggleConfig{Ctx: ctx, Name: "toggle", Label: "Second switch", Help: "Second hint"})
	server := menuTriggerAxeServer(t, string(markup))
	browser := axetest.NewBrowser(t)
	page, cancel := axetest.NewTab(t, browser)
	defer cancel()
	var valid bool
	chromedptest.MustDo(t, page, chromedp.Navigate(server.URL+"/"), chromedptest.EvalInto(`		(() => { const ids = [...document.querySelectorAll('[id]')].map(node => node.id); const switches = [...document.querySelectorAll('input[role="switch"]')];
		return new Set(ids).size === ids.length && document.querySelector('fieldset').id === 'language-group' &&
		switches.length === 2 && switches.every(control => control.getAttribute('aria-describedby') === control.id + '-hint' && !!document.getElementById(control.id + '-hint')); })()`, &valid))
	fatalIf(t, !valid, "group, leaf or switch descriptions escaped their scoped ID family")
}

func TestTreeIconsCompactAndCSSContract(t *testing.T) {
	t.Parallel()
	unsizedSVG := render.HTML(`<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/></svg>`)
	customCaret := render.HTML(`<svg viewBox="0 0 16 16"><path d="M5 3l6 5-6 5z"/></svg>`)
	defHTML := string(ui.Tree(ui.TreeConfig{
		ID: "t-default", Label: "Default tree",
		Items: []ui.TreeItem{
			{ID: "dir-a", Label: "app", Icon: unsizedSVG, Expanded: true, Children: []ui.TreeItem{{ID: "file-a", Label: "main.go", Href: "#main", Icon: unsizedSVG}}},
		},
	}))
	mustContainS(t, defHTML, `class="fui-tree__toggle"`, `class="fui-icon"`, `<span aria-hidden="true" class="fui-tree__icon"><svg viewBox="0 0 24 24">`)
	compactOut := ui.Tree(ui.TreeConfig{
		ID: "t-compact", Label: "Compact tree", Compact: true, ToggleIcon: customCaret,
		Items: []ui.TreeItem{{ID: "dir-b", Label: "docs", Children: []ui.TreeItem{{ID: "file-b", Label: "index.md"}}}},
	})
	compactHTML := string(compactOut)
	mustContainS(t, compactHTML, "fui-tree--compact", `<path d="M5 3l6 5-6 5z"/>`)
	mustNotContainS(t, compactHTML, `class="fui-icon"`)
	css := ui.ComponentCSS(compactOut, theme.Default())
	mustContainS(t, css, "--ui-tree-row-height", "--ui-tree-row-padding-x", "--ui-tree-row-padding-y", "--ui-tree-indent", "--ui-tree-gap", "--ui-tree-icon-size", "--ui-tree-guide-color", ".fui-tree--compact", ".fui-tree__icon :where(svg", ".fui-tree__toggle :where(svg", ":not([aria-expanded])")
}

func TestTreeVisualHierarchyAndSVGContainment(t *testing.T) {
	chromedptest.Parallel(t)
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	unsizedSVG := render.HTML(`<svg viewBox="0 0 24 24" fill="currentColor"><rect x="3" y="4" width="18" height="16" rx="2"/></svg>`)
	oversizedSVG := render.HTML(`<svg width="96" height="96" viewBox="0 0 24 24" fill="currentColor"><circle cx="12" cy="12" r="10"/></svg>`)
	unsizedCaret := render.HTML(`<svg viewBox="0 0 16 16" fill="currentColor"><path d="M5 3l6 5-6 5z"/></svg>`)
	body := render.Join(
		ui.Tree(ui.TreeConfig{
			ID: "tree-default", Label: "Files",
			Items: []ui.TreeItem{
				{
					ID: "node-app", Label: "app", Icon: unsizedSVG, Expanded: true,
					Children: []ui.TreeItem{
						{
							ID: "node-screens", Label: "screens", Icon: oversizedSVG, Expanded: true,
							Children: []ui.TreeItem{{ID: "node-home", Label: "home.go", Href: "#home", Icon: unsizedSVG}},
						},
						{ID: "node-readme", Label: "README.md", Href: "#readme", Icon: unsizedSVG},
					},
				},
			},
		}),
		ui.Tree(ui.TreeConfig{
			ID: "tree-compact", Label: "Compact files", Compact: true, ToggleIcon: unsizedCaret,
			Items: []ui.TreeItem{
				{ID: "c-app", Label: "app", Icon: unsizedSVG, Expanded: true, Children: []ui.TreeItem{{ID: "c-main", Label: "main.go", Href: "#main", Icon: unsizedSVG}}},
			},
		}),
	)
	th := theme.Default()
	css := th.CSSCustomProperties() + ui.ComponentCSS(body, th)
	doc := `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><style>` + css + `</style></head><body style="margin:0;padding:16px;font-family:system-ui,sans-serif;">` + string(body) + `<span id="ready">ok</span></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)
	const measureJS = `		(() => { const rect = (sel) => document.querySelector(sel).getBoundingClientRect(); return { appLeft: rect('#node-app > .fui-tree__row > .fui-tree__label').left,
		screensLeft: rect('#node-screens > .fui-tree__row > .fui-tree__label').left, homeLeft: rect('#node-home > .fui-tree__row > .fui-tree__label').left,
		readmeLeft: rect('#node-readme > .fui-tree__row > .fui-tree__label').left, appIconW: rect('#node-app > .fui-tree__row > .fui-tree__icon svg').width,
		appIconH: rect('#node-app > .fui-tree__row > .fui-tree__icon svg').height, screensIconW: rect('#node-screens > .fui-tree__row > .fui-tree__icon svg').width,
		screensIconH: rect('#node-screens > .fui-tree__row > .fui-tree__icon svg').height, compactCaretW: rect('#c-app > .fui-tree__row > .fui-tree__toggle svg').width,
		compactCaretH: rect('#c-app > .fui-tree__row > .fui-tree__toggle svg').height, defaultRowH: rect('#node-home > .fui-tree__row').height, compactRowH: rect('#c-main > .fui-tree__row').height,
		horizontalScroll: document.documentElement.scrollWidth > window.innerWidth, }; })()`
	for _, tc := range []struct {
		name     string
		emulate  chromedp.Action[chromedp.Void]
		checkRow func(t *testing.T, m treeGeometryMetrics)
	}{
		{
			name:    "desktop-fine-pointer",
			emulate: chromedp.EmulateViewport(1280, 900),
			checkRow: func(t *testing.T, m treeGeometryMetrics) {
				failIf(t, !(m.CompactRowH < m.DefaultRowH), "expected compact row height (%.1f) < default row height (%.1f)", m.CompactRowH, m.DefaultRowH)
			},
		},
		{
			name:    "mobile-coarse-pointer",
			emulate: chromedp.EmulateViewport(390, 844, chromedp.EmulateMobile, chromedp.EmulateTouch),
			checkRow: func(t *testing.T, m treeGeometryMetrics) {
				mustTrue(t, m.DefaultRowH >= 43.5, "expected coarse-pointer touch row height >= 44px, got %.1f", m.DefaultRowH)
				mustTrue(t, m.CompactRowH >= 43.5, "expected coarse-pointer compact touch row height >= 44px, got %.1f", m.CompactRowH)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := moduleTestCtxURL(t, srv.URL, tc.emulate)
			var m treeGeometryMetrics
			chromedptest.MustDo(t, ctx, chromedptest.EvalInto(measureJS, &m))
			assertTreeHierarchyAndContainment(t, m)
			tc.checkRow(t, m)
		})
	}
}

type treeGeometryMetrics struct {
	AppLeft          float64 `json:"appLeft"`
	ScreensLeft      float64 `json:"screensLeft"`
	HomeLeft         float64 `json:"homeLeft"`
	ReadmeLeft       float64 `json:"readmeLeft"`
	AppIconW         float64 `json:"appIconW"`
	AppIconH         float64 `json:"appIconH"`
	ScreensIconW     float64 `json:"screensIconW"`
	ScreensIconH     float64 `json:"screensIconH"`
	CompactCaretW    float64 `json:"compactCaretW"`
	CompactCaretH    float64 `json:"compactCaretH"`
	DefaultRowH      float64 `json:"defaultRowH"`
	CompactRowH      float64 `json:"compactRowH"`
	HorizontalScroll bool    `json:"horizontalScroll"`
}

func assertTreeHierarchyAndContainment(t *testing.T, m treeGeometryMetrics) {
	t.Helper()
	failIf(t, !(m.ScreensLeft > m.AppLeft+8), "child branch 'screens' (%.1f) should indent clearly right of parent 'app' (%.1f)", m.ScreensLeft, m.AppLeft)
	failIf(t, !(m.HomeLeft > m.ScreensLeft+8), "child leaf 'home.go' (%.1f) should indent clearly right of parent 'screens' (%.1f)", m.HomeLeft, m.ScreensLeft)
	mustTrue(t, math.Abs(m.ReadmeLeft-m.ScreensLeft) <= 1.0, "sibling leaf 'README.md' (%.1f) should align with sibling branch 'screens' (%.1f)", m.ReadmeLeft, m.ScreensLeft)
	for label, dim := range map[string]float64{
		"unsized icon width": m.AppIconW, "unsized icon height": m.AppIconH, "oversized icon width": m.ScreensIconW, "oversized icon height": m.ScreensIconH,
	} {
		failIf(t, dim < 15.5 || dim > 16.5, "%s = %.1fpx, want 16px (no blow-up or collapse)", label, dim)
	}
	failIf(t, m.CompactCaretW < 13.5 || m.CompactCaretW > 14.5 || m.CompactCaretH < 13.5 || m.CompactCaretH > 14.5, "unsized custom ToggleIcon = %.1fx%.1fpx, want ~14x14px", m.CompactCaretW, m.CompactCaretH)
	mustTrue(t, !m.HorizontalScroll, "tree caused horizontal overflow")
}

func allKitCSS(th style.Theme) string {
	var css strings.Builder
	for _, e := range registry.All() {
		css.WriteString(e.CSSFor(th))
		css.WriteByte('\n')
	}
	return css.String()
}

func kitHead(t *testing.T, anchorPositioning bool) string {
	t.Helper()
	th := theme.Default()
	sheet := allKitCSS(th)
	if !anchorPositioning {
		sheet = withoutBlock(t, sheet, "@supports (anchor-scope: --x) and (position-area: top) {")
	}
	return "<style>" + th.CSSCustomProperties() + "\n" + sheet + "</style>"
}

func matchingCloseBrace(s string, from int) int {
	depth := 0
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func withoutBlock(t *testing.T, css, head string) string {
	t.Helper()
	if !strings.Contains(css, head) {
		t.Fatalf("the sheet has no %q block", head)
	}
	for {
		at := strings.Index(css, head)
		if at < 0 {
			return css
		}
		end := matchingCloseBrace(css, at)
		if end < 0 {
			t.Fatalf("the %q block never closes", head)
		}
		css = css[:at] + css[end+1:]
	}
}

func themeToggleTestPage(t *testing.T, body string, extra ...func(mux *http.ServeMux)) *httptest.Server {
	t.Helper()
	return themeTestPageWithHead(t, "", body, extra...)
}

func themeTestPageWithHead(t *testing.T, head, body string, extra ...func(mux *http.ServeMux)) *httptest.Server {
	t.Helper()
	js, err := runtime.RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	block := runtime.BehaviorsJSON()
	if block == nil {
		t.Fatal("runtime.BehaviorsJSON returned nil")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		w.Write([]byte(js))
	})
	mux.HandleFunc("/__gofastr/runtime/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/__gofastr/runtime/"), ".js")
		w.Header().Set("Content-Type", "application/javascript")
		if src, ok := runtime.Module(name); ok {
			w.Write([]byte(src))
			return
		}
		http.NotFound(w, r)
	})
	for _, add := range extra {
		add(mux)
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head>%s`+
			`<script type="application/json" id="gofastr-behaviors">%s</script></head><body>`+
			`<main role="main"><span id="ready">ready</span>%s</main>`+
			`<script src="/__gofastr/runtime.js"></script></body></html>`, head, block, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func moduleTestCtx(t *testing.T, body string, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	return moduleTestCtxMux(t, body, nil, pre...)
}

func moduleTestCtxMux(t *testing.T, body string, extra func(mux *http.ServeMux), pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	var adds []func(mux *http.ServeMux)
	if extra != nil {
		adds = append(adds, extra)
	}
	srv := themeToggleTestPage(t, body, adds...)
	return moduleTestCtxURL(t, srv.URL, pre...)
}

func moduleTestCtxURL(t *testing.T, url string, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t)
	actions := append(append([]chromedp.Action[chromedp.Void]{}, pre...),
		chromedp.Navigate(url),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
	)
	chromedptest.MustDo(t, ctx, actions...)
	return ctx
}

func kitStyleTag(extraCSS string) string {
	th := theme.Default()
	return "<style>" + th.CSSCustomProperties() + "\n" + allKitCSS(th) + "\n" + extraCSS + "</style>"
}

func openKitPage(t *testing.T, body string, w, h int64, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	return openKitPageWithHead(t, "", body, w, h, pre...)
}

func openKitPageCSS(t *testing.T, extraCSS, body string, w, h int64, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	return openKitPageWithHead(t, "<style>"+extraCSS+"</style>", body, w, h, pre...)
}

func openKitPageWithHead(t *testing.T, extraHead, body string, w, h int64, pre ...chromedp.Action[chromedp.Void]) context.Context {
	t.Helper()
	if testing.Short() {
		t.Skip("browser E2E disabled in short mode")
	}
	srv := themeTestPageWithHead(t, kitHead(t, true)+extraHead, body)
	acts := append([]chromedp.Action[chromedp.Void]{chromedp.EmulateViewport(w, h)}, pre...)
	return moduleTestCtxURL(t, srv.URL, acts...)
}

func mustExecJS(t *testing.T, ctx context.Context, js string) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](js))
}

func prefersScheme(scheme string) chromedp.Action[chromedp.Void] {
	return chromedptest.Send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{Features: []*emulation.MediaFeature{
		{Name: "prefers-color-scheme", Value: scheme},
	}})
}

func emulateFocus() chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		return chromedp.Do(ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
	})
}

func pollJS(ctx context.Context, js string) bool {
	for range 40 {
		var v bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &v)); err == nil && v {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func mustPollJS(t *testing.T, ctx context.Context, js, msg string) {
	t.Helper()
	if !pollJS(ctx, js) {
		t.Fatal(msg)
	}
}

func evalString(ctx context.Context, js string) string {
	var s string
	_ = chromedp.Do(ctx, chromedptest.EvalInto(js, &s))
	return s
}

func evalJS(t *testing.T, ctx context.Context, js string, out any) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(js, out))
}

func evalInto[T any](t *testing.T, ctx context.Context, js string) T {
	t.Helper()
	var out T
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(js, &out))
	return out
}

func evalStr(t *testing.T, ctx context.Context, js string) string {
	t.Helper()
	return evalInto[string](t, ctx, js)
}

func evalBool(t *testing.T, ctx context.Context, js string) bool {
	t.Helper()
	return evalInto[bool](t, ctx, js)
}

func evalBox(t *testing.T, ctx context.Context, js string) map[string]float64 {
	t.Helper()
	return evalInto[map[string]float64](t, ctx, js)
}

func moduleLoaded(name string) string {
	return `!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['` + name + `'])`
}
