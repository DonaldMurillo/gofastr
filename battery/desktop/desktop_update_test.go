package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/update"
)

// TestPlatform is the updater's OS seam exposed to package desktop_test using
// only builtin types so external tests do not import internal/update.
type TestPlatform interface {
	Version() string
	Identifier() string
	Bundle() (name, dir string, ok bool)
	VerifySignature(appDir string) error
	Relaunch(appDir string) error
}

type platformAdapter struct{ inner TestPlatform }

func (a platformAdapter) Version() string                     { return a.inner.Version() }
func (a platformAdapter) Identifier() string                  { return a.inner.Identifier() }
func (a platformAdapter) Bundle() (string, string, bool)      { return a.inner.Bundle() }
func (a platformAdapter) VerifySignature(appDir string) error { return a.inner.VerifySignature(appDir) }
func (a platformAdapter) Relaunch(appDir string) error        { return a.inner.Relaunch(appDir) }

func (b *Battery) SetUpdatePlatform(p any) {
	u := b.updaterFor()
	if p == nil {
		u.platform = nil
		return
	}
	u.platform = platformAdapter{inner: p.(TestPlatform)}
}

func (b *Battery) SetUpdatePlatformKey(key string)              { b.updaterFor().platformKey = key }
func (b *Battery) ResetGrantsForTest(ctx context.Context) error { return b.grants.Reset(ctx) }

type fakeUpdatePlatform struct {
	version, name, dir, identifier string
	mu                             sync.Mutex
	verified, relaunched           []string
	verifyErr                      error
	verifyHook                     func()
	versionHook                    func() string
}

func (f *fakeUpdatePlatform) Version() string {
	if f.versionHook != nil {
		return f.versionHook()
	}
	return f.version
}
func (f *fakeUpdatePlatform) Identifier() string { return f.identifier }
func (f *fakeUpdatePlatform) Bundle() (string, string, bool) {
	if f.name == "" {
		return "", "", false
	}
	return f.name, f.dir, true
}
func (f *fakeUpdatePlatform) VerifySignature(appDir string) error {
	if f.verifyHook != nil {
		f.verifyHook()
	}
	f.mu.Lock()
	f.verified = append(f.verified, appDir)
	f.mu.Unlock()
	return f.verifyErr
}
func (f *fakeUpdatePlatform) Relaunch(appDir string) error {
	f.mu.Lock()
	f.relaunched = append(f.relaunched, appDir)
	f.mu.Unlock()
	return nil
}

type policyPlatform struct {
	fakeUpdatePlatform
	policy update.SignaturePolicy
	set    bool
}

func (p *policyPlatform) SetSignaturePolicy(policy update.SignaturePolicy) {
	p.policy, p.set = policy, true
}

type hookUpdateWindow struct {
	fakeWindow
	onEval func(js string) error
}

func (w *hookUpdateWindow) Eval(js string) error {
	if w.onEval != nil {
		return w.onEval(js)
	}
	return w.fakeWindow.Eval(js)
}

type updateFeedServer struct {
	srv    *httptest.Server
	pubHex string
}

func newUpdateFeedServer(t *testing.T, version string) *updateFeedServer {
	t.Helper()
	return newUpdateFeedServerExpiring(t, version, time.Now().Add(time.Hour))
}

func newUpdateFeedServerExpiring(t *testing.T, version string, expires time.Time) *updateFeedServer {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	manifest, sig, err := update.SignFeed(update.Feed{
		Expires: expires.UTC().Format(time.RFC3339),
		Version: version,
		Notes:   "What changed",
		Platforms: map[string]update.PlatformEntry{
			update.PlatformKey(): {URL: "https://example.com/Notes.zip", SHA256: strings.Repeat("0", 64), Size: 1},
		},
	}, priv)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(manifest)
		case "/manifest.json.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &updateFeedServer{srv: srv, pubHex: hex.EncodeToString(pub)}
}

func updateTestBattery(t *testing.T, feedURL, pubHex, version, bundleName, bundleDir string) (*Battery, *fakeUpdatePlatform) {
	t.Helper()
	b := New(Config{
		ID: "update.test.app", Title: "UpdateTest", Shell: newFakeShell(), Logger: testLogger(t),
		Update: &UpdateConfig{FeedURL: feedURL, PublicKey: pubHex},
	})
	b.grants = newMemGrantStore()
	fp := &fakeUpdatePlatform{version: version, name: bundleName, dir: bundleDir}
	b.updaterFor().platform = fp
	return b, fp
}

func setMainWindow(b *Battery, w Window) {
	b.windowMu.Lock()
	b.window = w
	b.windowMu.Unlock()
}

func buildUpdateZip(t *testing.T, dirs []string, files []struct{ name, body string }) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, d := range dirs {
		hdr := &zip.FileHeader{Name: d, Method: zip.Deflate}
		hdr.SetMode(0o755 | os.ModeDir)
		if _, err := zw.CreateHeader(hdr); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range files {
		hdr := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		hdr.SetMode(0o755)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const installTestID = "dev.gofastr.notes"

func installBundleZip(t *testing.T, id, version string) []byte {
	t.Helper()
	plist := `<?xml version="1.0"?><plist version="1.0"><dict>` +
		`<key>CFBundleIdentifier</key><string>` + id + `</string>` +
		`<key>CFBundleShortVersionString</key><string>` + version + `</string>` +
		`</dict></plist>`
	return buildUpdateZip(t,
		[]string{"Notes.app/", "Notes.app/Contents/", "Notes.app/Contents/MacOS/"},
		[]struct{ name, body string }{
			{"Notes.app/Contents/MacOS/Notes", "#!new " + version},
			{"Notes.app/Contents/Info.plist", plist},
		},
	)
}

func installFixture(t *testing.T, feedVersion string, archive []byte) (*Battery, *fakeUpdatePlatform, string) {
	t.Helper()
	return installFixtureServing(t, feedVersion, archive, archive)
}

func installFixtureServing(t *testing.T, feedVersion string, signed, archive []byte) (*Battery, *fakeUpdatePlatform, string) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	sum := sha256.Sum256(signed)
	var manifest, sig []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/manifest.json":
			_, _ = w.Write(manifest)
		case "/manifest.json.sig":
			_, _ = w.Write(sig)
		case "/Notes.zip":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	var err error
	manifest, sig, err = update.SignFeed(update.Feed{
		Expires: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		Version: feedVersion,
		Platforms: map[string]update.PlatformEntry{
			update.PlatformKey(): {URL: srv.URL + "/Notes.zip", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(signed))},
		},
	}, priv)
	if err != nil {
		t.Fatal(err)
	}
	bundleDir := t.TempDir()
	writeTree(t, bundleDir, map[string]string{"Notes.app/Contents/MacOS/Notes": "#!old 1.0.0"})
	b, fp := updateTestBattery(t, srv.URL+"/manifest.json", hex.EncodeToString(pub), "1.0.0", "Notes.app", bundleDir)
	b.dataDir = t.TempDir()
	fp.identifier = installTestID
	return b, fp, bundleDir
}

func runningExe(t *testing.T, bundleDir string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(bundleDir, "Notes.app", "Contents", "MacOS", "Notes"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func assertNoStaging(t *testing.T, b *Battery) {
	t.Helper()
	entries, err := os.ReadDir(b.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "update-") {
			t.Fatalf("staging directory %s survived the install", e.Name())
		}
	}
}

func assertNothingInstalled(t *testing.T, b *Battery, fp *fakeUpdatePlatform, bundleDir string) {
	t.Helper()
	assertNoStaging(t, b)
	if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
		t.Fatalf("the running bundle was replaced: %q", got)
	}
	if len(fp.relaunched) != 0 {
		t.Fatalf("relaunched %v", fp.relaunched)
	}
	if _, err := os.Lstat(filepath.Join(bundleDir, "Notes.app.old")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the running bundle was moved aside: %v", err)
	}
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(body), 0o700)); err != nil {
			t.Fatal(err)
		}
	}
}

func readIn(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

type layoutPlatform struct{ *fakeUpdatePlatform }

func (p *layoutPlatform) Units() ([]update.Unit, bool) {
	return []update.Unit{
		{Rel: "Notes.exe", Current: filepath.Join(p.dir, "Notes.exe")},
		{Rel: update.WebView2LoaderName, Current: filepath.Join(p.dir, update.WebView2LoaderName)},
	}, true
}

func (p *layoutPlatform) Inspect(extracted string) (update.BundleInfo, error) {
	if err := update.CheckWindowsBundle(extracted, "Notes"); err != nil {
		return update.BundleInfo{}, err
	}
	body, err := os.ReadFile(filepath.Join(extracted, "Notes.exe"))
	if err != nil {
		return update.BundleInfo{}, err
	}
	return update.BundleInfo{Identifier: installTestID, ShortVersion: strings.TrimPrefix(string(body), "exe ")}, nil
}

type blankIDLayout struct{ *layoutPlatform }

func (p *blankIDLayout) Inspect(extracted string) (update.BundleInfo, error) {
	info, err := p.layoutPlatform.Inspect(extracted)
	info.Identifier = ""
	return info, err
}

func windowsLayoutZip(t *testing.T, version string, extra ...string) []byte {
	t.Helper()
	files := []struct{ name, body string }{
		{"Notes/Notes.exe", "exe " + version},
		{"Notes/" + update.WebView2LoaderName, "dll " + version},
	}
	for _, name := range extra {
		files = append(files, struct{ name, body string }{"Notes/" + name, "stray"})
	}
	return buildUpdateZip(t, []string{"Notes/"}, files)
}

func layoutFixture(t *testing.T, archive []byte) (*Battery, *layoutPlatform, string) {
	t.Helper()
	b, fp, _ := installFixture(t, "1.2.0", archive)
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"Notes.exe": "exe 1.0.0", update.WebView2LoaderName: "dll 1.0.0"})
	fp.name, fp.dir = "Notes", dir
	p := &layoutPlatform{fakeUpdatePlatform: fp}
	b.updaterFor().platform = p
	return b, p, dir
}

type swapLogCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *swapLogCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	line := r.Message
	r.Attrs(func(a slog.Attr) bool { line += " " + a.Key + "=" + a.Value.String(); return true })
	c.lines = append(c.lines, line)
	return nil
}
func (c *swapLogCapture) Enabled(context.Context, slog.Level) bool { return true }
func (c *swapLogCapture) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *swapLogCapture) WithGroup(string) slog.Handler            { return c }
func (c *swapLogCapture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "\n")
}

func assertNoPath(t *testing.T, log string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		for _, form := range []string{d, filepath.ToSlash(d)} {
			if strings.Contains(log, form) {
				t.Fatalf("the log names the path %q:\n%s", form, log)
			}
		}
	}
}

func assertUpdateCode(t *testing.T, err error, want string) {
	t.Helper()
	if de, ok := err.(*Error); !ok || de.Code != want {
		t.Fatalf("err = %v, want code %v", err, want)
	}
}

func TestUpdateConfigValidation(t *testing.T) {
	good := &UpdateConfig{FeedURL: "https://updates.example.com/feed/manifest.json", PublicKey: strings.Repeat("ab", 32)}
	for _, cfg := range []*UpdateConfig{
		good,
		{FeedURL: "http://127.0.0.1:9/manifest.json", PublicKey: good.PublicKey},
		{FeedURL: good.FeedURL, PublicKey: good.PublicKey, MacOSTeamID: "ABCDE12345"},
		{FeedURL: good.FeedURL, PublicKey: good.PublicKey, MacOSAllowAdHoc: true},
	} {
		if err := validateUpdateConfig(cfg); err != nil {
			t.Fatalf("good config %+v refused: %v", cfg, err)
		}
	}
	bad := map[string]func(*UpdateConfig){
		"plain http":      func(c *UpdateConfig) { c.FeedURL = "http://example.com/manifest.json" },
		"no host":         func(c *UpdateConfig) { c.FeedURL = "https://" },
		"garbage url":     func(c *UpdateConfig) { c.FeedURL = "not a url" },
		"short key":       func(c *UpdateConfig) { c.PublicKey = "abcd" },
		"non-hex key":     func(c *UpdateConfig) { c.PublicKey = strings.Repeat("zz", 32) },
		"long channel":    func(c *UpdateConfig) { c.Channel = strings.Repeat("a", 65) },
		"ctrl channel":    func(c *UpdateConfig) { c.Channel = "a\nb" },
		"short team":      func(c *UpdateConfig) { c.MacOSTeamID = "ABCDE1234" },
		"long team":       func(c *UpdateConfig) { c.MacOSTeamID = "ABCDE123456" },
		"lower team":      func(c *UpdateConfig) { c.MacOSTeamID = "abcde12345" },
		"quoted team":     func(c *UpdateConfig) { c.MacOSTeamID = `ABCDE1234"` },
		"spaced team":     func(c *UpdateConfig) { c.MacOSTeamID = "ABCDE 1234" },
		"team and ad-hoc": func(c *UpdateConfig) { c.MacOSTeamID, c.MacOSAllowAdHoc = "ABCDE12345", true },
	}
	for name, mutate := range bad {
		c := *good
		mutate(&c)
		if err := validateUpdateConfig(&c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	defer func() {
		if recover() == nil {
			t.Fatal("New accepted a bad Config.Update")
		}
	}()
	New(Config{ID: "x.example.app", Shell: newFakeShell(), Logger: testLogger(t),
		Update: &UpdateConfig{FeedURL: "http://example.com/m.json", PublicKey: "short"}})
}

func TestSigningPinReachesPlatform(t *testing.T) {
	for name, cfg := range map[string]UpdateConfig{
		"default": {}, "team": {MacOSTeamID: "ABCDE12345"}, "ad-hoc": {MacOSAllowAdHoc: true},
	} {
		cfg.FeedURL, cfg.PublicKey = "https://updates.example.com/manifest.json", strings.Repeat("ab", 32)
		b := New(Config{ID: "update.test.app", Title: "UpdateTest", Shell: newFakeShell(), Logger: testLogger(t), Update: &cfg})
		p := &policyPlatform{}
		b.updaterFor().configurePlatform(p)
		want := update.SignaturePolicy{TeamID: cfg.MacOSTeamID, AllowAdHoc: cfg.MacOSAllowAdHoc}
		if !p.set || p.policy != want {
			t.Errorf("%s: platform got %+v (set=%v), want %+v", name, p.policy, p.set, want)
		}
	}
}

func TestCheckExpiredFeedRefused(t *testing.T) {
	feed := newUpdateFeedServerExpiring(t, "9.9.9", time.Now().Add(-time.Minute))
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	res, err := b.CheckForUpdates(context.Background())
	if err != errUpdateFeedExpired || res.Available || res.Version != "" {
		t.Fatalf("expired feed check = %+v, %v", res, err)
	}
	if err := b.InstallUpdate(context.Background()); err != errUpdateFeedExpired {
		t.Fatalf("install err = %v, want errUpdateFeedExpired", err)
	}
}

func TestUpdatesCapabilityShape(t *testing.T) {
	b, _ := newTestBattery(t)
	cap, ok := b.reg.lookup("updates")
	if !ok || cap.Version != 1 || len(cap.Methods) != 2 {
		t.Fatalf("capability = %+v (ok=%v)", cap, ok)
	}
	if cap.Methods[0].Name != "check" || cap.Methods[0].Permission != "" ||
		cap.Methods[1].Name != "install" || cap.Methods[1].Permission != "updates:install" {
		t.Fatalf("methods = %+v", cap.Methods)
	}
}

func TestUpdatesMethodsUnconfiguredRefuse(t *testing.T) {
	b, _ := newTestBattery(t)
	for _, m := range []string{"check", "install"} {
		_, err := callMethod(t, b, "updates", m, `{}`)
		assertUpdateCode(t, err, CodeUnsupported)
	}
	if _, err := b.CheckForUpdates(context.Background()); err != errUpdateNotConfigured {
		t.Fatalf("CheckForUpdates err = %v", err)
	}
	if err := b.InstallUpdate(context.Background()); err != errUpdateNotConfigured {
		t.Fatalf("InstallUpdate err = %v", err)
	}
	feed := newUpdateFeedServer(t, "1.2.0")
	kb, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	kb.updaterFor().pub = nil
	if _, err := kb.CheckForUpdates(context.Background()); err != errUpdateNotConfigured {
		t.Fatalf("CheckForUpdates with no key err = %v, want %v", err, errUpdateNotConfigured)
	}
}

func TestCheckUnbundledRefuses(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "", "", "")
	res, err := b.CheckForUpdates(context.Background())
	if err == nil || res.Available {
		t.Fatalf("unbundled check = %+v, %v; want refusal", res, err)
	}
	assertUpdateCode(t, err, CodeUnsupported)
	if err := b.InstallUpdate(context.Background()); err == nil {
		t.Fatal("unbundled install accepted")
	}
}

func TestCheckFeedFailureIsClosedCodeWithoutURL(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	pub, _, _ := ed25519.GenerateKey(nil)
	b, _ := updateTestBattery(t, srv.URL+"/manifest.json", hex.EncodeToString(pub), "1.0.0", "Notes.app", t.TempDir())
	_, err := b.CheckForUpdates(context.Background())
	assertUpdateCode(t, err, CodeInternal)
	if strings.Contains(err.Error(), srv.URL) || strings.Contains(err.Error(), "127.0.0.1") {
		t.Fatalf("error leaks the feed URL: %v", err)
	}
}

func TestUpdateChecksRefuseLocalIneligibilityBeforeFetching(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	pub, _, _ := ed25519.GenerateKey(nil)
	for _, tc := range []struct {
		name, version, bundle string
		want                  error
	}{
		{"unsupported", "", "", errUpdateNeedsBundle},
		{"unbundled with version", "1.0.0", "", errUpdateNeedsBundle},
		{"bundle without version", "", "Notes.app", errUpdateNeedsBundle},
		{"invalid running version", "bad", "Notes.app", errUpdateRunningVersion},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests.Store(0)
			ctx := context.Background()
			b, _ := updateTestBattery(t, srv.URL+"/manifest.json", hex.EncodeToString(pub), tc.version, tc.bundle, t.TempDir())
			if _, err := b.CheckForUpdates(ctx); err != tc.want {
				t.Errorf("check err = %v, want %v", err, tc.want)
			}
			if err := b.InstallUpdate(ctx); err != tc.want {
				t.Errorf("install err = %v, want %v", err, tc.want)
			}
			if !b.updaterFor().checkAndNotify(ctx) {
				t.Error("scheduled check should stop")
			}
			if got := requests.Load(); got != 0 {
				t.Errorf("ineligible host made %d feed requests", got)
			}
		})
	}
}

func TestCheckComparesAgainstRunningVersion(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	for _, tc := range []struct {
		running   string
		available bool
	}{{"1.0.0", true}, {"1.2.0", false}, {"2.0.0", false}} {
		b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, tc.running, "Notes.app", t.TempDir())
		res, err := b.CheckForUpdates(context.Background())
		if err != nil || res.Available != tc.available {
			t.Fatalf("running %s: check = %+v, %v", tc.running, res, err)
		}
		if tc.available && (res.Version != "1.2.0" || res.Notes != "What changed") {
			t.Fatalf("check = %+v", res)
		}
	}
}

func TestCheckBadRunningVersionOwnError(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0", "Notes.app", t.TempDir())
	if _, err := b.CheckForUpdates(context.Background()); !errors.Is(err, errUpdateRunningVersion) {
		t.Fatalf("err = %v, want errUpdateRunningVersion", err)
	}
	if !b.updaterFor().checkAndNotify(context.Background()) {
		t.Fatal("a running version no check can parse kept the scheduled loop alive")
	}
}

func decodeUpdateEvalPayload(t *testing.T, raw string) (version, notes string) {
	t.Helper()
	start := strings.Index(raw, "JSON.parse(") + len("JSON.parse(")
	end := strings.Index(raw[start:], ")") + start
	var quoted string
	if err := json.Unmarshal([]byte(raw[start:end]), &quoted); err != nil {
		t.Fatalf("payload not a quoted string: %v", err)
	}
	var payload struct {
		Version string `json:"version"`
		Notes   string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(quoted), &payload); err != nil {
		t.Fatalf("payload not JSON: %v", err)
	}
	return payload.Version, payload.Notes
}

func TestScheduledCheckEmitsEventOncePerVersion(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	fw := &fakeWindow{id: "main"}
	setMainWindow(b, fw)
	u := b.updaterFor()
	if u.checkAndNotify(context.Background()) {
		t.Fatal("available update stopped the loop")
	}
	evs := fw.evals()
	if len(evs) != 1 || !strings.Contains(evs[0], "update_available") || !strings.Contains(evs[0], "1.2.0") {
		t.Fatalf("evals = %v", evs)
	}
	if v, n := decodeUpdateEvalPayload(t, evs[0]); v != "1.2.0" || n != "What changed" {
		t.Fatalf("payload = (%q, %q)", v, n)
	}
	if u.checkAndNotify(context.Background()) || len(fw.evals()) != 1 {
		t.Fatalf("second check stopped or re-emitted: evals=%d", len(fw.evals()))
	}
}

func TestScheduledCheckUpToDateEmitsNothing(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.0.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	fw := &fakeWindow{id: "main"}
	setMainWindow(b, fw)
	if b.updaterFor().checkAndNotify(context.Background()) || len(fw.evals()) != 0 {
		t.Fatalf("up-to-date check stopped or emitted: %v", fw.evals())
	}
}

func TestScheduledCheckStopsOnUnsupported(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "", "", "")
	if !b.updaterFor().checkAndNotify(context.Background()) {
		t.Fatal("unbundled host did not stop the scheduled loop")
	}
}

func TestScheduledCheckRecoversFromPanic(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, fp := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	fp.versionHook = func() string { panic("boom in version read") }
	if b.updaterFor().checkAndNotify(context.Background()) {
		t.Fatal("a panicked check should retry next interval, not stop")
	}
}

func TestStartUpdaterRemovesStaleOldBundle(t *testing.T) {
	dir := t.TempDir()
	app, old := filepath.Join(dir, "Notes.app"), filepath.Join(dir, "Notes.app.old")
	if err := errors.Join(os.MkdirAll(app, 0o700), os.MkdirAll(filepath.Join(old, "Contents"), 0o700)); err != nil {
		t.Fatal(err)
	}
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.2.0", "Notes.app", dir)
	b.startUpdater(context.Background())
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("stale .old bundle survived: %v", err)
	}
	if _, err := os.Stat(app); err != nil {
		t.Fatalf("the running bundle was removed: %v", err)
	}
}

func TestStartUpdaterNegativeIntervalStartsNoLoop(t *testing.T) {
	pub, _, _ := ed25519.GenerateKey(nil)
	for _, interval := range []time.Duration{-1, 0, time.Hour} {
		t.Run(interval.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var log bytes.Buffer
				b := New(Config{
					ID: "update.test.app", Shell: newFakeShell(), Logger: slog.New(slog.NewTextHandler(&log, nil)),
					Update: &UpdateConfig{FeedURL: "https://example.com/manifest.json", PublicKey: hex.EncodeToString(pub), Interval: interval},
				})
				b.updaterFor().platform = &fakeUpdatePlatform{}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				b.startUpdater(ctx)
				time.Sleep(firstUpdateCheckDelay + time.Second)
				synctest.Wait()
				if checked := strings.Contains(log.String(), "scheduled checks stopped"); checked != (interval >= 0) {
					t.Fatalf("interval %s: scheduled check ran = %t, log = %s", interval, checked, &log)
				}
			})
		})
	}
}

func TestStartUpdaterWarnsOnAdHocOptOut(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the field only acts on macOS")
	}
	for _, allow := range []bool{false, true} {
		var logs bytes.Buffer
		b := New(Config{
			ID: "update.test.app", Shell: newFakeShell(), Logger: slog.New(slog.NewTextHandler(&logs, nil)),
			Update: &UpdateConfig{FeedURL: "https://updates.example.com/manifest.json", PublicKey: strings.Repeat("ab", 32), Interval: -1, MacOSAllowAdHoc: allow},
		})
		b.updaterFor().platform = &fakeUpdatePlatform{version: "1.0.0", name: "Notes.app", dir: t.TempDir()}
		b.startUpdater(context.Background())
		if warned := strings.Contains(logs.String(), "MacOSAllowAdHoc is set"); warned != allow {
			t.Errorf("MacOSAllowAdHoc=%v: warned=%v; log: %s", allow, warned, logs.String())
		}
	}
}

func TestUpdateNotifyRetriesDelivery(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	u, res := b.updaterFor(), Update{Available: true, Version: "1.2.0", Notes: "Changes"}
	u.notifyOnce(res) // no window yet
	refuse, attempts := true, 0
	w := &hookUpdateWindow{fakeWindow: fakeWindow{id: "main"}}
	w.onEval = func(js string) error {
		attempts++
		if refuse {
			return fmt.Errorf("window not ready")
		}
		return w.fakeWindow.Eval(js)
	}
	setMainWindow(b, w)
	u.notifyOnce(res)
	refuse = false
	u.notifyOnce(res)
	u.notifyOnce(res)
	if len(w.evals()) != 1 || attempts != 2 {
		t.Fatalf("deliveries=%d attempts=%d, want 1 and 2", len(w.evals()), attempts)
	}
}

func TestUpdateNotifySharesInflight(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w := &hookUpdateWindow{}
	w.onEval = func(js string) error {
		once.Do(func() { close(started) })
		<-release
		return w.fakeWindow.Eval(js)
	}
	b.window = w
	u, res := b.updaterFor(), Update{Available: true, Version: "1.2.0"}
	first, second := make(chan struct{}), make(chan struct{})
	go func() { defer close(first); u.notifyOnce(res) }()
	<-started
	go func() { defer close(second); u.notifyOnce(res) }()
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Error("overlapping notification did not return")
	}
	close(release)
	<-first
	<-second
	if got := len(w.evals()); got != 1 {
		t.Fatalf("overlapping deliveries = %d, want 1", got)
	}
}

func TestUpdateNotifyRetriesAfterPanic(t *testing.T) {
	feed := newUpdateFeedServer(t, "1.2.0")
	b, _ := updateTestBattery(t, feed.srv.URL+"/manifest.json", feed.pubHex, "1.0.0", "Notes.app", t.TempDir())
	panics := true
	w := &hookUpdateWindow{}
	w.onEval = func(js string) error {
		if panics {
			panic("window not ready")
		}
		return w.fakeWindow.Eval(js)
	}
	b.window = w
	u := b.updaterFor()
	if u.checkAndNotify(context.Background()) {
		t.Fatal("panic stopped scheduled checks")
	}
	panics = false
	u.checkAndNotify(context.Background())
	if got := len(w.evals()); got != 1 {
		t.Fatalf("deliveries after panic = %d, want 1", got)
	}
}

func TestInstallRefusesConcurrentInstall(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	fp.verifyHook = func() {
		if calls.Add(1) == 1 {
			close(entered)
			<-release
		}
	}
	first := make(chan error, 1)
	go func() { first <- b.InstallUpdate(context.Background()) }()
	<-entered
	err := b.InstallUpdate(context.Background())
	close(release)
	var derr *Error
	if !errors.As(err, &derr) || derr != errUpdateInProgress {
		t.Fatalf("second install during the first = %v, want %v", err, errUpdateInProgress)
	}
	if err := <-first; err != nil {
		t.Fatalf("first install = %v", err)
	}
	if got := runningExe(t, bundleDir); got != "#!new 1.2.0" {
		t.Fatalf("installed executable = %q", got)
	}
	assertNoStaging(t, b)
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateInstalled) {
		t.Fatalf("install after a finished install = %v, want %v", err, errUpdateInstalled)
	}
	if len(fp.relaunched) != 1 {
		t.Fatalf("relaunches = %v, want exactly one", fp.relaunched)
	}
}

func TestInstallRefusesMislabelledBundle(t *testing.T) {
	for name, archive := range map[string][]byte{
		"older version": installBundleZip(t, installTestID, "1.1.0"),
		"other app":     installBundleZip(t, "dev.gofastr.other", "1.2.0"),
	} {
		t.Run(name, func(t *testing.T) {
			b, fp, bundleDir := installFixture(t, "1.2.0", archive)
			if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
				t.Fatalf("install = %v, want %v", err, errUpdateArchive)
			}
			if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
				t.Fatalf("the running bundle was replaced: %q", got)
			}
			if len(fp.verified)+len(fp.relaunched) != 0 {
				t.Fatalf("apply steps ran: %v %v", fp.verified, fp.relaunched)
			}
		})
	}
}

func TestInstallRefusesWithoutRunningIdentifier(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	fp.identifier = ""
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install with no running identifier = %v", err)
	}
	if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
		t.Fatalf("the running bundle was replaced: %q", got)
	}
	lb, lp, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0"))
	lp.identifier = ""
	lb.updaterFor().platform = &blankIDLayout{lp}
	if err := lb.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install with an empty identifier on both sides = %v", err)
	}
	if got := readIn(t, dir, "Notes.exe"); got != "exe 1.0.0" {
		t.Fatalf("the running executable was replaced: %q", got)
	}
}

func TestInstallRefusesArchiveOffTheFeed(t *testing.T) {
	served := installBundleZip(t, installTestID, "1.2.0")
	signed := bytes.Clone(served)
	signed[len(signed)-1] ^= 0xff
	b, fp, bundleDir := installFixtureServing(t, "1.2.0", signed, served)
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install = %v, want %v", err, errUpdateArchive)
	}
	if len(fp.verified) != 0 {
		t.Fatalf("signature check ran on unverified archive: %v", fp.verified)
	}
	assertNothingInstalled(t, b, fp, bundleDir)
}

func TestInstallRefusesFailedSignatureCheck(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	fp.verifyErr = errors.New("codesign: a sealed resource is missing or invalid")
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install = %v, want %v", err, errUpdateArchive)
	}
	if len(fp.verified) != 1 {
		t.Fatalf("signature checks = %v, want one", fp.verified)
	}
	assertNothingInstalled(t, b, fp, bundleDir)
}

func TestInstallRefusesDowngrade(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	fp.version = "2.0.0"
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateNotAvailable) {
		t.Fatalf("install = %v, want %v", err, errUpdateNotAvailable)
	}
	assertNothingInstalled(t, b, fp, bundleDir)
}

func TestFileLayoutInstallSwapsEveryFile(t *testing.T) {
	b, p, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0"))
	if err := b.InstallUpdate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if readIn(t, dir, "Notes.exe") != "exe 1.2.0" || readIn(t, dir, update.WebView2LoaderName) != "dll 1.2.0" || readIn(t, dir, "Notes.exe.old") != "exe 1.0.0" {
		t.Fatalf("files after swap: exe=%q dll=%q old=%q", readIn(t, dir, "Notes.exe"), readIn(t, dir, update.WebView2LoaderName), readIn(t, dir, "Notes.exe.old"))
	}
	if len(p.relaunched) != 1 || p.relaunched[0] != filepath.Join(dir, "Notes.exe") || len(p.verified) != 1 {
		t.Fatalf("relaunched=%q verified=%q", p.relaunched, p.verified)
	}
	b.updaterFor().removeStaleOld()
	for _, name := range []string{"Notes.exe.old", update.WebView2LoaderName + ".old"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s survived the cleanup: %v", name, err)
		}
	}
}

func TestFileLayoutInstallRefusesAStrayFile(t *testing.T) {
	b, p, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0", "README.txt"))
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateArchive) {
		t.Fatalf("install = %v, want %v", err, errUpdateArchive)
	}
	if got := readIn(t, dir, "Notes.exe"); got != "exe 1.0.0" || len(p.verified) != 0 {
		t.Fatalf("Notes.exe=%q verified=%v", got, p.verified)
	}
}

func failLoaderRename(loader, step string) func(string, string) error {
	return func(oldpath, newpath string) error {
		if (step == "aside" && oldpath == loader && newpath == loader+".old") ||
			(step == "into place" && oldpath == loader+".new" && newpath == loader) {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrPermission}
		}
		return os.Rename(oldpath, newpath)
	}
}

func TestFileLayoutInstallRollsBackEarlierFiles(t *testing.T) {
	for _, step := range []string{"aside", "into place"} {
		t.Run(step, func(t *testing.T) {
			b, p, dir := layoutFixture(t, windowsLayoutZip(t, "1.2.0"))
			b.updaterFor().rename = failLoaderRename(filepath.Join(dir, update.WebView2LoaderName), step)
			if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
				t.Fatalf("install = %v, want %v", err, errUpdateApply)
			}
			if got := fmt.Sprintf("%s / %s", readIn(t, dir, "Notes.exe"), readIn(t, dir, update.WebView2LoaderName)); got != "exe 1.0.0 / dll 1.0.0" {
				t.Fatalf("after failed swap: %s", got)
			}
			if len(p.relaunched) != 0 {
				t.Fatalf("relaunched %q after failed swap", p.relaunched)
			}
		})
	}
}

func TestInstallSwapFailureLogsNoPath(t *testing.T) {
	b, _, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	logs := &swapLogCapture{}
	b.logger = slog.New(logs)
	current, moves := filepath.Join(bundleDir, "Notes.app"), 0
	b.updaterFor().rename = func(oldpath, newpath string) error {
		if newpath == current {
			moves++
			if moves == 1 {
				return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrPermission}
			}
		}
		return os.Rename(oldpath, newpath)
	}
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
		t.Fatalf("install = %v, want %v", err, errUpdateApply)
	}
	if got := runningExe(t, bundleDir); got != "#!old 1.0.0" {
		t.Fatalf("rollback did not restore running bundle: %q", got)
	}
	log := logs.text()
	assertNoPath(t, log, bundleDir, b.dataDir, os.TempDir())
	if !strings.Contains(log, "rename: permission denied") || strings.Contains(log, "Notes.app") {
		t.Fatalf("unexpected swap failure log:\n%s", log)
	}
}

func TestInstallRetryAfterFailedRollbackKeepsOldBundle(t *testing.T) {
	b, fp, bundleDir := installFixture(t, "1.2.0", installBundleZip(t, installTestID, "1.2.0"))
	logs := &swapLogCapture{}
	b.logger = slog.New(logs)
	current, failing := filepath.Join(bundleDir, "Notes.app"), true
	b.updaterFor().rename = func(oldpath, newpath string) error {
		if failing && newpath == current {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: fs.ErrPermission}
		}
		return os.Rename(oldpath, newpath)
	}
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
		t.Fatalf("install = %v, want %v", err, errUpdateApply)
	}
	if _, err := os.Lstat(current); !os.IsNotExist(err) {
		t.Fatalf("running bundle still present after failed rollback: %v", err)
	}
	oldExe := filepath.Join(current+".old", "Contents", "MacOS", "Notes")
	if got, err := os.ReadFile(oldExe); err != nil || string(got) != "#!old 1.0.0" {
		t.Fatalf(".old should hold running bundle, got %q, %v", got, err)
	}
	failing = false
	if err := b.InstallUpdate(context.Background()); !errors.Is(err, errUpdateApply) {
		t.Fatalf("retry over missing bundle = %v, want %v", err, errUpdateApply)
	}
	if got, err := os.ReadFile(oldExe); err != nil || string(got) != "#!old 1.0.0" || len(fp.relaunched) != 0 {
		t.Fatalf("retry damaged .old or relaunched: %q %v %v", got, err, fp.relaunched)
	}
	log := logs.text()
	if !strings.Contains(log, "ROLLBACK FAILED") || !strings.Contains(log, "the app bundle is missing, so the update was not applied") || strings.Contains(log, "Notes.app") {
		t.Fatalf("unexpected retry log:\n%s", log)
	}
	assertNoPath(t, log, bundleDir, b.dataDir, os.TempDir())
}

func optionalUnits(t *testing.T, have, want string) (dir, staged string, units []update.Unit) {
	t.Helper()
	dir, staged = t.TempDir(), t.TempDir()
	for at, version := range map[string]string{dir: have, staged: want} {
		files := map[string]string{"Notes.exe": "exe"}
		if version != "" {
			files["Notes.resources/helper"] = version
		}
		writeTree(t, at, files)
	}
	return dir, staged, []update.Unit{
		{Rel: "Notes.exe", Current: filepath.Join(dir, "Notes.exe")},
		{Rel: "Notes.resources", Current: filepath.Join(dir, "Notes.resources"), Optional: true},
	}
}

func helpers(t *testing.T, dir string) map[string]string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "Notes.resources*", "helper"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range found {
		body, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		out[strings.TrimPrefix(filepath.Base(filepath.Dir(name)), "Notes")] = string(body)
	}
	return out
}

func TestSwapTakesAnOptionalUnitEitherVersionLacks(t *testing.T) {
	for _, c := range []struct {
		have, want string
		after      map[string]string
	}{
		{"1", "2", map[string]string{".resources": "2", ".resources.old": "1"}},
		{"", "2", map[string]string{".resources": "2"}},
		{"1", "", map[string]string{".resources.old": "1"}},
		{"", "", map[string]string{}},
	} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, c.have, c.want)
		writeTree(t, dir, map[string]string{"Notes.resources.old/helper": "0", "Notes.resources.new/helper": "0"})
		if !(&updater{b: b}).swap(staged, units) {
			t.Fatalf("%q to %q: swap failed", c.have, c.want)
		}
		if got := helpers(t, dir); !maps.Equal(got, c.after) {
			t.Errorf("%q to %q: %v, want %v", c.have, c.want, got, c.after)
		}
	}
}

func TestSwapRollsBackAnOptionalUnit(t *testing.T) {
	for _, c := range []struct{ have, want string }{{"1", "2"}, {"", "2"}, {"1", ""}} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, c.have, c.want)
		units[0], units[1] = units[1], units[0]
		u := &updater{b: b, rename: func(from, to string) error {
			if strings.HasSuffix(from, "Notes.exe.new") {
				return errors.New("in use")
			}
			return os.Rename(from, to)
		}}
		if u.swap(staged, units) {
			t.Fatalf("%q to %q: swap reported success", c.have, c.want)
		}
		if got := helpers(t, dir)[".resources"]; got != c.have {
			t.Errorf("%q to %q: folder holds %q after rollback, want %q", c.have, c.want, got, c.have)
		}
	}
}

func TestSwapRefusesAHalfCopiedOptionalUnit(t *testing.T) {
	for _, have := range []string{"1", ""} {
		b, _ := newTestBattery(t)
		dir, staged, units := optionalUnits(t, have, "2")
		u := &updater{b: b, moveTree: func(src, dst string) error {
			if !strings.HasSuffix(src, "Notes.resources") {
				return update.MoveTree(src, dst)
			}
			writeTree(t, dst, map[string]string{"first": "2"})
			return &fs.PathError{Op: "open", Path: filepath.Join(src, "helper"), Err: fs.ErrNotExist}
		}}
		if u.swap(staged, units) {
			t.Errorf("from %q: swap reported success with half the folder", have)
		}
		if got := helpers(t, dir)[".resources"]; got != have {
			t.Errorf("from %q: folder holds %q, want %q", have, got, have)
		}
		if _, err := os.Lstat(filepath.Join(dir, "Notes.exe.old")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("from %q: executable was moved: %v", have, err)
		}
	}
}

func TestSwapStillNeedsARequiredUnit(t *testing.T) {
	b, _ := newTestBattery(t)
	dir, staged, units := optionalUnits(t, "1", "2")
	if err := os.Remove(filepath.Join(staged, "Notes.exe")); err != nil {
		t.Fatal(err)
	}
	if (&updater{b: b}).swap(staged, units) {
		t.Fatal("swap accepted an update without its executable")
	}
	if got := helpers(t, dir)[".resources"]; got != "1" {
		t.Fatalf("folder holds %q, want installed copy", got)
	}
}
