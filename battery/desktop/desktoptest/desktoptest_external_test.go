package desktoptest_test

import (
	"context"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

func TestSettingsReopenCreatesFreshWindow(t *testing.T) {
	app := newTestApp(t, desktop.Config{Settings: &desktop.WindowSpec{Path: "/settings", Title: "Preferences"}})
	harness := desktoptest.Run(t, app.app, app.d)
	harness.OpenSettings()
	previous := harness.Window("settings")
	previous.SetTitle("Old window")
	previous.Eval("oldGeneration()")
	harness.CloseWindow("settings")
	harness.OpenSettings()
	current := harness.Window("settings")
	if current == previous || current.Closed() || current.Title() != "Preferences" {
		t.Errorf("reopened window = %p closed=%v title=%q; previous=%p", current, current.Closed(), current.Title(), previous)
	}
	if slices.Contains(current.Evals(), "oldGeneration()") || slices.Contains(current.Titles(), "Old window") {
		t.Error("reopened window inherited the previous generation's record")
	}
	for _, window := range []struct {
		value *desktoptest.Window
		want  bool
	}{{previous, true}, {current, false}} {
		state, ok := any(window.value).(interface{ IsClosed() bool })
		if !ok || state.IsClosed() != window.want {
			t.Errorf("window closed state known=%v, want closed=%v", ok, window.want)
		}
	}
	config, _ := harness.Shell.Config()
	config.OnWindowClosed("settings")
	if !slices.Contains(harness.WindowIDs(), "settings") {
		t.Error("delayed close callback removed the live replacement")
	}
}

// testPhrase defines a test-only phrase whose English is s.
func testPhrase(s string) i18n.Phrase {
	key := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	return i18n.Define("desktoptest_test."+key, s)
}

// containerLayout is the plain page-column layout the window tests
// render their screens under: the content in a centered ui.Container.
func containerLayout(name string) *appui.Layout {
	return appui.NewLayout(name, appui.LayoutSpec{}, func(_ context.Context, l *appui.LayoutTree) render.HTML {
		return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())
	})
}

// A connection that reached the listener but never sent a request (a
// WebView's speculative preconnect, an http.Transport's spare dial)
// must not hold the battery's 5 s drain on quit. Before the framework
// closed StateNew connections at the start of its drain, this shape
// made Quit report "draining http server: context deadline exceeded"
// once in about a dozen -race runs of this package.
func TestQuitIgnoresAConnThatNeverSentARequest(t *testing.T) {
	ta := newTestApp(t, desktop.Config{Title: "Harness"})
	h := desktoptest.Run(t, ta.app, ta.d)
	c, err := net.Dial("tcp", h.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// Let Serve accept it: a connection still in the listen backlog is
	// never tracked and proves nothing.
	time.Sleep(100 * time.Millisecond)

	started := time.Now()
	if err := h.Quit(); err != nil {
		t.Fatalf("Quit with an idle new connection open: %v", err)
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("Quit took %v with an idle new connection open", took)
	}
}

type earlyExitShell struct{ desktop.Shell }

func (earlyExitShell) Run(context.Context, desktop.WindowConfig, func(desktop.Window)) error {
	return nil
}

func TestMain(tests *testing.M) {
	mode := os.Getenv("GOFASTR_TEST_NATIVE_BOOT")
	if mode == "" {
		os.Exit(tests.Run())
	}
	os.Exit(desktoptest.NativeMain(tests, func() (*framework.App, *desktop.Battery, error) {
		var shell desktop.Shell = earlyExitShell{desktoptest.NewShell()}
		if mode == "unsupported" {
			shell = desktop.NewUnsupportedShell()
		}
		app := framework.NewApp()
		app.Mount(uihost.New(appui.NewApp("Readiness")))
		battery := desktop.New(desktop.Config{ID: "test.native.readiness", Shell: shell})
		app.RegisterBattery(battery)
		return app, battery, nil
	}))
}

func TestNativeBootProbe(t *testing.T) {
	if os.Getenv("GOFASTR_TEST_NATIVE_BOOT") == "" {
		t.Skip("subprocess readiness probe")
	}
	desktoptest.Native(t)
}

func TestNativeBootRequiresReadiness(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"early", "unsupported"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, executable, "-test.run=^TestNativeBootProbe$")
			command.WaitDelay = time.Second
			command.Env = append(os.Environ(), "GOFASTR_TEST_NATIVE_BOOT="+mode,
				"GOFASTR_DESKTOP_DATA_DIR="+t.TempDir(), "GOFASTR_ISOLATION=off", "GOFASTR_NATIVE_TIMEOUT=5s")
			output, err := command.CombinedOutput()
			if mode == "early" && (err == nil || !strings.Contains(string(output), "before page readiness")) {
				t.Errorf("clean exit before readiness must fail explicitly: err=%v\n%s", err, output)
			}
			if mode == "unsupported" && err != nil {
				t.Errorf("unsupported shell must retain its skip: %v\n%s", err, output)
			}
		})
	}
}

func TestWindowChromeEmitsActivity(t *testing.T) {
	app := newTestApp(t, desktop.Config{
		Tray:     &desktop.Tray{Title: "Tray", CloseHidesWindow: true},
		Settings: &desktop.WindowSpec{Path: "/settings", Title: "Preferences"},
	})
	harness := desktoptest.Run(t, app.app, app.d)
	harness.CloseMainWindow()
	harness.WaitEvent("window_blur")
	if !harness.Window("main").Hidden() {
		t.Fatal("closing to tray did not hide the main window")
	}
	if err := harness.Window("main").Focus(); err != nil {
		t.Fatal(err)
	}
	harness.WaitEvent("window_focus")
	if harness.Window("main").Hidden() {
		t.Fatal("focusing did not reveal the main window")
	}
	harness.OpenSettings()
	if err := harness.Window("settings").Focus(); err != nil {
		t.Fatal(err)
	}
	harness.WaitEvent("window_focus")
}
