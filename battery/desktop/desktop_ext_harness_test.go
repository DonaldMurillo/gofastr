package desktop_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/desktoptest"
	appui "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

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

type uiScreen struct{ heading string }

func (s uiScreen) Render() render.HTML {
	return html.Heading(html.HeadingConfig{Level: 1}, render.Text(s.heading))
}

func uiApp(t *testing.T, cfg desktop.Config) (*framework.App, *desktop.Battery) {
	t.Helper()
	return uiAppWith(t, cfg, framework.AppConfig{Name: "uiharness"})
}

func uiAppWith(t *testing.T, cfg desktop.Config, appCfg framework.AppConfig) (*framework.App, *desktop.Battery) {
	t.Helper()
	t.Setenv("GOFASTR_ISOLATION", "off")
	site := appui.NewApp("UIHarness")
	layout := containerLayout("app")
	site.SetDefaultLayout(layout)
	site.Register("/", uiScreen{"UI home"}, layout)
	site.Register("/two", uiScreen{"Screen two"}, layout)
	site.Register("/settings", uiScreen{"Settings screen"}, layout)

	app := framework.NewApp(framework.WithConfig(appCfg))
	app.Mount(uihost.New(site))
	if cfg.ID == "" {
		cfg.ID = "ui.harness.test"
	}
	if cfg.Shell == nil {
		cfg.Shell = desktoptest.NewShell()
	}
	d := desktop.New(cfg)
	app.RegisterBattery(d)
	return app, d
}

func wsApp(t *testing.T, cfg desktop.Config, dir string, logger *slog.Logger) (*framework.App, *desktop.Battery) {
	t.Helper()
	t.Setenv("GOFASTR_ISOLATION", "off")
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", dir)
	site := appui.NewApp("Window state")
	layout := containerLayout("app")
	site.SetDefaultLayout(layout)
	site.Register("/", uiScreen{"Home"}, layout)
	site.Register("/two", uiScreen{"Two"}, layout)
	site.Register("/settings", uiScreen{"Settings"}, layout)

	opts := []framework.AppOption{framework.WithConfig(framework.AppConfig{Name: "windowstate"})}
	if logger != nil {
		opts = append(opts, framework.WithLogger(logger))
	}
	app := framework.NewApp(opts...)
	app.Mount(uihost.New(site))
	if cfg.ID == "" {
		cfg.ID = "windowstate.test"
	}
	if cfg.Shell == nil {
		cfg.Shell = desktoptest.NewShell()
	}
	d := desktop.New(cfg)
	app.RegisterBattery(d)
	return app, d
}

func chromeApp(t *testing.T, cfg desktop.Config) (*desktoptest.Harness, *desktop.Battery) {
	t.Helper()
	app, d := uiApp(t, cfg)
	return desktoptest.Run(t, app, d), d
}

func openPath(t *testing.T, h *desktoptest.Harness, path string) string {
	t.Helper()
	var opened struct {
		ID string `json:"id"`
	}
	h.Call("windows", "open", map[string]any{"path": path}).MustResult(t, &opened)
	if opened.ID == "" {
		t.Fatalf("windows.open(%q) returned no id", path)
	}
	return opened.ID
}

func eventsNamed(evs []desktoptest.Event, name string) []desktoptest.Event {
	var out []desktoptest.Event
	for _, ev := range evs {
		if ev.Name == name {
			out = append(out, ev)
		}
	}
	return out
}

func postRaw(t *testing.T, h *desktoptest.Harness, path, body string) *desktoptest.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, h.URL(path), http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Body = io.NopCloser(strings.NewReader(body))
		req.ContentLength = int64(len(body))
	}
	req.Header.Set("Content-Type", "application/json")
	return h.Do(req)
}

func assertStrangerStatus(t *testing.T, h *desktoptest.Harness, method, path, body string, want int) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, h.URL(path), r)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := h.Stranger().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("stranger %s %s = %d, want %d", method, path, resp.StatusCode, want)
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *syncBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func windowsJSON(t *testing.T, dir, id string) map[string]struct {
	Frame *desktop.Frame `json:"frame"`
	Path  string         `json:"path"`
} {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, id, "state.json"))
	if err != nil {
		return nil
	}
	var f struct {
		Entries struct {
			Windows map[string]struct {
				Frame *desktop.Frame `json:"frame"`
				Path  string         `json:"path"`
			} `json:"windows"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("state.json does not decode: %v", err)
	}
	return f.Entries.Windows
}

func TestSettingsWindowFromEveryEntryPoint(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{
		Title:    "UI",
		Settings: &desktop.WindowSpec{Path: "/settings", Title: "Preferences", Width: 500, Height: 400},
		Menu: &desktop.Menu{Items: []desktop.MenuItem{
			{Title: testPhrase("File"), Children: []desktop.MenuItem{{Title: testPhrase("Settings…"), Role: desktop.RoleSettings}}},
		}},
		Tray: &desktop.Tray{Title: "UI", Menu: &desktop.Menu{Items: []desktop.MenuItem{
			{Title: testPhrase("Settings…"), Role: desktop.RoleSettings},
		}}},
	})
	h.OpenSettings()
	h.Wait("settings window", func() bool { return len(h.WindowIDs()) == 2 })
	calls := h.Shell.OpenWindowCalls()
	if len(calls) != 1 || calls[0].ID != "settings" || calls[0].Spec.Title != "Preferences" || calls[0].Spec.Width != 500 || calls[0].Spec.Height != 400 || calls[0].URL != h.URL("/settings") {
		t.Fatalf("OpenWindow calls = %+v", calls)
	}
	h.Get("/settings").AssertStatus(t, http.StatusOK).AssertContains(t, "Settings screen")

	h.ClickMenu("File", "Settings…")
	h.ClickTray("Settings…")
	var opened struct {
		ID string `json:"id"`
	}
	h.Call("windows", "openSettings", nil).MustResult(t, &opened)
	if opened.ID != "settings" || len(h.Shell.OpenWindowCalls()) != 1 || h.Window("settings").Focuses() != 3 {
		t.Fatalf("re-entry opened=%+v calls=%d focuses=%d", opened, len(h.Shell.OpenWindowCalls()), h.Window("settings").Focuses())
	}

	var list struct {
		Windows []struct {
			ID, Title string
		} `json:"windows"`
	}
	h.Call("windows", "list", nil).MustResult(t, &list)
	if len(list.Windows) != 2 || list.Windows[0].ID != "main" || list.Windows[1].Title != "Preferences" {
		t.Fatalf("windows.list = %+v", list.Windows)
	}
	h.Call("windows", "close", map[string]any{"id": "main"}).AssertCode(t, desktop.CodeInvalidInput)
	h.Call("windows", "close", map[string]any{"id": "settings"}).AssertOK(t)
	if len(h.WindowIDs()) != 1 || !h.Window("settings").Closed() {
		t.Fatalf("after close ids=%v closed=%v", h.WindowIDs(), h.Window("settings").Closed())
	}
	h.OpenSettings()
	h.Wait("second settings window", func() bool { return len(h.Shell.OpenWindowCalls()) == 2 })
	h.CloseWindow("settings")
	h.OpenSettings()
	h.Wait("third settings window", func() bool { return len(h.Shell.OpenWindowCalls()) == 3 })
	h.Call("windows", "focus", map[string]any{"id": "nope"}).AssertCode(t, desktop.CodeNotFound)
}

func TestSettingsUnconfiguredIsUnsupported(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{})
	h.Call("windows", "openSettings", nil).AssertCode(t, desktop.CodeUnsupported)
	if _, err := d.OpenSettings(context.Background()); err == nil {
		t.Fatal("OpenSettings without Config.Settings succeeded")
	}
	var opened struct {
		ID string `json:"id"`
	}
	h.Call("windows", "open", map[string]any{"path": "/two", "title": "Two"}).MustResult(t, &opened)
	if opened.ID != "w2" {
		t.Fatalf("windows.open id = %q, want w2", opened.ID)
	}
	h.Call("windows", "open", map[string]any{"path": "https://evil.example/"}).AssertCode(t, desktop.CodeInvalidInput)
}

func TestTrayTitleFromGoAndFromThePage(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{Tray: &desktop.Tray{Title: "Tray", Tooltip: testPhrase("tip")}})
	cfg, _ := h.Shell.Config()
	if h.Shell.TrayTitle() != "Tray" || cfg.Tray == nil || cfg.Tray.Tooltip.English() != "tip" {
		t.Fatalf("tray=%q cfg=%+v", h.Shell.TrayTitle(), cfg.Tray)
	}
	if err := d.SetTrayTitle("Tray (1)"); err != nil || h.Shell.TrayTitle() != "Tray (1)" {
		t.Fatalf("SetTrayTitle err=%v title=%q", err, h.Shell.TrayTitle())
	}
	h.Call("tray", "setTitle", map[string]any{"title": "Tray (2)"}).AssertOK(t)
	if h.Shell.TrayTitle() != "Tray (2)" {
		t.Fatalf("title = %q", h.Shell.TrayTitle())
	}
	h.Call("tray", "setTitle", map[string]any{"title": strings.Repeat("x", 65)}).AssertCode(t, desktop.CodeInvalidInput)
	if h.Shell.TrayTitle() != "Tray (2)" {
		t.Fatalf("over-long title changed tray to %q", h.Shell.TrayTitle())
	}
}

func TestTrayUnconfiguredIsUnsupported(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{})
	h.Call("tray", "setTitle", map[string]any{"title": "x"}).AssertCode(t, desktop.CodeUnsupported)
	if got := h.Shell.TrayTitle(); got != "" {
		t.Fatalf("tray title = %q, want empty", got)
	}
}

func TestNotificationGateAsThePageSeesIt(t *testing.T) {
	t.Run("unanswered prompt denies and persists", func(t *testing.T) {
		h, d := chromeApp(t, desktop.Config{})
		show := map[string]any{"title": "Hi", "body": "there"}
		h.Call("notifications", "show", show).AssertCode(t, desktop.CodeDenied)
		prompts := h.Shell.Prompts()
		if len(prompts) != 1 || prompts[0].Capability != "notifications" || prompts[0].Method != "show" || prompts[0].Permission != "notifications:show" {
			t.Fatalf("prompts = %+v", prompts)
		}
		h.Call("notifications", "show", show).AssertCode(t, desktop.CodeDenied)
		if len(h.Shell.Prompts()) != 1 || len(h.Shell.Notifications()) != 0 {
			t.Fatalf("prompts=%d notifs=%d", len(h.Shell.Prompts()), len(h.Shell.Notifications()))
		}
		if err := d.Notify(context.Background(), desktop.Notification{Title: "From Go"}); err != nil {
			t.Fatal(err)
		}
		if got := h.Shell.Notifications(); len(got) != 1 || got[0].Title != "From Go" {
			t.Fatalf("notifications = %+v", got)
		}
	})
	t.Run("allow once prompts again, allow persists", func(t *testing.T) {
		h, _ := chromeApp(t, desktop.Config{})
		show := map[string]any{"title": "Saved", "subtitle": "Notes", "body": "x"}
		h.Answer(desktop.DecisionAllowOnce)
		h.Call("notifications", "show", show).AssertOK(t)
		h.Answer(desktop.DecisionAllow)
		h.Call("notifications", "show", show).AssertOK(t)
		h.Call("notifications", "show", show).AssertOK(t)
		if got := h.Shell.Notifications(); len(h.Shell.Prompts()) != 2 || len(got) != 3 || got[0].Subtitle != "Notes" {
			t.Fatalf("prompts=%d notifs=%+v", len(h.Shell.Prompts()), got)
		}
		h.Call("notifications", "show", map[string]any{"body": "no title"}).AssertCode(t, desktop.CodeInvalidInput)
	})
}

func TestDialogsFeedTheFSAllowList(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{})
	dir := t.TempDir()
	target, other := filepath.Join(dir, "export.md"), filepath.Join(dir, "other.md")
	if err := os.WriteFile(other, []byte("not picked"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.Answer(desktop.DecisionAllow, desktop.DecisionAllow)
	if r := h.Call("fs", "readText", map[string]any{"path": other}).AssertCode(t, desktop.CodeDenied); r.Message != "path is not accessible" {
		t.Fatalf("off-list read message = %q", r.Message)
	}
	h.Shell.SetSaveFile(target, nil)
	var picked struct{ Path string }
	h.Call("dialogs", "saveFile", map[string]any{"defaultName": "export.md"}).MustResult(t, &picked)
	if picked.Path != target {
		t.Fatalf("saveFile = %q", picked.Path)
	}
	h.Call("fs", "writeText", map[string]any{"path": target, "text": "# hello\n"}).AssertOK(t)
	if data, err := os.ReadFile(target); err != nil || string(data) != "# hello\n" {
		t.Fatalf("written = %q, %v", data, err)
	}
	var read struct{ Text string }
	h.Call("fs", "readText", map[string]any{"path": target}).MustResult(t, &read)
	var st struct {
		Size  int64
		IsDir bool
	}
	h.Call("fs", "stat", map[string]any{"path": target}).MustResult(t, &st)
	if read.Text != "# hello\n" || st.Size != 8 || st.IsDir {
		t.Fatalf("read=%q stat=%+v", read.Text, st)
	}
	h.Call("fs", "readText", map[string]any{"path": other}).AssertCode(t, desktop.CodeDenied)
	h.Shell.SetSaveFile("", desktop.ErrCancelled)
	h.Call("dialogs", "saveFile", nil).AssertCode(t, desktop.CodeCancelled)
	h.Shell.SetOpenFile([]string{other}, nil)
	var opened struct{ Paths []string }
	h.Call("dialogs", "openFile", map[string]any{"multiple": false}).MustResult(t, &opened)
	h.Call("fs", "readText", map[string]any{"path": other}).MustResult(t, &read)
	if len(opened.Paths) != 1 || opened.Paths[0] != other || read.Text != "not picked" || h.Shell.DialogCalls() != 3 || len(h.Shell.Prompts()) != 2 {
		t.Fatalf("opened=%+v read=%q dialogs=%d prompts=%d", opened, read.Text, h.Shell.DialogCalls(), len(h.Shell.Prompts()))
	}
}

func TestClipboardRoundTripThroughThePage(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{})
	h.Answer(desktop.DecisionAllow, desktop.DecisionAllow)
	h.Call("clipboard", "writeText", map[string]any{"text": "copied link"}).AssertOK(t)
	if got := h.Shell.ClipboardWrites(); len(got) != 1 || got[0] != "copied link" {
		t.Fatalf("clipboard writes = %v", got)
	}
	h.Shell.SetClipboardText("copied link")
	var read struct{ Text string }
	h.Call("clipboard", "readText", nil).MustResult(t, &read)
	h.Call("clipboard", "readText", nil).AssertOK(t)
	if read.Text != "copied link" || len(h.Shell.Prompts()) != 2 {
		t.Fatalf("read=%q prompts=%d", read.Text, len(h.Shell.Prompts()))
	}
}

func TestWindowTitleAndSnapshotThroughThePage(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "Start"})
	h.Call("window", "setTitle", map[string]any{"title": "Note one"}).AssertOK(t)
	if got := h.Window("main").Titles(); len(got) != 1 || got[0] != "Note one" {
		t.Fatalf("titles = %v", got)
	}
	var title struct{ Title string }
	h.Call("window", "title", nil).MustResult(t, &title)
	var snap struct{ PNG string }
	h.Call("window", "snapshot", nil).MustResult(t, &snap)
	png, err := base64.StdEncoding.DecodeString(snap.PNG)
	if title.Title != "Note one" || err != nil || string(png) != string(desktoptest.PNG1x1()) {
		t.Fatalf("title=%q snapErr=%v", title.Title, err)
	}
}

func TestBridgeScriptAndHostMarker(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{})
	page := h.Get("/").AssertStatus(t, http.StatusOK)
	i := strings.Index(page.Body, `/__gofastr/desktop/bridge.js?v=`)
	if i < 0 {
		t.Fatalf("page missing bridge script: %.400s", page.Body)
	}
	src := page.Body[i:]
	src = src[:strings.IndexAny(src, `"'`)]
	js := h.Get(src).AssertStatus(t, http.StatusOK)
	if !strings.HasPrefix(js.Header.Get("Content-Type"), "application/javascript") {
		t.Fatalf("content type = %q", js.Header.Get("Content-Type"))
	}
	for _, want := range []string{`D["window"]`, `"setTitle"`, `D["notifications"]`, `D["tray"]`, `D.manifest = JSON.parse(`} {
		if !strings.Contains(js.Body, want) {
			t.Fatalf("bridge.js missing %s", want)
		}
	}
	marker := desktop.BootstrapJS("main", false)
	if !strings.HasPrefix(marker, "if (window === window.top) {") || !strings.Contains(marker, "window.__gofastr_desktop = JSON.parse(") || !strings.Contains(marker, `\"os\":`) || !strings.Contains(marker, `\"window\":\"main\"`) {
		t.Fatalf("BootstrapJS = %q", marker)
	}
	assertStrangerStatus(t, h, http.MethodGet, src, "", http.StatusForbidden)
}

type harnessUpdatePlatform struct {
	version, name, dir   string
	mu                   sync.Mutex
	verified, relaunched []string
}

func (f *harnessUpdatePlatform) Version() string                { return f.version }
func (f *harnessUpdatePlatform) Identifier() string             { return "dev.gofastr.notes" }
func (f *harnessUpdatePlatform) Bundle() (string, string, bool) { return f.name, f.dir, f.name != "" }
func (f *harnessUpdatePlatform) VerifySignature(appDir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.verified = append(f.verified, appDir)
	return nil
}
func (f *harnessUpdatePlatform) Relaunch(appDir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.relaunched = append(f.relaunched, appDir)
	return nil
}

func harnessAppZip(t *testing.T, marker string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, f := range map[string]struct {
		content []byte
		mode    fs.FileMode
	}{
		"Notes.app/":                     {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/":            {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/":      {nil, 0o755 | fs.ModeDir},
		"Notes.app/Contents/MacOS/Notes": {[]byte("#!new binary " + marker), 0o755},
		"Notes.app/Contents/Info.plist": {[]byte(`<?xml version="1.0"?><plist version="1.0"><dict>` +
			`<key>CFBundleIdentifier</key><string>dev.gofastr.notes</string>` +
			`<key>CFBundleShortVersionString</key><string>1.2.0</string></dict></plist>`), 0o644},
	} {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		hdr.SetMode(f.mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if f.content != nil {
			if _, err := w.Write(f.content); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func setupSignedUpdateFeed(t *testing.T) (feedURL, pubHex string) {
	t.Helper()
	feedDir := t.TempDir()
	archivePath := filepath.Join(feedDir, "Notes-1.2.0.zip")
	if err := os.WriteFile(archivePath, harnessAppZip(t, "v1.2.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	pub, priv, _ := ed25519.GenerateKey(nil)
	keyPath := filepath.Join(feedDir, "update.key")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(priv.Seed())+hex.EncodeToString(pub)), 0o600); err != nil {
		t.Fatal(err)
	}
	var manifest, sig, archiveBytes []byte
	mux := http.NewServeMux()
	mux.HandleFunc("/feed/manifest.json", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(manifest) })
	mux.HandleFunc("/feed/manifest.json.sig", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(sig) })
	mux.HandleFunc("/Notes-1.2.0.zip", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(archiveBytes) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	if err := desktop.SignUpdateFeed(feedDir, keyPath, "1.2.0", "What changed", "darwin-arm64", archivePath, srv.URL+"/Notes-1.2.0.zip", 0); err != nil {
		t.Fatal(err)
	}
	var err error
	if manifest, err = os.ReadFile(filepath.Join(feedDir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if sig, err = os.ReadFile(filepath.Join(feedDir, "manifest.json.sig")); err != nil {
		t.Fatal(err)
	}
	if archiveBytes, err = os.ReadFile(archivePath); err != nil {
		t.Fatal(err)
	}
	return srv.URL + "/feed/manifest.json", hex.EncodeToString(pub)
}

func assertUpdateInstalledOnDisk(t *testing.T, fp *harnessUpdatePlatform, bundleDir, currentApp, dataDir string) {
	t.Helper()
	fp.mu.Lock()
	verified, relaunched := append([]string(nil), fp.verified...), append([]string(nil), fp.relaunched...)
	fp.mu.Unlock()
	if len(verified) != 1 || !filepath.IsAbs(verified[0]) || filepath.Base(verified[0]) != "Notes.app" || len(relaunched) != 1 || relaunched[0] != currentApp {
		t.Fatalf("verified=%v relaunched=%v", verified, relaunched)
	}
	exePath := filepath.Join(currentApp, "Contents", "MacOS", "Notes")
	if exe, err := os.ReadFile(exePath); err != nil || !bytes.Contains(exe, []byte("v1.2.0")) {
		t.Fatalf("installed executable = %q, %v", exe, err)
	}
	filepermtest.AssertMode(t, exePath, 0o755)
	if _, err := os.Stat(currentApp + ".old"); err != nil {
		t.Fatalf("old bundle missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(bundleDir, "Notes.app.new")); !os.IsNotExist(err) {
		t.Fatal(".new staging bundle survived")
	}
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "update-") {
			t.Fatalf("staging dir %s survived", e.Name())
		}
	}
}

func TestUpdatesCheckAndInstallThroughThePage(t *testing.T) {
	feedURL, pubHex := setupSignedUpdateFeed(t)
	bundleDir, dataDir := t.TempDir(), t.TempDir()
	currentApp := filepath.Join(bundleDir, "Notes.app")
	if err := os.MkdirAll(filepath.Join(currentApp, "Contents", "MacOS"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(currentApp, "Contents", "MacOS", "Notes"), []byte("#!old binary v1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", dataDir)
	app, d := uiApp(t, desktop.Config{Title: "Updates", Update: &desktop.UpdateConfig{FeedURL: feedURL, PublicKey: pubHex, Interval: -1}})
	fp := &harnessUpdatePlatform{version: "1.0.0", name: "Notes.app", dir: bundleDir}
	d.SetUpdatePlatform(fp)
	d.SetUpdatePlatformKey("darwin-arm64")
	h := desktoptest.Run(t, app, d)

	var found bool
	for _, c := range h.Manifest().Capabilities {
		if c.Name == "updates" {
			found = true
		}
	}
	if !found {
		t.Fatal("updates capability missing")
	}
	var check struct {
		Available      bool
		Version, Notes string
	}
	h.Call("updates", "check", nil).MustResult(t, &check)
	if !check.Available || check.Version != "1.2.0" || check.Notes != "What changed" || len(h.Shell.Prompts()) != 0 {
		t.Fatalf("check=%+v prompts=%d", check, len(h.Shell.Prompts()))
	}
	h.Call("updates", "install", nil).AssertCode(t, desktop.CodeDenied)
	if prompts := h.Shell.Prompts(); len(prompts) != 1 || prompts[0].Permission != "updates:install" || len(fp.verified)+len(fp.relaunched) != 0 {
		t.Fatalf("denied prompts=%+v verified=%v relaunched=%v", prompts, fp.verified, fp.relaunched)
	}
	if _, err := os.Stat(filepath.Join(bundleDir, "Notes.app.new")); !os.IsNotExist(err) {
		t.Fatal("staged bundle left after denied install")
	}
	if err := d.ResetGrantsForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.Answer(desktop.DecisionAllow)
	h.Call("updates", "install", nil).AssertOK(t)
	assertUpdateInstalledOnDisk(t, fp, bundleDir, currentApp, dataDir)
	if err := h.Quit(); err != nil {
		t.Fatalf("Quit = %v", err)
	}
}

func TestEmitReachesEveryOpenWindow(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{Title: "X"})
	w2, w3 := openPath(t, h, "/two"), openPath(t, h, "/settings")
	if err := d.Emit("ping_all", map[string]any{"n": 1}); err != nil {
		t.Fatal(err)
	}
	if ev := h.WaitEvent("ping_all"); string(ev.Payload) != `{"n":1}` {
		t.Fatalf("main payload = %s", ev.Payload)
	}
	for _, id := range []string{w2, w3} {
		if got := eventsNamed(h.Window(id).Events(), "ping_all"); len(got) != 1 || string(got[0].Payload) != `{"n":1}` {
			t.Fatalf("window %s events = %+v", id, got)
		}
	}
}

func TestEmitToDeliversToOneWindow(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{Title: "X"})
	w2 := openPath(t, h, "/two")
	if err := d.EmitTo(w2, "ping_one", map[string]any{"n": 2}); err != nil {
		t.Fatal(err)
	}
	if got := eventsNamed(h.Window(w2).Events(), "ping_one"); len(got) != 1 || string(got[0].Payload) != `{"n":2}` {
		t.Fatalf("w2 events = %+v", got)
	}
	if got := eventsNamed(h.Events(), "ping_one"); len(got) != 0 {
		t.Fatalf("leaked to main: %+v", got)
	}
}

func TestEmitToUnknownWindowIsNotFound(t *testing.T) {
	h, d := chromeApp(t, desktop.Config{Title: "X"})
	w2 := openPath(t, h, "/two")
	h.CloseWindow(w2)
	for _, id := range []string{"nope", w2} {
		var de *desktop.Error
		if err := d.EmitTo(id, "evt", nil); !errors.As(err, &de) || de.Code != desktop.CodeNotFound {
			t.Fatalf("EmitTo(%s) = %v, want not_found", id, err)
		}
	}
}

func TestWindowsPostDeliversToTarget(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "X"})
	w2 := openPath(t, h, "/two")
	h.Call("windows", "post", map[string]any{"to": w2, "name": "user_msg", "payload": map[string]any{"text": "hi"}}).AssertOK(t)
	if got := eventsNamed(h.Window(w2).Events(), "user_msg"); len(got) != 1 || string(got[0].Payload) != `{"text":"hi"}` {
		t.Fatalf("w2 events = %+v", got)
	}
	if len(eventsNamed(h.Events(), "user_msg")) != 0 {
		t.Fatal("post leaked to sender")
	}
	h.Call("windows", "post", map[string]any{"to": "zz", "name": "user_msg"}).AssertCode(t, desktop.CodeNotFound)
}

func TestWindowsBroadcastExcludesCaller(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "X"})
	w2, w3 := openPath(t, h, "/two"), openPath(t, h, "/settings")
	var out struct{ Delivered int }
	h.Call("windows", "broadcast", map[string]any{"name": "bcast", "payload": map[string]any{"x": 1}}).MustResult(t, &out)
	if out.Delivered != 2 || len(eventsNamed(h.Events(), "bcast")) != 0 || len(eventsNamed(h.Window(w2).Events(), "bcast")) != 1 || len(eventsNamed(h.Window(w3).Events(), "bcast")) != 1 {
		t.Fatalf("bcast from main delivered=%d", out.Delivered)
	}
	h.CallFrom(w2, "windows", "broadcast", map[string]any{"name": "bcast2"}).MustResult(t, &out)
	if out.Delivered != 2 || len(eventsNamed(h.Window(w2).Events(), "bcast2")) != 0 || len(eventsNamed(h.Window("main").Events(), "bcast2")) != 1 || len(eventsNamed(h.Window(w3).Events(), "bcast2")) != 1 {
		t.Fatalf("bcast from w2 delivered=%d", out.Delivered)
	}
}

func TestWindowsSelfAnswersCallersWindow(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "X"})
	w2 := openPath(t, h, "/two")
	var self struct{ ID string }
	for _, tc := range []struct{ from, want string }{{"", "main"}, {w2, w2}, {"w9", "w9"}, {"Not A Window!!", "main"}} {
		if tc.from == "" {
			h.Call("windows", "self", nil).MustResult(t, &self)
		} else {
			h.CallFrom(tc.from, "windows", "self", nil).MustResult(t, &self)
		}
		if self.ID != tc.want {
			t.Fatalf("self(%q) = %q, want %q", tc.from, self.ID, tc.want)
		}
	}
	resp := postRaw(t, h, "/__gofastr/desktop/call/windows/self", "{}").AssertStatus(t, http.StatusOK)
	var env struct {
		Result struct{ ID string } `json:"result"`
	}
	if err := resp.JSON(&env); err != nil || env.Result.ID != "main" {
		t.Fatalf("raw self = %+v, %v", env, err)
	}
}

func TestWindowsPostRejectsBadEventNames(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "X"})
	w2 := openPath(t, h, "/two")
	for _, bad := range []string{"", "BadName", "a.b", "9x", "with space", strings.Repeat("n", 65)} {
		h.Call("windows", "post", map[string]any{"to": w2, "name": bad}).AssertCode(t, desktop.CodeInvalidInput)
		h.Call("windows", "broadcast", map[string]any{"name": bad}).AssertCode(t, desktop.CodeInvalidInput)
	}
	if len(h.Window(w2).Events()) != 0 || len(h.Events()) != 0 {
		t.Fatal("rejected name delivered")
	}
	h.Call("windows", "post", map[string]any{"to": "main", "name": "under_scored"}).AssertOK(t)
	h.WaitEvent("under_scored")
}

func TestWindowsPostCapsPayloadSize(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "X"})
	w2 := openPath(t, h, "/two")
	atCap := strings.Repeat("a", (64<<10)-len(`{"t":""}`))
	h.Call("windows", "post", map[string]any{"to": "main", "name": "at_cap", "payload": map[string]any{"t": atCap}}).AssertOK(t)
	h.WaitEvent("at_cap")
	overCap := atCap + "a"
	h.Call("windows", "post", map[string]any{"to": w2, "name": "over_cap", "payload": map[string]any{"t": overCap}}).AssertCode(t, desktop.CodeInvalidInput)
	h.Call("windows", "broadcast", map[string]any{"name": "over_cap", "payload": map[string]any{"t": overCap}}).AssertCode(t, desktop.CodeInvalidInput)
	if len(eventsNamed(h.Window(w2).Events(), "over_cap")) != 0 {
		t.Fatal("over-cap payload delivered")
	}
}

func TestPostToWindowClosingMidEvalIsNotFound(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "X"})
	w2 := openPath(t, h, "/two")
	h.Window(w2).SetEvalHook(func(string) error { h.CloseWindow(w2); return errors.New("web view gone") })
	h.Call("windows", "post", map[string]any{"to": w2, "name": "ping"}).AssertCode(t, desktop.CodeNotFound)
}

type deepLinkEvent struct{ URL, Path string }

type gatedShell struct {
	*desktoptest.Shell
	cfg     chan desktop.WindowConfig
	release chan struct{}
}

func (g *gatedShell) Run(ctx context.Context, w desktop.WindowConfig, ready func(desktop.Window)) error {
	g.cfg <- w
	<-g.release
	return g.Shell.Run(ctx, w, ready)
}

func notesHarness(t *testing.T) *desktoptest.Harness {
	t.Helper()
	h, _ := chromeApp(t, desktop.Config{Title: "DL", DeepLink: &desktop.DeepLinkConfig{Scheme: "notes"}})
	return h
}

func startGatedDeepLink(t *testing.T, dl *desktop.DeepLinkConfig) (*desktoptest.Shell, *gatedShell, desktop.WindowConfig) {
	t.Helper()
	t.Setenv("GOFASTR_DESKTOP_DATA_DIR", t.TempDir())
	inner := desktoptest.NewShell()
	gated := &gatedShell{Shell: inner, cfg: make(chan desktop.WindowConfig, 1), release: make(chan struct{})}
	app, d := uiApp(t, desktop.Config{Title: "DL", Shell: gated, DeepLink: dl})
	runErr := make(chan error, 1)
	go func() { runErr <- d.Run(app) }()
	t.Cleanup(func() {
		inner.Quit()
		select {
		case err := <-runErr:
			if err != nil {
				t.Errorf("Battery.Run returned %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Battery.Run did not return after Quit")
		}
	})
	return inner, gated, <-gated.cfg
}

func collectQueuedPaths(shell *desktoptest.Shell) []string {
	w := shell.Window("main")
	if w == nil {
		return nil
	}
	var paths []string
	for _, js := range w.Evals() {
		if p, ok := desktoptest.ParseNavigate(js); ok {
			paths = append(paths, p)
		}
	}
	return paths
}

func TestDeepLinkNavigatesAndEmits(t *testing.T) {
	h := notesHarness(t)
	h.OpenURL("notes://notes/123?x=1")
	h.Wait("deep-link navigation", func() bool { return len(h.Navigations()) == 1 })
	var p deepLinkEvent
	if err := h.WaitEvent("deep_link").Unmarshal(&p); err != nil {
		t.Fatal(err)
	}
	if h.Navigations()[0] != "/notes/123?x=1" || p.URL != "notes://notes/123?x=1" || p.Path != "/notes/123?x=1" || h.Window("main").Focuses() != 1 {
		t.Fatalf("nav=%q payload=%+v focuses=%d", h.Navigations(), p, h.Window("main").Focuses())
	}
}

func TestDeepLinkSchemeAloneMapsToRoot(t *testing.T) {
	h := notesHarness(t)
	h.OpenURL("notes://")
	h.Wait("root navigation", func() bool { return len(h.Navigations()) == 1 })
	if got := h.Navigations()[0]; got != "/" {
		t.Fatalf("navigation = %q, want /", got)
	}
}

func TestDeepLinkRefusesOffSchemeUserinfoLength(t *testing.T) {
	h := notesHarness(t)
	h.OpenURL("other://notes/123")
	h.OpenURL("notes://user:secret@notes/123")
	h.OpenURL("notes://x/" + strings.Repeat("a", 2100))
	h.OpenURL("NOTES://notes/123")
	h.Wait("accepted link", func() bool { return len(h.Navigations()) == 1 })
	h.WaitEvent("deep_link")
	h.OpenURL("other://y")
	h.OpenURL("notes://u:p@y")
	time.Sleep(50 * time.Millisecond)
	if len(h.Navigations()) != 1 || h.Navigations()[0] != "/notes/123" || len(eventsNamed(h.Events(), "deep_link")) != 1 {
		t.Fatalf("nav=%q events=%d", h.Navigations(), len(eventsNamed(h.Events(), "deep_link")))
	}
}

func TestDeepLinkRefusesTraversal(t *testing.T) {
	h := notesHarness(t)
	h.OpenURL("notes://host/../etc")
	h.OpenURL("notes://../secret")
	h.OpenURL("notes://ok/1")
	h.Wait("good link", func() bool { return len(h.Navigations()) == 1 })
	if h.Navigations()[0] != "/ok/1" {
		t.Fatalf("navigation = %q", h.Navigations())
	}
}

func TestDeepLinkOverride(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{
		Title: "DL",
		DeepLink: &desktop.DeepLinkConfig{
			Scheme: "notes",
			OnDeepLink: func(u *url.URL) (string, bool) {
				if u.Host == "no" {
					return "", false
				}
				return "/custom" + u.Path, true
			},
		},
	})
	h.OpenURL("notes://no/x")
	h.OpenURL("notes://a/x")
	h.Wait("override navigation", func() bool { return len(h.Navigations()) == 1 })
	if h.Navigations()[0] != "/custom/x" {
		t.Fatalf("navigation = %q", h.Navigations())
	}
}

func TestDeepLinkInvalidSchemeIsAConstructionError(t *testing.T) {
	defer func() {
		if msg, _ := recover().(string); !strings.Contains(msg, "DeepLink.Scheme") {
			t.Fatalf("panic = %q, want DeepLink.Scheme", msg)
		}
	}()
	uiApp(t, desktop.Config{Title: "DL", DeepLink: &desktop.DeepLinkConfig{Scheme: "Notes"}})
}

func TestDeepLinksQueueUntilWindow(t *testing.T) {
	inner, gated, cfg := startGatedDeepLink(t, &desktop.DeepLinkConfig{Scheme: "notes"})
	for i := range 18 {
		cfg.OnDeepLink(fmt.Sprintf("notes://q/%d", i))
	}
	close(gated.release)
	var paths []string
	for deadline := time.Now().Add(10 * time.Second); len(paths) != 16 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		paths = collectQueuedPaths(inner)
	}
	if len(paths) != 16 {
		t.Fatalf("navigate evals = %d, want 16", len(paths))
	}
	for i, p := range paths {
		if want := fmt.Sprintf("/q/%d", i+2); p != want {
			t.Fatalf("queued path %d = %q, want %q", i, p, want)
		}
	}
	events := 0
	for _, js := range inner.Window("main").Evals() {
		if ev, ok := desktoptest.ParseEvent(js); ok && ev.Name == "deep_link" {
			events++
		}
	}
	if events != 16 {
		t.Fatalf("deep_link events = %d, want 16", events)
	}
}

func TestColdLinkMapsOnce(t *testing.T) {
	var calls atomic.Int32
	inner, gated, cfg := startGatedDeepLink(t, &desktop.DeepLinkConfig{
		Scheme:     "notes",
		OnDeepLink: func(u *url.URL) (string, bool) { calls.Add(1); return "/custom" + u.Path, true },
	})
	cfg.OnDeepLink("notes://a/x")
	close(gated.release)
	for deadline := time.Now().Add(10 * time.Second); len(collectQueuedPaths(inner)) == 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
	}
	time.Sleep(100 * time.Millisecond)
	if paths := collectQueuedPaths(inner); len(paths) != 1 || paths[0] != "/custom/x" || calls.Load() != 1 {
		t.Fatalf("paths=%q calls=%d", paths, calls.Load())
	}
}

func TestDeepLinkKeepsEscapedPath(t *testing.T) {
	h := notesHarness(t)
	h.OpenURL("notes://notes/a%3Fb%23c?x=1")
	h.Wait("deep-link navigation", func() bool { return len(h.Navigations()) == 1 })
	if h.Navigations()[0] != "/notes/a%3Fb%23c?x=1" {
		t.Fatalf("navigation = %q", h.Navigations())
	}
}

func TestDeepLinkRefusesEncodedDots(t *testing.T) {
	h := notesHarness(t)
	for _, u := range []string{"notes://host/%2e%2e/etc", "notes://host/.%2E/etc", "notes://host/%2E/etc", "notes://ok/1"} {
		h.OpenURL(u)
	}
	h.Wait("good link", func() bool { return len(h.Navigations()) == 1 })
	time.Sleep(50 * time.Millisecond)
	if got := h.Navigations(); len(got) != 1 || got[0] != "/ok/1" {
		t.Fatalf("navigations = %q", got)
	}
}

func TestDeepLinkWithNoConfigIsDropped(t *testing.T) {
	h, _ := chromeApp(t, desktop.Config{Title: "DL"})
	h.OpenURL("notes://notes/1")
	time.Sleep(50 * time.Millisecond)
	if len(h.Navigations()) != 0 {
		t.Fatalf("navigations = %d, want 0", len(h.Navigations()))
	}
}

func TestCapabilityRefusesRuntimeNames(t *testing.T) {
	_, d := uiApp(t, desktop.Config{Title: "Names"})
	noop := []desktop.Method{{Name: "ping", Handler: func(context.Context, json.RawMessage) (any, error) { return nil, nil }}}
	for _, name := range []string{"available", "call", "on", "off", "manifest"} {
		if err := d.Register(desktop.Capability{Name: name, Version: 1, Methods: noop}); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("Register(%q) = %v", name, err)
		}
	}
	if err := d.Register(desktop.Capability{Name: "calls", Version: 1, Methods: noop}); err != nil {
		t.Fatalf("Register(calls): %v", err)
	}
}

var _ desktop.Shell = (*desktoptest.Shell)(nil)

func TestDesktoptestDoubleMatchesContract(t *testing.T) {
	shell := desktoptest.NewShell()
	winCh, runDone := make(chan *desktoptest.Window, 1), make(chan error, 1)
	go func() {
		runDone <- shell.Run(context.Background(), desktop.WindowConfig{Title: "T", Width: 10, Height: 10}, func(w desktop.Window) {
			winCh <- w.(*desktoptest.Window)
		})
	}()
	var win *desktoptest.Window
	select {
	case win = <-winCh:
	case <-time.After(5 * time.Second):
		t.Fatal("Run never called ready")
	}
	if err := win.SetTitle("Changed"); err != nil || win.Title() != "Changed" {
		t.Errorf("SetTitle: %v (%q)", err, win.Title())
	}
	if err := win.Navigate("/enter"); err != nil || len(win.NavURLs()) != 1 || win.NavURLs()[0] != "/enter" {
		t.Errorf("Navigate: %v (%v)", err, win.NavURLs())
	}
	if err := win.Eval("1+1"); err != nil || len(win.Evals()) != 1 {
		t.Errorf("Eval: %v (%v)", err, win.Evals())
	}
	if png, err := win.Snapshot(context.Background()); err != nil || len(png) == 0 {
		t.Errorf("Snapshot: %v (%d)", err, len(png))
	}
	if cfg, ok := shell.Config(); !ok || cfg.Title != "T" || cfg.Width != 10 {
		t.Fatalf("Config = %+v, %v", cfg, ok)
	}
	shell.Quit()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Quit")
	}
}

func TestSlowBridgeCallStillAnswers(t *testing.T) {
	app, d := uiAppWith(t, desktop.Config{Title: "Slow"}, framework.AppConfig{
		Name: "slowcall", RequestTimeout: 50 * time.Millisecond,
		HTTPServerTimeouts: framework.HTTPServerTimeoutsConfig{WriteTimeout: new(100 * time.Millisecond)},
	})
	if err := d.Register(desktop.Capability{
		Name: "slow", Version: 1,
		Methods: []desktop.Method{{
			Name: "wait",
			Handler: func(ctx context.Context, _ json.RawMessage) (any, error) {
				select {
				case <-time.After(300 * time.Millisecond):
					return map[string]any{"picked": "/a/b.txt"}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	h := desktoptest.Run(t, app, d)
	var out struct{ Picked string }
	h.Call("slow", "wait", nil).MustResult(t, &out)
	if out.Picked != "/a/b.txt" {
		t.Fatalf("result = %+v", out)
	}
}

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
