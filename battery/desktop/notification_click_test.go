package desktop_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
)

func trayHarness(t *testing.T, cfg desktop.Config) (*desktoptest.Harness, *desktop.Battery) {
	t.Helper()
	cfg.Tray = &desktop.Tray{Title: "T", CloseHidesWindow: true}
	app, d := uiApp(t, cfg)
	return desktoptest.Run(t, app, d), d
}

func notify(t *testing.T, d *desktop.Battery, n desktop.Notification) {
	t.Helper()
	if err := d.Notify(context.Background(), n); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationClickOpensItsPathOnce(t *testing.T) {
	h, d := trayHarness(t, desktop.Config{})
	notify(t, d, desktop.Notification{Title: "Older", Path: "/two?from=older"})
	notify(t, d, desktop.Notification{Title: "Newer", Path: "/two?from=newer"})
	h.CloseMainWindow()

	h.ClickNotification("Older")
	h.Wait("the clicked path", func() bool { return len(h.Navigations()) == 1 })
	if h.Window("main").Hidden() {
		t.Fatal("the click left the hidden main window hidden")
	}
	h.ClickNotification("Newer")
	h.Wait("the second path", func() bool { return len(h.Navigations()) == 2 })
	if got := h.Navigations(); !slices.Equal(got, []string{"/two?from=older", "/two?from=newer"}) {
		t.Fatalf("navigations = %q, want each clicked path once, in click order", got)
	}
	if err := h.Shell.ClickNotification("Older"); err == nil {
		t.Fatal("a clicked notification could be clicked again")
	}
}

func TestNotificationClickRestoresAMinimisedWindow(t *testing.T) {
	h, d := trayHarness(t, desktop.Config{})
	notify(t, d, desktop.Notification{Title: "Done", Path: "/two"})
	h.MinimizeWindow("main")
	h.ClickNotification("Done")
	h.Wait("the main window to come back", func() bool { return !h.Window("main").Minimized() })
}

func TestNotificationClickWithoutPathOnlyShowsTheWindow(t *testing.T) {
	h, d := trayHarness(t, desktop.Config{})
	notify(t, d, desktop.Notification{Title: "Plain"})
	notify(t, d, desktop.Notification{Title: "After", Path: "/two"})
	h.CloseMainWindow()
	h.ClickNotification("Plain")
	h.Wait("the main window to come back", func() bool { return !h.Window("main").Hidden() })
	// Clicks are delivered in order, so the next one's path marks the end of the first.
	h.ClickNotification("After")
	h.Wait("the marker path", func() bool { return len(h.Navigations()) > 0 })
	if got := h.Navigations(); !slices.Equal(got, []string{"/two"}) {
		t.Fatalf("navigations = %q, want only the second click's", got)
	}
}

func TestOnNotificationClickDecides(t *testing.T) {
	seen := make(chan desktop.Notification, 4)
	h, d := trayHarness(t, desktop.Config{OnNotificationClick: func(n desktop.Notification) (string, bool) {
		seen <- n
		switch n.Title {
		case "Declined":
			return "/declined", false
		case "Refused":
			return "https://example.com/", true
		case "Panics":
			panic("host callback")
		}
		return "/two?decided=1", true
	}})
	sent := []desktop.Notification{
		{Title: "Declined", Path: "/two"}, {Title: "Panics", Path: "/two"},
		{Title: "Refused", Path: "/two"}, {Title: "Mapped", Body: "b"},
	}
	for _, n := range sent {
		notify(t, d, n)
	}
	h.CloseMainWindow()
	before := h.Window("main").Focuses()
	for _, n := range sent {
		h.ClickNotification(n.Title)
	}
	h.Wait("the mapped path", func() bool { return len(h.Navigations()) > 0 })
	if got := h.Navigations(); !slices.Equal(got, []string{"/two?decided=1"}) {
		t.Fatalf("navigations = %q, want only the mapped one", got)
	}
	if got := h.Window("main").Focuses() - before; got != 2 {
		t.Fatalf("the window came forward %d times, want 2: not for the declined or panicking callback", got)
	}
	for _, want := range sent {
		if got := <-seen; got != want {
			t.Fatalf("callback got %+v, want %+v", got, want)
		}
	}
}

func TestNotificationClicksWaitForTheWindow(t *testing.T) {
	inner := desktoptest.NewShell()
	gated := &gatedShell{Shell: inner, cfg: make(chan desktop.WindowConfig, 1), release: make(chan struct{})}
	var calls atomic.Int32
	app, d := uiApp(t, desktop.Config{
		Shell:    gated,
		DeepLink: &desktop.DeepLinkConfig{Scheme: "notes"},
		OnNotificationClick: func(n desktop.Notification) (string, bool) {
			calls.Add(1)
			return n.Path, true
		},
	})
	runErr := make(chan error, 1)
	go func() { runErr <- d.Run(app) }()
	release := sync.OnceFunc(func() { close(gated.release) })
	t.Cleanup(func() {
		release()
		inner.Quit()
		if err := <-runErr; err != nil {
			t.Errorf("Battery.Run returned %v", err)
		}
	})
	cfg := <-gated.cfg
	cfg.OnNotificationClick(desktop.Notification{Title: "n", Path: "/first"})
	cfg.OnDeepLink("notes://second")
	cfg.OnNotificationClick(desktop.Notification{Title: "n", Path: "/third"})
	if n := calls.Load(); n != 0 {
		t.Fatalf("the callback ran %d times before the window was up", n)
	}
	release()
	deadline := time.Now().Add(10 * time.Second)
	for len(collectQueuedPaths(inner)) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond) // let a second delivery land before counting
	if got := collectQueuedPaths(inner); !slices.Equal(got, []string{"/first", "/second", "/third"}) {
		t.Fatalf("navigations = %q, want the clicks and the link once each, in order", got)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("the callback ran %d times for 2 clicks", n)
	}
}

func TestNotificationPathRefusesWhatDeepLinksRefuse(t *testing.T) {
	h, d := trayHarness(t, desktop.Config{})
	h.Answer(desktop.DecisionAllow)
	h.Call("notifications", "show", map[string]string{"title": "ok", "path": "/two?q=1#part"}).AssertOK(t)
	for _, path := range []string{
		"https://example.com/", "//example.com/", "javascript:alert(1)", "two", `/\example.com`,
		"/../etc", "/a/%2e%2e/b", "/a%2fb", "/line\nbreak", "/" + strings.Repeat("a", 2048),
	} {
		h.Call("notifications", "show", map[string]string{"title": "bad", "path": path}).AssertCode(t, desktop.CodeInvalidInput)
		var refused *desktop.Error
		if err := d.Notify(context.Background(), desktop.Notification{Title: "bad", Path: path}); !errors.As(err, &refused) || refused.Code != desktop.CodeInvalidInput {
			t.Fatalf("Notify(%.40q) = %v, want invalid_input", path, err)
		}
	}
	if got := h.Shell.Notifications(); len(got) != 1 || got[0].Path != "/two?q=1#part" {
		t.Fatalf("shown = %+v, want only the valid one, with its path", got)
	}

	// A shell can hand back a path no Notify checked: an earlier run of the app showed it.
	cfg, _ := h.Shell.Config()
	cfg.OnNotificationClick(desktop.Notification{Title: "stale", Path: "https://example.com/"})
	h.ClickNotification("ok")
	h.Wait("the valid path", func() bool { return len(h.Navigations()) > 0 })
	if got := h.Navigations(); !slices.Equal(got, []string{"/two?q=1#part"}) {
		t.Fatalf("navigations = %q, want only the valid path", got)
	}
}

func TestNotificationClickQueueIsBounded(t *testing.T) {
	entered, release := make(chan struct{}, 64), make(chan struct{})
	h, _ := trayHarness(t, desktop.Config{OnNotificationClick: func(n desktop.Notification) (string, bool) {
		entered <- struct{}{}
		<-release
		return n.Path, true
	}})
	cfg, _ := h.Shell.Config()
	cfg.OnNotificationClick(desktop.Notification{Path: "/stalled"})
	<-entered
	for i := range 20 { // each returns at once while the app's callback blocks
		cfg.OnNotificationClick(desktop.Notification{Path: fmt.Sprintf("/n/%d", i)})
	}
	close(release)
	h.Wait("the last click", func() bool { return slices.Contains(h.Navigations(), "/n/19") })
	if got := h.Navigations(); len(got) != 17 || got[1] != "/n/4" {
		t.Fatalf("navigations = %q, want the stalled click and the newest 16", got)
	}
}

func TestDockClickThroughTheHarness(t *testing.T) {
	h, d := trayHarness(t, desktop.Config{Settings: &desktop.WindowSpec{Path: "/settings"}})
	main := h.Window("main")
	before := main.Focuses()
	h.ClickDock()
	if main.Focuses() != before {
		t.Fatal("a Dock click touched a window that was already visible")
	}
	h.CloseMainWindow()
	h.ClickDock()
	if main.Hidden() {
		t.Fatal("a Dock click left the main window hidden")
	}
	h.MinimizeWindow("main")
	h.ClickDock()
	if main.Minimized() {
		t.Fatal("a Dock click left the main window minimised")
	}

	h.CloseMainWindow()
	h.OpenSettings()
	h.ClickDock()
	if !main.Hidden() {
		t.Fatal("a Dock click changed something with the settings window visible")
	}
	h.CloseWindow("settings")
	if _, err := d.OpenWindow(desktop.Widget("/two", 100, 100)); err != nil {
		t.Fatal(err)
	}
	h.ClickDock()
	if main.Hidden() {
		t.Fatal("a floating widget kept the Dock click from showing the main window")
	}
}

func TestDockClickNeedsADockIcon(t *testing.T) {
	app, d := uiApp(t, desktop.Config{Tray: &desktop.Tray{Title: "T", CloseHidesWindow: true, HideDock: true}})
	h := desktoptest.Run(t, app, d)
	h.CloseMainWindow()
	if err := h.Shell.ClickDock(); err == nil || !h.Window("main").Hidden() {
		t.Fatalf("a HideDock app answered a Dock click: %v", err)
	}
}
