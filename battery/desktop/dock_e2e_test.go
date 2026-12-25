//go:build desktop_e2e && darwin && (arm64 || amd64)

package desktop_test

import (
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

// phaseDockClick: a Dock click and Focus each bring back a hidden and a
// minimised main window, with the launch widget on screen all along.
func phaseDockClick(t desktoptest.TB, h *desktoptest.NativeHarness) {
	waitMain := func(what string, visible bool) {
		h.Wait(what, func() bool {
			st, err := h.WindowState("main")
			return err == nil && st.Visible == visible
		})
	}
	for _, id := range h.WindowIDs() { // a visible window would answer for the app
		if st, err := h.WindowState(id); id != "main" && err == nil && st.Class != "NSPanel" {
			h.CloseWindow(id)
			h.Wait(id+" to close", func() bool { return h.Window(id) == nil })
		}
	}
	minimise := func() {
		if err := shellMain(t, h, func() {
			win := objc.ID(objc.Send(objc.ID(h.Window("main").Native()), objc.Sel("window")))
			objc.Send(win, objc.Sel("miniaturize:"), 0)
		}); err != nil {
			t.Fatalf("minimise: %v", err)
		}
		waitMain("the main window to minimise", false)
	}
	focus := func() {
		w, _ := h.Battery.Window()
		if err := w.Focus(); err != nil {
			t.Fatalf("Focus: %v", err)
		}
	}
	for _, c := range []struct {
		name         string
		leave, enter func()
	}{
		{"a Dock click on a hidden window", func() { h.CloseWindow("main") }, h.ClickDock},
		{"a Dock click on a minimised window", minimise, h.ClickDock},
		{"Focus on a minimised window", minimise, focus},
	} {
		c.leave()
		waitMain(c.name+": it leaves", false)
		c.enter()
		waitMain(c.name+": it comes back", true)
		t.Logf("%s brought it back", c.name)
	}
}
