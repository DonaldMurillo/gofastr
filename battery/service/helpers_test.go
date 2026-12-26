package service

import (
	"bufio"
	"bytes"
	"context"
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
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/handler"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/owner"
)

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
