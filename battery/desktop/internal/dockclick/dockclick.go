// Package dockclick decides what a click on the macOS Dock icon does, for the macos shell and desktoptest.
package dockclick

// Window is one open window as the click finds it.
type Window struct {
	Main    bool
	Panel   bool // a floating widget, which is no window to return to
	Visible bool // false when hidden or minimised
}

// ShowsMain reports whether the click brings the main window back.
func ShowsMain(hideDock bool, windows []Window) bool {
	if hideDock {
		return false
	}
	for _, w := range windows {
		if w.Visible && (w.Main || !w.Panel) {
			return false
		}
	}
	return true
}
