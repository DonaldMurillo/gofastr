//go:build darwin && (arm64 || amd64) && !desktop_e2e

package macos

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/update"
)

// TestMain runs the suite, then the main-thread Apple-event check,
// dispatching native subprocess checks when an env gate is set.
func TestMain(m *testing.M) {
	checks := map[string]func() int{
		"GOFASTR_TEST_FRAME_SCOPE":        frameScopeCheck,
		"GOFASTR_TEST_STYLE_ORIGIN":       styleOriginCheck,
		"GOFASTR_TEST_SIDEBAR_ZONE":       sidebarZoneCheck,
		"GOFASTR_TEST_GLASS_CONTENT":      glassContentCheck,
		"GOFASTR_TEST_NOTIFICATION_CLICK": notificationClickCheck,
		"GOFASTR_TEST_DOCK_CLICK":         dockClickCheck,
		"GOFASTR_TEST_SHOW_FOLDER":        showFolderCheck,
		"GOFASTR_TEST_UPDATE_LOOKUP":      updateLookupCheck,
		"GOFASTR_TEST_PAGE_REQUESTS":      pageRequestCheck,
		"GOFASTR_TEST_WEBKIT_ANSWERS":     webKitAnswerCheck,
	}
	for env, fn := range checks {
		if os.Getenv(env) == "1" {
			os.Exit(fn())
		}
	}
	code := m.Run()
	if !deepLinkIMPCheck() {
		code = 1
	}
	os.Exit(code)
}

func nativeCheck(t *testing.T, envVar, failure string) {
	t.Helper()
	runNativeCheck(t, envVar, failure, 30*time.Second, "")
}

func nativeCheckIn(t *testing.T, executable, envVar, failure string) {
	t.Helper()
	runNativeCheckIn(t, executable, envVar, failure, 30*time.Second, "")
}

func runNativeCheck(t *testing.T, envVar, failure string, timeout time.Duration, skip77 string) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	runNativeCheckIn(t, executable, envVar, failure, timeout, skip77)
}

func runNativeCheckIn(t *testing.T, executable, envVar, failure string, timeout time.Duration, skip77 string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^$")
	command.Env = append(os.Environ(), envVar+"=1")
	output, err := command.CombinedOutput()
	if skip77 != "" {
		if failureErr, ok := err.(*exec.ExitError); ok && failureErr.ExitCode() == 77 {
			t.Skip(skip77)
		}
	}
	if err != nil {
		t.Fatalf("%s: %v\n%s", failure, err, output)
	}
	if len(output) > 0 {
		t.Log(string(output))
	}
}

func newTestWindowAndWebView() (objc.ID, objc.ID) {
	objc.Send(objc.Class("NSApplication"), objc.Sel("sharedApplication"))
	window := objc.ID(objc.SendRect(objc.ID(objc.Send(objc.Class("NSWindow"), objc.Sel("alloc"))),
		objc.Sel("initWithContentRect:styleMask:backing:defer:"), objc.Rect{W: 400, H: 300}, maskTitled, 2, 0))
	cfg := objc.Send(objc.ID(objc.Send(objc.Class("WKWebViewConfiguration"), objc.Sel("alloc"))), objc.Sel("init"))
	webView := objc.ID(objc.SendRect(objc.ID(objc.Send(objc.Class("WKWebView"), objc.Sel("alloc"))),
		objc.Sel("initWithFrame:configuration:"), objc.Rect{W: 400, H: 300}, cfg))
	objc.Send(window, objc.Sel("setContentView:"), uintptr(webView))
	return window, webView
}

func TestNotificationResponseReportsOneClick(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_NOTIFICATION_CLICK", "notification response")
}

func TestDockClickBringsTheMainWindowBack(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_DOCK_CLICK", "Dock click")
}

func TestNativeFramesHaveNoBridge(t *testing.T) {
	runNativeCheck(t, "GOFASTR_TEST_FRAME_SCOPE", "native frame confinement", 60*time.Second, "")
}

func TestGlassKeepsContentOnReduceToggle(t *testing.T) {
	runNativeCheck(t, "GOFASTR_TEST_GLASS_CONTENT", "native glass check", 30*time.Second, "NSGlassEffectView requires macOS 26")
}

func TestSidebarCanStartAtZero(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_SIDEBAR_ZONE", "native sidebar")
}

func TestStyleOriginUsesPrimary(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_STYLE_ORIGIN", "style coordinate check")
}

func TestPageRequestsReachTheShell(t *testing.T) {
	runNativeCheck(t, "GOFASTR_TEST_PAGE_REQUESTS", "page requests", 90*time.Second, "")
}

func TestDownloadNameIsCheckedBeforeTheSavePanel(t *testing.T) {
	for suggested, want := range map[string]string{
		"":                     "download",
		"report.csv":           "report.csv",
		"../../etc/report.csv": "report.csv",
		"invoice\u202etxt.app": "invoicetxt.app",
		"not UTF-8 \xff.csv":   "download",
	} {
		if got := downloadName(suggested); got != want {
			t.Errorf("downloadName(%q) = %q, want %q", suggested, got, want)
		}
	}
}

func TestWebKitAlwaysGetsAnAnswer(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_WEBKIT_ANSWERS", "WebKit answers")
}

func notificationClickCheck() int {
	if _, err := objc.DlopenGlobal("/System/Library/Frameworks/Foundation.framework/Foundation"); err != nil {
		fmt.Println(err)
		return 1
	}
	action, info := unDefaultAction, objc.ID(0)
	method := func(sel string, answer func(self uintptr) uintptr) objc.Method {
		return objc.Method{Sel: sel, Types: "@@:", Fn: ffi.NewCallbackAnyThread(func(a *ffi.Args) uintptr { return answer(a.Int[0]) })}
	}
	text := func(value string) func(uintptr) uintptr {
		return func(uintptr) uintptr { return uintptr(objc.NSString(value)) }
	}
	self := func(self uintptr) uintptr { return self }
	class := objc.RegisterClass("GofastrTestNotificationResponse", objc.Class("NSObject"), []objc.Method{
		method("actionIdentifier", func(uintptr) uintptr { return uintptr(objc.NSString(action)) }),
		method("notification", self), method("request", self), method("content", self),
		method("title", text("Title")), method("subtitle", text("Subtitle")), method("body", text("Body")),
		method("userInfo", func(uintptr) uintptr { return uintptr(info) }),
	})
	newObject := func(class objc.ID) objc.ID {
		return objc.ID(objc.Send(objc.ID(objc.Send(class, objc.Sel("alloc"))), objc.Sel("init")))
	}
	response, bridge := newObject(class), newObject(ensureBridgeClass())
	var completed atomic.Int32
	completion := objc.NewBlock(ffi.NewCallbackAnyThread(func(*ffi.Args) uintptr { completed.Add(1); return 0 }))
	var clicks []desktop.Notification
	record := &darwinShell{logger: slog.Default(), onNotificationClick: func(n desktop.Notification) { clicks = append(clicks, n) }}
	broken := &darwinShell{logger: slog.Default(), onNotificationClick: func(desktop.Notification) { panic("host callback") }}
	plain := desktop.Notification{Title: "Title", Subtitle: "Subtitle", Body: "Body"}
	withPath := plain
	withPath.Path = "/report?id=7"

	for _, c := range []struct {
		name, action, path string
		shell              *darwinShell
		want               []desktop.Notification
	}{
		{"click", unDefaultAction, withPath.Path, record, []desktop.Notification{withPath}},
		{"click without a path", unDefaultAction, "", record, []desktop.Notification{plain}},
		{"dismissal", "com.apple.UNNotificationDismissActionIdentifier", withPath.Path, record, nil},
		{"panicking callback", unDefaultAction, withPath.Path, broken, nil},
		{"no running shell", unDefaultAction, withPath.Path, nil, nil},
	} {
		clicks = nil
		completed.Store(0)
		action, info = c.action, notificationInfo(c.path)
		activeShell.Store(c.shell)
		done := make(chan struct{})
		go func() {
			defer close(done)
			objc.Send(bridge, objc.Sel("userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:"),
				0, uintptr(response), completion)
		}()
		<-done
		if n := completed.Load(); n != 1 {
			fmt.Printf("%s: the completion handler ran %d times, want once\n", c.name, n)
			return 1
		}
		if fmt.Sprint(clicks) != fmt.Sprint(c.want) {
			fmt.Printf("%s: clicks = %+v, want %+v\n", c.name, clicks, c.want)
			return 1
		}
	}
	return 0
}

func dockClickCheck() int {
	objc.OpenFrameworks()
	nsApp := objc.ID(objc.Send(objc.Class("NSApplication"), objc.Sel("sharedApplication")))
	newWindow := func(class string) objc.ID {
		return objc.ID(objc.SendRect(objc.ID(objc.Send(objc.Class(class), objc.Sel("alloc"))),
			objc.Sel("initWithContentRect:styleMask:backing:defer:"), objc.Rect{W: 300, H: 200}, maskTitled, 2, 0))
	}
	main, settings, widget := newWindow("NSWindow"), newWindow("NSWindow"), newWindow("NSPanel")
	bridge := objc.ID(objc.Send(objc.ID(objc.Send(ensureBridgeClass(), objc.Sel("alloc"))), objc.Sel("init")))
	s := &darwinShell{logger: slog.Default(), nsApp: nsApp, bridge: bridge, window: main, windows: map[objc.ID]*darwinWindow{
		main: {id: desktop.MainWindowID, window: main}, settings: {id: "settings", window: settings}, widget: {id: "w2", window: widget},
	}}
	activeShell.Store(s)
	visible := func(w objc.ID) bool { return objc.SendBool(w, objc.Sel("isVisible")) }
	for _, c := range []struct {
		name     string
		shown    []objc.ID
		hideDock bool
		wantMain bool
		handled  bool
	}{
		{"hidden main window", nil, false, true, true},
		{"hidden main window beside a widget", []objc.ID{widget}, false, true, true},
		{"visible main window", []objc.ID{main}, false, true, false},
		{"visible settings window", []objc.ID{settings}, false, false, false},
		{"no Dock icon", nil, true, false, false},
	} {
		for _, w := range []objc.ID{main, settings, widget} {
			objc.Send(w, objc.Sel("orderOut:"), 0)
		}
		for _, w := range c.shown {
			objc.Send(w, objc.Sel("orderFront:"), 0)
		}
		s.hideDock = c.hideDock
		if appKitActs := objc.SendBool(bridge, objc.Sel(reopenSelector), uintptr(nsApp), 0); visible(main) != c.wantMain || appKitActs == c.handled {
			fmt.Printf("%s: main visible = %v, left to AppKit = %v; want %v, %v\n", c.name, visible(main), appKitActs, c.wantMain, !c.handled)
			return 1
		}
	}
	return 0
}

func frameScopeCheck() int {
	child := `<script>const marker=!!window.__gofastr_desktop;window.webkit.messageHandlers.gofastr.postMessage('child');parent.postMessage({marker},'*');</script>`
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, child)
	}))
	defer foreign.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/child" {
			fmt.Fprint(w, child)
			return
		}
		fmt.Fprintf(w, `<script>window.reports=[];addEventListener('message',event=>reports.push(event.data));</script><iframe src="/child"></iframe><iframe src="%s"></iframe>`, foreign.URL)
	}))
	defer server.Close()
	shell := New().(*darwinShell)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	result := make(chan error, 1)
	err := shell.Run(ctx, desktop.WindowConfig{Title: "Frame confinement", Width: 500, Height: 350}, func(main desktop.Window) {
		go func() {
			defer shell.Quit()
			result <- runFrameScopeWindows(ctx, shell, main, server.URL)
		}()
	})
	if err == nil {
		err = <-result
	}
	if err != nil {
		fmt.Println(err)
		return 1
	}
	fmt.Println("main and secondary: same-origin and foreign frames have no bootstrap; child native posts refused; top posts delivered")
	return 0
}

func runFrameScopeWindows(ctx context.Context, shell *darwinShell, main desktop.Window, url string) error {
	if err := main.Navigate(url); err != nil {
		return err
	}
	secondary, err := shell.OpenWindow("frame-test", desktop.WindowSpec{Width: 400, Height: 300}, url)
	if err != nil {
		return err
	}
	for _, window := range []desktop.Window{main, secondary} {
		if err := verifyWindowFrameScope(ctx, shell, window); err != nil {
			return err
		}
	}
	return nil
}

func verifyWindowFrameScope(ctx context.Context, shell *darwinShell, window desktop.Window) error {
	evaluator := window.(desktop.PageEvaluator)
	for ctx.Err() == nil {
		if ready, err := evaluator.EvalAsync(ctx, `return !!window.reports && reports.length===2`); err == nil && string(ready) == "true" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	var reports struct {
		Marker bool
		Frames []struct{ Marker bool }
	}
	raw, err := evaluator.EvalAsync(ctx, `window.webkit.messageHandlers.gofastr.postMessage('top');return {Marker:!!window.__gofastr_desktop,Frames:reports};`)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &reports); err != nil || !reports.Marker || len(reports.Frames) != 2 || reports.Frames[0].Marker || reports.Frames[1].Marker {
		return fmt.Errorf("%s frame markers: %s (%v)", window.ID(), raw, err)
	}
	if err := checkMainFrameOnlyScripts(shell, window); err != nil {
		return err
	}
	select {
	case message := <-shell.scriptMsgs:
		if message != "top" {
			return fmt.Errorf("%s accepted child native message %q", window.ID(), message)
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func checkMainFrameOnlyScripts(shell *darwinShell, window desktop.Window) error {
	var scopeErr error
	err := shell.Main(func() {
		webView := window.(*darwinWindow).webView
		config := objc.ID(objc.Send(webView, objc.Sel("configuration")))
		ucc := objc.ID(objc.Send(config, objc.Sel("userContentController")))
		scripts := objc.ID(objc.Send(ucc, objc.Sel("userScripts")))
		for index := uintptr(0); index < objc.Send(scripts, objc.Sel("count")); index++ {
			script := objc.ID(objc.Send(scripts, objc.Sel("objectAtIndex:"), index))
			if objc.Send(script, objc.Sel("isForMainFrameOnly"))&0xff == 0 {
				scopeErr = fmt.Errorf("%s script injected in child frames", window.ID())
			}
		}
	})
	if err != nil {
		return err
	}
	return scopeErr
}

func glassContentCheck() int {
	objc.OpenFrameworks()
	if !glassAvailable() {
		return 77
	}
	window, webView := newTestWindowAndWebView()
	chrome := applyWindowMaterial(window, webView, desktop.WindowStyle{Material: desktop.MaterialGlass}, 0, false, slog.Default())
	for cycle := range 3 {
		chrome.setReduced(window, webView, true)
		if objc.ID(objc.Send(window, objc.Sel("contentView"))) != webView {
			fmt.Printf("cycle %d: reduced window lost its web view\n", cycle)
			return 1
		}
		chrome.setReduced(window, webView, false)
		if objc.ID(objc.Send(window, objc.Sel("contentView"))) != chrome.glassView ||
			objc.Send(webView, objc.Sel("isDescendantOf:"), uintptr(chrome.glassView)) == 0 {
			fmt.Printf("cycle %d: restored glass has no web view descendant\n", cycle)
			return 1
		}
	}
	fmt.Println("three native glass/opaque/glass cycles retained the web view")
	return 0
}

func sidebarZoneCheck() int {
	objc.OpenFrameworks()
	window, webView := newTestWindowAndWebView()
	chrome := applyWindowMaterial(window, webView, desktop.WindowStyle{Material: desktop.MaterialSidebar}, 0, false, slog.Default())
	for _, width := range []int{240, 0, 160} {
		chrome.setSidebarWidth(window, width)
		if chrome.zoneView == 0 || objc.SendRectRet(chrome.zoneView, objc.Sel("frame")).W != float64(width) {
			fmt.Printf("sidebar width %d: no matching native zone\n", width)
			return 1
		}
		if objc.ID(objc.Send(chrome.zoneView, objc.Sel("superview"))) == 0 {
			fmt.Println("sidebar zone is not installed in the window")
			return 1
		}
	}
	return 0
}

func styleOriginCheck() int {
	objc.OpenFrameworks()
	keyHeight := 0.0
	if keyScreen := objc.ID(objc.Send(objc.Class("NSScreen"), objc.Sel("mainScreen"))); keyScreen != 0 {
		keyHeight = objc.SendRectRet(keyScreen, objc.Sel("frame")).H
	}
	screens := twoScreens()
	screens[0].frame.H = keyHeight + 1000
	left, top, height := 1600, 100, 250
	want := frameToRect(desktop.Frame{X: left, Y: top, Height: height}, screens)
	actualX, actualY, calls, reads := 0.0, 0.0, 0, 0
	window := objc.ID(123)
	apply := func(current desktop.WindowStyle) {
		applyWindowStyle(window, 0, current, height, windowStylePlacement{screens: func() []screenInfo {
			reads++
			return screens
		}, setOrigin: func(target objc.ID, originX, originY float64) {
			if target != window {
				panic("style origin targeted a different window")
			}
			actualX, actualY = originX, originY
			calls++
		}})
	}
	apply(desktop.WindowStyle{X: &left, Y: &top})
	if calls != 1 || reads != 1 || actualX != want.X || actualY != want.Y {
		fmt.Printf("style caller origin (%v, %v), setter calls %d, screen reads %d; want primary-screen (%v, %v); key-screen height %v\n", actualX, actualY, calls, reads, want.X, want.Y, keyHeight)
		return 1
	}
	for _, incomplete := range []desktop.WindowStyle{{}, {X: &left}, {Y: &top}} {
		apply(incomplete)
		if calls != 1 {
			fmt.Println("style caller set an incomplete origin")
			return 1
		}
	}
	return 0
}

func deepLinkIMPCheck() bool {
	fail := func(format string, args ...any) { fmt.Printf("--- FAIL: deeplink-imp: "+format+"\n", args...) }
	if _, err := objc.DlopenGlobal("/System/Library/Frameworks/Foundation.framework/Foundation"); err != nil {
		fail("dlopen Foundation: %v", err)
		return false
	}
	bridge := objc.ID(objc.Send(objc.ID(objc.Send(ensureBridgeClass(), objc.Sel("alloc"))), objc.Sel("init")))
	const rawURL = "notes://two?q=1"
	got := make(chan string, 1)
	installDeepLinkHandler(bridge, func(raw string) { got <- raw })
	if err := getURLHandlerInstalled(); err != nil {
		fail("%v", err)
		return false
	}
	direct := objc.Send(objc.Class("NSAppleEventDescriptor"), objc.Sel("descriptorWithString:"), uintptr(objc.NSString(rawURL)))
	reply := objc.Send(objc.Class("NSAppleEventDescriptor"), objc.Sel("nullDescriptor"))
	event := objc.Send(objc.Class("NSAppleEventDescriptor"),
		objc.Sel("appleEventWithEventClass:eventID:targetDescriptor:returnID:transactionID:"),
		uintptr(aeGetURLClass), uintptr(aeGetURLID), uintptr(reply), ^uintptr(0), 0)
	objc.Send(objc.ID(event), objc.Sel("setParamDescriptor:forKeyword:"), uintptr(direct), uintptr(aeKeyDirect))
	objc.Send(bridge, objc.Sel("handleGetURLEvent:withReplyEvent:"), uintptr(event), uintptr(reply))
	select {
	case raw := <-got:
		if raw != rawURL {
			fail("OnDeepLink received %q, want %q", raw, rawURL)
			return false
		}
		fmt.Println("deeplink-imp: the GetURL IMP delivered", raw, "to OnDeepLink on the main thread")
		return true
	case <-time.After(5 * time.Second):
		fail("OnDeepLink never received the URL")
		return false
	}
}

func getURLHandlerInstalled() error {
	cs, err := objc.DlopenGlobal("/System/Library/Frameworks/CoreServices.framework/CoreServices")
	if err != nil {
		return fmt.Errorf("dlopen CoreServices: %v", err)
	}
	sym, err := objc.Dlsym(cs, "AEGetEventHandler")
	if err != nil {
		return err
	}
	out := new([2]uintptr)
	r1, _, _ := ffi.Call(sym, []uintptr{
		uintptr(fourCC("GURL")), uintptr(fourCC("GURL")),
		uintptr(unsafe.Pointer(&out[0])), uintptr(unsafe.Pointer(&out[1])), 0,
	}, nil)
	runtime.KeepAlive(out)
	if code := int16(r1); code != 0 {
		return fmt.Errorf("no handler installed for the GetURL event 'GURL'/'GURL' (OSErr %d)", code)
	}
	return nil
}

func notifyWaitShell() *darwinShell {
	s := New().(*darwinShell)
	s.authRes = make(chan notifyResult, 1)
	return s
}

func answerAfter(s *darwinShell, d time.Duration) func() error {
	return func() error {
		go func() {
			time.Sleep(d)
			s.authRes <- notifyResult{granted: true}
		}()
		return nil
	}
}

func neverAnswered() error { return nil }

func TestNotificationPermissionWaitsForThePerson(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := notifyWaitShell()
		ctx, stop := waitForPerson(t.Context())
		defer stop()
		if granted, err := s.authorizeNotifications(ctx, answerAfter(s, 9*time.Minute)); !granted || err != nil {
			t.Fatalf("an Allow after nine minutes gave %v, %v", granted, err)
		}
	})
}

func TestNotificationPermissionWaitEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := notifyWaitShell()
		asked, stop := waitForPerson(t.Context())
		defer stop()
		began := time.Now()
		if _, err := s.authorizeNotifications(asked, neverAnswered); err != errPermissionUnanswered || time.Since(began) != modalTimeout {
			t.Fatalf("a question nobody answers ended with %v after %v", err, time.Since(began))
		}
		gone, leave := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, leave)
		ctx, stop := waitForPerson(gone)
		defer stop()
		began = time.Now()
		if _, err := s.authorizeNotifications(ctx, neverAnswered); !errors.Is(err, desktop.ErrCancelled) || time.Since(began) != time.Second {
			t.Fatalf("a cancelled caller got %v after %v", err, time.Since(began))
		}
	})
}

func TestNotificationsWaitTheirTurnUntilCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := notifyWaitShell()
		if err := s.takeNotifyTurn(t.Context()); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := s.takeNotifyTurn(ctx); !errors.Is(err, desktop.ErrCancelled) {
			t.Fatalf("a caller behind an open question got %v, want cancelled", err)
		}
		s.endNotifyTurn()
		if err := s.takeNotifyTurn(t.Context()); err != nil {
			t.Fatalf("the turn did not come back: %v", err)
		}
	})
}

func TestUpdaterFindsTheAppBeforeTheRunLoop(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	inApp := filepath.Join(t.TempDir(), "Notes.app", "Contents", "MacOS", "Notes")
	if err := os.MkdirAll(filepath.Dir(inApp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inApp, binary, 0o700); err != nil {
		t.Fatal(err)
	}
	nativeCheckIn(t, inApp, "GOFASTR_TEST_UPDATE_LOOKUP", "update lookup")
}

func updateLookupCheck() int {
	name, dir, ok := update.DefaultPlatform(nil, nil).Bundle()
	if !ok || name != "Notes.app" {
		fmt.Printf("the updater found %q in %q, %t; want Notes.app\n", name, dir, ok)
		return 1
	}
	return 0
}

const requestsPage = `<!doctype html><title>home</title>
<a id="blank-foreign" target="_blank" href="https://example.com/docs?q=1">x</a>
<a id="blank-mail" target="_blank" href="mailto:a@example.com">x</a>
<a id="blank-file" target="_blank" href="file:///etc/hosts">x</a>
<a id="blank-own" target="_blank" href="/second">x</a>
<a id="blank-pdf" target="_blank" href="/report.pdf">x</a>
<a id="foreign" href="https://example.com/">x</a>
<a id="foreign-download" href="https://example.com/a.zip" download>x</a>
<a id="named" download="named.txt" href="/plain">x</a>
<a id="attached" href="/attached">x</a>
<a id="binary" href="/binary">x</a>
<a id="stalled" href="/stalled">x</a>
<form id="post" method="post" target="_blank" action="https://example.com/"></form>
<input id="one" type="file"><input id="many" type="file" multiple><input id="folder" type="file" webkitdirectory>
<script>
if (location.search === '?unasked') setTimeout(() => {
  window.open('https://unasked.example/open');
  const a = document.createElement('a');
  a.href = 'https://unasked.example/click'; a.target = '_blank';
  document.body.append(a); a.click();
  window.unasked = true;
}, 50);
</script>`

func requestsServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		file := map[string][3]string{
			"/plain":      {"text/plain", "", "plain body"},
			"/attached":   {"text/html", `Attachment; filename="attached.html"`, "attached body"},
			"/binary":     {"application/x-gofastr-test", "", "binary body"},
			"/report.pdf": {"application/pdf", "", "%PDF-1.4 report body"},
			"/second":     {"text/html", "", "<!doctype html><title>second</title>"},
		}[r.URL.Path]
		if r.URL.Path == "/stalled" {
			w.Header().Set("Content-Type", "text/csv") // WebKit holds a text/plain response until it has sniffed enough of it
			w.Header().Set("Content-Length", "1000")
			w.Header().Set("Content-Disposition", `attachment; filename="stalled.csv"`)
			fmt.Fprint(w, "half a file")
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		}
		if file[0] == "" {
			file = [3]string{"text/html", "", requestsPage}
		}
		w.Header().Set("Content-Type", file[0])
		if file[1] != "" {
			w.Header().Set("Content-Disposition", file[1])
		}
		fmt.Fprint(w, file[2])
	}))
}

const nsModalCancel = 0

// pageRequests drives one window's page and answers the panels it opens.
type pageRequests struct {
	ctx     context.Context
	shell   *darwinShell
	window  desktop.Window
	url     string
	dir     string
	browsed chan string
	hangUp  func() // drops every connection to the app
	*panels
}

// panels is where the next file panel starts and what the last one was asked for.
type panels struct {
	startAt, lastPanel atomic.Pointer[string]
}

func (p *panels) opens(panel objc.ID) {
	objc.Send(panel, objc.Sel("setDirectoryURL:"), objc.Send(objc.Class("NSURL"), objc.Sel("fileURLWithPath:"), uintptr(objc.NSString(*p.startAt.Load()))))
	if objc.SendBool(panel, objc.Sel("isKindOfClass:"), uintptr(objc.Class("NSOpenPanel"))) {
		asked := fmt.Sprintf("multiple %t, folders %t", objc.SendBool(panel, objc.Sel("allowsMultipleSelection")), objc.SendBool(panel, objc.Sel("canChooseDirectories")))
		p.lastPanel.Store(&asked)
	}
}

func pageRequestCheck() int {
	server := requestsServer()
	defer server.Close()
	defer server.CloseClientConnections()
	dir, err := os.MkdirTemp("", "gofastr-page-requests-")
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer os.RemoveAll(dir)
	if dir, err = filepath.EvalSymlinks(dir); err != nil {
		fmt.Println(err)
		return 1
	}
	shell := New().(*darwinShell)
	asked := &panels{}
	asked.startAt.Store(&dir)
	shell.panelOpens = asked.opens
	browsed := make(chan string, 8)
	shell.browse = func(u objc.ID) { browsed <- objc.GoString(objc.ID(objc.Send(u, objc.Sel("absoluteString")))) }
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Second)
	defer cancel()
	own := func(raw string) bool { return raw == server.URL || strings.HasPrefix(raw, server.URL+"/") }
	result := make(chan error, 1)
	page := pageRequests{ctx: ctx, shell: shell, url: server.URL, dir: dir, browsed: browsed, hangUp: server.CloseClientConnections, panels: asked}
	err = shell.Run(ctx, desktop.WindowConfig{Title: "Page requests", Width: 500, Height: 350, AllowNavigation: own, AppOrigin: own}, func(main desktop.Window) {
		go func() {
			defer shell.Quit()
			secondary, err := shell.OpenWindow("w2", desktop.WindowSpec{Width: 400, Height: 300}, server.URL)
			if err == nil {
				err = page.runThenQuitMidDownload(main, secondary)
			}
			result <- err
		}()
	})
	if err == nil {
		err = <-result
	}
	if err == nil {
		err = savedFile(filepath.Join(dir, "stalled.csv"), "older file")
	}
	if err != nil {
		fmt.Println(err)
		return 1
	}
	return 0
}

// runThenQuitMidDownload runs every step in each window and leaves the last one replacing stalled.csv.
func (p pageRequests) runThenQuitMidDownload(windows ...desktop.Window) error {
	for _, window := range windows {
		p.window = window
		if err := p.run(); err != nil {
			return err
		}
	}
	return p.stall(filepath.Join(p.dir, "stalled.csv"))
}

// webKitStub plays the frame, origin, action, request and panel parameters WebKit hands the bridge.
type webKitStub struct{ url string }

func newWebKitStubs() func(raw string) uintptr {
	stubs := map[uintptr]webKitStub{}
	method := func(sel string, answer func(u *url.URL) uintptr) objc.Method {
		return objc.Method{Sel: sel, Types: "@@:", Fn: ffi.NewCallback(func(a *ffi.Args) uintptr {
			u, err := url.Parse(stubs[a.Int[0]].url)
			if err != nil {
				panic(err)
			}
			return answer(u)
		})}
	}
	itself := ffi.NewCallback(func(a *ffi.Args) uintptr { return a.Int[0] })
	methods := []objc.Method{
		method("protocol", func(u *url.URL) uintptr { return uintptr(objc.NSString(u.Scheme)) }),
		method("host", func(u *url.URL) uintptr { return uintptr(objc.NSString(u.Hostname())) }),
		method("port", func(u *url.URL) uintptr { port, _ := strconv.Atoi(u.Port()); return uintptr(port) }),
		method("absoluteString", func(u *url.URL) uintptr { return uintptr(objc.NSString(u.String())) }),
		method("shouldPerformDownload", func(*url.URL) uintptr { return 1 }),
		method("HTTPMethod", func(*url.URL) uintptr { return uintptr(objc.NSString("GET")) }),
		method("allowsMultipleSelection", func(*url.URL) uintptr { return 1 }),
		method("allowsDirectories", func(*url.URL) uintptr { return 1 }),
	}
	for _, sel := range []string{"securityOrigin", "sourceFrame", "request", "URL"} {
		methods = append(methods, objc.Method{Sel: sel, Types: "@@:", Fn: itself})
	}
	class := objc.RegisterClass("GofastrTestWebKitObject", objc.Class("NSObject"), methods)
	return func(raw string) uintptr {
		stub := objc.Send(objc.ID(objc.Send(class, objc.Sel("alloc"))), objc.Sel("init"))
		stubs[stub] = webKitStub{url: raw}
		return stub
	}
}

func webKitAnswerCheck() int {
	objc.OpenFrameworks()
	const app, foreign = "http://127.0.0.1:4100", "https://example.com"
	const (
		media       = "webView:requestMediaCapturePermissionForOrigin:initiatedByFrame:type:decisionHandler:"
		navigation  = "webView:decidePolicyForNavigationAction:decisionHandler:"
		openPanel   = "webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:"
		destination = "download:decideDestinationUsingResponse:suggestedFilename:completionHandler:"
	)
	stub := newWebKitStubs()
	bridge := objc.ID(objc.Send(objc.ID(objc.Send(ensureBridgeClass(), objc.Sel("alloc"))), objc.Sel("init")))
	var answers []uintptr
	handler := objc.NewBlock(ffi.NewCallback(func(a *ffi.Args) uintptr { answers = append(answers, a.Int[1]); return 0 }))
	own := func(raw string) bool { return raw == app || strings.HasPrefix(raw, app+"/") }
	all := func(string) bool { return true }
	broken := func(string) bool { panic("host callback") }
	shell := func(allow, origin func(string) bool) *darwinShell {
		s := New().(*darwinShell)
		s.allowNavigation, s.appOrigin = allow, origin
		s.panelOpens = func(objc.ID) { panic("panel") }
		return s
	}
	confined, open := shell(own, own), shell(all, own)
	ask := func(origin, frame string) []uintptr { return []uintptr{0, stub(origin), stub(frame), 0} }
	load := func(raw string) []uintptr { return []uintptr{0, stub(raw)} }
	failed := 0
	for _, c := range []struct {
		name  string
		shell *darwinShell
		sel   string
		args  []uintptr
		want  uintptr
	}{
		{"camera for the app", confined, media, ask(app, app), mediaGrant},
		{"camera for a foreign frame", confined, media, ask(app, foreign), mediaDeny},
		{"camera for a foreign page", confined, media, ask(foreign, foreign), mediaDeny},
		{"camera on another port", confined, media, ask("http://127.0.0.1:4101", app), mediaDeny},
		{"camera for the app, foreign pages allowed", open, media, ask(app, app), mediaGrant},
		{"camera for an allowed foreign page", open, media, ask(foreign, foreign), mediaPrompt},
		{"camera for a foreign frame in the app", open, media, ask(app, foreign), mediaPrompt},
		{"camera with no origin check", shell(own, nil), media, ask(app, app), mediaPrompt},
		{"camera with a broken origin check", shell(own, broken), media, ask(app, app), mediaDeny},
		{"camera with no shell", nil, media, ask(app, app), mediaDeny},
		{"download from the app", confined, navigation, load(app + "/a.csv"), navigationDownload},
		{"blob from the app", confined, navigation, load("blob:" + app + "/1-2"), navigationDownload},
		{"foreign download", confined, navigation, load(foreign + "/a.zip"), navigationCancel},
		{"foreign blob", confined, navigation, load("blob:" + foreign + "/1-2"), navigationCancel},
		{"data download", open, navigation, load("data:text/plain,a"), navigationCancel},
		{"file download", open, navigation, load("file:///etc/hosts"), navigationCancel},
		{"download with a broken policy", shell(broken, own), navigation, load(app + "/a.csv"), navigationCancel},
		{"file panel that breaks", confined, openPanel, ask(app, app)[:3], 0},
		{"file panel with no shell", nil, openPanel, ask(app, app)[:3], 0},
		{"save panel that breaks", confined, destination, []uintptr{stub(app), 0, uintptr(objc.NSString("a.csv"))}, 0},
		{"save panel with no shell", nil, destination, []uintptr{stub(app), 0, uintptr(objc.NSString("a.csv"))}, 0},
	} {
		answers = nil
		activeShell.Store(c.shell)
		objc.Send(bridge, objc.Sel(c.sel), append(c.args, handler)...)
		if !slices.Equal(answers, []uintptr{c.want}) {
			fmt.Printf("%s: WebKit got %v, want exactly one %d\n", c.name, answers, c.want)
			failed = 1
		}
	}
	activeShell.Store(shell(broken, own))
	if view := objc.Send(bridge, objc.Sel("webView:createWebViewWithConfiguration:forNavigationAction:windowFeatures:"), 0, 0, stub(app), 0); view != 0 {
		fmt.Printf("a new window with a broken policy made web view %#x\n", view)
		failed = 1
	}
	return failed
}

func (p *pageRequests) run() error {
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"web view settings", p.checkSettings},
		{"unasked windows", p.checkUnasked},
		{"new windows", p.checkNewWindows},
		{"downloads", p.checkDownloads},
		{"cancelled download", p.checkCancelledDownload},
		{"failed download", p.checkFailedDownload},
		{"file inputs", p.checkFileInputs},
	} {
		began := time.Now()
		if err := step.run(); err != nil {
			_ = p.shell.mainViaPerform(func() { p.endPanel(nsModalCancel, true) })
			return fmt.Errorf("%s: %s: %w", p.window.ID(), step.name, err)
		}
		fmt.Printf("%s: %s ok in %s\n", p.window.ID(), step.name, time.Since(began).Round(time.Millisecond))
	}
	return nil
}

func (p *pageRequests) home(query string) error {
	if err := p.window.Navigate(p.url + "/" + query); err != nil {
		return err
	}
	return p.until(`document.title === 'home' && document.readyState === 'complete' && location.search === '` + query + `'`)
}

func (p *pageRequests) until(condition string) error {
	page := p.window.(desktop.PageEvaluator)
	last := ""
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline) && p.ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
		raw, err := page.EvalAsync(p.ctx, "return !!("+condition+")")
		if last = fmt.Sprint(string(raw), err); string(raw) == "true" {
			return nil
		}
	}
	at, _ := page.EvalAsync(p.ctx, "return location.href")
	return fmt.Errorf("never true at %s: %s (%s)", at, condition, last)
}

func (p *pageRequests) click(id string) error {
	return p.window.Eval(`document.getElementById('` + id + `').click()`)
}

// answerPanel waits for a file panel, ends it with code and waits until it is gone.
func (p *pageRequests) answerPanel(code uintptr) (name string, err error) {
	at, ended, gone := "", false, false
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := p.shell.mainViaPerform(func() {
			if ended {
				gone = objc.Send(p.shell.appID(), objc.Sel("modalWindow")) == 0
				return
			}
			name, at, ended = p.endPanel(code, false)
		}); err != nil || gone {
			return name, err
		}
	}
	return name, fmt.Errorf("no panel was ready to answer; the last one, %q, pointed at %q", name, at)
}

// endPanel accepts a panel only once it points into the test folder.
func (p *pageRequests) endPanel(code uintptr, late bool) (name, at string, ended bool) {
	app := p.shell.appID()
	panel := objc.ID(objc.Send(app, objc.Sel("modalWindow")))
	if panel == 0 {
		return "", "", false
	}
	name = objc.GoString(objc.ID(objc.Send(panel, objc.Sel("nameFieldStringValue"))))
	at = urlPath(objc.ID(objc.Send(panel, objc.Sel("URL"))))
	folder, _ := filepath.EvalSymlinks(filepath.Dir(at))
	if ended = late || code == nsModalCancel || folder == p.dir; ended {
		objc.Send(app, objc.Sel("stopModalWithCode:"), code)
		wakeLoop(app)
	}
	return name, at, ended
}

func (p *pageRequests) checkSettings() (failure error) {
	err := p.shell.Main(func() {
		_, webView := p.window.(*darwinWindow).ids()
		prefs := objc.ID(objc.Send(objc.ID(objc.Send(webView, objc.Sel("configuration"))), objc.Sel("preferences")))
		if !objc.SendBool(prefs, objc.Sel("tabFocusesLinks")) {
			failure = errors.New("Tab skips links")
		}
		if objc.SendBool(prefs, objc.Sel("javaScriptCanOpenWindowsAutomatically")) {
			failure = errors.New("a script opens windows without a click")
		}
		if objc.ID(objc.Send(webView, objc.Sel("UIDelegate"))) != p.shell.bridgeID() {
			failure = errors.New("no UI delegate")
		}
	})
	return cmp.Or(err, failure)
}

func (p *pageRequests) nothingBrowsed(after string) error {
	select {
	case raw := <-p.browsed:
		return fmt.Errorf("%s opened %s in the browser", after, raw)
	case <-time.After(200 * time.Millisecond):
		return p.until(`document.title === 'home'`)
	}
}

func (p *pageRequests) checkUnasked() error {
	if err := p.home("?unasked"); err != nil {
		return err
	}
	if err := p.until("window.unasked"); err != nil {
		return err
	}
	return p.nothingBrowsed("a script with no click")
}

func (p *pageRequests) checkNewWindows() error {
	if err := p.home(""); err != nil {
		return err
	}
	if err := p.click("blank-foreign"); err != nil {
		return err
	}
	select {
	case raw := <-p.browsed:
		if raw != "https://example.com/docs?q=1" {
			return fmt.Errorf("the browser got %s", raw)
		}
	case <-time.After(5 * time.Second):
		return errors.New("the foreign link never reached the browser")
	}
	if err := p.checkRefusedWindows(); err != nil {
		return err
	}
	if err := p.click("blank-own"); err != nil {
		return err
	}
	return p.until(`document.title === 'second'`)
}

func (p *pageRequests) checkRefusedWindows() error {
	click := func(id string) string { return `document.getElementById('` + id + `').click()` }
	for _, script := range []string{
		click("blank-mail"), click("blank-file"), click("foreign"), click("foreign-download"),
		`window.open(); 0`, `document.getElementById('post').submit()`,
	} {
		if err := p.window.Eval(script); err != nil {
			return err
		}
		if err := p.nothingBrowsed(script); err != nil {
			return err
		}
	}
	return nil
}

func (p *pageRequests) checkDownloads() error {
	if err := p.home(""); err != nil {
		return err
	}
	blob := `const a = document.createElement('a'); a.href = URL.createObjectURL(new Blob(['blob body'])); a.download = 'blob.csv'; a.click(); 0`
	for _, d := range []struct{ script, name, body string }{
		{`document.getElementById('named').click()`, "named.txt", "plain body"},
		{`document.getElementById('named').click()`, "named.txt", "plain body"},
		{`document.getElementById('attached').click()`, "attached.html", "attached body"},
		{`document.getElementById('binary').click()`, "binary", "binary body"},
		{`document.getElementById('blank-pdf').click()`, "report.pdf", "%PDF-1.4 report body"},
		{blob, "blob.csv", "blob body"},
	} {
		if err := p.download(d.script, d.name, d.body); err != nil {
			return fmt.Errorf("%s: %w", d.name, err)
		}
	}
	return p.until(`document.title === 'home'`)
}

func (p *pageRequests) download(script, name, body string) error {
	path := filepath.Join(p.dir, name)
	if err := os.WriteFile(path, []byte("older file"), 0o600); err != nil {
		return err
	}
	if err := p.window.Eval(script); err != nil {
		return err
	}
	if got, err := p.answerPanel(nsModalOK); err != nil || got != name {
		return fmt.Errorf("the save panel suggested %q (%v)", got, err)
	}
	if err := p.noDownloadsLeft(); err != nil {
		return err
	}
	return savedFile(path, body)
}

const stagedDownloads = ".gofastr-download-*"

// savedFile reports a file that does not hold body, and anything a download left beside it.
func savedFile(path, body string) error {
	if got, err := os.ReadFile(path); err != nil || string(got) != body {
		return fmt.Errorf("%s holds %q (%v), want %q", filepath.Base(path), got, err, body)
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(path), stagedDownloads)); err != nil || len(left) > 0 {
		return fmt.Errorf("a download left %q (%v)", left, err)
	}
	return nil
}

// stall starts replacing the file at path with a download that stops halfway, and waits until part of it is on disk.
func (p *pageRequests) stall(path string) error {
	if err := os.WriteFile(path, []byte("older file"), 0o600); err != nil {
		return err
	}
	if err := p.click("stalled"); err != nil {
		return err
	}
	if _, err := p.answerPanel(nsModalOK); err != nil {
		return err
	}
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if staged, _ := filepath.Glob(filepath.Join(p.dir, stagedDownloads, "*")); len(staged) == 1 {
			return nil
		}
	}
	return errors.New("the stalled download never reached the disk")
}

func (p *pageRequests) checkFailedDownload() error {
	path := filepath.Join(p.dir, "stalled.csv")
	if err := p.stall(path); err != nil {
		return err
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "older file" {
		return fmt.Errorf("a running download left the chosen file with %q (%v)", got, err)
	}
	p.hangUp()
	if err := p.noDownloadsLeft(); err != nil {
		return err
	}
	return savedFile(path, "older file")
}

func (p *pageRequests) noDownloadsLeft() error {
	left := -1
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		p.shell.mu.Lock()
		left = len(p.shell.downloads)
		p.shell.mu.Unlock()
		if left == 0 {
			return nil
		}
	}
	return fmt.Errorf("%d downloads are still held", left)
}

func (p *pageRequests) checkCancelledDownload() error {
	if err := p.click("attached"); err != nil {
		return err
	}
	if _, err := p.answerPanel(nsModalCancel); err != nil {
		return err
	}
	return p.noDownloadsLeft()
}

func (p *pageRequests) checkFileInputs() error {
	for _, input := range []struct{ id, asks string }{
		{"one", "multiple false, folders false"},
		{"many", "multiple true, folders false"},
		{"folder", "multiple false, folders true"},
	} {
		if err := p.click(input.id); err != nil {
			return err
		}
		if _, err := p.answerPanel(nsModalCancel); err != nil {
			return err
		}
		if asked := *p.lastPanel.Load(); asked != input.asks {
			return fmt.Errorf("%s asked for %s, want %s", input.id, asked, input.asks)
		}
		if err := p.until(`document.getElementById('` + input.id + `').files.length === 0`); err != nil {
			return err
		}
	}
	picked := filepath.Join(p.dir, "picked.txt")
	if err := os.WriteFile(picked, []byte("picked body"), 0o600); err != nil {
		return err
	}
	p.startAt.Store(&picked)
	defer p.startAt.Store(&p.dir)
	if err := p.click("one"); err != nil {
		return err
	}
	if _, err := p.answerPanel(nsModalOK); err != nil {
		return err
	}
	return p.until(`document.getElementById('one').files[0]?.name === 'picked.txt'`)
}
