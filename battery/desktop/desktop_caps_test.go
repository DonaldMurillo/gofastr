package desktop

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop/appstate"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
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
