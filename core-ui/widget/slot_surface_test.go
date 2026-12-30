package widget_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/registry"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/widget"
	"github.com/DonaldMurillo/gofastr/core-ui/widget/preset"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
)

func fetchWidgetCSS(t *testing.T, def *widget.Definition) string {
	t.Helper()
	_, css := httpGetOK(t, mountAndServe(t, false, def).URL+def.StylePath)
	return css
}

func ruleBlock(css, sel string) string {
	i := strings.Index(css, sel)
	if i < 0 {
		return ""
	}
	open := strings.Index(css[i:], "{")
	close := strings.Index(css[i:], "}")
	if open < 0 || close < open {
		return ""
	}
	return css[i+open : i+close]
}

func findRuleBlockContaining(css, sel, needle string) string {
	for rest := css; ; {
		i := strings.Index(rest, sel)
		if i < 0 {
			return ""
		}
		if b := ruleBlock(rest[i:], sel); strings.Contains(b, needle) {
			return b
		}
		rest = rest[i+len(sel):]
	}
}

func TestCenterMultiSlotOnePanel(t *testing.T) {
	def := preset.Modal("multi-slot-probe").
		Slot("header", stubComponent{`<h2 id="t">t</h2>`}).
		Slot("body", stubComponent{`<p>b</p>`}).
		Slot("footer", stubComponent{`<button>ok</button>`}).Build()
	chrome := widget.RenderChrome(&def)
	if got := strings.Count(chrome, `class="cui-panel"`); got != 1 {
		t.Fatalf("want 1 .cui-panel, got %d:\n%s", got, chrome)
	}
	assertContainsAll(t, "panel", chrome[strings.Index(chrome, `class="cui-panel"`):], "cui-slot-header", "cui-slot-body", "cui-slot-footer")
	if ruleBlock(fetchWidgetCSS(t, &def), ".cui-pos-center > .cui-panel") == "" {
		t.Fatal("missing .cui-pos-center > .cui-panel paint rule")
	}
}

func TestCenterPanelPaintsSurface(t *testing.T) {
	def := preset.Modal("slot-surface-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	block := ruleBlock(fetchWidgetCSS(t, &def), ".cui-pos-center > .cui-panel")
	assertContainsAll(t, "center panel", block,
		minify.ServedCSS("background: var(--color-surface)"), "border-radius:", "padding:",
		"box-shadow:", "max-inline-size:", "max-block-size:", minify.ServedCSS("overflow: auto"))
}

func TestBottomSheetPaintsPanel(t *testing.T) {
	def := preset.BottomSheet("sheet-surface-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	block := findRuleBlockContaining(fetchWidgetCSS(t, &def), minify.ServedCSS(".cui-pos-bottom {"), minify.ServedCSS("background: var(--color-surface)"))
	if block == "" {
		t.Fatal("no .cui-pos-bottom rule paints a surface")
	}
	assertContainsAll(t, "bottom sheet", block,
		minify.ServedCSS("background: var(--color-surface)"), "box-shadow:", "border-radius:",
		"max-block-size:", minify.ServedCSS("overflow: auto"))
}

func TestCenterPanelBareOptOut(t *testing.T) {
	def := preset.Modal("slot-bare-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	css := fetchWidgetCSS(t, &def)
	_, rest, ok := strings.Cut(css, ".cui-pos-center > .cui-panel:not(:has(")
	if !ok {
		t.Fatal("center panel rule missing :not(:has(...)) opt-out")
	}
	sel, _, _ := strings.Cut(rest, "{")
	if !strings.Contains(sel, "> .cui-slot > .cui-slot-bare") {
		t.Errorf("opt-out selector missing .cui-slot-bare: %s", sel)
	}
	for _, gone := range []string{"data-fui-lightbox", "ui-cmd-palette"} {
		if strings.Contains(sel, gone) {
			t.Errorf("opt-out selector still names %q: %s", gone, sel)
		}
	}
}

func TestEdgeDrawerDefaultSlotPadding(t *testing.T) {
	def := preset.Drawer("drawer-pad-probe").Slot("body", stubComponent{`<p>filters</p>`}).Build()
	assertContainsAll(t, "drawer padding", fetchWidgetCSS(t, &def),
		".cui-pos-edge-left > .cui-slot:not(:has(> .cui-slot-bare))",
		".cui-pos-edge-right > .cui-slot:not(:has(> .cui-slot-bare))",
		minify.ServedCSS("padding: var(--spacing-lg)"))
}

func TestCornerPanelsPaintSurface(t *testing.T) {
	for _, tc := range []struct {
		name  string
		def   widget.Definition
		paint bool
	}{
		{"popover", preset.Popover("corner-pop").Slot("body", stubComponent{`<p>hi</p>`}).Build(), true},
		{"floating-panel", preset.FloatingPanel("corner-panel").Slot("body", stubComponent{`<p>hi</p>`}).Build(), true},
		{"toast-stack", preset.ToastStack("corner-toasts").Build(), false},
		{"center-ignores", widget.New("corner-center").Mount(widget.Center).Surface().Slot("body", stubComponent{`<p>hi</p>`}).Build(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := strings.Contains(widget.RenderChrome(&tc.def), "cui-surface"); got != tc.paint {
				t.Fatalf("cui-surface=%v want %v", got, tc.paint)
			}
			assertContainsAll(t, "surface rule", ruleBlock(fetchWidgetCSS(t, &tc.def), ".cui-widget.cui-surface"),
				minify.ServedCSS("background: var(--color-surface)"), "border:", "border-radius:", "box-shadow:", "max-block-size:")
		})
	}
}

func TestPopoverResetAndSlotPadding(t *testing.T) {
	def := preset.Popover("safari-pop-probe").Slot("body", stubComponent{`<p>hello</p>`}).Build()
	css := fetchWidgetCSS(t, &def)
	assertContainsAll(t, "popover reset", ruleBlock(css, ":where(.cui-widget[popover])"),
		minify.ServedCSS("inline-size: auto"), minify.ServedCSS("block-size: auto"))
	slotRule := ruleBlock(css, "[data-cui-widget][data-cui-popover-side] > .cui-slot")
	if !strings.Contains(slotRule, minify.ServedCSS("flex: 0 1 auto")) || strings.Contains(slotRule, "max-block-size:") {
		t.Errorf("popover .cui-slot rule broken:\n%s", slotRule)
	}
	assertContainsAll(t, "popover slot padding", css,
		"[data-cui-widget][data-cui-popover-side] > .cui-slot:not(:has(> .cui-slot-bare))",
		".cui-widget.cui-surface > .cui-slot:not(:has(> .cui-slot-bare))",
		minify.ServedCSS("padding: var(--spacing-lg)"))
}

type stubComponent struct{ html string }

func (s stubComponent) Render() render.HTML { return render.HTML(s.html) }

var _ component.Component = stubComponent{}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func mountAndServe(t *testing.T, withRuntime bool, defs ...*widget.Definition) *httptest.Server {
	t.Helper()
	r := router.New()
	for _, d := range defs {
		widget.Mount(r, d)
	}
	if withRuntime {
		widget.MountRuntime(r)
	}
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func httpGetOK(t *testing.T, rawURL string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(rawURL)
	if err != nil || resp.StatusCode != http.StatusOK {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		t.Fatalf("GET %s: err=%v code=%d", rawURL, err, code)
	}
	return resp, readAll(t, resp)
}

func findCfg(t *testing.T, entries []map[string]any, name string) map[string]any {
	t.Helper()
	for _, e := range entries {
		if cfg, ok := e["cfg"].(map[string]any); ok && cfg["name"] == name {
			return cfg
		}
	}
	t.Fatalf("widget %q not found in registry payload", name)
	return nil
}

func containsDef(defs []*widget.Definition, name string) bool {
	for _, d := range defs {
		if d.Name == name {
			return true
		}
	}
	return false
}

func getState(t *testing.T, def *widget.Definition) (bool, map[string]any) {
	t.Helper()
	srv := mountAndServe(t, false, def)
	resp, body := httpGetOK(t, srv.URL+def.StatePath)
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatal(err)
	}
	return resp.Header.Get("X-Gofastr-Poll-Stop") != "", m
}

func TestBuilderDefaults(t *testing.T) {
	def := widget.New("demo").Build()
	if def.Name != "demo" || def.Position != widget.BottomRight || def.Backdrop {
		t.Errorf("unexpected defaults: %+v", def)
	}
}

func TestSlotsRenderInOrder(t *testing.T) {
	def := widget.New("demo").Slot("header", stubComponent{`<h1>Hello</h1>`}).Slot("body", stubComponent{`<p>World</p>`}).Build()
	if len(def.Slots) != 2 || def.Slots[0].Name != "header" || def.Slots[1].Name != "body" {
		t.Errorf("slot order wrong: %+v", def.Slots)
	}
}

func TestSignalRegistration(t *testing.T) {
	def := widget.New("demo").Signal("count", widget.SignalFunc(func() (any, error) { return 42, nil })).Build()
	if _, ok := def.Signals["count"]; !ok {
		t.Error("signal 'count' not registered")
	}
}

func TestRPCDefaultMethodIsPOST(t *testing.T) {
	def := widget.New("demo").RPC("", "/x", http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).Build()
	if len(def.RPCs) != 1 || def.RPCs[0].Method != "POST" {
		t.Fatalf("RPCs = %+v, want 1 POST", def.RPCs)
	}
}

func TestDeepLinkBuilder(t *testing.T) {
	def := widget.New("user-edit").Hidden().DeepLink("modal", "user-edit").DeepLinkParam("user_id").DeepLinkParam("tab").Build()
	if def.DeepLinkKey != "modal" || def.DeepLinkValue != "user-edit" || len(def.DeepLinkParams) != 2 || def.DeepLinkParams[0] != "user_id" || def.DeepLinkParams[1] != "tab" || !def.Hidden {
		t.Errorf("DeepLink builder mismatch: %+v", def)
	}
}

func TestDeepLinkSurfacesInWidgetList(t *testing.T) {
	def := widget.New("user-edit").Hidden().DeepLink("modal", "user-edit").DeepLinkParam("user_id").Build()
	srv := mountAndServe(t, true, &def)
	_, body := httpGetOK(t, srv.URL+"/__gofastr/widgets")
	for _, want := range []string{`"deepLinkKey":"modal"`, `"deepLinkValue":"user-edit"`, `"deepLinkParams":["user_id"]`} {
		if !strings.Contains(body, want) {
			t.Errorf("widget-list missing %q: %s", want, body)
		}
	}
}

func assertContainsAll(t *testing.T, label, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s missing %q", label, want)
		}
	}
}

func TestMountServesRuntimeStyleStateAndDiscovery(t *testing.T) {
	def := widget.New("kiln-test").
		Slot("header", stubComponent{`<span class="hi">hi</span>`}).
		Signal("page", widget.SignalFunc(func() (any, error) { return "/dashboard", nil })).
		Build()
	srv := mountAndServe(t, true, &def)
	_, rtBody := httpGetOK(t, srv.URL+"/__gofastr/runtime.js")
	assertContainsAll(t, "runtime", rtBody, "window.__gofastr", "_catalogPass", "/__gofastr/widgets")
	_, listBody := httpGetOK(t, srv.URL+"/__gofastr/widgets")
	assertContainsAll(t, "registry", listBody, `"name":"kiln-test"`, `"chromePath":"/core-ui/widget/kiln-test/chrome"`, `"statePath":"/core-ui/widget/kiln-test/state"`)
	if strings.Contains(listBody, `<span class=\"hi\">hi</span>`) {
		t.Error("chrome HTML inlined in registry")
	}
	_, chrome := httpGetOK(t, srv.URL+"/core-ui/widget/kiln-test/chrome")
	assertContainsAll(t, "chrome", chrome, `cui-slot-header`, `<span class="hi">hi</span>`)
	_, style := httpGetOK(t, srv.URL+def.StylePath)
	assertContainsAll(t, "style", style, ".cui-widget", ".cui-pos-bottom-right")
	_, stateBody := httpGetOK(t, srv.URL+def.StatePath)
	var state map[string]any
	if err := json.Unmarshal([]byte(stateBody), &state); err != nil || state["page"] != "/dashboard" {
		t.Fatalf("state=%v err=%v", state, err)
	}
}

func TestMountWiresRPCEndpoint(t *testing.T) {
	called := false
	def := widget.New("demo").RPC("POST", "/demo/click", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		_, _ = w.Write([]byte(`{"ok":true}`))
	})).Build()
	srv := mountAndServe(t, false, &def)
	resp, err := http.Post(srv.URL+"/demo/click", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !called {
		t.Error("RPC handler not invoked")
	}
}

func TestMountBuilderBuildsAndRegisters(t *testing.T) {
	r := router.New()
	widget.MountBuilder(r, widget.New("mb-demo").Hidden())
	srv := httptest.NewServer(r)
	defer srv.Close()
	httpGetOK(t, srv.URL+"/core-ui/widget/mb-demo/style.css")
}

func TestArchContract_RegistryHasNoChromeHTML(t *testing.T) {
	def := widget.New("arch-chrome-test").Hidden().Slot("body", stubComponent{`<p class="distinctive-chrome-text">SHOULD-NOT-BE-IN-REGISTRY</p>`}).Build()
	_, body := httpGetOK(t, mountAndServe(t, true, &def).URL+"/__gofastr/widgets")
	if strings.Contains(body, "SHOULD-NOT-BE-IN-REGISTRY") || strings.Contains(body, "distinctive-chrome-text") {
		t.Error("contract violation: chrome HTML embedded in registry")
	}
}

func TestArchContract_StatePathOmittedWhenNoSignals(t *testing.T) {
	def := widget.New("arch-state-test").Hidden().Slot("body", stubComponent{`<p>x</p>`}).Build()
	_, body := httpGetOK(t, mountAndServe(t, true, &def).URL+"/__gofastr/widgets")
	var entries []map[string]any
	if err := json.Unmarshal([]byte(body), &entries); err != nil {
		t.Fatal(err)
	}
	if _, present := findCfg(t, entries, "arch-state-test")["statePath"]; present {
		t.Error("statePath should be omitted when widget has no signals")
	}
}

func TestArchContract_StatePathEmittedWhenSignalsExist(t *testing.T) {
	def := widget.New("arch-state-emitted").Hidden().Slot("body", stubComponent{`<p>x</p>`}).Signal("count", widget.SignalFunc(func() (any, error) { return 0, nil })).Build()
	_, body := httpGetOK(t, mountAndServe(t, true, &def).URL+"/__gofastr/widgets")
	assertContainsAll(t, "registry", body, `"statePath":"/core-ui/widget/arch-state-emitted/state"`)
}

func TestArchContract_ChromeEndpointServesRenderedHTML(t *testing.T) {
	const marker = `MARKER-distinct-chrome-content-xyz789`
	def := widget.New("arch-chrome-endpoint").Hidden().Slot("body", stubComponent{`<p class="x">` + marker + `</p>`}).Build()
	resp, body := httpGetOK(t, mountAndServe(t, false, &def).URL+"/core-ui/widget/arch-chrome-endpoint/chrome")
	if !strings.Contains(body, marker) || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Errorf("chrome endpoint mismatch: ct=%q body=%s", resp.Header.Get("Content-Type"), body)
	}
}

func TestArchContract_RegistryExposesChromePath(t *testing.T) {
	def := widget.New("arch-cpath").Slot("body", stubComponent{`<p>x</p>`}).Build()
	_, body := httpGetOK(t, mountAndServe(t, true, &def).URL+"/__gofastr/widgets")
	assertContainsAll(t, "registry", body, `"chromePath":"/core-ui/widget/arch-cpath/chrome"`)
}

func TestArchContract_RegistryExposesDeepLinkMetadata(t *testing.T) {
	def := widget.New("arch-deeplink").Hidden().DeepLink("modal", "user-edit").DeepLinkParam("user_id").DeepLinkParam("tab").Slot("body", stubComponent{`<p>x</p>`}).Build()
	_, body := httpGetOK(t, mountAndServe(t, true, &def).URL+"/__gofastr/widgets")
	assertContainsAll(t, "registry", body, `"deepLinkKey":"modal"`, `"deepLinkValue":"user-edit"`, `"deepLinkParams":["user_id","tab"]`)
}

func TestArchContract_HiddenWidgetsStillRegistered(t *testing.T) {
	def := widget.New("arch-hidden").Hidden().Slot("body", stubComponent{`<p>x</p>`}).Build()
	_, body := httpGetOK(t, mountAndServe(t, true, &def).URL+"/__gofastr/widgets")
	assertContainsAll(t, "registry", body, `"name":"arch-hidden"`, `"hidden":true`)
}

func TestArchContract_AllForSSRReturnsRegisteredWidgets(t *testing.T) {
	def := widget.New("arch-all-for-ssr").Slot("body", stubComponent{`<p>x</p>`}).Build()
	widget.Mount(router.New(), &def)
	if !containsDef(widget.AllForSSR(), "arch-all-for-ssr") {
		t.Error("AllForSSR missing registered widget")
	}
}

func assertCatalogPages(t *testing.T, srv *httptest.Server, name string, match, reject []string) {
	t.Helper()
	for _, p := range match {
		if _, body := httpGetOK(t, srv.URL+"/__gofastr/widgets?page="+p); !strings.Contains(body, `"name":"`+name+`"`) {
			t.Errorf("%s missing on %s", name, p)
		}
	}
	for _, p := range reject {
		if _, body := httpGetOK(t, srv.URL+"/__gofastr/widgets?page="+p); strings.Contains(body, `"name":"`+name+`"`) {
			t.Errorf("%s leaked on %s", name, p)
		}
	}
}

func TestArchContract_GlobalWidgetAvailableEverywhere(t *testing.T) {
	def := widget.New("arch-global-scope").Hidden().Slot("body", stubComponent{`<p>x</p>`}).Build()
	assertCatalogPages(t, mountAndServe(t, true, &def), "arch-global-scope", []string{"/", "/anywhere", "/deep/nested"}, nil)
}

func TestArchContract_ExactPageScoping(t *testing.T) {
	def := widget.New("arch-exact-scope").Hidden().Pages("/foo").Slot("body", stubComponent{`<p>x</p>`}).Build()
	assertCatalogPages(t, mountAndServe(t, true, &def), "arch-exact-scope", []string{"/foo"}, []string{"/bar"})
}

func TestArchContract_PrefixPageScoping(t *testing.T) {
	def := widget.New("arch-prefix-scope").Hidden().PagesPrefix("/components/").Slot("body", stubComponent{`<p>x</p>`}).Build()
	assertCatalogPages(t, mountAndServe(t, true, &def), "arch-prefix-scope",
		[]string{"/components/modal", "/components/drawer", "/components/anything"},
		[]string{"/about", "/docs/", "/components"})
}

func TestArchContract_MatchFnPageScoping(t *testing.T) {
	def := widget.New("arch-match-scope").Hidden().PagesMatch(func(p string) bool { return strings.HasSuffix(p, ".admin") }).Slot("body", stubComponent{`<p>x</p>`}).Build()
	assertCatalogPages(t, mountAndServe(t, true, &def), "arch-match-scope", []string{"/users.admin"}, []string{"/users"})
}

func TestArchContract_AvailableOnHelper(t *testing.T) {
	scoped := widget.New("arch-helper-scoped").Pages("/yes").Slot("body", stubComponent{`<p>x</p>`}).Build()
	global := widget.New("arch-helper-global").Slot("body", stubComponent{`<p>x</p>`}).Build()
	r := router.New()
	widget.Mount(r, &scoped)
	widget.Mount(r, &global)
	yes, no := widget.AvailableOn("/yes"), widget.AvailableOn("/no")
	if !containsDef(yes, "arch-helper-scoped") || containsDef(no, "arch-helper-scoped") || !containsDef(yes, "arch-helper-global") || !containsDef(no, "arch-helper-global") {
		t.Error("AvailableOn filtering mismatch")
	}
}

func TestArchContract_RenderChromeMatchesChromeEndpoint(t *testing.T) {
	def := widget.New("arch-render-eq").Slot("body", stubComponent{`<p class="x">eq-test</p>`}).Build()
	_, via := httpGetOK(t, mountAndServe(t, false, &def).URL+"/core-ui/widget/arch-render-eq/chrome")
	if via != widget.RenderChrome(&def) {
		t.Errorf("endpoint vs RenderChrome mismatch:\n%s\nvs\n%s", via, widget.RenderChrome(&def))
	}
}

func TestPrefixedMountPublishesItsURLs(t *testing.T) {
	root := router.New()
	def := widget.New("prefixed-mount").Signal("n", widget.SignalFunc(func() (any, error) { return 1, nil })).Build()
	widget.Mount(root.Group("/v2"), &def)
	rec := httptest.NewRecorder()
	widget.ServeWidgetList(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/widgets", nil))
	var entries []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil {
		t.Fatal(err)
	}
	cfg := findCfg(t, entries, "prefixed-mount")
	for _, key := range []string{"stylePath", "chromePath", "statePath"} {
		u, _ := cfg[key].(string)
		got := httptest.NewRecorder()
		root.ServeHTTP(got, httptest.NewRequest(http.MethodGet, u, nil))
		if !strings.HasPrefix(u, "/v2/") || got.Code != http.StatusOK {
			t.Errorf("%s=%q status=%d", key, u, got.Code)
		}
	}
	if def.StyleURL() != cfg["stylePath"] || def.ChromeURL() != cfg["chromePath"] || def.StateURL() != cfg["statePath"] || def.StylePath != "/core-ui/widget/prefixed-mount/style.css" {
		t.Errorf("URL methods or StylePath mismatch: %+v", cfg)
	}
}

func TestMountSharedServesEveryEndpoint(t *testing.T) {
	widget.IsolateForTest(t)
	first, second := router.New(), router.New()
	def := widget.New("shared-mount").
		Signal("n", widget.SignalFunc(func() (any, error) { return 1, nil })).
		RPC("POST", "/core-ui/widget/shared-mount/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })).
		Build()
	widget.Mount(first.Group("/v2"), &def)
	widget.MountShared(second, &def)
	widget.MountShared(second, &def)
	for _, c := range []struct {
		method, url string
		want        int
	}{
		{http.MethodGet, def.StyleURL(), http.StatusOK},
		{http.MethodGet, def.StateURL(), http.StatusOK},
		{http.MethodGet, def.ChromeURL(), http.StatusOK},
		{http.MethodPost, "/v2/core-ui/widget/shared-mount/ping", http.StatusNoContent},
	} {
		got := httptest.NewRecorder()
		second.ServeHTTP(got, httptest.NewRequest(c.method, c.url, nil))
		if got.Code != c.want {
			t.Errorf("%s %s = %d, want %d", c.method, c.url, got.Code, c.want)
		}
	}
}

func TestMountSharedKeepsTheSessionGate(t *testing.T) {
	widget.IsolateForTest(t)
	first, second := router.New(), router.New()
	def := widget.New("shared-gated").Signal("n", widget.SignalFunc(func() (any, error) { return 1, nil })).Build()
	def.RequireSession = true
	widget.Mount(first, &def)
	widget.MountShared(second, &def)
	for _, u := range []string{def.StateURL(), def.ChromeURL()} {
		got := httptest.NewRecorder()
		second.ServeHTTP(got, httptest.NewRequest(http.MethodGet, u, nil))
		if got.Code != http.StatusForbidden {
			t.Errorf("GET %s = %d, want 403", u, got.Code)
		}
	}
}

func TestMountRegistersEachRPCMethod(t *testing.T) {
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, r.Method) })
	def := widget.New("rpcmethods").
		RPC("GET", "/m/get", echo).RPC("POST", "/m/post", echo).RPC("PUT", "/m/put", echo).
		RPC("PATCH", "/m/patch", echo).RPC("DELETE", "/m/delete", echo).RPC("", "/m/default", echo).Build()
	def.RPCs = append(def.RPCs, widget.RPCEndpoint{Path: "/m/literal", Handler: echo})
	srv := mountAndServe(t, false, &def)
	do := func(method, path string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, nil)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, readAll(t, resp)
	}
	for path, method := range map[string]string{
		"/m/get": "GET", "/m/post": "POST", "/m/put": "PUT", "/m/patch": "PATCH",
		"/m/delete": "DELETE", "/m/default": "POST", "/m/literal": "POST",
	} {
		if code, body := do(method, path); code != http.StatusOK || body != method {
			t.Errorf("%s %s = %d %q", method, path, code, body)
		}
	}
	if code, _ := do("POST", "/m/patch"); code == http.StatusOK {
		t.Error("POST reached PATCH handler")
	}
}

func TestMountRefusesUnknownRPCMethod(t *testing.T) {
	for _, m := range []string{"patch", "TRACE", "OPTIONS"} {
		t.Run(m, func(t *testing.T) {
			def := widget.Definition{Name: "badmethod-" + m, RPCs: []widget.RPCEndpoint{{Method: m, Path: "/bad/" + m, Handler: http.NotFoundHandler()}}}
			defer func() {
				if p := recover(); p == nil || !strings.Contains(fmt.Sprint(p), m) {
					t.Fatalf("Mount(%q): panic=%v", m, p)
				}
			}()
			widget.Mount(router.New(), &def)
		})
	}
}

func TestGatePassesItsWidgetToThePredicate(t *testing.T) {
	var asked []string
	widget.SetSessionCheck(func(r *http.Request) bool {
		if d, ok := widget.GatedWidget(r); ok {
			asked = append(asked, d.Name)
			return true
		}
		asked = append(asked, "")
		return false
	})
	t.Cleanup(func() { widget.SetSessionCheck(nil) })
	def := widget.Definition{
		Name: "gated-identity", RequireSession: true, StatePath: "/api/gated-identity/state",
		Signals: map[string]widget.SignalSource{"n": widget.SignalFunc(func() (any, error) { return 1, nil })},
		RPCs:    []widget.RPCEndpoint{{Method: http.MethodPost, Path: "/api/gated-identity/save", Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}},
	}
	root := router.New()
	widget.Mount(root.Group("/v2"), &def)
	for _, p := range []struct{ method, path string }{
		{http.MethodGet, def.StateURL()}, {http.MethodGet, def.ChromeURL()}, {http.MethodPost, "/v2/api/gated-identity/save"},
	} {
		asked = nil
		rec := httptest.NewRecorder()
		root.ServeHTTP(rec, httptest.NewRequest(p.method, p.path, nil))
		if rec.Code != http.StatusOK || len(asked) != 1 || asked[0] != "gated-identity" {
			t.Errorf("%s %s = %d asked=%q", p.method, p.path, rec.Code, asked)
		}
	}
	asked = nil
	if !widget.GateSatisfied(&def, httptest.NewRequest(http.MethodGet, "/some/page", nil)) || len(asked) != 1 || asked[0] != "gated-identity" {
		t.Errorf("GateSatisfied asked=%q", asked)
	}
	if _, ok := widget.GatedWidget(httptest.NewRequest(http.MethodGet, def.StateURL(), nil)); ok {
		t.Error("ungated request carried widget")
	}
}

func TestStricterGateWins(t *testing.T) {
	widget.SetSessionCheck(func(*http.Request) bool { return true })
	widget.SetAuthenticatedCheck(func(*http.Request) bool { return false })
	t.Cleanup(func() { widget.SetSessionCheck(nil); widget.SetAuthenticatedCheck(nil) })
	def := widget.Definition{Name: "both-gates", RequireSession: true, RequireAuthenticated: true}
	if widget.GateSatisfied(&def, httptest.NewRequest("GET", "/", nil)) {
		t.Fatal("both-gates passed on session alone")
	}
}

func assertCatalogAudience(t *testing.T, routes *router.Router, label string, headers map[string]string, want, absent []string) {
	t.Helper()
	for _, page := range []string{"?page=/audience", ""} {
		req := httptest.NewRequest(http.MethodGet, "/__gofastr/widgets"+page, nil)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, req)
		body := rec.Body.String()
		for _, name := range want {
			if !strings.Contains(body, `"name":"`+name+`"`) {
				t.Errorf("%s %q omits %s", label, page, name)
			}
		}
		for _, name := range absent {
			if strings.Contains(body, `"name":"`+name+`"`) {
				t.Errorf("%s %q lists %s", label, page, name)
			}
		}
	}
}

func TestCatalogListsOnlyReachable(t *testing.T) {
	widget.IsolateForTest(t)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev); widget.SetAuthenticatedCheck(nil) })
	widget.SetAuthenticatedCheck(func(r *http.Request) bool { return r.Header.Get("X-Signed-In") == "1" })
	routes := router.New()
	signedIn := widget.New("audience-signed-in").Pages("/audience").Build()
	signedIn.RequireAuthenticated = true
	staff := widget.New("audience-staff").Pages("/audience").ListedFor(func(r *http.Request) bool { return r.Header.Get("X-Staff") == "1" }).Build()
	panics := widget.New("audience-panics").Pages("/audience").ListedFor(func(*http.Request) bool { panic("host bug") }).Build()
	open := widget.New("audience-open").Pages("/audience").Build()
	for _, d := range []*widget.Definition{&signedIn, &staff, &panics, &open} {
		widget.Mount(routes, d)
	}
	widget.MountRuntime(routes)
	assertCatalogAudience(t, routes, "anonymous", nil, []string{"audience-open"}, []string{"audience-signed-in", "audience-staff", "audience-panics"})
	assertCatalogAudience(t, routes, "signed in", map[string]string{"X-Signed-In": "1"}, []string{"audience-open", "audience-signed-in"}, []string{"audience-staff", "audience-panics"})
	assertCatalogAudience(t, routes, "staff", map[string]string{"X-Signed-In": "1", "X-Staff": "1"}, []string{"audience-open", "audience-signed-in", "audience-staff"}, []string{"audience-panics"})
	if !strings.Contains(logs.String(), "ListedFor hook panicked") || !strings.Contains(logs.String(), "audience-panics") {
		t.Errorf("panicking ListedFor left no log: %s", logs.String())
	}
	rYes, rNo := httptest.NewRequest(http.MethodGet, "/audience", nil), httptest.NewRequest(http.MethodGet, "/audience", nil)
	rYes.Header.Set("X-Staff", "1")
	rNo.Header.Set("X-Staff", "0")
	if !staff.OfferedTo(rYes) || staff.OfferedTo(rNo) {
		t.Error("OfferedTo does not follow ListedFor")
	}
}

func TestCatalogIsNotStored(t *testing.T) {
	rec := httptest.NewRecorder()
	widget.ServeWidgetList(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page=/", nil))
	if rec.Header().Get("Cache-Control") != "no-store" || len(rec.Header().Values("Vary")) != 1 || rec.Header().Values("Vary")[0] != "Cookie" {
		t.Errorf("Cache-Control=%q Vary=%q", rec.Header().Get("Cache-Control"), rec.Header().Values("Vary"))
	}
}

func TestCatalogUsesDecodedPagePath(t *testing.T) {
	for i, path := range []string{"/orders/a%2Fb", "/es/categor%C3%ADa", "/orders/a%252Fb"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		name := fmt.Sprintf("catalog-decoded-%d", i)
		def := widget.New(name).Pages(req.URL.Path).Build()
		routes := router.New()
		widget.Mount(routes, &def)
		widget.MountRuntime(routes)
		rec := httptest.NewRecorder()
		routes.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page="+url.QueryEscape(path), nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"`+name+`"`) {
			t.Errorf("%s omitted %s: %d", path, name, rec.Code)
		}
		bad := httptest.NewRecorder()
		routes.ServeHTTP(bad, httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page=%2Fbad%25zz", nil))
		if bad.Code != http.StatusBadRequest {
			t.Errorf("malformed page status=%d, want 400", bad.Code)
		}
	}
}

func TestBuilderPoll_RecordsMilliseconds(t *testing.T) {
	if got := widget.New("p").Poll(2500 * time.Millisecond).Build().PollMS; got != 2500 {
		t.Errorf("PollMS=%d, want 2500", got)
	}
	if got := widget.New("p").Poll(800 * time.Microsecond).Build().PollMS; got != 0 {
		t.Errorf("PollMS=%d, want 0", got)
	}
}

func TestCatalog_PollMsEmittedOnlyWithSignals(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		hasSignal, hasPoll, wantPoll bool
	}{
		{"poll+signal → emit", true, true, true},
		{"poll, no signal → suppress", false, true, false},
		{"signal, no poll → suppress", true, false, false},
		{"neither → suppress", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := widget.New("catalog-" + strings.ReplaceAll(tc.name, " ", "-"))
			if tc.hasSignal {
				b = b.Signal("count", widget.SignalFunc(func() (any, error) { return 0, nil }))
			}
			if tc.hasPoll {
				b = b.Poll(5 * time.Second)
			}
			def := b.Build()
			_, body := httpGetOK(t, mountAndServe(t, true, &def).URL+"/__gofastr/widgets")
			var entries []map[string]any
			if err := json.Unmarshal([]byte(body), &entries); err != nil {
				t.Fatal(err)
			}
			cfg := findCfg(t, entries, def.Name)
			val, present := cfg["pollMs"]
			if present != tc.wantPoll || (tc.wantPoll && val != float64(5000)) {
				t.Errorf("pollMs present=%v val=%v want=%v", present, val, tc.wantPoll)
			}
		})
	}
}

func TestServeState_PollTerminalHeader(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal *bool
		wantStop bool
	}{
		{"terminal true sets header", new(true), true},
		{"terminal false omits header", new(false), false},
		{"no predicate omits header", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := widget.New("pollterm-"+strings.ReplaceAll(tc.name, " ", "-")).
				Signal("status", widget.SignalFunc(func() (any, error) { return "completed", nil })).
				Poll(5 * time.Second)
			if tc.terminal != nil {
				v := *tc.terminal
				b = b.PollTerminal(func() bool { return v })
			}
			def := b.Build()
			if stop, _ := getState(t, &def); stop != tc.wantStop {
				t.Errorf("stop=%v want=%v", stop, tc.wantStop)
			}
		})
	}
}

func TestPollStopNeverOnStaleSnapshot(t *testing.T) {
	var done atomic.Bool
	def := widget.New("pollstop-stale").
		Signal("status", widget.SignalFunc(func() (any, error) {
			if done.Load() {
				return "completed", nil
			}
			defer done.Store(true)
			return "running", nil
		})).
		PollTerminal(done.Load).Poll(time.Second).Build()
	if stop, body := getState(t, &def); stop && body["status"] != "completed" {
		t.Fatalf("stop sent with status %v", body["status"])
	}
}

func TestPollStopNeverOnPartialRead(t *testing.T) {
	for name, src := range map[string]widget.SignalFunc{
		"read fails": func() (any, error) { return nil, errors.New("db down") },
		"no JSON":    func() (any, error) { return math.NaN(), nil },
	} {
		t.Run(name, func(t *testing.T) {
			def := widget.New("pollstop-partial-"+strings.ReplaceAll(name, " ", "-")).
				Signal("status", widget.SignalFunc(func() (any, error) { return "completed", nil })).
				Signal("total", src).PollTerminal(func() bool { return true }).Poll(time.Second).Build()
			if stop, body := getState(t, &def); stop {
				t.Fatalf("stop sent on partial snapshot %v", body)
			}
		})
	}
}

func TestServeRuntimeModuleServesRegisteredBehavior(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("serve-probe", `(function () { 'use strict'; window.__serveProbe = true; })();`, registry.Markers("[data-serve-probe]"))
	served, ok := runtime.Module("serve-probe")
	if !ok {
		t.Fatal("runtime.Module missing serve-probe")
	}
	mux := http.NewServeMux()
	mux.Handle("GET /__gofastr/", widget.RuntimeHandler())
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	httpGetOK(t, srv.URL+"/__gofastr/runtime.js")
	httpGetOK(t, srv.URL+"/__gofastr/widgets?page=/legacy")
	resp, body := httpGetOK(t, srv.URL+"/__gofastr/runtime/serve-probe.js?v="+runtime.ModuleHash("serve-probe"))
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/javascript") || resp.Header.Get("Cache-Control") != "public, max-age=31536000, immutable" || body != served {
		t.Fatalf("unexpected module response: ct=%q cc=%q len=%d", resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"), len(body))
	}
	resp404, err := http.Get(srv.URL + "/__gofastr/runtime/no-such-behavior.js")
	if err != nil {
		t.Fatal(err)
	}
	resp404.Body.Close()
	if resp404.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown module status=%d, want 404", resp404.StatusCode)
	}
}

func TestServeRuntimeModuleStaleVersionIsNotImmutable(t *testing.T) {
	srv := mountAndServe(t, true)
	hash := runtime.ModuleHash("poll")
	if hash == "" {
		t.Fatal("no hash for poll module")
	}
	for _, q := range []string{"?v=" + hash, "?v=0123456789abcdef", ""} {
		resp, _ := httpGetOK(t, srv.URL+"/__gofastr/runtime/poll.js"+q)
		want := "no-cache"
		if q == "?v="+hash {
			want = "public, max-age=31536000, immutable"
		}
		if resp.Header.Get("Cache-Control") != want || resp.Header.Get("ETag") != `"`+hash+`"` || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%q headers mismatch: cc=%q etag=%q", q, resp.Header.Get("Cache-Control"), resp.Header.Get("ETag"))
		}
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/__gofastr/runtime/poll.js", nil)
	req.Header.Set("If-None-Match", `"`+hash+`"`)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("conditional status=%d, want 304", resp.StatusCode)
	}
}

func TestHydrationHandler(t *testing.T) {
	h := widget.HydrationHandler()
	js, err := runtime.HydrationJS()
	if err != nil {
		t.Fatal(err)
	}
	assertContainsAll(t, "HydrationTag", widget.HydrationTag(), `<script src="/__gofastr/hydration.js?v=`, `gofastr-runtime-modules`)
	for path, status := range map[string]int{
		"/__gofastr/hydration.js":    http.StatusOK,
		"/__gofastr/runtime/poll.js": http.StatusOK,
		"/__gofastr/runtime.js":      http.StatusNotFound,
		"/__gofastr/widgets":         http.StatusNotFound,
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != status {
			t.Errorf("%s returned %d, want %d", path, w.Code, status)
		}
		if path == "/__gofastr/hydration.js" && w.Body.String() != js {
			t.Error("served the wrong hydration script")
		}
	}
}

func TestHydrationTagFor(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("scoped", "(()=>{})()", registry.Markers("[data-in]"), registry.RootScoped())
	registry.RegisterBehavior("global", "(()=>{})()", registry.Markers("[data-out]"))
	id := `a" onload="alert(1)`
	tag := widget.HydrationTagFor(id)
	assertContainsAll(t, "root tag", tag, `data-cui-hydration-root="`+render.Escape(id)+`"`, `gofastr-root-runtime-modules`, `gofastr-root-behaviors`, `"scoped"`, `[data-in]`, `src="/__gofastr/hydration-root.js?v=`)
	for _, forbidden := range []string{id, `"global"`, `[data-out]`, `"poll"`} {
		if strings.Contains(tag, forbidden) {
			t.Errorf("root tag contains %q", forbidden)
		}
	}
	js, err := runtime.RootJS()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	widget.HydrationHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/__gofastr/hydration-root.js", nil))
	if w.Code != http.StatusOK || w.Body.String() != js {
		t.Error("root runtime not served")
	}
}

func TestRuntimeTagEmbedsModuleManifest(t *testing.T) {
	tag := widget.RuntimeTag()
	assertContainsAll(t, "RuntimeTag", tag, `<script src="/__gofastr/runtime.js?v=`, `gofastr-runtime-modules`, `type="application/json"`)
	si := strings.Index(tag, `<script src="/__gofastr/runtime.js`)
	if mi := strings.Index(tag, `id="gofastr-runtime-modules"`); mi < 0 || mi > si {
		t.Fatalf("module manifest must precede runtime.js: mi=%d si=%d", mi, si)
	}
	if bi := strings.Index(tag, `id="gofastr-behaviors"`); bi > si {
		t.Fatalf("behaviors block must precede runtime.js: bi=%d si=%d", bi, si)
	}
	for _, name := range runtime.ModuleNames() {
		hash := widget.RuntimeModuleHash(name)
		if !strings.Contains(tag, `"`+name+`"`) || hash == "" || !strings.Contains(tag, hash) {
			t.Errorf("manifest missing %q or hash %q", name, hash)
		}
	}
}

func TestBehaviorsManifestEscapesClosingScript(t *testing.T) {
	registry.IsolateForTest(t)
	registry.RegisterBehavior("esc-probe", "(()=>{})()", registry.Markers(`[data-esc="</script><script>alert(1)</script>"]`))
	script := widget.BehaviorsManifestScript()
	if script == "" {
		t.Fatal("empty behaviors manifest")
	}
	inner := script[strings.IndexByte(script, '>')+1 : strings.LastIndex(script, "</script>")]
	if strings.Contains(inner, "</") {
		t.Fatalf("raw closing tag in %q", inner)
	}
	var got map[string]struct {
		S []string `json:"s"`
	}
	if err := json.Unmarshal([]byte(inner), &got); err != nil || len(got["esc-probe"].S) != 1 || got["esc-probe"].S[0] != `[data-esc="</script><script>alert(1)</script>"]` {
		t.Fatalf("round-trip failed: err=%v got=%v", err, got)
	}
}
