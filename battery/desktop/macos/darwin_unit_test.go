//go:build darwin && (arm64 || amd64) && !desktop_e2e

package macos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
