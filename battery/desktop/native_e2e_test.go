//go:build desktop_e2e && darwin && (arm64 || amd64)

package desktop_test

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
	"github.com/DonaldMurillo/gofastr/battery/desktop/native"
	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// The battery's app-shell tests: the REAL darwin shell (AppKit +
// WKWebView) driven through the REAL battery with the exported
// desktoptest harness. This file owns the app under test and TestMain;
// shell_darwin_e2e_test.go owns the scenario that walks the whole
// shell. They replace browser_harness_e2e_test.go (deleted): desktop
// tests never run against a browser stand-in, the page half runs
// inside the WKWebView the app ships in.
//
// Run by hand on a Mac with a display (never in CI):
//
//	CGO_ENABLED=0 go test -count=1 -tags desktop_e2e -run . ./battery/desktop/
//
// TestMain runs the unit tests FIRST, in the pre-Run world
// (TestShellConstructsLazy pins DlopenCount 0, so no framework may
// load before m.Run returns; the old e2e TestMain did the same), then
// hands the process to desktoptest.NativePhase: one app, booted on the
// main goroutine the shell owns, with the native tests and the
// scenario driven from a goroutine once the page is ready.

// ─── The app under test ──────────────────────────────────────────────

// e2eTitle is the main window's configured title (and the app menu's).
const e2eTitle = "Desktop Shell E2E"

// e2eTrayTitle is the tray item's configured menu-bar title.
const e2eTrayTitle = "E2ENotes"

// e2eScheme is the deep-link scheme the app claims.
const e2eScheme = "e2enative"

// e2eAppID is the reverse-DNS app id (names the data dir).
const e2eAppID = "shell-e2e.gofastr.dev"

var e2eCount atomic.Int64

func e2eCountHTML() render.HTML {
	return render.Tag("strong", map[string]string{"id": "e2e-count"},
		render.Text(fmt.Sprintf("Count: %d", e2eCount.Load())))
}

type e2eHome struct{}

func (e2eHome) Render() render.HTML {
	region := interactive.BindHTML(render.Tag("div", nil, e2eCountHTML()), "e2e-count")
	btn := interactive.OnClick(
		ui.Button(ui.ButtonConfig{Label: "Increment"}),
		interactive.Post("/shell-e2e/counter").OnSuccess(interactive.SetSignal("e2e-count")),
	)
	return render.Tag("div", nil,
		render.Tag("h1", nil, render.Text("Shell E2E Home")),
		ui.Link(ui.LinkConfig{Href: "/two", Text: "Go to screen two"}),
		region,
		btn,
	)
}

type e2eTwo struct{}

func (e2eTwo) Render() render.HTML {
	return render.Tag("div", nil,
		render.Tag("h1", nil, render.Text("Shell E2E Second")),
		ui.Link(ui.LinkConfig{Href: "/", Text: "Back to home"}),
	)
}

type e2eSettings struct{}

func (e2eSettings) Render() render.HTML {
	return render.Tag("div", nil,
		render.Tag("h1", nil, render.Text("Shell E2E Settings")),
		ui.Link(ui.LinkConfig{Href: "/", Text: "Back to home"}),
	)
}

type e2eMini struct{}

func (e2eMini) Render() render.HTML {
	return render.Tag("div", nil,
		render.Tag("h1", nil, render.Text("Shell E2E Mini")),
	)
}

// e2eChrome is the phase 13 step's window: the page contract a
// material needs (transparent html and body, a left column the width
// of the configured sidebar zone) written as one fixture rule. The
// desktop theme ships this shape properly later; the step asserts the
// native side against the OS, so the fixture only has to let the
// effect show through.
type e2eChrome struct{}

func (e2eChrome) Render() render.HTML {
	style := render.Tag("style", nil, render.Text(
		"html,body{background:transparent}"+
			".chrome-sidebar{position:fixed;left:0;top:0;bottom:0;width:220px;"+
			"background:rgba(128,128,150,0.15);border-right:1px solid rgba(128,128,128,0.35)}"))
	return render.Tag("div", nil,
		style,
		render.Tag("div", map[string]string{"class": "chrome-sidebar"},
			render.Tag("h1", nil, render.Text("Sidebar zone")),
		),
		render.Tag("p", nil, render.Text("Chrome content column")),
	)
}

// e2eHandlerRan receives the menu Handler item's context error.
var e2eHandlerRan chan error

var nativeMainPanel = flag.Bool("desktop-main-panel", false, "run only the native main-panel test")

// e2eDataDir is the app's data dir under the phase's temp base
// (NativePhase points GOFASTR_DESKTOP_DATA_DIR at one when unset).
func e2eDataDir() string {
	return filepath.Join(os.Getenv(desktop.DataDirEnv), e2eAppID)
}

// buildNativeApp assembles the app the whole e2e build runs against:
// the uiApp shape (three screens, an island) plus everything the
// native tests and the scenario exercise: a menu, a tray, settings, a
// widget spec, and the deep-link scheme.
func buildNativeApp() (*framework.App, *desktop.Battery, error) {
	opts, err := desktop.AppOptions(e2eAppID)
	if err != nil {
		return nil, nil, err
	}
	fwApp := framework.NewApp(append(opts, framework.WithConfig(framework.AppConfig{Name: "shellE2E"}))...)

	site := uiapp.NewApp("shellE2E")
	layout := containerLayout("app")
	site.SetDefaultLayout(layout)
	site.Register("/", e2eHome{}, layout)
	site.Register("/two", e2eTwo{}, layout)
	site.Register("/settings", e2eSettings{}, layout)
	site.Register("/mini", e2eMini{}, layout)
	site.Register("/chrome", e2eChrome{}, layout)
	fwApp.Mount(uihost.New(site))

	fwApp.Router().Post("/shell-e2e/counter", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := e2eCount.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, "<strong id=\"e2e-count\">Count: %d</strong>", n)
	}))

	e2eHandlerRan = make(chan error, 1)
	cfg := desktop.Config{
		ID:      e2eAppID,
		Title:   e2eTitle,
		DataDir: e2eDataDir(),
		Width:   1100,
		Height:  800,
		Settings: &desktop.WindowSpec{
			Path:   "/settings",
			Title:  "Settings",
			Width:  420,
			Height: 320,
		},
		// A widget spec opens at launch: the NSPanel the phase asserts
		// on (borderless, floating, non-activating). It takes "w2";
		// later windows.open calls continue from "w3". The path is its
		// own screen: OpenWindow dedupes by path, and "/two" is what
		// the two-windows test and the scenario's styled window open.
		Widgets: []desktop.WindowSpec{desktop.Widget("/mini", 300, 200)},
		Tray: &desktop.Tray{
			Title:            e2eTrayTitle,
			Tooltip:          testPhrase("Shell E2E"),
			CloseHidesWindow: true,
			Menu: &desktop.Menu{Items: []desktop.MenuItem{
				{Title: testPhrase("Show Window"), Role: desktop.RoleShow},
				{Role: desktop.RoleQuit},
			}},
		},
		Menu: &desktop.Menu{Items: []desktop.MenuItem{
			{Title: testPhrase("Go"), Children: []desktop.MenuItem{
				{Title: testPhrase("Two"), Navigate: "/two", Key: "cmd+2"},
				{Title: testPhrase("Ping"), Handler: func(ctx context.Context) error {
					select {
					case e2eHandlerRan <- ctx.Err():
					default:
					}
					return nil
				}},
			}},
		}},
		DeepLink: &desktop.DeepLinkConfig{Scheme: e2eScheme},
		// RememberWindows: the phase step moves the real main window,
		// asserts state.json picked it up, and opens a framed
		// secondary window.
		RememberWindows: true,
	}
	if *nativeMainPanel {
		cfg.Style = desktop.WindowStyle{Panel: true, Float: true}
		cfg.Widgets = nil
		cfg.Tray = nil
	}
	b := native.New(cfg)
	fwApp.RegisterBattery(b)
	return fwApp, b, nil
}

// ─── TestMain and the phase driver ───────────────────────────────────

func TestMain(m *testing.M) {
	// Unit tests first, in the pre-Run world (the lazy-loading pin
	// needs DlopenCount 0, so m.Run must finish before AppKit loads).
	code := m.Run()
	if code == 0 {
		phase := runNativePhase
		if *nativeMainPanel {
			phase = func(h *desktoptest.NativeHarness) bool {
				return runPhaseTest(h, "MainPanelLaunch", phaseMainPanelLaunch)
			}
		}
		code = desktoptest.NativePhase(buildNativeApp, phase)
	}
	os.Exit(code)
}

func phaseMainPanelLaunch(t desktoptest.TB, h *desktoptest.NativeHarness) {
	w, ok := h.Battery.Window()
	if !ok {
		t.Fatalf("main window did not open")
	}
	st, err := h.WindowState(w.ID())
	if err != nil || st.Class != "NSPanel" || !st.Visible || st.Key {
		t.Fatalf("main panel state = %+v, err = %v, want visible, non-key NSPanel", st, err)
	}
	frame, err := w.Frame()
	if err != nil || frame.Width != st.Width || frame.Height != st.Height {
		t.Fatalf("Frame = %+v, err = %v, want OS dimensions %d×%d", frame, err, st.Width, st.Height)
	}
	if err := w.SetFrame(frame); err != nil {
		t.Fatalf("SetFrame: %v", err)
	}
	const title = "Updated panel title"
	if err := w.SetTitle(title); err != nil {
		t.Fatalf("SetTitle: %v", err)
	}
	if st, err := h.WindowState(w.ID()); err != nil || st.Title != title {
		t.Fatalf("native title = %q, err = %v, want %q", st.Title, err, title)
	}
	if err := w.SetSidebarWidth(160); err != nil {
		t.Fatalf("SetSidebarWidth: %v", err)
	}
	if err := w.Focus(); err != nil {
		t.Fatalf("Focus: %v", err)
	}
}

// runNativePhase drives the native tests and the scenario, in this
// order: the scenario ends by quitting the app, so it must be last.
func runNativePhase(h *desktoptest.NativeHarness) bool {
	fmt.Println("=== native phase (opens a window on the real shell)")
	ok := true
	steps := []struct {
		name string
		fn   func(t desktoptest.TB, h *desktoptest.NativeHarness)
	}{
		{"MainWindowHoldsThePage", phaseMainWindowHoldsPage},
		{"EvalAsyncGuards", phaseEvalAsyncGuards},
		{"BridgeAnswersThroughThePage", phaseBridgeThroughPage},
		{"PromptedCallsGate", phasePromptedCalls},
		{"EmitReachesPageListener", phaseEmitReachesListener},
		{"MenuNavigateMovesRealPage", phaseMenuMovesPage},
		{"TrayTitleReachesStatusItem", phaseTrayTitle},
		{"TwoWindowsTalkThroughBridge", phaseTwoWindows},
		{"WidgetSpecOpensAPanel", phaseWidgetSpec},
		{"DeepLinkNavigatesRealPage", phaseDeepLink},
		{"DeepLinkDuringDocumentLoad", phaseDeepLinkDuringLoad},
		{"PageStateRoundTrips", phasePageState},
		{"RemembersWindowFrames", phaseWindowState},
		{"ChromeContractOnTheOS", phaseWindowChrome},
		{"SnapshotDecodesAtWindowScale", phaseSnapshot},
		{"SnapshotAfterCancelIsFresh", phaseSnapshotAfterCancel},
		{"ForeignNavigationIsCancelled", phaseForeignNavigation},
		{"DockClick", phaseDockClick},
		{"ShellScenario", phaseShellScenario},
	}
	for _, step := range steps {
		if !runPhaseTest(h, step.name, step.fn) {
			ok = false
		}
	}
	return ok
}

// phaseAbort unwinds a failed phase test; the runner catches it.
type phaseAbort struct{ msg string }

// phaseT is desktoptest.TB for the hand-driven phase: a Fatalf aborts
// the current step and fails the run. testing.TB itself cannot be
// implemented outside package testing since Go 1.24 (it carries an
// unexported method), which is why desktoptest.TB exists.
type phaseT struct {
	name   string
	failed bool
}

func (p *phaseT) Helper() {}
func (p *phaseT) Name() string {
	return p.name
}
func (p *phaseT) Logf(format string, args ...any) {
	fmt.Printf("    %s: %s\n", p.name, fmt.Sprintf(format, args...))
}
func (p *phaseT) Fatal(args ...any) {
	p.failed = true
	panic(phaseAbort{msg: fmt.Sprint(args...)})
}
func (p *phaseT) Fatalf(format string, args ...any) {
	p.failed = true
	panic(phaseAbort{msg: fmt.Sprintf(format, args...)})
}

// runPhaseTest runs one hand-driven step, catching its abort.
func runPhaseTest(h *desktoptest.NativeHarness, name string, fn func(t desktoptest.TB, h *desktoptest.NativeHarness)) bool {
	t := &phaseT{name: name}
	h.SetTB(t)
	failed := true
	defer func() {
		switch r := recover(); {
		case r == nil:
			if failed {
				fmt.Printf("--- FAIL: %s\n", name)
			} else {
				fmt.Printf("--- PASS: %s\n", name)
			}
		default:
			ab, isAbort := r.(phaseAbort)
			if !isAbort {
				panic(r)
			}
			fmt.Printf("--- FAIL: %s: %s\n", name, ab.msg)
		}
	}()
	fn(t, h)
	failed = t.failed
	return !failed
}

// jsString decodes one JSON string result from the page.
func jsString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Sprintf("<not a string: %s>", raw)
	}
	return s
}

// wantCallOK fails unless the bridge call resolved.
func wantCallOK(t desktoptest.TB, r *desktoptest.CallResult, what string) json.RawMessage {
	t.Helper()
	if r == nil || !r.OK {
		t.Fatalf("%s rejected: code=%q message=%q", what, r.Code, r.Message)
	}
	return r.Result
}

// wantCallCode fails unless the bridge call rejected with code.
func wantCallCode(t desktoptest.TB, r *desktoptest.CallResult, code, what string) {
	t.Helper()
	if r == nil || r.OK {
		t.Fatalf("%s resolved, want rejection %q (result %s)", what, code, r.Result)
	}
	if r.Code != code {
		t.Fatalf("%s rejected with %q (%s), want %q", what, r.Code, r.Message, code)
	}
}

// ─── The native tests ────────────────────────────────────────────────

// phaseEvalAsyncGuards proves the harness's own guards on the real
// page: a value, undefined, a throw with its message, an awaited
// promise, and a hung evaluation timing out on the caller's context
// long before the 20 s cap.
func phaseEvalAsyncGuards(t desktoptest.TB, h *desktoptest.NativeHarness) {
	w, ok := h.Battery.Window()
	if !ok {
		t.Fatalf("no main window")
	}
	pe, ok := w.(desktop.PageEvaluator)
	if !ok {
		t.Fatalf("the window %T implements no desktop.PageEvaluator", w)
	}
	ctx := func(d time.Duration) (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), d)
	}

	c, cancel := ctx(30 * time.Second)
	r, err := pe.EvalAsync(c, "return 40 + 2")
	cancel()
	if err != nil || string(r) != "42" {
		t.Fatalf("a value: r=%s err=%v, want 42", r, err)
	}

	c, cancel = ctx(30 * time.Second)
	r, err = pe.EvalAsync(c, "return undefined")
	cancel()
	if err != nil || string(r) != "null" {
		t.Fatalf("undefined: r=%s err=%v, want null", r, err)
	}

	c, cancel = ctx(30 * time.Second)
	r, err = pe.EvalAsync(c, "return await new Promise(res => setTimeout(() => res({k: 7}), 50))")
	cancel()
	if err != nil || string(r) != `{"k":7}` {
		t.Fatalf("a promise: r=%s err=%v, want {\"k\":7}", r, err)
	}

	c, cancel = ctx(30 * time.Second)
	_, err = pe.EvalAsync(c, `throw new Error("e2e boom")`)
	cancel()
	var de *desktop.Error
	if !errors.As(err, &de) || de.Code != desktop.CodeInternal || !strings.Contains(de.Message, "e2e boom") {
		t.Fatalf("a throw: err=%v, want internal carrying the message", err)
	}

	c, cancel = ctx(1 * time.Second)
	start := time.Now()
	_, err = pe.EvalAsync(c, "await new Promise(res => setTimeout(res, 5000))")
	cancel()
	elapsed := time.Since(start)
	if !errors.As(err, &de) || de.Code != desktop.CodeInternal || de.Message != "page evaluation timed out" {
		t.Fatalf("a hung eval: err=%v, want internal \"page evaluation timed out\"", err)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("a hung eval with ctx 1s took %s; the context must bound the wait", elapsed)
	}
}

// phaseBridgeThroughPage: the bridge answers window.title through the
// real page.
func phaseBridgeThroughPage(t desktoptest.TB, h *desktoptest.NativeHarness) {
	var out struct {
		Title string `json:"title"`
	}
	if err := json.Unmarshal(wantCallOK(t, h.Call("window", "title", nil), "window.title"), &out); err != nil {
		t.Fatalf("window.title result: %v", err)
	}
	if out.Title != e2eTitle {
		t.Fatalf("window.title() through the page = %q, want %q", out.Title, e2eTitle)
	}
}

// phasePromptedCalls: an allowed notifications.show reaches the
// notification log (the unbundled host then answers unsupported, after
// recording), and a denied clipboard.readText rejects with denied.
func phasePromptedCalls(t desktoptest.TB, h *desktoptest.NativeHarness) {
	h.Answer(desktop.DecisionAllowOnce, desktop.DecisionDeny)
	wantCallCode(t, h.Call("notifications", "show", map[string]any{"title": "From the phase", "body": "b"}),
		desktop.CodeUnsupported, "notifications.show (unbundled)")
	found := false
	for _, n := range h.Notifications() {
		if n.Title == "From the phase" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the allowed notifications.show never reached the log: %+v", h.Notifications())
	}
	wantCallCode(t, h.Call("clipboard", "readText", nil), desktop.CodeDenied, "clipboard.readText")
}

// phaseEmitReachesListener: Battery.Emit reaches a page listener.
func phaseEmitReachesListener(t desktoptest.TB, h *desktoptest.NativeHarness) {
	h.RecordEvents(t, "exported")
	if err := h.Battery.Emit("exported", map[string]any{"path": "/tmp/notes.md", "n": 3}); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	ev := h.WaitEvent("exported")
	var p struct {
		Path string `json:"path"`
		N    int    `json:"n"`
	}
	if err := ev.Unmarshal(&p); err != nil || p.Path != "/tmp/notes.md" || p.N != 3 {
		t.Fatalf("listener payload = %s (err %v)", ev.Payload, err)
	}
}

// phaseMenuMovesPage: a menu Navigate item moves the real page; a
// Handler item runs its Go func.
func phaseMenuMovesPage(t desktoptest.TB, h *desktoptest.NativeHarness) {
	h.ClickMenu("Go", "Two")
	h.WaitLocation("/two")
	h.WaitText("h1", "Shell E2E Second")
	if got := h.Text("h1"); got != "Shell E2E Second" {
		t.Fatalf("h1 after the menu navigate = %q", got)
	}
	h.ClickMenu("Go", "Ping")
	select {
	case err := <-e2eHandlerRan:
		if err != nil {
			t.Fatalf("the Handler item ran with a dead context: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the Handler item never ran")
	}
	h.Navigate("/")
}

// phaseTrayTitle: tray.setTitle through the page reaches the real
// status item.
func phaseTrayTitle(t desktoptest.TB, h *desktoptest.NativeHarness) {
	reader, ok := h.Shell.(interface{ StatusItemTitle() string })
	if !ok {
		t.Fatalf("the shell %T exposes no StatusItemTitle", h.Shell)
	}
	if got := reader.StatusItemTitle(); got != e2eTrayTitle {
		t.Fatalf("status item title at boot = %q, want %q", got, e2eTrayTitle)
	}
	// The Tooltip phrase, rendered in the shell's language: the test
	// phrase has no catalog entry, so every language gets its English.
	tips, ok := h.Shell.(interface{ StatusItemToolTip() string })
	if !ok {
		t.Fatalf("the shell %T exposes no StatusItemToolTip", h.Shell)
	}
	if got := tips.StatusItemToolTip(); got != "Shell E2E" {
		t.Fatalf("status item tooltip = %q, want %q", got, "Shell E2E")
	}
	wantCallOK(t, h.Call("tray", "setTitle", map[string]any{"title": e2eTrayTitle + "2"}), "tray.setTitle")
	h.Wait("the status item title to change", func() bool {
		return reader.StatusItemTitle() == e2eTrayTitle+"2"
	})
	wantCallOK(t, h.Call("tray", "setTitle", map[string]any{"title": e2eTrayTitle}), "tray.setTitle back")
	h.Wait("the status item title to return", func() bool {
		return reader.StatusItemTitle() == e2eTrayTitle
	})
}

// phaseTwoWindows: a second window opened through the page receives a
// windows.post from main, and windows.self answers each window's own
// id.
func phaseTwoWindows(t desktoptest.TB, h *desktoptest.NativeHarness) {
	var opened struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(wantCallOK(t, h.Call("windows", "open", map[string]any{"path": "/two"}), "windows.open"), &opened); err != nil {
		t.Fatalf("windows.open result: %v", err)
	}
	if opened.ID == "" {
		t.Fatal("windows.open returned no id")
	}
	h.Wait("the second window", func() bool { return h.Window(opened.ID) != nil })
	nw := h.Window(opened.ID)
	h.Wait("the second page's runtime to load", func() bool {
		raw, err := nw.EvalQuiet(`if (!(window.__gofastr && window.__gofastr.desktop)) return false;` +
			` window.__phaseGot = null;` +
			` if (!window.__pingHooked) { window.__pingHooked = true;` +
			` window.__gofastr.desktop.on("ping_w2", p => { window.__phaseGot = p; }); }` +
			` return true;`)
		var b bool
		return err == nil && json.Unmarshal(raw, &b) == nil && b
	})

	wantCallOK(t, h.Call("windows", "post", map[string]any{
		"to":   opened.ID,
		"name": "ping_w2",
		// RawMessage keeps the sender's key order, which the arrival
		// check below asserts (a Go map would marshal alphabetically).
		"payload": json.RawMessage(`{"n":7,"from":"main"}`),
	}), "windows.post")
	h.Wait("the posted message to arrive", func() bool {
		raw, err := nw.EvalQuiet(`return window.__phaseGot === null ? null : JSON.stringify(window.__phaseGot)`)
		return err == nil && jsString(raw) == `{"n":7,"from":"main"}`
	})

	var selfMain struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(wantCallOK(t, h.Call("windows", "self", nil), "windows.self from main"), &selfMain); err != nil {
		t.Fatalf("windows.self from main: %v", err)
	}
	selfW2 := jsString(nw.Eval(t, `try { const r = await window.__gofastr.desktop.call("windows", "self", undefined);`+
		` return r.id; } catch (e) { return "err:" + (e && e.code); }`))
	if selfMain.ID != "main" || selfW2 != opened.ID {
		t.Fatalf("windows.self: main page %q, second page %q (want main and %q)", selfMain.ID, selfW2, opened.ID)
	}

	var closedRaw desktop.Window
	for _, w := range h.Battery.Windows() {
		if w.ID() == opened.ID {
			closedRaw = w
		}
	}
	if closedRaw == nil {
		t.Fatalf("window %s is not in Battery.Windows", opened.ID)
	}
	wantCallOK(t, h.Call("windows", "close", map[string]any{"id": opened.ID}), "windows.close")
	h.Wait("the second window to close", func() bool { return h.Window(opened.ID) == nil })

	// The closed window's handle is still held here. Close released its
	// web view, so an eval through the stale handle must report an error
	// rather than message a freed object, and a fresh open/close cycle
	// after it still works.
	if _, err := nw.EvalQuiet(`return 1`); err == nil {
		t.Fatal("eval on a closed window succeeded; want a closed-window error")
	}
	// The window's setters report it closed too, instead of a success
	// that changed nothing.
	for name, call := range map[string]func() error{
		"Focus":           closedRaw.Focus,
		"SetTitle":        func() error { return closedRaw.SetTitle("gone") },
		"SetFrame":        func() error { return closedRaw.SetFrame(desktop.Frame{X: 10, Y: 10, Width: 400, Height: 300}) },
		"SetSidebarWidth": func() error { return closedRaw.SetSidebarWidth(120) },
	} {
		if err := call(); err == nil {
			t.Fatalf("%s on a closed window succeeded; want a closed-window error", name)
		}
	}
	var again struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(wantCallOK(t, h.Call("windows", "open", map[string]any{"path": "/two"}), "windows.open again"), &again); err != nil {
		t.Fatalf("windows.open again: %v", err)
	}
	h.Wait("the reopened window", func() bool { return h.Window(again.ID) != nil })
	rw := h.Window(again.ID)
	h.Wait("the reopened page to answer", func() bool {
		raw, err := rw.EvalQuiet(`return 2`)
		return err == nil && string(raw) == "2"
	})

	// A close that lands while MakeKey waits for the main thread: the
	// call passed its open check, the window is gone when its main-thread
	// block runs, and it must report closed, not success. The main thread
	// is held while MakeKey queues behind it, then closes the window.
	d, ok := h.Shell.(desktop.NativeDriver)
	mainer, ok2 := h.Shell.(interface{ Main(func()) error })
	if !ok || !ok2 {
		t.Fatalf("the shell %T has no NativeDriver or Main", h.Shell)
	}
	keyErr := make(chan error, 1)
	var closeErr error
	if err := mainer.Main(func() {
		go func() { keyErr <- d.MakeKey(again.ID) }()
		time.Sleep(300 * time.Millisecond)
		closeErr = d.CloseWindowNative(again.ID)
	}); err != nil {
		t.Fatalf("holding the main thread: %v", err)
	}
	if closeErr != nil {
		t.Fatalf("closing the reopened window: %v", closeErr)
	}
	if err := <-keyErr; !errors.Is(err, desktop.ErrWindowClosed) {
		t.Fatalf("MakeKey on a window closed while it waited = %v; want desktop.ErrWindowClosed", err)
	}
	h.Wait("the reopened window to close", func() bool { return h.Window(again.ID) == nil })
}

// phaseWidgetSpec: the launch widget spec opened an NSPanel with no
// titled bit, at the floating level, never key.
func phaseWidgetSpec(t desktoptest.TB, h *desktoptest.NativeHarness) {
	const (
		maskTitled             = 1 << 0 // NSWindowStyleMaskTitled
		maskNonactivatingPanel = 1 << 7 // NSWindowStyleMaskNonactivatingPanel
		floatingLevel          = 3      // NSFloatingWindowLevel
	)
	st, err := h.WindowState("w2")
	if err != nil {
		t.Fatalf("the launch widget: %v", err)
	}
	if st.Class != "NSPanel" {
		t.Fatalf("the widget's class = %q, want NSPanel", st.Class)
	}
	if st.StyleMask&maskTitled != 0 {
		t.Fatalf("the widget's styleMask = %#x, want no titled bit", st.StyleMask)
	}
	if st.StyleMask&maskNonactivatingPanel == 0 {
		t.Fatalf("the widget's styleMask = %#x, want the non-activating bit", st.StyleMask)
	}
	if st.Level != floatingLevel {
		t.Fatalf("the widget's level = %d, want %d (floating)", st.Level, floatingLevel)
	}
	if st.Key {
		t.Fatal("the widget became the key window; a non-activating panel must not")
	}
}

// phaseDeepLink: a URL posted the way the OS does navigates the main
// page and delivers deep_link.
func phaseDeepLink(t desktoptest.TB, h *desktoptest.NativeHarness) {
	h.Navigate("/")
	h.RecordEvents(t, "deep_link")
	h.OpenURL(e2eScheme + "://two")
	h.WaitLocation("/two")
	ev := h.WaitEvent("deep_link")
	var p struct {
		URL  string `json:"url"`
		Path string `json:"path"`
	}
	if err := ev.Unmarshal(&p); err != nil || p.URL != e2eScheme+"://two" || p.Path != "/two" {
		t.Fatalf("deep_link payload = %s (err %v)", ev.Payload, err)
	}
}

// phaseDeepLinkDuringLoad: a link that arrives while the main window
// is loading a document, the cold-launch shape (the queued link is
// flushed right after the boot navigation, before /enter has
// answered). The window is parked on about:blank, a document load of
// the app's root starts, and the link is posted at once: the runtime
// is not there yet, so an eval of window.__gofastr.navigate throws
// and the window used to land on "/" with the link lost. Delivery
// waits for the page's runtime and the window lands on /two.
func phaseDeepLinkDuringLoad(t desktoptest.TB, h *desktoptest.NativeHarness) {
	w, ok := h.Battery.Window()
	if !ok {
		t.Fatalf("no main window")
	}
	raw, err := h.EvalQuiet("return location.origin")
	if err != nil {
		t.Fatalf("origin: %v", err)
	}
	var origin string
	if err := json.Unmarshal(raw, &origin); err != nil || origin == "" {
		t.Fatalf("origin = %s (%v)", raw, err)
	}
	if err := w.Navigate("about:blank"); err != nil {
		t.Fatalf("navigate about:blank: %v", err)
	}
	h.Wait("the blank page", func() bool {
		r, err := h.EvalQuiet("return typeof window.__gofastr")
		return err == nil && string(r) == `"undefined"`
	})
	if err := w.Navigate(origin + "/"); err != nil {
		t.Fatalf("navigate root: %v", err)
	}
	h.OpenURL(e2eScheme + "://two")
	h.WaitLocation("/two")
}

// phasePageState: the real page's bridge round-trips a state key
// (state.set then state.get through the typed namespace, driven by
// EvalAsync), the state_changed event reaches the page listener, and
// the value lands on disk in state.json.
func phasePageState(t desktoptest.TB, h *desktoptest.NativeHarness) {
	w, ok := h.Battery.Window()
	if !ok {
		t.Fatalf("no main window")
	}
	pe, ok := w.(desktop.PageEvaluator)
	if !ok {
		t.Fatalf("the window %T implements no desktop.PageEvaluator", w)
	}
	h.RecordEvents(t, "state_changed")
	// The typed namespace arrives with the bridge script; wait for it
	// rather than racing its loadModule handshake.
	h.Wait("the state namespace on the bridge", func() bool {
		raw, err := h.EvalQuiet(`return !!(window.__gofastr && window.__gofastr.desktop && window.__gofastr.desktop.state)`)
		var b bool
		return err == nil && json.Unmarshal(raw, &b) == nil && b
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, err := pe.EvalAsync(ctx, `const D = window.__gofastr.desktop;`+
		` await D.state.set({key: "page.demo", value: {n: 1}});`+
		` const got = await D.state.get({key: "page.demo"});`+
		` return got.value;`)
	if err != nil || string(raw) != `{"n":1}` {
		t.Fatalf("state round trip through the page: r=%s err=%v, want {\"n\":1}", raw, err)
	}
	ev := h.WaitEvent("state_changed")
	var p struct {
		Key string `json:"key"`
	}
	if err := ev.Unmarshal(&p); err != nil || p.Key != "page.demo" {
		t.Fatalf("state_changed payload = %s (err %v)", ev.Payload, err)
	}
	h.Wait("state.json to hold the value", func() bool {
		data, err := os.ReadFile(filepath.Join(e2eDataDir(), "state.json"))
		return err == nil && strings.Contains(string(data), `"page.demo"`)
	})
}

// phaseWindowState: SetFrame on the real main window, the windowDidMove
// delegate reports through OnWindowFrame, state.json holds the frame
// after the debounce, and a secondary window opened with a Frame lands
// exactly there per the OS's own WindowState.
func phaseWindowState(t desktoptest.TB, h *desktoptest.NativeHarness) {
	// A frame that fits any real display (the screen check would drop
	// one that is not, which is the unit suite's case).
	main := desktop.Frame{X: 60, Y: 80, Width: 900, Height: 640}
	h.MoveWindow("main", main)
	// The delegate reported and the read path round-trips the flip.
	h.Wait("windowDidMove to report the frame", func() bool {
		f, err := h.WindowFrame("main")
		return err == nil && f == main
	})
	// The store's debounced write landed in the data dir.
	h.Wait("state.json to hold the main frame", func() bool {
		data, err := os.ReadFile(filepath.Join(e2eDataDir(), "state.json"))
		if err != nil {
			return false
		}
		return strings.Contains(string(data), `"X": 60`) && strings.Contains(string(data), `"Height": 640`)
	})
	t.Logf("main window moved to %+v, state.json holds it", main)

	// A secondary window opened with a Frame lands there.
	framed := desktop.Frame{X: 200, Y: 300, Width: 500, Height: 350}
	w, err := h.Battery.OpenWindow(desktop.WindowSpec{
		Path:   "/settings",
		Title:  "Framed",
		Width:  400,
		Height: 300,
		Frame:  &framed,
	})
	if err != nil {
		t.Fatalf("OpenWindow with a Frame: %v", err)
	}
	if w.ID() != "settings" {
		t.Fatalf("framed window id = %q, want settings", w.ID())
	}
	st, err := h.WindowState("settings")
	if err != nil {
		t.Fatalf("framed window state: %v", err)
	}
	if st.X != framed.X || st.Y != framed.Y || st.Width != framed.Width || st.Height != framed.Height {
		t.Fatalf("framed window landed at %+v, want %+v", st, framed)
	}
	t.Logf("secondary window with a Frame landed at X=%d Y=%d %dx%d", st.X, st.Y, st.Width, st.Height)
	h.CloseWindow("settings")
	h.Wait("the framed window to close", func() bool { return h.Window("settings") == nil })
}

// wantKeyChange waits for the page's event recorder to hold, from
// index from on, a window_blur for blurred and a window_focus for
// focused: the two delegate notifications cross into the battery on
// separate goroutines, so their delivery order is not fixed.
func wantKeyChange(h *desktoptest.NativeHarness, from int, blurred, focused string) {
	h.Wait("the key change to "+focused+" to reach the page", func() bool {
		var sawBlur, sawFocus bool
		for _, e := range h.Events()[from:] {
			var p struct {
				ID string `json:"id"`
			}
			if e.Name == "window_blur" && json.Unmarshal(e.Payload, &p) == nil && p.ID == blurred {
				sawBlur = true
			}
			if e.Name == "window_focus" && json.Unmarshal(e.Payload, &p) == nil && p.ID == focused {
				sawFocus = true
			}
		}
		return sawBlur && sawFocus
	})
}

// phaseWindowChrome: a secondary window with the full phase 13 chrome
// contract (MaterialSidebar, ChromeUnified, a traffic-light inset, a
// sidebar width). Every assertion reads the OS's own WindowState off
// the live objects; SetSidebarWidth and the page's setChrome both move
// the zone; the Reduce Transparency read matches the OS defaults
// domain; the focus events reach the page across key-window changes
// between two windows the app owns, and the id gate keeps another
// window's focus from clearing this page's inactive class; the
// CGWindowID capture is the pixel proof.
func phaseWindowChrome(t desktoptest.TB, h *desktoptest.NativeHarness) {
	w, err := h.Battery.OpenWindow(desktop.WindowSpec{
		Path:   "/chrome",
		Title:  "Chrome",
		Width:  560,
		Height: 440,
		Style: desktop.WindowStyle{
			Material:          desktop.MaterialSidebar,
			Chrome:            desktop.ChromeUnified,
			TrafficLightInset: &desktop.Inset{X: 12, Y: 10},
		},
		SidebarWidth: 220,
	})
	if err != nil {
		t.Fatalf("OpenWindow with chrome: %v", err)
	}
	id := w.ID()
	h.Wait("the chrome window to open", func() bool { return h.Window(id) != nil })
	st, err := h.WindowState(id)
	if err != nil {
		t.Fatalf("chrome window state: %v", err)
	}
	// The sidebar material always answers the zone vibrancy view (the
	// glass shape is whole-window only); what the OS reports is what
	// the shell applied.
	if st.Material != "vibrancy-sidebar" {
		t.Fatalf("chrome window material = %q, want vibrancy-sidebar", st.Material)
	}
	if !st.TitlebarTransparent {
		t.Fatal("chrome window title bar is not transparent")
	}
	if st.ToolbarStyle != "unified" {
		t.Fatalf("chrome window toolbar style = %q, want unified", st.ToolbarStyle)
	}
	if st.TitleVisibility != "hidden" {
		t.Fatalf("chrome window title visibility = %q, want hidden (no window title over the traffic lights)", st.TitleVisibility)
	}
	// NSWindowStyleMaskMiniaturizable (1<<2, NSWindow.h): without it
	// the yellow light renders disabled in an active window.
	if st.StyleMask&(1<<2) == 0 {
		t.Fatalf("chrome window style mask %#x lacks the miniaturizable bit; the minimize button renders disabled", st.StyleMask)
	}
	if st.SidebarWidth != 220 {
		t.Fatalf("chrome window sidebar width = %d, want 220", st.SidebarWidth)
	}
	if st.CGWindowID == 0 {
		t.Fatal("chrome window has no CGWindowID")
	}
	t.Logf("chrome window: material=%s toolbar=%s sidebar=%d cgwindow=%d",
		st.Material, st.ToolbarStyle, st.SidebarWidth, st.CGWindowID)

	// SetSidebarWidth moves the zone the OS reports.
	if err := w.SetSidebarWidth(280); err != nil {
		t.Fatalf("SetSidebarWidth: %v", err)
	}
	h.Wait("the zone to resize to 280", func() bool {
		s2, err := h.WindowState(id)
		return err == nil && s2.SidebarWidth == 280
	})

	// The page's own report through the capability reaches the same
	// place. The secondary window's page has not loaded the desktop
	// module yet, so this is the module's own transport (fetch with the
	// window header) spelled inline. Wait for the page first: a page
	// still at about:blank has no base URL for the relative fetch.
	h.Wait("the chrome page to reach /chrome", func() bool {
		out, err := h.Window(id).EvalQuiet("return location.pathname")
		return err == nil && jsString(out) == "/chrome"
	})
	nw := h.Window(id)
	nw.Eval(t, fmt.Sprintf("return await fetch('/__gofastr/desktop/call/window/setChrome', {"+
		"method:'POST', headers:{'Content-Type':'application/json','X-Gofastr-Window':%q}, "+
		"body: JSON.stringify({sidebarWidth:240}), credentials:'same-origin'}).then(r => r.text())", id))
	h.Wait("the page report to resize the zone to 240", func() bool {
		s2, err := h.WindowState(id)
		return err == nil && s2.SidebarWidth == 240
	})

	// The shell's Reduce Transparency read matches the OS domain.
	out, derr := exec.Command("defaults", "read", "com.apple.universalaccess", "reduceTransparency").Output()
	osOn := derr == nil && strings.TrimSpace(string(out)) == "1"
	if got := h.Battery.Shell().Appearance().ReduceTransparency; got != osOn {
		t.Fatalf("shell Reduce Transparency = %v, OS defaults domain = %v (out=%q err=%v)", got, osOn, strings.TrimSpace(string(out)), derr)
	}
	t.Logf("Reduce Transparency matches the OS: %v", osOn)

	// Focus events reach the page across key-window changes between
	// two windows the app owns, the user's window-click shape: AppKit
	// delivers windowDidResignKey:/windowDidBecomeKey: for those with
	// no app activation, and app activation is not a lever this test
	// binary can pull (it is not the frontmost app; the window server
	// accepts the activation and never hands key back).
	// Opening this window made it key (OpenWindow's
	// makeKeyAndOrderFront:), so main taking key back is the first
	// transition, and every one of them is asserted through the
	// events.
	h.RecordEvents(t, "window_focus", "window_blur")
	base := len(h.Events())
	h.MakeKey("main")
	wantKeyChange(h, base, id, "main")

	// This window taking key back blurs main and reports its own
	// focus.
	base = len(h.Events())
	h.MakeKey(id)
	wantKeyChange(h, base, "main", id)

	// The id gate, behaviorally: the MAIN page carries desktop-inactive
	// (it lost key to this window) even though this window's
	// window_focus event reaches every page.
	var inactive bool
	h.EvalInto(t, "return document.documentElement.classList.contains('desktop-inactive')", &inactive)
	if !inactive {
		t.Fatal("main page lacks desktop-inactive while another window holds key; the focus classes must be gated on the event's window id")
	}

	// Making main key again reports its own focus.
	base = len(h.Events())
	h.MakeKey("main")
	wantKeyChange(h, base, id, "main")

	// The pixel proof: capture this window by its CGWindowID.
	if dir := os.Getenv("GOFASTR_DESKTOP_PROOF_DIR"); dir != "" {
		path := filepath.Join(dir, "window-chrome-"+id+".png")
		if err := exec.Command("screencapture", "-x", "-l",
			strconv.FormatInt(st.CGWindowID, 10), path).Run(); err != nil {
			t.Logf("screencapture failed (no display?): %v", err)
		} else {
			t.Logf("chrome window capture written to %s", path)
		}
	}
	h.CloseWindow(id)
	h.Wait("the chrome window to close", func() bool { return h.Window(id) == nil })
}

// phaseSnapshot: the window's real pixels decode as a PNG at the
// window's size times an integer backing scale.
func phaseSnapshot(t desktoptest.TB, h *desktoptest.NativeHarness) {
	img := h.Snapshot(t)
	// The snapshot captures the web view's CONTENT, whose point size
	// is the page's viewport (the frame WindowState reports includes
	// the title bar), so compare against window.innerWidth/innerHeight.
	var vp struct {
		W int `json:"w"`
		H int `json:"h"`
	}
	h.EvalInto(t, "return {w: window.innerWidth, h: window.innerHeight}", &vp)
	b := img.Bounds()
	for scale := 1; scale <= 3; scale++ {
		if b.Dx() == vp.W*scale && b.Dy() == vp.H*scale {
			t.Logf("snapshot %dx%d at %dx backing, viewport %dx%d points", b.Dx(), b.Dy(), scale, vp.W, vp.H)
			return
		}
	}
	t.Fatalf("snapshot %dx%d does not match the viewport %dx%d points at any integer scale", b.Dx(), b.Dy(), vp.W, vp.H)
}

// phaseSnapshotAfterCancel: a snapshot the caller gave up on still
// completes later, and every completion lands on the one result channel
// the shell shares. The next snapshot then returned that stale image,
// and its own stayed queued for the one after, so each one ran a
// capture behind (2026-10-27 L17). The page is red for the abandoned
// capture and blue for the next two.
func phaseSnapshotAfterCancel(t desktoptest.TB, h *desktoptest.NativeHarness) {
	paint := func(color string) {
		h.Eval(t, `let el = document.getElementById('l17-cover');`+
			` if (!el) { el = document.createElement('div'); el.id = 'l17-cover';`+
			` el.style.cssText = 'position:fixed;inset:0;z-index:2147483647'; document.body.appendChild(el); }`+
			` el.style.background = '`+color+`';`+
			` await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));`+
			` return true`)
	}
	w, ok := h.Battery.Window()
	if !ok {
		t.Fatalf("no main window")
	}
	paint("rgb(255, 0, 0)")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	// The capture is issued before Snapshot waits, so a capture that
	// lands before the wait starts makes both arms ready and select may
	// take the image. That call abandoned nothing; ask again.
	abandoned := false
	for try := 0; try < 5 && !abandoned; try++ {
		_, err := w.Snapshot(cancelled)
		switch {
		case errors.Is(err, desktop.ErrCancelled):
			abandoned = true
		case err != nil:
			t.Fatalf("snapshot with a cancelled context: %v", err)
		}
	}
	if !abandoned {
		t.Fatalf("five snapshots with a cancelled context all returned an image; none was abandoned")
	}
	paint("rgb(0, 0, 255)")
	for i := 1; i <= 2; i++ {
		img := h.Snapshot(t)
		b := img.Bounds()
		r, _, bl, _ := img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2).RGBA()
		if bl <= r {
			t.Fatalf("snapshot %d after the cancelled one shows red (r=%d b=%d): the cancelled capture answered it", i, r>>8, bl>>8)
		}
	}
	h.Eval(t, `document.getElementById('l17-cover').remove(); return true`)
}

// phaseMainWindowHoldsPage pins the fact a web-view snapshot cannot:
// the WKWebView is the main window's content view, so the page is on
// screen. A refactor once dropped setContentView: for the main window
// and every app opened blank while every snapshot test passed.
// phaseForeignNavigation: the page sends the window to another origin
// (a second loopback server, so nothing leaves the machine) and the
// shell's navigation policy cancels it: the window stays on the app
// (2026-10-27 L15). The boot navigation every other phase stands on is
// the allowed half.
func phaseForeignNavigation(t desktoptest.TB, h *desktoptest.NativeHarness) {
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<!doctype html><title>foreign</title>"))
	}))
	defer foreign.Close()
	var appOrigin string
	h.EvalInto(t, "return location.origin", &appOrigin)
	target, _ := json.Marshal(foreign.URL + "/")
	h.Eval(t, "location.href = "+string(target)+"; return true;")
	time.Sleep(1500 * time.Millisecond)
	var origin, title string
	h.EvalInto(t, "return location.origin", &origin)
	h.EvalInto(t, "return document.title", &title)
	if origin != appOrigin || title == "foreign" {
		t.Fatalf("after a foreign navigation the window shows %s (%q), want the app at %s", origin, title, appOrigin)
	}
}

func phaseMainWindowHoldsPage(t desktoptest.TB, h *desktoptest.NativeHarness) {
	st, err := h.WindowState("main")
	if err != nil {
		t.Fatalf("main window state: %v", err)
	}
	if st.ContentClass != "WKWebView" || !st.Visible {
		t.Fatalf("main window state = %+v, want a visible window whose content view is the WKWebView", st)
	}
}
