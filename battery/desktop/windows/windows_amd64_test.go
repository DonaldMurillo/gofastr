//go:build windows && amd64

package windows

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows/registry"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/win32"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/windowtest"
)

func copyDataFor(t *testing.T, rawURL string) (*copyDataMessage, []uint16) {
	t.Helper()
	wide, err := syscall.UTF16FromString(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	return &copyDataMessage{Tag: copyDataDeepLink, Bytes: uint32(len(wide) * 2), Data: uintptr(unsafe.Pointer(&wide[0]))}, wide
}

func receiveFor(t *testing.T, s *winShell, hwnd uintptr, rawURL string) uintptr {
	t.Helper()
	msg, wide := copyDataFor(t, rawURL)
	got := s.receiveDeepLink(hwnd, uintptr(unsafe.Pointer(msg)))
	runtime.KeepAlive(msg)
	runtime.KeepAlive(wide)
	return got
}

func waitUntil(cond func() bool) {
	deadline := time.Now().Add(5 * time.Second)
	for !cond() && !time.Now().After(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

func TestReceiveDeepLinkOnAnyAppWindow(t *testing.T) {
	const mainHwnd, settingsHwnd, widgetHwnd, foreignHwnd = 0x100, 0x200, 0x300, 0x400
	got := make(chan string, 4)
	s := &winShell{
		hwnd: mainHwnd, deepLinkScheme: "notes",
		onDeepLink:  func(raw string) { got <- raw },
		windowsHWND: map[uintptr]*winWindow{mainHwnd: {id: "main"}, settingsHwnd: {id: "settings"}, widgetHwnd: {id: "w2"}},
	}
	for _, hwnd := range []uintptr{mainHwnd, settingsHwnd, widgetHwnd} {
		if r := receiveFor(t, s, hwnd, "notes://a/b"); r != 1 {
			t.Fatalf("receiveDeepLink(%#x) = %d, want 1", hwnd, r)
		}
		select {
		case raw := <-got:
			if raw != "notes://a/b" {
				t.Fatalf("delivered %q", raw)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("URL on %#x never reached OnDeepLink", hwnd)
		}
	}
	if receiveFor(t, s, foreignHwnd, "notes://a/b") != 0 || receiveFor(t, s, 0, "notes://a/b") != 0 {
		t.Fatal("receiveDeepLink accepted foreign or zero hwnd")
	}
}

func TestActivationTargetsMainWindow(t *testing.T) {
	if got := (&winShell{hwnd: 0x100}).activationTarget(0x200); got != 0x100 {
		t.Fatalf("activationTarget = %#x, want 0x100", got)
	}
	if got := (&winShell{}).activationTarget(0x200); got != 0x200 {
		t.Fatalf("activationTarget with no main = %#x, want 0x200", got)
	}
}

func TestReceiveDeepLinkKeepsArrivalOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s := &winShell{
		hwnd: 0x100, deepLinkScheme: "notes",
		windowsHWND: map[uintptr]*winWindow{0x100: {id: "main"}},
		onDeepLink: func(raw string) {
			mu.Lock()
			order = append(order, raw)
			mu.Unlock()
			if raw == "notes://first" {
				once.Do(func() { close(entered) })
				<-release
			}
		},
	}
	if r := receiveFor(t, s, 0x100, "notes://first"); r != 1 {
		t.Fatalf("first receive = %d", r)
	}
	<-entered
	if r := receiveFor(t, s, 0x100, "notes://second"); r != 1 {
		t.Fatalf("second receive = %d", r)
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	early := len(order)
	mu.Unlock()
	close(release)
	if early != 1 {
		t.Fatalf("OnDeepLink ran %d times concurrently, want 1", early)
	}
	waitUntil(func() bool { mu.Lock(); defer mu.Unlock(); return len(order) == 2 })
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(order, []string{"notes://first", "notes://second"}) {
		t.Fatalf("delivery order = %q", order)
	}
}

func TestDeepLinkLineSurvivesPanic(t *testing.T) {
	got := make(chan string, 1)
	var l deepLinkLine
	deliver := func(raw string) {
		if raw == "notes://boom" {
			panic("host callback")
		}
		got <- raw
	}
	l.push("notes://boom", deliver)
	l.push("notes://next", deliver)
	select {
	case raw := <-got:
		if raw != "notes://next" {
			t.Fatalf("delivered %q", raw)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("URL after panicking callback never delivered")
	}
}

func TestDeepLinkLineDropsOldestPastBound(t *testing.T) {
	var mu sync.Mutex
	var got []string
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	deliver := func(raw string) {
		if raw == "stall" {
			once.Do(func() { close(entered) })
			<-release
		}
		mu.Lock()
		got = append(got, raw)
		mu.Unlock()
	}
	var l deepLinkLine
	l.push("stall", deliver)
	<-entered
	for i := range maxPendingDeepLinks + 1 {
		l.push(string(rune('a'+i)), deliver)
	}
	close(release)
	waitUntil(func() bool { l.mu.Lock(); defer l.mu.Unlock(); return !l.draining })
	mu.Lock()
	defer mu.Unlock()
	if len(got) != maxPendingDeepLinks+1 || got[0] != "stall" || got[1] != "b" {
		t.Fatalf("delivered %q, want stall then b..", got)
	}
}

func TestActivationKeepsMaximizedWindow(t *testing.T) {
	if activationShowCmd(false) != win32.SW_SHOW || activationShowCmd(true) != win32.SW_RESTORE {
		t.Fatal("activationShowCmd wrong")
	}
}

func TestProtocolURLsFiltersSchemeAndLength(t *testing.T) {
	longURL := "notes://host/" + strings.Repeat("x", maxProtocolURL)
	got := protocolURLs([]string{"notes://one/path", "NOTES://two/path", "other://ignored", "not a URL", longURL}, "notes")
	if !reflect.DeepEqual(got, []string{"notes://one/path", "NOTES://two/path"}) {
		t.Fatalf("protocolURLs() = %#v", got)
	}
}

func checkRegistryValue(t *testing.T, key registry.Key, name, want string) {
	t.Helper()
	if got, _, err := key.GetStringValue(name); err != nil || got != want {
		t.Fatalf("registry value %q = %q (%v), want %q", name, got, err, want)
	}
}

func TestRegisterUserProtocolAndRefuseDifferentOwner(t *testing.T) {
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	token := hex.EncodeToString(suffix[:])
	scheme, appID := "gofastr-test-"+token, "test.gofastr."+token
	classPath := `Software\Classes\` + scheme
	t.Cleanup(func() {
		for _, p := range []string{classPath + `\shell\open\command`, classPath + `\shell\open`, classPath + `\shell`, classPath} {
			_ = registry.DeleteKey(registry.CURRENT_USER, p)
		}
	})
	if err := registerUserProtocol(scheme, appID, "Test App"); err != nil {
		t.Fatal(err)
	}
	root, err := registry.OpenKey(registry.CURRENT_USER, classPath, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	checkRegistryValue(t, root, "", "URL:Test App Protocol")
	checkRegistryValue(t, root, "GoFastrAppID", appID)
	checkRegistryValue(t, root, "URL Protocol", "")
	_ = root.Close()
	cmdKey, err := registry.OpenKey(registry.CURRENT_USER, classPath+`\shell\open\command`, registry.QUERY_VALUE)
	if err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	checkRegistryValue(t, cmdKey, "", `"`+exe+`" "%1"`)
	_ = cmdKey.Close()
	if err := registerUserProtocol(scheme, "other.gofastr."+token, "Other App"); err == nil {
		t.Fatal("accepted scheme owned by another app")
	}
}

func TestTrayMessageReportsABalloonClick(t *testing.T) {
	var clicks []desktop.Notification
	s := &winShell{tray: &trayState{}, onNotificationClick: func(n desktop.Notification) { clicks = append(clicks, n) }}
	want := desktop.Notification{Title: "Report ready", Path: "/report"}
	s.tray.balloons.waiting = []waitingBalloon{{n: want}}
	for _, event := range []uintptr{ninBalloonShow, ninBalloonUserClick, ninBalloonUserClick} {
		s.onTrayMessage(event)
	}
	if len(clicks) != 1 || clicks[0] != want {
		t.Fatalf("clicks = %+v, want %+v once", clicks, want)
	}
}

func TestShellCallbackPanicIsContained(t *testing.T) {
	panicked := make(chan struct{})
	deliverOnGoroutine(func() { defer close(panicked); panic("host menu handler") })
	<-panicked
	next := make(chan struct{})
	deliverOnGoroutine(func() { close(next) })
	select {
	case <-next:
	case <-time.After(5 * time.Second):
		t.Fatal("callback after panic never ran")
	}
}

func TestReadShellItemArrayUsesCountAndItemSlots(t *testing.T) {
	var calls []string
	var released []uintptr
	api := shellItemArrayAPI{
		getCount: func(_ uintptr, count *uint32) error { calls = append(calls, "GetCount"); *count = 2; return nil },
		getItemAt: func(_ uintptr, index uint32, item *uintptr) error {
			calls = append(calls, "GetItemAt")
			*item = uintptr(index + 100)
			return nil
		},
		release: func(item uintptr) { released = append(released, item) },
		path:    func(item uintptr) (string, error) { return map[uintptr]string{100: "a.txt", 101: "b.txt"}[item], nil },
	}
	got, err := readShellItemArray(7, api)
	if err != nil || !reflect.DeepEqual(got, []string{"a.txt", "b.txt"}) || !reflect.DeepEqual(calls, []string{"GetCount", "GetItemAt", "GetItemAt"}) || !reflect.DeepEqual(released, []uintptr{100, 101}) {
		t.Fatalf("got=%v calls=%v released=%v err=%v", got, calls, released, err)
	}
}

func TestShellItemArrayVTableSlots(t *testing.T) {
	if shellItemArrayGetCountSlot != 7 || shellItemArrayGetItemAtSlot != 8 {
		t.Fatalf("IShellItemArray slots = (%d, %d), want (7, 8)", shellItemArrayGetCountSlot, shellItemArrayGetItemAtSlot)
	}
}

func TestReadShellItemArrayReturnsGetCountError(t *testing.T) {
	wantErr := errors.New("GetCount failed")
	called := 0
	api := shellItemArrayAPI{
		getCount:  func(_ uintptr, _ *uint32) error { called++; return wantErr },
		getItemAt: func(uintptr, uint32, *uintptr) error { t.Fatal("GetItemAt called"); return nil },
		release:   func(uintptr) { t.Fatal("release called") },
		path:      func(uintptr) (string, error) { t.Fatal("path called"); return "", nil },
	}
	if got, err := readShellItemArray(7, api); !errors.Is(err, wantErr) || got != nil || called != 1 {
		t.Fatalf("got=%v calls=%d err=%v", got, called, err)
	}
}

func TestImmersiveDarkModeFollowsAppsTheme(t *testing.T) {
	if immersiveDarkModeValue(true) != 0 || immersiveDarkModeValue(false) != 1 {
		t.Fatal("immersiveDarkModeValue wrong")
	}
}

func TestCustomCaptionMarginsReserveMenuAndCaption(t *testing.T) {
	style := desktop.WindowStyle{Chrome: desktop.ChromeUnified}
	if got := customCaptionMargins(style, false, 96); got.Top != customCaptionHeight(96) || got.Top <= 0 {
		t.Fatalf("menu-less caption margin = %+v", got)
	}
	if customCaptionMargins(style, true, 96) != (win32.Margins{}) || customCaptionMargins(desktop.WindowStyle{}, false, 96) != (win32.Margins{}) {
		t.Fatal("unexpected non-zero caption margin")
	}
}

func TestImmersiveColorSetMessage(t *testing.T) {
	setting, err := syscall.UTF16PtrFromString("ImmersiveColorSet")
	if err != nil {
		t.Fatal(err)
	}
	if !isImmersiveColorSetMessage(wmSettingChange, uintptr(unsafe.Pointer(setting))) {
		t.Fatal("WM_SETTINGCHANGE ImmersiveColorSet not recognized")
	}
	if isImmersiveColorSetMessage(wmSettingChange, 0) || isImmersiveColorSetMessage(wmSettingChange+1, uintptr(unsafe.Pointer(setting))) {
		t.Fatal("unrelated setting-change recognized")
	}
	runtime.KeepAlive(setting)
}

func TestSplitMultiSZ(t *testing.T) {
	var buf []uint16
	for _, s := range []string{"fr-CA", "en-US"} {
		u, _ := syscall.UTF16FromString(s)
		buf = append(buf, u...)
	}
	buf = append(buf, 0)
	if !reflect.DeepEqual(splitMultiSZ(buf), []string{"fr-CA", "en-US"}) || splitMultiSZ([]uint16{0, 0}) != nil {
		t.Fatal("splitMultiSZ wrong")
	}
}

func TestPreferredLanguagesLive(t *testing.T) {
	if got := preferredLanguages(); len(got) == 0 || got[0] == "" {
		t.Fatalf("preferredLanguages = %q", got)
	}
}

func TestWebviewUserDataDirUsesApplicationID(t *testing.T) {
	base := t.TempDir()
	first := webviewUserDataDirAt(base, "notes.example.app", "Same Title")
	second := webviewUserDataDirAt(base, "calendar.example.app", "Same Title")
	if first == second || webviewUserDataDirAt(base, "notes.example.app", "Different Title") != first || filepath.Base(first) != "WebView2" || filepath.Base(filepath.Dir(first)) == "Same Title" {
		t.Fatalf("profile path wrong: first=%q second=%q", first, second)
	}
}

func TestWebviewUserDataDirUsesTitleWhenNoApplicationID(t *testing.T) {
	base := t.TempDir()
	if got, want := webviewUserDataDirAt(base, "", "Same Title"), filepath.Join(base, "gofastr", "Same-Title", "WebView2"); got != want {
		t.Fatalf("fallback = %q, want %q", got, want)
	}
}

func TestWebView2LoaderCandidatesExcludeWorkingDirectory(t *testing.T) {
	executable := filepath.Join("C:", "apps", "gofastr", "app.exe")
	want := []string{filepath.Join("C:", "override", "WebView2Loader.dll"), filepath.Join("C:", "apps", "gofastr", "WebView2Loader.dll")}
	if !reflect.DeepEqual(webView2LoaderCandidates(filepath.Join("C:", "override", "WebView2Loader.dll"), executable), want) || len(webView2LoaderCandidates("", "")) != 0 {
		t.Fatal("webView2LoaderCandidates wrong")
	}
}

func TestQuitBeforeMainWindowIsKept(t *testing.T) {
	s := &winShell{running: true}
	s.Quit()
	if !s.quitBeforeRun.Load() {
		t.Fatal("Quit before main window dropped")
	}
}

func TestTrayTitleDuringInstall(t *testing.T) {
	s, cfg, start := &winShell{}, &desktop.Tray{Title: "default"}, make(chan struct{})
	var calls sync.WaitGroup
	calls.Go(func() {
		<-start
		for range 20 {
			s.installTray(cfg)
		}
	})
	calls.Go(func() {
		<-start
		for range 100 {
			_ = s.SetTrayTitle("updated")
		}
	})
	close(start)
	calls.Wait()
}

func TestClosedWindowRefusesMutations(t *testing.T) {
	window := &winWindow{shell: New().(*winShell), id: "closed", hwnd: 42, webview: 43, title: "Original"}
	window.closed.Store(true)
	windowtest.Closed(t, window)
}

func TestCloseReturnsWhenAlreadyClosed(t *testing.T) {
	w := &winWindow{}
	w.closed.Store(true)
	if err := w.Close(); err != nil {
		t.Fatalf("Close returned %v", err)
	}
}

func TestCloseWindowOnUIThreadGuardsInvalidWindows(t *testing.T) {
	var calls int
	send := func(uintptr, uint32, uintptr, uintptr) { calls++ }
	closeWindowOnUIThread(0, false, send)
	closeWindowOnUIThread(42, true, send)
	if calls != 0 {
		t.Fatalf("sent %d close messages for invalid window", calls)
	}
	closeWindowOnUIThread(42, false, send)
	if calls != 1 {
		t.Fatalf("sent %d close messages, want 1", calls)
	}
}
