//go:build linux && (amd64 || arm64)

package linux

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/gtk"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
)

// The service's own D-Bus signals reach OnNotificationClick, and a
// notification that closed or was clicked is held no longer.
func TestNativeNotificationSignals(t *testing.T) {
	if os.Getenv("GOFASTR_LINUX_NATIVE") != "1" || os.Getenv("GOFASTR_LINUX_NOTIFICATIONS") != "1" {
		t.Skip("set GOFASTR_LINUX_NATIVE=1 and GOFASTR_LINUX_NOTIFICATIONS=1 in a graphical session")
	}
	if err := loadTrayGIO(); err != nil {
		t.Fatal(err)
	}
	startNotificationTestBus(t)
	broker, daemon, err := startNotificationTestDaemon()
	if err != nil {
		t.Fatal(err)
	}
	defer broker.close()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	s := New().(*linuxShell)
	x := &notificationSignals{ctx: ctx, s: s, broker: broker, daemon: daemon, clicks: make(chan desktop.Notification, 8)}
	s.cfg.OnNotificationClick = func(n desktop.Notification) { x.clicks <- n }
	result := make(chan error, 1)
	if err := runNotificationGTK(ctx, s, "GoFastr notification signals", func() {
		go func() { defer s.Quit(); result <- x.run() }()
	}); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if n := len(s.notifications); n != 0 {
		t.Fatalf("the ended shell still holds %d notifications", n)
	}
}

type notificationSignals struct {
	ctx    context.Context
	s      *linuxShell
	broker *trayBroker
	daemon *notificationTestDaemon
	clicks chan desktop.Notification
}

func (x *notificationSignals) run() error {
	for _, step := range []struct {
		name string
		run  func() error
	}{
		{"a service without actions", x.withoutActions},
		{"click", x.click},
		{"close", x.close},
		{"reused id", x.reusedID},
		{"bound", x.bound},
	} {
		if err := step.run(); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return nil
}

func (x *notificationSignals) show(id uint32, n desktop.Notification) (notificationTestMessage, error) {
	x.daemon.id.Store(id)
	if err := x.s.Show(x.ctx, n); err != nil {
		return notificationTestMessage{}, err
	}
	return <-x.daemon.messages, nil
}

func (x *notificationSignals) emit(signal string, parameters uintptr) {
	p, pp := activationCString(notificationPath)
	i, ip := activationCString(notificationInterface)
	n, np := activationCString(signal)
	trayCall("g_dbus_connection_emit_signal", x.broker.connection, 0, pp, ip, np, parameters, 0)
	runtime.KeepAlive(p)
	runtime.KeepAlive(i)
	runtime.KeepAlive(n)
}

func (x *notificationSignals) emitClick(id uintptr) {
	x.emit("ActionInvoked", trayTuple(trayCall("g_variant_new_uint32", id), trayString("default")))
}

func (x *notificationSignals) emitClosed(id uintptr) {
	x.emit("NotificationClosed", trayTuple(trayCall("g_variant_new_uint32", id), trayCall("g_variant_new_uint32", 2)))
}

func (x *notificationSignals) held() (n int) {
	_ = x.s.Main(func() { n = len(x.s.notifications) })
	return n
}

func (x *notificationSignals) waitHeld(want int) error {
	deadline := time.Now().Add(5 * time.Second)
	for x.held() != want {
		if time.Now().After(deadline) {
			return fmt.Errorf("%d notifications held, want %d", x.held(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return nil
}

func (x *notificationSignals) wantClick(want desktop.Notification) error {
	select {
	case got := <-x.clicks:
		if got != want {
			return fmt.Errorf("clicked %+v, want %+v", got, want)
		}
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("the click never arrived")
	}
}

func (x *notificationSignals) wantNoClick() error {
	select {
	case got := <-x.clicks:
		return fmt.Errorf("unexpected click on %+v", got)
	case <-time.After(150 * time.Millisecond):
		return nil
	}
}

func (x *notificationSignals) withoutActions() error {
	m, err := x.show(1, desktop.Notification{Title: "No actions", Path: "/a"})
	if err != nil {
		return err
	}
	if m.title != "No actions" || m.actions != 0 || x.held() != 0 {
		return fmt.Errorf("sent %+v, held %d; want it shown with no action and not held", m, x.held())
	}
	return nil
}

func (x *notificationSignals) click() error {
	x.daemon.actions.Store(true)
	first := desktop.Notification{Title: "First", Subtitle: "s", Body: "b", Path: "/first"}
	second := desktop.Notification{Title: "Second", Path: "/second"}
	m, err := x.show(2, first)
	if err != nil {
		return err
	}
	if m.actions != 2 { // the "default" key and its label
		return fmt.Errorf("sent %d action strings, want 2", m.actions)
	}
	if _, err := x.show(3, second); err != nil {
		return err
	}
	x.emitClick(3)
	if err := x.wantClick(second); err != nil {
		return err
	}
	x.emitClick(3)
	if err := x.wantNoClick(); err != nil {
		return fmt.Errorf("one notification clicked twice: %w", err)
	}
	x.emitClick(2)
	if err := x.wantClick(first); err != nil {
		return err
	}
	return x.waitHeld(0)
}

func (x *notificationSignals) close() error {
	if _, err := x.show(4, desktop.Notification{Title: "Closed", Path: "/closed"}); err != nil {
		return err
	}
	if err := x.waitHeld(1); err != nil {
		return err
	}
	x.emitClosed(4)
	if err := x.waitHeld(0); err != nil {
		return err
	}
	x.emitClick(4)
	return x.wantNoClick()
}

func (x *notificationSignals) reusedID() error {
	after := desktop.Notification{Title: "After", Path: "/after"}
	for _, n := range []desktop.Notification{{Title: "Before", Path: "/before"}, after} {
		if _, err := x.show(5, n); err != nil {
			return err
		}
	}
	x.emitClick(5)
	if err := x.wantClick(after); err != nil {
		return err
	}
	return x.wantNoClick()
}

func (x *notificationSignals) bound() error {
	for i := range uint32(maxShownNotifications + 3) {
		if _, err := x.show(100+i, desktop.Notification{Title: fmt.Sprint(i)}); err != nil {
			return err
		}
	}
	if err := x.waitHeld(maxShownNotifications); err != nil {
		return err
	}
	x.emitClick(102) // among the three oldest, which made room
	if err := x.wantNoClick(); err != nil {
		return err
	}
	x.emitClick(103)
	return x.wantClick(desktop.Notification{Title: "3"})
}

type notificationScreen string

func (s notificationScreen) Render() render.HTML {
	return ui.PageHeader(ui.PageHeaderConfig{Title: string(s)})
}

// The whole way: the page asks for a notification with a path, dunst shows
// it, the pointer clicks it, and the hidden main window comes back on that path.
func TestNativeNotificationOpensPath(t *testing.T) {
	if os.Getenv("GOFASTR_LINUX_NATIVE") != "1" || os.Getenv("GOFASTR_LINUX_NOTIFICATIONS") != "1" {
		t.Skip("set GOFASTR_LINUX_NATIVE=1 and GOFASTR_LINUX_NOTIFICATIONS=1 in an X11 graphical session")
	}
	if err := loadTrayGIO(); err != nil { // the test's own gtk_widget_hide
		t.Fatal(err)
	}
	t.Setenv(desktop.DataDirEnv, t.TempDir())
	t.Setenv("GOFASTR_ISOLATION", "off")
	instance := "gofastr-click-" + rand.Text()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	startDunst(ctx, t, t.TempDir(), instance)

	site := appui.NewApp("Notification click")
	layout := appui.NewLayout("main", appui.LayoutSpec{}, func(_ context.Context, l *appui.LayoutTree) render.HTML {
		return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())
	})
	site.Register("/", notificationScreen("Home"), layout)
	site.Register("/report", notificationScreen("Report"), layout)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "notification-click"}))
	app.Mount(uihost.New(site))
	s := New().(*linuxShell)
	battery := desktop.New(desktop.Config{ID: "dev.gofastr.notification-click-test", Title: "Notification Click", Width: 500, Height: 400, Shell: s})
	app.RegisterBattery(battery)
	result := make(chan error, 1)
	go func() {
		defer s.Quit()
		result <- clickRealNotification(ctx, battery, s, instance)
	}()
	if err := battery.Run(app); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func clickRealNotification(ctx context.Context, battery *desktop.Battery, s *linuxShell, instance string) error {
	w, err := waitNotificationPage(ctx, battery)
	if err != nil {
		return err
	}
	s.ScriptPrompts(desktop.DecisionAllowOnce)
	if _, err := w.EvalAsync(ctx, `return await __gofastr.desktop.notifications.show({title: "Report ready", body: "Click to read it", path: "/report?from=click"})`); err != nil {
		return fmt.Errorf("notifications.show: %w", err)
	}
	id, err := waitNotificationWindow(ctx, instance)
	if err != nil {
		return err
	}
	visible := func() (shown bool) {
		_ = s.Main(func() { shown = call(gtk.Sym.GtkWidgetGetVisible, w.handle)&0xff != 0 })
		return shown
	}
	if err := s.Main(func() { trayCall("gtk_widget_hide", w.handle) }); err != nil {
		return err
	}
	if visible() {
		return errors.New("the main window did not hide")
	}
	click := exec.CommandContext(ctx, "xdotool", "mousemove", "--window", fmt.Sprint(id), "60", "40", "click", "1")
	if out, err := click.CombinedOutput(); err != nil {
		return fmt.Errorf("click the notification: %w: %s", err, out)
	}
	if err := waitReportPage(ctx, w); err != nil {
		return err
	}
	if !visible() {
		return errors.New("the path opened in a window that stayed hidden")
	}
	return waitNotificationCount(ctx, "0")
}

func waitNotificationWindow(ctx context.Context, instance string) (uintptr, error) {
	if err := waitNotificationCount(ctx, "1"); err != nil {
		return 0, err
	}
	for {
		if id, err := notificationWindow(ctx, instance); id != 0 || err != nil {
			return id, err
		}
	}
}

func waitReportPage(ctx context.Context, w *linuxWindow) error {
	for {
		value, err := w.EvalAsync(ctx, `return location.pathname + location.search + " " + document.querySelector("h1").textContent`)
		if err == nil && string(value) == `"/report?from=click Report"` {
			return nil
		}
		if ctx.Err() != nil {
			return fmt.Errorf("the click never opened the path; page at %s (%v)", value, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
}

func waitNotificationPage(ctx context.Context, battery *desktop.Battery) (*linuxWindow, error) {
	for {
		if w, ok := battery.Window(); ok {
			native := w.(*linuxWindow)
			value, err := native.EvalAsync(ctx, `return !!(window.__gofastr && __gofastr.desktop && __gofastr.desktop.notifications)`)
			if err == nil && string(value) == "true" {
				return native, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Millisecond):
		}
	}
}
