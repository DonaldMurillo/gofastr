//gofastr:test-reads /gofastr.settings.yml

package service

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/xml"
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
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
	"github.com/DonaldMurillo/gofastr/framework/localrun"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

func TestValidateConfig(t *testing.T) {
	ok := Config{ID: "dev.gofastr.hello", Name: "hello", Port: 47811}
	noErr(t, validateConfig(ok))
	opened := ok
	opened.OpenPrefixes, opened.BindAddress = []string{"/api", "/hooks/v1"}, "0.0.0.0"
	noErr(t, validateConfig(opened))
	bad := map[string]func(*Config){
		"empty id": func(c *Config) { c.ID = "" }, "no dot": func(c *Config) { c.ID = "hello" },
		"leading dash": func(c *Config) { c.ID = "-dev.hello" }, "leading dot": func(c *Config) { c.ID = ".dev.hello" },
		"trailing dot": func(c *Config) { c.ID = "dev.hello." }, "empty segment": func(c *Config) { c.ID = "dev..hello" },
		"slash": func(c *Config) { c.ID = "dev/hello.x" }, "space": func(c *Config) { c.ID = "dev.hel lo" },
		"non-ascii": func(c *Config) { c.ID = "dev.hellö" }, "long id": func(c *Config) { c.ID = "a." + strings.Repeat("b", 199) },
		"name with slash": func(c *Config) { c.Name = "a/b" }, "name leading dash": func(c *Config) { c.Name = "-x" },
		"long name": func(c *Config) { c.Name = strings.Repeat("n", 65) }, "zero port": func(c *Config) { c.Port = 0 },
		"big port": func(c *Config) { c.Port = 65536 }, "negative devport": func(c *Config) { c.DevPort = -1 },
		"negative ttl": func(c *Config) { c.SessionTTL = -time.Second }, "allowhost scheme": func(c *Config) { c.AllowHosts = []string{"http://x"} },
		"allowhost path": func(c *Config) { c.AllowHosts = []string{"x/y"} }, "allowhost empty": func(c *Config) { c.AllowHosts = []string{""} },
		"open root": func(c *Config) { c.OpenPrefixes = []string{"/"} }, "open relative": func(c *Config) { c.OpenPrefixes = []string{"api"} },
		"open dotdot": func(c *Config) { c.OpenPrefixes = []string{"/api/.."} }, "open framework": func(c *Config) { c.OpenPrefixes = []string{"/__gofastr/sse"} },
		"bind hostname": func(c *Config) { c.BindAddress = "example.com" }, "bind with port": func(c *Config) { c.BindAddress = "0.0.0.0:80" },
		"bind with zone": func(c *Config) { c.BindAddress = "fe80::1%eth0" },
	}
	for name, mutate := range bad {
		c := ok
		mutate(&c)
		if validateConfig(c) == nil {
			t.Errorf("%s: accepted %+v", name, c)
		}
	}
}

func TestNewDefaults(t *testing.T) {
	b := New(Config{ID: "dev.gofastr.hello", Port: 47811})
	if b.err != nil || b.cfg.Name != "hello" || b.cfg.SessionTTL != defaultSessionTTL {
		t.Fatalf("New defaults = %+v (%v)", b.cfg, b.err)
	}
}

func TestRunReturnsConfigError(t *testing.T) {
	var out bytes.Buffer
	b := New(Config{ID: "nodot", Port: 1, Stdout: &out, Stderr: &out})
	if err := b.Run(context.Background(), nil, nil); err == nil || !strings.Contains(err.Error(), "Config.ID") {
		t.Fatalf("Run = %v", err)
	}
}

func TestRunRefusesUnknownCommands(t *testing.T) {
	b, _, out := testBattery(t, "darwin", Config{})
	for _, args := range [][]string{{"serve"}, {"service"}, {"service", "explode"}} {
		if b.Run(context.Background(), args, nil) == nil {
			t.Fatalf("accepted %v", args)
		}
	}
	if !strings.Contains(out.String(), "install [--port N]") {
		t.Fatalf("usage missing: %q", out.String())
	}
}

func TestDaemonRefusesBadPort(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	for _, args := range [][]string{{"service", "daemon", "--port", "0"}, {"service", "run", "--port", "70000"}} {
		if b.Run(context.Background(), args, nil) == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestOpenPrintNeedsHatch(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	if err := b.Run(context.Background(), []string{"service", "open", "--print"}, nil); err == nil || !strings.Contains(err.Error(), "InsecureTokenInURL") {
		t.Fatalf("open --print = %v", err)
	}
}

func TestOpenNotRunning(t *testing.T) {
	b, ft, _ := testBattery(t, "darwin", Config{})
	if err := b.Run(context.Background(), []string{"service", "open"}, nil); err == nil || !strings.Contains(err.Error(), "not running") || len(ft.got()) != 0 {
		t.Fatalf("open err=%v calls=%q", err, ft.got())
	}
}

func TestDataDirEnvMustBeAbsolute(t *testing.T) {
	t.Setenv(dataDirEnv, "relative/dir")
	if _, err := baseDir(); err == nil {
		t.Fatal("relative data dir accepted")
	}
}

func TestDataDirEnvRefusesControlBytes(t *testing.T) {
	for _, v := range []string{"/opt/a\nUser=root", "/opt/a\rb", "/opt/a\tb", "/opt/a\x7fb"} {
		t.Setenv(dataDirEnv, v)
		if _, err := baseDir(); err == nil {
			t.Errorf("data dir %q accepted", v)
		}
	}
}

func TestLayoutSeparatesDevAndInstalled(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	inst, dev := mustLayout(t, b, false), mustLayout(t, b, true)
	if inst.dir == dev.dir || filepath.Base(dev.dir) != "dev.gofastr.svctest.dev" {
		t.Fatalf("installed %s, dev %s", inst.dir, dev.dir)
	}
}

func TestSecretMintedOnceOwnerOnly(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "secret")
	a, b := must(loadOrMintSecret(path))(t), must(loadOrMintSecret(path))(t)
	if a != b || len(a) < 32 {
		t.Fatalf("secret not stable: %q then %q", a, b)
	}
	filepermtest.AssertOwnerOnly(t, path, 0o600)
	noErr(t, rotateSecret(path))
	if must(loadOrMintSecret(path))(t) == a {
		t.Fatal("rotate kept secret")
	}
}

func TestShortSecretRefused(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "secret")
	writeFile(t, path, []byte("short"))
	if _, err := loadOrMintSecret(path); err == nil {
		t.Fatal("5-byte secret accepted")
	}
}

func TestEnsurePrivateDirTightens(t *testing.T) {
	dir := filepath.Join(shortTempDir(t), "state")
	noErr(t, os.Mkdir(dir, 0o755))
	noErr(t, ensurePrivateDir(dir))
	filepermtest.AssertOwnerOnly(t, dir, 0o700)
}

func TestTrimLogKeepsOneGeneration(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "service.log")
	writeFile(t, path, bytes.Repeat([]byte("x"), maxLogSize+1))
	noErr(t, trimLog(path))
	if must(os.Stat(path))(t).Size() != 0 || must(os.Stat(path+".1"))(t).Size() != maxLogSize {
		t.Fatal("log trim sizes wrong")
	}
	writeFile(t, path, []byte("small"))
	noErr(t, trimLog(path))
	if string(must(os.ReadFile(path))(t)) != "small" {
		t.Fatal("small log trimmed")
	}
}

func TestTailFileLastLinesScrubbed(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "service.log")
	var sb strings.Builder
	for i := range 10 {
		fmt.Fprintf(&sb, "line %d\n", i)
	}
	sb.WriteString("evil \x1b]0;pwned\x07 tail\n")
	writeFile(t, path, []byte(sb.String()))
	var out bytes.Buffer
	noErr(t, tailFile(&out, path, 3, false))
	if out.String() != "line 8\nline 9\nevil ]0;pwned tail\n" {
		t.Fatalf("tail = %q", out.String())
	}
}

func TestTailFileMissing(t *testing.T) {
	var out bytes.Buffer
	noErr(t, tailFile(&out, filepath.Join(shortTempDir(t), "none.log"), 10, false))
	if !strings.Contains(out.String(), "no log yet") {
		t.Fatalf("output %q", out.String())
	}
}

func TestControlRoundTrip(t *testing.T) {
	path := startControl(t, echoOp)
	if resp := must(callControl(path, "status"))(t); !resp.OK || resp.PID != 42 {
		t.Fatalf("status = %+v", resp)
	}
	if _, err := callControl(path, "nope"); err == nil || !strings.Contains(err.Error(), "unknown op") {
		t.Fatalf("unknown op = %v", err)
	}
}

func TestControlRecoversHandlerPanic(t *testing.T) {
	path := startControl(t, echoOp)
	if _, err := callControl(path, "boom"); err == nil || !strings.Contains(err.Error(), "internal error") {
		t.Fatalf("panicking op = %v", err)
	}
	must(callControl(path, "status"))(t)
}

func TestControlRefusesMalformedRequests(t *testing.T) {
	path := startControl(t, echoOp)
	for name, payload := range map[string]string{
		"unknown field": `{"op":"status","extra":1}` + "\n",
		"duplicate key": `{"op":"status","op":"token"}` + "\n",
		"case-folded":   `{"OP":"status"}` + "\n",
		"not json":      "status\n",
	} {
		if got := rawControl(t, path, payload); !strings.Contains(got, "malformed request") {
			t.Errorf("%s: reply %q", name, got)
		}
	}
}

func TestControlBoundsRequestSize(t *testing.T) {
	path := startControl(t, echoOp)
	if got := rawControl(t, path, `{"op":"`+strings.Repeat("a", maxControlRequest)+`"}`+"\n"); !strings.Contains(got, "under 4 KiB") {
		t.Fatalf("oversized reply %q", got)
	}
}

func TestListenControlRefusesLiveSocket(t *testing.T) {
	if _, err := listenControl(startControl(t, echoOp)); !errors.Is(err, errAlreadyRunning) {
		t.Fatalf("second listen = %v", err)
	}
}

func TestListenControlReplacesStaleSocket(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "c.sock")
	writeFile(t, path, nil)
	must(listenControl(path))(t).Close()
}

func TestListenControlRestrictsSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("mode bits do not apply")
	}
	if must(os.Stat(startControl(t, echoOp)))(t).Mode().Perm()&0o077 != 0 {
		t.Fatal("socket not owner-only")
	}
}

func TestListenControlRefusesLongPath(t *testing.T) {
	if _, err := listenControl("/" + strings.Repeat("d", maxSocketPath) + "/c.sock"); err == nil || !strings.Contains(err.Error(), dataDirEnv) {
		t.Fatalf("long path = %v", err)
	}
}

func TestCallControlNotRunning(t *testing.T) {
	if _, err := callControl(filepath.Join(shortTempDir(t), "missing.sock"), "status"); !errors.Is(err, errNotRunning) {
		t.Fatalf("err = %v", err)
	}
}

func TestPeerIsSelfAcceptsOwnUser(t *testing.T) {
	path := filepath.Join(shortTempDir(t), "p.sock")
	ln := must(net.Listen("unix", path))(t)
	defer ln.Close()
	errc := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			errc <- err
			return
		}
		defer c.Close()
		errc <- peerIsSelf(c.(*net.UnixConn))
	}()
	c := must(net.Dial("unix", path))(t)
	defer c.Close()
	noErr(t, <-errc)
}

func TestControlRefusesForeignPeer(t *testing.T) {
	prev := peerCheck
	peerCheck = func(*net.UnixConn) error { return errors.New("peer uid 502 != 501") }
	t.Cleanup(func() { peerCheck = prev })
	var calls atomic.Int32
	path := startControl(t, func(string) controlResponse { calls.Add(1); return controlResponse{OK: true, Token: "t1"} })
	c := must(net.Dial("unix", path))(t)
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, `{"op":"token"}`+"\n")
	if got, _ := io.ReadAll(c); len(got) != 0 || calls.Load() != 0 {
		t.Fatalf("foreign peer got %q, calls=%d", got, calls.Load())
	}
}

func TestCheckPeerSID(t *testing.T) {
	self := "S-1-5-21-1004336348-1177238915-682003330-1001"
	noErr(t, checkPeerSID(self, self, 7))
	for _, peer := range []string{"S-1-5-21-1004336348-1177238915-682003330-1002", "S-1-5-18", "S-1-5-32-544", ""} {
		if checkPeerSID(peer, self, 7) == nil {
			t.Errorf("checkPeerSID(%q) accepted foreign peer", peer)
		}
	}
	if checkPeerSID("", "", 7) == nil {
		t.Error("unreadable own SID accepted peer")
	}
}

func assertDevRunGatingAndAuth(t *testing.T, d *devRun) {
	t.Helper()
	for _, p := range []string{"/", "/healthz", "/__gofastr/sse"} {
		if resp, body := d.get(t, p, "", nil); resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "svctest service open --dev") {
			t.Errorf("GET %s = %d %q", p, resp.StatusCode, body)
		}
	}
	_, port, _ := strings.Cut(d.addr, ":")
	if resp, _ := d.get(t, "/", "rebind.example:"+port, nil); resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host = %d", resp.StatusCode)
	}
	tokResp := must(callControl(d.l.socketPath(), "token"))(t)
	resp := d.login(t, tokResp.Token)
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) != 1 {
		t.Fatalf("login = %d, %d cookies", resp.StatusCode, len(resp.Cookies()))
	}
	if r, body := d.get(t, "/", "", resp.Cookies()[0]); r.StatusCode != http.StatusOK || body != "hello from svctest" {
		t.Fatalf("signed-in GET / = %d %q", r.StatusCode, body)
	}
	if r := d.login(t, tokResp.Token); r.StatusCode != http.StatusForbidden {
		t.Fatalf("token redeemed twice: %d", r.StatusCode)
	}
}

func TestDevRunEndToEnd(t *testing.T) {
	d := startDevRun(t)
	if !d.rt.Dev || d.rt.DataDir != d.l.dir || len(d.rt.Secret) < 32 || !strings.HasPrefix(d.addr, "127.0.0.1:") {
		t.Fatalf("Runtime=%+v addr=%q", d.rt, d.addr)
	}
	filepermtest.AssertOwnerOnly(t, d.l.dir, 0o700)
	assertDevRunGatingAndAuth(t, d)

	var out strings.Builder
	b2 := New(Config{ID: d.b.cfg.ID, Port: d.b.cfg.Port, Stdout: &out, Stderr: &out})
	err := b2.Run(context.Background(), []string{"service", "run"}, func(Runtime) (*framework.App, error) {
		t.Error("second instance called builder")
		return nil, nil
	})
	if err == nil || !strings.Contains(err.Error(), "is already running") || !strings.Contains(err.Error(), "service status") {
		t.Fatalf("second instance = %v", err)
	}
	must(callControl(d.l.socketPath(), "stop"))(t)
	noErr(t, waitChan(t, d.done, 15*time.Second, "control stop"))
	d.done <- nil
	if _, err := callControl(d.l.socketPath(), "status"); err == nil {
		t.Fatal("control channel still answers after stop")
	}
}

var reHiddenToken = regexp.MustCompile(`name="t" value="([^"]+)"`)

func TestOpenWritesSignInPage(t *testing.T) {
	d := startDevRun(t)
	noErr(t, d.b.openWith(d.l, false))
	calls := d.ft.got()
	if len(calls) != 1 {
		t.Fatalf("launch calls %q", calls)
	}
	fields := strings.Fields(calls[0])
	page := fields[len(fields)-1]
	if !strings.HasPrefix(page, d.l.loginDir()) || !strings.HasSuffix(page, ".html") {
		t.Fatalf("launched %q", calls[0])
	}
	filepermtest.AssertOwnerOnly(t, page, 0o600)
	raw := string(must(os.ReadFile(page))(t))
	m := reHiddenToken.FindStringSubmatch(raw)
	if m == nil || strings.Contains(calls[0], m[1]) || !strings.Contains(raw, `action="http://`+d.addr+loginPath+`"`) {
		t.Fatalf("bad sign-in page:\n%s", raw)
	}
	if r := d.login(t, m[1]); r.StatusCode != http.StatusOK {
		t.Fatalf("page token = %d", r.StatusCode)
	}
}

func TestOpenPrintWithHatch(t *testing.T) {
	d := startDevRun(t)
	d.b.cfg.InsecureTokenInURL = true
	var out strings.Builder
	d.b.cfg.Stdout = &out
	noErr(t, d.b.openWith(d.l, true))
	if !strings.HasPrefix(out.String(), "http://"+d.addr+loginPath+"?t=") || len(d.ft.got()) != 0 {
		t.Fatalf("out=%q calls=%q", out.String(), d.ft.got())
	}
}

func TestSignedInRequestIsLocalUser(t *testing.T) {
	keepOwnerExtractor(t)
	owner.SetExtractor(nil)
	d := startDevRun(t)
	stored := must(localapp.LoadOrMint(d.l.dir))(t)
	if r, body := d.get(t, "/whoami", "", d.signIn(t)); r.StatusCode != http.StatusOK || body != stored.GetID() {
		t.Fatalf("signed-in /whoami = %d %q", r.StatusCode, body)
	}
	if r, body := d.get(t, "/whoami", "", nil); r.StatusCode != http.StatusUnauthorized || strings.Contains(body, stored.GetID()) {
		t.Fatalf("anonymous /whoami = %d %q", r.StatusCode, body)
	}
}

func TestAppOwnerOverrideSkipsLocalUser(t *testing.T) {
	keepOwnerExtractor(t)
	owner.SetExtractor(nil)
	app := framework.NewApp(framework.WithOwnerExtractor(handler.GetUser))
	b := &Battery{gate: &gate{user: localapp.ForID("0123456789abcdef0123456789abcdef")}}
	noErr(t, b.Init(app))
	if b.gate.user != nil || app.AuthenticatorNoted() || owner.GetExtractor() != nil {
		t.Fatal("local identity installed despite app owner override")
	}
}

func TestAuthOwnedIdentityGetsNoLocalUser(t *testing.T) {
	keepOwnerExtractor(t)
	owner.SetExtractor(func(ctx context.Context) (any, bool) {
		u, ok := handler.GetUser(ctx)
		if !ok {
			return nil, false
		}
		return fmt.Sprintf("auth:%T", u), true
	})
	d := startDevRun(t)
	if r, body := d.get(t, "/whoami", "", d.signIn(t)); r.StatusCode != http.StatusOK || body != "anonymous" {
		t.Fatalf("signed-in /whoami = %d %q", r.StatusCode, body)
	}
}

func TestDevLoopAddrIsGatedDevRun(t *testing.T) {
	d := startRun(t, "--addr", "localhost:0")
	if !d.rt.Dev || d.rt.DataDir != d.l.dir {
		t.Fatalf("Runtime = %+v", d.rt)
	}
	_, port, _ := strings.Cut(d.addr, ":")
	if r, _ := d.get(t, "/", "localhost:"+port, nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unsigned GET / = %d", r.StatusCode)
	}
	if r, body := d.get(t, "/", "localhost:"+port, d.signIn(t)); r.StatusCode != http.StatusOK || body != "hello from svctest" {
		t.Fatalf("signed GET / = %d %q", r.StatusCode, body)
	}
}

func TestDevLoopAddrRefusesNonLoopback(t *testing.T) {
	b, _, _ := testBattery(t, runtime.GOOS, Config{})
	for _, addr := range []string{"0.0.0.0:8080", "192.168.1.5:8080", "[::]:8080", "example.com:80", "8080", "localhost:http", "localhost:70000"} {
		if b.Run(context.Background(), []string{"--addr", addr}, func(Runtime) (*framework.App, error) {
			t.Errorf("builder called for %s", addr)
			return nil, nil
		}) == nil {
			t.Errorf("--addr %s accepted", addr)
		}
	}
}

func TestStopExitsCleanWhenDrainFails(t *testing.T) {
	disableIsolationEnv(t)
	b, _, _ := testBattery(t, runtime.GOOS, Config{})
	done := make(chan error, 1)
	go func() {
		done <- b.Run(context.Background(), []string{"service", "run"}, func(rt Runtime) (*framework.App, error) {
			opts, err := rt.AppOptions()
			if err != nil {
				return nil, err
			}
			app := framework.NewApp(append(opts, framework.WithConfig(framework.AppConfig{Name: "svctest"}))...)
			app.OnStop(func() error { return errors.New("flush failed") })
			return app, nil
		})
	}()
	l := mustLayout(t, b, true)
	waitForStatus(t, l.socketPath(), done, 20*time.Second)
	must(callControl(l.socketPath(), "stop"))(t)
	noErr(t, waitChan(t, done, 15*time.Second, "control stop"))
}

func TestRunClosesTheAppDB(t *testing.T) {
	disableIsolationEnv(t)
	assertClosed := func(t *testing.T, db *sql.DB) {
		t.Helper()
		if db.Ping() == nil {
			t.Fatal("app.db still open after Run")
		}
	}
	t.Run("stopped", func(t *testing.T) {
		b, _, _ := testBattery(t, runtime.GOOS, Config{})
		opened, ready, done := make(chan *sql.DB, 1), make(chan struct{}), make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			done <- b.Run(ctx, []string{"service", "run"}, func(rt Runtime) (*framework.App, error) {
				opts, err := rt.AppOptions()
				if err != nil {
					return nil, err
				}
				app := framework.NewApp(append(opts, framework.WithConfig(framework.AppConfig{Name: "svctest"}))...)
				app.OnReady(func(string) { close(ready) })
				opened <- app.DB
				return app, nil
			})
		}()
		select {
		case <-ready:
		case err := <-done:
			t.Fatalf("exited before ready: %v", err)
		case <-time.After(20 * time.Second):
			t.Fatal("never became ready")
		}
		cancel()
		waitChan(t, done, 15*time.Second, "run stop")
		assertClosed(t, <-opened)
	})
	t.Run("build failed", func(t *testing.T) {
		b, _, _ := testBattery(t, runtime.GOOS, Config{})
		var db *sql.DB
		err := b.Run(context.Background(), []string{"service", "run"}, func(rt Runtime) (*framework.App, error) {
			opts, err := rt.AppOptions()
			if err != nil {
				return nil, err
			}
			db = framework.NewApp(opts...).DB
			return nil, errors.New("builder gave up")
		})
		if err == nil {
			t.Fatal("Run returned nil for failed build")
		}
		assertClosed(t, db)
	})
}

func TestDaemonExitsWhenServerStops(t *testing.T) {
	disableIsolationEnv(t)
	prev := stopTimeout
	stopTimeout = 3 * time.Second
	t.Cleanup(func() { stopTimeout = prev })
	b, _, _ := testBattery(t, runtime.GOOS, Config{})
	constructed, done := make(chan *framework.App, 1), make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		done <- b.Run(ctx, []string{"service", "run"}, func(rt Runtime) (*framework.App, error) {
			opts, err := rt.AppOptions()
			if err != nil {
				return nil, err
			}
			app := framework.NewApp(opts...)
			constructed <- app
			return app, nil
		})
	}()
	var app *framework.App
	select {
	case app = <-constructed:
	case err := <-done:
		t.Fatalf("ended before building: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("did not build")
	}
	t.Cleanup(func() {
		cancel()
		sd, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = app.Shutdown(sd)
		waitChan(t, done, 5*time.Second, "daemon goroutine exit")
	})
	waitForStatus(t, mustLayout(t, b, true).socketPath(), nil, 10*time.Second)
	sd, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()
	noErr(t, app.Shutdown(sd))
	err := waitChan(t, done, time.Second, "daemon exit after shutdown")
	done <- err
	if err == nil {
		t.Fatal("self-stopped server must fail daemon")
	}
}

func TestWaitReadyRidesStartupSilence(t *testing.T) {
	inst := layout{dir: shortTempDir(t)}
	s := &controlServer{ln: must(listenControl(inst.socketPath()))(t), log: slog.New(slog.DiscardHandler), handle: func(string) controlResponse { return controlResponse{OK: true, PID: 42} }}
	t.Cleanup(s.Close)
	go func() { time.Sleep(controlDeadline + time.Second); s.serve() }()
	if resp := must(New(Config{ID: "dev.gofastr.wait", Port: 1}).waitReady(inst))(t); resp.PID != 42 {
		t.Fatalf("waitReady = %+v", resp)
	}
}

func assertGateCode(t *testing.T, g *gate, r *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := serveGate(g, r)
	if rec.Code != want {
		t.Fatalf("%s %s (Host=%s) = %d, want %d", r.Method, r.URL, r.Host, rec.Code, want)
	}
	return rec
}

func reqWithCookie(method, host, path, body string, c *http.Cookie) *http.Request {
	r := request(method, host, path, body)
	if c != nil {
		r.AddCookie(c)
	}
	return r
}

func TestGateRefusesEverythingBeforePin(t *testing.T) {
	g := must(newGate("hello service open", "0123456789abcdef0123456789abcdef-secret", time.Hour, false))(t)
	for _, host := range []string{gateHost, "localhost:47811", ""} {
		assertGateCode(t, g, request(http.MethodGet, host, "/", ""), http.StatusForbidden)
	}
}

func TestGateRefusesRebindingHost(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	for _, host := range []string{"attacker.example:47811", "127.0.0.1:47812", "127.0.0.1", "0.0.0.0:47811", "[::1]:47811"} {
		assertGateCode(t, g, reqWithCookie(http.MethodGet, host, "/", "", c), http.StatusForbidden)
	}
}

func TestGateAcceptsLoopbackAndAllowHosts(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	for _, host := range []string{gateHost, "proxy.internal:8443"} {
		assertGateCode(t, g, reqWithCookie(http.MethodGet, host, "/", "", c), http.StatusOK)
	}
	r := reqWithCookie(http.MethodPost, "localhost:47811", "/", "x=1", c)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	assertGateCode(t, g, r, http.StatusOK)
}

func TestGateRedirectsLocalhostToLoopbackIP(t *testing.T) {
	g := newTestGate(t, false)
	for _, host := range []string{"localhost:47811", "LOCALHOST:47811"} {
		rec := assertGateCode(t, g, request(http.MethodGet, host, "/x?y=1", ""), http.StatusTemporaryRedirect)
		if rec.Header().Get("Location") != "http://127.0.0.1:47811/x?y=1" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: loc=%q cc=%q", host, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"))
		}
	}
	assertGateCode(t, g, request(http.MethodGet, "localhost:47812", "/", ""), http.StatusForbidden)
}

func TestGateNoSessionIs401NoStore(t *testing.T) {
	rec := assertGateCode(t, newTestGate(t, false), request(http.MethodGet, gateHost, "/__gofastr/sse", ""), http.StatusUnauthorized)
	if rec.Header().Get("Cache-Control") != "no-store" || !strings.Contains(rec.Body.String(), "hello service open") {
		t.Fatalf("cc=%q body=%q", rec.Header().Get("Cache-Control"), rec.Body.String())
	}
}

func TestGateRefusesCrossSiteUnsafeMethod(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	for _, tc := range []struct {
		site string
		want int
	}{{"cross-site", http.StatusForbidden}, {"same-origin", http.StatusOK}} {
		r := reqWithCookie(http.MethodPost, gateHost, "/api/things", "x=1", c)
		r.Header.Set("Sec-Fetch-Site", tc.site)
		assertGateCode(t, g, r, tc.want)
	}
}

func TestGateSessionCookieAttributes(t *testing.T) {
	c := signIn(t, newTestGate(t, false))
	if c.Name != "gofastr_service_47811" || !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Expires.IsZero() {
		t.Fatalf("bad cookie: %+v", c)
	}
}

func TestGateTokenIsSingleUse(t *testing.T) {
	g := newTestGate(t, false)
	body := "t=" + url.QueryEscape(must(g.mintToken())(t))
	assertGateCode(t, g, request(http.MethodPost, gateHost, loginPath, body), http.StatusOK)
	assertGateCode(t, g, request(http.MethodPost, gateHost, loginPath, body), http.StatusForbidden)
}

func TestGateWrongTokenBurnsNothing(t *testing.T) {
	g := newTestGate(t, false)
	tok := must(g.mintToken())(t)
	for _, bad := range []string{"", "nope", tok + "x", strings.ToUpper(tok)} {
		assertGateCode(t, g, request(http.MethodPost, gateHost, loginPath, "t="+url.QueryEscape(bad)+"&z=1"), http.StatusForbidden)
	}
	if !g.redeem(tok) {
		t.Fatal("wrong guess burned live token")
	}
}

func TestGateTokenExpires(t *testing.T) {
	g, now := newTestGate(t, false), time.Now()
	g.now = func() time.Time { return now }
	tok := must(g.mintToken())(t)
	now = now.Add(loginTokenTTL)
	if g.redeem(tok) {
		t.Fatal("token redeemed at expiry")
	}
}

func TestGateCapsPendingTokens(t *testing.T) {
	g, now := newTestGate(t, false), time.Now()
	g.now = func() time.Time { return now }
	for range maxPendingTokens {
		must(g.mintToken())(t)
	}
	if _, err := g.mintToken(); err == nil {
		t.Fatal("minted past cap")
	}
	now = now.Add(loginTokenTTL)
	must(g.mintToken())(t)
}

func TestGateLoginGETNeedsHatch(t *testing.T) {
	g := newTestGate(t, false)
	tok := must(g.mintToken())(t)
	assertGateCode(t, g, request(http.MethodGet, gateHost, loginPath+"?t="+url.QueryEscape(tok), ""), http.StatusMethodNotAllowed)
	if !g.redeem(tok) {
		t.Fatal("refused GET burned token")
	}
	g = newTestGate(t, true)
	assertGateCode(t, g, request(http.MethodGet, gateHost, loginPath+"?t="+url.QueryEscape(must(g.mintToken())(t)), ""), http.StatusOK)
}

func TestGateLoginBodyIsBounded(t *testing.T) {
	assertGateCode(t, newTestGate(t, false), request(http.MethodPost, gateHost, loginPath, "t="+strings.Repeat("a", maxLoginBody+1)), http.StatusBadRequest)
}

func TestGateLoginStillChecksHost(t *testing.T) {
	g := newTestGate(t, false)
	assertGateCode(t, g, request(http.MethodPost, "attacker.example:47811", loginPath, "t="+url.QueryEscape(must(g.mintToken())(t))), http.StatusForbidden)
}

func TestGateRefusesForgedSessions(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	other := must(newGate("hello service open", "another-secret-another-secret-another", time.Hour, false))(t)
	other.pin(gatePort, nil)
	foreign, _, err := other.mintSession()
	noErr(t, err)
	parts := strings.Split(c.Value, ".")
	for _, v := range []string{
		foreign, parts[0] + ".9999999999." + parts[2] + "." + parts[3],
		strings.Join(parts[:3], "."), "v2" + c.Value[2:],
		c.Value[:len(c.Value)-1] + string(rune(c.Value[len(c.Value)-1]^1)), "",
	} {
		assertGateCode(t, g, reqWithCookie(http.MethodGet, gateHost, "/", "", &http.Cookie{Name: c.Name, Value: v}), http.StatusUnauthorized)
	}
}

func TestGateSessionExpires(t *testing.T) {
	g, now := newTestGate(t, false), time.Now()
	g.now = func() time.Time { return now }
	c := signIn(t, g)
	now = now.Add(time.Hour + time.Second)
	assertGateCode(t, g, reqWithCookie(http.MethodGet, gateHost, "/", "", c), http.StatusUnauthorized)
}

func TestGateCookieIsPortScoped(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	assertGateCode(t, g, reqWithCookie(http.MethodGet, gateHost, "/", "", &http.Cookie{Name: "gofastr_service_47812", Value: c.Value}), http.StatusUnauthorized)
}

func TestGateStaleDuplicateCookieDoesNotLogOut(t *testing.T) {
	g := newTestGate(t, false)
	c := signIn(t, g)
	r := reqWithCookie(http.MethodGet, gateHost, "/", "", &http.Cookie{Name: c.Name, Value: "v1.1.stale.sig"})
	r.AddCookie(c)
	assertGateCode(t, g, r, http.StatusOK)
}

func TestGateRefusalsEchoNoSecret(t *testing.T) {
	const secret = "SECRETVALUE0123456789"
	g := newTestGate(t, false)
	cookie := &http.Cookie{Name: g.cookieName(), Value: "v1.9999999999." + secret + ".sig"}
	r4 := reqWithCookie(http.MethodPost, gateHost, "/", "x=1", cookie)
	r4.Header.Set("Origin", "https://attacker.example")
	for _, r := range []*http.Request{
		request(http.MethodPost, gateHost, loginPath, "t="+secret),
		request(http.MethodGet, gateHost, loginPath+"?t="+secret, ""),
		request(http.MethodPost, gateHost, loginPath, "t="+secret+strings.Repeat("a", maxLoginBody)),
		reqWithCookie(http.MethodGet, gateHost, "/", "", cookie),
		r4,
	} {
		if rec := serveGate(g, r); rec.Code < 400 || strings.Contains(rec.Body.String(), secret) || strings.Contains(fmt.Sprint(rec.Header()), secret) {
			t.Errorf("%s %s: code=%d leaked secret", r.Method, r.URL, rec.Code)
		}
	}
}

func TestGateLoginAcceptsFilePageAndAnswersWithAPage(t *testing.T) {
	g := newTestGate(t, false)
	r := request(http.MethodPost, gateHost, loginPath, "t="+url.QueryEscape(must(g.mintToken())(t)))
	r.Header.Set("Origin", "null")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	rec := assertGateCode(t, g, r, http.StatusOK)
	if rec.Header().Get("Location") != "" || len(rec.Result().Cookies()) != 1 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("loc=%q cookies=%d ct=%q", rec.Header().Get("Location"), len(rec.Result().Cookies()), rec.Header().Get("Content-Type"))
	}
}

func localeGateApp(t *testing.T, open []string) string {
	t.Helper()
	cat := i18n.NewMapCatalog()
	cat.Set("pl", pageSignIn.Key(), i18n.Message{Text: "Zaloguj się"})
	app := framework.NewApp(framework.WithI18n(i18n.NewTranslator(cat, "en")), framework.WithLocalePrefixes())
	g := newTestGate(t, false)
	g.open = open
	app.WrapServer(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if to, ok := map[string]string{"/alias-pl": "/pl/gated", "/alias-api": "/pl/api/things", "/alias-en": "/en/api/things"}[r.URL.Path]; ok {
				r.URL.Path = to
			}
			next.ServeHTTP(w, r)
		})
	})
	app.WrapServer(g.wrap)
	text := func(s string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, s) }
	}
	app.Router().Get("/gated", text("gated"))
	app.Router().Get("/__gofastr/private", text("private"))
	app.Router().Get("/api/things", text("open"))
	ready := make(chan string, 1)
	app.OnReady(func(addr string) {
		if _, p, err := net.SplitHostPort(addr); err == nil {
			if port, err := strconv.Atoi(p); err == nil {
				g.pin(port, nil)
			}
		}
		select {
		case ready <- addr:
		default:
		}
	})
	go func() { _ = app.Start("127.0.0.1:0") }()
	addr := <-ready
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = app.Shutdown(ctx)
	})
	return addr
}

func TestGateJudgesThePathTheRouterRoutes(t *testing.T) {
	addr := localeGateApp(t, []string{"/api", "/pl"})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		path string
		want int
	}{
		{"/api/things", http.StatusOK}, {"/pl/api/things", http.StatusOK}, {"/pl/gated", http.StatusUnauthorized},
		{"/pl", http.StatusUnauthorized}, {"/pl/__gofastr/private", http.StatusUnauthorized}, {"/en/api/things", http.StatusUnauthorized},
		{"/alias-pl", http.StatusUnauthorized}, {"/alias-api", http.StatusOK}, {"/alias-en", http.StatusUnauthorized},
	} {
		resp := must(client.Get("http://" + addr + c.path))(t)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != c.want {
			t.Errorf("GET %s = %d %q, want %d", c.path, resp.StatusCode, body, c.want)
		}
	}
}

func newOpenGate(t *testing.T) *gate {
	t.Helper()
	g := newTestGate(t, false)
	g.open, g.user = []string{"/api"}, localapp.ForID("local-user")
	return g
}

var whoApp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	if u, ok := handler.GetUser(r.Context()); ok {
		if lu, ok := u.(*localapp.User); ok {
			_, _ = w.Write([]byte(lu.GetID()))
			return
		}
	}
	_, _ = w.Write([]byte("anonymous"))
})

func serveWho(g *gate, r *http.Request) (int, string) {
	rec := httptest.NewRecorder()
	g.wrap(whoApp).ServeHTTP(rec, r)
	return rec.Code, rec.Body.String()
}

func TestOpenPrefixPassesWithoutSessionAsAnonymous(t *testing.T) {
	g := newOpenGate(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if code, body := serveWho(g, request(method, gateHost, "/api/things", "")); code != http.StatusOK || body != "anonymous" {
			t.Errorf("%s /api/things = %d %q", method, code, body)
		}
	}
}

func TestOpenPrefixLeavesEverythingElseGated(t *testing.T) {
	g := newOpenGate(t)
	for _, p := range []string{"/", "/admin", "/apix", "/api/../admin", "/api//x", "/api%2F..%2Fadmin", "/__gofastr/sse"} {
		if code, _ := serveWho(g, request(http.MethodGet, gateHost, p, "")); code != http.StatusUnauthorized {
			t.Errorf("GET %s = %d, want 401", p, code)
		}
	}
}

func TestOpenPrefixKeepsHostPin(t *testing.T) {
	g := newOpenGate(t)
	if code, _ := serveWho(g, request(http.MethodGet, "attacker.example:47811", "/api/things", "")); code != http.StatusForbidden {
		t.Fatalf("rebinding Host = %d", code)
	}
	if code, _ := serveWho(g, request(http.MethodGet, "proxy.internal:8443", "/api/things", "")); code != http.StatusOK {
		t.Fatalf("AllowHosts Host = %d", code)
	}
}

func TestOpenPrefixKeepsCrossSiteRefusal(t *testing.T) {
	r := request(http.MethodPost, gateHost, "/api/things", "x=1")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := serveWho(newOpenGate(t), r); code != http.StatusForbidden {
		t.Fatalf("cross-site POST = %d", code)
	}
}

func TestOpenPrefixLetsPreflightedCrossOriginWritesThrough(t *testing.T) {
	g := newOpenGate(t)
	r := request(http.MethodPost, gateHost, "/api/things", "")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := serveWho(g, r); code != http.StatusOK {
		t.Fatalf("cross-site JSON POST open = %d", code)
	}
	pre := request(http.MethodOptions, gateHost, "/api/things", "")
	pre.Header.Set("Sec-Fetch-Site", "cross-site")
	pre.Header.Set("Origin", "https://spa.example")
	pre.Header.Set("Access-Control-Request-Method", "POST")
	if code, _ := serveWho(g, pre); code != http.StatusOK {
		t.Fatalf("CORS preflight open = %d", code)
	}
	r = reqWithCookie(http.MethodPost, gateHost, "/admin", "", signIn(t, g))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if code, _ := serveWho(g, r); code != http.StatusForbidden {
		t.Fatalf("cross-site JSON POST gated = %d", code)
	}
}

func TestOpenPrefixAnswerIsNoStore(t *testing.T) {
	rec := httptest.NewRecorder()
	newOpenGate(t).wrap(whoApp).ServeHTTP(rec, request(http.MethodGet, gateHost, "/api/things", ""))
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
}

func TestOpenPrefixSignedInStaysSignedIn(t *testing.T) {
	g := newOpenGate(t)
	if code, body := serveWho(g, reqWithCookie(http.MethodGet, gateHost, "/api/things", "", signIn(t, g))); code != http.StatusOK || body != "local-user" {
		t.Fatalf("signed-in open = %d %q", code, body)
	}
}

func TestOpenPrefixSkipsLoopbackRedirect(t *testing.T) {
	g := newOpenGate(t)
	if code, _ := serveWho(g, request(http.MethodGet, "localhost:47811", "/api/things", "")); code != http.StatusOK {
		t.Fatalf("localhost open = %d", code)
	}
	if code, _ := serveWho(g, request(http.MethodGet, "localhost:47811", "/admin", "")); code != http.StatusTemporaryRedirect {
		t.Fatalf("localhost gated = %d", code)
	}
}

func TestBindAddressHosts(t *testing.T) {
	b := &Battery{cfg: Config{BindAddress: "192.168.1.20", AllowHosts: []string{"host.docker.internal:47811"}}}
	got := b.extraHosts(47811)
	slices.Sort(got)
	if !slices.Equal(got, []string{"192.168.1.20:47811", "host.docker.internal:47811"}) ||
		!slices.Equal((&Battery{cfg: Config{BindAddress: "::1"}}).extraHosts(47811), []string{"[::1]:47811"}) ||
		!slices.Equal((&Battery{cfg: Config{BindAddress: "::"}}).extraHosts(47811), []string{"[::1]:47811"}) {
		t.Fatal("extraHosts mismatch")
	}
	wild := &Battery{cfg: Config{BindAddress: "0.0.0.0"}}
	if len(wild.extraHosts(1)) != 0 || !wild.boundHostOK("0.0.0.0") || !wild.boundHostOK("::") || !b.boundHostOK("192.168.1.20") || b.boundHostOK("127.0.0.1") || (&Battery{}).boundHostOK("0.0.0.0") {
		t.Fatal("boundHostOK / wildcard mismatch")
	}
	for in, want := range map[string]string{
		"0.0.0.0:47811": "127.0.0.1:47811", "[::]:47811": "[::1]:47811", "192.168.1.20:47811": "192.168.1.20:47811",
	} {
		if got := browserAddr(in); got != want {
			t.Errorf("browserAddr(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewCopiesOpenPrefixes(t *testing.T) {
	prefixes, hosts := []string{"/api"}, []string{"proxy.internal:8443"}
	b := New(Config{ID: "dev.gofastr.hello", Port: 47811, OpenPrefixes: prefixes, AllowHosts: hosts})
	noErr(t, b.err)
	prefixes[0], hosts[0] = "/", "attacker.example:80"
	if b.cfg.OpenPrefixes[0] != "/api" || b.cfg.AllowHosts[0] != "proxy.internal:8443" {
		t.Fatalf("aliased slices: %v %v", b.cfg.OpenPrefixes, b.cfg.AllowHosts)
	}
}

func pagesCtx(tag string) context.Context {
	cat := i18n.NewMapCatalog()
	for k, v := range map[string]string{
		"service.signing_in": "جارٍ تسجيل الدخول", "service.sign_in": "تسجيل الدخول",
		"service.signed_in": "تم تسجيل الدخول.", "service.continue": "متابعة",
	} {
		cat.Set("ar", k, i18n.Message{Text: v})
	}
	return i18n.WithContext(i18n.WithTranslator(context.Background(), i18n.NewTranslator(cat, "en")), i18n.Locale{Tag: tag})
}

func TestSignInPageSpeaksLocale(t *testing.T) {
	page := signInPage(pagesCtx("ar"), "http://127.0.0.1:1/__login", "tok")
	for _, want := range []string{`<html lang="ar" dir="rtl">`, "<title>جارٍ تسجيل الدخول</title>", `<button type="submit">تسجيل الدخول</button>`} {
		if !strings.Contains(page, want) {
			t.Errorf("sign-in page lacks %q", want)
		}
	}
}

func TestSignedInPageSpeaksLocale(t *testing.T) {
	page := signedInPage(pagesCtx("ar"))
	for _, want := range []string{`<html lang="ar" dir="rtl">`, `<p>تم تسجيل الدخول. <a href="/">متابعة</a></p>`} {
		if !strings.Contains(page, want) {
			t.Errorf("signed-in page lacks %q", want)
		}
	}
	if en := signedInPage(context.Background()); !strings.Contains(en, `<html lang="en" dir="ltr">`) || !strings.Contains(en, "Signed in.") {
		t.Errorf("English page:\n%s", en)
	}
}

func TestOpenPageUsesEnvLocale(t *testing.T) {
	t.Setenv("LANGUAGE", "")
	t.Setenv("LC_ALL", "ar_EG.UTF-8")
	cat := i18n.NewMapCatalog()
	cat.Set("ar", "service.sign_in", i18n.Message{Text: "تسجيل الدخول"})
	prev := i18n.Default()
	i18n.SetDefault(i18n.NewTranslator(cat, "en"))
	defer i18n.SetDefault(prev)
	if page := signInPage(openCtx(), "http://127.0.0.1:1/__login", "tok"); !strings.Contains(page, `<html lang="ar" dir="rtl">`) || !strings.Contains(page, "تسجيل الدخول</button>") {
		t.Fatalf("open page ignored LC_ALL:\n%s", page)
	}
}

func bridge(t *testing.T, d *devRun) (io.WriteCloser, *bufio.Scanner, <-chan error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- d.b.mcpBridge(true, "", inR, outW); outW.Close() }()
	t.Cleanup(func() { inW.Close() })
	return inW, bufio.NewScanner(outR), done
}

func readLine(t *testing.T, sc *bufio.Scanner) string {
	t.Helper()
	got := make(chan bool, 1)
	go func() { got <- sc.Scan() }()
	if !waitChan(t, got, 10*time.Second, "bridge line") {
		t.Fatalf("bridge closed stdout: %v", sc.Err())
	}
	return sc.Text()
}

func TestMCPBridgeRunsAsLocalUser(t *testing.T) {
	keepOwnerExtractor(t)
	d := startDevRun(t)
	stored := must(localapp.LoadOrMint(d.l.dir))(t)
	in, out, done := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`+"\n")
	if line := readLine(t, out); !strings.Contains(line, `"id":1`) || !strings.Contains(line, `"serverInfo"`) {
		t.Fatalf("initialize = %s", line)
	}
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n"+`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"whoami"}}`+"\n")
	if line := readLine(t, out); !strings.Contains(line, `"id":2`) || !strings.Contains(line, stored.GetID()) {
		t.Fatalf("whoami = %s, want %q", line, stored.GetID())
	}
	in.Close()
	noErr(t, waitChan(t, done, 10*time.Second, "bridge exit"))
}

func TestMCPSessionEndsOnStop(t *testing.T) {
	d := startDevRun(t)
	in, out, done := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	readLine(t, out)
	must(callControl(d.l.socketPath(), "stop"))(t)
	waitChan(t, d.done, 15*time.Second, "daemon stop")
	waitChan(t, done, 5*time.Second, "bridge exit")
	d.done <- nil
}

func TestMCPBridgeNotRunning(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	if err := b.mcpBridge(true, "", strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "service run") {
		t.Fatalf("err = %v", err)
	}
	if err := b.mcpBridge(false, "relative/dir", strings.NewReader(""), io.Discard); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("relative --state-dir = %v", err)
	}
}

func TestMCPSessionEndsBeforeDrain(t *testing.T) {
	d := startDevRun(t)
	in, _, done := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hold"}}`+"\n")
	waitChan(t, d.holding, 10*time.Second, "hold start")
	must(callControl(d.l.socketPath(), "stop"))(t)
	if waitChan(t, d.held, 15*time.Second, "hold cancel") {
		t.Fatal("App drained before tool call cancelled")
	}
	waitChan(t, d.done, 15*time.Second, "daemon stop")
	waitChan(t, done, 5*time.Second, "bridge exit")
	d.done <- nil
}

func TestStopBudgetWithStuckTool(t *testing.T) {
	prevStop, prevMCP := stopTimeout, mcpStopWait
	stopTimeout, mcpStopWait = 800*time.Millisecond, 100*time.Millisecond
	t.Cleanup(func() { stopTimeout, mcpStopWait = prevStop, prevMCP })
	d := startDevRun(t)
	in, _, _ := bridge(t, d)
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"stuck"}}`+"\n")
	waitChan(t, d.stuck, 10*time.Second, "stuck start")
	start := time.Now()
	must(callControl(d.l.socketPath(), "stop"))(t)
	waitChan(t, d.done, 15*time.Second, "daemon stop")
	if took := time.Since(start); took > stopTimeout+400*time.Millisecond {
		t.Fatalf("stop took %s with %s budget", took, stopTimeout)
	}
	d.done <- nil
}

func TestCloseBoundsAStuckSession(t *testing.T) {
	const bound = 300 * time.Millisecond
	prev := closeWait
	closeWait = bound
	t.Cleanup(func() { closeWait = prev })
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	stuckServer := func() *controlServer {
		ln := must(listenControl(filepath.Join(shortTempDir(t), "c.sock")))(t)
		cs := &controlServer{ln: ln, handle: echoOp, log: slog.New(slog.DiscardHandler), mcp: func(context.Context, io.Reader, io.Writer) { <-stuck }}
		go cs.serve()
		c, _, _, err := openControl(ln.Addr().String(), "mcp")
		noErr(t, err)
		t.Cleanup(func() { c.Close() })
		return cs
	}
	within := func(name string, f func()) {
		start := time.Now()
		f()
		if d := time.Since(start); d > bound+bound/2 {
			t.Fatalf("%s took %s with %s bound", name, d, bound)
		}
	}
	within("Close", stuckServer().Close)
	cs := stuckServer()
	within("endMCP then closeUntil", func() {
		deadline := time.Now().Add(bound)
		cs.endMCP(deadline)
		cs.closeUntil(deadline)
	})
}

func TestControlMCPRefusals(t *testing.T) {
	if _, _, _, err := openControl(startControl(t, echoOp), "mcp"); err == nil || !strings.Contains(err.Error(), "serves no MCP") {
		t.Fatalf("err = %v", err)
	}
	release := make(chan struct{})
	defer close(release)
	path := startControlServer(t, &controlServer{handle: echoOp, mcp: func(context.Context, io.Reader, io.Writer) { <-release }})
	var open []net.Conn
	defer func() {
		for _, c := range open {
			c.Close()
		}
	}()
	for range maxMCPSessions {
		c, _, _, err := openControl(path, "mcp")
		noErr(t, err)
		open = append(open, c)
	}
	if _, _, _, err := openControl(path, "mcp"); err == nil || !strings.Contains(err.Error(), "too many MCP sessions") {
		t.Fatalf("session %d: err = %v", maxMCPSessions+1, err)
	}
}

func TestDaemonRecordsMCPCommand(t *testing.T) {
	t.Setenv(localrun.EnvDir, t.TempDir())
	d := startDevRun(t)
	recs := must(localrun.List())(t)
	if len(recs) != 1 {
		t.Fatalf("records = %+v", recs)
	}
	if r := recs[0]; r.Service != d.b.cfg.ID || !r.Dev || len(r.MCPCommand) != 6 ||
		!slices.Equal(r.MCPCommand[1:], []string{"service", "mcp", "--dev", "--state-dir", d.l.dir}) || r.URL != "http://"+d.addr {
		t.Fatalf("record = %+v", r)
	}
}

func TestRecordedMCPCommandFindsItsDaemon(t *testing.T) {
	d := startDevRun(t)
	argv := Runtime{DataDir: d.l.dir, Dev: true}.MCPCommand()
	t.Setenv(dataDirEnv, "relative")
	if _, err := d.b.layoutFor(true); err == nil {
		t.Fatal("layout still resolves")
	}
	var out strings.Builder
	d.b.cfg.Stdin, d.b.cfg.Stdout = strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n"), &out
	noErr(t, d.b.dispatch(context.Background(), argv[2:], nil))
	if !strings.Contains(out.String(), `"id":1`) {
		t.Fatalf("reply = %q", out.String())
	}
}

var realHome = os.Getenv("HOME")

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

type fakeTools struct {
	mu    sync.Mutex
	calls []string
	fail  map[string]error
	out   map[string][]byte
	hook  map[string]func()
}

func matchPrefix[T any](m map[string]T, line string) (T, bool) {
	var zero T
	for prefix, v := range m {
		if strings.HasPrefix(line, prefix) {
			return v, true
		}
	}
	return zero, false
}

func (f *fakeTools) output(name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	f.mu.Lock()
	f.calls = append(f.calls, line)
	hook, _ := matchPrefix(f.hook, line)
	out, _ := matchPrefix(f.out, line)
	err, failed := matchPrefix(f.fail, line)
	f.mu.Unlock()
	if failed {
		return []byte("refused\x1b[31m"), err
	}
	if hook != nil {
		hook()
	}
	return out, nil
}

func (f *fakeTools) stream(_ io.Writer, name string, args ...string) error {
	_, err := f.output(name, args...)
	return err
}

func (f *fakeTools) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func shortTempDir(t *testing.T) string {
	t.Helper()
	base := ""
	if len(os.TempDir()) > 40 && filepath.Separator == '/' {
		base = "/tmp"
	}
	dir := must(os.MkdirTemp(base, "svc"))(t)
	t.Cleanup(func() { removeStateDir(t, dir) })
	if r, err := filepath.EvalSymlinks(dir); err == nil {
		dir = r
	}
	return dir
}

func removeStateDir(t *testing.T, dir string) {
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		err := os.RemoveAll(dir)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Errorf("state dir left behind: %v", err)
			return
		}
	}
}

func setHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	return home
}

func withLaunchdUID(t *testing.T) {
	t.Helper()
	prev := currentUID
	currentUID = func() int { return 501 }
	t.Cleanup(func() { currentUID = prev })
}

func disableIsolationEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GOFASTR_ISOLATION", "off")
	t.Setenv("GOFASTR_ROLE", "")
	t.Setenv("GOFASTR_SETUP", "")
}

func testBattery(t *testing.T, goos string, cfg Config) (*Battery, *fakeTools, *bytes.Buffer) {
	t.Helper()
	t.Setenv(dataDirEnv, shortTempDir(t))
	if os.Getenv("HOME") == realHome {
		setHome(t)
	}
	prevOS, prevEUID, prevAcct, prevIso := currentOS, geteuid, currentAccount, devIsolationID
	currentOS, geteuid = goos, func() int { return 1000 }
	currentAccount = func() (string, string, error) { return `PC\tester`, "S-1-5-21-7", nil }
	devIsolationID = func() string { return "" }
	t.Cleanup(func() { currentOS, geteuid, currentAccount, devIsolationID = prevOS, prevEUID, prevAcct, prevIso })
	if cfg.ID == "" {
		cfg.ID = "dev.gofastr.svctest"
	}
	if cfg.Port == 0 {
		cfg.Port = 47811
	}
	var out bytes.Buffer
	cfg.Stdout, cfg.Stderr = &out, &out
	b := New(cfg)
	noErr(t, b.err)
	ft := &fakeTools{fail: map[string]error{}, out: map[string][]byte{}, hook: map[string]func(){}}
	b.tool = ft
	return b, ft, &out
}

func mustLayout(t *testing.T, b *Battery, dev bool) layout {
	t.Helper()
	return must(b.layoutFor(dev))(t)
}

func mustEnsureLayout(t *testing.T, b *Battery, dev bool) layout {
	t.Helper()
	l := mustLayout(t, b, dev)
	noErr(t, l.ensure())
	return l
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	noErr(t, os.WriteFile(path, data, 0o600))
}

func assertArgv(t *testing.T, got, want []string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv\n got %q\nwant %q", got, want)
	}
}

func waitForStatus(t *testing.T, sock string, done <-chan error, timeout time.Duration) controlResponse {
	t.Helper()
	for deadline := time.Now().Add(timeout); ; time.Sleep(25 * time.Millisecond) {
		resp, err := callControl(sock, "status")
		if err == nil {
			return resp
		}
		if done != nil {
			select {
			case exitErr := <-done:
				t.Fatalf("run exited before ready: %v", exitErr)
			default:
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("control channel never answered status: %v", err)
		}
	}
}

func waitUntil(t *testing.T, timeout, interval time.Duration, desc string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(timeout); !cond(); time.Sleep(interval) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func waitChan[T any](t *testing.T, ch <-chan T, timeout time.Duration, desc string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for %s", desc)
		var zero T
		return zero
	}
}

func startControl(t *testing.T, handle func(string) controlResponse) string {
	t.Helper()
	return startControlServer(t, &controlServer{handle: handle})
}

func startControlServer(t *testing.T, s *controlServer) string {
	t.Helper()
	path := filepath.Join(shortTempDir(t), "c.sock")
	s.ln, s.log = must(listenControl(path))(t), slog.New(slog.DiscardHandler)
	go s.serve()
	t.Cleanup(s.Close)
	return path
}

func rawControl(t *testing.T, path, payload string) string {
	t.Helper()
	c := must(net.Dial("unix", path))(t)
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, err := io.WriteString(c, payload)
	noErr(t, err)
	line, _ := bufio.NewReader(c).ReadString('\n')
	return line
}

func echoOp(op string) controlResponse {
	switch op {
	case "status":
		return controlResponse{OK: true, PID: 42}
	case "boom":
		panic("handler bug")
	}
	return controlResponse{Error: "unknown op"}
}

type devRun struct {
	b                               *Battery
	ft                              *fakeTools
	l                               layout
	rt                              Runtime
	addr                            string
	done                            chan error
	holding, appStopped, stuck, rel chan struct{}
	held                            chan bool
}

func startDevRun(t *testing.T) *devRun { t.Helper(); return startRun(t, "service", "run") }

func (d *devRun) registerTools(app *framework.App) error {
	if err := app.MCP.RegisterTool("whoami", "the caller's user id", nil, func(ctx context.Context, _ map[string]any) (any, error) {
		if u, ok := handler.GetUser(ctx); ok {
			if id, ok := u.(interface{ GetID() string }); ok {
				return id.GetID(), nil
			}
		}
		return "anonymous", nil
	}); err != nil {
		return err
	}
	if err := app.MCP.RegisterTool("hold", "block until cancelled", nil, func(ctx context.Context, _ map[string]any) (any, error) {
		d.holding <- struct{}{}
		<-ctx.Done()
		select {
		case <-d.appStopped:
			d.held <- true
		case <-time.After(500 * time.Millisecond):
			d.held <- false
		}
		return nil, ctx.Err()
	}); err != nil {
		return err
	}
	return app.MCP.RegisterTool("stuck", "ignore cancellation", nil, func(context.Context, map[string]any) (any, error) {
		d.stuck <- struct{}{}
		<-d.rel
		return nil, nil
	})
}

func (d *devRun) buildApp(rt Runtime) (*framework.App, error) {
	opts, err := rt.AppOptions()
	if err != nil {
		return nil, err
	}
	app := framework.NewApp(append(opts, framework.WithConfig(framework.AppConfig{Name: "svctest"}))...)
	app.Router().Get("/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "hello from svctest") }))
	app.Router().Get("/whoami", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := owner.Get(r.Context()); ok {
			_, _ = fmt.Fprint(w, id)
			return
		}
		_, _ = io.WriteString(w, "anonymous")
	}))
	app.OnStop(func() error { close(d.appStopped); return nil })
	if err := d.registerTools(app); err != nil {
		return nil, err
	}
	return app, nil
}

func startRun(t *testing.T, args ...string) *devRun {
	t.Helper()
	disableIsolationEnv(t)
	b, ft, _ := testBattery(t, runtime.GOOS, Config{})
	d := &devRun{
		b: b, ft: ft, done: make(chan error, 1),
		holding: make(chan struct{}, 1), held: make(chan bool, 1), appStopped: make(chan struct{}),
		stuck: make(chan struct{}, 1), rel: make(chan struct{}),
	}
	t.Cleanup(func() { close(d.rel) })
	built, ctx := make(chan Runtime, 1), context.Background()
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		d.done <- b.Run(ctx, args, func(rt Runtime) (*framework.App, error) { built <- rt; return d.buildApp(rt) })
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-d.done:
		case <-time.After(15 * time.Second):
			t.Error("dev run did not stop")
		}
	})
	d.l = mustLayout(t, b, true)
	d.addr = waitForStatus(t, d.l.socketPath(), d.done, 20*time.Second).Addr
	d.rt = <-built
	return d
}

func (d *devRun) get(t *testing.T, path, host string, cookie *http.Cookie) (*http.Response, string) {
	t.Helper()
	req := must(http.NewRequest(http.MethodGet, "http://"+d.addr+path, nil))(t)
	if host != "" {
		req.Host = host
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	resp := must(http.DefaultClient.Do(req))(t)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, string(body)
}

func (d *devRun) login(t *testing.T, tok string) *http.Response {
	t.Helper()
	resp := must(http.PostForm("http://"+d.addr+loginPath, url.Values{"t": {tok}}))(t)
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp
}

func (d *devRun) signIn(t *testing.T) *http.Cookie {
	t.Helper()
	tok := must(callControl(d.l.socketPath(), "token"))(t)
	resp := d.login(t, tok.Token)
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) != 1 {
		t.Fatalf("login answered %d with %d cookies", resp.StatusCode, len(resp.Cookies()))
	}
	return resp.Cookies()[0]
}

func keepOwnerExtractor(t *testing.T) {
	t.Helper()
	prev := owner.GetExtractor()
	t.Cleanup(func() { owner.SetExtractor(prev) })
}

const gatePort = 47811

var gateHost = "127.0.0.1:47811"

func newTestGate(t *testing.T, allowGET bool) *gate {
	t.Helper()
	g := must(newGate("hello service open", "0123456789abcdef0123456789abcdef-secret", time.Hour, allowGET))(t)
	g.pin(gatePort, []string{"proxy.internal:8443"})
	return g
}

var okApp = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("app")) })

func serveGate(g *gate, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	g.wrap(okApp).ServeHTTP(rec, r)
	return rec
}

func request(method, host, path, body string) *http.Request {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		r = httptest.NewRequest(method, "http://"+host+path, nil)
	}
	r.Host = host
	return r
}

func signIn(t *testing.T, g *gate) *http.Cookie {
	t.Helper()
	tok := must(g.mintToken())(t)
	rec := serveGate(g, request(http.MethodPost, gateHost, loginPath, "t="+url.QueryEscape(tok)))
	if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("login = %d, %d cookies: %s", rec.Code, len(rec.Result().Cookies()), rec.Body)
	}
	return rec.Result().Cookies()[0]
}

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

func TestSystemdWithoutAUserSessionSaysToLogIn(t *testing.T) {
	setHome(t)
	bootedSystemd(t, true)
	for said, want := range map[string]bool{"Failed to connect to bus: No medium found": true, "Unit not found": false} {
		b, _, _ := testBattery(t, "linux", Config{})
		b.tool = refusingTool{said}
		err := (systemdUser{}).install(b, "/opt/hello", 47811)
		if err == nil || !strings.Contains(err.Error(), said) || strings.Contains(err.Error(), "log in as the user") != want {
			t.Errorf("%q: err = %v, want the advice to log in: %v", said, err, want)
		}
	}
}

type refusingTool struct{ said string }

func (r refusingTool) output(string, ...string) ([]byte, error) {
	return []byte(r.said), errors.New("exit status 1")
}
func (r refusingTool) stream(io.Writer, string, ...string) error { return errors.New("exit status 1") }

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

func TestUnsupportedManagerRefusesEveryVerb(t *testing.T) {
	b, ft, _ := testBattery(t, "plan9", Config{})
	for verb, err := range map[string]error{
		"uninstall": b.mgr.uninstall(b), "start": b.mgr.start(b), "stop": b.mgr.stop(b), "restart": b.mgr.restart(b), "logs": b.mgr.logs(b, 1, false),
	} {
		if err == nil || !strings.Contains(err.Error(), "not supported on plan9") {
			t.Errorf("%s = %v", verb, err)
		}
	}
	if ok, err := b.mgr.installed(b); ok || err != nil || len(ft.got()) != 0 {
		t.Fatalf("installed=%v err=%v argv=%q", ok, err, ft.got())
	}
}

func TestEveryVerbRefusesAnUnknownFlag(t *testing.T) {
	b, ft, out := testBattery(t, "darwin", Config{})
	build := func(Runtime) (*framework.App, error) { t.Error("the app was built"); return nil, nil }
	cmds := [][]string{{"--addr=127.0.0.1:0", "--bogus"}}
	for _, verb := range []string{"install", "uninstall", "start", "logs", "open", "mcp", "run", "daemon", "rotate-secret"} {
		cmds = append(cmds, []string{"service", verb, "--bogus"})
	}
	for _, args := range cmds {
		if err := b.Run(t.Context(), args, build); err == nil || !strings.Contains(err.Error(), "flag provided but not defined: -bogus") || len(ft.got()) != 0 {
			t.Errorf("%q: err=%v argv=%q", args, err, ft.got())
		}
	}
	if fileExists(mustLayout(t, b, false).dir) || fileExists(mustLayout(t, b, true).dir) {
		t.Fatal("a refused command created a state directory")
	}
	out.Reset()
	noErr(t, b.Run(t.Context(), []string{"service", "help"}, build))
	if !strings.HasPrefix(out.String(), "usage: svctest ") || !strings.Contains(out.String(), "with the OS service manager (launchd)") {
		t.Fatalf("help printed %q", out.String())
	}
}

func TestRunRefusesAnUnusableApp(t *testing.T) {
	disableIsolationEnv(t)
	foreign := New(Config{ID: "dev.gofastr.other", Port: 47812})
	for want, build := range map[string]Builder{
		"returned a nil *framework.App": func(Runtime) (*framework.App, error) { return nil, nil },
		"different service battery": func(rt Runtime) (*framework.App, error) {
			opts, err := rt.AppOptions()
			if err != nil {
				return nil, err
			}
			app := framework.NewApp(opts...)
			app.RegisterBattery(foreign)
			return app, nil
		},
	} {
		b, _, _ := testBattery(t, runtime.GOOS, Config{})
		if err := b.Run(t.Context(), []string{"service", "run"}, build); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Run = %v, want %q", err, want)
		}
		if _, err := callControl(mustLayout(t, b, true).socketPath(), "status"); !errors.Is(err, errNotRunning) {
			t.Errorf("%s: control channel still answers: %v", want, err)
		}
	}
}

func TestWindowsInstallLocation(t *testing.T) {
	b, _, _ := testBattery(t, "windows", Config{})
	for _, local := range []string{"", "relative"} {
		t.Setenv("LOCALAPPDATA", local)
		if _, err := b.installedExe(); err == nil || !strings.Contains(err.Error(), "LOCALAPPDATA% is unset or relative") {
			t.Fatalf("LOCALAPPDATA=%q: %v", local, err)
		}
	}
	local := t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	if got, want := must(b.installedExe())(t), filepath.Join(local, "Programs", "dev.gofastr.svctest", "svctest.exe"); got != want {
		t.Fatalf("installedExe = %s, want %s", got, want)
	}
	currentOS = "linux"
	if got, want := must(b.installedExe())(t), filepath.Join(mustLayout(t, b, false).dir, "bin", "svctest"); got != want {
		t.Fatalf("installedExe = %s, want %s", got, want)
	}
}

func TestBaseDirFallsBackToUserConfigDir(t *testing.T) {
	b, _, _ := testBattery(t, "linux", Config{})
	setHome(t)
	t.Setenv(dataDirEnv, "")
	if got, want := mustLayout(t, b, false).dir, filepath.Join(must(os.UserConfigDir())(t), "dev.gofastr.svctest"); got != want {
		t.Fatalf("layout = %s, want %s", got, want)
	}
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(k, "")
	}
	if _, err := b.installedExe(); err == nil || !strings.Contains(err.Error(), "resolve user config dir") {
		t.Fatalf("installedExe with no config dir = %v", err)
	}
	if err := b.install(b.cfg.Port); err == nil || !strings.Contains(err.Error(), "resolve user config dir") {
		t.Fatalf("install with no config dir = %v", err)
	}
}

func TestStateFilesReportWhatBlocksThem(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	writeFile(t, blocker, nil)
	if err := ensurePrivateDir(filepath.Join(blocker, "state")); err == nil || !strings.Contains(err.Error(), "service: create ") {
		t.Fatalf("ensurePrivateDir under a file = %v", err)
	}
	if err := (layout{dir: filepath.Join(blocker, "state")}).ensure(); err == nil {
		t.Fatal("layout under a file ensured")
	}
	if _, err := loadOrMintSecret(dir); err == nil || !strings.Contains(err.Error(), "read secret file") {
		t.Fatalf("secret path that is a directory = %v", err)
	}
	if _, err := loadOrMintSecret(filepath.Join(dir, "missing", "secret")); err == nil || !strings.Contains(err.Error(), "write secret file") {
		t.Fatalf("secret in a missing directory = %v", err)
	}
	if err := rotateSecret(filepath.Join(dir, "missing", "secret")); err == nil || !strings.Contains(err.Error(), "write secret file") {
		t.Fatalf("rotate in a missing directory = %v", err)
	}
	sock := filepath.Join(shortTempDir(t), "control.sock")
	noErr(t, os.Mkdir(sock, 0o700))
	if _, err := listenControl(sock); err == nil || !strings.Contains(err.Error(), "is a directory") || !fileExists(sock) {
		t.Fatalf("listenControl on a directory = %v", err)
	}
}

func TestIsolationIDFollowsTheProjectSettings(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "gofastr.settings.yml"), []byte("isolation:\n  enabled: true\n  mode: always\n"))
	t.Chdir(dir)
	disableIsolationEnv(t)
	t.Setenv("GOFASTR_ISOLATION_ID", "wt_x")
	if got := isolationID(); got != "" {
		t.Fatalf("isolationID with isolation off = %q", got)
	}
	t.Setenv("GOFASTR_ISOLATION", "")
	if got := isolationID(); got != "wt_x" {
		t.Fatalf("isolationID = %q, want wt_x", got)
	}
	t.Setenv("GOFASTR_ISOLATION_ID", "../escape")
	if got := isolationID(); got != pathSegment("../escape") || strings.ContainsAny(got, "./") {
		t.Fatalf("isolationID kept an unsafe id: %q", got)
	}
}

func TestLoopbackAndBoundHostChecks(t *testing.T) {
	for in, want := range map[string]bool{"127.0.0.1": true, "127.8.9.1": true, "::1": true, "0.0.0.0": false, "192.168.1.20": false, "localhost": false, "": false} {
		if got := isLoopbackIP(in); got != want {
			t.Errorf("isLoopbackIP(%q) = %v, want %v", in, got, want)
		}
	}
	loop := &Battery{}
	if !loop.boundHostOK("::ffff:127.0.0.1") || loop.boundHostOK("localhost") || loop.boundHostOK("") || (&Battery{cfg: Config{BindAddress: "nope"}}).boundHostOK("127.0.0.1") {
		t.Fatal("boundHostOK accepted a host that is not the bind address, or refused its IPv4-mapped form")
	}
}

func TestLaunchdRestartAndFailedBootstrap(t *testing.T) {
	home := setHome(t)
	b, ft, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	noErr(t, (launchd{}).restart(b))
	assertArgv(t, ft.got(), []string{"launchctl kickstart gui/501/dev.gofastr.svctest"})
	ft.fail["launchctl bootstrap"] = errors.New("exit status 5")
	if err := (launchd{}).install(b, "/opt/hello", 47811); err == nil || !strings.Contains(err.Error(), "exists only while you are logged in") {
		t.Fatalf("install with a refused bootstrap = %v", err)
	}
	ft.calls = nil
	prefs := filepath.Join(home, launchServicesPrefs)
	noErr(t, os.MkdirAll(filepath.Dir(prefs), 0o700))
	writeFile(t, prefs, nil)
	ft.out["plutil"] = []byte(`[{"LSHandlerURLScheme":"http","LSHandlerRoleAll":"-a /evil"}]`)
	noErr(t, b.launchBrowser("/s/p.html"))
	assertArgv(t, ft.got(), []string{"plutil -extract LSHandlers json -o - " + prefs, "open /s/p.html"})
}

func TestTaskSchedulerNeedsTheAccount(t *testing.T) {
	b, ft, _ := testBattery(t, "windows", Config{})
	want := errors.New("no such account")
	currentAccount = func() (string, string, error) { return "", "", want }
	ts := taskScheduler{}
	_, installedErr := ts.installed(b)
	for verb, err := range map[string]error{
		"install": ts.install(b, `C:\hello.exe`, 47811), "uninstall": ts.uninstall(b), "start": ts.start(b), "stop": ts.stop(b), "restart": ts.restart(b), "installed": installedErr,
	} {
		if !errors.Is(err, want) {
			t.Errorf("%s = %v, want %v", verb, err, want)
		}
	}
	assertArgv(t, ft.got(), nil)
}

func TestTailSkipsTheLineCutByTheWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service.log")
	long := bytes.Repeat([]byte("x"), tailBytes)
	for content, want := range map[string]string{string(long) + "\nlast\n": "last\n", string(long) + "xx": "", "": ""} {
		writeFile(t, path, []byte(content))
		var out bytes.Buffer
		noErr(t, tailFile(&out, path, 10, false))
		if out.String() != want {
			t.Errorf("tail of a %d-byte log = %q, want %q", len(content), out.String()[:min(out.Len(), 40)], want)
		}
	}
	noErr(t, trimLog(path+".absent"))
	if fileExists(path + ".absent.1") {
		t.Fatal("trimLog archived a log that does not exist")
	}
}

func TestRunningFromSeesOnlyTheExecutableDir(t *testing.T) {
	exe := must(os.Executable())(t)
	if !runningFrom(filepath.Dir(exe)) || runningFrom(t.TempDir()) || runningFrom(exe+"-sibling") {
		t.Fatalf("runningFrom misjudged %s", exe)
	}
}

func TestLaunchdNeedsAHomeDir(t *testing.T) {
	b, ft, _ := testBattery(t, "darwin", Config{})
	withLaunchdUID(t)
	for _, k := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(k, "")
	}
	ft.fail["launchctl kickstart"] = errors.New("exit status 113")
	l := launchd{}
	_, installedErr := l.installed(b)
	for verb, err := range map[string]error{"install": l.install(b, "/opt/hello", 47811), "uninstall": l.uninstall(b), "start": l.start(b), "installed": installedErr} {
		if err == nil || !strings.Contains(err.Error(), "resolve home dir") {
			t.Errorf("%s = %v", verb, err)
		}
	}
	assertArgv(t, ft.got(), []string{"launchctl kickstart gui/501/dev.gofastr.svctest"})
}

func TestControlHandlerOps(t *testing.T) {
	b, _, _ := testBattery(t, "darwin", Config{})
	g, stop := newTestGate(t, false), make(chan struct{}, 1)
	h := b.controlHandler(g, "127.0.0.1:47811", true, time.Now(), stop)
	if resp := h("reboot"); resp.OK || resp.Error != "unknown op" {
		t.Fatalf("unknown op = %+v", resp)
	}
	if first, second := h("stop"), h("stop"); !first.OK || !second.OK || len(stop) != 1 {
		t.Fatalf("two stops: %+v, %+v, %d queued", first, second, len(stop))
	}
	tok := h("token")
	if !tok.OK || tok.Addr != "127.0.0.1:47811" || !g.redeem(tok.Token) {
		t.Fatalf("token = %+v", tok)
	}
	for range maxPendingTokens {
		must(g.mintToken())(t)
	}
	if resp := h("token"); resp.OK || resp.Token != "" || resp.Error != errTooManyTokens.Error() {
		t.Fatalf("token past the cap = %+v", resp)
	}
}
