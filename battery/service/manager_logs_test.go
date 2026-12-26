package service

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func bootedSystemd(t *testing.T, booted bool) {
	t.Helper()
	prev := systemdBooted
	systemdBooted = func() bool { return booted }
	t.Cleanup(func() { systemdBooted = prev })
}

func TestDaemonArgvCarriesBaseDir(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	args := must(b.daemonArgv("/opt/hello", 47811))(t)
	if got, want := strings.Join(args, " "), "/opt/hello service daemon --port 47811 --base-dir "+os.Getenv(dataDirEnv); got != want {
		t.Fatalf("argv %q, want %q", got, want)
	}
	b.baseOverride = "/elsewhere"
	if l := mustLayout(t, b, false); l.dir != filepath.Join("/elsewhere", "dev.gofastr.svctest") {
		t.Fatalf("layout = %s", l.dir)
	}
}

func TestDaemonRefusesRelativeBaseDir(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	if err := b.dispatch(context.Background(), []string{"daemon", "--base-dir", "rel/dir"}, nil); err == nil || !strings.Contains(err.Error(), "must be absolute") {
		t.Fatalf("relative --base-dir = %v", err)
	}
}

func TestInstallRefusesLongSocketPathFirst(t *testing.T) {
	b, ft, _ := testBattery(t, "darwin", Config{})
	t.Setenv(dataDirEnv, filepath.Join(t.TempDir(), strings.Repeat("d", maxSocketPath)))
	if err := b.install(b.cfg.Port); err == nil || !strings.Contains(err.Error(), "byte limit") || len(ft.got()) != 0 {
		t.Fatalf("err=%v tools=%q", err, ft.got())
	}
}

func TestDevLayoutPerWorktree(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	devIsolationID = func() string { return "wt_abc" }
	if filepath.Base(mustLayout(t, b, true).dir) != "dev.gofastr.svctest.dev-wt_abc" || filepath.Base(mustLayout(t, b, false).dir) != "dev.gofastr.svctest" {
		t.Fatal("unexpected worktree/installed layout")
	}
}

func TestPathSegment(t *testing.T) {
	for _, id := range []string{"wt_plain-1", "a", strings.Repeat("x", 32)} {
		if pathSegment(id) != id {
			t.Errorf("pathSegment(%q) changed", id)
		}
	}
	for _, id := range []string{"../../etc", "a b", `c:\x`, "", strings.Repeat("x", 33), "é"} {
		if got := pathSegment(id); len(got) != 10 || strings.Trim(got, "0123456789abcdef") != "" {
			t.Errorf("pathSegment(%q) = %q, want 10-hex hash", id, got)
		}
	}
}

func TestDefaultBrowser(t *testing.T) {
	for _, c := range []struct {
		name  string
		store bool
		out   string
		want  string
	}{
		{"no store", false, "", "com.apple.Safari"},
		{"http handler", true, `[{"LSHandlerURLScheme":"mailto","LSHandlerRoleAll":"com.apple.mail"},{"LSHandlerURLScheme":"http","LSHandlerRoleAll":"com.microsoft.edgemac"}]`, "com.microsoft.edgemac"},
		{"no http entry", true, `[{"LSHandlerContentType":"public.html","LSHandlerRoleAll":"com.example.editor"}]`, "com.apple.Safari"},
		{"not a bundle id", true, `[{"LSHandlerURLScheme":"http","LSHandlerRoleAll":"-a /evil"}]`, ""},
		{"unreadable", true, `not json`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := setHome(t)
			b, ft, _ := testBattery(t, "darwin", Config{})
			if c.store {
				path := filepath.Join(home, launchServicesPrefs)
				noErr(t, os.MkdirAll(filepath.Dir(path), 0o700))
				writeFile(t, path, nil)
				ft.out["plutil"] = []byte(c.out)
			}
			if got := b.defaultBrowser(); got != c.want {
				t.Fatalf("defaultBrowser() = %q, want %q", got, c.want)
			}
		})
	}
}

func TestLaunchBrowserNamesTheBrowserOnMac(t *testing.T) {
	setHome(t)
	b, ft, _ := testBattery(t, "darwin", Config{})
	noErr(t, b.launchBrowser("/s/p.html"))
	assertArgv(t, ft.got(), []string{"open -b com.apple.Safari /s/p.html"})
}

func TestManagerForEachOS(t *testing.T) {
	for goos, kind := range map[string]string{"darwin": "launchd", "linux": "systemd --user", "windows": "Task Scheduler", "freebsd": "none"} {
		if got := managerFor(goos).kind(); got != kind {
			t.Errorf("managerFor(%s) = %q, want %q", goos, got, kind)
		}
	}
}

func TestUnsupportedOSRefusesInstall(t *testing.T) {
	b, ft, _ := testBattery(t, "freebsd", Config{})
	if err := b.install(b.cfg.Port); err == nil || !strings.Contains(err.Error(), "not supported on freebsd") || len(ft.got()) != 0 {
		t.Fatalf("err=%v tools=%v", err, ft.got())
	}
}

func TestInstallRefusesRoot(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		b, ft, _ := testBattery(t, goos, Config{})
		geteuid = func() int { return 0 }
		if err := b.install(b.cfg.Port); err == nil || !strings.Contains(err.Error(), "as root") || len(ft.got()) != 0 {
			t.Errorf("%s err=%v tools=%v", goos, err, ft.got())
		}
	}
}

func TestLaunchdInstallArgv(t *testing.T) {
	home := setHome(t)
	b, ft, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	noErr(t, (launchd{}).install(b, "/opt/hello", 47811))
	plist := filepath.Join(home, "Library", "LaunchAgents", "dev.gofastr.svctest.plist")
	assertArgv(t, ft.got(), []string{
		"launchctl bootout gui/501/dev.gofastr.svctest",
		"launchctl enable gui/501/dev.gofastr.svctest",
		"launchctl bootstrap gui/501 " + plist,
	})
	filepermtest.AssertOwnerOnly(t, plist, 0o600)
}

func TestLaunchdStartFallsBackToBootstrap(t *testing.T) {
	home := setHome(t)
	b, ft, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	ft.fail["launchctl kickstart"] = errors.New("exit status 113")
	noErr(t, (launchd{}).start(b))
	assertArgv(t, ft.got(), []string{
		"launchctl kickstart gui/501/dev.gofastr.svctest",
		"launchctl bootstrap gui/501 " + filepath.Join(home, "Library", "LaunchAgents", "dev.gofastr.svctest.plist"),
	})
}

type plistDoc struct {
	Dict struct {
		Items []struct {
			XMLName xml.Name
			Value   string   `xml:",chardata"`
			Strings []string `xml:"string"`
		} `xml:",any"`
	} `xml:"dict"`
}

func TestLaunchdPlistEscapes(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	exe := `/Users/a&b/<x>/"q"/hello`
	raw := (launchd{}).plist(b, daemonArgs(exe, 47811, "/base"), "/logs/service.log")
	var doc plistDoc
	noErr(t, xml.Unmarshal(raw, &doc))
	var args []string
	for i, it := range doc.Dict.Items {
		if it.XMLName.Local == "key" && it.Value == "ProgramArguments" {
			args = doc.Dict.Items[i+1].Strings
		}
	}
	assertArgv(t, args, []string{exe, "service", "daemon", "--port", "47811", "--base-dir", "/base"})
	for _, s := range []string{"<key>RunAtLoad</key>", "<key>SuccessfulExit</key>\n\t\t<false/>", "<string>Background</string>"} {
		if !strings.Contains(string(raw), s) {
			t.Errorf("plist lacks %q", s)
		}
	}
}

func TestLaunchdUninstallRemovesPlist(t *testing.T) {
	home := setHome(t)
	b, _, _ := testBattery(t, "darwin", Config{})
	noErr(t, (launchd{}).install(b, "/opt/hello", 47811))
	if ok, _ := (launchd{}).installed(b); !ok {
		t.Fatal("installed() false")
	}
	noErr(t, (launchd{}).uninstall(b))
	if fileExists(filepath.Join(home, "Library", "LaunchAgents", "dev.gofastr.svctest.plist")) {
		t.Fatal("plist left behind")
	}
	noErr(t, (launchd{}).uninstall(b))
}

func TestSystemdInstallArgv(t *testing.T) {
	setHome(t)
	bootedSystemd(t, true)
	b, ft, _ := testBattery(t, "linux", Config{})
	noErr(t, (systemdUser{}).install(b, "/opt/hello", 47811))
	base := os.Getenv(dataDirEnv)
	path := filepath.Join(base, "dev.gofastr.svctest", "dev.gofastr.svctest.service")
	assertArgv(t, ft.got(), []string{
		"systemctl --user daemon-reload",
		"systemctl --user enable " + path,
		"systemctl --user restart dev.gofastr.svctest.service",
	})
	unit := string(must(os.ReadFile(path))(t))
	execLine := `ExecStart="/opt/hello" "service" "daemon" "--port" "47811" "--base-dir" "` + strings.ReplaceAll(base, `\`, `\\`) + `"`
	for _, s := range []string{"Type=notify", "NotifyAccess=main", execLine, "Restart=on-failure", "WantedBy=default.target"} {
		if !strings.Contains(unit, s) {
			t.Errorf("unit lacks %q", s)
		}
	}
}

func TestSystemdInstallNeedsSystemd(t *testing.T) {
	setHome(t)
	bootedSystemd(t, false)
	b, ft, _ := testBattery(t, "linux", Config{})
	if err := (systemdUser{}).install(b, "/opt/hello", 47811); err == nil || !strings.Contains(err.Error(), "systemd is not running") || len(ft.got()) != 0 {
		t.Fatalf("err=%v tools=%q", err, ft.got())
	}
}

func TestSystemdUninstallRemovesDropIns(t *testing.T) {
	home := setHome(t)
	bootedSystemd(t, true)
	b, ft, _ := testBattery(t, "linux", Config{})
	noErr(t, (systemdUser{}).install(b, "/opt/hello", 47811))
	dropIn := filepath.Join(home, ".config", "systemd", "user", "dev.gofastr.svctest.service.d")
	noErr(t, os.MkdirAll(dropIn, 0o700))
	unit, _ := (systemdUser{}).unitPath(b)
	noErr(t, (systemdUser{}).uninstall(b))
	if fileExists(dropIn) || fileExists(unit) || !slices.Contains(ft.got(), "systemctl --user disable --now dev.gofastr.svctest.service") {
		t.Fatalf("dropIn=%v unit=%v argv=%q", fileExists(dropIn), fileExists(unit), ft.got())
	}
}

func TestSystemdUninstallKeepsUnitOnDisableFailure(t *testing.T) {
	setHome(t)
	bootedSystemd(t, true)
	b, ft, _ := testBattery(t, "linux", Config{})
	noErr(t, (systemdUser{}).install(b, "/opt/hello", 47811))
	ft.fail["systemctl --user disable"] = errors.New("exit status 1")
	if (systemdUser{}).uninstall(b) == nil {
		t.Fatal("uninstall succeeded after disable failure")
	}
	if unit, _ := (systemdUser{}).unitPath(b); !fileExists(unit) {
		t.Fatal("unit deleted after disable failed")
	}
}

func TestSystemdLogsArgv(t *testing.T) {
	b, ft, _ := testBattery(t, "linux", Config{})
	noErr(t, (systemdUser{}).logs(b, 50, true))
	assertArgv(t, ft.got(), []string{"journalctl --user --unit dev.gofastr.svctest.service --no-pager --lines 50 --follow"})
}

func TestQuoteSystemd(t *testing.T) {
	for in, want := range map[string]string{
		"/opt/hello": `"/opt/hello"`, "/opt/my app": `"/opt/my app"`, `/a"b`: `"/a\"b"`,
		`/a\b`: `"/a\\b"`, "/100%/x": `"/100%%/x"`, "/$HOME/x": `"/$$HOME/x"`, "/${HOME}%h\\\"": `"/$${HOME}%%h\\\""`,
	} {
		if got := quoteSystemd(in); got != want {
			t.Errorf("quoteSystemd(%q) = %s, want %s", in, got, want)
		}
	}
}

type taskDoc struct {
	Triggers struct {
		Logon struct {
			UserID string `xml:"UserId"`
		} `xml:"LogonTrigger"`
	} `xml:"Triggers"`
	Principal struct {
		LogonType string `xml:"LogonType"`
		RunLevel  string `xml:"RunLevel"`
	} `xml:"Principals>Principal"`
	Exec struct {
		Command   string `xml:"Command"`
		Arguments string `xml:"Arguments"`
	} `xml:"Actions>Exec"`
}

func TestTaskXML(t *testing.T) {
	b, _, _ := testBattery(t, "windows", Config{})
	exe := `C:\Users\a&b\AppData\Local\Programs\dev.gofastr.svctest\hello.exe`
	raw := (taskScheduler{}).taskXML(b, daemonArgs(exe, 47811, `C:\Users\a b\AppData\Roaming`), `PC\a&b`)
	var doc taskDoc
	noErr(t, xml.Unmarshal([]byte(raw[strings.Index(raw, "?>")+2:]), &doc))
	if doc.Exec.Command != exe || doc.Exec.Arguments != `service daemon --port 47811 --base-dir "C:\Users\a b\AppData\Roaming"` ||
		doc.Triggers.Logon.UserID != `PC\a&b` || doc.Principal.LogonType != "InteractiveToken" || doc.Principal.RunLevel != "LeastPrivilege" {
		t.Fatalf("unexpected taskDoc: %+v", doc)
	}
}

func TestEncodeUTF16HasBOM(t *testing.T) {
	got := encodeUTF16("<é>")
	if got[0] != 0xFF || got[1] != 0xFE {
		t.Fatalf("no BOM: % x", got[:2])
	}
	u := make([]uint16, 0, (len(got)-2)/2)
	for i := 2; i < len(got); i += 2 {
		u = append(u, uint16(got[i])|uint16(got[i+1])<<8)
	}
	if string(utf16.Decode(u)) != "<é>" {
		t.Fatalf("round trip mismatch")
	}
}

func TestQuoteWindowsArg(t *testing.T) {
	for in, want := range map[string]string{
		"daemon": "daemon", "": `""`, `C:\My App\x.exe`: `"C:\My App\x.exe"`,
		`a"b`: `"a\"b"`, `C:\dir\ x\`: `"C:\dir\ x\\"`, `a\\"b c`: `"a\\\\\"b c"`,
	} {
		if got := quoteWindowsArg(in); got != want {
			t.Errorf("quoteWindowsArg(%q) = %s, want %s", in, got, want)
		}
	}
}

func consumeBackslashes(s string, i int, cur *strings.Builder, inQuote *bool) int {
	n := 0
	for i < len(s) && s[i] == '\\' {
		n++
		i++
	}
	if i < len(s) && s[i] == '"' {
		cur.WriteString(strings.Repeat(`\`, n/2))
		if n%2 == 1 {
			cur.WriteByte('"')
		} else {
			*inQuote = !*inQuote
		}
		return i
	}
	cur.WriteString(strings.Repeat(`\`, n))
	return i - 1
}

func parseWindowsArgs(s string) []string {
	var args []string
	var cur strings.Builder
	inQuote, have := false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			i, have = consumeBackslashes(s, i, &cur, &inQuote), true
		case c == '"':
			inQuote, have = !inQuote, true
		case (c == ' ' || c == '\t') && !inQuote:
			if have {
				args = append(args, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteByte(c)
			have = true
		}
	}
	if have {
		args = append(args, cur.String())
	}
	return args
}

func TestQuoteWindowsArgRoundTrips(t *testing.T) {
	words := []string{"", "a", `a b`, `a"b`, `a\b`, `a\"b`, `a\\"b`, `a\`, `a\\`, `a b\`, `"`, `\"`, `\\\"`, "\t", `C:\Program Files\x\`}
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = quoteWindowsArg(w)
	}
	if got := parseWindowsArgs(strings.Join(quoted, " ")); !reflect.DeepEqual(got, words) {
		t.Fatalf("got %q, want %q", got, words)
	}
}

func TestTaskSchedulerUninstallArgv(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	noErr(t, (taskScheduler{}).uninstall(b))
	assertArgv(t, ft.got(), []string{
		"schtasks /End /TN dev.gofastr.svctest-S-1-5-21-7",
		"schtasks /Query /TN dev.gofastr.svctest-S-1-5-21-7",
		"schtasks /Delete /TN dev.gofastr.svctest-S-1-5-21-7 /F",
	})
}

func TestToolErrorScrubsOutput(t *testing.T) {
	b, ft, _ := testBattery(t, "linux", Config{})
	ft.fail["systemctl"] = errors.New("exit status 1")
	if err := (systemdUser{}).start(b); err == nil || strings.ContainsRune(err.Error(), 0x1b) || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("err = %q", err)
	}
}

func TestTrimLogBoundsArchivedTail(t *testing.T) {
	expected := bytes.Repeat([]byte("recent log\n"), maxLogSize/11+1)[:maxLogSize]
	for _, multiple := range []int64{2, 5} {
		path := filepath.Join(shortTempDir(t), "service.log")
		file, size := must(os.Create(path))(t), multiple*maxLogSize+73
		noErr(t, file.Truncate(size))
		_, err := file.WriteAt(expected, size-maxLogSize)
		noErr(t, err)
		noErr(t, file.Close())
		noErr(t, trimLog(path))
		if !bytes.Equal(must(os.ReadFile(path+".1"))(t), expected) {
			t.Fatalf("%d-byte log archive mismatch", size)
		}
		filepermtest.AssertOwnerOnly(t, path+".1", 0o600)
		if must(os.Stat(path))(t).Size() != 0 {
			t.Fatal("current log not truncated")
		}
	}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func TestFollowReopensRecreatedLog(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "service.log")
	writeFile(t, path, []byte("old one\nold two\n"))
	var out lockedBuf
	go func() { _ = tailFile(&out, path, 10, true) }()
	time.Sleep(700 * time.Millisecond)
	noErr(t, os.Remove(path))
	time.Sleep(700 * time.Millisecond)
	writeFile(t, path, []byte("new line\n"))
	waitUntil(t, 5*time.Second, 100*time.Millisecond, "recreated log", func() bool { return strings.Contains(out.String(), "new line") })
	if n := strings.Count(out.String(), "old one"); n != 1 {
		t.Fatalf("old one printed %d times", n)
	}
}

type countedLog struct {
	logFile
	open *atomic.Int32
	once sync.Once
}

func (c *countedLog) Close() error { c.once.Do(func() { c.open.Add(-1) }); return c.logFile.Close() }

func TestFollowClosesTheLogBetweenReads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	writeFile(t, path, []byte("first\n"))
	fi := must(os.Stat(path))(t)
	var open atomic.Int32
	counted := func(p string) (logFile, error) {
		f, err := openLog(p)
		if err != nil {
			return nil, err
		}
		open.Add(1)
		return &countedLog{logFile: f, open: &open}, nil
	}
	var out lockedBuf
	go func() { _ = followLog(&out, path, fi, counted) }()
	f := must(os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0))(t)
	_, err := f.WriteString("second\n")
	f.Close()
	noErr(t, err)
	waitUntil(t, 5*time.Second, 50*time.Millisecond, "appended line", func() bool { return strings.Contains(out.String(), "second") })
	waitUntil(t, 2*time.Second, 10*time.Millisecond, "open handle count 0", func() bool { return open.Load() == 0 })
}

type fakeLog struct {
	fi               os.FileInfo
	statErr, readErr error
	data             []byte
	closed           bool
}

func (f *fakeLog) ReadAt(p []byte, off int64) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	return copy(p, f.data[off:]), io.EOF
}
func (f *fakeLog) Stat() (os.FileInfo, error) { return f.fi, f.statErr }
func (f *fakeLog) Close() error               { f.closed = true; return nil }

func statNew(t *testing.T, dir, name string) os.FileInfo {
	t.Helper()
	p := filepath.Join(dir, name)
	writeFile(t, p, []byte("0123456789"))
	return must(os.Stat(p))(t)
}

func opens(log *fakeLog, err error) func(string) (logFile, error) {
	return func(string) (logFile, error) {
		if err != nil {
			return nil, err
		}
		return log, nil
	}
}

func TestReadFromRejectsAnotherFile(t *testing.T) {
	dir := t.TempDir()
	a, b, readFails := statNew(t, dir, "a.log"), statNew(t, dir, "b.log"), errors.New("read failed")
	for _, c := range []struct {
		name             string
		log              *fakeLog
		openErr, wantErr error
	}{
		{"replaced log", &fakeLog{fi: b, data: []byte("0123456789")}, nil, nil},
		{"open fails", nil, os.ErrNotExist, nil},
		{"stat fails", &fakeLog{fi: a, statErr: errors.New("stat failed")}, nil, nil},
		{"read fails", &fakeLog{fi: a, readErr: readFails}, nil, readFails},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, err := readFrom(opens(c.log, c.openErr), "service.log", a, 4, 10); !errors.Is(err, c.wantErr) || len(got) != 0 {
				t.Fatalf("readFrom = %q, %v", got, err)
			}
			if c.log != nil && !c.log.closed {
				t.Fatal("file left open")
			}
		})
	}
	same := &fakeLog{fi: a, data: []byte("0123456789")}
	if got := must(readFrom(opens(same, nil), "service.log", a, 4, 10))(t); string(got) != "456789" || !same.closed {
		t.Fatalf("readFrom = %q, closed=%v", got, same.closed)
	}
}

type logErrorWriter struct{ err error }

func (w logErrorWriter) Write([]byte) (int, error) { return 0, w.err }

func TestTailFilePropagatesOutputError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	writeFile(t, path, []byte("service ready\n"))
	want := errors.New("output unavailable")
	if err := tailFile(logErrorWriter{want}, path, 10, false); !errors.Is(err, want) {
		t.Fatalf("tailFile = %v, want %v", err, want)
	}
}

func TestTailFilePreservesTrailingBlankLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	writeFile(t, path, []byte("service ready\n\n"))
	var out bytes.Buffer
	noErr(t, tailFile(&out, path, 1, false))
	if out.String() != "\n" {
		t.Fatalf("last line = %q", out.String())
	}
}

func TestServiceLogsZeroLines(t *testing.T) {
	for _, goos := range []string{"darwin", "windows"} {
		b, _, out := testBattery(t, goos, Config{})
		inst := mustLayout(t, b, false)
		noErr(t, os.MkdirAll(inst.logDir(), 0o700))
		writeFile(t, inst.logPath(), []byte("old\nnew\n"))
		for _, tc := range []struct{ n, want string }{{"1", "new\n"}, {"0", ""}} {
			out.Reset()
			noErr(t, b.Run(t.Context(), []string{"service", "logs", "-n", tc.n}, nil))
			if out.String() != tc.want {
				t.Errorf("%s logs -n %s = %q, want %q", goos, tc.n, out.String(), tc.want)
			}
		}
	}
}

func TestTrimLogReportsStatFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log")
	if err := os.Symlink(path, path); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	if trimLog(path) == nil {
		t.Fatal("trimLog succeeded for unreadable path")
	}
}

func TestToolOutputKeepsStderrOut(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	if string(must((execTools{}).output("sh", "-c", `echo '[]'; echo 'warning: slow disk' >&2`))(t)) != "[]\n" {
		t.Fatal("stderr leaked into stdout")
	}
	if out, err := (execTools{}).output("sh", "-c", `echo partial; echo 'boom' >&2; exit 3`); err == nil || !strings.Contains(string(out), "boom") || !strings.Contains(string(out), "partial") {
		t.Fatalf("failed tool: out=%q err=%v", out, err)
	}
}

func TestToolThatLeavesAProgramRunningSucceeds(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	if string(must((execTools{}).output("sh", "-c", `sleep 5 & echo done`))(t)) != "done\n" {
		t.Fatal("unexpected output")
	}
}

func TestCanonicalRedirectFollowsBrowserAddr(t *testing.T) {
	for bind, want := range map[string]string{
		"127.0.0.1:47811": "http://127.0.0.1:47811/todos?a=1", "0.0.0.0:47811": "http://127.0.0.1:47811/todos?a=1",
		"[::1]:47811": "http://[::1]:47811/todos?a=1", "[::]:47811": "http://[::1]:47811/todos?a=1",
	} {
		g := newTestGate(t, false)
		g.pinAt(browserAddr(bind), gatePort, nil)
		if got := g.canonicalURL(httptest.NewRequest("GET", "http://localhost:47811/todos?a=1", nil)); got != want {
			t.Errorf("bind %s: got %q, want %q", bind, got, want)
		}
	}
}

func TestToolOutputAndLogsAreScrubbedForTheTerminal(t *testing.T) {
	const raw, want = "GET /x\u009b31mred\u009dtitle\u009c\x1b[0m\x7f\tok\nnext\u202e\n", "GET /x31mredtitle[0m\tok\nnext"
	if got := toolError("launchctl", nil, []byte(raw), errors.New("exit 1")).Error(); !strings.HasSuffix(got, ": "+want) {
		t.Errorf("toolError = %q", got)
	}
	path := filepath.Join(t.TempDir(), "app.log")
	writeFile(t, path, []byte(raw))
	var out strings.Builder
	noErr(t, tailFile(&out, path, 10, false))
	if out.String() != want+"\n" {
		t.Errorf("tailFile = %q", out.String())
	}
}
