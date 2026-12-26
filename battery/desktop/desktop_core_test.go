package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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
