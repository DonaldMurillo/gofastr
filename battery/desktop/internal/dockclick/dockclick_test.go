package dockclick

import "testing"

func TestDockClickShowsOnlyAnAbsentMainWindow(t *testing.T) {
	hiddenMain := Window{Main: true}
	for _, c := range []struct {
		name     string
		hideDock bool
		windows  []Window
		want     bool
	}{
		{"hidden or minimised main window", false, []Window{hiddenMain}, true},
		{"visible main window", false, []Window{{Main: true, Visible: true}}, false},
		{"visible main window that is a panel", false, []Window{{Main: true, Panel: true, Visible: true}}, false},
		{"another window is visible", false, []Window{hiddenMain, {Visible: true}}, false},
		{"only a widget is visible", false, []Window{hiddenMain, {Panel: true, Visible: true}}, true},
		{"another window is hidden too", false, []Window{hiddenMain, {}}, true},
		{"the app has no Dock icon", true, []Window{hiddenMain}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := ShowsMain(c.hideDock, c.windows); got != c.want {
				t.Fatalf("ShowsMain = %v, want %v", got, c.want)
			}
		})
	}
}
