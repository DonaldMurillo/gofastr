//go:build darwin && (arm64 || amd64)

package macos

import (
	"errors"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/dockclick"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

const reopenSelector = "applicationShouldHandleReopen:hasVisibleWindows:"

func bridgeShouldHandleReopen(*ffi.Args) uintptr {
	if s := activeShell.Load(); s != nil && s.reopenShowsMain() {
		s.showMainWindow()
		return 0
	}
	return 1
}

func (s *darwinShell) reopenShowsMain() bool {
	s.mu.Lock()
	hideDock := s.hideDock
	open := make([]*darwinWindow, 0, len(s.windows))
	for _, w := range s.windows {
		open = append(open, w)
	}
	s.mu.Unlock()
	var windows []dockclick.Window
	for _, w := range open {
		win, _ := w.ids()
		if win == 0 {
			continue
		}
		windows = append(windows, dockclick.Window{
			Main:    w.id == desktop.MainWindowID,
			Panel:   objc.SendBool(win, objc.Sel("isKindOfClass:"), uintptr(objc.Class("NSPanel"))),
			Visible: objc.SendBool(win, objc.Sel("isVisible")),
		})
	}
	return dockclick.ShowsMain(hideDock, windows)
}

func (s *darwinShell) bringForward(win objc.ID) {
	if win != 0 {
		if objc.SendBool(win, objc.Sel("isMiniaturized")) {
			objc.Send(win, objc.Sel("deminiaturize:"), 0)
		}
		objc.Send(win, objc.Sel("makeKeyAndOrderFront:"), 0)
	}
	objc.Send(s.appID(), objc.Sel("activateIgnoringOtherApps:"), 1)
}

// ClickDock sends the app delegate what AppKit sends it for a Dock click.
func (s *darwinShell) ClickDock() error {
	var clickErr error
	if err := s.Main(func() {
		nsApp := s.appID()
		if nsApp == 0 {
			clickErr = errors.New("desktop: the app is not running")
			return
		}
		objc.Send(objc.ID(objc.Send(nsApp, objc.Sel("delegate"))), objc.Sel(reopenSelector), uintptr(nsApp), 0)
	}); err != nil {
		return &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
	}
	return clickErr
}
