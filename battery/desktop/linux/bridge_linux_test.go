//go:build linux && (amd64 || arm64)

package linux

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/gtk"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/middleware"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

type bridgeScreen struct{}

func (bridgeScreen) Render() render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text("GoFastr Linux bridge"))
}

// Kept in its own test so a failure names the battery bridge, not the shell.
// This covers the real battery boot cookie, authenticated JS bridge and native
// capability calls, beyond the shell's standalone WebKit transport test.
func TestNativeGoFastrBridge(t *testing.T) {
	if os.Getenv("GOFASTR_LINUX_NATIVE") != "1" {
		t.Skip("set GOFASTR_LINUX_NATIVE=1 in a graphical session")
	}
	t.Setenv(desktop.DataDirEnv, t.TempDir())
	t.Setenv("GOFASTR_ISOLATION", "off")
	site := appui.NewApp("Linux bridge")
	layout := appui.NewLayout("main", appui.LayoutSpec{}, func(_ context.Context, l *appui.LayoutTree) render.HTML {
		return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())
	})
	site.Register("/", bridgeScreen{}, layout)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "linux-bridge"}),
		framework.WithSecurityHeaders(middleware.SecurityHeadersConfig{PermissionsPolicy: "microphone=(self), camera=(self)"}))
	app.Mount(uihost.New(site))
	shell := New().(*linuxShell)
	battery := desktop.New(desktop.Config{ID: "dev.gofastr.linux-bridge-test", Title: "Linux Bridge Test", Shell: shell})
	app.RegisterBattery(battery)
	result := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	go func() {
		defer shell.Quit()
		result <- exerciseBridge(ctx, battery, shell)
	}()
	if err := battery.Run(app); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
func exerciseBridge(ctx context.Context, battery *desktop.Battery, shell *linuxShell) error {
	evaluator, err := waitForBridge(ctx, battery)
	if err != nil {
		return err
	}
	value, err := evaluator.EvalAsync(ctx, `return await __gofastr.desktop.window.title()`)
	if err != nil || string(value) != `{"title":"Linux Bridge Test"}` {
		return fmt.Errorf("native bridge title: %s (%v)", value, err)
	}
	if err := exerciseClipboard(ctx, evaluator, shell); err != nil {
		return err
	}
	if err := exerciseCapture(ctx, evaluator, shell); err != nil {
		return err
	}
	if err := checkPageSandbox(); err != nil {
		return err
	}
	return checkPageNeedsSession(ctx, evaluator)
}

func waitForBridge(ctx context.Context, battery *desktop.Battery) (desktop.PageEvaluator, error) {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if w, ok := battery.Window(); ok {
			evaluator := w.(desktop.PageEvaluator)
			value, err := evaluator.EvalAsync(ctx, `return !!(window.__gofastr && __gofastr.desktop && __gofastr.desktop.window)`)
			if err == nil && string(value) == "true" {
				return evaluator, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}

func exerciseClipboard(ctx context.Context, evaluator desktop.PageEvaluator, shell *linuxShell) error {
	shell.ScriptPrompts(desktop.DecisionAllowOnce, desktop.DecisionAllowOnce)
	if _, err := evaluator.EvalAsync(ctx, `return await __gofastr.desktop.clipboard.writeText({text:"real GoFastr bridge"})`); err != nil {
		return fmt.Errorf("bridge clipboard write: %w", err)
	}
	value, err := evaluator.EvalAsync(ctx, `return await __gofastr.desktop.clipboard.readText()`)
	if err != nil || string(value) != `{"text":"real GoFastr bridge"}` {
		return fmt.Errorf("bridge clipboard read: %s (%v)", value, err)
	}
	return nil
}

// checkPageNeedsSession asks for the page from outside the app. The URL has no
// boot token and this independent client has no session cookie.
func checkPageNeedsSession(ctx context.Context, evaluator desktop.PageEvaluator) error {
	value, err := evaluator.EvalAsync(ctx, `return location.origin`)
	if err != nil {
		return err
	}
	if len(value) < 2 {
		return fmt.Errorf("invalid origin %s", value)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, string(value[1:len(value)-1])+"/", nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		return fmt.Errorf("unauthenticated page status %d, want 403", response.StatusCode)
	}
	return nil
}

// exerciseCapture asks for the microphone, the camera and the screen from the
// app's own page.
func exerciseCapture(ctx context.Context, evaluator desktop.PageEvaluator, shell *linuxShell) error {
	if err := useMockCaptureDevices(shell); err != nil {
		return err
	}
	for _, media := range []string{"audio", "video"} {
		value, err := evaluator.EvalAsync(ctx, `return await navigator.mediaDevices.getUserMedia({`+media+`: true}).then(s => s.getTracks().map(t => { t.stop(); return t.kind }).join(), e => e.name)`)
		if err != nil || string(value) != `"`+media+`"` {
			return fmt.Errorf("capture %s on the app's own page: %s (%v)", media, value, err)
		}
	}
	value, err := evaluator.EvalAsync(ctx, `return await navigator.mediaDevices.getDisplayMedia({video: true}).then(() => "granted", e => "refused")`)
	if err != nil || string(value) != `"refused"` {
		return fmt.Errorf("screen capture: %s (%v), want refused", value, err)
	}
	return nil
}

// checkPageSandbox wants the page's process sandboxed wherever the system
// allows it.
func checkPageSandbox() error {
	if want, got := sandboxRefusal() == "", childNamed("bwrap"); got != want {
		return fmt.Errorf("web process sandboxed = %v, want %v (%s)", got, want, sandboxRefusal())
	}
	return nil
}

// useMockCaptureDevices gives the page WebKit's built-in test microphone and
// camera, so the permission answer is tested on a machine that has neither.
func useMockCaptureDevices(shell *linuxShell) error {
	webkit, err := gtk.DlopenGlobal("libwebkit2gtk-4.1.so.0")
	if err != nil {
		return err
	}
	set, err := gtk.Dlsym(webkit, "webkit_settings_set_enable_mock_capture_devices")
	if err != nil {
		return err
	}
	return shell.Main(func() {
		shell.mu.RLock()
		defer shell.mu.RUnlock()
		for _, w := range shell.windows {
			call(set, call(gtk.Sym.WebkitWebViewGetSettings, w.webview), 1)
		}
	})
}

// childNamed reports whether this process started a program called name that
// is still running.
func childNamed(name string) bool {
	stats, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, path := range stats {
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), fmt.Sprintf("(%s) ", name)) {
			fields := strings.Fields(string(data[strings.LastIndexByte(string(data), ')')+1:]))
			if len(fields) > 1 && fields[1] == fmt.Sprint(os.Getpid()) {
				return true
			}
		}
	}
	return false
}
