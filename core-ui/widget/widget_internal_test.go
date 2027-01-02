package widget

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
)

type ctxEchoSlot struct{ component.ContextOnly }

func (ctxEchoSlot) RenderCtx(ctx context.Context) render.HTML {
	return render.HTML("ctx:[" + ChromeContext(ctx) + "]")
}

type reqUserKey struct{}
type ctxAwareChromeSlot struct{ component.ContextOnly }

func (ctxAwareChromeSlot) RenderCtx(ctx context.Context) render.HTML {
	if v, ok := ctx.Value(reqUserKey{}).(string); ok {
		return render.HTML("ctxuser:" + v)
	}
	return render.HTML("ctxuser:anonymous")
}

type redChromeBoomSlot struct{}

func (redChromeBoomSlot) Render() render.HTML { panic("test: widget slot boom") }

type redChromeBoomSlotCtx struct{ component.ContextOnly }

func (redChromeBoomSlotCtx) RenderCtx(context.Context) render.HTML {
	panic("test: widget ctx slot boom")
}

type redChromeHealthySlot struct{}

func (redChromeHealthySlot) Render() render.HTML { return render.HTML("RED-CTL-OK") }

type bareStub struct{ html string }

func (s bareStub) Render() render.HTML { return render.HTML(s.html) }

type failedStateWriter struct{ header http.Header }

func (w failedStateWriter) Header() http.Header       { return w.header }
func (w failedStateWriter) WriteHeader(int)           {}
func (w failedStateWriter) Write([]byte) (int, error) { return 0, errors.New("connection closed") }

func serveChromeFor(t *testing.T, def Definition, rawQuery string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	(&server{def: def}).serveChrome(rec, httptest.NewRequest(http.MethodGet, "/core-ui/widget/"+def.Name+"/chrome?"+rawQuery, nil))
	return rec
}

func ctxEchoDef() Definition { return New("ctx-echo").Slot("body", ctxEchoSlot{}).Build() }

func registerForTest(d Definition) {
	registryMu.Lock()
	registry[d.Name] = &d
	registryMu.Unlock()
}

func TestServeChromeThreadsTriggerCtx(t *testing.T) {
	rec := serveChromeFor(t, ctxEchoDef(), "ctx=inv-42")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ctx:[inv-42]") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestServeChromeNoCtxRendersEmpty(t *testing.T) {
	rec := serveChromeFor(t, ctxEchoDef(), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "ctx:[]") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestServeChromeRejectsOversizeCtx(t *testing.T) {
	def := ctxEchoDef()
	if rec := serveChromeFor(t, def, "ctx="+strings.Repeat("a", MaxChromeContext+1)); rec.Code != http.StatusBadRequest {
		t.Fatalf("oversize status=%d, want 400", rec.Code)
	}
	if rec := serveChromeFor(t, def, "ctx="+strings.Repeat("a", MaxChromeContext)); rec.Code != http.StatusOK {
		t.Fatalf("exact bound status=%d, want 200", rec.Code)
	}
}

func TestServeChromeRejectsControlCharsInCtx(t *testing.T) {
	for _, q := range []string{"ctx=inv%0A42", "ctx=inv%0D42", "ctx=inv%0042", "ctx=inv%7F42", "ctx=inv%C2%8542"} {
		if rec := serveChromeFor(t, ctxEchoDef(), q); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", q, rec.Code)
		}
	}
}

func TestServeChromeRejectsInvalidUTF8Ctx(t *testing.T) {
	for _, q := range []string{"ctx=inv%9D42", "ctx=inv%9B%9C42", "ctx=inv%C242", "ctx=inv%FF42"} {
		if rec := serveChromeFor(t, ctxEchoDef(), q); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d, want 400", q, rec.Code)
		}
	}
	if rec := serveChromeFor(t, ctxEchoDef(), "ctx=caf%C3%A9-42"); rec.Code != http.StatusOK {
		t.Errorf("valid multibyte ctx status=%d, want 200", rec.Code)
	}
}

func TestChromeContextRoundTrip(t *testing.T) {
	ctx := context.Background()
	if ChromeContext(ctx) != "" {
		t.Fatal("bare ctx non-empty")
	}
	if ChromeContext(WithChromeContext(ctx, "inv-42")) != "inv-42" || ChromeContext(WithChromeContext(WithChromeContext(ctx, "inv-42"), "inv-99")) != "inv-99" {
		t.Fatal("ChromeContext round-trip failed")
	}
}

func TestRenderChromeCtxThreadsRequestContext(t *testing.T) {
	def := New("ctx-chrome-test").Slot("body", ctxAwareChromeSlot{}).Build()
	if got := RenderChromeCtx(context.WithValue(context.Background(), reqUserKey{}, "alice"), &def); !strings.Contains(got, "ctxuser:alice") {
		t.Fatalf("RenderChromeCtx missing user: %s", got)
	}
	if got := RenderChrome(&def); !strings.Contains(got, "ctxuser:anonymous") {
		t.Fatalf("RenderChrome missing anonymous fallback: %s", got)
	}
}

func redChromeCallNoPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	var escaped any
	func() {
		defer func() { escaped = recover() }()
		fn()
	}()
	if escaped != nil {
		t.Errorf("SECURITY: [widget-chrome-unnetted] %s panicked: %v", name, escaped)
	}
}

func TestWidgetChromeRedPanicContained(t *testing.T) {
	defSlot := New("red-slot-boom").Slot("body", redChromeBoomSlot{}).Build()
	redChromeCallNoPanic(t, "plain slot", func() { RenderChrome(&defSlot) })
	defSlotCtx := New("red-slotctx-boom").Slot("body", redChromeBoomSlotCtx{}).Build()
	redChromeCallNoPanic(t, "ctx slot", func() { RenderChromeCtx(context.Background(), &defSlotCtx) })
	defSkel := New("red-skel-boom").Slot("body", redChromeHealthySlot{}).Skeleton(func(map[string]render.HTML) render.HTML { panic("skeleton boom") }).Build()
	redChromeCallNoPanic(t, "Skeleton", func() { RenderChrome(&defSkel) })
	defCSS := New("red-css-boom").Build()
	defCSS.ExtraCSS = func() string { panic("extracss boom") }
	redChromeCallNoPanic(t, "ExtraCSS", func() { RenderCSS(&defCSS) })

	ctl := New("red-ctl-chrome").Slot("body", redChromeHealthySlot{}).Build()
	if !strings.Contains(RenderChrome(&ctl), "RED-CTL-OK") {
		t.Error("healthy slot control broken")
	}
	ctlSkel := New("red-ctl-skel").Slot("body", redChromeHealthySlot{}).Skeleton(func(slots map[string]render.HTML) render.HTML {
		return render.HTML("<div>RED-SKEL-OK " + string(slots["body"]) + "</div>")
	}).Build()
	if !strings.Contains(RenderChrome(&ctlSkel), "RED-SKEL-OK") {
		t.Error("healthy Skeleton control broken")
	}
	ctlCSS := New("red-ctl-css").Build()
	ctlCSS.ExtraCSS = func() string { return ".red-ctl-css{color:red}" }
	if !strings.Contains(RenderCSS(&ctlCSS), "red-ctl-css") {
		t.Error("healthy ExtraCSS control broken")
	}
}

func TestWidgetStateGate(t *testing.T) {
	defer SetSessionCheck(nil)
	code := func(def *Definition) int {
		r := router.New()
		Mount(r, def)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", def.StatePath, nil))
		return w.Code
	}
	SetSessionCheck(nil)
	if code(&Definition{Name: "public"}) == http.StatusForbidden {
		t.Fatal("default /state should be public")
	}
	if code(&Definition{Name: "gated1", RequireSession: true}) != http.StatusForbidden {
		t.Fatal("gated widget without host check must fail closed")
	}
	SetSessionCheck(func(*http.Request) bool { return false })
	if code(&Definition{Name: "gated2", RequireSession: true}) != http.StatusForbidden {
		t.Fatal("unauthenticated caller must get 403")
	}
	SetSessionCheck(func(*http.Request) bool { return true })
	if code(&Definition{Name: "gated3", RequireSession: true}) == http.StatusForbidden {
		t.Fatal("authenticated caller refused")
	}
}

func TestRequireSessionGatesWidgetRPCs(t *testing.T) {
	defer SetSessionCheck(nil)
	SetSessionCheck(func(*http.Request) bool { return false })
	for _, tc := range []struct{ method, op string }{{"GET", "fetch"}, {"POST", "purge"}, {"PUT", "replace"}, {"DELETE", "drop"}} {
		t.Run(tc.method, func(t *testing.T) {
			hit := false
			r := router.New()
			Mount(r, &Definition{
				Name: "rpcgate", RequireSession: true,
				RPCs: []RPCEndpoint{{Method: tc.method, Path: "/rpcgate/" + tc.op, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true })}},
			})
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(tc.method, "/rpcgate/"+tc.op, nil))
			if w.Code != http.StatusForbidden || hit {
				t.Fatalf("SECURITY: [widget-rpcgate] %s /rpcgate/%s code=%d hit=%v", tc.method, tc.op, w.Code, hit)
			}
		})
	}
	r := router.New()
	Mount(r, &Definition{Name: "rpcgate-ctl", RequireSession: true})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/core-ui/widget/rpcgate-ctl/state", nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("control /state = %d, want 403", w.Code)
	}
}

func TestStateOmitsUnencodableSignal(t *testing.T) {
	r := router.New()
	def := New("nan-state").
		Signal("bad", SignalFunc(func() (any, error) { return math.NaN(), nil })).
		Signal("good", SignalFunc(func() (any, error) { return 7, nil })).Build()
	Mount(r, &def)
	for range 20 {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/core-ui/widget/nan-state/state", nil))
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["good"] != float64(7) {
			t.Fatalf("err=%v got=%v", err, got)
		}
		if _, ok := got["bad"]; ok {
			t.Fatalf("bad signal served: %v", got)
		}
	}
}

func TestMountTwicePanics(t *testing.T) {
	r := router.New()
	def := New("twice").Signal("n", SignalFunc(func() (any, error) { return 1, nil })).Build()
	Mount(r, &def)
	defer func() {
		if recover() == nil {
			t.Error("second Mount did not panic")
		}
	}()
	again := def
	Mount(r, &again)
}

func TestCatalogExportsNoSignalEncodingError(t *testing.T) {
	if _, ok := i18n.Phrases()["widget.encode_failed"]; ok {
		t.Fatal("unreachable widget.encode_failed phrase registered")
	}
}

func TestWidgetStateLogsWriteFailure(t *testing.T) {
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	(&server{def: Definition{Name: "write-failure"}}).serveState(failedStateWriter{header: make(http.Header)}, httptest.NewRequest(http.MethodGet, "/state", nil))
	if !strings.Contains(logs.String(), "state write") {
		t.Fatalf("write error dropped: %s", logs.String())
	}
}

func TestModalChromeIsADialog(t *testing.T) {
	m := New("m").Mount(Center).Build()
	modal := RenderChrome(&m)
	if !strings.HasPrefix(modal, `<dialog class="cui-widget cui-pos-center" data-cui-widget="m" open>`) || !strings.HasSuffix(modal, `</dialog>`) {
		t.Errorf("centered modal not <dialog>: %s", modal)
	}
	for _, bad := range []string{`role="dialog"`, `aria-modal`, `closedby`} {
		if strings.Contains(modal, bad) {
			t.Errorf("modal carries %s", bad)
		}
	}
	stay := New("s").Mount(Center).Build()
	stay.CloseOnEscape = false
	if !strings.Contains(RenderChrome(&stay), ` closedby="none"`) {
		t.Error("non-escapable modal missing closedby=none")
	}
	alert := New("a").Mount(Center).Role("alertdialog").Build()
	if !strings.Contains(RenderChrome(&alert), `role="alertdialog"`) {
		t.Error("modal alertdialog role dropped")
	}
	p := New("p").Mount(TopRight).Build()
	if !strings.HasPrefix(RenderChrome(&p), `<div `) {
		t.Error("non-backdrop widget not <div>")
	}
}

func TestDialogChromeCSS(t *testing.T) {
	css := widgetCSS(New("m").Mount(Center).Build())
	for _, want := range []string{":where(dialog.cui-widget)", "dialog.cui-widget::backdrop", "dialog.cui-pos-center"} {
		if !strings.Contains(css, want) {
			t.Errorf("widget CSS lacks %s", want)
		}
	}
}

func TestCornerWidgetsClearABottomBar(t *testing.T) {
	css := widgetCSS(New("p").Mount(BottomRight).Build())
	for _, corner := range []string{".cui-pos-bottom-right", ".cui-pos-bottom-left", ".cui-pos-bottom-center"} {
		_, rule, _ := strings.Cut(css, corner+" {")
		rule, _, _ = strings.Cut(rule, "}")
		if !strings.Contains(rule, "bottom: var(--size-widget-bottom, ") {
			t.Errorf("%s missing --size-widget-bottom: %q", corner, rule)
		}
	}
}

func TestDefaultSkeletonEscapesApostrophes(t *testing.T) {
	def := Definition{Name: `w'idget`, Position: BottomRight, Role: `ro'le`, LabelledBy: `lb'l`, DescribedBy: `db'y`}
	out := string(defaultSkeleton(def, map[string]render.HTML{`bo'dy`: render.Text("x")}))
	for _, want := range []string{`data-cui-widget="w&#39;idget"`, `role="ro&#39;le"`, `aria-labelledby="lb&#39;l"`, `aria-describedby="db&#39;y"`, `cui-slot-bo&#39;dy`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing escaped %q: %s", want, out)
		}
	}
	for _, raw := range []string{`w'idget`, `ro'le`, `lb'l`, `db'y`, `bo'dy`} {
		if strings.Contains(out, raw) {
			t.Errorf("leaked raw %q: %s", raw, out)
		}
	}
}

func TestChromeRedPositionEscaped(t *testing.T) {
	if ctl := string(defaultSkeleton(Definition{Name: "w", Position: BottomRight}, map[string]render.HTML{"body": render.Text("x")})); !strings.Contains(ctl, `cui-pos-bottom-right"`) {
		t.Errorf("control broken: %s", ctl)
	}
	hostile := `x" onmouseover="alert(1)`
	if out := string(defaultSkeleton(Definition{Name: "w", Position: Position(hostile), Role: "r"}, map[string]render.HTML{"body": render.Text("x")})); strings.Contains(out, `onmouseover="`) || strings.Contains(out, hostile) {
		t.Errorf("SECURITY: [widget-position-attr-breakout] raw Position leaked: %s", out)
	}
}

func TestAllGlobalAndWidgetsGlobalHeader(t *testing.T) {
	IsolateForTest(t)
	if !AllGlobal() {
		t.Fatal("empty registry should be AllGlobal")
	}
	registerForTest(New("global-toast").Build())
	rec := httptest.NewRecorder()
	ServeWidgetList(rec, httptest.NewRequest("GET", "/__gofastr/widgets?page=/", nil))
	if !AllGlobal() || rec.Header().Get("X-Gofastr-Widgets-Global") != "1" {
		t.Fatal("global ungated widget should keep header=1")
	}
	registerForTest(New("admin-drawer").Pages("/admin").Build())
	rec2 := httptest.NewRecorder()
	ServeWidgetList(rec2, httptest.NewRequest("GET", "/__gofastr/widgets?page=/", nil))
	if AllGlobal() || rec2.Header().Get("X-Gofastr-Widgets-Global") != "" {
		t.Fatal("page-scoped widget must disable AllGlobal")
	}
	for name, build := range map[string]func() Definition{
		"listed-for":            func() Definition { return New("gated").ListedFor(func(*http.Request) bool { return true }).Build() },
		"require-authenticated": func() Definition { d := New("auth-only").Build(); d.RequireAuthenticated = true; return d },
		"require-session":       func() Definition { d := New("session-only").Build(); d.RequireSession = true; return d },
	} {
		t.Run(name, func(t *testing.T) {
			IsolateForTest(t)
			registerForTest(build())
			rec := httptest.NewRecorder()
			ServeWidgetList(rec, httptest.NewRequest("GET", "/__gofastr/widgets?page=/", nil))
			if AllGlobal() || rec.Header().Get("X-Gofastr-Widgets-Global") != "" {
				t.Fatalf("%s must disable AllGlobal", name)
			}
		})
	}
}

func TestSessionCheckConcurrentReadWrite(t *testing.T) {
	t.Cleanup(func() { SetSessionCheck(nil); SetAuthenticatedCheck(nil) })
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	authed := func(*http.Request) bool { return true }
	noop := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	var wg sync.WaitGroup
	for range 300 {
		wg.Go(func() { SetSessionCheck(authed) })
		wg.Go(func() { _ = SessionCheck() })
		wg.Go(func() {
			gateSession(gateAnySession, &Definition{Name: "race"}, noop).ServeHTTP(httptest.NewRecorder(), req)
		})
		wg.Go(func() { SetAuthenticatedCheck(authed) })
		wg.Go(func() { _ = AuthenticatedCheck() })
		wg.Go(func() {
			gateSession(gateAuthenticated, &Definition{Name: "race"}, noop).ServeHTTP(httptest.NewRecorder(), req)
		})
	}
	wg.Wait()
}

func TestDeadWidgetAPIIsRemoved(t *testing.T) {
	for _, name := range []string{"Bootstrap", "RPCWithSignal"} {
		if _, ok := reflect.TypeFor[*Builder]().MethodByName(name); ok {
			t.Errorf("dead Builder method %s still present", name)
		}
	}
	for _, name := range []string{"Bootstrap", "BootstrapPath"} {
		if _, ok := reflect.TypeFor[Definition]().FieldByName(name); ok {
			t.Errorf("dead Definition field %s still present", name)
		}
	}
	if _, ok := reflect.TypeFor[RPCEndpoint]().FieldByName("ResponseSignal"); ok {
		t.Error("dead RPCEndpoint.ResponseSignal still present")
	}
}

var (
	fixtureCfg = regexp.MustCompile(`"cfg":\s*\{([^{}]*)\}`)
	fixtureKey = regexp.MustCompile(`"([A-Za-z_][A-Za-z0-9_]*)"\s*:`)
)

func scanFixtureFile(root, path string, known map[string]bool) (int, []string, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return 0, nil, err
	}
	rel, _ := filepath.Rel(root, path)
	var bad []string
	seen := 0
	for _, m := range fixtureCfg.FindAllSubmatch(src, -1) {
		seen++
		for _, k := range fixtureKey.FindAllSubmatch(m[1], -1) {
			if !known[string(k[1])] {
				bad = append(bad, rel+": "+string(k[1]))
			}
		}
	}
	return seen, bad, nil
}

func TestCatalogFixturesUseRealConfigKeys(t *testing.T) {
	known := map[string]bool{}
	ct := reflect.TypeFor[catalogConfig]()
	for i := range ct.NumField() {
		name, _, _ := strings.Cut(ct.Field(i).Tag.Get("json"), ",")
		known[name] = true
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	seen := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "vendor") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		n, fileBad, err := scanFixtureFile(root, path, known)
		seen += n
		bad = append(bad, fileBad...)
		return err
	})
	if err != nil || seen == 0 {
		t.Fatalf("walk err=%v seen=%d", err, seen)
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		t.Fatalf("unknown catalog cfg keys:\n  %s", strings.Join(bad, "\n  "))
	}
}

const bareProbeSurface = "rgb(123, 45, 6)"

func mountBarePage(t *testing.T, bodyHTML string) string {
	t.Helper()
	def := New("bare-dom-probe").Mount(Center).Slot("body", bareStub{html: bodyHTML}).Build()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><html><head><style>:root{--color-surface:%s;--color-border:#000}%s</style></head><body>%s<span id="r">r</span></body></html>`,
			bareProbeSurface, widgetCSS(def), RenderChrome(&def))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func barePanelBackgroundRGB(t *testing.T, ctx context.Context, rawURL string) string {
	t.Helper()
	var bg string
	if err := chromedp.Do(ctx, chromedp.Navigate(rawURL), chromedp.WaitVisible(chromedp.ID(`r`)),
		chromedptest.EvalInto(`getComputedStyle(document.querySelector('.cui-panel')).backgroundColor`, &bg)); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	return bg
}

func TestCenterPanelBareOptOutRendered(t *testing.T) {
	ctx := chromedptest.Context(t)
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div>plain</div>`)); bg != bareProbeSurface {
		t.Fatalf("plain bg=%q want %q", bg, bareProbeSurface)
	}
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div class="cui-slot-bare">bare</div>`)); bg == bareProbeSurface {
		t.Errorf("bare panel painted %q", bg)
	}
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div><div class="cui-slot-bare">bare</div></div>`)); bg != bareProbeSurface {
		t.Errorf("wrapped bare bg=%q want %q", bg, bareProbeSurface)
	}
}

func TestCenterPanelNamesNoComponentMarker(t *testing.T) {
	ctx := chromedptest.Context(t)
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div>plain</div>`)); bg != bareProbeSurface {
		t.Fatalf("plain bg=%q want %q", bg, bareProbeSurface)
	}
	if bg := barePanelBackgroundRGB(t, ctx, mountBarePage(t, `<div data-cui-comp="ui-cmd-palette">palette</div>`)); bg != bareProbeSurface {
		t.Errorf("palette marker bg=%q want %q", bg, bareProbeSurface)
	}
}

func TestBottomSheetDragHandleCursor(t *testing.T) {
	def := New("drag-cursor").Mount(Bottom).DragDismiss().Build()
	js, ok := runtime.Module("dragdismiss")
	if !ok {
		t.Fatal("dragdismiss module not embedded")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<!doctype html><style>%s</style>%s<script>%s</script>`, widgetCSS(def), RenderChrome(&def), js)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	const cursor = `getComputedStyle(document.querySelector('[data-cui-drag-handle]')).cursor`
	var at struct{ X, Y float64 }
	var before, during, after string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(srv.URL),
		chromedp.WaitVisible(chromedp.CSS(`[data-cui-drag-handle]`)),
		chromedptest.EvalInto(`(() => { const r = document.querySelector('[data-cui-drag-handle]').getBoundingClientRect(); return {X: r.left + r.width / 2, Y: r.top + r.height / 2}; })()`, &at),
		chromedptest.EvalInto(cursor, &before),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx,
		chromedp.MouseEvent("mousePressed", at.X, at.Y, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		chromedptest.EvalInto(cursor, &during),
		chromedp.MouseEvent("mouseReleased", at.X, at.Y, chromedp.ButtonLeft, chromedp.ClickCount(1)),
		chromedptest.EvalInto(cursor, &after),
	); err != nil {
		t.Fatal(err)
	}
	if before != "grab" || during != "grabbing" || after != "grab" {
		t.Errorf("cursor=%q/%q/%q want grab/grabbing/grab", before, during, after)
	}
}

func TestHydrationTagLazyAndHandler(t *testing.T) {
	for _, mode := range []string{"interaction", "hover", "visible", "idle"} {
		tag := HydrationTagLazy(mode)
		if !strings.Contains(tag, `/__gofastr/lazy.js?v=`+LazyHash()) ||
			!strings.Contains(tag, `data-cui-lazy="`+mode+`"`) ||
			!strings.Contains(tag, `data-cui-lazy-scripts="/__gofastr/hydration.js?v=`) {
			t.Errorf("HydrationTagLazy(%q) = %s", mode, tag)
		}
		root := HydrationTagForLazy("area", mode)
		if !strings.Contains(root, `/__gofastr/lazy.js?v=`+LazyHash()) ||
			!strings.Contains(root, `data-cui-lazy="`+mode+`"`) ||
			!strings.Contains(root, `data-cui-lazy-scripts="/__gofastr/hydration-root.js?v=`) ||
			!strings.Contains(root, `data-cui-hydration-root="area"`) {
			t.Errorf("HydrationTagForLazy(area, %q) = %s", mode, root)
		}
	}
	assertPanics := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Errorf("%s did not panic", name)
			}
		}()
		fn()
	}
	assertPanics("HydrationTagLazy(never)", func() { HydrationTagLazy("never") })
	assertPanics("HydrationTagForLazy(blank)", func() { HydrationTagForLazy("  ", "visible") })
	assertPanics("HydrationTagForLazy(bad)", func() { HydrationTagForLazy("area", "bogus") })

	for name, h := range map[string]http.Handler{"HydrationHandler": HydrationHandler(), "RuntimeHandler": RuntimeHandler()} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/lazy.js?v="+LazyHash(), nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "application/javascript") || !strings.Contains(rec.Body.String(), "data-cui-lazy") {
			t.Errorf("%s /__gofastr/lazy.js: code=%d ct=%q", name, rec.Code, rec.Header().Get("Content-Type"))
		}
	}
}
