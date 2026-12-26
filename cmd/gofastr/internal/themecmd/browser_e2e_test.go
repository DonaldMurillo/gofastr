package themecmd

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/netguard"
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
