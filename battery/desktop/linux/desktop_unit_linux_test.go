//go:build linux && (amd64 || arm64)

//gofastr:test-reads activation_linux.go
//gofastr:test-reads tray_variant_linux.go

package linux

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/gtk"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/windowtest"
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

const fileManagerTestXML = `<node><interface name="org.freedesktop.FileManager1">
<method name="ShowFolders"><arg type="as" direction="in"/><arg type="s" direction="in"/></method>
<method name="ShowItems"><arg type="as" direction="in"/><arg type="s" direction="in"/></method>
</interface></node>`

type fileManagerTestService struct {
	calls chan string
	hold  chan struct{}
}

func (*fileManagerTestService) property(_, _ string) uintptr { return 0 }
func (f *fileManagerTestService) method(_, name string, args uintptr) (uintptr, error) {
	uris := trayChild(args, 0)
	defer trayUnref(uris)
	call := name
	for i := range int(trayCall("g_variant_n_children", uris)) {
		item := trayChild(uris, i)
		uri, _ := trayReadString(item, 4096)
		trayUnref(item)
		call += " " + uri
	}
	f.calls <- call
	if f.hold != nil {
		<-f.hold
	}
	return trayTuple(), nil
}

func TestNativeFileManager(t *testing.T) {
	if os.Getenv("GOFASTR_LINUX_FILEMANAGER") != "1" {
		t.Skip("set GOFASTR_LINUX_FILEMANAGER=1 with GIO and dbus-daemon installed")
	}
	if role := os.Getenv("GOFASTR_FILEMANAGER_CHILD"); role != "" {
		fileManagerChildren[role](t, os.Getenv("GOFASTR_FILEMANAGER_ROOT"))
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for role := range fileManagerChildren {
		t.Run(role, func(t *testing.T) {
			address, _ := startOwnedActivationBus(t)
			root := t.TempDir()
			writeFolderApp(t, root)
			cmd := exec.Command(exe, "-test.run=^TestNativeFileManager$", "-test.v", "-test.timeout=60s")
			cmd.Env = append(os.Environ(),
				"GOFASTR_FILEMANAGER_CHILD="+role, "GOFASTR_FILEMANAGER_ROOT="+root,
				"DBUS_SESSION_BUS_ADDRESS="+address, "XDG_CURRENT_DESKTOP=", "XDG_CONFIG_DIRS="+root, "XDG_DATA_DIRS="+root,
				"XDG_CONFIG_HOME="+filepath.Join(root, "config"), "XDG_DATA_HOME="+filepath.Join(root, role))
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "--- PASS: TestNativeFileManager ") {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

func writeFolderApp(t *testing.T, root string) {
	t.Helper()
	apps := filepath.Join(root, "default-app", "applications")
	script := filepath.Join(root, "open-folder")
	for name, body := range map[string]string{
		filepath.Join(apps, "test-folders.desktop"): "[Desktop Entry]\nType=Application\nName=Folders\nExec=" + script + " %f\nMimeType=inode/directory;\n",
		filepath.Join(apps, "mimeapps.list"):        "[Default Applications]\ninode/directory=test-folders.desktop\n",
		script:                                      "#!/bin/sh\nprintf %s \"$1\" > " + root + "/opened.tmp && mv " + root + "/opened.tmp " + root + "/opened\n",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
}

var fileManagerChildren = map[string]func(*testing.T, string){
	"service":     exerciseFileManagerService,
	"default-app": exerciseDefaultFolderApp,
	"none":        exerciseNoFileManager,
}

func fileManagerFixture(t *testing.T, root string) (folder, file string) {
	t.Helper()
	folder = filepath.Join(root, "Exported games #1 50% café")
	file = filepath.Join(folder, "a?b.txt")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return folder, file
}

func exerciseFileManagerService(t *testing.T, root string) {
	folder, file := fileManagerFixture(t, root)
	if err := loadTrayGIO(); err != nil {
		t.Fatal(err)
	}
	service := &fileManagerTestService{calls: make(chan string, 4)}
	b := newTrayBroker(&trayModel{}, nil, nil)
	if err := serveOnTestBus(b, fileManagerPath, fileManagerTestXML, fileManagerInterface, service); err != nil {
		t.Fatal(err)
	}
	defer b.close()
	fm, ctx := New().FileManager(), context.Background()
	if err := fm.Reveal(ctx, file); err != nil {
		t.Fatal(err)
	}
	if err := fm.ShowFolder(ctx, folder); err != nil {
		t.Fatal(err)
	}
	escaped := "file://" + root + "/Exported%20games%20%231%2050%25%20caf%C3%A9"
	if got, want := []string{<-service.calls, <-service.calls}, []string{"ShowItems " + escaped + "/a%3Fb.txt", "ShowFolders " + escaped}; !slices.Equal(got, want) {
		t.Fatalf("file manager calls = %q, want %q", got, want)
	}
	service.hold = make(chan struct{})
	defer close(service.hold)
	slow, cancel := context.WithCancel(ctx)
	result := make(chan error, 1)
	go func() { result <- fm.Reveal(slow, file) }()
	<-service.calls
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, desktop.ErrCancelled) {
			t.Fatalf("cancelled Reveal = %v, want ErrCancelled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Reveal ignored cancellation")
	}
}

func exerciseDefaultFolderApp(t *testing.T, root string) {
	folder, file := fileManagerFixture(t, root)
	fm := New().FileManager()
	for name, show := range map[string]func() error{
		"Reveal":     func() error { return fm.Reveal(context.Background(), file) },
		"ShowFolder": func() error { return fm.ShowFolder(context.Background(), folder) },
	} {
		if err := show(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		opened := filepath.Join(root, "opened")
		trayTestWait(t, name+" to open the folder", func() bool { _, err := os.Stat(opened); return err == nil })
		if got, err := os.ReadFile(opened); err != nil || string(got) != folder {
			t.Fatalf("%s opened %q (%v), want %q", name, got, err, folder)
		}
		if err := os.Remove(opened); err != nil {
			t.Fatal(err)
		}
	}
}

func exerciseNoFileManager(t *testing.T, root string) {
	_, file := fileManagerFixture(t, root)
	err := New().FileManager().Reveal(context.Background(), file)
	if de, ok := err.(*desktop.Error); !ok || de.Code != desktop.CodeUnsupported || strings.Contains(de.Message, root) {
		t.Fatalf("Reveal = %v, want unsupported without path", err)
	}
}

// --- Interactive pickers QA & opt-in ---

func interactivePickersEnabled(native, interactive string) bool {
	return native == "1" && interactive == "1"
}

func TestInteractivePickerOptIn(t *testing.T) {
	for _, native := range []string{"", "0", "1", "true"} {
		for _, interactive := range []string{"", "0", "1", "true"} {
			if got, want := interactivePickersEnabled(native, interactive), native == "1" && interactive == "1"; got != want {
				t.Fatalf("native=%q interactive=%q: %v != %v", native, interactive, got, want)
			}
		}
	}
}

func TestNativeInteractivePickers(t *testing.T) {
	if !interactivePickersEnabled(os.Getenv("GOFASTR_LINUX_NATIVE"), os.Getenv("GOFASTR_LINUX_INTERACTIVE")) {
		t.Skip("manual QA: set GOFASTR_LINUX_NATIVE=1 and GOFASTR_LINUX_INTERACTIVE=1 in a graphical session")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	input, existing := filepath.Join(root, "input.txt"), filepath.Join(root, "overwrite.txt")
	contents := []byte("GoFastr disposable picker fixture; do not modify.\n")
	for _, path := range []string{input, existing} {
		if err := os.WriteFile(path, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	shell := New()
	result := make(chan error, 1)
	err := shell.Run(ctx, desktop.WindowConfig{Title: "GoFastr interactive picker QA", Width: 500, Height: 300}, func(desktop.Window) {
		go func() {
			defer shell.Quit()
			result <- exerciseInteractivePickers(ctx, t.Logf, shell.Dialogs(), root, input, existing)
		}()
	})
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shell exited before picker sequence completed")
	}
	for _, path := range []string{input, existing} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, contents) {
			t.Fatalf("picker fixture changed: %s (%v)", path, err)
		}
	}
}

func exerciseInteractivePickers(ctx context.Context, logf func(string, ...any), dialogs desktop.Dialogs, root, input, existing string) error {
	logf("STEP 1/4: Open file %q", input)
	if paths, err := dialogs.OpenFile(ctx, desktop.OpenOptions{Filters: []desktop.FileFilter{{Name: "Text files", Extensions: []string{"txt"}}}}); err != nil || len(paths) != 1 || paths[0] != input {
		return fmt.Errorf("open file: %q (%v)", paths, err)
	}
	logf("STEP 2/4: Open folder %q", root)
	if path, err := dialogs.OpenFolder(ctx); err != nil || path != root {
		return fmt.Errorf("open folder: %q (%v)", path, err)
	}
	newPath := filepath.Join(root, "new.txt")
	logf("STEP 3/4: Save new file %q", newPath)
	if path, err := dialogs.SaveFile(ctx, desktop.SaveOptions{DefaultName: "new.txt"}); err != nil || path != newPath {
		return fmt.Errorf("new destination: %q (%v)", path, err)
	}
	if _, err := os.Lstat(newPath); !os.IsNotExist(err) {
		return fmt.Errorf("new destination created: %v", err)
	}
	logf("STEP 4/4: Overwrite existing %q", existing)
	if path, err := dialogs.SaveFile(ctx, desktop.SaveOptions{DefaultName: "overwrite.txt"}); err != nil || path != existing {
		return fmt.Errorf("overwrite destination: %q (%v)", path, err)
	}
	return nil
}

func parseFuncsByName(t *testing.T, filename string) map[string]*ast.FuncDecl {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), filename, nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok {
			funcs[fn.Name.Name] = fn
		}
	}
	return funcs
}

func hasDirective(fn *ast.FuncDecl, directive string) bool {
	if fn == nil || fn.Doc == nil {
		return false
	}
	for _, c := range fn.Doc.List {
		if c.Text == directive {
			return true
		}
	}
	return false
}

func isDirectUintptrUnsafePointer(expr ast.Expr) bool {
	conv, ok := expr.(*ast.CallExpr)
	if !ok || len(conv.Args) != 1 {
		return false
	}
	kind, ok := conv.Fun.(*ast.Ident)
	ptr, ptrOK := conv.Args[0].(*ast.CallExpr)
	if !ok || kind.Name != "uintptr" || !ptrOK || len(ptr.Args) != 1 {
		return false
	}
	sel, ok := ptr.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	qual, ok := sel.X.(*ast.Ident)
	return ok && qual.Name == "unsafe" && sel.Sel.Name == "Pointer"
}

func matchDirectCallArg(call *ast.CallExpr, calleeName, firstLit string, argIdx int) (ast.Expr, bool) {
	if len(call.Args) <= argIdx {
		return nil, false
	}
	callee, ok := call.Fun.(*ast.Ident)
	if !ok || callee.Name != calleeName {
		return nil, false
	}
	if firstLit != "" {
		if name, ok := call.Args[0].(*ast.BasicLit); !ok || name.Value != firstLit {
			return nil, false
		}
		if lit, ok := call.Args[argIdx].(*ast.BasicLit); ok && lit.Value == "0" {
			return nil, false
		}
	}
	return call.Args[argIdx], true
}

func inspectDirectCallConversion(body *ast.BlockStmt, calleeName, firstLit string, argIdx int, onBad func()) bool {
	found := false
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		arg, matched := matchDirectCallArg(call, calleeName, firstLit, argIdx)
		if !matched {
			return true
		}
		if isDirectUintptrUnsafePointer(arg) {
			found = true
		} else if onBad != nil {
			onBad()
		}
		return true
	})
	return found
}

func TestActivationPointerEscapeContract(t *testing.T) {
	funcs := parseFuncsByName(t, "activation_linux.go")
	for fn, directive := range map[string]string{
		"activationCall":       "//go:uintptrescapes",
		"activationStringCall": "//go:uintptrescapes",
		"activationCString":    "//go:noinline",
	} {
		if !hasDirective(funcs[fn], directive) {
			t.Errorf("%s must retain %s", fn, directive)
		}
	}
	tuple := funcs["activationTuple"]
	if tuple == nil {
		t.Fatal("activationTuple is missing")
	}
	found := inspectDirectCallConversion(tuple.Body, "activationCall", `"g_variant_new_tuple"`, 1, func() {
		t.Error("tuple backing pointer must use uintptr(unsafe.Pointer(...)) directly in annotated activationCall")
	})
	if !found {
		t.Error("no direct tuple backing-array conversion reaches annotated activationCall")
	}
}

func TestTrayPointerEscapeContract(t *testing.T) {
	funcs := parseFuncsByName(t, "tray_variant_linux.go")
	if !hasDirective(funcs["trayCall"], "//go:uintptrescapes") {
		t.Fatal("trayCall must retain //go:uintptrescapes")
	}
	for fn, idx := range map[string]int{"trayTuple": 1, "trayArray": 2, "trayBytes": 2} {
		decl := funcs[fn]
		if decl == nil {
			t.Fatalf("%s is missing", fn)
		}
		if !inspectDirectCallConversion(decl.Body, "trayCall", "", idx, nil) {
			t.Errorf("%s must convert its Go backing pointer directly inside annotated trayCall", fn)
		}
	}
}

// --- Test bus service helper (shared by native D-Bus tests) ---

func serveOnTestBus(b *trayBroker, path, xml, iface string, endpoint trayEndpoint) error {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(b.done)
		ctx := trayCall("g_main_context_new")
		trayCall("g_main_context_push_thread_default", ctx)
		defer trayCall("g_main_context_unref", ctx)
		defer trayCall("g_main_context_pop_thread_default", ctx)
		if err := b.connect(); err != nil {
			b.ready <- err
			return
		}
		defer b.cleanup(ctx)
		err := claimTestName(b, path, xml, iface, endpoint)
		b.ready <- err
		for err == nil && !b.stopping.Load() {
			for i := 0; i < 64 && trayCall("g_main_context_pending", ctx) != 0; i++ {
				trayCall("g_main_context_iteration", ctx, 0)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	if err := <-b.ready; err != nil {
		b.close()
		return err
	}
	return nil
}

func claimTestName(b *trayBroker, path, xml, iface string, endpoint trayEndpoint) error {
	reg, err := registerTrayEndpoint(b.connection, path, xml, iface, endpoint)
	if err != nil {
		return err
	}
	b.registrations = append(b.registrations, reg)
	reply, err := b.call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "RequestName", trayTuple(trayString(iface), trayCall("g_variant_new_uint32", 4)), "(u)")
	if err != nil {
		return err
	}
	value := trayChild(reply, 0)
	owner := trayCall("g_variant_get_uint32", value)
	trayUnref(value)
	trayUnref(reply)
	if owner != 1 {
		return errors.New("test service name unavailable: " + iface)
	}
	return nil
}

// --- Window closed & callback recovery ---

func TestClosedWindowRefusesMutations(t *testing.T) {
	window := &linuxWindow{shell: New().(*linuxShell), id: "closed", title: "Original", handle: 42, webview: 43}
	window.closed.Store(true)
	windowtest.Closed(t, window)
}

func TestMenuCallbackPanicIsContained(t *testing.T) {
	panicked := make(chan struct{})
	deliverOnGoroutine(func() { defer close(panicked); panic("host menu handler") })
	<-panicked
	next := make(chan struct{})
	deliverOnGoroutine(func() { close(next) })
	select {
	case <-next:
	case <-time.After(5 * time.Second):
		t.Fatal("callback after panicking one never ran")
	}
}

// --- Capabilities unit tests ---

func TestCapabilitiesCancelledBeforeNativeCalls(t *testing.T) {
	s := New().(*linuxShell)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, err := range map[string]error{
		"Prompt": func() error { _, e := s.Prompt(ctx, desktop.PermissionRequest{}); return e }(),
		"Read":   func() error { _, e := s.ReadText(ctx); return e }(),
		"Write":  s.WriteText(ctx, "text"),
		"Open":   func() error { _, e := s.OpenFile(ctx, desktop.OpenOptions{}); return e }(),
		"Save":   func() error { _, e := s.SaveFile(ctx, desktop.SaveOptions{}); return e }(),
		"Folder": func() error { _, e := s.OpenFolder(ctx); return e }(),
		"Show":   s.Show(ctx, desktop.Notification{}),
	} {
		if !errors.Is(err, desktop.ErrCancelled) {
			t.Fatalf("%s: %v, want ErrCancelled", name, err)
		}
	}
}

func TestCapabilityInvalidInputBeforeNativeCalls(t *testing.T) {
	s := New().(*linuxShell)
	check := func(err error) {
		t.Helper()
		var e *desktop.Error
		if !errors.As(err, &e) || e.Code != desktop.CodeInvalidInput {
			t.Fatalf("want invalid_input, got %v", err)
		}
	}
	check(s.WriteText(nil, "has\x00nul"))
	check(s.WriteText(nil, string([]byte{0xff})))
	_, err := s.SaveFile(nil, desktop.SaveOptions{DefaultName: "dir/file.txt"})
	check(err)
	_, err = s.OpenFile(nil, desktop.OpenOptions{Filters: []desktop.FileFilter{{Extensions: []string{"a?"}}}})
	check(err)
	_, err = s.Prompt(nil, desktop.PermissionRequest{Description: "bad\x00text"})
	check(err)
	check(s.Show(nil, desktop.Notification{Body: "bad\x00body"}))
	check(s.ClickPrompt("anything"))
}

func TestScriptedPermissionsFailClosed(t *testing.T) {
	s := New().(*linuxShell)
	s.ScriptPrompts(desktop.DecisionAllow, desktop.DecisionAllowOnce, desktop.DecisionDeny, desktop.Decision(500))
	for _, want := range []desktop.Decision{desktop.DecisionAllow, desktop.DecisionAllowOnce, desktop.DecisionDeny, desktop.DecisionDeny} {
		if got, err := s.Prompt(nil, desktop.PermissionRequest{}); err != nil || got != want {
			t.Fatalf("decision = %v, %v; want %v", got, err, want)
		}
	}
	for resp, want := range map[int32]desktop.Decision{
		capsResponseAllow: desktop.DecisionAllow, capsResponseOnce: desktop.DecisionAllowOnce,
		capsResponseDeny: desktop.DecisionDeny, -4: desktop.DecisionDeny, 0: desktop.DecisionDeny, 900: desktop.DecisionDeny,
	} {
		if got := capsDecision(resp); got != want {
			t.Fatalf("response %d = %v; want %v", resp, got, want)
		}
	}
}

func TestClipboardCallbackReusesSlotAndRejectsStaleTokens(t *testing.T) {
	s := New().(*linuxShell)
	buffer := capsCString("clipboard π\ntext")
	for range 256 {
		op := newCapsOperation(s, false, false)
		capsCall(capsClipboardCallback, 0, uintptr(unsafe.Pointer(&buffer[0])), op.id)
		<-op.done
		if op.result.err != nil || op.result.text != "clipboard π\ntext" {
			t.Fatalf("result = %#v", op.result)
		}
		if _, found := capsOperations.Load(op.id); found {
			t.Fatal("completed clipboard token retained")
		}
		capsCall(capsClipboardCallback, 0, 1, op.id)
	}
	runtime.KeepAlive(buffer)
	op := newCapsOperation(s, false, false)
	op.cancelled.Store(true)
	capsCall(capsClipboardCallback, 0, 0, op.id)
	<-op.done
	if !errors.Is(op.result.err, desktop.ErrCancelled) {
		t.Fatalf("cancelled result: %#v", op.result)
	}
}

func TestCapabilitiesShutdownCancelsOnlyOwningShell(t *testing.T) {
	s, other := New().(*linuxShell), New().(*linuxShell)
	first := newCapsOperation(s, false, false)
	second := newCapsOperation(other, false, false)
	defer other.closeCapabilities()
	s.closeCapabilities()
	select {
	case <-first.done:
	default:
		t.Fatal("pending operation did not finish")
	}
	if !errors.Is(first.result.err, desktop.ErrCancelled) {
		t.Fatalf("shutdown result: %v", first.result.err)
	}
	if _, found := capsOperations.Load(first.id); found {
		t.Fatal("shutdown retained token")
	}
	select {
	case <-second.done:
		t.Fatal("shutdown cancelled another shell")
	default:
	}
	capsCall(capsClipboardCallback, 0, 1, first.id)
}

func TestCapabilitiesResultPublishedOnce(t *testing.T) {
	op := newCapsOperation(New().(*linuxShell), false, false)
	defer capsOperations.Delete(op.id)
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() { defer wg.Done(); op.publish(capsResult{text: "done"}) }()
	}
	<-op.done
	if op.result.text != "done" {
		t.Fatalf("result = %#v", op.result)
	}
	wg.Wait()
}

func TestCapabilityDialogGateCancellation(t *testing.T) {
	s := New().(*linuxShell)
	release, err := s.acquireCaps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := s.acquireCaps(ctx); !errors.Is(err, desktop.ErrCancelled) {
		t.Fatalf("queued cancellation = %v", err)
	}
	release()
	if release, err = s.acquireCaps(context.Background()); err != nil {
		t.Fatal(err)
	}
	release()
}

func TestCapabilitiesStoppedShellDoesNotRetainOperations(t *testing.T) {
	s := New().(*linuxShell)
	if _, err := s.ReadText(nil); err == nil {
		t.Fatal("ReadText succeeded before Run")
	}
	if err := s.WriteText(nil, "text"); err == nil {
		t.Fatal("WriteText succeeded before Run")
	}
	capsOperations.Range(func(_, value any) bool {
		if value.(*capsOperation).shell == s {
			t.Error("failed dispatch retained operation")
		}
		return true
	})
}

var capsTestIdleQueue = make(chan [2]uintptr, 4)
var capsTestIdleCallback = ffi.NewCallback(func(a *ffi.Args) uintptr {
	capsTestIdleQueue <- [2]uintptr{a.Int[0], a.Int[1]}
	return 1
})

func TestCancellationCleanupSurvivesAbandonedMainDispatch(t *testing.T) {
	previous := gtk.Sym.GIdleAdd
	gtk.Sym.GIdleAdd = capsTestIdleCallback
	defer func() { gtk.Sym.GIdleAdd = previous }()
	s := New().(*linuxShell)
	s.running.Store(true)
	op := newCapsOperation(s, false, true)
	defer capsOperations.Delete(op.id)
	op.started.Store(true)
	op.queueCleanup()
	op.queueCleanup()
	var queued [2]uintptr
	select {
	case queued = <-capsTestIdleQueue:
	default:
		t.Fatal("cleanup not queued")
	}
	if queued != [2]uintptr{capsCleanupCallback, op.id} {
		t.Fatalf("unexpected idle callback: %v", queued)
	}
	select {
	case <-capsTestIdleQueue:
		t.Fatal("cleanup queued twice")
	default:
	}
	cancelShellJobs(s)
	capsCall(queued[0], queued[1])
	select {
	case <-op.done:
	default:
		t.Fatal("delayed cleanup did not complete")
	}
	if !errors.Is(op.result.err, desktop.ErrCancelled) {
		t.Fatalf("result: %v", op.result.err)
	}
	if _, found := capsOperations.Load(op.id); found {
		t.Fatal("cleanup retained token")
	}
	capsCall(queued[0], queued[1])
}

// --- Activation unit tests ---

func TestActivationURLBoundary(t *testing.T) {
	for _, raw := range []string{"notes://a/x?x=%2f#frag", "NOTES://a/x", "notes://"} {
		if !validActivationURL(raw, "notes") {
			t.Errorf("refused %q", raw)
		}
	}
	for _, raw := range []string{"https://a/x", "", "notes://a/\x00x", "notes://a/\xff", "notes://a/\n", "notes://a/" + strings.Repeat("x", 2048)} {
		if validActivationURL(raw, "notes") {
			t.Errorf("accepted unsafe %q", raw)
		}
	}
	exact := "notes://" + strings.Repeat("a", activationURLLimit-len("notes://"))
	if !validActivationURL(exact, "notes") || validActivationURL(exact+"a", "notes") {
		t.Fatal("exact byte limit mismatch")
	}
	for _, s := range []string{"", "Notes", "1notes", "note_s", strings.Repeat("a", 33)} {
		if validActivationScheme(s) {
			t.Errorf("accepted scheme %q", s)
		}
	}
	for _, s := range []string{"n", "notes", "notes+test-v1.x"} {
		if !validActivationScheme(s) {
			t.Errorf("refused scheme %q", s)
		}
	}
}

func TestActivationIdentityAndArgBound(t *testing.T) {
	if activationIdentity("1.example") != activationIdentity("1.example") || activationIdentity("1.example") == activationIdentity("2.example") {
		t.Fatal("identity stability/uniqueness failed")
	}
	if !strings.HasPrefix(activationIdentity(".app"), "dev.gofastr.Desktop.i") {
		t.Fatal("identity is not a valid bus name")
	}
	args := []string{"--serve", "https://wrong"}
	for i := range 20 {
		args = append(args, fmt.Sprintf("notes://q/%d", i))
	}
	if got := activationURLs(args, "notes"); len(got) != 16 || got[0] != "notes://q/4" || got[15] != "notes://q/19" {
		t.Fatalf("bounded argv=%q", got)
	}
}

func TestActivationDeliveryBeforeAttachAndBlockedCallback(t *testing.T) {
	var d activationDelivery
	for i := range 20 {
		d.enqueue(fmt.Sprint(i))
	}
	entered, unblock, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var got []string
	d.attach(func(raw string) {
		mu.Lock()
		got = append(got, raw)
		n := len(got)
		mu.Unlock()
		if n == 1 {
			close(entered)
			<-unblock
		}
		if raw == "last" {
			close(finished)
		}
	}, nil)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("delivery never started")
	}
	for i := range 20 {
		d.enqueue(fmt.Sprintf("later-%d", i))
	}
	d.enqueue("last")
	d.mu.Lock()
	n := len(d.pending)
	d.mu.Unlock()
	if n != 16 {
		t.Fatalf("pending=%d", n)
	}
	close(unblock)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("delivery stalled")
	}
	d.close()
	d.enqueue("after-close")
	mu.Lock()
	defer mu.Unlock()
	want := []string{"4"}
	for i := 5; i < 20; i++ {
		want = append(want, fmt.Sprintf("later-%d", i))
	}
	want = append(want, "last")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("delivery=%q want=%q", got, want)
	}
}

func TestActivationDisabledIsLazy(t *testing.T) {
	shell := New().(*linuxShell)
	if handled, urls, err := shell.PrepareLaunch("", "ignored title", ""); handled || urls != nil || err != nil || shell.activation != nil {
		t.Fatalf("disabled launch=%v %v %v", handled, urls, err)
	}
	shell.ReleaseLaunch()
	shell.ReleaseLaunch()
}

func TestActivationCallbackPanicDoesNotStopDelivery(t *testing.T) {
	var d activationDelivery
	focused := make(chan struct{})
	d.attach(func(string) { panic("fixture") }, func() { close(focused) })
	d.enqueue("notes://panic")
	d.enqueue("")
	select {
	case <-focused:
	case <-time.After(time.Second):
		t.Fatal("panic stopped delivery")
	}
	d.close()
}

func TestActivationSessionAddressBoundary(t *testing.T) {
	for _, address := range []string{
		"unix:path=/run/user/1000/bus", "unix:abstract=/tmp/dbus-AbC+09",
		"unix:path=/tmp/a%20b%3b%2c%25+socket,guid=0123456789abcdef0123456789abcdef",
		"unix:%70ath=/tmp/socket;unix:abstract=other%3baddress",
	} {
		if !validActivationAddress(address) {
			t.Errorf("refused valid address %q", address)
		}
	}
	for _, address := range []string{
		"", "autolaunch:", "tcp:host=localhost,port=1", "unix:path=/tmp/a;autolaunch:",
		"unix:path=/tmp/a;tcp:host=localhost,port=1", "unix:path=/tmp/a;", ";unix:path=/tmp/a",
		"UNIX:path=/tmp/a", "unix:", "unix:path", "unix:path=", "unix:abstract=",
		"unix:path=relative", "unix:path=/tmp/%zz", "unix:path=/tmp/%00hidden", "unix:path=/tmp/\x00hidden",
		"unix:path=/tmp/a,abstract=a", "unix:path=/tmp/a,path=/tmp/b", "unix:path=/tmp/a,%70ath=/tmp/b",
		"unix:dir=/tmp", "unix:tmpdir=/tmp", "unix:path=/tmp/a,unknown=x", "unix:path=/tmp/a,guid=invalid",
		"unix:path=/tmp/\xff", "unix:abstract=" + strings.Repeat("a", 4096),
	} {
		if validActivationAddress(address) {
			t.Errorf("accepted invalid address %q", address)
		}
	}
}

// --- Tray model unit tests ---

func TestTrayModelRecoveryAndBounds(t *testing.T) {
	model, err := newTrayModel(context.Background(), desktop.WindowConfig{AppID: "dev.gofastr.tray", Title: "App", Tray: &desktop.Tray{Title: "App"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(model.root.children) != 2 || model.root.children[0].plan.Role != desktop.RoleShow || model.root.children[1].plan.Role != desktop.RoleQuit {
		t.Fatal("missing top-level recovery actions")
	}
	if len(model.argb) == 0 || model.width != 24 || model.height != 24 {
		t.Fatal("title-only tray has no fallback icon")
	}
	deep := desktop.MenuItem{}
	for range 12 {
		deep = desktop.MenuItem{Children: []desktop.MenuItem{deep}}
	}
	for _, tray := range []*desktop.Tray{
		{Title: strings.Repeat("x", trayTextLimit+1)}, {Title: "nul\x00"},
		{Menu: &desktop.Menu{Items: make([]desktop.MenuItem, trayNodeLimit)}},
		{Menu: &desktop.Menu{Items: []desktop.MenuItem{deep}}},
	} {
		if _, err := newTrayModel(context.Background(), desktop.WindowConfig{Tray: tray}); err == nil {
			t.Fatal("unbounded or malformed tray accepted")
		}
	}
}

func TestTrayIconARGB(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 128})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	w, h, argb, err := trayIcon(buf.Bytes())
	if err != nil || w != 1 || h != 1 || !bytes.Equal(argb, []byte{128, 200, 100, 50}) {
		t.Fatalf("ARGB=%v size=%dx%d err=%v", argb, w, h, err)
	}
	for _, data := range [][]byte{[]byte("not png"), make([]byte, trayIconLimit+1), buf.Bytes()[:12]} {
		if _, _, _, err := trayIcon(data); err == nil {
			t.Fatal("invalid icon accepted")
		}
	}
}

func TestTrayIconIsShrunkToTheBusLimit(t *testing.T) {
	for _, c := range []struct{ w, h, wantW, wantH int }{{512, 512, 256, 256}, {1024, 256, 256, 64}, {256, 256, 256, 256}, {1024, 1, 256, 1}} {
		img := image.NewNRGBA(image.Rect(0, 0, c.w, c.h))
		for i := range img.Pix {
			img.Pix[i] = 255
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		w, h, argb, err := trayIcon(buf.Bytes())
		if err != nil || w != c.wantW || h != c.wantH || len(argb) != w*h*4 || bytes.Count(argb, []byte{255}) != len(argb) {
			t.Errorf("%dx%d: got %dx%d with %d bytes, %v; want %dx%d opaque white", c.w, c.h, w, h, len(argb), err, c.wantW, c.wantH)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, trayIconSource+1, 1))); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := trayIcon(buf.Bytes()); err == nil {
		t.Error("an icon wider than the decode limit was accepted")
	}
}

func TestTrayItemIsMatchesEveryWatcherSpelling(t *testing.T) {
	const kde, free = "org.kde.StatusNotifierWatcher", "org.freedesktop.StatusNotifierWatcher"
	for _, c := range []struct {
		watcher, entry string
		want           bool
	}{
		{kde, ":1.42" + trayPath, true}, {kde, ":1.42@" + trayPath, true}, {free, ":1.42", true},
		{kde, ":1.42", false}, {kde, ":1.4" + trayPath, false}, {kde, ":1.42@/other", false}, {free, ":1.42" + trayPath, false}, {kde, "", false},
	} {
		if got := trayItemIs(c.watcher, c.entry, ":1.42"); got != c.want {
			t.Errorf("trayItemIs(%s, %q) = %v, want %v", c.watcher, c.entry, got, c.want)
		}
	}
}

func TestTrayRecoveryState(t *testing.T) {
	b := newTrayBroker(&trayModel{}, nil, nil)
	b.setAvailable(false)
	if len(b.recovery) != 0 {
		t.Fatal("initial no-host was a loss")
	}
	b.setAvailable(true)
	if !b.available.Load() {
		t.Fatal("host not available")
	}
	b.setAvailable(false)
	if b.available.Load() || len(b.recovery) != 1 {
		t.Fatal("host loss did not queue recovery")
	}
	b.setAvailable(false)
	if len(b.recovery) != 1 {
		t.Fatal("recovery queue unbounded")
	}
	b.stopping.Store(true)
	b.setAvailable(true)
	if b.available.Load() {
		t.Fatal("stale proof resurrected stopped tray")
	}
	for range 16 {
		if b.enqueue(trayAction{}) {
			t.Fatal("stopped broker accepted action")
		}
	}
	b.stopping.Store(false)
	for range 16 {
		if !b.enqueue(trayAction{}) {
			t.Fatal("bounded queue rejected capacity")
		}
	}
	if b.enqueue(trayAction{}) {
		t.Fatal("unbounded action queue")
	}
}

func TestTrayRecoveryRetries(t *testing.T) {
	var tries atomic.Int32
	revealed := make(chan struct{}, 1)
	b := newTrayBroker(&trayModel{}, nil, func() bool {
		if tries.Add(1) == 1 {
			return false
		}
		revealed <- struct{}{}
		return true
	})
	go b.deliver()
	defer close(b.stop)
	b.setAvailable(true)
	b.setAvailable(false)
	select {
	case <-revealed:
	case <-time.After(time.Second):
		t.Fatal("recovery lost")
	}
	if tries.Load() != 2 {
		t.Fatalf("recovery tries=%d", tries.Load())
	}
}

func TestTrayCallbackPanicContained(t *testing.T) {
	var actions, recoveries atomic.Int32
	completed := make(chan struct{}, 1)
	b := newTrayBroker(&trayModel{}, func(trayAction) {
		if actions.Add(1) == 1 {
			panic("fixture action")
		}
		completed <- struct{}{}
	}, func() bool {
		if recoveries.Add(1) == 1 {
			panic("fixture recovery")
		}
		return true
	})
	go b.deliver()
	defer close(b.stop)
	b.setAvailable(true)
	b.setAvailable(false)
	b.enqueue(trayAction{})
	b.enqueue(trayAction{})
	select {
	case <-completed:
	case <-time.After(2 * time.Second):
		t.Fatal("callback panic stopped delivery")
	}
	for deadline := time.Now().Add(time.Second); recoveries.Load() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("panic stopped recovery retry")
		}
	}
}

func TestTrayBlockedCallbackBoundAndRecovery(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	revealed, shown, quit := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	var calls atomic.Int32
	s := New().(*linuxShell)
	s.cfg.OnMenu = func(string) {
		if calls.Add(1) == 1 {
			entered <- struct{}{}
		}
		<-release
	}
	state := &trayWindowState{window: &linuxWindow{shell: s}}
	b := newTrayBroker(&trayModel{}, func(action trayAction) {
		switch action.plan.Role {
		case desktop.RoleShow:
			shown <- struct{}{}
		case desktop.RoleQuit:
			state.action(action)
			quit <- struct{}{}
		default:
			state.action(action)
		}
	}, func() bool { revealed <- struct{}{}; return true })
	go b.deliver()
	defer close(b.stop)
	defer close(release)
	b.enqueue(trayAction{id: "blocked"})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("callback did not start")
	}
	for range 16 {
		if !b.enqueue(trayAction{id: "blocked"}) {
			t.Fatal("queue rejected capacity")
		}
	}
	if b.enqueue(trayAction{id: "blocked"}) {
		t.Fatal("blocked callback did not bound pending actions")
	}
	b.setAvailable(true)
	b.setAvailable(false)
	b.enqueue(trayAction{plan: desktop.MenuItemPlan{Role: desktop.RoleShow}})
	b.enqueue(trayAction{plan: desktop.MenuItemPlan{Role: desktop.RoleQuit}})
	for _, completed := range []<-chan struct{}{revealed, shown, quit} {
		select {
		case <-completed:
		case <-time.After(time.Second):
			t.Fatal("blocked callback suppressed recovery, Show or Quit")
		}
	}
	if calls.Load() != 1 || !s.quitting.Load() || len(b.actions) != 16 {
		t.Fatal("delivery bound mismatch")
	}
}

func TestTrayPrefersDedicatedCallback(t *testing.T) {
	s := New().(*linuxShell)
	var ordinary, tray int
	s.cfg.OnMenu = func(string) { ordinary++ }
	s.cfg.OnTrayMenu = func(string) { tray++ }
	(&trayWindowState{window: &linuxWindow{shell: s}}).action(trayAction{id: "configured"})
	if tray != 1 || ordinary != 0 {
		t.Fatal("tray did not use dedicated callback")
	}
}

func TestTrayStoppedDeliveryDiscardsPending(t *testing.T) {
	var calls atomic.Int32
	for range 64 {
		b := newTrayBroker(&trayModel{}, func(trayAction) { calls.Add(1) }, nil)
		b.enqueue(trayAction{id: "pending"})
		close(b.stop)
		b.deliver()
	}
	if calls.Load() != 0 {
		t.Fatal("stopped tray delivered pending callback")
	}
}
