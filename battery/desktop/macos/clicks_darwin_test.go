//go:build darwin && (arm64 || amd64) && !desktop_e2e

package macos

import (
	"fmt"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

func TestNotificationResponseReportsOneClick(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_NOTIFICATION_CLICK", "notification response")
}

func TestDockClickBringsTheMainWindowBack(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_DOCK_CLICK", "Dock click")
}

// notificationClickCheck sends the bridge the delegate message macOS sends.
// UNNotificationResponse has no public initializer, so one object of a test
// class stands in for the response, its notification, request and content.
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
		action = c.action
		info = notificationInfo(c.path)
		activeShell.Store(c.shell)
		// Off the main thread, where macOS may deliver it.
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
		appKitActs := objc.SendBool(bridge, objc.Sel(reopenSelector), uintptr(nsApp), 0)
		if visible(main) != c.wantMain || appKitActs == c.handled {
			fmt.Printf("%s: main visible = %v, left to AppKit = %v; want %v, %v\n", c.name, visible(main), appKitActs, c.wantMain, !c.handled)
			return 1
		}
	}
	return 0
}
