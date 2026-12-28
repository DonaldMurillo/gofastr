package themecmd

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/runtime/minify"
	"github.com/DonaldMurillo/gofastr/core-ui/style"
	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/framework/gallery"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	uitheme "github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
)

func TestMain(m *testing.M) { clitest.Main(m) }

func newBrowserThemeServer(t *testing.T, variantDelay time.Duration) (*ThemeEditServer, *httptest.Server) {
	t.Helper()
	outDir := filepath.Join(t.TempDir(), "theme")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := uitheme.Default()
	a := app.NewApp("theme-edit-browser").WithTheme(base)
	a.Register("/preview", &GalleryPreviewScreen{}, nil)
	srv := &ThemeEditServer{
		Host:    uihost.New(a, uihost.WithCustomCSS(previewChromeCSS+contrastProbeCSS())),
		Base:    base,
		Working: base,
		OutPath: filepath.Join(outDir, "theme.go"),
		Hosts:   []string{"127.0.0.1:0"},
		Origins: []string{"http://127.0.0.1:0"},
		Token:   "browser-test-token", // not-a-secret: fixture bearer for in-process test server
	}
	var h http.Handler = srv
	if variantDelay > 0 {
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/__gofastr/app.css") && r.URL.Query().Get("t") != "" {
				time.Sleep(variantDelay)
			}
			srv.ServeHTTP(w, r)
		})
	}
	httpSrv := httptest.NewServer(h)
	t.Cleanup(httpSrv.Close)
	srv.Hosts, srv.Origins = netguard.LoopbackGuards(httpSrv.Listener.Addr().String())
	return srv, httpSrv
}

const (
	tePreviewReadyJS = `(function () {
  var f = document.getElementById('te-frame');
  if (!f || !f.contentDocument) return false;
  var s = f.contentDocument.querySelector('[data-cp="ready|sentinel"]');
  if (!s) return false;
  var cs = f.contentWindow.getComputedStyle(s);
  return cs.color === 'rgb(0, 0, 0)' && cs.backgroundColor === 'rgb(255, 255, 255)';
})()`
	teContrastPanelJS = `(function(){
  var el = document.getElementById('te-contrast');
  if (!el) return { hidden: true, text: '' };
  return { hidden: el.hidden, text: el.textContent || '' };
})()`
	teStatusTextJS   = `(document.getElementById('te-status').textContent) || ''`
	tePrimaryColorJS = `(function(){ var f=document.getElementById('te-frame'); var p=f&&f.contentDocument&&f.contentDocument.querySelector('[data-cp="primary-fg|primary"]'); return p?f.contentWindow.getComputedStyle(p).backgroundColor:''; })()`
	tePreviewBtnBgJS = `(function(){ var f=document.getElementById('te-frame'); var b=f&&f.contentDocument&&f.contentDocument.querySelector('.fui-button--primary'); return b?f.contentWindow.getComputedStyle(b).backgroundColor:''; })()`
)

type contrastPanelState struct {
	Hidden bool   `json:"hidden"`
	Text   string `json:"text"`
}

func teSetControlJS(key, value string) string {
	return fmt.Sprintf(`(function () {
  var el = document.querySelector('[data-token=%[1]q]:not([data-type="color-swatch"])');
  if (!el) throw new Error('no text input for ' + %[1]q);
  el.focus(); el.value = %[2]q; el.dispatchEvent(new Event('input', { bubbles: true }));
  return el.value;
})()`, key, value)
}

func teReadControlJS(key string) string {
	return fmt.Sprintf(`(function () { var el = document.querySelector('[data-token=%q]:not([data-type="color-swatch"])'); return el ? el.value : ''; })()`, key)
}

func tePreviewTokenJS(cssVar string) string {
	return fmt.Sprintf(`(function () { var f = document.getElementById('te-frame'); if (!f || !f.contentDocument) return ''; var v = f.contentWindow.getComputedStyle(f.contentDocument.documentElement).getPropertyValue(%q); return v ? String(v).trim() : ''; })()`, cssVar)
}

func teTypeAndWriteJS(key, value string) string {
	return fmt.Sprintf(`(function () {
  var el = document.querySelector('[data-token=%[1]q]:not([data-type="color-swatch"])');
  if (!el) throw new Error('no input for ' + %[1]q);
  el.focus(); el.value = %[2]q; el.dispatchEvent(new Event('input', { bubbles: true }));
  document.getElementById('te-write').click();
})()`, key, value)
}

func tePickSelectJS(key, value string) string {
	return fmt.Sprintf(`(function () { var el = document.querySelector('select[data-token=%[1]q]'); if (!el) throw new Error('no select for ' + %[1]q); el.value = %[2]q; el.dispatchEvent(new Event('input', { bubbles: true })); return el.value; })()`, key, value)
}

func openEditorBrowser(t *testing.T, variantDelay time.Duration) (*ThemeEditServer, context.Context) {
	t.Helper()
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	srv, httpSrv := newBrowserThemeServer(t, variantDelay)
	ctx := chromedptest.Context(t, chromedptest.WindowSize(1280, 800))
	if err := chromedp.Do(ctx,
		chromedptest.Send(page.BringToFront, cdp.Empty{}),
		chromedp.Navigate(httpSrv.URL+"/"),
		chromedp.WaitVisible(chromedp.ID(`te-write`)),
	); err != nil {
		t.Fatalf("navigate to editor: %v", err)
	}
	waitUntil(t, 15*time.Second, "preview iframe ready", func() bool {
		var ready bool
		return chromedp.Do(ctx, chromedptest.EvalInto(tePreviewReadyJS, &ready)) == nil && ready
	})
	return srv, ctx
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func evalStr(t *testing.T, ctx context.Context, expr string) string {
	t.Helper()
	var s string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(expr, &s)); err != nil {
		t.Fatalf("eval: %v", err)
	}
	return s
}

func evalPanel(t *testing.T, ctx context.Context) contrastPanelState {
	t.Helper()
	var p contrastPanelState
	if err := chromedp.Do(ctx, chromedptest.EvalInto(teContrastPanelJS, &p)); err != nil {
		t.Fatalf("eval panel: %v", err)
	}
	return p
}

func execJS(t *testing.T, ctx context.Context, expr string) {
	t.Helper()
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](expr)); err != nil {
		t.Fatalf("exec JS: %v", err)
	}
}

func waitStatusContains(t *testing.T, ctx context.Context, want string, timeout time.Duration) {
	t.Helper()
	var last string
	waitUntil(t, timeout, "status containing "+want, func() bool {
		var s string
		if chromedp.Do(ctx, chromedptest.EvalInto(teStatusTextJS, &s)) == nil {
			last = s
			return strings.Contains(s, want)
		}
		return false
	})
	_ = last
}

func TestEditReachesPreview(t *testing.T) {
	t.Parallel()
	_, ctx := openEditorBrowser(t, 0)
	const want = "#166534"
	execJS(t, ctx, teSetControlJS("color-primary", want))
	waitUntil(t, 12*time.Second, "--color-primary "+want, func() bool {
		var got string
		return chromedp.Do(ctx, chromedptest.EvalInto(tePreviewTokenJS("--color-primary"), &got)) == nil &&
			strings.EqualFold(strings.TrimSpace(got), want)
	})
}

func TestSwatchPickSyncsThroughHeadless(t *testing.T) {
	t.Parallel()
	_, ctx := openEditorBrowser(t, 0)
	var synced bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`(function () {
		var swatch = document.querySelector('[data-token="color-primary"][data-type="color-swatch"]'); // not-a-secret: control selector
		var shell = swatch && swatch.closest('[data-hui-color]');
		if (!swatch || !shell) return false;
		shell.setAttribute('data-invalid', '');
		swatch.value = '#7c3aed';
		swatch.dispatchEvent(new Event('input', { bubbles: true }));
		return true;
	})()`, &synced)); err != nil || !synced {
		t.Fatalf("swatch pick failed (err=%v synced=%v)", err, synced)
	}
	waitUntil(t, 12*time.Second, "swatch sync to #7c3aed", func() bool {
		var text, preview string
		var invalid bool
		if err := chromedp.Do(ctx,
			chromedptest.EvalInto(teReadControlJS("color-primary"), &text),
			chromedptest.EvalInto(`(function(){ var s=document.querySelector('[data-token="color-primary"][data-type="color-swatch"]'); var sh=s&&s.closest('[data-hui-color]'); return sh?sh.hasAttribute('data-invalid'):true; })()`, &invalid), // not-a-secret: control selector
			chromedptest.EvalInto(tePreviewTokenJS("--color-primary"), &preview),
		); err != nil {
			return false
		}
		return strings.EqualFold(strings.TrimSpace(text), "#7c3aed") && !invalid && strings.EqualFold(strings.TrimSpace(preview), "#7c3aed")
	})
}

func TestContrastPanelReportsFailure(t *testing.T) {
	t.Parallel()
	_, ctx := openEditorBrowser(t, 0)
	time.Sleep(500 * time.Millisecond)
	if p := evalPanel(t, ctx); strings.TrimSpace(p.Text) != "" {
		t.Fatalf("default theme fails contrast check: %q", p.Text)
	}
	original := evalStr(t, ctx, teReadControlJS("color-text"))
	execJS(t, ctx, teSetControlJS("color-text", "#999999"))
	waitUntil(t, 12*time.Second, "text|surface light failure", func() bool {
		p := evalPanel(t, ctx)
		return !p.Hidden && strings.Contains(p.Text, "text|surface") && strings.Contains(p.Text, "light")
	})
	execJS(t, ctx, teSetControlJS("color-text", original))
	waitUntil(t, 12*time.Second, "text|surface cleared", func() bool {
		return !strings.Contains(evalPanel(t, ctx).Text, "text|surface")
	})
}

func TestWriteIncludesLastEdit(t *testing.T) {
	t.Parallel()
	srv, ctx := openEditorBrowser(t, 0)
	const want = "#1D4ED8"
	execJS(t, ctx, teTypeAndWriteJS("color-primary", want))
	waitStatusContains(t, ctx, "wrote", 12*time.Second)
	got, err := os.ReadFile(srv.OutPath)
	if err != nil || !strings.Contains(string(got), want) {
		t.Fatalf("written file missing %q (%v):\n%s", want, err, clitest.Truncate(string(got), 600))
	}
}

func TestWriteBlocksOnInvalidPendingEdit(t *testing.T) {
	t.Parallel()
	srv, ctx := openEditorBrowser(t, 0)
	execJS(t, ctx, teTypeAndWriteJS("color-primary", "red;}"))
	var status string
	waitUntil(t, 12*time.Second, "terminal write status", func() bool {
		var s string
		if chromedp.Do(ctx, chromedptest.EvalInto(teStatusTextJS, &s)) == nil {
			status = strings.TrimSpace(s)
			return strings.Contains(status, "color-primary") || strings.Contains(status, "wrote")
		}
		return false
	})
	if strings.Contains(status, "wrote") || !strings.Contains(status, "color-primary") {
		t.Fatalf("unexpected status %q", status)
	}
	if _, err := os.Stat(srv.OutPath); err == nil {
		t.Fatalf("writeback reached disk despite invalid pending edit; status=%q", status)
	}
}

func TestContrastCheckRunsAfterLateStylesheetLoad(t *testing.T) {
	t.Parallel()
	_, ctx := openEditorBrowser(t, 2*time.Second)
	time.Sleep(500 * time.Millisecond)
	if p := evalPanel(t, ctx); strings.Contains(p.Text, "text|surface") && strings.Contains(p.Text, "light") {
		t.Fatalf("default theme already fails light text|surface: %q", p.Text)
	}
	execJS(t, ctx, teSetControlJS("color-text", "#999999"))
	waitUntil(t, 10*time.Second, "late stylesheet light text|surface failure", func() bool {
		p := evalPanel(t, ctx)
		return !p.Hidden && strings.Contains(p.Text, "text|surface") && strings.Contains(p.Text, "light")
	})
}

func writeTwiceStep(t *testing.T, ctx context.Context, key, value, statusSub string) {
	t.Helper()
	execJS(t, ctx, teSetControlJS(key, value))
	waitStatusContains(t, ctx, "updated", 8*time.Second)
	if err := chromedp.Do(ctx, chromedp.Click(chromedp.ID(`te-write`))); err != nil {
		t.Fatalf("click Write: %v", err)
	}
	waitStatusContains(t, ctx, statusSub, 12*time.Second)
}

func TestWriteTwiceInSession(t *testing.T) {
	t.Parallel()
	srv, ctx := openEditorBrowser(t, 0)
	writeTwiceStep(t, ctx, "color-primary", "#101010", "wrote")
	writeTwiceStep(t, ctx, "color-primary", "#202020", "wrote")
	if got, err := os.ReadFile(srv.OutPath); err != nil || !strings.Contains(string(got), "#202020") {
		t.Fatalf("second write did not land (%v):\n%s", err, clitest.Truncate(string(got), 600))
	}
}

func TestReservedErrorNodeFillsAndClears(t *testing.T) {
	t.Parallel()
	_, ctx := openEditorBrowser(t, 0)
	probe := `(function () {
  var el = document.querySelector('[data-token="color-primary"]:not([data-type="color-swatch"])'); // not-a-secret: control selector
  var errEl = document.getElementById(el.id + '-error');
  return (errEl ? errEl.textContent : '') + '\u0000' + (el.getAttribute('aria-invalid') || '');
})()`
	readErr := func() (string, string) {
		msg, inv, _ := strings.Cut(evalStr(t, ctx, probe), "\u0000")
		return strings.TrimSpace(msg), strings.TrimSpace(inv)
	}
	execJS(t, ctx, teSetControlJS("color-primary", "not-a-color"))
	waitUntil(t, 12*time.Second, "error node filled + aria-invalid", func() bool {
		msg, inv := readErr()
		return msg != "" && inv == "true"
	})
	execJS(t, ctx, teSetControlJS("color-primary", "#166534"))
	waitUntil(t, 12*time.Second, "error node cleared", func() bool {
		msg, inv := readErr()
		return msg == "" && inv == ""
	})
}

func TestComponentOptionSelectReachesPreviewAndWriteBack(t *testing.T) {
	t.Parallel()
	srv, ctx := openEditorBrowser(t, 0)
	before := evalStr(t, ctx, tePreviewBtnBgJS)
	if before == "" || before == "rgba(0, 0, 0, 0)" {
		t.Fatalf("unexpected baseline button background: %q", before)
	}
	execJS(t, ctx, tePickSelectJS("component.button.treatment", "outline"))
	waitStatusContains(t, ctx, "updated component.button.treatment", 12*time.Second)
	waitUntil(t, 12*time.Second, "primary button transparent", func() bool {
		return evalStr(t, ctx, tePreviewBtnBgJS) == "rgba(0, 0, 0, 0)"
	})
	execJS(t, ctx, `document.getElementById('te-write').click()`)
	waitStatusContains(t, ctx, "wrote", 12*time.Second)
	src, err := os.ReadFile(srv.OutPath)
	if err != nil || !strings.Contains(string(src), `"button.treatment": "outline"`) {
		t.Fatalf("written theme missing outline treatment (%v)", err)
	}
	for _, o := range uitheme.Options() {
		if o.Key != "button.treatment" && !regexp.MustCompile(regexp.QuoteMeta(`"`+o.Key+`":`)+`\s+"`).MatchString(string(src)) {
			t.Errorf("written theme dropped untouched option %q", o.Key)
		}
	}
}

func TestThemeEditPreviewReceivesEdit(t *testing.T) {
	t.Parallel()
	_, ctx := openEditorBrowser(t, 0)
	before := evalStr(t, ctx, tePrimaryColorJS)
	execJS(t, ctx, teSetControlJS("color-primary", "#166534"))
	waitUntil(t, 12*time.Second, "preview primary rgb(22, 101, 52)", func() bool {
		return evalStr(t, ctx, tePrimaryColorJS) == "rgb(22, 101, 52)"
	})
	if after := evalStr(t, ctx, tePrimaryColorJS); after == before || after != "rgb(22, 101, 52)" {
		t.Fatalf("preview primary before=%s after=%s", before, after)
	}
}

func TestThemeEditContrastPanelReportsFailure(t *testing.T) {
	t.Parallel()
	_, ctx := openEditorBrowser(t, 0)
	if p := evalPanel(t, ctx); strings.Contains(p.Text, "text|surface") {
		t.Fatalf("text|surface should pass on default theme: %q", p.Text)
	}
	execJS(t, ctx, teSetControlJS("color-text", "#999999"))
	waitUntil(t, 12*time.Second, "panel names text|surface", func() bool {
		p := evalPanel(t, ctx)
		return !p.Hidden && strings.Contains(p.Text, "text|surface")
	})
	execJS(t, ctx, teSetControlJS("color-text", "#000000"))
	waitUntil(t, 12*time.Second, "panel drops text|surface", func() bool {
		return !strings.Contains(evalPanel(t, ctx).Text, "text|surface")
	})
}

func TestPreviewOpensGalleryWidgets(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("boots Chrome")
	}
	_, server := newBrowserThemeServer(t, 0)
	for _, name := range []string{"site-demo-modal", "site-demo-drawer", "site-demo-bottomsheet", "ui-sidebar-drawer"} {
		t.Run(name, func(t *testing.T) { previewOpensGalleryWidget(t, server.URL, name) })
	}
}

func previewOpensGalleryWidget(t *testing.T, base, name string) {
	ctx := chromedptest.Context(t, chromedptest.WindowSize(600, 800))
	visible := fmt.Sprintf(`(() => {
		const w = document.querySelector('[data-cui-widget="%s"]');
		return !!w && !w.hidden && getComputedStyle(w).display !== 'none'
			&& w.matches(':modal')
			&& w.getAnimations({subtree: true}).every(a => a.playState !== 'running');
	})()`, name)
	if err := chromedp.Do(ctx,
		chromedp.Navigate(base+"/preview"),
		axetest.WaitReady(),
		chromedp.Click(chromedp.CSS(fmt.Sprintf(`button[data-cui-open="%s"]`, name))),
		chromedp.Poll[chromedp.Void](visible, chromedp.WithPollingTimeout(5*time.Second)),
	); err != nil {
		t.Fatalf("gallery trigger did not open %s: %v", name, err)
	}
	if dir := os.Getenv("GOFASTR_VISUAL_DIR"); dir != "" {
		var screenshot []byte
		if err := chromedp.Do(ctx, chromedptest.Into(&screenshot, chromedp.CaptureScreenshot())); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".png"), screenshot, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func newTestServer(t *testing.T) *ThemeEditServer {
	t.Helper()
	outDir := filepath.Join(t.TempDir(), "theme")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	base := uitheme.Default()
	a := app.NewApp("theme-edit-test").WithTheme(base)
	a.Register("/preview", &GalleryPreviewScreen{}, nil)
	return &ThemeEditServer{
		Host:    uihost.New(a),
		Base:    base,
		Working: base,
		OutPath: filepath.Join(outDir, "theme.go"),
		Hosts:   []string{"127.0.0.1:0"},
		Origins: []string{"http://127.0.0.1:0"},
		Token:   "test-token", // not-a-secret: fixture bearer for the in-process test server
	}
}

func doThemeReq(srv *ThemeEditServer, method, path, body, host, origin string, withAuth bool) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if host != "" {
		req.Host = host
	} else {
		req.Host = "127.0.0.1:0"
	}
	if withAuth {
		req.Header.Set("Authorization", "Bearer "+srv.Token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestThemeEditCSPExemptionIsLocal(t *testing.T) {
	page, err := os.ReadFile("theme_edit_page.go")
	if err != nil {
		t.Fatal(err)
	}
	server, err := os.ReadFile("theme_edit.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.ReplaceAll(string(page), "\r\n", "\n"), "// check-csp:ignore-file\n") {
		t.Error("theme_edit_page.go lacks the exemption for its inline script and style")
	}
	if strings.HasPrefix(strings.ReplaceAll(string(server), "\r\n", "\n"), "// check-csp:ignore-file\n") {
		t.Error("theme_edit.go carries a CSP exemption despite emitting no inline script or style")
	}
}

func TestThemeEditVariantCSSCarriesEditedValue(t *testing.T) {
	srv := newTestServer(t)
	hash, err := srv.applyToken("color-primary", "#B91C1C")
	if err != nil || hash == "" {
		t.Fatalf("applyToken: hash=%q err=%v", hash, err)
	}
	rec := httptest.NewRecorder()
	srv.Host.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/__gofastr/app.css?t="+hash, nil))
	if rec.Code != 200 {
		t.Fatalf("app.css?t=%s: status %d", hash, rec.Code)
	}
	if !strings.Contains(rec.Body.String(), minify.ServedCSS("--color-primary: #B91C1C")) {
		t.Fatalf("variant CSS missing edited value:\n%s", clitest.Truncate(rec.Body.String(), 400))
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("variant Cache-Control = %q, want immutable", cc)
	}
}

func TestThemeEditApplyRejectsInvalidValue(t *testing.T) {
	srv := newTestServer(t)
	before := srv.Working.Colors.Primary.Value
	_, err := srv.applyToken("color-primary", "red; --x:}body{display:none}")
	if err == nil {
		t.Fatal("ApplyTokens accepted a CSS-escaping value")
	}
	if !strings.Contains(err.Error(), "color-primary") {
		t.Errorf("error does not name offending key: %v", err)
	}
	if srv.Working.Colors.Primary.Value != before {
		t.Error("working theme mutated despite rejection")
	}
}

func TestThemeEditApplyRejectsUnknownKey(t *testing.T) {
	if _, err := newTestServer(t).applyToken("color-nonexistent", "#000000"); err == nil {
		t.Fatal("ApplyTokens accepted an unknown key")
	}
}

func rejectSmuggledApply(t *testing.T, body, what, why string) {
	t.Helper()
	srv := newTestServer(t)
	before := srv.Working.Colors.Primary.Value
	rec := doThemeReq(srv, http.MethodPost, "http://127.0.0.1:0/__theme/apply", body, "", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /__theme/apply with %s returned %d %q — %s; want 400", what, rec.Code, rec.Body.String(), why)
	}
	if after := srv.Working.Colors.Primary.Value; after != before {
		t.Errorf("%s mutated color-primary %q -> %q", what, before, after)
	}
}

func TestThemeApplyRejectsDuplicateKeys(t *testing.T) {
	t.Parallel()
	rejectSmuggledApply(t,
		`{"key":"color-primary","value":"#00FF00","key":"color-primary","value":"#FF0000"}`,
		"duplicate key/value pairs", "last-wins smuggled the second value")
}

func TestThemeApplyRejectsCaseFoldedKeys(t *testing.T) {
	t.Parallel()
	rejectSmuggledApply(t,
		`{"key":"color-primary","value":"#00FF00","Key":"color-primary","Value":"#FF0000"}`,
		"case-folded Key/Value keys", "the folded spelling still binds the field last-wins")
}

func TestTokenControlType(t *testing.T) {
	for _, c := range []struct{ key, want string }{
		{"color-primary", "color"}, {"dark.color-primary", "color"}, {"color-text-muted", "color"},
		{"z-modal", "number"}, {"font-weight-bold", "number"},
		{"spacing-md", "number-px"}, {"radii-lg", "number-px"}, {"breakpoint-md", "number-px"},
		{"component.density", "select"}, {"component.button.treatment", "select"}, {"component.field.radius", "select"},
		{"shadow-md", "text"}, {"duration-fast", "text"}, {"easing-spring", "text"},
		{"text-base", "text"}, {"tk-kw", "text"}, {"dark.tk-kw", "text"}, {"unknown-future-token", "text"},
	} {
		if got := tokenControlType(c.key); got != c.want {
			t.Errorf("tokenControlType(%q) = %q, want %q", c.key, got, c.want)
		}
	}
}

func renderControlsBody(t *testing.T, srv *ThemeEditServer) string {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Host = "127.0.0.1:0"
	srv.ServeControlsPage(rec, req)
	if rec.Code != 200 {
		t.Fatalf("controls page status %d, want 200", rec.Code)
	}
	return rec.Body.String()
}

func TestThemeEditControlsPageContainsTokenControls(t *testing.T) {
	body := renderControlsBody(t, newTestServer(t))
	if !strings.Contains(body, `data-token="color-primary"`) { // not-a-secret: DOM attribute selector
		t.Errorf("controls page missing color-primary:\n%s", clitest.Truncate(body, 400))
	}
	if !strings.Contains(body, `name="theme-edit-token"`) {
		t.Error(`controls page missing name="theme-edit-token"`)
	}
}

func checkComponentSelectsOrderAndMarkup(t *testing.T, body string) {
	t.Helper()
	last := -1
	for _, o := range uitheme.Options() {
		at := strings.Index(body, `data-token="component.`+o.Key+`"`) // not-a-secret: control selector
		if at <= last {
			t.Errorf("component option %q renders out of catalogue order", o.Key)
		}
		if at == -1 || !strings.Contains(body[max(0, at-40):at], "<select") {
			t.Errorf("component option %q renders as something other than a select", o.Key)
		}
		last = at
	}
}

func TestThemeEditComponentOptionsRenderAsSelects(t *testing.T) {
	body := renderControlsBody(t, newTestServer(t))
	for _, m := range []string{"filled", "outline", "soft"} {
		if !strings.Contains(body, `value="`+m+`">`+m+`</option>`) {
			t.Errorf("button treatment select missing member %q", m)
		}
	}
	if !strings.Contains(body, `selected="" value="filled">filled</option>`) {
		t.Error("button treatment select does not preselect filled")
	}
	checkComponentSelectsOrderAndMarkup(t, body)
	labelFor := regexp.MustCompile(`<label[^>]*for="([^"]+)"[^>]*>Button treatment</label>`).FindStringSubmatch(body)
	if labelFor == nil {
		t.Fatal("Button treatment label missing or carries no for")
	}
	treatment := regexp.MustCompile(`<select[^>]*data-token="component.button.treatment"[^>]*>`).FindString(body) // not-a-secret: control selector
	if !strings.Contains(treatment, ` id="`+labelFor[1]+`"`) {
		t.Errorf("label for=%q != select id: %s", labelFor[1], treatment)
	}
	iColors, iComp, iDark := strings.Index(body, "Colors ("), strings.Index(body, "Component options (5)"), strings.Index(body, "Colors (dark)")
	if iColors < 0 || iComp < 0 || iDark < 0 || !(iColors < iComp && iComp < iDark) {
		t.Errorf("Component options group ordering invalid: colors=%d comp=%d dark=%d", iColors, iComp, iDark)
	}
}

func TestThemeEditApplyRequiresBearerToken(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"#000"}`, "", "", false)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("apply without token: status %d, want 401", rec.Code)
	}
}

func TestThemeEditWritebackHTTP(t *testing.T) {
	srv := newTestServer(t)
	rec := doThemeReq(srv, http.MethodPost, "/__theme/writeback", `{}`, "", "", true)
	if rec.Code != 200 {
		t.Fatalf("writeback: status %d — body: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(srv.OutPath); err != nil {
		t.Errorf("writeback did not create %s: %v", srv.OutPath, err)
	}
}

func TestThemeEditTokenIs32RandomBytes(t *testing.T) {
	tok, err := NewThemeEditToken()
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := hex.DecodeString(tok); err != nil || len(raw) != 32 {
		t.Fatalf("token %q is not 32 hex-encoded bytes (err %v)", tok, err)
	}
}

func TestThemeEditHostGuard(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodGet, "/", "", "evil.example.com:8080", "", false)
	if rec.Code != http.StatusForbidden {
		t.Errorf("Host guard: status %d for foreign Host, want 403", rec.Code)
	}
}

func TestThemeEditTokensEndpoint(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodGet, "/__theme/tokens", "", "", "", true)
	if rec.Code != 200 {
		t.Fatalf("tokens: status %d — body: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "color-primary") || !strings.Contains(body, `"type":"color"`) {
		t.Errorf("tokens response unexpected:\n%s", clitest.Truncate(body, 400))
	}
}

func TestThemeEditApplyHappyPath(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"#0F766E"}`, "", "http://127.0.0.1:0", true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"hash"`) {
		t.Fatalf("apply: status %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestThemeEditCheckOriginRejectsForeignOrigin(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"#000"}`, "", "http://evil.example.com", true)
	if rec.Code != http.StatusForbidden {
		t.Errorf("cross-origin apply: status %d, want 403", rec.Code)
	}
}

func TestThemeEditApplyMalformedBody(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `not json`, "", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("malformed apply: status %d, want 400", rec.Code)
	}
}

func TestThemeEditApplyCapsTheBody(t *testing.T) {
	if maxThemeEditBody != 64<<10 {
		t.Fatalf("maxThemeEditBody = %d, want 64 KiB", maxThemeEditBody)
	}
	body := `{"key":"color-primary","value":"` + strings.Repeat("a", maxThemeEditBody) + `"}`
	if rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", body, "", "", true); rec.Code != http.StatusBadRequest {
		t.Errorf("apply past body cap: status %d, want 400", rec.Code)
	}
}

func TestThemeEditApplyInvalidValueJSON(t *testing.T) {
	rec := doThemeReq(newTestServer(t), http.MethodPost, "/__theme/apply", `{"key":"color-primary","value":"red;}"}`, "", "", true)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Errorf("invalid apply: status %d, body %s", rec.Code, rec.Body.String())
	}
}

func TestThemeEditApplyRefusesBadComponentOptions(t *testing.T) {
	srv := newTestServer(t)
	before := make(map[string]string, len(srv.Working.Components))
	for k, v := range srv.Working.Components {
		before[k] = v
	}
	for _, body := range []string{
		`{"key":"component.button.treatment","value":"sparkly"}`,
		`{"key":"component.button.sparkle","value":"filled"}`,
	} {
		if code := doThemeReq(srv, http.MethodPost, "/__theme/apply", body, "", "", true).Code; code < 400 || code > 499 {
			t.Errorf("%s: status %d, want 4xx", body, code)
		}
	}
	if !reflect.DeepEqual(srv.Working.Components, before) {
		t.Errorf("refused component applies mutated working theme: %v", srv.Working.Components)
	}
}

func TestThemeEditUnknownAPIPath(t *testing.T) {
	if rec := doThemeReq(newTestServer(t), http.MethodGet, "/__theme/nope", "", "", "", true); rec.Code != http.StatusNotFound {
		t.Errorf("unknown API path: status %d, want 404", rec.Code)
	}
}

func TestThemeEditWritebackMethodGuard(t *testing.T) {
	if rec := doThemeReq(newTestServer(t), http.MethodGet, "/__theme/writeback", "", "", "", true); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET writeback: status %d, want 405", rec.Code)
	}
}

func TestThemeWriteRetriesAfterFailure(t *testing.T) {
	t.Parallel()
	server := newTestServer(t)
	write := func() int {
		return doThemeReq(server, http.MethodPost, "http://127.0.0.1:0/__theme/writeback", "", "", server.Origins[0], true).Code
	}
	if status := write(); status != http.StatusOK {
		t.Fatalf("first write: %d", status)
	}
	original, err := os.ReadFile(server.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(server.OutPath, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(server.OutPath, 0o644) })
	for _, color := range []string{"#B91C1C", "#166534"} {
		if _, err := server.applyToken("color-primary", color); err != nil {
			t.Fatal(err)
		}
		if status := write(); status != http.StatusInternalServerError {
			t.Fatalf("read-only write: %d", status)
		}
	}
	if unchanged, err := os.ReadFile(server.OutPath); err != nil || !bytes.Equal(original, unchanged) {
		t.Fatalf("failed write changed disk: %v", err)
	}
	if err := os.Chmod(server.OutPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if status := write(); status != http.StatusOK {
		t.Fatalf("retry after repairing permissions: %d", status)
	}
	if updated, err := os.ReadFile(server.OutPath); err != nil || !bytes.Contains(updated, []byte("#166534")) {
		t.Fatalf("retry did not save the working theme: %v", err)
	}
}

func checkWidgetCatalogForPage(t *testing.T, srv *ThemeEditServer, cookies []*http.Cookie, page string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/__gofastr/widgets?page="+page, nil)
	req.Host = "127.0.0.1:0"
	for _, cookie := range cookies {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("widget catalog for %s: status %d", page, rec.Code)
	}
	for _, name := range []string{"site-demo-modal", "site-demo-drawer", "site-demo-bottomsheet", "ui-sidebar-drawer"} {
		if got := strings.Contains(rec.Body.String(), `"name":"`+name+`"`); got != (page == "/preview") {
			t.Errorf("widget catalog for %s contains %s = %v", page, name, got)
		}
	}
}

func TestThemeEditServeHTTPDelegatesPreviewToHost(t *testing.T) {
	srv := newTestServer(t)
	rec := doThemeReq(srv, http.MethodGet, "/preview", "", "", "", false)
	if rec.Code != 200 {
		t.Fatalf("preview: status %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "/__gofastr/app.css") {
		t.Errorf("preview page missing app.css link:\n%s", clitest.Truncate(rec.Body.String(), 400))
	}
	if rec.Header().Get("X-Frame-Options") != "" {
		t.Errorf("preview page still carries X-Frame-Options: %q", rec.Header().Get("X-Frame-Options"))
	}
	cookies := rec.Result().Cookies()
	for _, page := range []string{"/preview", "/other"} {
		checkWidgetCatalogForPage(t, srv, cookies, page)
	}
}

func TestThemeEditControlsPageShowsTheWorkingTheme(t *testing.T) {
	srv := newTestServer(t)
	if _, err := srv.applyToken("color-primary", "#B91C1C"); err != nil {
		t.Fatalf("applyToken: %v", err)
	}
	rec := doThemeReq(srv, http.MethodGet, "/", "", srv.Hosts[0], "", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "#B91C1C") || !strings.Contains(body, `name="theme-edit-variant"`) {
		t.Errorf("controls page missing edited value or variant:\n%s", clitest.Truncate(body, 400))
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", got)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp != "frame-ancestors 'none'; base-uri 'none'" {
		t.Errorf("Content-Security-Policy = %q", csp)
	}
}

func TestThemeEditControlsEscapeAttributeValues(t *testing.T) {
	controls := renderTokenControls(map[string]string{
		"font-body": `"Ivy Mode", 'Comic Sans', serif`,
		"shadow-md": `0 1px 2px rgba(0,0,0,.2) /* <script>alert(1)</script> */`,
	})
	if strings.Contains(controls, `\"`) || strings.Contains(controls, "<script>") || !strings.Contains(controls, "&quot;Ivy Mode&quot;") {
		t.Errorf("unexpected attribute escaping:\n%s", clitest.Truncate(controls, 400))
	}
}

func TestThemeEditReleasesSupersededVariants(t *testing.T) {
	srv := newTestServer(t)
	for i, h := range []string{"#111111", "#222222", "#333333", "#444444", "#555555"} {
		if _, err := srv.applyToken("color-primary", h); err != nil {
			t.Fatalf("apply %d: %v", i, err)
		}
	}
	if got := srv.Host.ThemeVariantCount(); got > 1 {
		t.Fatalf("theme registry holds %d variants, want <= 1", got)
	}
}

func TestApplySameValueReleasesVariant(t *testing.T) {
	srv := newTestServer(t)
	for _, value := range []string{"#111111", "#111111", "#222222"} {
		if _, err := srv.applyToken("color-primary", value); err != nil {
			t.Fatalf("apply %s: %v", value, err)
		}
	}
	if got := srv.Host.ThemeVariantCount(); got != 1 {
		t.Fatalf("theme registry holds %d variants after duplicate edit, want 1", got)
	}
}

func TestApplyRefusesAThemeThatWouldPanicAtBoot(t *testing.T) {
	srv := newTestServer(t)
	for _, bad := range []struct{ key, value string }{
		{"spacing-md", "0px"}, {"radii-sm", "-2px"}, {"color-primary", "#FF0000"},
	} {
		if _, err := srv.applyToken(bad.key, bad.value); err == nil {
			t.Errorf("%s=%s was accepted; should fail validation", bad.key, bad.value)
		}
	}
	for _, ok := range []struct{ key, value string }{
		{"color-primary", "#0F766E"}, {"radii-sm", "0px"},
	} {
		if _, err := srv.applyToken(ok.key, ok.value); err != nil {
			t.Errorf("%s=%s refused: %v", ok.key, ok.value, err)
		}
	}
}

func checkDeclarationBreakersForKey(t *testing.T, srv *ThemeEditServer, key string, breakers []string) {
	t.Helper()
	for _, v := range breakers {
		before := srv.currentTokens()[key]
		if _, err := srv.applyToken(key, v); err == nil {
			t.Errorf("SECURITY: [theme-css-injection] token %q accepted %q", key, v)
		}
		if after := srv.currentTokens()[key]; after != before {
			t.Errorf("token %q mutated despite rejection: %q -> %q", key, before, after)
		}
	}
}

func TestThemeEditRejectsDeclarationBreaks(t *testing.T) {
	srv := newTestServer(t)
	breakers := []string{
		"#fff; } body { display:none } :root{ --x:1",
		"red; background:url(//evil.test/x)",
		"var(--color-primary)) url(",
		"#fff}",
		`"><img src=x onerror=PWN()>`,
	}
	for _, key := range []string{"color-primary", "dark.color-primary", "font-heading", "font-body", "shadow-md", "tk-kw", "text-base"} {
		checkDeclarationBreakersForKey(t, srv, key, breakers)
	}
	for _, tc := range []struct{ key, value string }{
		{"color-primary", "oklch(0.62 0.19 255)"},
		{"font-heading", "'Hanken Grotesk', ui-sans-serif, system-ui"},
		{"shadow-md", "0 4px 6px -1px rgb(0 0 0 / 0.1)"},
		{"text-base", "1rem"},
	} {
		if _, err := srv.applyToken(tc.key, tc.value); err != nil {
			t.Errorf("legitimate %s value %q rejected: %v", tc.key, tc.value, err)
		}
	}
}

func TestThemeEditSelectShowsAnUnmatchedValue(t *testing.T) {
	var opt uitheme.Option
	for _, o := range uitheme.Options() {
		if o.Key == "button.treatment" {
			opt = o
		}
	}
	h := string(componentOptionSelect(tokenControl{Key: "component.button.treatment", Value: "ghostly", Type: "select"}, opt))
	if !strings.Contains(h, `selected="" value="ghostly">ghostly</option>`) || strings.Count(h, `selected=""`) != 1 {
		t.Errorf("unmatched value not shown selected:\n%s", h)
	}
	h = string(componentOptionSelect(tokenControl{Key: "component.button.treatment", Value: "outline", Type: "select"}, opt))
	if strings.Contains(h, "ghostly") || !strings.Contains(h, `selected="" value="outline">`) {
		t.Errorf("member value should select that member:\n%s", h)
	}
}

func TestThemeEditUnknownComponentKeyFallsBackToText(t *testing.T) {
	out := string(renderOneControl(tokenControl{Key: "component.button.sparkle", Value: "x", Type: "select"}))
	if !strings.Contains(out, `data-token="component.button.sparkle"`) || !strings.Contains(out, "<input") || strings.Contains(out, "<select") || !strings.Contains(out, `value="x"`) { // not-a-secret: control selector
		t.Errorf("unknown component key fallback invalid:\n%s", out)
	}
}

func TestThemeEditGalleryPreviewRenders(t *testing.T) {
	html := string((&GalleryPreviewScreen{}).Render())
	for _, want := range []string{
		`data-cui-comp="ui-section"`, `data-cui-comp="ui-layout"`,
		`action="/__gallery/demo-form?demo=formrepeater"`, `action="/__gallery/demo-form?demo=repeater"`,
		"BlurHash decoded to a placeholder", `<div inert=""><form action="/forms/wizard"`,
		"data-cp=", "text-subtle|surface", "danger|danger-tint",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("preview missing %q", want)
		}
	}
	demos := 0
	for _, group := range gallery.Grouped() {
		for _, entry := range group.Entries {
			if !gallery.IsNoteOnly(entry.Slug) && entry.Demo != nil {
				demos++
			}
		}
	}
	if boxed := strings.Count(html, "</span><div>"); boxed < demos {
		t.Errorf("%d demos but only %d in a block box", demos, boxed)
	}
	rendered := html + previewChromeCSS
	for _, gone := range []string{"tp-category", "tp-demo", "tp-gallery", "tp-preview"} {
		if strings.Contains(rendered, gone) {
			t.Errorf("preview still carries hand-rolled %q hook", gone)
		}
	}
}

func TestThemeEditChromeHasNoBespokeClasses(t *testing.T) {
	body := renderControlsBody(t, newTestServer(t))
	if strings.Contains(body, "<style") {
		t.Error("chrome ships an inline <style> block")
	}
	if loc := regexp.MustCompile(`style="[^"]*"`).FindStringIndex(body); loc != nil {
		t.Errorf("chrome has inline style attr at %d", loc[0])
	}
	if !strings.Contains(body, `href="/__gofastr/app.css"`) || strings.Contains(body, `href="/__gofastr/app.css?t=`) {
		t.Error("chrome must link default /__gofastr/app.css without ?t=")
	}
	for _, want := range []string{
		`data-cui-comp="ui-workbench"`, `data-cui-comp="ui-form-field"`,
		`data-cui-comp="ui-callout"`, `data-cui-comp="ui-button"`,
		`data-cui-comp="fui-collapsible"`, `data-cui-comp="ui-color-field"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("chrome missing design-system marker %q", want)
		}
	}
}

func TestThemeEditContrastProbesAreNotInlineStyled(t *testing.T) {
	html := string(contrastProbeHTML())
	if strings.Contains(html, "style=") {
		t.Fatalf("contrast probes carry inline style:\n%s", html)
	}
	css := contrastProbeCSS()
	if len(contrastPairs) == 0 {
		t.Fatal("no contrast pairs declared")
	}
	for _, p := range contrastPairs {
		if !strings.Contains(html, "tp-probe--"+p.slug) || !strings.Contains(css, ".tp-probe--"+p.slug+" {") || !strings.Contains(css, p.fg) || !strings.Contains(css, p.bg) {
			t.Errorf("pair %q missing probe element or CSS rule", p.name)
		}
	}
	if !strings.Contains(css, "color-mix(in oklab, var(--color-danger) 15%") {
		t.Error("status-tone-on-its-own-tint pair missing from probe CSS")
	}
}

func TestContrastCompositesAlpha(t *testing.T) {
	for _, want := range []string{"return [d[0], d[1], d[2], d[3] / 255]", "function composite(", "var renderedFg = composite("} {
		if !strings.Contains(themeEditChromeJS, want) {
			t.Errorf("contrast script missing %q", want)
		}
	}
}

func TestThemeAppliesStayOrdered(t *testing.T) {
	for _, want := range []string{"var applyQueue = Promise.resolve();", "applyQueue = applyQueue.then(function()"} {
		if !strings.Contains(themeEditChromeJS, want) {
			t.Errorf("apply script missing %q", want)
		}
	}
}

func TestControlKeyEscapesEveryAttribute(t *testing.T) {
	controls := string(renderOneControl(tokenControl{Key: `color-a"b<c`, Value: "#000000", Type: "color"}))
	if strings.Contains(controls, `data-err-for=`) || !strings.Contains(controls, `data-field="color-a&quot;b&lt;c"`) || !strings.Contains(controls, `id="te-input-color-a-b-c-error"`) {
		t.Fatalf("unexpected control markup:\n%s", controls)
	}
}

func TestThemeSelectorsHandleQuotes(t *testing.T) {
	if strings.Contains(themeEditChromeJS, "cssEsc(") || !strings.Contains(themeEditChromeJS, "getAttribute(attr) === key") {
		t.Fatal("theme script selector handling regressed")
	}
}

func TestContrastFillsUseTheirOwnInk(t *testing.T) {
	want := map[string]string{"danger-fg|danger": "var(--color-danger-fg)", "success-fg|success": "var(--color-primary-fg)"}
	for _, p := range contrastPairs {
		if ink, ok := want[p.name]; ok {
			if p.fg != ink {
				t.Errorf("%s measures %s, want %s", p.name, p.fg, ink)
			}
			delete(want, p.name)
		}
	}
	if len(want) > 0 {
		t.Errorf("pairs missing: %v", want)
	}
}

func TestColorProbeUsesTwoSentinels(t *testing.T) {
	for _, want := range []string{"#010203", "#040506"} {
		if !strings.Contains(themeEditChromeJS, want) {
			t.Errorf("color parser lacks sentinel %s", want)
		}
	}
	if strings.Contains(themeEditChromeJS, "v !== '#000000'") {
		t.Fatal("color parser still rejects valid black spellings")
	}
}

type sendfileRecorder struct {
	*httptest.ResponseRecorder
	readFrom bool
}

func (r *sendfileRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom = true
	return io.Copy(r.ResponseRecorder, src)
}

func TestFrameWriterKeepsReadFrom(t *testing.T) {
	t.Parallel()
	inner := &sendfileRecorder{ResponseRecorder: httptest.NewRecorder()}
	fw := &frameFriendlyWriter{rw: inner}
	fw.Header().Set("X-Frame-Options", "DENY")
	if _, err := io.Copy(fw, io.LimitReader(strings.NewReader("x"), 1)); err != nil {
		t.Fatal(err)
	}
	if !inner.readFrom || inner.Header().Get("X-Frame-Options") != "" {
		t.Fatalf("readFrom=%v xfo=%q", inner.readFrom, inner.Header().Get("X-Frame-Options"))
	}
}

func TestFrameFriendlyWriterStripsHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	fw := &frameFriendlyWriter{rw: rec}
	fw.Header().Set("X-Frame-Options", "DENY")
	fw.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	_, _ = fw.Write([]byte("ok"))
	if rec.Header().Get("X-Frame-Options") != "" || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'self'") {
		t.Errorf("headers not adjusted: xfo=%q csp=%q", rec.Header().Get("X-Frame-Options"), rec.Header().Get("Content-Security-Policy"))
	}
}

func TestFrameWriterKeepsEveryCSPField(t *testing.T) {
	rec := httptest.NewRecorder()
	fw := &frameFriendlyWriter{rw: rec}
	fw.Header().Add("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
	fw.Header().Add("Content-Security-Policy", "frame-ancestors 'none', script-src 'self'")
	fw.WriteHeader(http.StatusOK)
	got := strings.Join(rec.Header().Values("Content-Security-Policy"), "\n")
	want := "default-src 'self'; frame-ancestors 'self'\nframe-ancestors 'self', script-src 'self'"
	if got != want {
		t.Fatalf("CSP fields = %q, want %q", got, want)
	}
}

type deadlineBase struct {
	*httptest.ResponseRecorder
	set bool
}

func (d *deadlineBase) SetWriteDeadline(time.Time) error { d.set = true; return nil }

func TestFrameFriendlyWriterReachesDeadline(t *testing.T) {
	base := &deadlineBase{ResponseRecorder: httptest.NewRecorder()}
	if err := http.NewResponseController(&frameFriendlyWriter{rw: base}).SetWriteDeadline(time.Now().Add(time.Second)); err != nil || !base.set {
		t.Fatalf("SetWriteDeadline through wrapper: %v (reached %v)", err, base.set)
	}
}

type previewFlushWriter struct{ *httptest.ResponseRecorder }

func (w previewFlushWriter) FlushError() error {
	w.Flush()
	return io.ErrClosedPipe
}

func TestFrameFriendlyWriterForwardsFlushError(t *testing.T) {
	base := previewFlushWriter{httptest.NewRecorder()}
	w := &frameFriendlyWriter{rw: base}
	w.Header().Set("X-Frame-Options", "DENY")
	if err := http.NewResponseController(w).Flush(); err != io.ErrClosedPipe {
		t.Errorf("preview Flush = %v, want %v", err, io.ErrClosedPipe)
	}
	if !base.Flushed || base.Result().Header.Get("X-Frame-Options") != "" {
		t.Error("preview headers were not adjusted before flushing")
	}
}

func TestFrameFriendlyWriterHeadersAfterUnsupportedFlush(t *testing.T) {
	rec := httptest.NewRecorder()
	w := &frameFriendlyWriter{rw: struct{ http.ResponseWriter }{rec}}
	w.Flush()
	w.Header().Set("X-Frame-Options", "DENY")
	w.WriteHeader(http.StatusOK)
	if got := rec.Result().Header.Get("X-Frame-Options"); got != "" {
		t.Fatalf("header after unsupported flush = %q", got)
	}
}

func TestThemeEditWritebackProducesParseableGo(t *testing.T) {
	srv := newTestServer(t)
	if err := srv.writeBack(); err != nil {
		t.Fatalf("writeBack: %v", err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, parser.AllErrors)
	if err != nil {
		t.Fatalf("emitted theme.go does not parse: %v\n%s", err, src)
	}
	if file.Name.Name != "theme" || !strings.Contains(string(src), "style.AutoFillNames(&App)") {
		t.Errorf("pkg=%q or missing AutoFillNames", file.Name.Name)
	}
}

func TestThemeEditWritebackIsByteStable(t *testing.T) {
	th := uitheme.Default()
	th.DarkCode, th.Components, th.Knobs = map[string]string{}, map[string]string{}, map[string]string{}
	for i := range 16 {
		k := "key" + strconv.Itoa(i)
		th.DarkCode[k], th.Components[k], th.Knobs[k] = "a", "b", "c"
	}
	first, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatal(err)
	}
	for range 8 {
		if again, _ := emitThemeGoSource(th, "theme"); string(again) != string(first) {
			t.Fatal("two emissions of one theme differ")
		}
	}
}

func extractDarkColorsMap(t *testing.T, cl *ast.CompositeLit) map[string]string {
	t.Helper()
	emitted := map[string]string{}
	for _, elt := range cl.Elts {
		pair, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		k, ok1 := pair.Key.(*ast.BasicLit)
		v, ok2 := pair.Value.(*ast.BasicLit)
		if !ok1 || !ok2 {
			continue
		}
		key, err1 := strconv.Unquote(k.Value)
		val, err2 := strconv.Unquote(v.Value)
		if err1 != nil || err2 != nil {
			t.Errorf("unquote %s:%s failed: %v %v", k.Value, v.Value, err1, err2)
			continue
		}
		emitted[key] = val
	}
	return emitted
}

func findDarkColorsMap(t *testing.T, file *ast.File) map[string]string {
	t.Helper()
	var emitted map[string]string
	ast.Inspect(file, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "DarkColors" {
			if cl, ok := kv.Value.(*ast.CompositeLit); ok {
				emitted = extractDarkColorsMap(t, cl)
				return false
			}
		}
		return true
	})
	return emitted
}

func TestThemeEditWritebackRoundTripsDarkPalette(t *testing.T) {
	th := uitheme.Default(uitheme.Overrides{
		Primary: "#0F766E",
		Dark:    &uitheme.Overrides{Primary: "#5EEAD4", Surface: "#10201E"},
	})
	src, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatalf("emitThemeGoSource: %v", err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, 0)
	if err != nil {
		t.Fatalf("parse theme.go: %v", err)
	}
	emitted := findDarkColorsMap(t, file)
	if emitted == nil || len(emitted) != len(th.DarkColors) {
		t.Fatalf("DarkColors emitted %d entries, want %d", len(emitted), len(th.DarkColors))
	}
	for k, v := range th.DarkColors {
		if emitted[k] != v {
			t.Errorf("dark token %q: emitted %q, want %q", k, emitted[k], v)
		}
	}
	if emitted["primary"] != "#5EEAD4" || emitted["surface"] != "#10201E" {
		t.Errorf("typed Dark override mismatch: primary=%q surface=%q", emitted["primary"], emitted["surface"])
	}
}

func TestThemeEditWritebackReflectsEditedValue(t *testing.T) {
	srv := newTestServer(t)
	if _, err := srv.applyToken("color-primary", "#166534"); err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil || !strings.Contains(string(src), `"#166534"`) {
		t.Fatalf("edited value not in written file (%v):\n%s", err, clitest.Truncate(string(src), 400))
	}
}

func TestThemeEditWritebackKeepsComponentOptions(t *testing.T) {
	srv := newTestServer(t)
	for _, kv := range [][2]string{{"component.density", "compact"}, {"component.button.treatment", "outline"}} {
		if _, err := srv.applyToken(kv[0], kv[1]); err != nil {
			t.Fatalf("applyToken(%s): %v", kv[0], err)
		}
	}
	if err := srv.writeBack(); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	if !strings.Contains(s, "Components: map[string]string{") ||
		!regexp.MustCompile(`"button\.treatment":\s+"outline",`).MatchString(s) ||
		!regexp.MustCompile(`"density":\s+"compact",`).MatchString(s) ||
		strings.Index(s, `"button.treatment"`) > strings.Index(s, `"density"`) {
		t.Errorf("Components emission invalid:\n%s", clitest.Truncate(s, 400))
	}
	if _, err := srv.applyToken("component.density", "Compact"); err == nil {
		t.Error("applyToken accepted an uppercase component value")
	}
}

var themeEditLiteralBreakers = []string{
	"x`+PWN()+`y",
	`x"+PWN()+"y`,
	"x\nfunc PWN() {}\nvar y = \"",
	"x\r\nPWN()",
}

func assertThemePayloadStayedData(t *testing.T, src []byte) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, parser.AllErrors)
	if err != nil {
		t.Fatalf("SECURITY: [injection] emitted theme.go does not parse: %v", err)
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && strings.Contains(id.Name, "PWN") {
			t.Fatalf("SECURITY: [injection] payload left literal and became identifier %q", id.Name)
			return false
		}
		return true
	})
}

func TestThemeEditWritebackInjectionSafety(t *testing.T) {
	for _, payload := range themeEditLiteralBreakers {
		label := strings.NewReplacer("\n", "N", "\r", "R", "`", "BT", `"`, "Q").Replace(payload)
		t.Run(label, func(t *testing.T) {
			th := uitheme.Default()
			clitest.InjectEveryThemeString(reflect.ValueOf(&th).Elem(), payload)
			th.Name = payload
			th.DarkColors = map[string]string{"primary": payload, payload: payload}
			th.DarkCode = map[string]string{"kw": payload, payload: payload}
			src, err := emitThemeGoSource(th, "theme")
			if err != nil {
				t.Fatalf("emitter rejected payload: %v", err)
			}
			assertThemePayloadStayedData(t, src)
		})
	}
}

func TestPackageNameForPath(t *testing.T) {
	root := t.TempDir()
	for _, c := range []struct{ path, want string }{
		{"theme/theme.go", "theme"},
		{"design-system/tokens.go", "design_system"},
	} {
		path := filepath.Join(root, c.path)
		if got := packageNameForPath(path); got != c.want {
			t.Errorf("packageNameForPath(%q) = %q, want %q", path, got, c.want)
		}
	}
}

func TestPackageNameForPathIsAlwaysALegalIdentifier(t *testing.T) {
	root := t.TempDir()
	for path, want := range map[string]string{
		"design-system/theme.go": "design_system",
		"my.theme/theme.go":      "my_theme",
		"2tokens/theme.go":       "_2tokens",
		"type/theme.go":          "type_",
		"theme/theme.go":         "theme",
		"---/theme.go":           "theme",
		"my theme/theme.go":      "my_theme",
	} {
		full := filepath.Join(root, path)
		got := packageNameForPath(full)
		if got != want {
			t.Errorf("packageNameForPath(%q) = %q, want %q", full, got, want)
		}
		if _, err := parser.ParseFile(token.NewFileSet(), "x.go", "package "+got+"\n", 0); err != nil {
			t.Errorf("packageNameForPath(%q) = %q does not parse: %v", full, got, err)
		}
	}
}

func TestDurationLiteral(t *testing.T) {
	for _, c := range []struct{ d, want string }{
		{"150ms", "150 * time.Millisecond"},
		{"1s", "1000 * time.Millisecond"},
		{"2.5ms", "2500 * time.Microsecond"},
	} {
		d, err := time.ParseDuration(c.d)
		if err != nil {
			t.Fatalf("parse %s: %v", c.d, err)
		}
		if got := durationLiteral(d); got != c.want {
			t.Errorf("durationLiteral(%s) = %q, want %q", c.d, got, c.want)
		}
	}
}

func TestWriteBackRefusesLateFile(t *testing.T) {
	srv := newTestServer(t)
	const existing = "package palette\n"
	if err := os.WriteFile(srv.OutPath, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err == nil {
		t.Fatal("writeBack replaced a late-created file without --force")
	}
	if got, err := os.ReadFile(srv.OutPath); err != nil || string(got) != existing {
		t.Fatalf("late-created file changed: %q (%v)", got, err)
	}
}

func TestWriteBackReplacesAtomically(t *testing.T) {
	srv := newTestServer(t)
	srv.force = true
	if err := os.WriteFile(srv.OutPath, []byte("package old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err != nil {
		t.Fatalf("writeBack: %v", err)
	}
	if got, err := os.ReadFile(srv.OutPath); err != nil || string(got) == "package old\n" {
		t.Fatalf("writeBack did not replace contents (%v)", err)
	}
	after, err := os.Stat(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && os.SameFile(before, after) {
		t.Fatal("writeBack truncated in place instead of replacing atomically")
	}
}

func TestWriteBackUsesSiblingPackage(t *testing.T) {
	srv := newTestServer(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(srv.OutPath), "palette.go"), []byte("package palette\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := srv.writeBack(); err != nil {
		t.Fatalf("writeBack: %v", err)
	}
	src, err := os.ReadFile(srv.OutPath)
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), srv.OutPath, src, parser.PackageClauseOnly)
	if err != nil || file.Name.Name != "palette" {
		t.Fatalf("generated package = %v (%v), want palette", file, err)
	}
}

func TestWritebackEmitsEveryTokenSet(t *testing.T) {
	src, err := emitThemeGoSource(uitheme.Default(), "theme")
	if err != nil {
		t.Fatal(err)
	}
	typ := reflect.TypeFor[style.Theme]()
	for i := range typ.NumField() {
		f := typ.Field(i)
		if f.Type.Kind() == reflect.Struct && !strings.Contains(string(src), "\t"+f.Name+": style."+f.Type.Name()+"{") {
			t.Errorf("write-back drops Theme.%s (%s)", f.Name, f.Type.Name())
		}
	}
}

func TestWritebackKeepsTypeScaleAndKnobs(t *testing.T) {
	th := uitheme.Default()
	th.Leading.Tight.Value = "1.05"
	th.Tracking.Wider.Value = "0.14em"
	th.Opacities.Muted.Value = "0.8"
	th.Knobs = map[string]string{
		"ui-checkbox-box-size": "20px",
		"ui-button-edge":       "var(--color-border-strong)",
	}
	src, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.ParseFile(token.NewFileSet(), "theme.go", src, parser.AllErrors); err != nil {
		t.Fatalf("emitted theme.go does not parse: %v", err)
	}
	flat := strings.Join(strings.Fields(string(src)), " ")
	for _, want := range []string{
		`Tight: style.LineHeight{Value: "1.05"},`,
		`Wider: style.LetterSpacing{Value: "0.14em"},`,
		`Muted: style.Opacity{Value: "0.8"},`,
		`Knobs: map[string]string{ "ui-button-edge": "var(--color-border-strong)", "ui-checkbox-box-size": "20px", },`,
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("emitted theme.go lacks %q:\n%s", want, src)
		}
	}
}

func checkEmittedTokenSetFields(t *testing.T, setName string, set reflect.Value, flat string, optional map[reflect.Type]bool) {
	t.Helper()
	for j := range set.NumField() {
		field, typ := set.Type().Field(j).Name, set.Field(j).Type().Name()
		has := strings.Contains(flat, field+": style."+typ+"{Value: ")
		unset := set.Field(j).FieldByName("Value").IsZero() && optional[set.Field(j).Type()]
		if has == unset {
			t.Errorf("%s.%s: emitted %v, unset optional %v", setName, field, has, unset)
		}
	}
}

func TestWritebackEmitsEveryToken(t *testing.T) {
	t.Parallel()
	th := uitheme.Default()
	style.AutoFillNames(&th)
	th.Strokes.Focus = style.Stroke{}
	th.Leading.Tight = style.LineHeight{}
	th.Tracking.Wider = style.LetterSpacing{}
	th.Opacities.Muted = style.Opacity{}
	src, err := emitThemeGoSource(th, "theme")
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(src)), " ")
	optional := map[reflect.Type]bool{
		reflect.TypeFor[style.Stroke]():        true,
		reflect.TypeFor[style.LineHeight]():    true,
		reflect.TypeFor[style.LetterSpacing](): true,
		reflect.TypeFor[style.Opacity]():       true,
	}
	tv := reflect.ValueOf(th)
	for i := range tv.NumField() {
		if set := tv.Field(i); set.Kind() == reflect.Struct {
			checkEmittedTokenSetFields(t, tv.Type().Field(i).Name, set, flat, optional)
		}
	}
	if strings.Contains(flat, "{Name: ") {
		t.Errorf("emitted file sets a token Name:\n%s", src)
	}
}
