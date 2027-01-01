package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop/appstate"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func callMethod(t *testing.T, b *Battery, capName, method, input string) (any, error) {
	t.Helper()
	cap, ok := b.reg.lookup(capName)
	if !ok {
		t.Fatalf("no capability %q", capName)
	}
	for _, m := range cap.Methods {
		if m.Name == method {
			return m.Handler(context.Background(), json.RawMessage(input))
		}
	}
	t.Fatalf("no method %q on %q", method, capName)
	return nil, nil
}

func quoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func assertErrCode(t *testing.T, err error, want string) {
	t.Helper()
	var de *Error
	if !errors.As(err, &de) || de.Code != want {
		t.Fatalf("err = %v, want *Error with code %q", err, want)
	}
}

func mustWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
		t.Fatal(err)
	}
}

func markReadyForWindows(b *Battery, win *fakeWindow) {
	b.windowMu.Lock()
	defer b.windowMu.Unlock()
	b.window = win
	b.windows["main"] = win
	b.addr = "127.0.0.1:9"
}

func TestOpenWindowValidatesPath(t *testing.T) {
	b, _ := newTestBattery(t)
	for _, bad := range []string{"", "notes", "//x", "/a/../b", "http://x/y", "/a\n"} {
		_, err := b.OpenWindow(WindowSpec{Path: bad})
		assertErrCode(t, err, CodeInvalidInput)
	}
}

func TestOpenWindowBeforeRunUnsupported(t *testing.T) {
	b, _ := newTestBattery(t)
	_, err := b.OpenWindow(WindowSpec{Path: "/settings"})
	assertErrCode(t, err, CodeUnsupported)
}

func windowIDs(ws []Window) []string {
	ids := make([]string, len(ws))
	for i, w := range ws {
		ids[i] = w.ID()
	}
	return ids
}

func TestOpenWindowDedupesByPathAndFocuses(t *testing.T) {
	b, shell := newTestBattery(t)
	markReadyForWindows(b, &fakeWindow{id: "main", title: "Test"})

	w1, err := b.OpenWindow(WindowSpec{Path: "/settings"})
	if err != nil || w1.ID() != "w2" {
		t.Fatalf("first open = (%v, %v), want w2", w1, err)
	}
	if calls := shell.openWindowCallsList(); len(calls) != 1 || calls[0].id != "w2" || calls[0].url != "http://127.0.0.1:9/settings" {
		t.Fatalf("shell OpenWindow calls = %+v", calls)
	}
	w2, err := b.OpenWindow(WindowSpec{Path: "/settings"})
	if err != nil || w2 != w1 || len(shell.openWindowCallsList()) != 1 || w1.(*fakeWindow).focusCount() != 1 {
		t.Fatalf("dedupe open failed: w2=%v err=%v calls=%d focus=%d", w2, err, len(shell.openWindowCallsList()), w1.(*fakeWindow).focusCount())
	}
	w3, err := b.OpenWindow(WindowSpec{Path: "/other"})
	if err != nil || w3.ID() != "w3" {
		t.Fatalf("second secondary = (%v, %v), want w3", w3, err)
	}
	if ids := windowIDs(b.Windows()); !slices.Equal(ids, []string{"main", "w2", "w3"}) {
		t.Fatalf("Windows ids = %v, want [main w2 w3]", ids)
	}
	b.handleWindowClosed("w2")
	if ids := windowIDs(b.Windows()); !slices.Equal(ids, []string{"main", "w3"}) {
		t.Fatalf("Windows after close = %v, want [main w3]", ids)
	}
	if w4, err := b.OpenWindow(WindowSpec{Path: "/settings"}); err != nil || w4.ID() != "w4" {
		t.Fatalf("re-open after close = (%v, %v), want w4", w4, err)
	}
}

func TestOpenSettings(t *testing.T) {
	b, shell := newTestBattery(t)
	_, err := b.OpenSettings(context.Background())
	assertErrCode(t, err, CodeUnsupported)

	b2 := New(Config{
		ID: "settings.example.app", Title: "Settings App", Shell: shell, Logger: testLogger(t),
		Settings: &WindowSpec{Path: "/settings", Width: 520, Height: 460},
	})
	b2.grants = newMemGrantStore()
	markReadyForWindows(b2, &fakeWindow{id: "main"})
	w, err := b2.OpenSettings(context.Background())
	if err != nil || w.ID() != "settings" {
		t.Fatalf("OpenSettings = (%v, %v)", w, err)
	}
	calls := shell.openWindowCallsList()
	if len(calls) != 1 || calls[0].id != "settings" || !strings.HasSuffix(calls[0].url, "/settings") || calls[0].spec.Title != "Settings" {
		t.Fatalf("shell calls = %+v", calls)
	}
}

func TestWindowsCapabilityEdges(t *testing.T) {
	b, _ := newTestBattery(t)
	markReadyForWindows(b, &fakeWindow{id: "main", title: "Test"})

	for _, tc := range []struct {
		method, in string
		want       string
	}{
		{"close", `{"id":"main"}`, CodeInvalidInput},
		{"focus", `{"id":"nope"}`, CodeNotFound},
		{"close", `{"id":"nope"}`, CodeNotFound},
		{"open", `{"path":"http://evil/x"}`, CodeInvalidInput},
		{"openSettings", `{}`, CodeUnsupported},
	} {
		_, err := callMethod(t, b, "windows", tc.method, tc.in)
		assertErrCode(t, err, tc.want)
	}
	res, err := callMethod(t, b, "windows", "open", `{"path":"/two","title":"Two"}`)
	if err != nil || res.(windowsOpenOutput).ID != "w2" {
		t.Fatalf("open = (%+v, %v)", res, err)
	}
	list, err := callMethod(t, b, "windows", "list", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	wins := list.(windowsListOutput).Windows
	if len(wins) != 2 || wins[0].ID != "main" || wins[1].ID != "w2" || wins[1].Title != "Two" {
		t.Fatalf("windows.list = %+v", wins)
	}
	if _, err := callMethod(t, b, "windows", "close", `{"id":"w2"}`); err != nil {
		t.Fatal(err)
	}
	list, _ = callMethod(t, b, "windows", "list", `{}`)
	if len(list.(windowsListOutput).Windows) != 1 {
		t.Fatalf("windows after close = %+v", list)
	}
}

func TestTrayCapabilityWithoutTray(t *testing.T) {
	b, _ := newTestBattery(t)
	_, err := callMethod(t, b, "tray", "setTitle", `{"title":"x"}`)
	assertErrCode(t, err, CodeUnsupported)
}

func TestTraySetTitleThroughBattery(t *testing.T) {
	shell := newFakeShell()
	b := New(Config{ID: "tray.example.app", Shell: shell, Logger: testLogger(t), Tray: &Tray{Title: "Notes"}})
	b.grants = newMemGrantStore()
	if err := b.SetTrayTitle("Two notes"); err != nil || shell.trayTitleNow() != "Two notes" {
		t.Fatalf("SetTrayTitle = %v, title=%q", err, shell.trayTitleNow())
	}
}

func TestRunWiresSettingsAndTray(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	site := appui.NewApp("SettingsE2E")
	site.Register("/", e2eScreen{}, containerLayout("public"))
	shell := newFakeShell()
	b := New(Config{
		ID: "wiring.example.app", Title: "Wiring", Shell: shell, Logger: testLogger(t),
		Settings: &WindowSpec{Path: "/settings", Title: "Settings", Width: 300, Height: 200},
		Tray: &Tray{Title: "Wire", Menu: &Menu{Items: []MenuItem{
			{Title: testPhrase("Show Wiring"), Role: RoleShow}, {Role: RoleQuit},
		}}},
	})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "wiring"}))
	app.Mount(uihost.New(site))
	app.RegisterBattery(b)

	runErr := make(chan error, 1)
	go func() { runErr <- b.Run(app) }()
	waitFor(t, "shell.Run to start", func() bool { _, ok := shell.config(); return ok })
	cfg, _ := shell.config()
	if cfg.OnTrayMenu == nil || cfg.AppID != "wiring.example.app" || cfg.Tray == nil || cfg.Tray.Title != "Wire" ||
		cfg.Tray.Menu == nil || len(cfg.Tray.Menu.Items) != 2 || cfg.Tray.Menu.Items[0].Role != RoleShow {
		t.Fatalf("unexpected WindowConfig: %+v", cfg)
	}
	waitFor(t, "tray announce", func() bool { return shell.trayTitleNow() == "Wire" })
	cfg.OnSettings(context.Background())
	waitFor(t, "settings window to open", func() bool { return len(shell.openWindowCallsList()) == 1 })
	call := shell.openWindowCallsList()[0]
	if call.id != "settings" || !strings.HasPrefix(call.url, "http://127.0.0.1:") || !strings.HasSuffix(call.url, "/settings") {
		t.Fatalf("settings open call = %+v", call)
	}
	select {
	case err := <-runErr:
		t.Fatalf("Run returned early: %v", err)
	default:
	}
	shell.Quit()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after Quit")
	}
}

type windowWithCloseState struct {
	Window
	closed bool
}

func (w windowWithCloseState) IsClosed() bool { return w.closed }

func TestOpenWindowReplacesAClosedRegistration(t *testing.T) {
	b, fake := newTestBattery(t)
	b.addr, b.nextWinNum = "127.0.0.1:1", 2
	b.windows["w2"], b.winOrder, b.winPaths["/two"] = windowWithCloseState{Window: &fakeWindow{id: "w2"}, closed: true}, []string{"w2"}, "w2"
	w, err := b.OpenWindow(WindowSpec{Path: "/two"})
	if err != nil || w.ID() != "w3" || len(fake.openWindowCalls) != 1 {
		t.Fatalf("reopen closed = (%v, %v) calls=%d", w, err, len(fake.openWindowCalls))
	}
	if _, ok := b.windows["w2"]; ok {
		t.Fatal("closed registration was kept")
	}
}

func TestHandleWindowClosedKeepsRegistrationForOpenWindow(t *testing.T) {
	b, _ := newTestBattery(t)
	w := windowWithCloseState{Window: &fakeWindow{id: "w2", title: "Settings"}}
	b.windows["w2"], b.winOrder, b.winPaths["/settings"] = w, []string{"w2"}, "w2"
	b.handleWindowClosed("w2")
	if b.windows["w2"] != w || b.winPaths["/settings"] != "w2" || !slices.Equal(b.winOrder, []string{"w2"}) {
		t.Fatalf("open window registration disturbed: wins=%v paths=%v order=%v", b.windows, b.winPaths, b.winOrder)
	}
}

func TestClipboardCapability(t *testing.T) {
	b, shell := newTestBattery(t)
	if _, err := callMethod(t, b, "clipboard", "writeText", `{"text":"copy me"}`); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(shell.clipWritesList(), []string{"copy me"}) {
		t.Fatalf("writes = %v", shell.clipWritesList())
	}
	shell.mu.Lock()
	shell.clipText = "from shell"
	shell.mu.Unlock()
	if res, err := callMethod(t, b, "clipboard", "readText", `{}`); err != nil || res.(clipboardTextOutput).Text != "from shell" {
		t.Fatalf("read = (%+v, %v)", res, err)
	}
	cap, _ := b.reg.lookup("clipboard")
	perms := map[string]string{}
	for _, m := range cap.Methods {
		perms[m.Name] = m.Permission
	}
	if perms["readText"] != "clipboard:read" || perms["writeText"] != "clipboard:write" {
		t.Fatalf("clipboard permissions = %v", perms)
	}
}

func TestDialogsReturnedPathsBecomeReadable(t *testing.T) {
	b, shell := newTestBattery(t)
	picked := filepath.Join(t.TempDir(), "picked.txt")
	mustWrite(t, picked, "picked content")
	shell.openFileResult = []string{picked}
	res, err := callMethod(t, b, "dialogs", "openFile", `{}`)
	if err != nil || !slices.Equal(res.(dialogPathsOutput).Paths, []string{picked}) {
		t.Fatalf("openFile = (%+v, %v)", res, err)
	}
	if data, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(picked)+`}`); err != nil || data.(fsTextOutput).Text != "picked content" {
		t.Fatalf("readText = (%+v, %v)", data, err)
	}
}

func TestDialogsCancelIsCancelledCode(t *testing.T) {
	b, shell := newTestBattery(t)
	shell.saveFileErr = ErrCancelled
	_, err := callMethod(t, b, "dialogs", "saveFile", `{"defaultName":"x.txt"}`)
	assertErrCode(t, err, CodeCancelled)
}

func TestDialogsAnswerTheCleanPath(t *testing.T) {
	b, shell := newTestBattery(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "picked.txt"), "x")
	shell.openFileResult = []string{dir + "/./picked.txt"}
	res, err := callMethod(t, b, "dialogs", "openFile", `{}`)
	if err != nil || !slices.Equal(res.(dialogPathsOutput).Paths, []string{filepath.Join(dir, "picked.txt")}) {
		t.Fatalf("openFile = (%+v, %v)", res, err)
	}
}

func TestFolderListIsCapped(t *testing.T) {
	dir := t.TempDir()
	for i := range fsListLimit + 1 {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if out, ferr := listFolder(root, "."); ferr != nil || len(out.Entries) != fsListLimit || !out.Truncated {
		t.Fatalf("listFolder = (%d, trunc=%v, err=%v)", len(out.Entries), out.Truncated, ferr)
	}
}

func TestFSPathOutsideAllowListRefused(t *testing.T) {
	b, _ := newTestBattery(t)
	other := filepath.Join(t.TempDir(), "other.txt")
	mustWrite(t, other, "x")
	_, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(other)+`}`)
	assertErrCode(t, err, CodeDenied)
	if strings.Contains(err.Error(), other) {
		t.Fatalf("denial echoes path: %v", err)
	}
}

func TestFSDotDotTraversalRefused(t *testing.T) {
	b, _ := newTestBattery(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "target.txt"), "secret")
	if err := b.AllowPath(filepath.Join(dir, "start.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(filepath.Join(dir, "start.txt", "..", "target.txt"))+`}`); err == nil {
		t.Fatal("traversal read succeeded")
	}
}

func TestFSSymlinkSwappedAfterAllowPathRefused(t *testing.T) {
	dir := t.TempDir()
	real1, real2, link := filepath.Join(dir, "real1.txt"), filepath.Join(dir, "real2.txt"), filepath.Join(dir, "link.txt")
	mustWrite(t, real1, "data")
	mustWrite(t, real2, "data")
	if err := os.Symlink(real1, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	b, _ := newTestBattery(t)
	if err := b.AllowPath(link); err != nil {
		t.Fatal(err)
	}
	if _, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(link)+`}`); err != nil {
		t.Fatalf("read before swap: %v", err)
	}
	os.Remove(link)
	if err := os.Symlink(real2, link); err != nil {
		t.Fatal(err)
	}
	if _, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(link)+`}`); err == nil {
		t.Fatal("read through swapped symlink succeeded")
	}
}

func TestFSWriteCreates0600AndRoundTrips(t *testing.T) {
	b, _ := newTestBattery(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "note.txt")
	if err := b.AllowPath(target); err != nil {
		t.Fatal(err)
	}
	for _, txt := range []string{"hello", "again"} {
		if _, err := callMethod(t, b, "fs", "writeText", `{"path":`+quoteJSON(target)+`,"text":`+quoteJSON(txt)+`}`); err != nil {
			t.Fatal(err)
		}
		filepermtest.AssertOwnerOnly(t, target, 0o600)
	}
	if res, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(target)+`}`); err != nil || res.(fsTextOutput).Text != "again" {
		t.Fatalf("round-trip = (%+v, %v)", res, err)
	}
	if st, err := callMethod(t, b, "fs", "stat", `{"path":`+quoteJSON(target)+`}`); err != nil || st.(fsStatOutput).Size != 5 || st.(fsStatOutput).IsDir {
		t.Fatalf("stat = (%+v, %v)", st, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatalf("stray files after write: %v", entries)
	}
}

func TestFSOversizeReadRefused(t *testing.T) {
	b, _ := newTestBattery(t)
	big := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(big, make([]byte, fsReadLimit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := b.AllowPath(big); err != nil {
		t.Fatal(err)
	}
	_, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(big)+`}`)
	assertErrCode(t, err, CodeInvalidInput)
}

func TestFSAllowPathRequiresAbsolute(t *testing.T) {
	b, _ := newTestBattery(t)
	if err := b.AllowPath("relative/path.txt"); err == nil {
		t.Fatal("relative path accepted")
	}
}

func TestFSWriteTextDoesNotFollowALink(t *testing.T) {
	dir := t.TempDir()
	victim, link := filepath.Join(dir, "victim.txt"), filepath.Join(dir, "note.txt")
	mustWrite(t, victim, "keep")
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	b, _ := newTestBattery(t)
	if err := b.AllowPath(link); err != nil {
		t.Fatal(err)
	}
	if _, err := callMethod(t, b, "fs", "writeText", `{"path":`+quoteJSON(link)+`,"text":"ours"}`); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Fatalf("writeText followed link: target=%q", got)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("link not replaced by regular file: %v %v", info, err)
	}
}

func TestNotificationsCapabilityValidation(t *testing.T) {
	b, shell := newTestBattery(t)
	if _, err := callMethod(t, b, "notifications", "show", `{"title":"Saved","body":"your note"}`); err != nil {
		t.Fatal(err)
	}
	if got := shell.notified(); len(got) != 1 || got[0].Title != "Saved" || got[0].Body != "your note" {
		t.Fatalf("notified = %+v", got)
	}
	for _, bad := range []string{
		`{"body":"no title"}`,
		`{"title":"` + strings.Repeat("a", 201) + `"}`,
		`{"title":"t","body":"` + strings.Repeat("a", 2001) + `"}`,
	} {
		_, err := callMethod(t, b, "notifications", "show", bad)
		assertErrCode(t, err, CodeInvalidInput)
	}
	if cap, _ := b.reg.lookup("notifications"); cap.Methods[0].Permission != "notifications:show" {
		t.Fatalf("permission = %q", cap.Methods[0].Permission)
	}
}

func TestWindowCapabilityMethods(t *testing.T) {
	b, _ := newTestBattery(t)
	win := &fakeWindow{title: "Original"}
	setMainWindow(b, win)
	if res, err := callMethod(t, b, "window", "title", `{}`); err != nil || res.(windowTitleOutput).Title != "Original" {
		t.Fatalf("title = (%+v, %v)", res, err)
	}
	if _, err := callMethod(t, b, "window", "setTitle", `{"title":"Notes — demo"}`); err != nil || win.Title() != "Notes — demo" {
		t.Fatalf("setTitle failed: %v %q", err, win.Title())
	}
	if _, err := callMethod(t, b, "window", "setTitle", `{"title":""}`); err == nil {
		t.Fatal("empty title accepted")
	}
	res, err := callMethod(t, b, "window", "snapshot", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if png, err := base64.StdEncoding.DecodeString(res.(windowSnapshotOutput).PNG); err != nil || string(png) != string(png1x1) {
		t.Fatalf("snapshot mismatch: %v", err)
	}
}

func TestWindowSnapshotBeforeWindowUnsupported(t *testing.T) {
	b, _ := newTestBattery(t)
	for _, m := range []string{"snapshot", "title"} {
		_, err := callMethod(t, b, "window", m, `{}`)
		assertErrCode(t, err, CodeUnsupported)
	}
}

func TestFilterPatternsForms(t *testing.T) {
	for _, tc := range []struct{ extensions, want []string }{
		{nil, []string{"*"}},
		{[]string{"png", ".jpg", "tar.gz"}, []string{"*.png", "*.jpg", "*.tar.gz"}},
		{[]string{"*", "txt"}, []string{"*", "*.txt"}},
		{[]string{"  png  "}, []string{"*.png"}},
	} {
		if got, err := FilterPatterns(tc.extensions); err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q = %q, %v; want %q", tc.extensions, got, err, tc.want)
		}
	}
	for _, ext := range []string{"", ".", "../txt", "a/b", `a\b`, "t?xt", "[abc]", "p*ng", "a\x00b", "txt;*.exe", "txt;exe", "\xff"} {
		_, err := FilterPatterns([]string{ext})
		assertErrCode(t, err, CodeInvalidInput)
	}
}

func TestCheckFileDialogRefuses(t *testing.T) {
	ok := OpenOptions{Filters: []FileFilter{{Name: "Text", Extensions: []string{"txt"}}}}
	if got, err := CheckFileDialog(ok, "notes.txt"); err != nil || !reflect.DeepEqual(got, [][]string{{"*.txt"}}) {
		t.Fatalf("CheckFileDialog = %q, %v", got, err)
	}
	for name, tc := range map[string]struct {
		opts        OpenOptions
		defaultName string
	}{
		"NUL in filter name": {OpenOptions{Filters: []FileFilter{{Name: "Te\x00xt", Extensions: []string{"txt"}}}}, ""},
		"bad extension":      {OpenOptions{Filters: []FileFilter{{Name: "Text", Extensions: []string{"txt;*.exe"}}}}, ""},
		"NUL in name":        {OpenOptions{}, "a\x00.txt"},
		"slash in name":      {OpenOptions{}, "dir/a.txt"},
		"backslash in name":  {OpenOptions{}, `dir\a.txt`},
		"invalid UTF-8 name": {OpenOptions{}, "\xff.txt"},
	} {
		if _, err := CheckFileDialog(tc.opts, tc.defaultName); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestCheckFileManagerPath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	mustWrite(t, file, "x")
	for _, tc := range []struct {
		name, path string
		folder     bool
		want, code string
	}{
		{"file", dir + "/./a.txt", false, file, ""},
		{"folder revealed", dir, false, dir, ""},
		{"folder shown", dir + "/", true, dir, ""},
		{"relative", "a.txt", false, "", CodeInvalidInput},
		{"NUL", dir + "/a\x00.txt", false, "", CodeInvalidInput},
		{"not UTF-8", dir + "/\xff", false, "", CodeInvalidInput},
		{"missing file", dir + "/none", false, "", CodeNotFound},
		{"missing folder", dir + "/none", true, "", CodeNotFound},
		{"file shown as a folder", file, true, "", CodeInvalidInput},
	} {
		got, err := CheckFileManagerPath(tc.path, tc.folder)
		code := ""
		if de, ok := err.(*Error); ok {
			code = de.Code
		} else if err != nil {
			t.Errorf("%s: %T, want *Error", tc.name, err)
		}
		if got != tc.want || code != tc.code {
			t.Errorf("%s: %q %q, want %q %q", tc.name, got, code, tc.want, tc.code)
		}
	}
}

func showCode(t *testing.T, b *Battery, method, path string) string {
	t.Helper()
	_, err := callMethod(t, b, "fs", method, `{"path":`+quoteJSON(path)+`}`)
	if err == nil {
		return ""
	}
	var de *Error
	if !errors.As(err, &de) {
		t.Fatalf("%s: %T, want *Error", method, err)
	}
	return de.Code
}

func TestFSShowsOnlyGrantedPaths(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	picked, outside := filepath.Join(dir, "picked"), filepath.Join(dir, "outside")
	inside, saved, link := filepath.Join(picked, "sub"), filepath.Join(outside, "saved.txt"), filepath.Join(picked, "link")
	b, shell := newTestBattery(t)
	if err := errors.Join(os.MkdirAll(inside, 0o700), os.Mkdir(outside, 0o700), os.WriteFile(saved, []byte("x"), 0o600),
		b.AllowFolder(picked), b.AllowPath(saved)); err != nil {
		t.Fatal(err)
	}
	calls := []struct{ method, path, code string }{
		{"reveal", outside, CodeDenied}, {"showFolder", outside, CodeDenied},
		{"reveal", picked + "/none", CodeNotFound}, {"reveal", picked + "/../outside", CodeDenied},
		{"showFolder", saved, CodeInvalidInput}, {"reveal", "", CodeInvalidInput},
		{"reveal", saved, ""}, {"reveal", inside, ""}, {"showFolder", picked, ""}, {"showFolder", inside, ""},
	}
	if os.Symlink(outside, link) == nil {
		calls = append(calls, struct{ method, path, code string }{"reveal", link, CodeDenied}, struct{ method, path, code string }{"showFolder", link, CodeDenied})
	}
	for _, c := range calls {
		if got := showCode(t, b, c.method, c.path); got != c.code {
			t.Errorf("%s %s = %q, want %q", c.method, c.path, got, c.code)
		}
	}
	if want := []string{"reveal " + saved, "reveal " + inside, "folder " + picked, "folder " + inside}; !slices.Equal(shell.shown, want) {
		t.Errorf("shown = %q, want %q", shell.shown, want)
	}
	shell.showErr = &Error{Code: CodeUnsupported, Message: "no file manager"}
	if got := showCode(t, b, "reveal", saved); got != CodeUnsupported {
		t.Errorf("reveal with no file manager = %q, want unsupported", got)
	}
}

func assertFSDenied(t *testing.T, b *Battery, method, path string) {
	t.Helper()
	input := `{"path":` + quoteJSON(path) + `}`
	if method == "writeText" {
		input = `{"path":` + quoteJSON(path) + `,"text":"changed"}`
	}
	_, err := callMethod(t, b, "fs", method, input)
	assertErrCode(t, err, CodeDenied)
}

func TestFolderPickGrantsReadUnderIt(t *testing.T) {
	b, shell := newTestBattery(t)
	folder, outside := filepath.Join(t.TempDir(), "picked"), t.TempDir()
	mustWrite(t, filepath.Join(folder, "child.txt"), "private")
	mustWrite(t, filepath.Join(folder, "sub", "deep.txt"), "deep")
	mustWrite(t, filepath.Join(outside, "secret.txt"), "secret")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(folder, "out")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := errors.Join(os.Symlink(outside, filepath.Join(folder, "updir")), os.Symlink("child.txt", filepath.Join(folder, "alias"))); err != nil {
		t.Fatal(err)
	}
	shell.folderResult = folder
	if _, err := callMethod(t, b, "dialogs", "openFolder", `{}`); err != nil {
		t.Fatal(err)
	}
	checkFolderReadsAndList(t, b, folder)
	checkFolderDenialsAndSwap(t, b, folder, outside)
}

func checkFolderReadsAndList(t *testing.T, b *Battery, folder string) {
	t.Helper()
	for path, want := range map[string]string{
		filepath.Join(folder, "child.txt"): "private", filepath.Join(folder, "sub", "deep.txt"): "deep", filepath.Join(folder, "alias"): "private",
	} {
		if res, err := callMethod(t, b, "fs", "readText", `{"path":`+quoteJSON(path)+`}`); err != nil || res.(fsTextOutput).Text != want {
			t.Errorf("readText %s = %v, %v; want %q", path, res, err, want)
		}
	}
	for _, path := range []string{folder, filepath.Join(folder, "sub", "deep.txt")} {
		if _, err := callMethod(t, b, "fs", "stat", `{"path":`+quoteJSON(path)+`}`); err != nil {
			t.Errorf("stat %s: %v", path, err)
		}
	}
	res, err := callMethod(t, b, "fs", "list", `{"path":`+quoteJSON(folder)+`}`)
	if err != nil {
		t.Fatalf("list picked folder: %v", err)
	}
	got, _ := json.Marshal(res)
	want := `{"entries":[{"name":"alias","isDir":false},{"name":"child.txt","isDir":false},{"name":"out","isDir":false},{"name":"sub","isDir":true},{"name":"updir","isDir":false}],"truncated":false}`
	if string(got) != want {
		t.Errorf("list = %s\nwant   %s", got, want)
	}
	if _, err := callMethod(t, b, "fs", "list", `{"path":`+quoteJSON(filepath.Join(folder, "sub"))+`}`); err != nil {
		t.Errorf("list subfolder: %v", err)
	}
}

func checkFolderDenialsAndSwap(t *testing.T, b *Battery, folder, outside string) {
	t.Helper()
	mustWrite(t, filepath.Join(filepath.Dir(folder), "sibling.txt"), "sibling")
	for _, tc := range []struct{ method, path string }{
		{"readText", filepath.Join(folder, "out")},
		{"readText", filepath.Join(folder, "updir", "secret.txt")},
		{"readText", folder + "/sub/../child.txt"},
		{"readText", filepath.Join(filepath.Dir(folder), "sibling.txt")},
		{"stat", filepath.Join(folder, "updir", "secret.txt")},
		{"stat", filepath.Dir(folder)},
		{"list", filepath.Join(folder, "updir")},
		{"list", filepath.Dir(folder)},
		{"list", outside},
		{"writeText", filepath.Join(folder, "child.txt")},
		{"writeText", filepath.Join(folder, "new.txt")},
	} {
		assertFSDenied(t, b, tc.method, tc.path)
	}
	if data, err := os.ReadFile(filepath.Join(folder, "child.txt")); err != nil || string(data) != "private" {
		t.Fatalf("child changed: %q (%v)", data, err)
	}
	if err := errors.Join(os.Rename(folder, folder+".moved"), os.Symlink(outside, folder)); err != nil {
		t.Fatal(err)
	}
	assertFSDenied(t, b, "readText", filepath.Join(folder, "secret.txt"))
}

func TestListNeedsAFolderPick(t *testing.T) {
	b, _ := newTestBattery(t)
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "a.txt"), "a")
	if err := b.AllowPath(dir); err != nil {
		t.Fatal(err)
	}
	assertFSDenied(t, b, "list", dir)
}

func TestFolderPickRefusesARelativeLinkOut(t *testing.T) {
	b, shell := newTestBattery(t)
	parent := t.TempDir()
	folder := filepath.Join(parent, "picked")
	mustWrite(t, filepath.Join(folder, "child.txt"), "private")
	mustWrite(t, filepath.Join(parent, "escape.txt"), "secret")
	if err := os.Symlink(filepath.Join("..", "escape.txt"), filepath.Join(folder, "up")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	shell.folderResult = folder
	if _, err := callMethod(t, b, "dialogs", "openFolder", `{}`); err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"readText", "list"} {
		_, err := callMethod(t, b, "fs", m, `{"path":`+quoteJSON(filepath.Join(folder, "up"))+`}`)
		if refusal, ok := err.(*Error); !ok || refusal.Code != CodeDenied || refusal.Message != errPathNotAllowed.Message {
			t.Fatalf("%s through relative link = %v, want fixed denial %q", m, err, errPathNotAllowed.Message)
		}
	}
}

func TestFSErrorsNeverEchoThePath(t *testing.T) {
	const secret = "/Users/someone/secret-project/notes.txt"
	for name, cause := range map[string]error{
		"not exist":  &fs.PathError{Op: "open", Path: secret, Err: fs.ErrNotExist},
		"permission": &fs.PathError{Op: "open", Path: secret, Err: fs.ErrPermission},
		"other":      &fs.PathError{Op: "read", Path: secret, Err: errors.New("input/output error")},
	} {
		for fn, got := range map[string]*Error{"fsError": fsError(cause), "folderError": folderError(cause)} {
			want := map[string]string{"not exist": "path does not exist", "permission": "path is not accessible", "other": InternalErrorMsg}[name]
			if fn == "folderError" && name == "other" {
				want = errPathNotAllowed.Message
			}
			if got.Message != want || strings.Contains(got.Message, "secret") {
				t.Errorf("%s(%s) = %q, want %q", fn, name, got.Message, want)
			}
		}
	}
}

func TestSaveTargetUnderALinkedDirIsWritable(t *testing.T) {
	b, _ := newTestBattery(t)
	base := t.TempDir()
	realDir, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	target := filepath.Join(link, "new.txt")
	if err := b.AllowPath(target); err != nil {
		t.Fatal(err)
	}
	if _, err := callMethod(t, b, "fs", "writeText", `{"path":`+quoteJSON(target)+`,"text":"saved"}`); err != nil {
		t.Fatalf("save target under symlinked dir refused: %v", err)
	}
}

func TestFSWriteStaysInsideTheGrant(t *testing.T) {
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allow, out := filepath.Join(d, "allow"), filepath.Join(d, "out")
	if err := errors.Join(os.MkdirAll(allow, 0o700), os.MkdirAll(filepath.Join(out, "sub"), 0o700)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(out, "sub"), filepath.Join(allow, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	b, shell := newTestBattery(t)
	note, later := filepath.Join(allow, "note.txt"), filepath.Join(allow, "later", "n.txt")
	if err := errors.Join(b.AllowPath(note), b.AllowPath(later)); err != nil {
		t.Fatal(err)
	}
	assertFSDenied(t, b, "writeText", allow+"/link/../note.txt")
	assertFSDenied(t, b, "writeText", allow+"//note.txt")
	if err := os.Symlink(out, filepath.Join(allow, "later")); err != nil {
		t.Fatal(err)
	}
	assertFSDenied(t, b, "writeText", later)
	for _, leaked := range []string{filepath.Join(out, "note.txt"), filepath.Join(out, "n.txt")} {
		if _, err := os.Stat(leaked); err == nil {
			t.Errorf("write escaped to %s", leaked)
		}
	}
	checkCleanDialogGrantRoundTrip(t, b, shell, allow, note)
}

func checkCleanDialogGrantRoundTrip(t *testing.T, b *Battery, shell *fakeShell, allow, note string) {
	t.Helper()
	shell.saveFileResult = allow + "//saved.txt"
	res, err := callMethod(t, b, "dialogs", "saveFile", `{}`)
	if err != nil || res.(dialogPathOutput).Path != filepath.Join(allow, "saved.txt") {
		t.Fatalf("saveFile = (%+v, %v)", res, err)
	}
	saved := res.(dialogPathOutput).Path
	if _, err := callMethod(t, b, "fs", "writeText", `{"path":`+quoteJSON(saved)+`,"text":"ok"}`); err != nil {
		t.Fatalf("writeText on dialog path: %v", err)
	}
	shell.openFileResult = []string{allow + "/./saved.txt"}
	if res, err = callMethod(t, b, "dialogs", "openFile", `{}`); err != nil || !slices.Equal(res.(dialogPathsOutput).Paths, []string{saved}) {
		t.Fatalf("openFile = (%+v, %v)", res, err)
	}
	shell.folderResult = allow + "/"
	if res, err = callMethod(t, b, "dialogs", "openFolder", `{}`); err != nil || res.(dialogPathOutput).Path != allow {
		t.Fatalf("openFolder = (%+v, %v)", res, err)
	}
	if _, err := callMethod(t, b, "fs", "stat", `{"path":`+quoteJSON(allow)+`}`); err != nil {
		t.Fatalf("stat on folder: %v", err)
	}
	if _, err := callMethod(t, b, "fs", "writeText", `{"path":`+quoteJSON(note)+`,"text":"ok"}`); err != nil {
		t.Fatalf("writeText on granted path: %v", err)
	}
}

func newCappedWindowBattery(t *testing.T) *Battery {
	t.Helper()
	b, shell := newTestBattery(t)
	shell.openWindows = make(map[string]*fakeWindow)
	b.windowMu.Lock()
	b.addr = "127.0.0.1:1"
	b.windowMu.Unlock()
	return b
}

func TestSecondaryWindowsAreCapped(t *testing.T) {
	b := newCappedWindowBattery(t)
	refusedAt := -1
	for i := range 512 {
		if _, err := b.OpenWindow(WindowSpec{Path: fmt.Sprintf("/n?i=%d", i)}); err != nil {
			refusedAt = i
			break
		}
	}
	if refusedAt < 2 {
		t.Fatalf("refusedAt = %d, want >= 2 and < 512", refusedAt)
	}
}

func TestCappedOpenRefusesTyped(t *testing.T) {
	b := newCappedWindowBattery(t)
	for i := range 512 {
		_, err := b.OpenWindow(WindowSpec{Path: fmt.Sprintf("/n?i=%d", i)})
		if err == nil {
			continue
		}
		de, ok := err.(*Error)
		if !ok || (de.Code != CodeDenied && de.Code != CodeInvalidInput) {
			t.Fatalf("OpenWindow refused with %T (%v)", err, err)
		}
		return
	}
	t.Fatal("no refusal in 512 opens")
}

func TestReopeningSamePathIsIdempotent(t *testing.T) {
	b := newCappedWindowBattery(t)
	for i := range 64 {
		if _, err := b.OpenWindow(WindowSpec{Path: "/settings"}); err != nil {
			t.Fatalf("reopen %d refused: %v", i, err)
		}
	}
	if got := len(b.Windows()); got != 1 {
		t.Fatalf("%d windows for 64 opens of one path, want 1", got)
	}
}

func TestClosedWindowErrorCode(t *testing.T) {
	if ErrWindowClosed.Code != CodeNotFound || ErrWindowClosed.Message != "window is closed" {
		t.Fatalf("ErrWindowClosed = %#v", ErrWindowClosed)
	}
}

func intPtr(n int) *int { return &n }

func testPreferenceDecls() []Preference {
	return []Preference{
		{Key: "work_minutes", Label: testPhrase("Work minutes"), Kind: PreferenceInt, Default: 25, Min: intPtr(1), Max: intPtr(180)},
		{Key: "break_minutes", Label: testPhrase("Break minutes"), Kind: PreferenceInt, Default: 5, Min: intPtr(1), Max: intPtr(60)},
		{Key: "notify_on_done", Label: testPhrase("Notify when a session ends"), Kind: PreferenceBool, Default: true},
		{Key: "sound", Label: testPhrase("Session sound"), Kind: PreferenceChoice, Default: "chime", Choices: []string{"none", "chime", "bell"}},
		{Key: "export_folder", Label: testPhrase("Export folder"), Kind: PreferenceString, Default: ""},
	}
}

func newPrefsBattery(t *testing.T) *Battery {
	t.Helper()
	return New(Config{ID: "prefs.unit.test", Preferences: testPreferenceDecls()})
}

func withStore(t *testing.T, b *Battery) *appstate.Store {
	t.Helper()
	s := appstate.Open(filepath.Join(t.TempDir(), stateFileName), slog.New(slog.NewTextHandler(&strings.Builder{}, nil)))
	b.state.Store(s)
	return s
}

func assertPanicsWith(t *testing.T, fn func(), subs ...string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatal("expected panic")
		}
		msg, _ := r.(string)
		for _, sub := range subs {
			if !strings.Contains(msg, sub) {
				t.Fatalf("panic = %v, want %q", r, sub)
			}
		}
	}()
	fn()
}

func TestNewRejectsBadPreferenceDeclarations(t *testing.T) {
	for _, tc := range []struct {
		name string
		decl Preference
		want string
	}{
		{"bad key", Preference{Key: "1x", Label: testPhrase("L"), Kind: PreferenceBool, Default: true}, "must match"},
		{"dot in key", Preference{Key: "a.b", Label: testPhrase("L"), Kind: PreferenceBool, Default: true}, "must match"},
		{"missing label", Preference{Key: "ok_key", Kind: PreferenceBool, Default: true}, "requires Label"},
		{"unknown kind", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: "float", Default: 1.5}, "unknown kind"},
		{"bool default mismatch", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceBool, Default: 1}, "bool Default"},
		{"int default mismatch", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceInt, Default: "25"}, "int Default"},
		{"string default mismatch", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceString, Default: 5}, "string Default"},
		{"choice without choices", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceChoice, Default: "a"}, "requires Choices"},
		{"choice default not offered", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceChoice, Default: "x", Choices: []string{"a", "b"}}, "not one of Choices"},
		{"choice default wrong type", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceChoice, Default: 1, Choices: []string{"a"}}, "string Default"},
		{"min above max", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceInt, Default: 5, Min: intPtr(10), Max: intPtr(3)}, "greater than Max"},
		{"default below min", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceInt, Default: 0, Min: intPtr(1)}, "below Min"},
		{"default above max", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceInt, Default: 5, Max: intPtr(3)}, "above Max"},
		{"min on bool", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceBool, Default: true, Min: intPtr(1)}, "cannot carry Min or Max"},
		{"choices on string", Preference{Key: "ok_key", Label: testPhrase("L"), Kind: PreferenceString, Default: "a", Choices: []string{"a"}}, "cannot carry Choices"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertPanicsWith(t, func() { New(Config{ID: "prefs.unit.test", Preferences: []Preference{tc.decl}}) }, tc.want, "desktop:")
		})
	}
	assertPanicsWith(t, func() {
		New(Config{ID: "prefs.unit.test", Preferences: append(testPreferenceDecls(), Preference{Key: "sound", Label: testPhrase("Again"), Kind: PreferenceBool, Default: false})})
	}, "duplicate preference key")
}

func TestNewTakesACopyOfDeclarations(t *testing.T) {
	decls := testPreferenceDecls()
	b := New(Config{ID: "prefs.unit.test", Preferences: decls})
	decls[0].Default, decls[0].Min, decls[3].Choices[0] = 999, nil, "hijacked"
	if b.Preferences().Int("work_minutes") != 25 || b.Preferences().Declared()[3].Choices[0] != "none" || b.Preferences().Declared()[0].Min == nil {
		t.Fatal("declarations were aliased by New")
	}
}

func TestPreferencesBeforeRunAnswerDeclaredDefaults(t *testing.T) {
	p := newPrefsBattery(t).Preferences()
	if p.Int("work_minutes") != 25 || !p.Bool("notify_on_done") || p.String("sound") != "chime" || p.String("export_folder") != "" {
		t.Fatal("declared defaults mismatch")
	}
	if all := p.All(); len(all) != 5 || all["notify_on_done"] != true || all["work_minutes"] != 25 {
		t.Fatalf("All = %v", all)
	}
	assertErrCode(t, p.Set("work_minutes", 30), CodeUnsupported)
}

func TestPreferencesReadersPanicOnWrongUse(t *testing.T) {
	p := newPrefsBattery(t).Preferences()
	for _, tc := range []struct {
		name string
		call func()
		want string
	}{
		{"undeclared key", func() { p.Bool("nope") }, "not declared"},
		{"bool reader on int", func() { p.Bool("work_minutes") }, "not bool"},
		{"int reader on choice", func() { p.Int("sound") }, "not int"},
		{"string reader on bool", func() { p.String("notify_on_done") }, "not string"},
	} {
		t.Run(tc.name, func(t *testing.T) { assertPanicsWith(t, tc.call, tc.want) })
	}
}

func TestPreferencesSetCoercesAndRefuses(t *testing.T) {
	b := newPrefsBattery(t)
	withStore(t, b)
	p := b.Preferences()
	if err := errors.Join(p.Set("work_minutes", 30), p.Set("break_minutes", "7"), p.Set("notify_on_done", false), p.Set("sound", "bell")); err != nil {
		t.Fatal(err)
	}
	if p.Int("work_minutes") != 30 || p.Int("break_minutes") != 7 || p.Bool("notify_on_done") || p.String("sound") != "bell" {
		t.Fatal("coerced sets did not stick")
	}
	for _, tc := range []struct {
		key  string
		val  any
		want string
	}{
		{"work_minutes", 0, "at least 1"}, {"work_minutes", 181, "at most 180"},
		{"work_minutes", "soon", "whole number"}, {"work_minutes", 25.5, "whole number"}, {"work_minutes", true, "whole number"},
		{"notify_on_done", "yes", "true or false"}, {"notify_on_done", 1, "true or false"},
		{"sound", "gong", "one of"}, {"sound", 5, "string"}, {"export_folder", 5, "string"},
		{"undeclared", true, "not a declared preference"},
	} {
		var pe *preferenceError
		if err := p.Set(tc.key, tc.val); !errors.As(err, &pe) || pe.key != tc.key || !strings.Contains(pe.reason.Format(pe.params), tc.want) {
			t.Fatalf("Set(%s, %v) = %v, want preferenceError(%s, %q)", tc.key, tc.val, err, tc.key, tc.want)
		}
	}
	if p.Int("work_minutes") != 30 {
		t.Fatal("refusal mutated stored value")
	}
}

func TestSetRawIsAllOrNothing(t *testing.T) {
	b := newPrefsBattery(t)
	withStore(t, b)
	p := b.Preferences()
	var pe *preferenceError
	if _, err := p.setRaw(map[string]json.RawMessage{"work_minutes": json.RawMessage(`40`), "sound": json.RawMessage(`"nope"`)}); !errors.As(err, &pe) || pe.key != "sound" {
		t.Fatalf("setRaw = %v", err)
	}
	if got := p.Int("work_minutes"); got != 25 {
		t.Fatalf("work_minutes after refused batch = %d, want 25", got)
	}
}

func TestPreferencesIgnoreUndeclaredStoredKeys(t *testing.T) {
	b := newPrefsBattery(t)
	s := withStore(t, b)
	if err := s.Set(settingsStateKey, map[string]any{"removed_pref": true, "work_minutes": 45}); err != nil {
		t.Fatal(err)
	}
	p := b.Preferences()
	if p.Int("work_minutes") != 45 {
		t.Fatalf("work_minutes = %d", p.Int("work_minutes"))
	}
	if _, ok := p.All()["removed_pref"]; ok {
		t.Fatal("All answered undeclared key")
	}
	if err := p.Set("sound", "none"); err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if _, err := s.Get(settingsStateKey, &stored); err != nil {
		t.Fatal(err)
	}
	if _, ok := stored["removed_pref"]; !ok {
		t.Fatal("undeclared stored key dropped")
	}
}

func TestStoredValueFailingItsKindFallsBackWithDefault(t *testing.T) {
	b := newPrefsBattery(t)
	s := withStore(t, b)
	p := b.Preferences()
	for _, val := range []any{
		map[string]any{"work_minutes": "tomorrow", "sound": 9},
		map[string]any{"work_minutes": 9999},
		"nonsense",
	} {
		if err := s.Set(settingsStateKey, val); err != nil {
			t.Fatal(err)
		}
		if p.Int("work_minutes") != 25 || p.String("sound") != "chime" {
			t.Fatalf("fallback failed for %v", val)
		}
	}
}

func TestPreferencesSurviveASecondBatteryOnTheSameDataDir(t *testing.T) {
	dir := t.TempDir()
	build := func() *Battery {
		b := New(Config{ID: "prefs.unit.test", Preferences: testPreferenceDecls()})
		b.state.Store(appstate.Open(filepath.Join(dir, stateFileName), nil))
		return b
	}
	first := build()
	if err := errors.Join(first.Preferences().Set("work_minutes", 50), first.State().Flush()); err != nil {
		t.Fatal(err)
	}
	if got := build().Preferences().Int("work_minutes"); got != 50 {
		t.Fatalf("relaunch work_minutes = %d, want 50", got)
	}
}

func TestForgetKeepsTheStableWindowFrames(t *testing.T) {
	s := newWindowStore(appstate.Open(filepath.Join(t.TempDir(), "state.json"), testLogger(t)), testLogger(t))
	for _, id := range []string{MainWindowID, "settings"} {
		s.setFrame(id, Frame{X: 1, Y: 2, Width: 300, Height: 200})
		s.forget(id)
		if s.frameFor(id) == nil {
			t.Fatalf("closing %s forgot its frame", id)
		}
	}
}

func TestWindowStoreStartsFromDefaultsWhenItsStateDoesNotDecode(t *testing.T) {
	state := appstate.Open(filepath.Join(t.TempDir(), "state.json"), testLogger(t))
	if err := state.Set(windowsStateKey, "not a map of windows"); err != nil {
		t.Fatal(err)
	}
	logs := &swapLogCapture{}
	s := newWindowStore(state, slog.New(logs))
	if s.frameFor(MainWindowID) != nil || s.mainPath() != "" {
		t.Fatalf("a state that does not decode gave frame %v and path %q", s.frameFor(MainWindowID), s.mainPath())
	}
	if !strings.Contains(logs.text(), "the stored window state does not decode") || !strings.Contains(logs.text(), "key=windows") {
		t.Fatalf("log = %q", logs.text())
	}
	s.setFrame("", Frame{Width: 300, Height: 200})
	if got, _, _ := appstate.Get[string](state, windowsStateKey); got != "not a map of windows" {
		t.Fatalf("a frame for no window rewrote the state to %q", got)
	}
	s.setFrame(MainWindowID, Frame{Width: 300, Height: 200})
	if f := s.frameFor(MainWindowID); f == nil || f.Width != 300 {
		t.Fatalf("after a real frame the store holds %v", f)
	}
}

func TestPreferencesScreenPathRefusesOffGrammar(t *testing.T) {
	assertPanicsWith(t, func() {
		PreferencesScreen(New(Config{ID: "prefpath.example.app", Shell: newFakeShell()}), PreferencesScreenPath("//evil.example"))
	})
}

func TestPreferencesFormRouteRefusals(t *testing.T) {
	b := New(Config{ID: "prefroute.example.app", Shell: newFakeShell(), Logger: testLogger(t)})
	post := func(ct, payload string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, preferencesFormPath, strings.NewReader(payload))
		req.Header.Set("Content-Type", ct)
		rec := httptest.NewRecorder()
		b.handlePreferencesForm()(rec, req)
		return rec
	}
	if got := post("application/json", `{}`).Code; got != http.StatusServiceUnavailable {
		t.Fatalf("save before store = %d, want 503", got)
	}
	b.state.Store(appstate.Open(filepath.Join(t.TempDir(), "state.json"), testLogger(t)))
	for _, tc := range []struct {
		ct, payload string
		want        int
		singleOK    bool
	}{
		{"text/plain", `{}`, http.StatusUnsupportedMediaType, true},
		{"application/merge-patch+json", `{}`, http.StatusOK, false},
		{"application/json", "", http.StatusOK, false},
		{"application/json", `{"undeclared_key":1}`, http.StatusBadRequest, false},
		{"application/json", `{"x":"` + strings.Repeat("a", 2<<20) + `"}`, http.StatusRequestEntityTooLarge, true},
	} {
		rec := post(tc.ct, tc.payload)
		if rec.Code != tc.want || (tc.singleOK && (strings.Count(rec.Body.String(), `"ok"`) != 1 || !strings.HasSuffix(strings.TrimSpace(rec.Body.String()), `}`))) {
			t.Fatalf("%s: %d body=%q", tc.ct, rec.Code, rec.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, preferencesFormPath, nil)
	for _, tc := range []struct {
		err  error
		want int
	}{
		{&preferenceError{key: "k", reason: reasonPrefUndeclared}, http.StatusBadRequest},
		{&Error{Code: CodeUnsupported, Message: "host closed"}, http.StatusServiceUnavailable},
		{errors.New("disk error"), http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		writePreferencesSaveError(rec, req, tc.err)
		if rec.Code != tc.want {
			t.Errorf("writePreferencesSaveError(%T) = %d, want %d", tc.err, rec.Code, tc.want)
		}
	}
}

func checkStringLineBreakRefused(t *testing.T, text string) {
	t.Helper()
	battery := newPrefsBattery(t)
	store := withStore(t, battery)
	prefs := battery.Preferences()
	if err := errors.Join(prefs.Set("export_folder", "kept"), store.Flush()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatal(err)
	}
	var refusal *preferenceError
	if err := prefs.Set("export_folder", text); !errors.As(err, &refusal) || refusal.key != "export_folder" {
		t.Errorf("Set accepted line breaks: %v", err)
	}
	raw, _ := json.Marshal(text)
	if _, err := prefs.setRaw(map[string]json.RawMessage{"export_folder": raw, "work_minutes": json.RawMessage(`40`)}); !errors.As(err, &refusal) || refusal.key != "export_folder" {
		t.Errorf("batch accepted line breaks: %v", err)
	}
	if prefs.String("export_folder") != "kept" || prefs.Int("work_minutes") != 25 {
		t.Error("refused writes changed preferences")
	}
	if err := store.Flush(); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(store.Path()); err != nil || string(before) != string(after) {
		t.Errorf("persisted bytes changed: %v", err)
	}
}

func TestStringWritesRefuseLineBreaks(t *testing.T) {
	for name, text := range map[string]string{"lf": "north\nsouth", "cr": "left\rright", "crlf": "one\r\ntwo", "edges": "\rstart\n"} {
		t.Run(name, func(t *testing.T) { checkStringLineBreakRefused(t, text) })
	}
}

func TestStringDefaultsRefuseLineBreaks(t *testing.T) {
	for _, text := range []string{"first\nsecond", "first\rsecond", "first\r\nsecond"} {
		t.Run(text, func(t *testing.T) {
			assertPanicsWith(t, func() {
				New(Config{ID: "prefs.lines.test", Preferences: []Preference{{Key: "title", Label: testPhrase("Title"), Kind: PreferenceString, Default: text}}})
			})
		})
	}
}

func TestLegacyStringAPIRepair(t *testing.T) {
	battery := newPrefsBattery(t)
	store := withStore(t, battery)
	legacy := "first\r\nsecond"
	if err := store.Set(settingsStateKey, map[string]string{"export_folder": legacy}); err != nil {
		t.Fatal(err)
	}
	prefs := battery.Preferences()
	if prefs.String("export_folder") != legacy || prefs.All()["export_folder"] != legacy {
		t.Fatal("legacy reads lost line breaks")
	}
	if err := prefs.Set("export_folder", "repaired"); err != nil || prefs.String("export_folder") != "repaired" {
		t.Fatalf("API repair failed: %v", err)
	}
}

func TestPreferenceEncodedSizeLimit(t *testing.T) {
	for name, text := range map[string]string{
		"plain":   strings.Repeat("x", appstate.MaxValueBytes),
		"escaped": strings.Repeat("<", appstate.MaxValueBytes/6),
		"unicode": strings.Repeat("界", appstate.MaxValueBytes/3),
	} {
		t.Run(name, func(t *testing.T) {
			battery := newPrefsBattery(t)
			withStore(t, battery)
			prefs := battery.Preferences()
			if err := prefs.Set("export_folder", "kept"); err != nil {
				t.Fatal(err)
			}
			var refusal *preferenceError
			if err := prefs.Set("export_folder", text); !errors.As(err, &refusal) || refusal.key != "export_folder" || prefs.String("export_folder") != "kept" {
				t.Fatalf("oversized preference = %v, stored=%q", err, prefs.String("export_folder"))
			}
		})
	}
	battery := newPrefsBattery(t)
	withStore(t, battery)
	boundary := strings.Repeat("x", appstate.MaxValueBytes-len(`{"export_folder":""}`))
	if err := battery.Preferences().Set("export_folder", boundary); err != nil {
		t.Fatalf("exact boundary refused: %v", err)
	}
}

func TestPreferenceSizeBatchIsAtomic(t *testing.T) {
	battery := New(Config{ID: "prefs.size.test", Preferences: []Preference{
		{Key: "alpha", Label: testPhrase("Alpha"), Kind: PreferenceString, Default: ""},
		{Key: "omega", Label: testPhrase("Omega"), Kind: PreferenceString, Default: ""},
	}})
	store := withStore(t, battery)
	prefs := battery.Preferences()
	if err := store.Set(settingsStateKey, map[string]string{"legacy": "retained"}); err != nil {
		t.Fatal(err)
	}
	apply := func(alpha, omega string) error {
		a, _ := json.Marshal(alpha)
		o, _ := json.Marshal(omega)
		_, err := prefs.setRaw(map[string]json.RawMessage{"alpha": a, "omega": o})
		return err
	}
	if err := errors.Join(apply(strings.Repeat("a", 40<<10), strings.Repeat("b", 20<<10)), apply(strings.Repeat("c", 60<<10), "")); err != nil {
		t.Fatal(err)
	}
	var refusal *preferenceError
	if err := apply(strings.Repeat("d", 40<<10), strings.Repeat("e", 40<<10)); !errors.As(err, &refusal) || refusal.key != "omega" {
		t.Fatalf("aggregate overflow = %v", err)
	}
	if prefs.String("alpha") != strings.Repeat("c", 60<<10) || prefs.String("omega") != "" {
		t.Fatal("refused batch mutated preference")
	}
	var stored map[string]string
	if _, err := store.Get(settingsStateKey, &stored); err != nil || stored["legacy"] != "retained" {
		t.Fatalf("undeclared stored key lost: %v", err)
	}
}

func TestIntRangeHintSpeaksLocale(t *testing.T) {
	cat := i18n.NewMapCatalog()
	cat.Set("fr", "desktop.pref_between", i18n.Message{Text: "Entre {{min}} et {{max}}."})
	cat.Set("fr", "desktop.pref_at_least", i18n.Message{Text: "Au moins {{min}}."})
	cat.Set("fr", "desktop.pref_at_most", i18n.Message{Text: "Au plus {{max}}."})
	ctx := i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: "fr"})
	for _, c := range []struct {
		d    Preference
		want string
	}{
		{Preference{Key: "a", Label: testPhrase("Minutes"), Kind: PreferenceInt, Min: intPtr(1), Max: intPtr(180)}, "Entre 1 et 180."},
		{Preference{Key: "b", Label: testPhrase("Minutes"), Kind: PreferenceInt, Min: intPtr(1)}, "Au moins 1."},
		{Preference{Key: "c", Label: testPhrase("Minutes"), Kind: PreferenceInt, Max: intPtr(180), Help: testPhrase("Durée.")}, "Durée. Au plus 180."},
	} {
		if got := string(intField(ctx, c.d, 5)); !strings.Contains(got, c.want) {
			t.Errorf("%s: hint missing %q:\n%s", c.d.Key, c.want, got)
		}
	}
}

func TestPreferenceLabelSpeaksLocale(t *testing.T) {
	label, help := testPhrase("Sound"), testPhrase("Played when a session ends.")
	cat := i18n.NewMapCatalog()
	cat.Set("fr", label.Key(), i18n.Message{Text: "Son"})
	cat.Set("fr", help.Key(), i18n.Message{Text: "Joué à la fin d'une séance."})
	ctx := i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: "fr"})
	d := Preference{Key: "sound", Label: label, Help: help}
	for name, got := range map[string]render.HTML{
		"bool": boolField(ctx, d, true), "int": intField(ctx, d, 5), "choice": choiceField(ctx, d, ""), "string": stringField(ctx, d, ""),
	} {
		for _, want := range []string{">Son<", "Joué à la fin d&#39;une séance."} {
			if !strings.Contains(string(got), want) {
				t.Errorf("%s: missing %q:\n%s", name, want, got)
			}
		}
	}
}

const waitTimeout = 5 * time.Second

type openWindowCall struct {
	id   string
	spec WindowSpec
	url  string
}

type fakeShell struct {
	mu              sync.Mutex
	runCalled       bool
	runCfg          WindowConfig
	runErr          error
	quitCh          chan struct{}
	quitOnce        sync.Once
	openWindowCalls []openWindowCall
	openWindows     map[string]*fakeWindow
	trayTitle       string
	promptRequests  []PermissionRequest
	promptDecisions []Decision
	promptErr       error
	clipText        string
	clipReads       int
	clipWrites      []string
	openFileResult  []string
	openFileErr     error
	saveFileResult  string
	saveFileErr     error
	folderResult    string
	folderErr       error
	dialogCalls     int
	shown           []string
	showErr         error
	notifications   []Notification
	notifyErr       error
}

func newFakeShell() *fakeShell { return &fakeShell{quitCh: make(chan struct{})} }

func (f *fakeShell) Run(ctx context.Context, w WindowConfig, ready func(Window)) error {
	f.mu.Lock()
	if f.runCalled {
		f.mu.Unlock()
		return fmt.Errorf("fakeShell: Run called twice")
	}
	f.runCalled, f.runCfg = true, w
	if f.openWindows == nil {
		f.openWindows = make(map[string]*fakeWindow)
	}
	win := &fakeWindow{shell: f, id: MainWindowID, title: w.Title}
	f.openWindows[MainWindowID] = win
	f.mu.Unlock()
	go ready(win)
	select {
	case <-f.quitCh:
		return f.runErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *fakeShell) OpenWindow(id string, spec WindowSpec, url string) (Window, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.openWindows == nil {
		f.openWindows = make(map[string]*fakeWindow)
	}
	f.openWindowCalls = append(f.openWindowCalls, openWindowCall{id: id, spec: spec, url: url})
	if w, ok := f.openWindows[id]; ok {
		return w, nil
	}
	w := &fakeWindow{shell: f, id: id, title: spec.Title}
	f.openWindows[id] = w
	return w, nil
}

func (f *fakeShell) SetTrayTitle(title string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.trayTitle = title
	return nil
}

func (f *fakeShell) Appearance() Appearance { return Appearance{} }
func (f *fakeShell) Quit()                  { f.quitOnce.Do(func() { close(f.quitCh) }) }
func (f *fakeShell) Main(fn func()) error   { fn(); return nil }

func (f *fakeShell) Prompt(_ context.Context, req PermissionRequest) (Decision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.promptRequests = append(f.promptRequests, req)
	if f.promptErr != nil {
		return DecisionDeny, f.promptErr
	}
	if len(f.promptDecisions) == 0 {
		return DecisionDeny, nil
	}
	d := f.promptDecisions[0]
	f.promptDecisions = f.promptDecisions[1:]
	return d, nil
}

func (f *fakeShell) Clipboard() Clipboard     { return f }
func (f *fakeShell) Dialogs() Dialogs         { return f }
func (f *fakeShell) FileManager() FileManager { return f }
func (f *fakeShell) Notifier() Notifier       { return f }

func (f *fakeShell) ReadText(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clipReads++
	return f.clipText, nil
}
func (f *fakeShell) WriteText(_ context.Context, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clipWrites = append(f.clipWrites, text)
	return nil
}
func (f *fakeShell) OpenFile(context.Context, OpenOptions) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialogCalls++
	return f.openFileResult, f.openFileErr
}
func (f *fakeShell) SaveFile(context.Context, SaveOptions) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialogCalls++
	return f.saveFileResult, f.saveFileErr
}
func (f *fakeShell) OpenFolder(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dialogCalls++
	return f.folderResult, f.folderErr
}
func (f *fakeShell) Reveal(_ context.Context, path string) error {
	return f.show("reveal", path, false)
}
func (f *fakeShell) ShowFolder(_ context.Context, path string) error {
	return f.show("folder", path, true)
}
func (f *fakeShell) show(kind, path string, folder bool) error {
	path, err := CheckFileManagerPath(path, folder)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.showErr != nil {
		return f.showErr
	}
	f.shown = append(f.shown, kind+" "+path)
	return nil
}
func (f *fakeShell) Show(_ context.Context, n Notification) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.notifyErr != nil {
		return f.notifyErr
	}
	f.notifications = append(f.notifications, n)
	return nil
}

func (f *fakeShell) prompts() []PermissionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.promptRequests)
}
func (f *fakeShell) config() (WindowConfig, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runCfg, f.runCalled
}
func (f *fakeShell) notified() []Notification {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.notifications)
}
func (f *fakeShell) clipWritesList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.clipWrites)
}
func (f *fakeShell) openWindowCallsList() []openWindowCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.openWindowCalls)
}
func (f *fakeShell) trayTitleNow() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.trayTitle
}

type fakeWindow struct {
	mu           sync.Mutex
	shell        *fakeShell
	id, title    string
	navigated    []string
	evaluated    []string
	titles       []string
	focuses      int
	closed       bool
	frame        Frame
	setFrames    []Frame
	sidebarWidth int
}

var png1x1 = func() []byte {
	b, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg==")
	if err != nil {
		panic("bad test PNG fixture: " + err.Error())
	}
	return b
}()

func (w *fakeWindow) Frame() (Frame, error) { w.mu.Lock(); defer w.mu.Unlock(); return w.frame, nil }
func (w *fakeWindow) SetFrame(f Frame) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.frame = f
	w.setFrames = append(w.setFrames, f)
	return nil
}
func (w *fakeWindow) ID() string   { w.mu.Lock(); defer w.mu.Unlock(); return w.id }
func (w *fakeWindow) Focus() error { w.mu.Lock(); defer w.mu.Unlock(); w.focuses++; return nil }
func (w *fakeWindow) Navigate(url string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.navigated = append(w.navigated, url)
	return nil
}
func (w *fakeWindow) Eval(js string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.evaluated = append(w.evaluated, js)
	return nil
}
func (w *fakeWindow) SetSidebarWidth(points int) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.sidebarWidth = points
	return nil
}
func (w *fakeWindow) Snapshot(context.Context) ([]byte, error) { return png1x1, nil }
func (w *fakeWindow) Title() string                            { w.mu.Lock(); defer w.mu.Unlock(); return w.title }
func (w *fakeWindow) SetTitle(t string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.title = t
	w.titles = append(w.titles, t)
	return nil
}
func (w *fakeWindow) Native() uintptr { return 0 }
func (w *fakeWindow) Close() error    { w.mu.Lock(); defer w.mu.Unlock(); w.closed = true; return nil }
func (w *fakeWindow) navURLs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.navigated)
}
func (w *fakeWindow) evals() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.evaluated)
}
func (w *fakeWindow) focusCount() int { w.mu.Lock(); defer w.mu.Unlock(); return w.focuses }

func newTestBattery(t *testing.T) (*Battery, *fakeShell) {
	t.Helper()
	shell := newFakeShell()
	b := New(Config{ID: "test.example.app", Title: "Test", Shell: shell, Logger: testLogger(t)})
	b.grants = newMemGrantStore()
	return b, shell
}

func (b *Battery) freezeForTest() { b.reg.freeze() }

func testLogger(t *testing.T) *slog.Logger {
	t.Helper()
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func containerLayout(name string) *appui.Layout {
	return appui.NewLayout(name, appui.LayoutSpec{}, func(_ context.Context, l *appui.LayoutTree) render.HTML {
		return ui.Container(ui.ContainerConfig{Width: ui.ContainerPage, Pad: ui.ContainerPadPage}, l.Primary())
	})
}

func testPhrase(s string) i18n.Phrase {
	key := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '_'
	}, s)
	return i18n.Define("desktop_test."+key, s)
}

type e2eScreen struct{}

func (e2eScreen) Render() render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text("Desktop e2e"))
}

var _ component.Component = e2eScreen{}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestEmitPayloadRoundTripsAsJSONString(t *testing.T) {
	b, _ := newTestBattery(t)
	payload := map[string]any{"html": "</script>", "whitespace": "line\u2028sep\u2029here", "proto": map[string]any{"__proto__": 1}}
	win := &fakeWindow{}
	setMainWindow(b, win)
	if err := b.Emit("menu_file_new", payload); err != nil {
		t.Fatal(err)
	}
	evals := win.evals()
	data, _ := json.Marshal(payload)
	if len(evals) != 1 || !strings.Contains(evals[0], "JSON.parse(") || !strings.Contains(evals[0], fmt.Sprintf("%q", string(data))) || !strings.Contains(evals[0], `"menu_file_new"`) {
		t.Fatalf("unexpected eval: %v", evals)
	}
}

func TestEmitInvalidNameRejected(t *testing.T) {
	b, _ := newTestBattery(t)
	win := &fakeWindow{}
	setMainWindow(b, win)
	for _, bad := range []string{"", "BadName", "menu.file.new", "9x", "with space"} {
		if err := b.Emit(bad, nil); err == nil {
			t.Fatalf("Emit(%q) accepted", bad)
		}
	}
	if len(win.evals()) != 0 {
		t.Fatal("invalid name evaluated JS")
	}
}

func TestEmitBeforeWindowErrors(t *testing.T) {
	b, _ := newTestBattery(t)
	if err := b.Emit("evt", nil); err == nil {
		t.Fatal("Emit before window must error")
	}
}

func assertE2EHandshakeAndCall(t *testing.T, b *Battery, enterURL string) string {
	t.Helper()
	resp := doGet(t, enterURL, "")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("enter: %d", resp.StatusCode)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || !strings.HasPrefix(cookies[0].Name, sessionCookieName+"_") {
		t.Fatalf("enter cookies = %+v", cookies)
	}
	cookieHdr := map[string]string{"Cookie": cookies[0].Name + "=" + cookies[0].Value}
	pageURL := strings.Replace(enterURL, "/__gofastr/desktop/enter?t="+b.bootToken, "/", 1)
	if pr, pb := doBridgeReq(t, http.MethodGet, pageURL, "", "", cookieHdr); pr.StatusCode != http.StatusOK || !strings.Contains(pb, "Desktop e2e") {
		t.Fatalf("page: %d %.200s", pr.StatusCode, pb)
	}
	callURL := strings.Replace(enterURL, "/__gofastr/desktop/enter?t="+b.bootToken, "/__gofastr/desktop/call/window/title", 1)
	if cr, cb := doBridgeReq(t, http.MethodPost, callURL, "application/json", "{}", cookieHdr); cr.StatusCode != http.StatusOK || !strings.Contains(cb, `"ok":true`) || !strings.Contains(cb, "E2E") {
		t.Fatalf("bridge call: %d %s", cr.StatusCode, cb)
	}
	if br, _ := doBridgeReq(t, http.MethodPost, callURL, "application/json", "{}", nil); br.StatusCode != http.StatusForbidden {
		t.Fatalf("no-cookie call: %d, want 403", br.StatusCode)
	}
	return callURL
}

func TestRunEndToEndWithFakeShell(t *testing.T) {
	t.Setenv("GOFASTR_ISOLATION", "off")
	site := appui.NewApp("DesktopE2E")
	site.Register("/", e2eScreen{}, containerLayout("public"))
	shell := newFakeShell()
	b := New(Config{ID: "e2e.example.app", Title: "E2E", Shell: shell})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "desktope2e"}))
	app.Mount(uihost.New(site))
	app.RegisterBattery(b)
	var armedAtReady atomic.Bool
	var cookieAtReady string
	app.OnReady(func(string) { armedAtReady.Store(b.gateArmed.Load()); cookieAtReady = b.sessionCookieKey })

	runErr := make(chan error, 1)
	go func() { runErr <- b.Run(app) }()
	waitFor(t, "shell.Run to start", func() bool { _, ok := shell.config(); return ok })
	win := func() *fakeWindow { w, _ := b.Window(); fw, _ := w.(*fakeWindow); return fw }
	waitFor(t, "ready callback", func() bool { return win() != nil })
	waitFor(t, "initial navigation", func() bool { return len(win().navURLs()) > 0 })

	enterURL := win().navURLs()[0]
	if !strings.Contains(enterURL, "/__gofastr/desktop/enter?t=") || !armedAtReady.Load() || cookieAtReady != sessionCookieName+"_"+b.sessionValue {
		t.Fatalf("boot state: url=%q armed=%v cookie=%q", enterURL, armedAtReady.Load(), cookieAtReady)
	}
	callURL := assertE2EHandshakeAndCall(t, b, enterURL)
	shell.Quit()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after Quit")
	}
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(callURL, "http://"))
	if conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", port), 2*time.Second); err == nil {
		conn.Close()
		t.Fatal("listener still open after Run returned")
	}
}

func TestAppOptionsCreatesDirDBAndSecretStable(t *testing.T) {
	base := t.TempDir()
	t.Setenv(DataDirEnv, base)
	apply := func() {
		opts, err := AppOptions("notes.example.app")
		if err != nil || len(opts) != 2 {
			t.Fatalf("AppOptions = (%d, %v)", len(opts), err)
		}
		app := &framework.App{}
		for _, option := range opts {
			option(app)
		}
		t.Cleanup(func() { app.DB.Close() })
	}
	apply()
	dir := filepath.Join(base, "notes.example.app")
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("data dir: %v", err)
	}
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
	if _, err := os.Stat(filepath.Join(dir, "app.db")); err != nil {
		t.Fatalf("app.db: %v", err)
	}
	filepermtest.AssertOwnerOnly(t, filepath.Join(dir, "secret"), 0o600)
	secret1, err := localapp.LoadOrMintSecret(dir)
	if err != nil || len(secret1) < 40 {
		t.Fatalf("secret1 = (%d chars, %v)", len(secret1), err)
	}
	apply()
	if secret2, err := localapp.LoadOrMintSecret(dir); err != nil || secret1 != secret2 {
		t.Fatalf("secret not stable: %v", err)
	}
}

func TestAppOptionsRejectsBadID(t *testing.T) {
	if _, err := AppOptions("no-dot"); err == nil {
		t.Fatal("bad id accepted")
	}
}

func TestNewValidatesConfig(t *testing.T) {
	for _, id := range []string{"", "nodot", "has space.example", "slash/example"} {
		assertPanicsWith(t, func() { New(Config{ID: id}) })
	}
}

func TestNewRefusesConfigEdges(t *testing.T) {
	previous := builtDeepLinkScheme
	t.Cleanup(func() { builtDeepLinkScheme = previous })
	for name, cfg := range map[string]func() Config{
		"id past 253":                   func() Config { return Config{ID: "a." + strings.Repeat("b", 252)} },
		"settings path off the grammar": func() Config { return Config{ID: "ok.example.app", Settings: &WindowSpec{Path: "//evil.example"}} },
		"scheme unlike the built one": func() Config {
			builtDeepLinkScheme = "built"
			return Config{ID: "ok.example.app", DeepLink: &DeepLinkConfig{Scheme: "other"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() { builtDeepLinkScheme = previous }()
			assertPanicsWith(t, func() { New(cfg()) })
		})
	}
}

func TestNewDefaultsAndAccessors(t *testing.T) {
	shell := newFakeShell()
	b := New(Config{ID: "ok.example.app", Shell: shell})
	if b.Name() != "desktop" || b.Shell() != shell {
		t.Fatalf("Name=%q Shell match=%v", b.Name(), b.Shell() == shell)
	}
	if _, ok := b.Window(); ok {
		t.Fatal("Window before ready must be false")
	}
}

func TestAppIDRejectsDotSegments(t *testing.T) {
	if err := validateAppID("dev.gofastr.notes"); err != nil {
		t.Fatalf("normal id refused: %v", err)
	}
	for _, id := range []string{"..", ".", "...", "..-..", "a/../b"} {
		if err := validateAppID(id); err == nil {
			t.Errorf("validateAppID(%q) accepted", id)
		}
	}
}

func TestDataDirStaysUnderItsBase(t *testing.T) {
	base := t.TempDir()
	t.Setenv(DataDirEnv, base)
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"..", ".", "..."} {
		dir, err := DataDir(id)
		if err != nil {
			continue
		}
		resolved, rerr := filepath.EvalSymlinks(dir)
		if rerr != nil {
			resolved = dir
		}
		if resolved == resolvedBase || !strings.HasPrefix(resolved+string(os.PathSeparator), resolvedBase+string(os.PathSeparator)) {
			t.Errorf("DataDir(%q) = %q, outside %q", id, resolved, resolvedBase)
		}
	}
}

func TestIdentityFileIsRevalidated(t *testing.T) {
	for _, content := range []string{
		"0123456789abcdef0123456789abcdef\n",
		"  0123456789abcdef0123456789abcdef",
		"short",
		"not-hex-not-hex-not-hex-not-hexx",
		strings.Repeat("a", 4096),
	} {
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, localapp.IdentityFile), content)
		u, err := localapp.LoadOrMint(dir)
		if err == nil && (len(u.GetID()) != 32 || strings.Trim(u.GetID(), "0123456789abcdef") != "") {
			t.Errorf("identity %q became %q", content, u.GetID())
		}
	}
}

func TestIdentityMintingStillRoundTrips(t *testing.T) {
	dir := t.TempDir()
	first, err := localapp.LoadOrMint(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := localapp.LoadOrMint(dir)
	if err != nil || first.GetID() != second.GetID() || len(first.GetID()) != 32 {
		t.Fatalf("minted=%q read=%q err=%v", first.GetID(), second.GetID(), err)
	}
}

func TestDataDirRejectsBadID(t *testing.T) {
	for _, bad := range []string{"nodot", ""} {
		if _, err := DataDir(bad); err == nil {
			t.Fatalf("DataDir(%q) accepted", bad)
		}
	}
}

func TestAppOptionsDataDirOverride(t *testing.T) {
	base := t.TempDir()
	if b := New(Config{ID: "x.example.app", DataDir: base}); b.dataDir != base {
		t.Fatalf("dataDir = %q", b.dataDir)
	}
}

func TestDataDirEnvOverridesBase(t *testing.T) {
	base := t.TempDir()
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", base)
	dir, err := DataDir("env.example.app")
	if err != nil || dir != filepath.Join(base, "env.example.app") {
		t.Fatalf("DataDir = (%q, %v)", dir, err)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		t.Fatalf("data dir not created: %v", err)
	}
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
}

func TestDataDirEnvMustBeAbsolute(t *testing.T) {
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", "relative/dir")
	if _, err := DataDir("rel.example.app"); err == nil || !strings.Contains(err.Error(), "GOFASTR_DESKTOP_DATA_DIR") {
		t.Fatalf("relative env override accepted: %v", err)
	}
}

func TestOpenAppDBCreatesFile(t *testing.T) {
	db, err := localapp.OpenDB(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var one int
	if err := db.QueryRow("SELECT 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("SELECT 1 = (%d, %v)", one, err)
	}
	if err := newSQLGrantStore(db).ensureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='desktop_grants'`).Scan(&name); err != nil || name != "desktop_grants" {
		t.Fatalf("table = (%q, %v)", name, err)
	}
}

func TestConfigDataDirMustBeAbsolute(t *testing.T) {
	assertPanicsWith(t, func() { New(Config{ID: "rel.example.app", DataDir: "data"}) }, "Config.DataDir")
}

func TestConfigDataDirIsCreatedPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "made", "here")
	if got, err := resolveDataDir(dir, "priv.example.app"); err != nil || got != dir {
		t.Fatalf("resolveDataDir = (%q, %v)", got, err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode = %v, want 0700", fi.Mode().Perm())
	}
}

func TestResourceDirWithoutAPackagedFolder(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	mustWrite(t, file, "")
	t.Setenv(ResourcesEnv, dir)
	if got, err := ResourceDir(); err != nil || got != dir {
		t.Fatalf("ResourceDir = %q, %v", got, err)
	}
	for value, want := range map[string]string{
		"": "--resources", "packaging": "must be absolute", file: "not a folder",
		filepath.Join(dir, "gone"): "open the resources folder", filepath.Join(file, "gone"): "open the resources folder",
	} {
		t.Setenv(ResourcesEnv, value)
		if got, err := ResourceDir(); err == nil || got != "" || !strings.Contains(err.Error(), want) {
			t.Errorf("%s=%q: ResourceDir = %q, %v; want %q", ResourcesEnv, value, got, err, want)
		}
	}
}

func TestPackagedAppIgnoresTheDevelopmentFolder(t *testing.T) {
	old := builtResources
	t.Cleanup(func() { builtResources = old })
	builtResources = "1"
	t.Setenv(ResourcesEnv, t.TempDir())
	if got, err := ResourceDir(); err == nil {
		t.Fatalf("ResourceDir = %q; want error", got)
	}
}

func TestPackagedResourcesFollowsTheLayout(t *testing.T) {
	for _, c := range []struct{ goos, exe, want string }{
		{"darwin", "Notes.app/Contents/MacOS/Notes", "Notes.app/Contents/Resources/resources"},
		{"windows", "Notes/Notes.exe", "Notes/Notes.resources"},
		{"linux", "dev.notes/bin/dev.notes", "dev.notes/resources"},
	} {
		if got := packagedResources(c.goos, filepath.FromSlash(c.exe)); filepath.ToSlash(got) != c.want {
			t.Errorf("%s: %q, want %q", c.goos, got, c.want)
		}
	}
}

type profileRecordingShell struct {
	Shell
	id, dir string
	err     error
}

func (s *profileRecordingShell) PrepareProfile(id, dir string) (string, error) {
	s.id, s.dir = id, dir
	return "127.0.0.1:43127", s.err
}
func (*profileRecordingShell) CommitProfile(string) error { return nil }
func (*profileRecordingShell) ReleaseProfile()            {}

func TestProfileDefaultUntouched(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "not-created")
	s := &profileRecordingShell{Shell: NewUnsupportedShell()}
	b := New(Config{ID: "dev.gofastr.profile", DataDir: dir, Shell: s})
	if addr, p, err := b.prepareProfile(); err != nil || p != nil || addr != "127.0.0.1:0" || s.id != "" {
		t.Fatalf("default addr=%s profile=%v err=%v", addr, p, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("default touched profile storage")
	}
}

func TestProfileUnsupportedExplicit(t *testing.T) {
	b := New(Config{ID: "dev.gofastr.profile", PersistentProfile: true})
	if _, _, err := b.prepareProfile(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unsupported profile: %v", err)
	}
}

func TestProfileResolvedIdentity(t *testing.T) {
	base := t.TempDir()
	t.Setenv(DataDirEnv, base)
	s := &profileRecordingShell{Shell: NewUnsupportedShell()}
	b := New(Config{ID: "dev.gofastr.profile", Title: "not an identity", PersistentProfile: true, Shell: s})
	if addr, p, err := b.prepareProfile(); err != nil || p != s || addr != "127.0.0.1:43127" || s.id != b.cfg.ID || s.dir != filepath.Join(base, b.cfg.ID) || b.dataDir != s.dir {
		t.Fatalf("profile preparation: %s %v id=%s dir=%s", addr, err, s.id, s.dir)
	}
	if _, err := os.Stat(s.dir); !os.IsNotExist(err) {
		t.Fatal("path resolution mutated storage before native preflight")
	}
}

type profileLifecycleShell struct {
	launchLifecycleShell
	profilePrepared, profileCommitted, profileReleased atomic.Int32
	commitErr                                          error
}

func (s *profileLifecycleShell) PrepareProfile(_, dir string) (string, error) {
	s.profilePrepared.Add(1)
	return "127.0.0.1:0", os.MkdirAll(dir, 0o700)
}
func (s *profileLifecycleShell) CommitProfile(string) error {
	s.profileCommitted.Add(1)
	return s.commitErr
}
func (s *profileLifecycleShell) ReleaseProfile() { s.profileReleased.Add(1) }

func TestProfileActivationPrecedesLease(t *testing.T) {
	s := &profileLifecycleShell{launchLifecycleShell: launchLifecycleShell{Shell: NewUnsupportedShell(), handled: true}}
	b, app := launchLifecycleApp(t, "notes", s, false)
	b.cfg.PersistentProfile = true
	if err := b.Run(app); err != nil {
		t.Fatal(err)
	}
	if s.prepared.Load() != 1 || s.profilePrepared.Load() != 0 || s.ran.Load() != 0 || b.app != nil {
		t.Fatal("secondary activation attempted profile/app startup")
	}
}

type profileCleanupCase struct {
	stage                  string
	mount                  bool
	wantCommitted, wantRun int32
	wantSub                string
	originErr              bool
}

func runProfileCleanupStage(t *testing.T, tc profileCleanupCase) {
	t.Helper()
	s := &profileLifecycleShell{launchLifecycleShell: launchLifecycleShell{Shell: NewUnsupportedShell()}}
	if tc.originErr {
		s.commitErr = errors.New("fixture origin error")
	}
	b, app := launchLifecycleApp(t, "", s, tc.mount)
	b.cfg.PersistentProfile = true
	err := b.Run(app)
	switch {
	case tc.wantSub != "":
		if err == nil || !strings.Contains(err.Error(), tc.wantSub) {
			t.Fatalf("startup result: %v", err)
		}
	case tc.originErr:
		if !errors.Is(err, s.commitErr) {
			t.Fatalf("origin result: %v", err)
		}
	case err != nil:
		t.Fatal(err)
	}
	if s.profilePrepared.Load() != 1 || s.profileReleased.Load() != 1 || s.profileCommitted.Load() != tc.wantCommitted || s.ran.Load() != tc.wantRun {
		t.Fatalf("profile prepare/commit/release/run=%d/%d/%d/%d", s.profilePrepared.Load(), s.profileCommitted.Load(), s.profileReleased.Load(), s.ran.Load())
	}
}

func TestProfileStartupCleanup(t *testing.T) {
	for _, tc := range []profileCleanupCase{
		{"app-failure", false, 0, 0, "no *uihost.UIHost", false},
		{"origin-failure", true, 1, 0, "", true},
		{"shell-return", true, 1, 1, "", false},
	} {
		t.Run(tc.stage, func(t *testing.T) { runProfileCleanupStage(t, tc) })
	}
}

func restoreExtractor(t *testing.T) {
	t.Helper()
	prev := owner.GetExtractor()
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

func TestIdentityFileMinted0600AndStable(t *testing.T) {
	dir := t.TempDir()
	u1, err := localapp.LoadOrMint(dir)
	if err != nil || u1.GetID() == "" {
		t.Fatalf("LoadOrMint = (%v, %v)", u1, err)
	}
	filepermtest.AssertOwnerOnly(t, filepath.Join(dir, localapp.IdentityFile), 0o600)
	u2, err := localapp.LoadOrMint(dir)
	if err != nil || u1.GetID() != u2.GetID() {
		t.Fatalf("identity not stable: %q vs %q (%v)", u1.GetID(), u2.GetID(), err)
	}
	if u1.GetEmail() != "local@"+u1.GetID() || !slices.Equal(u1.GetRoles(), []string{"admin"}) {
		t.Errorf("user contract: email=%q roles=%v", u1.GetEmail(), u1.GetRoles())
	}
}

func TestDataDirCreated0700(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "xdg"))
	t.Setenv("HOME", filepath.Join(base, "home"))
	dir, err := DataDir("notes.example.app")
	if err != nil {
		t.Fatal(err)
	}
	for d, xdgBase := dir, filepath.Join(base, "xdg"); len(d) >= len(xdgBase); d = filepath.Dir(d) {
		info, err := os.Stat(d)
		if err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode = %v (%v)", d, info, err)
		}
	}
}

func TestLocalUserMiddlewareSetsContextUser(t *testing.T) {
	b, _ := newTestBattery(t)
	b.user = localapp.ForID("id123")
	b.armGate()
	var got any
	var ok bool
	rec := httptest.NewRecorder()
	b.localUserMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, ok = handler.GetUser(r.Context())
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if u, isLocal := got.(*localapp.User); rec.Code != http.StatusOK || !ok || !isLocal || u.GetID() != "id123" {
		t.Fatalf("status=%d ok=%v user=%#v", rec.Code, ok, got)
	}
}

func TestOwnerExtractorInstalledWhenAbsent(t *testing.T) {
	restoreExtractor(t)
	owner.SetExtractor(nil)
	b, _ := newTestBattery(t)
	b.user = localapp.ForID("own-id")
	b.installOwnerExtractor()
	if id, ok := owner.Get(handler.SetUser(context.Background(), b.user)); owner.GetExtractor() == nil || !ok || id != "own-id" {
		t.Fatalf("owner.Get = (%v, %v)", id, ok)
	}
}

func TestOwnerExtractorNotReplacedWhenPresent(t *testing.T) {
	restoreExtractor(t)
	owner.SetExtractor(func(context.Context) (any, bool) { return "sentinel", true })
	b, _ := newTestBattery(t)
	b.user = localapp.ForID("should-not-win")
	b.installOwnerExtractor()
	if id, ok := owner.Get(context.Background()); !ok || id != "sentinel" {
		t.Fatalf("existing extractor replaced: (%v, %v)", id, ok)
	}
}

func TestLocalUserNotInjectedWhenGateUnarmed(t *testing.T) {
	b, _ := newTestBattery(t)
	b.user = localapp.ForID("id123")
	var ok bool
	rec := httptest.NewRecorder()
	b.localUserMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, ok = handler.GetUser(r.Context())
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK || ok {
		t.Fatalf("serve mode injected local user: status=%d ok=%v", rec.Code, ok)
	}
}

func TestArmGateNotesAuthenticator(t *testing.T) {
	b, _ := newTestBattery(t)
	b.app = framework.NewApp()
	if b.app.AuthenticatorNoted() {
		t.Fatal("noted before gate armed")
	}
	b.armGate()
	if !b.app.AuthenticatorNoted() {
		t.Error("armed gate must note app")
	}
}

func TestArmGateLeavesTheNoteToAuth(t *testing.T) {
	b, _ := newTestBattery(t)
	b.app, b.authOwnsIdentity = framework.NewApp(), true
	b.armGate()
	if b.app.AuthenticatorNoted() {
		t.Error("desktop gate must not note app when auth owns identity")
	}
}

func TestSecondBatteryKeepsLocalIdentity(t *testing.T) {
	restoreExtractor(t)
	owner.SetExtractor(nil)
	b1, _ := newTestBattery(t)
	b1.installOwnerExtractor()
	if b1.authOwnsIdentity || owner.GetExtractor() == nil {
		t.Fatal("first battery failed to claim extractor")
	}
	b2, _ := newTestBattery(t)
	b2.installOwnerExtractor()
	if b2.authOwnsIdentity {
		t.Fatal("second battery mistook desktop extractor for foreign")
	}
	owner.SetExtractor(func(context.Context) (any, bool) { return nil, false })
	b3, _ := newTestBattery(t)
	b3.installOwnerExtractor()
	if !b3.authOwnsIdentity {
		t.Fatal("foreign extractor replaced by desktop battery")
	}
}

func withBuiltLaunchArgs(t *testing.T, args []string, scheme string) {
	t.Helper()
	oldArgs, oldScheme, oldLaunch := builtLaunchArgs, builtDeepLinkScheme, builtLaunchScheme
	t.Cleanup(func() { builtLaunchArgs, builtDeepLinkScheme, builtLaunchScheme = oldArgs, oldScheme, oldLaunch })
	builtLaunchScheme, builtLaunchArgs, builtDeepLinkScheme = "", "", scheme
	if args != nil {
		b, _ := json.Marshal(args)
		builtLaunchArgs = base64.RawURLEncoding.EncodeToString(b)
	}
}

func TestLaunchArgs(t *testing.T) {
	withBuiltLaunchArgs(t, []string{"desktop", "--profile=work"}, "notes")
	for _, tc := range []struct{ in, want []string }{
		{nil, []string{"desktop", "--profile=work"}},
		{[]string{"-psn_0_12345"}, []string{"desktop", "--profile=work"}},
		{[]string{"notes://n/1"}, []string{"desktop", "--profile=work", "notes://n/1"}},
		{[]string{"serve", "--addr=:8080"}, []string{"serve", "--addr=:8080"}},
		{[]string{"notes://n/1", "serve"}, []string{"notes://n/1", "serve"}},
		{[]string{"other://x"}, []string{"other://x"}},
	} {
		if got := LaunchArgs(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("LaunchArgs(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

func TestLaunchArgsWithoutBuild(t *testing.T) {
	withBuiltLaunchArgs(t, nil, "")
	if got := LaunchArgs(nil); got != nil {
		t.Fatalf("LaunchArgs(nil) = %q; want nil", got)
	}
	for _, stamp := range []string{"!!not base64", base64.RawURLEncoding.EncodeToString([]byte("{not json"))} {
		builtLaunchArgs = stamp
		if got := LaunchArgs(nil); got != nil {
			t.Fatalf("stamp %q: got %q", stamp, got)
		}
	}
}

func TestLaunchArgsKnowTheLaunchOnlyScheme(t *testing.T) {
	withBuiltLaunchArgs(t, []string{"desktop"}, "")
	builtLaunchScheme = "notes"
	if got := LaunchArgs([]string{"notes://n/1"}); !slices.Equal(got, []string{"desktop", "notes://n/1"}) {
		t.Fatalf("got %q", got)
	}
}

type launchLifecycleShell struct {
	Shell
	prepared, released, ran atomic.Int32
	handled                 bool
	prepareErr, runErr      error
	startupURLs             []string
}

func (s *launchLifecycleShell) PrepareLaunch(_, _, _ string) (bool, []string, error) {
	s.prepared.Add(1)
	return s.handled, s.startupURLs, s.prepareErr
}
func (s *launchLifecycleShell) ReleaseLaunch() { s.released.Add(1) }
func (s *launchLifecycleShell) Run(context.Context, WindowConfig, func(Window)) error {
	s.ran.Add(1)
	return s.runErr
}

func launchLifecycleApp(t *testing.T, scheme string, shell Shell, mount bool) (*Battery, *framework.App) {
	t.Helper()
	previous := builtDeepLinkScheme
	builtDeepLinkScheme = scheme
	t.Cleanup(func() { builtDeepLinkScheme = previous })
	t.Setenv(ManifestEnv, "")
	t.Setenv("GOFASTR_ISOLATION", "off")
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", t.TempDir())
	b := New(Config{ID: "launch.example.app", Title: "Launch", Shell: shell, KeepIsolation: true})
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "launch-lifecycle"}))
	if mount {
		site := appui.NewApp("Launch")
		site.Register("/", e2eScreen{}, containerLayout("public"))
		app.Mount(uihost.New(site))
	}
	app.RegisterBattery(b)
	return b, app
}

func TestLaunchCleanupOnStartupFailure(t *testing.T) {
	shell := &launchLifecycleShell{Shell: NewUnsupportedShell()}
	b, app := launchLifecycleApp(t, "notes", shell, false)
	if err := b.Run(app); err == nil || !strings.Contains(err.Error(), "no *uihost.UIHost") {
		t.Fatalf("Run error = %v", err)
	}
	if shell.prepared.Load() != 1 || shell.released.Load() != 1 || shell.ran.Load() != 0 {
		t.Fatalf("prepare/release/run = %d/%d/%d", shell.prepared.Load(), shell.released.Load(), shell.ran.Load())
	}
}

func TestLaunchCleanupAfterShellReturn(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"normal", nil}, {"failure", errors.New("shell fixture failed")}} {
		t.Run(tc.name, func(t *testing.T) {
			shell := &launchLifecycleShell{Shell: NewUnsupportedShell(), runErr: tc.err}
			b, app := launchLifecycleApp(t, "notes", shell, true)
			if err := b.Run(app); !errors.Is(err, tc.err) {
				t.Fatalf("Run = %v, want %v", err, tc.err)
			}
			if shell.prepared.Load() != 1 || shell.released.Load() != 1 || shell.ran.Load() != 1 {
				t.Fatalf("prepare/release/run = %d/%d/%d", shell.prepared.Load(), shell.released.Load(), shell.ran.Load())
			}
		})
	}
}

func TestLaunchSecondaryOwnsItsCleanup(t *testing.T) {
	shell := &launchLifecycleShell{Shell: NewUnsupportedShell(), handled: true}
	b, app := launchLifecycleApp(t, "notes", shell, false)
	if err := b.Run(app); err != nil {
		t.Fatal(err)
	}
	if shell.prepared.Load() != 1 || shell.released.Load() != 0 || shell.ran.Load() != 0 || b.app != nil {
		t.Fatal("secondary started app/shell or borrowed cleanup")
	}
}

func TestLaunchPrepareFailureOwnsItsCleanup(t *testing.T) {
	want := errors.New("prepare fixture failed")
	shell := &launchLifecycleShell{Shell: NewUnsupportedShell(), prepareErr: want}
	b, app := launchLifecycleApp(t, "notes", shell, false)
	if err := b.Run(app); !errors.Is(err, want) {
		t.Fatalf("Run = %v, want %v", err, want)
	}
	if shell.released.Load() != 0 || shell.ran.Load() != 0 || b.app != nil {
		t.Fatal("failed preparation started app/shell or called cleanup")
	}
}

func TestLaunchStillRequiresEmbeddedScheme(t *testing.T) {
	shell := &launchLifecycleShell{Shell: NewUnsupportedShell()}
	b, app := launchLifecycleApp(t, "", shell, false)
	b.cfg.DeepLink = &DeepLinkConfig{Scheme: "notes"}
	if err := b.Run(app); err == nil || !strings.Contains(err.Error(), "no *uihost.UIHost") {
		t.Fatalf("Run = %v", err)
	}
	if shell.prepared.Load() != 0 || shell.released.Load() != 0 {
		t.Fatal("unembedded scheme enabled native launch preparation")
	}
}

func TestLaunchCleanupPrecedesColdLinkMapping(t *testing.T) {
	shell := &launchLifecycleShell{Shell: NewUnsupportedShell(), startupURLs: []string{"notes://a"}}
	b, app := launchLifecycleApp(t, "notes", shell, false)
	b.cfg.DeepLink.OnDeepLink = func(*url.URL) (string, bool) { panic("mapping fixture") }
	defer func() {
		if got := recover(); got != "mapping fixture" {
			t.Fatalf("panic = %v", got)
		}
		if shell.released.Load() != 1 || b.app != nil {
			t.Fatal("cold-link mapping panic leaked resources or started app")
		}
	}()
	_ = b.Run(app)
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func startSimpleDesktopApp(t *testing.T, name, id string, opts ...framework.AppOption) (*Battery, *framework.App, *fakeShell, chan error) {
	t.Helper()
	t.Setenv("GOFASTR_ISOLATION", "off")
	site := appui.NewApp(name)
	site.Register("/", e2eScreen{}, containerLayout("public"))
	shell := newFakeShell()
	b := New(Config{ID: id, Title: name, Shell: shell})
	allOpts := append([]framework.AppOption{framework.WithConfig(framework.AppConfig{Name: strings.ToLower(name)})}, opts...)
	app := framework.NewApp(allOpts...)
	app.Mount(uihost.New(site))
	app.RegisterBattery(b)
	runErr := make(chan error, 1)
	go func() { runErr <- b.Run(app) }()
	return b, app, shell, runErr
}

func TestRunQuitsWhenServerStops(t *testing.T) {
	b, app, shell, runErr := startSimpleDesktopApp(t, "DesktopServerExit", "exit.example.app")
	waitFor(t, "window to open", func() bool { w, _ := b.Window(); return w != nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := app.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runErr:
	case <-time.After(10 * time.Second):
		shell.Quit()
		<-runErr
		t.Fatal("window stayed open after server stopped")
	}
}

func TestRunQuitLogsNoServerStop(t *testing.T) {
	var logs lockedBuffer
	b, _, shell, runErr := startSimpleDesktopApp(t, "DesktopQuiet", "quiet.example.app",
		framework.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	waitFor(t, "window to open", func() bool { w, _ := b.Window(); return w != nil })
	shell.Quit()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after Quit")
	}
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(logs.String(), "server stopped") {
		t.Fatalf("normal quit logged server stop:\n%s", logs.String())
	}
}

func TestStateHandoffSynchronized(t *testing.T) {
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", t.TempDir())
	b, _, shell, runErr := startSimpleDesktopApp(t, "StateHandoff", "state.example.app")
	for b.stateStore() == nil {
	}
	if b.stateStore().Path() == "" {
		t.Fatal("store opened with empty path")
	}
	shell.Quit()
	select {
	case err := <-runErr:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after Quit")
	}
}

func TestNavigatePathRefusesDotSpellings(t *testing.T) {
	for _, p := range []string{
		"/a/../b", "/a/./b", "/a/%2e%2e/b", "/a/%2E%2e/b", "/a/.%2e/b", "/a/%2e./b", "/a/%2e/b",
		"/a/..?x=1", "/a/%2e%2e?x=1", "/a/%2e%2e#top", "/a/..", "/a?next=/../b",
		"/files/..%2f..%2fsecret", "/files/..%2F..%2Fsecret", "/files/%2e%2e%2fsecret", "/files/%2E%2E%2Fsecret",
		"/files/..%5c..%5csecret", "/files/..%5C..%5Csecret", "/a/%2e%2e%2fb", "/files/a%2fb", "/files/a%5cb",
		"/files/name%00.txt", "/files/name%0a", "/files/name%1b", "/files/name%7f", "/files/name%c2%85", "/files/%2e%2e%2fsecret?x=1",
	} {
		if validNavigatePath(p) {
			t.Errorf("validNavigatePath(%q) = true", p)
		}
	}
	for _, p := range []string{"/", "/a/b", "/a/%2e%2e%2e", "/a/b%20c", "/a?source=%2f", "/a/...", "/a/b?next=x.y", "/a/%3Fb?x=1", "/a/%zz"} {
		if !validNavigatePath(p) {
			t.Errorf("validNavigatePath(%q) = false", p)
		}
	}
}

func TestDeepLinkRefusesEncodedSeparators(t *testing.T) {
	b := &Battery{logger: testLogger(t), cfg: Config{DeepLink: &DeepLinkConfig{Scheme: "gofastr-notes"}}}
	for _, raw := range []string{
		"gofastr-notes://files/..%2f..%2fsecret",
		"gofastr-notes://files/%2e%2e%2fsecret",
		"gofastr-notes://files/..%5c..%5csecret",
		"gofastr-notes://files/name%00",
	} {
		if path, ok := b.mapDeepLink(raw); ok {
			t.Errorf("mapDeepLink(%q) = %q, want dropped", raw, path)
		}
	}
	if path, ok := b.mapDeepLink("gofastr-notes://files/report.txt"); !ok || path != "/files/report.txt" {
		t.Fatalf("mapDeepLink(plain) = %q, %v", path, ok)
	}
}

func TestStoppedBatteryRefusesEmptyHost(t *testing.T) {
	b, _ := newTestBattery(t)
	for _, raw := range []string{"http:///x", "http:/x", "http://"} {
		if b.allowNavigation(raw) {
			t.Errorf("allowNavigation(%q) = true", raw)
		}
	}
}

func TestNavigationHostDropsPathAndQuery(t *testing.T) {
	for raw, want := range map[string]string{
		"https://evil.example/cb?code=s3cret#x": "evil.example",
		"http://127.0.0.1:9/notes":              "127.0.0.1:9",
		"http://a\u0085b.example/":              "a%c2%85b.example",
		"http://a%0Ab.example/":                 "",
		"data:text/html,<p>x</p>":               "",
		"http://[::1":                           "",
	} {
		if got := NavigationHost(raw); got != want {
			t.Errorf("NavigationHost(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestCapabilitiesRefuseInputTheyCannotUse(t *testing.T) {
	b, _ := newTestBattery(t)
	const shape = "invalid input for this method"
	for _, tc := range []struct{ capability, method, in, code, message string }{
		{"state", "get", `[1]`, CodeInvalidInput, shape},
		{"state", "set", `[1]`, CodeInvalidInput, shape},
		{"state", "delete", `[1]`, CodeInvalidInput, shape},
		{"state", "keys", `[1]`, CodeInvalidInput, shape},
		{"state", "get", `{"key":"page.a"}`, CodeUnsupported, "not open yet"},
		{"state", "set", `{"key":"page.a","value":1}`, CodeUnsupported, "not open yet"},
		{"state", "delete", `{"key":"page.a"}`, CodeUnsupported, "not open yet"},
		{"state", "keys", `{}`, CodeUnsupported, "not open yet"},
		{"clipboard", "writeText", `[1]`, CodeInvalidInput, shape},
		{"clipboard", "writeText", `{"text":"` + strings.Repeat("a", clipboardTextLimit+1) + `"}`, CodeInvalidInput, "at most 1 MiB"},
		{"dialogs", "openFile", `[1]`, CodeInvalidInput, shape},
		{"dialogs", "saveFile", `[1]`, CodeInvalidInput, shape},
		{"tray", "setTitle", `[1]`, CodeInvalidInput, shape},
		{"notifications", "show", `[1]`, CodeInvalidInput, shape},
		{"notifications", "show", `{"title":"t","subtitle":"` + strings.Repeat("s", 201) + `"}`, CodeInvalidInput, "subtitle must be at most 200"},
		{"window", "setTitle", `[1]`, CodeInvalidInput, shape},
		{"window", "setTitle", `{"title":"` + strings.Repeat("t", 513) + `"}`, CodeInvalidInput, "at most 512"},
		{"window", "setTitle", `{"title":"Notes"}`, CodeUnsupported, "not open yet"},
		{"window", "setPath", `[1]`, CodeInvalidInput, shape},
		{"window", "setChrome", `[1]`, CodeInvalidInput, shape},
		{"window", "setChrome", `{"sidebarWidth":10}`, CodeNotFound, "calling window is not open"},
		{"windows", "open", `[1]`, CodeInvalidInput, shape},
		{"windows", "open", `{"path":"/a","title":"` + strings.Repeat("t", 513) + `"}`, CodeInvalidInput, "at most 512"},
		{"windows", "open", `{"path":"/a","width":-1}`, CodeInvalidInput, "between 0 and 100000"},
		{"windows", "open", `{"path":"/a","height":100001}`, CodeInvalidInput, "between 0 and 100000"},
		{"windows", "focus", `[1]`, CodeInvalidInput, shape},
		{"windows", "focus", `{"id":""}`, CodeInvalidInput, "id is required"},
		{"windows", "close", `{"id":"` + strings.Repeat("w", 65) + `"}`, CodeInvalidInput, "at most 64"},
		{"windows", "post", `[1]`, CodeInvalidInput, shape},
		{"windows", "broadcast", `[1]`, CodeInvalidInput, shape},
	} {
		_, err := callMethod(t, b, tc.capability, tc.method, tc.in)
		var de *Error
		if !errors.As(err, &de) || de.Code != tc.code || !strings.Contains(de.Message, tc.message) {
			t.Errorf("%s.%s(%.40s) = %v, want %s %q", tc.capability, tc.method, tc.in, err, tc.code, tc.message)
		}
	}
}

func TestDialogsPassOnAShellFailureAndRefuseAPathTheyCannotGrant(t *testing.T) {
	broken := errors.New("the dialog service is gone")
	file := filepath.Join(t.TempDir(), "a-file.txt")
	mustWrite(t, file, "x")
	for _, tc := range []struct {
		method string
		set    func(*fakeShell)
		want   error
	}{
		{"openFile", func(s *fakeShell) { s.openFileErr = broken }, broken},
		{"saveFile", func(s *fakeShell) { s.saveFileErr = broken }, broken},
		{"openFolder", func(s *fakeShell) { s.folderErr = broken }, broken},
		{"openFile", func(s *fakeShell) { s.openFileResult = []string{"relative.txt"} }, nil},
		{"saveFile", func(s *fakeShell) { s.saveFileResult = "relative.txt" }, nil},
		{"openFolder", func(s *fakeShell) { s.folderResult = "relative" }, nil},
		{"openFolder", func(s *fakeShell) { s.folderResult = file }, nil},
		{"openFolder", func(s *fakeShell) { s.folderResult = file + ".gone" }, nil},
	} {
		b, shell := newTestBattery(t)
		tc.set(shell)
		_, err := callMethod(t, b, "dialogs", tc.method, `{}`)
		var de *Error
		unusable := errors.As(err, &de) && de.Code == CodeInvalidInput && de.Message == "dialog returned an unusable path"
		if (tc.want != nil && err != tc.want) || (tc.want == nil && !unusable) {
			t.Errorf("dialogs.%s = %v, want %v or an unusable path", tc.method, err, tc.want)
		}
	}
	b, shell := newTestBattery(t)
	res, err := callMethod(t, b, "dialogs", "openFile", `{"filters":[{"name":"Notes","extensions":["md"]}],"multiple":true}`)
	if err != nil || res.(dialogPathsOutput).Paths == nil || len(res.(dialogPathsOutput).Paths) != 0 || shell.dialogCalls != 1 {
		t.Fatalf("a dialog nothing was picked in = (%#v, %v) after %d calls", res, err, shell.dialogCalls)
	}
}

func TestWindowsFocusBringsTheNamedWindowForward(t *testing.T) {
	b, _ := newTestBattery(t)
	main := &fakeWindow{id: MainWindowID}
	markReadyForWindows(b, main)
	res, err := callMethod(t, b, "windows", "open", `{"path":"/panel","style":{"chrome":"none"}}`)
	if err != nil {
		t.Fatal(err)
	}
	opened, _ := b.windowByID(res.(windowsOpenOutput).ID)
	if _, err := callMethod(t, b, "windows", "focus", `{"id":`+quoteJSON(opened.ID())+`}`); err != nil {
		t.Fatal(err)
	}
	if got := opened.(*fakeWindow).focusCount(); got != 1 || main.focusCount() != 0 {
		t.Fatalf("focus counts = %d on the panel and %d on main, want 1 and 0", got, main.focusCount())
	}
	calls := b.shell.(*fakeShell).openWindowCallsList()
	if len(calls) != 1 || calls[0].spec.Style.Chrome != ChromeNone {
		t.Fatalf("open calls = %+v, want one with no chrome", calls)
	}
}

func TestUnsupportedShellRefusesEveryNativeCall(t *testing.T) {
	s := NewUnsupportedShell()
	ctx := context.Background()
	_, openErr := s.OpenWindow("w2", WindowSpec{Path: "/"}, "http://127.0.0.1/")
	_, saveErr := s.Dialogs().SaveFile(ctx, SaveOptions{})
	_, folderErr := s.Dialogs().OpenFolder(ctx)
	for name, err := range map[string]error{
		"OpenWindow": openErr, "SaveFile": saveErr, "OpenFolder": folderErr,
		"WriteText": s.Clipboard().WriteText(ctx, "x"),
	} {
		var de *Error
		if !errors.As(err, &de) || de.Code != CodeUnsupported || !strings.Contains(de.Message, "GOOS="+runtime.GOOS+" GOARCH="+runtime.GOARCH) {
			t.Errorf("%s = %v, want unsupported naming this platform", name, err)
		}
	}
	if s.Appearance() != (Appearance{}) {
		t.Errorf("Appearance = %+v, want the zero value", s.Appearance())
	}
	s.Quit()
}

func TestShellWordsAndSmallAnswers(t *testing.T) {
	ctx := context.Background()
	title, body := AboutText(ctx)
	ctrl, alt, shift := AcceleratorNames(ctx)
	if title != "About" || body != "A desktop application built with gofastr." || ctrl+"+"+alt+"+"+shift != "Ctrl+Alt+Shift" {
		t.Errorf("words = %q %q %q %q %q", title, body, ctrl, alt, shift)
	}
	if err := ValidateAppVersion("1.2.3-rc.1"); err != nil {
		t.Errorf("ValidateAppVersion of a semantic version = %v", err)
	}
	if err := ValidateAppVersion("1.2"); err == nil {
		t.Error("ValidateAppVersion accepted 1.2")
	}
	b, _ := newTestBattery(t)
	if b.LocalUserID() != "" || !slices.Equal(b.ReservedEmbedPrefixes(), []string{bridgePrefix}) {
		t.Errorf("before Init: user %q, reserved %v", b.LocalUserID(), b.ReservedEmbedPrefixes())
	}
	if b.windowWidth() != 1024 || b.windowHeight() != 768 {
		t.Errorf("default size = %dx%d, want 1024x768", b.windowWidth(), b.windowHeight())
	}
	sized := New(Config{ID: "sized.example.app", Width: 640, Height: 480, Shell: newFakeShell()})
	if sized.windowWidth() != 640 || sized.windowHeight() != 480 {
		t.Errorf("configured size = %dx%d, want 640x480", sized.windowWidth(), sized.windowHeight())
	}
	var got string
	report := WindowConfig{OnWindowFrame: func(id string, f Frame) { got = fmt.Sprintf("%s %d", id, f.Width) }}.WindowFrameReporter()
	report(&fakeWindow{id: "w2"}, Frame{Width: 300})
	if got != "w2 300" {
		t.Errorf("OnWindowFrame saw %q, want w2 300", got)
	}
	app, registered := newManifestApp("Found", "found.example.app", newFakeShell())
	if found, err := FromApp(app); err != nil || found != registered {
		t.Errorf("FromApp = %p, %v; want %p", found, err, registered)
	}
	if found, err := FromApp(framework.NewApp()); err == nil || found != nil {
		t.Errorf("FromApp of an app with no desktop battery = %v, %v", found, err)
	}
}

type brokenWindow struct{ *fakeWindow }

var errNativeGone = errors.New("the native view is gone")

func (brokenWindow) Focus() error                             { return errNativeGone }
func (brokenWindow) Close() error                             { return errNativeGone }
func (brokenWindow) SetTitle(string) error                    { return errNativeGone }
func (brokenWindow) SetSidebarWidth(int) error                { return errNativeGone }
func (brokenWindow) Eval(string) error                        { return errNativeGone }
func (brokenWindow) Snapshot(context.Context) ([]byte, error) { return nil, errNativeGone }

func TestCapabilitiesPassOnAWindowThatFails(t *testing.T) {
	b, _ := newTestBattery(t)
	logs := &swapLogCapture{}
	b.logger = slog.New(logs)
	main, panel := brokenWindow{&fakeWindow{id: MainWindowID}}, brokenWindow{&fakeWindow{id: "w2"}}
	b.windowMu.Lock()
	b.window, b.windows["main"], b.windows["w2"], b.winOrder = main, main, panel, []string{"w2"}
	b.windowMu.Unlock()
	for _, tc := range []struct{ capability, method, in string }{
		{"window", "setTitle", `{"title":"Notes"}`},
		{"window", "setChrome", `{"sidebarWidth":10}`},
		{"window", "snapshot", `{}`},
		{"windows", "focus", `{"id":"w2"}`},
		{"windows", "close", `{"id":"w2"}`},
		{"windows", "post", `{"to":"w2","name":"ping"}`},
	} {
		if _, err := callMethod(t, b, tc.capability, tc.method, tc.in); err != errNativeGone {
			t.Errorf("%s.%s = %v, want the window's own error", tc.capability, tc.method, err)
		}
	}
	if _, open := b.windowByID("w2"); !open {
		t.Error("a window whose Close failed was forgotten")
	}
	res, err := callMethod(t, b, "windows", "broadcast", `{"name":"ping"}`)
	if err != nil || res.(windowsBroadcastOutput).Delivered != 0 {
		t.Errorf("broadcast to a broken window = %+v, %v; want none delivered", res, err)
	}
	store := withStore(t, b)
	if _, err := callMethod(t, b, "state", "set", `{"key":"page.a","value":1}`); err != nil {
		t.Errorf("state.set with no window to tell = %v, want the value stored", err)
	}
	if found, _ := store.Get("page.a", new(int)); !found {
		t.Error("state.set did not store the value")
	}
	b.deliverDeepLink(main, "notes://open/7", "/open/7")
	b.deliverNotificationClick(main, Notification{Title: "Saved", Path: "/open/7"})
	for _, want := range []string{
		"broadcasting an event to a window failed window=w2",
		"announcing a state change failed key=page.a",
		"focusing the main window for a deep link failed",
		"navigate eval failed path=/open/7",
		"emitting the deep_link event failed",
		"focusing the main window for a notification click failed",
	} {
		if !strings.Contains(logs.text(), want) {
			t.Errorf("log lacks %q:\n%s", want, logs.text())
		}
	}
}

// PROPERTY
//
//	The desktop local identity is a FALLBACK for an app that has no
//	authentication battery. It never speaks for a request another
//	battery has already decided about, including when that decision
//	was "this request is anonymous".
//
// WHY (the deep finding, sec-auditor 2026-09-04; PROVEN by execution)
//
//	The local identity's doc comment said, before this fix:
//
//	  "Within desktop mode it is a FALLBACK: a user already in the
//	   context (battery/auth's session middleware ahead of it ...) is
//	   never overridden. ... it is what lets an app that mounts both
//	   auth and desktop keep auth's identity end to end."
//
//	The implementation tests for that with
//
//	  if _, ok := handler.GetUser(r.Context()); !ok { ...install local... }
//
//	but battery/auth's anonymous path is
//
//	  session_middleware.go:89   ctx := handler.SetUser(r.Context(), nil)
//
//	and handler.GetUser type-asserts, so a stored nil comes back
//	ok=FALSE. Auth's explicit "nobody is signed in" is byte-identical to
//	"no middleware ran". Desktop then installs its local identity -
//	whose GetRoles() is ["admin"] (framework/localapp/identity.go,
//	User.GetRoles).
//
//	Measured on this tree: a request auth marked anonymous reaches the
//	handler with roles ["admin"]. In an app that mounts battery/auth (and
//	battery/admin, which authorizes through exactly that structural
//	GetRoles() interface: admin.go:273, rbac_admin.go:569) a signed-out
//	desktop window is an administrator.
//
//	It is worse than a single wrong answer, because the outcome depends
//	on battery REGISTRATION ORDER: if desktop's Use is installed first,
//	auth's anon path overwrites the local user with nil and the request
//	is anonymous instead. Two orderings, two security postures, no test.
//
// FIX SHAPE: decide at Init, not per request. battery/auth installs the
// framework/owner extractor from its package init(), so
// a FOREIGN owner.GetExtractor() (one the desktop battery did not
// install itself) is a reliable "an auth battery is linked into this
// binary" signal, installOwnerExtractor keys on exactly that. When it is true, the desktop battery
// installs no identity at all and auth owns identity end to end. The
// ["admin"] role stays as-is for the auth-free desktop app, which is
// what localuser_test.go pins.

// TestAnonDecisionIsNotOverridden is the core pin.
func TestAnonDecisionIsNotOverridden(t *testing.T) {
	// Stand in for battery/auth being linked into the binary: its
	// package init() installs the framework/owner extractor, which is
	// the signal the fix keys on.
	prev := owner.GetExtractor()
	owner.SetExtractor(func(context.Context) (any, bool) { return nil, false })
	t.Cleanup(func() { owner.SetExtractor(prev) })

	b, _ := newTestBattery(t)
	b.user = localapp.ForID("0123456789abcdef0123456789abcdef")
	b.installOwnerExtractor() // the seam Init runs; it already sees the foreign extractor
	b.armGate()

	var roles []string
	var sawUser bool
	h := b.localUserMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := handler.GetUser(r.Context())
		sawUser = ok
		if rh, ok := u.(interface{ GetRoles() []string }); ok {
			roles = rh.GetRoles()
		}
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	// Exactly what battery/auth's anonymous path leaves behind.
	req = req.WithContext(handler.SetUser(req.Context(), nil))
	h.ServeHTTP(httptest.NewRecorder(), req)

	if sawUser || len(roles) > 0 {
		t.Fatalf("a request another battery marked ANONYMOUS reached the handler as roles=%v.\n"+
			"battery/auth's SetUser(ctx, nil) is indistinguishable from \"no middleware ran\", so the desktop "+
			"FALLBACK overrode auth's decision and made a signed-out window an administrator", roles)
	}
}

func TestAppOwnerOverrideSkipsLocalUser(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(nil)
	t.Cleanup(func() { owner.SetExtractor(prev) })
	b, _ := newTestBattery(t)
	b.app = framework.NewApp(framework.WithOwnerExtractor(handler.GetUser))
	b.installOwnerExtractor()
	if !b.authOwnsIdentity || owner.GetExtractor() != nil {
		t.Fatal("local identity installed despite app owner override")
	}
}

// TestLocalIdentityStillFillsInAlone is the anti-vacuity half: with no
// auth battery in the process, the desktop app must still get its
// owner id, or every owner-scoped screen goes blank.
func TestLocalIdentityStillFillsInAlone(t *testing.T) {
	prev := owner.GetExtractor()
	owner.SetExtractor(nil)
	t.Cleanup(func() { owner.SetExtractor(prev) })

	b, _ := newTestBattery(t)
	b.user = localapp.ForID("0123456789abcdef0123456789abcdef")
	b.installOwnerExtractor()
	b.armGate()

	var gotID string
	h := b.localUserMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := handler.GetUser(r.Context()); ok {
			if ih, ok := u.(interface{ GetID() string }); ok {
				gotID = ih.GetID()
			}
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if gotID != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("the local identity did not reach the handler (got %q); an auth-free desktop app has no owner id", gotID)
	}
}

// TestUnarmedGateInstallsNoIdentity pins the --serve posture: with the
// boot gate unarmed there is no window handshake, so no anonymous
// browser may become the local admin.
func TestUnarmedGateInstallsNoIdentity(t *testing.T) {
	b, _ := newTestBattery(t)
	b.user = localapp.ForID("0123456789abcdef0123456789abcdef")

	sawUser := false
	h := b.localUserMiddleware()(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawUser = handler.GetUser(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	if sawUser {
		t.Fatal("an unarmed (--serve / $PORT) request received the local admin identity")
	}
}
