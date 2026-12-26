package service

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/localapp"
	"github.com/DonaldMurillo/gofastr/framework/owner"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
)

//gofastr:test-reads /gofastr.settings.yml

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
