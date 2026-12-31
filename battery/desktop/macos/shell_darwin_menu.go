//go:build darwin && (arm64 || amd64)

package macos

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

var (
	bridgeOnce  sync.Once
	bridgeClass objc.ID
)

func ensureBridgeClass() objc.ID {
	bridgeOnce.Do(func() {
		bridgeClass = objc.RegisterClass("GofastrDesktopBridge", objc.Class("NSObject"), slices.Concat([]objc.Method{
			{
				Sel:   "userContentController:didReceiveScriptMessage:",
				Types: "v@:@@",
				Fn:    ffi.NewCallback(bridgeScriptMessage),
			},
			{
				Sel:   "webView:didFinishNavigation:",
				Types: "v@:@@",
				Fn:    ffi.NewCallback(bridgeFinishNavigation),
			},
			{
				Sel:   "webView:didFailProvisionalNavigation:withError:",
				Types: "v@:@@@",
				Fn:    ffi.NewCallback(bridgeFailNavigation),
			},
			{
				Sel:   "windowShouldClose:",
				Types: "B@:@",
				Fn:    ffi.NewCallback(bridgeWindowShouldClose),
			},
			{
				Sel:   "windowDidMove:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeWindowDidMove),
			},
			{
				Sel:   "windowDidEndLiveResize:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeWindowDidEndLiveResize),
			},
			{
				Sel:   "windowDidResize:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeWindowDidResize),
			},
			{
				Sel:   "windowDidBecomeKey:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeWindowDidBecomeKey),
			},
			{
				Sel:   "windowDidResignKey:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeWindowDidResignKey),
			},
			{
				Sel:   "workspaceAccessibilityChanged:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeWorkspaceAccessibility),
			},
			{
				Sel:   "applicationShouldTerminateAfterLastWindowClosed:",
				Types: "B@:@",
				Fn:    ffi.NewCallback(bridgeTerminateAfterLastWindow),
			},
			{
				Sel:   "drainGoQueue:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeDrainGoQueue),
			},
			{
				Sel:   "settingsAction:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeSettingsAction),
			},
			{
				Sel:   "showAction:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeShowAction),
			},
			{
				Sel:   "applicationShouldTerminate:",
				Types: "q@:@",
				Fn:    ffi.NewCallback(bridgeShouldTerminate),
			},
			{
				Sel:   "menuAction:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeMenuAction),
			},
			{
				Sel:   "userNotificationCenter:willPresentNotification:withCompletionHandler:",
				Types: "v@:@@@?",
				Fn:    ffi.NewCallbackAnyThread(bridgeWillPresentNotification),
			},
			{
				Sel:   "userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:",
				Types: "v@:@@@?",
				Fn:    ffi.NewCallbackAnyThread(bridgeNotificationResponse),
			},
			{
				Sel:   "applicationShouldHandleReopen:hasVisibleWindows:",
				Types: "B@:@B",
				Fn:    ffi.NewCallback(bridgeShouldHandleReopen),
			},
			{
				Sel:   "quitAction:",
				Types: "v@:@",
				Fn:    ffi.NewCallback(bridgeQuitAction),
			},
		}, deepLinkBridgeMethods(), webViewBridgeMethods()))
	})
	return bridgeClass
}

var (
	performMu  sync.Mutex
	performFns []func()
)

func bridgeDrainGoQueue(a *ffi.Args) uintptr {
	for {
		performMu.Lock()
		if len(performFns) == 0 {
			performMu.Unlock()
			return 0
		}
		fn := performFns[0]
		performFns = performFns[1:]
		performMu.Unlock()
		fn()
	}
}

func (s *darwinShell) mainViaPerform(fn func()) error {
	s.mu.Lock()
	bridge := s.bridge
	s.mu.Unlock()
	if bridge == 0 {
		return errors.New("desktop: shell is not running")
	}
	done := make(chan struct{})
	performMu.Lock()
	performFns = append(performFns, func() { defer close(done); fn() })
	performMu.Unlock()
	objc.Send(bridge, objc.Sel("performSelectorOnMainThread:withObject:waitUntilDone:"),
		objc.Sel("drainGoQueue:"), 0, 0)
	select {
	case <-done:
		return nil
	case <-time.After(evalTimeout):
		return errors.New("desktop: mainViaPerform timed out")
	}
}

func bridgeScriptMessage(a *ffi.Args) uintptr {
	s := activeShell.Load()
	if s == nil {
		return 0
	}
	message := objc.ID(a.Int[3])
	frame := objc.ID(objc.Send(message, objc.Sel("frameInfo")))
	if frame == 0 || objc.Send(frame, objc.Sel("isMainFrame"))&0xff == 0 {
		return 0
	}
	body := objc.ID(objc.Send(message, objc.Sel("body")))
	var text string
	if objc.Send(body, objc.Sel("isKindOfClass:"), uintptr(objc.Class("NSString"))) != 0 {
		text = objc.GoString(body)
	} else {
		text = objc.GoString(objc.ID(objc.Send(body, objc.Sel("description"))))
	}
	if text == `{"type":"drag"}` {
		s.startWindowDrag(objc.ID(a.Int[2]))
		return 0
	}
	s.logger.Debug("desktop: script message", "body", text)
	select {
	case s.scriptMsgs <- text:
	default:
	}
	return 0
}

func bridgeFinishNavigation(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		s.logger.Debug("desktop: navigation finished")
	}
	return 0
}

func bridgeFailNavigation(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		s.endNewWindowLoad(objc.ID(a.Int[2]))
		if e := objc.ID(a.Int[4]); e != 0 {
			s.logger.Warn("desktop: navigation failed",
				"error", objc.GoString(objc.ID(objc.Send(e, objc.Sel("localizedDescription")))))
		}
	}
	return 0
}

func bridgeWindowShouldClose(a *ffi.Args) uintptr {
	s := activeShell.Load()
	if s == nil {
		return 1
	}
	sender := objc.ID(a.Int[2])
	w, ok := s.lookupWindow(sender)
	if !ok {
		return 1 // not ours (should not happen): allow the close
	}
	if w.id == desktop.MainWindowID {
		s.mu.Lock()
		closeHides := s.closeHides
		s.mu.Unlock()
		if closeHides {
			objc.Send(sender, objc.Sel("orderOut:"), 0)
			return 0
		}
		go s.Quit()
		return 1
	}
	s.forgetWindow(w)
	_, wv := w.ids()
	killPage(wv)
	releaseSecondaryWindow(w)
	if onClosed := s.onWindowClosedLocked(); onClosed != nil {
		deliverOnGoroutine(func() { onClosed(w.id) })
	}
	return 1
}

func (s *darwinShell) onWindowClosedLocked() func(string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.onWindowClosed
}

func bridgeWindowDidMove(a *ffi.Args) uintptr {
	reportWindowFrameNote(a)
	return 0
}

func bridgeWindowDidEndLiveResize(a *ffi.Args) uintptr {
	reportWindowFrameNote(a)
	return 0
}

func reportWindowFrameNote(a *ffi.Args) {
	s := activeShell.Load()
	if s == nil {
		return
	}
	note := objc.ID(a.Int[2])
	if note == 0 {
		return
	}
	win := objc.ID(objc.Send(note, objc.Sel("object")))
	w, ok := s.lookupWindow(win)
	if !ok {
		return
	}
	s.reportWindowFrame(w)
}

func bridgeWindowDidResize(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		if w, ok := windowFromNote(a); ok {
			w.reapplyTrafficInset()
		}
	}
	return 0
}

func bridgeWindowDidBecomeKey(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		if w, ok := windowFromNote(a); ok {
			w.reapplyTrafficInset()
			s.reportWindowActivity(w, true)
		}
	}
	return 0
}

func bridgeWindowDidResignKey(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		if w, ok := windowFromNote(a); ok {
			s.reportWindowActivity(w, false)
		}
	}
	return 0
}

func windowFromNote(a *ffi.Args) (*darwinWindow, bool) {
	s := activeShell.Load()
	if s == nil {
		return nil, false
	}
	note := objc.ID(a.Int[2])
	if note == 0 {
		return nil, false
	}
	win := objc.ID(objc.Send(note, objc.Sel("object")))
	return s.lookupWindow(win)
}

func bridgeWorkspaceAccessibility(a *ffi.Args) uintptr {
	s := activeShell.Load()
	if s == nil {
		return 0
	}
	ws := objc.Send(objc.Class("NSWorkspace"), objc.Sel("sharedWorkspace"))
	s.appearanceChanged(objc.SendBool(objc.ID(ws), objc.Sel("accessibilityDisplayShouldReduceTransparency")))
	return 0
}

func bridgeTerminateAfterLastWindow(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		s.mu.Lock()
		closeHides := s.closeHides
		s.mu.Unlock()
		if closeHides {
			return 0
		}
	}
	return 1
}

func bridgeSettingsAction(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		s.mu.Lock()
		onSettings, textCtx := s.onSettings, s.textCtx
		s.mu.Unlock()
		if textCtx == nil {
			textCtx = context.Background()
		}
		if onSettings != nil {
			deliverOnGoroutine(func() { onSettings(textCtx) })
		}
	}
	return 0
}

func bridgeShowAction(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		s.showMainWindow()
	}
	return 0
}

func bridgeMenuAction(a *ffi.Args) uintptr {
	s := activeShell.Load()
	if s == nil {
		return 0
	}
	tag := int(objc.Send(objc.ID(a.Int[2]), objc.Sel("tag")))
	s.mu.Lock()
	ids, onMenu := s.actionIDs, s.onMenu
	s.mu.Unlock()
	if tag < 0 || tag >= len(ids) {
		s.logger.Warn("desktop: menu activation with unknown tag", "tag", tag)
		return 0
	}
	if onMenu == nil {
		return 0
	}
	id := ids[tag]
	deliverOnGoroutine(func() { onMenu(id) })
	return 0
}

func bridgeShouldTerminate(a *ffi.Args) uintptr {
	bridgeQuitAction(a)
	return 0
}

func bridgeQuitAction(a *ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil {
		go s.Quit()
	}
	return 0
}

func (s *darwinShell) buildMenuBar(plans []desktop.MenuPlan) {
	mainMenu := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSMenu"), objc.Sel("alloc"))), objc.Sel("init")))
	for _, mp := range plans {
		top := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSMenuItem"), objc.Sel("alloc"))), objc.Sel("init")))
		objc.Send(top, objc.Sel("setTitle:"), uintptr(objc.NSString(mp.Title)))
		s.nameMenuItem(top, mp.English, "")
		objc.Send(top, objc.Sel("setSubmenu:"), uintptr(s.buildMenu(mp.Items)))
		objc.Send(mainMenu, objc.Sel("addItem:"), uintptr(top))
	}
	objc.Send(s.nsApp, objc.Sel("setMainMenu:"), uintptr(mainMenu))
	objc.Send(s.nsApp, objc.Sel("setDelegate:"), uintptr(s.bridge))
}

func (s *darwinShell) buildMenu(rows []desktop.MenuItemPlan) objc.ID {
	menu := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSMenu"), objc.Sel("alloc"))), objc.Sel("init")))
	for _, r := range rows {
		item := objc.ID(objc.Send(objc.Class("NSMenuItem"), objc.Sel("separatorItem")))
		if !r.Sep {
			item = s.buildMenuItem(r)
		}
		objc.Send(menu, objc.Sel("addItem:"), uintptr(item))
	}
	return menu
}

func (s *darwinShell) buildMenuItem(r desktop.MenuItemPlan) objc.ID {
	item := objc.ID(objc.Send(objc.ID(objc.Send(objc.Class("NSMenuItem"), objc.Sel("alloc"))), objc.Sel("init")))
	objc.Send(item, objc.Sel("setTitle:"), uintptr(objc.NSString(r.Title)))
	s.nameMenuItem(item, r.English, r.Role)
	objc.Send(item, objc.Sel("setState:"), boolArg(r.Checked))
	if r.Key != "" {
		objc.Send(item, objc.Sel("setKeyEquivalent:"), uintptr(objc.NSString(r.Key)))
		if r.Mask != 0 {
			objc.Send(item, objc.Sel("setKeyEquivalentModifierMask:"), r.Mask)
		}
	}
	if target, action := s.menuItemAction(r); action != "" {
		objc.Send(item, objc.Sel("setTarget:"), uintptr(target))
		objc.Send(item, objc.Sel("setAction:"), objc.Sel(action))
		objc.Send(item, objc.Sel("setTag:"), uintptr(r.Tag))
	}
	if len(r.Submenu) > 0 {
		objc.Send(item, objc.Sel("setSubmenu:"), uintptr(s.buildMenu(r.Submenu)))
	}
	return item
}

// menuItemAction answers no target for a first-responder row and no action for a label.
func (s *darwinShell) menuItemAction(r desktop.MenuItemPlan) (target objc.ID, action string) {
	switch {
	case r.FirstResponder != "":
		return 0, r.FirstResponder
	case r.Role == desktop.RoleSettings:
		return s.bridge, "settingsAction:"
	case r.Role == desktop.RoleShow:
		return s.bridge, "showAction:"
	case r.Role == desktop.RoleQuit:
		return s.bridge, "quitAction:"
	case r.Role == desktop.RoleAbout:
		return s.nsApp, "orderFrontStandardAboutPanel:"
	case r.Action:
		return s.bridge, "menuAction:"
	}
	return 0, ""
}

type menuName struct{ english, role string }

func (s *darwinShell) nameMenuItem(item objc.ID, english, role string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.menuNames == nil {
		s.menuNames = map[objc.ID]menuName{}
	}
	s.menuNames[item] = menuName{english: english, role: role}
}
