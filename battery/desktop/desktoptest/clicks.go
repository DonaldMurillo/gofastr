package desktoptest

import (
	"fmt"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/dockclick"
)

// ClickNotification plays the user clicking the newest notification titled title, which takes it off the screen.
func (f *Shell) ClickNotification(title string) error {
	f.mu.Lock()
	onClick := f.runCfg.OnNotificationClick
	var clicked *desktop.Notification
	for i := len(f.onScreen) - 1; i >= 0; i-- {
		if f.onScreen[i].Title == title {
			n := f.onScreen[i]
			clicked = &n
			f.onScreen = append(f.onScreen[:i:i], f.onScreen[i+1:]...)
			break
		}
	}
	f.mu.Unlock()
	if clicked == nil {
		return fmt.Errorf("desktoptest: no notification titled %q is on screen", title)
	}
	if onClick != nil {
		onClick(*clicked)
	}
	return nil
}

// ClickDock plays the user clicking the macOS Dock icon.
func (f *Shell) ClickDock() error {
	f.mu.Lock()
	hideDock := f.runCfg.Tray != nil && f.runCfg.Tray.HideDock
	main := f.openWindows[desktop.MainWindowID]
	var windows []dockclick.Window
	for id, w := range f.openWindows {
		if w.IsClosed() {
			continue
		}
		windows = append(windows, dockclick.Window{
			Main: id == desktop.MainWindowID, Panel: w.panel, Visible: !w.Hidden() && !w.Minimized(),
		})
	}
	f.mu.Unlock()
	if hideDock {
		return fmt.Errorf("desktoptest: the app has no Dock icon (Tray.HideDock)")
	}
	if main == nil {
		return fmt.Errorf("desktoptest: no main window")
	}
	if dockclick.ShowsMain(hideDock, windows) {
		return main.Focus()
	}
	return nil
}

// ClickNotification plays the user clicking the newest notification titled title; the test fails when none is on screen.
func (h *Harness) ClickNotification(title string) {
	h.t.Helper()
	if err := h.Shell.ClickNotification(title); err != nil {
		h.t.Fatal(err)
	}
}

// ClickDock plays the user clicking the macOS Dock icon: a hidden or minimised main window comes back unless another window is visible.
func (h *Harness) ClickDock() {
	h.t.Helper()
	if err := h.Shell.ClickDock(); err != nil {
		h.t.Fatal(err)
	}
}

// MinimizeWindow plays the user minimising window id.
func (h *Harness) MinimizeWindow(id string) {
	h.t.Helper()
	h.Window(id).minimize()
}

// ClickDock sends the running app what macOS sends for a click on its Dock icon; other systems have no Dock and fail the test.
func (h *NativeHarness) ClickDock() {
	d, ok := h.Shell.(interface{ ClickDock() error })
	if !ok {
		h.fatalf("desktoptest: the shell %T has no Dock icon", h.Shell)
		return
	}
	if err := d.ClickDock(); err != nil {
		h.fatalf("desktoptest: the Dock click failed: %v", err)
	}
}
