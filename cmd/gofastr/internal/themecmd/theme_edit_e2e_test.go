package themecmd

import (
	"context"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func TestMain(m *testing.M) {
	clitest.Main(m)
}

// themeBrowserCtx returns a fresh window in the test binary's shared
// Chrome (chromedptest keeps one per allocator option set; every call
// gets its own BrowserContext). The window is brought forward: Chrome
// throttles rAF and timers on background tabs, and chromedp.Poll's
// default "raf" mode would stall on one left behind about:blank.
func themeBrowserCtx(t *testing.T) context.Context {
	t.Helper()
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	if err := chromedp.Do(ctx, chromedptest.Send(page.BringToFront, cdp.Empty{})); err != nil {
		t.Fatalf("bring tab to front: %v", err)
	}
	return ctx
}

// ---------------------------------------------------------------------------
// Server + page wiring.
// ---------------------------------------------------------------------------

// newThemeEditE2EServer stands the themeEditServer up behind an httptest
// listener, wired EXACTLY as runThemeEdit wires it: the UIHost carries the
// gallery base CSS plus the contrast-probe CSS the /preview page needs for
// the check to measure real colours (newTestServer omits these because its
// suite never renders). hosts/origins are pinned to the ACTUAL bound port:
// a browser sends the real port in Host/Origin, and the DNS-rebinding guard
// would 403 every request against newTestServer's hardcoded "127.0.0.1:0".
func newThemeEditE2EServer(t *testing.T) (srv *ThemeEditServer, base string) {
	t.Helper()
	core := uitheme.Default()
	a := app.NewApp("theme-edit-e2e").WithTheme(core)
	a.Register("/preview", &GalleryPreviewScreen{}, nil)
	host := uihost.New(a, uihost.WithCustomCSS(
		previewChromeCSS+contrastProbeCSS()))
	srv = &ThemeEditServer{
		Host:    host,
		Base:    core,
		Working: core,
		OutPath: filepath.Join(t.TempDir(), "theme.go"),
		Hosts:   []string{"127.0.0.1:0"},
		Origins: []string{"http://127.0.0.1:0"},
		Token:   "e2e-token", // not-a-secret: fixture bearer for the in-process test server
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	srv.Hosts, srv.Origins = netguard.LoopbackGuards(ts.Listener.Addr().String())
	return srv, ts.URL
}

// navigateEditor loads the controls page and waits for the preview iframe's
// app.css to apply, proven by the readiness sentinel probe reading back as
// literal black-on-white. Before the sheet lands the sentinel inherits the
// page background and the contrast check would publish a wrong reading, so
// every test waits here first.
func navigateEditor(t *testing.T, ctx context.Context, base string) {
	t.Helper()
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/"),
		chromedp.WaitReady(chromedp.CSS("body")),
		chromedp.Poll[chromedp.Void](previewReadyJS),
	); err != nil {
		t.Fatalf("navigate editor: %v", err)
	}
}

// ---------------------------------------------------------------------------
// JS probes (run in the TOP frame; same-origin, they reach into the iframe).
// ---------------------------------------------------------------------------

// previewReadyJS is truthy once the iframe's readiness sentinel measures as
// literal black-on-white, the signal that the generated app.css has applied.
const previewReadyJS = `(function(){
  var f = document.getElementById('te-frame');
  if (!f || !f.contentDocument) return false;
  var s = f.contentDocument.querySelector('[data-cp="ready|sentinel"]');
  if (!s) return false;
  var cs = f.contentWindow.getComputedStyle(s);
  return cs.color === 'rgb(0, 0, 0)' && cs.backgroundColor === 'rgb(255, 255, 255)';
})()`

// setTokenInputJS sets a token control's text input and fires a real 'input'
// event, the exact path a keystroke takes through the debounce handler.
func setTokenInputJS(key, value string) string {
	return fmt.Sprintf(`(function(){
  var input = document.querySelector('[data-token=%[1]q]:not([data-type="color-swatch"])');
  if (!input) return 'no input for %[1]s';
  input.value = %[2]q;
  input.dispatchEvent(new Event('input', { bubbles: true }));
  return true;
})()`, key, value)
}

// primaryColorIsJS is truthy once the preview's primary-fg|primary probe,
// whose background is var(--color-primary), resolves to the expected rgb.
// Reaching this state proves the edit round-tripped through applyToken →
// RegisterThemeVariant → the swapped app.css → a re-resolved var().
func primaryColorIsJS(wantRGB string) string {
	return fmt.Sprintf(`(function(){
  var f = document.getElementById('te-frame');
  if (!f || !f.contentDocument) return false;
  var p = f.contentDocument.querySelector('[data-cp="primary-fg|primary"]');
  if (!p) return false;
  return f.contentWindow.getComputedStyle(p).backgroundColor === %q;
})()`, wantRGB)
}

// primaryColorJS returns the preview's resolved --color-primary as rgb(...).
const primaryColorJS = `(function(){
  var f = document.getElementById('te-frame');
  if (!f || !f.contentDocument) return null;
  var p = f.contentDocument.querySelector('[data-cp="primary-fg|primary"]');
  if (!p) return null;
  return f.contentWindow.getComputedStyle(p).backgroundColor;
})()`

// contrastPanelJS returns the contrast panel's visibility + text.
const contrastPanelJS = `(function(){
  var el = document.getElementById('te-contrast');
  if (!el) return { hidden: true, text: '' };
  return { hidden: el.hidden, text: el.textContent };
})()`

type contrastPanelState struct {
	Hidden bool   `json:"hidden"`
	Text   string `json:"text"`
}

// contrastPanelMentionsJS is truthy once the visible panel names the pair.
func contrastPanelMentionsJS(pair string) string {
	return fmt.Sprintf(`(function(){
  var el = document.getElementById('te-contrast');
  if (!el || el.hidden) return false;
  return el.textContent.indexOf(%q) !== -1;
})()`, pair)
}

// contrastPanelLacksJS is truthy once the panel no longer mentions the pair.
func contrastPanelLacksJS(pair string) string {
	return fmt.Sprintf(`(function(){
  var el = document.getElementById('te-contrast');
  if (!el) return true;
  return el.textContent.indexOf(%q) === -1;
})()`, pair)
}

// evalString runs a JS expression in the top frame and returns its result
// as a string. chromedp actions must execute via Run; a bare Evaluate
// returns an Action (not an error), so wrapping is what actually sends it.
func evalString(t *testing.T, ctx context.Context, expr string) string {
	t.Helper()
	var s string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(expr, &s)); err != nil {
		t.Fatalf("evaluate: %v", err)
	}
	return s
}

// evalPanel reads the contrast panel's visibility + text.
func evalPanel(t *testing.T, ctx context.Context) contrastPanelState {
	t.Helper()
	var p contrastPanelState
	if err := chromedp.Do(ctx, chromedptest.EvalInto(contrastPanelJS, &p)); err != nil {
		t.Fatalf("evaluate panel: %v", err)
	}
	return p
}

// ---------------------------------------------------------------------------
// Tests.
// ---------------------------------------------------------------------------

// 1. An edit reaches the rendered preview. Set color-primary to a distinctive
// value and assert the preview iframe's RESOLVED --color-primary actually
// changed: the core round trip, untested before.
func TestThemeEditPreviewReceivesEdit(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	_, base := newThemeEditE2EServer(t)
	ctx := themeBrowserCtx(t)
	navigateEditor(t, ctx, base)

	before := evalString(t, ctx, primaryColorJS)

	// #166534 = rgb(22, 101, 52); the default primary is near-black (#18181B),
	// so a change here is unambiguous, and the green clears 7.13:1 under
	// white ink: the theme guard refuses a primary pair below 4.5:1.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](setTokenInputJS("color-primary", "#166534")),
		chromedp.Poll[chromedp.Void](primaryColorIsJS("rgb(22, 101, 52)")),
	); err != nil {
		t.Fatalf("edit never reached the rendered preview: %v", err)
	}

	after := evalString(t, ctx, primaryColorJS)
	if after == before {
		t.Fatalf("preview primary did not change (before=%s after=%s) — the edit did not reach the rendered iframe", before, after)
	}
	if after != "rgb(22, 101, 52)" {
		t.Errorf("preview primary = %s, want rgb(22, 101, 52)", after)
	}
}

// 2. The contrast panel can report a failure. Set color-text to a poor-
// contrast value and assert the panel names the failing pair; then restore a
// passing value and assert the panel drops it. A check that cannot fail is
// the defect class this guards.
//
// The default theme already trips four DARK-mode findings (white text on the
// light dark-mode status tones); those are real, but out of scope here. This
// test isolates the LIGHT text|surface pair: it is clean on the default, so a
// failing edit is the only thing that can introduce it, and restoring the
// value is the only thing that can remove it.
func TestThemeEditContrastPanelReportsFailure(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("e2e: -short")
	}
	_, base := newThemeEditE2EServer(t)
	ctx := themeBrowserCtx(t)
	navigateEditor(t, ctx, base)

	// text|surface passes in both schemes on the default theme (light text
	// #18181B on #FFFFFF; dark text #FAFAFA on #18181B), so it is absent.
	panel := evalPanel(t, ctx)
	if strings.Contains(panel.Text, "text|surface") {
		t.Fatalf("text|surface should pass on the default theme, but the panel already names it: %q", panel.Text)
	}

	// #999999 on the default light surface (#FFFFFF) is ~2.85:1, below the
	// 4.5 threshold the checker enforces.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](setTokenInputJS("color-text", "#999999")),
		chromedp.Poll[chromedp.Void](contrastPanelMentionsJS("text|surface")),
	); err != nil {
		t.Fatalf("contrast panel never reported the failing pair: %v", err)
	}
	panel = evalPanel(t, ctx)
	if panel.Hidden {
		t.Fatal("contrast panel is hidden after a failing edit — a check that cannot fail is the defect class this test exists for")
	}
	if !strings.Contains(panel.Text, "text|surface") {
		t.Errorf("panel does not name the failing pair text|surface: %q", panel.Text)
	}

	// Restore a passing value; the panel must drop the pair it reported.
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](setTokenInputJS("color-text", "#000000")),
		chromedp.Poll[chromedp.Void](contrastPanelLacksJS("text|surface")),
	); err != nil {
		t.Fatalf("contrast panel never dropped the pair after restoring a passing value: %v", err)
	}
	panel = evalPanel(t, ctx)
	if strings.Contains(panel.Text, "text|surface") {
		t.Errorf("contrast panel still names text|surface after restoring a passing value: %q", panel.Text)
	}
}
