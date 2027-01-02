package framework

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/fanout"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/access"
	"github.com/DonaldMurillo/gofastr/framework/cron"
	"github.com/DonaldMurillo/gofastr/framework/internal/layouttest"
	"github.com/DonaldMurillo/gofastr/framework/lifecycle"
	"github.com/DonaldMurillo/gofastr/framework/testkit"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/retired"
	"github.com/DonaldMurillo/gofastr/internal/retired/names"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func bareApp(opts ...AppOption) *App {
	return NewApp(append([]AppOption{WithoutDefaultMiddleware()}, opts...)...)
}

func newTextLogger() (*bytes.Buffer, *slog.Logger) {
	var buf bytes.Buffer
	return &buf, slog.New(slog.NewTextHandler(&buf, nil))
}

func withDefaultLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	buf, logger := newTextLogger()
	prev := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(prev) })
	return buf
}

func runAsync(fn func() error) chan error {
	ch := make(chan error, 1)
	go func() { ch <- fn() }()
	return ch
}

func pollUntil(timeout, interval time.Duration, pred func() bool) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(interval) {
		if pred() {
			return true
		}
	}
	return pred()
}

func listenTCP(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	mustf(t, err, "listen")
	t.Cleanup(func() { ln.Close() })
	return ln
}

func shutdownWithTimeout(app *App, d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return app.Shutdown(ctx)
}

func waitClosed(t testing.TB, ch <-chan struct{}, d time.Duration, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatal(msg)
	}
}

// lcBattery is a configurable BatteryLifecycle for lifecycle/shutdown tests.
type lcBattery struct {
	stubPlugin
	onStart, onStop func(context.Context) error
}

func (b *lcBattery) OnStart(ctx context.Context) error {
	if b.onStart != nil {
		return b.onStart(ctx)
	}
	return nil
}
func (b *lcBattery) OnStop(ctx context.Context) error {
	if b.onStop != nil {
		return b.onStop(ctx)
	}
	return nil
}

func waitDone(t testing.TB, ch <-chan error, timeout time.Duration, what string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(timeout):
		t.Fatalf("%s did not return within %v", what, timeout)
		return nil
	}
}

func awaitReady(t testing.TB, ready <-chan string, done <-chan error, what string) string {
	t.Helper()
	select {
	case addr := <-ready:
		return addr
	case err := <-done:
		t.Fatalf("%s returned before ready: %v", what, err)
	case <-time.After(5 * time.Second):
		t.Fatalf("%s never became ready", what)
	}
	return ""
}

func startWithReady(t *testing.T, app *App, what string, run func() error) (string, chan error) {
	t.Helper()
	ready := make(chan string, 1)
	app.OnReady(func(a string) { ready <- a })
	done := runAsync(run)
	return awaitReady(t, ready, done, what), done
}

func startAddrForTest(t *testing.T, app *App, addr string) (string, chan error) {
	t.Helper()
	return startWithReady(t, app, "Start", func() error { return app.Start(addr) })
}

func startForTest(t *testing.T, app *App) (string, chan error) {
	t.Helper()
	return startAddrForTest(t, app, "127.0.0.1:0")
}

func serveListenerForTest(t *testing.T, app *App, ln net.Listener) (string, chan error) {
	t.Helper()
	return startWithReady(t, app, "Serve", func() error { return app.Serve(ln) })
}

func stopForTest(t testing.TB, app *App, done <-chan error) {
	t.Helper()
	_ = shutdownWithTimeout(app, 5*time.Second)
	<-done
}

func dialRaw(t *testing.T, addr, req string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	mustf(t, err, "dial")
	t.Cleanup(func() { conn.Close() })
	mustf(t, err2(conn.Write([]byte(req))), "write request")
	return conn, bufio.NewReader(conn)
}

func wantHTTP200Line(t *testing.T, br *bufio.Reader) {
	t.Helper()
	line, err := br.ReadString('\n')
	wantFalsef(t, err != nil || !strings.Contains(line, "200"), "expected 200 status line, got %q (%v)", line, err)
}

func sseHangHandler(contentType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
}

func readWSCloseCode(conn net.Conn, br *bufio.Reader, timeout time.Duration) (uint16, error) {
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, err
	}
	if hdr[0]&0x0f != 0x8 {
		return 0, fmt.Errorf("expected close frame, got % x", hdr)
	}
	payload := make([]byte, hdr[1]&0x7f)
	if _, err := io.ReadFull(br, payload); err != nil {
		return 0, err
	}
	if len(payload) < 2 {
		return 0, fmt.Errorf("short close payload (%d bytes)", len(payload))
	}
	return binary.BigEndian.Uint16(payload), nil
}

// Shutdown racing start-hook setup is data-race free.
//
// appCtx/appCancel are mutated by runStartHooks (start path) and by
// Shutdown (teardown path). A SIGTERM-driven Shutdown can race Start's
// pre-listen lifecycle-context setup. The sibling `server` field is
// guarded by serverMu; appCtx/appCancel must be guarded too. Run under
// `go test -race` to surface the unguarded access.
func TestShutdownRacesStartHookSetup(t *testing.T) {
	for range 50 {
		app := bareApp()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); _ = app.runStartHooks() }()
		go func() { defer wg.Done(); _ = app.Shutdown(context.Background()) }()
		wg.Wait()
	}
}

// App exposes a *lifecycle.Lifecycle.
func TestAppLifecycleExposed(t *testing.T) {
	wantFalse(t, bareApp().Lifecycle() == nil, "App.Lifecycle() returned nil")
}

// OnStop hooks register with Lifecycle and fire on Shutdown.
func TestOnStopRoutedThroughLifecycle(t *testing.T) {
	app := bareApp()
	var ran atomic.Int32
	app.OnStop(func() error { ran.Add(1); return nil })
	mustf(t, app.Shutdown(context.Background()), "Shutdown")
	wantEq(t, ran.Load(), int32(1))
}

// Drainer registered via App.Lifecycle().RegisterDrainer fires on Shutdown.
func TestRegisterDrainerFiresOnShutdown(t *testing.T) {
	app := bareApp()
	var drained atomic.Int32
	mustf(t, app.Lifecycle().RegisterDrainer(lifecycle.DrainFunc(func(context.Context) error { drained.Add(1); return nil })), "RegisterDrainer")
	mustf(t, app.Shutdown(context.Background()), "Shutdown")
	wantEq(t, drained.Load(), int32(1))
}

// RunWithSignals invokes Shutdown when SIGTERM arrives.
func TestRunWithSignalsHandlesSIGTERM(t *testing.T) {
	requireSIGTERMForTest(t)
	app := bareApp()
	var ran atomic.Int32
	app.OnStop(func() error { ran.Add(1); return nil })
	done := runAsync(func() error { return app.RunWithSignals(context.Background()) })
	time.Sleep(20 * time.Millisecond) // Give the signal handler a moment to install.
	sendSIGTERMForTest(t)
	mustf(t, waitDone(t, done, 2*time.Second, "RunWithSignals"), "RunWithSignals")
	wantEq(t, ran.Load(), int32(1))
}

// NewApp must auto-register /__livereload + /__livereload.js when GOFASTR_DEV=1
// and the opt-out env var is not set. Production env always wins (kept off
// even if GOFASTR_DEV slips through).
func TestNewAppAutoWiresLiveReloadWhenDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_LIVERELOAD", "")
	t.Setenv("GOFASTR_ENV", "")
	rr := serveReq(t, bareApp().Router(), http.MethodGet, "/__livereload.js", nil)
	wantStatus(t, rr, http.StatusOK)
	wantContains(t, rr.Body.String(), "EventSource")
}

// livereloadNotServed boots an app under env and pins that the
// livereload script is not served, for the reason named by why.
func livereloadNotServed(t *testing.T, why string, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
	rr := serveReq(t, bareApp().Router(), http.MethodGet, "/__livereload.js", nil)
	wantFalsef(t, rr.Code == http.StatusOK, "/__livereload.js served %s (status=%d)", why, rr.Code)
}

func TestNewAppSkipsLiveReloadInProduction(t *testing.T) {
	livereloadNotServed(t, "in production env — must be 404", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_ENV": "production"})
}
func TestNewAppLiveReloadOptOut(t *testing.T) {
	livereloadNotServed(t, "despite opt-out", map[string]string{"GOFASTR_DEV": "1", "GOFASTR_DEV_LIVERELOAD": "0", "GOFASTR_ENV": ""})
}
func TestNewAppLiveReloadOffWithoutDev(t *testing.T) {
	livereloadNotServed(t, "without GOFASTR_DEV", map[string]string{"GOFASTR_DEV": "", "GOFASTR_ENV": "", "GOFASTR_DEV_LIVERELOAD": ""})
}

func TestNewAppWiresLayoutLayerWhenDev(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_LAYOUT", "")
	t.Setenv("GOFASTR_ENV", "")
	wantStatus(t, serveReq(t, bareApp().Router(), http.MethodGet, "/__devlayout.js", nil), http.StatusOK)
	t.Setenv("GOFASTR_ENV", "production")
	wantFalse(t, serveReq(t, bareApp().Router(), http.MethodGet, "/__devlayout.js", nil).Code == http.StatusOK, "/__devlayout.js served in production")
}

// OnReady must fire only after the listener actually bound, with a real
// port resolved from :0, so generated apps can print their startup banner
// without lying when an earlier phase (auto-migrate, hooks) fails.
func TestOnReadyFiresAfterBind(t *testing.T) {
	app := bareApp()
	var output bytes.Buffer
	app.startupOutput = &output
	addr, done := startForTest(t, app)
	defer stopForTest(t, app, done)
	_, port, err := net.SplitHostPort(addr)
	mustf(t, err, "OnReady addr %q", addr)
	n, err := strconv.Atoi(port)
	wantFalsef(t, err != nil || n == 0, "OnReady should receive the bound port, got %q", addr)
	wantContains(t, output.String(), "server ready")
	wantContains(t, output.String(), addr)
}

func TestStartupBannerUsesAPIPrefix(t *testing.T) {
	app := bareApp(WithAPIPrefix("/api"), WithDB(bannerTestDB(t)))
	app.Entity("posts", titleCfgNoTS())
	got := renderBanner(app, "127.0.0.1:8080", "tcp", true, true, "")
	wantContains(t, got, "http://127.0.0.1:8080/api/posts")
	wantNotContains(t, got, "http://127.0.0.1:8080/posts")
}

// A failing OnStart hook aborts Start before the port binds. OnReady must
// not fire (that is the whole point of the hook).
func TestOnReadySkippedOnStartError(t *testing.T) {
	app := bareApp()
	fired := false
	app.OnReady(func(string) { fired = true })
	app.OnStart(func(context.Context) error { return errStored })
	wantErr(t, app.Start("127.0.0.1:0"), "expected Start to fail from the OnStart hook")
	wantFalse(t, fired, "OnReady fired even though Start aborted before binding")
}

// pipeListener is an in-process net.Listener: Dial hands the server one
// end of a net.Pipe. It is the shape a mobile shell uses, where the
// WebView's requests reach the app with no socket at all.
type pipeListener struct {
	conns  chan net.Conn
	once   sync.Once
	closed chan struct{}
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
}
func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
func (l *pipeListener) Addr() net.Addr { return pipeAddr{} }
func (l *pipeListener) isClosed() bool {
	select {
	case <-l.closed:
		return true
	default:
		return false
	}
}
func (l *pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type pipeAddr struct{}

func (pipeAddr) Network() string { return "pipe" }
func (pipeAddr) String() string  { return "pipe" }

func quietServeApp() *App {
	app := bareApp(WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	app.startupOutput = &bytes.Buffer{}
	app.Config.DisableSignalHandling = true
	return app
}

// Serve runs the whole Start lifecycle on a caller-supplied listener: a
// route answers over an in-process pipe, OnReady sees the listener's own
// address, and Shutdown ends Serve with nil.
func TestServeOnCallerListener(t *testing.T) {
	app := quietServeApp()
	app.Router().Get("/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "pong") }))
	ln := newPipeListener()
	addr, done := serveListenerForTest(t, app, ln)
	wantEq(t, addr, "pipe")
	client := &http.Client{Transport: &http.Transport{DialContext: ln.dial}, Timeout: 5 * time.Second}
	resp, err := client.Get("http://app.local/ping")
	mustf(t, err, "GET over the pipe")
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	resp.Body.Close()
	wantEq(t, resp.StatusCode, http.StatusOK)
	wantEq(t, string(body), "pong")
	mustf(t, shutdownWithTimeout(app, 3*time.Second), "Shutdown")
	mustf(t, waitDone(t, done, 5*time.Second, "Serve"), "Serve after Shutdown")
	wantTrue(t, ln.isClosed(), "Serve returned without closing the listener")
}

// A start phase that fails before the server exists still closes the
// caller's listener: Serve's contract is that every return closes it.
func TestServeClosesListenerOnEarlyAbort(t *testing.T) {
	app := quietServeApp()
	boom := errors.New("boom")
	app.OnStart(func(context.Context) error { return boom })
	ln := newPipeListener()
	wantErrIs(t, app.Serve(ln), boom)
	wantTrue(t, ln.isClosed(), "an aborted Serve left the caller's listener open")
}

func TestServeNilListener(t *testing.T) {
	wantErr(t, quietServeApp().Serve(nil), "Serve(nil) = nil, want an error")
}

// countingListener counts Close calls on the listener it wraps.
type countingListener struct {
	*pipeListener
	closes atomic.Int32
}

func (l *countingListener) Close() error { l.closes.Add(1); return l.pipeListener.Close() }

// Serve closes the caller's listener exactly once: a listener whose
// Close is not idempotent (one that closes a channel) must not panic
// on Shutdown, an early abort, or the two together.
func TestServeClosesTheListenerOnce(t *testing.T) {
	for name, abort := range map[string]bool{"shutdown": false, "early abort": true} {
		t.Run(name, func(t *testing.T) {
			app := quietServeApp()
			ln := &countingListener{pipeListener: newPipeListener()}
			if abort {
				app.OnStart(func(context.Context) error { return errors.New("boom") })
				_ = waitDone(t, runAsync(func() error { return app.Serve(ln) }), 5*time.Second, "Serve")
			} else {
				_, done := serveListenerForTest(t, app, ln)
				must(t, app.Shutdown(context.Background()))
				_ = waitDone(t, done, 5*time.Second, "Serve")
			}
			wantEq(t, ln.closes.Load(), int32(1))
		})
	}
}

// An app served on an in-process listener is local-only: no balancer
// can probe it, so Shutdown skips the production readiness drain (a
// phone shell going to the background has seconds, not five of them
// to spare). A unix socket is not (a proxy on the machine can front
// it), and neither is a network the framework does not know (vsock).
func TestServeInProcessSkipsReadinessDrain(t *testing.T) {
	app := quietServeApp()
	_, done := serveListenerForTest(t, app, newPipeListener())
	t.Cleanup(func() { stopForTest(t, app, done) })
	wantTrue(t, app.servesLocalOnly(), "an app on an in-process listener is not local-only")
	wantEq(t, defaultReadinessDrain(false, false, app.servesLocalOnly()), 0)
	for network, want := range map[string]bool{"pipe": true, "memory": true, "tcp": false, "tcp6": false, "unix": false, "vsock": false, "": false} {
		checkEq(t, inProcessNetwork(network), want, network)
	}
}

// unixListener is a pipeListener whose address is a unix socket path.
type unixListener struct {
	*pipeListener
	path string
}

func (l *unixListener) Addr() net.Addr { return &net.UnixAddr{Name: l.path, Net: "unix"} }

// A unix socket path is not a host:port, even one that reads like
// "127.0.0.1:8080": it must not count as a loopback bind, or Shutdown
// skips the readiness drain for a socket a proxy fronts.
func TestServeUnixPathIsNotLoopback(t *testing.T) {
	app := quietServeApp()
	_, done := serveListenerForTest(t, app, &unixListener{pipeListener: newPipeListener(), path: "127.0.0.1:8080"})
	t.Cleanup(func() { stopForTest(t, app, done) })
	wantFalse(t, app.servesLocalOnly(), "a unix socket at a host:port-shaped path counts as local-only")
}

func triggerAccessReload(t *testing.T, f *accessShutdownFanout, entered <-chan string) {
	t.Helper()
	must(t, f.Publish(t.Context(), "gofastr.access", fanout.Wrap("peer", []byte(`{"role":"editor"}`))))
	select {
	case role := <-entered:
		wantEq(t, role, "editor")
	case <-time.After(time.Second):
		t.Fatal("peer invalidation never entered the reload query")
	}
}

func TestShutdownBoundsAccessFanoutStop(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reload  bool
		timeout time.Duration
		want    error
	}{
		{name: "idle", timeout: 200 * time.Millisecond},
		{name: "reload in flight", reload: true, timeout: 200 * time.Millisecond, want: context.DeadlineExceeded},
		{name: "already expired with reload", reload: true, want: context.DeadlineExceeded},
		{name: "already expired while idle", want: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				entered, release := make(chan string, 1), make(chan struct{})
				db := sql.OpenDB(accessReloadConnector{entered: entered, release: release})
				defer db.Close()
				f := &accessShutdownFanout{InProcess: fanout.NewInProcess()}
				defer f.close()
				app := NewApp(WithDB(db), WithFanout(f), WithGrantStore(access.NewGrantStore(db, access.NewRolePolicy(), access.WithReconcileInterval(0))))
				defer func() { _ = app.Shutdown(context.Background()) }()
				defer close(release)
				if tc.reload {
					triggerAccessReload(t, f, entered)
				}
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
				err := waitDone(t, runAsync(func() error { return app.Shutdown(ctx) }), tc.timeout+time.Millisecond, "Shutdown")
				wantErrIs(t, err, tc.want)
				if tc.want != nil {
					wantErrContains(t, err, "access store fanout stop abandoned after the drain deadline")
				}
			})
		})
	}
}

func TestDrainWithDeadline(t *testing.T) {
	const msg = "test stop abandoned after the drain deadline"
	app := NewApp(WithLogger(slog.New(slog.DiscardHandler)))
	t.Run("returns the stop's error", func(t *testing.T) {
		want := errors.New("stop failed")
		wantEq(t, app.drainWithDeadline(t.Context(), "test stop", func() error { return want }, msg), want)
	})
	t.Run("panic becomes an error", func(t *testing.T) {
		wantErrContains(t, app.drainWithDeadline(t.Context(), "test stop", func() error { panic("boom") }, msg), "test stop panicked")
	})
	t.Run("already-expired ctx", func(t *testing.T) {
		started := make(chan struct{})
		ctx := errSetContext{Context: t.Context(), done: make(chan struct{})}
		defer close(ctx.done)
		err := app.drainWithDeadline(ctx, "test stop", func() error { close(started); return nil }, msg)
		wantErrIs(t, err, context.Canceled)
		wantErrContains(t, err, msg)
		waitClosed(t, started, time.Second, "the stop never started under an already-expired ctx")
	})
}

// errSetContext reports Err before its Done channel closes, so a helper
// that waits on Done without checking Err first sees the stop return.
type errSetContext struct {
	context.Context
	done chan struct{}
}

func (c errSetContext) Done() <-chan struct{} { return c.done }
func (errSetContext) Err() error              { return context.Canceled }

type accessReloadConnector struct {
	entered chan<- string
	release <-chan struct{}
}

func (c accessReloadConnector) Connect(context.Context) (driver.Conn, error) {
	return &accessReloadConn{reload: c}, nil
}
func (accessReloadConnector) Driver() driver.Driver { return nil }

type accessReloadConn struct {
	driver.Conn
	reload accessReloadConnector
}

func (*accessReloadConn) Close() error { return nil }
func (*accessReloadConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}
func (c *accessReloadConn) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) == 0 {
		return nil, errors.New("unsupported dialect probe")
	}
	c.reload.entered <- args[0].Value.(string)
	<-c.reload.release
	return nil, errors.New("reload query released")
}

type accessShutdownFanout struct {
	*fanout.InProcess
	cancels []func()
}

func (f *accessShutdownFanout) Subscribe(topic string, fn func([]byte)) (func(), error) {
	cancel, err := f.InProcess.Subscribe(topic, fn)
	if err == nil {
		f.cancels = append(f.cancels, cancel)
	}
	return cancel, err
}
func (f *accessShutdownFanout) close() {
	for _, cancel := range f.cancels {
		cancel()
	}
}

// docker stop / kubectl rollout send SIGTERM. Start must install signal
// handling by default and drain (server, batteries, OnStop hooks) before
// the process exits. deploy.md promises exactly this.
func TestSIGTERMDrainsApp(t *testing.T) {
	requireSIGTERMForTest(t)
	// Keep the test binary alive if Start does NOT handle the signal:
	// any Notify channel suppresses Go's default terminate action.
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	app := bareApp()
	stopped := make(chan struct{})
	app.OnStop(func() error { close(stopped); return nil })
	_, done := startForTest(t, app)
	sendSIGTERMForTest(t)
	waitClosed(t, stopped, 5*time.Second, "SIGTERM did not drain the app: OnStop hook never ran")
	mustf(t, waitDone(t, done, 5*time.Second, "Start after SIGTERM drain"), "Start should return nil after graceful drain, got")
}

// An open SSE stream never goes idle, so http.Server.Shutdown alone waits
// out the full deadline and leaves the connection open. Shutdown must
// force-close whatever remains once the drain deadline expires, the
// drain is bounded, not best-effort-forever.
func TestShutdownForceClosesHangingConns(t *testing.T) {
	app := bareApp()
	app.Router().Get("/hang", sseHangHandler("text/event-stream"))
	addr, done := startForTest(t, app)
	conn, br := dialRaw(t, addr, "GET /hang HTTP/1.1\r\nHost: test\r\n\r\n")
	wantHTTP200Line(t, br) // Wait for the response headers so the request is in-flight.
	start := time.Now()
	_ = shutdownWithTimeout(app, 300*time.Millisecond) // deadline error expected: the stream can't drain
	wantFalsef(t, time.Since(start) > 3*time.Second, "Shutdown not bounded by its context: took %v", time.Since(start))
	// The hanging connection must now be force-closed: a read should error out promptly.
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	for buf := make([]byte, 1024); ; {
		if _, err := br.Read(buf); err != nil {
			ne, ok := err.(net.Error)
			wantFalse(t, ok && ne.Timeout(), "connection still open after Shutdown deadline — drain is not bounded")
			break // EOF / reset: force-closed as required
		}
	}
	<-done
}

// A connection the server accepted but that never sent a request (a
// browser's speculative preconnect, a Transport's spare dial) sits in
// net/http's StateNew, and Server.Shutdown spares such a connection
// for five seconds (go.dev/issue/22682). Shutdown must close those
// itself so the drain ends when the real work does, not at the
// deadline.
func TestShutdownClosesConnsThatNeverSentARequest(t *testing.T) {
	app := bareApp()
	addr, _ := startStreamApp(t, app)
	c, err := net.Dial("tcp", addr)
	must(t, err)
	defer c.Close()
	// Let Serve accept it: a connection still in the listen backlog is never tracked and proves nothing.
	time.Sleep(100 * time.Millisecond)
	started := time.Now()
	mustf(t, shutdownWithTimeout(app, 3*time.Second), "Shutdown with an idle new connection open")
	wantFalsef(t, time.Since(started) > 2*time.Second, "Shutdown took %v with an idle new connection open; the drain waited on it", time.Since(started))
	wantErr(t, err2(c.Read(make([]byte, 1))), "the idle connection is still open after Shutdown")
}

// An EventSource stream never goes idle, so Server.Shutdown alone waits
// the whole deadline on it: every `gofastr dev` reload and every rolling
// deploy paid that wait. Shutdown ends open event streams when the
// drain starts, so it returns as soon as the real work is done.
func TestShutdownEndsEventStreams(t *testing.T) {
	app := bareApp()
	app.Router().Get("/events", sseHangHandler("text/event-stream"))
	addr, done := startStreamApp(t, app)
	_, br := dialRaw(t, addr, "GET /events HTTP/1.1\r\nHost: test\r\nAccept: text/event-stream\r\n\r\n")
	wantHTTP200Line(t, br)
	shutdownFastWithin(t, app, done, 2*time.Second)
}

// A POST answered as a stream (MCP's streamable HTTP) is one call's
// reply, request-bounded work: Shutdown drains it, it does not cancel it.
func TestShutdownDrainsStreamPOST(t *testing.T) {
	a := &App{}
	saw := make(chan error, 1)
	h := a.endStreamsOnShutdown(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		a.streams.endAll(context.Background())
		saw <- r.Context().Err()
	}))
	serveReq(t, h, http.MethodPost, "/mcp", nil, withHeader("Accept", "application/json, text/event-stream"))
	mustf(t, <-saw, "a POST's context was cancelled by the stream ending")
}

// Shutdown detaches the server and clears appCancel under serverMu, then
// cancels the lifecycle context after unlocking. A Start that reaches its
// adopt check inside that gap sees an uncancelled context; it must still
// see the Shutdown, or it serves forever with nobody left to stop it.
func TestStartSeesShutdownBeforeCancel(t *testing.T) {
	app := bareApp()
	app.Config.DisableSignalHandling = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.appCtx = ctx // The state Shutdown leaves between its unlock and its cancel().
	done := runAsync(func() error { return app.Start("127.0.0.1:0") })
	select {
	case err := <-done:
		mustf(t, err, "Start")
	case <-time.After(5 * time.Second):
		stopForTest(t, app, done)
		t.Fatal("Start adopted a server after Shutdown had already detached it")
	}
}

// DisableRequestTimeout documents itself as the opt-out for SSE and long
// uploads; the server-level read/write timeouts must follow it, or the
// opt-out is a lie past 60 seconds.
func TestDisableTimeoutRelaxesServer(t *testing.T) {
	srv := startedServer(t, NewApp(WithConfig(AppConfig{DisableRequestTimeout: true})))
	wantEq(t, srv.ReadTimeout, time.Duration(0))
	wantEq(t, srv.WriteTimeout, time.Duration(0))
	wantFalse(t, srv.ReadHeaderTimeout == 0 || srv.IdleTimeout == 0, "header/idle timeouts must stay set — they bound the connection, not the stream")
}

type firstPaintScreen struct{}

func (firstPaintScreen) Load(context.Context) error { return nil }
func (firstPaintScreen) Render() render.HTML {
	return render.HTML("<html><head><title>Home</title></head><body><h1>Home</h1></body></html>")
}
func (s firstPaintScreen) RenderCtx(context.Context) render.HTML { return s.Render() }

// TestFirstPaintHashesSurviveTheChain serves an inlined page through the
// App's whole default middleware chain. The host allows its inline blocks
// by patching the response's policy, which only works if the policy the
// security middleware set is the one the client receives with the
// patch: the timeout middleware once handed the page an empty header map,
// so the page inlined its head under a policy that never named the
// hashes and the browser refused every block.
func TestFirstPaintHashesSurviveTheChain(t *testing.T) {
	coreApp := app.NewApp("firstpaint")
	coreApp.RegisterScreen(app.NewScreen("/", &firstPaintScreen{}).WithTitle("Home"), nil)
	a, cleanup := startApp(t, NewUIHostApp(uihost.New(coreApp), WithConfig(AppConfig{Name: "firstpaint"})))
	defer cleanup()
	rec := serveReq(t, a.router, http.MethodGet, "/", nil)
	wantStatus(t, rec, http.StatusOK)
	body, csp := rec.Body.String(), rec.Header().Get("Content-Security-Policy")
	for directive, re := range map[string]*regexp.Regexp{
		"style-src":  regexp.MustCompile(`(?s)<style id="cui-app-css">(.*?)</style>`),
		"script-src": regexp.MustCompile(`(?s)<head><meta name="color-scheme" content="light dark"><script>(.*?)</script>`),
	} {
		m := re.FindStringSubmatch(body)
		wantFalsef(t, m == nil, "no inline %s block; the page did not inline its head", directive)
		sum := sha256.Sum256([]byte(m[1]))
		hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		checkFalsef(t, !strings.Contains(csp, directive+" ") || !strings.Contains(csp, hash), "the policy the client receives does not allow the inline %s block %s:\n%s", directive, hash, csp)
	}
}

func TestFailedMCPInitCanRetry(t *testing.T) {
	failure := errors.New("registrar unavailable")
	attempts, ready := 0, false
	app := NewApp(WithMCPTools(func(server *mcp.Server) error {
		attempts++
		if !ready {
			return failure
		}
		return registerNamed("retried_tool")(server)
	}), WithMCPTools(registerNamed("later_tool")))
	for range 2 {
		wantErrIs(t, app.InitPlugins(), failure)
	}
	ready = true
	mustInit(t, app)
	wantEq(t, attempts, 3)
	wantEq(t, len(app.MCP.ListTools()), 2)
	mustInit(t, app)
	wantEq(t, attempts, 3)
}

// A failure at any MCP step leaves the steps before it done: the next
// InitPlugins runs neither them nor a tool they registered a second time.
func TestFailedMCPInitRetryKeepsFinishedSteps(t *testing.T) {
	setDevEnv(t)
	widget := mcp.AppConfig{Name: "widget", ResourceURI: "ui://widget/app", HTML: "<p>hi</p>", Handler: noopTool}
	for _, tc := range []struct {
		name, conflict string // conflict is a tool that is in the way on the first attempt
	}{
		{"later registrar", ""},
		{"later introspection tool", "app_config"},
		{"contract tool", "contracts_capabilities"},
		{"later control tool", "app_module_disable"},
		{"live admin tool", LiveAdminIntrospectionToolName},
		{"second app", "panel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			panel := widget
			panel.Name, panel.ResourceURI = "panel", "ui://panel/app"
			first, second := 0, 0
			app := NewApp(WithMCPIntrospection(), WithMCPControl(), WithLiveAdminIntrospection(LiveAdminIntrospectionConfig{}), WithMCPApp(widget), WithMCPApp(panel),
				WithMCPTools(func(s *mcp.Server) error { first++; return registerNamed("first_tool")(s) }),
				WithMCPTools(func(s *mcp.Server) error {
					second++
					if tc.conflict == "" && second == 1 {
						return errors.New("registrar unavailable")
					}
					return registerNamed("second_tool")(s)
				}))
			if tc.conflict != "" {
				must(t, registerNamed(tc.conflict)(app.MCP))
			}
			wantErr(t, app.InitPlugins(), "first InitPlugins")
			if tc.conflict != "" {
				app.MCP.UnregisterTool(tc.conflict)
			}
			mustInit(t, app)
			wantEq(t, first, 1, "first registrar calls")
			for _, tool := range []string{"first_tool", "second_tool", "app_routes", "app_config", "contracts_list", "contracts_capabilities", "app_module_enable", "app_module_disable", LiveAdminIntrospectionToolName, "widget", "panel"} {
				checkTruef(t, app.MCP.HasTool(tool), "%s missing after the retry", tool)
			}
		})
	}
}

// Layout shells for this package's fixtures.
var (
	bareLayout    = layouttest.Bare
	sidebarLayout = layouttest.Sidebar
)

// runCapturingPanic runs fn, capturing both its error and any panic that
// escapes. The contract under test: the panic must NOT escape; the phase
// must return an attributed error instead (the callModuleSafe precedent).
func runCapturingPanic(fn func() error) (err error, panicked any) {
	defer func() { panicked = recover() }()
	return fn(), nil
}

// wantStartPanicContained registers a panicking hook with register and
// wants App.Start to return an attributed error, never let the panic
// escape; what names the hook.
func wantStartPanicContained(t *testing.T, what string, register func(*App)) {
	t.Helper()
	t.Setenv("GOFASTR_ISOLATION", "off")
	app := quietServeApp()
	register(app)
	err, panicked := runCapturingPanic(func() error { return app.Start("127.0.0.1:0") })
	wantTruef(t, panicked == nil, "SECURITY: [start-panic] a panicking %s escaped App.Start (panic: %v)", what, panicked)
	wantErrContains(t, err, "panick")
}

// TestOnStartHookPanicContained: a panicking OnStart hook must surface as
// an attributed error from App.Start, never as an escaping panic.
func TestOnStartHookPanicContained(t *testing.T) {
	wantStartPanicContained(t, "OnStart hook", func(a *App) { a.OnStart(func(context.Context) error { panic("onstart hook boom") }) })
}

// TestOnReadyHookPanicContained: a panicking OnReady hook must surface as
// an attributed error from App.Start (through the abort teardown that
// drains the just-bound listener), never as an escaping panic that leaves
// a bound-but-unserved port.
func TestOnReadyHookPanicContained(t *testing.T) {
	wantStartPanicContained(t, "OnReady hook", func(a *App) { a.OnReady(func(string) { panic("onready hook boom") }) })
}

// TestSeedHookPanicContained: a panicking WithSeed hook must surface as
// an attributed error from App.Start; seed hooks hold the same trust
// position as Init and run unrecovered before it.
func TestSeedHookPanicContained(t *testing.T) {
	wantStartPanicContained(t, "WithSeed hook", func(a *App) { a.WithSeed(func(context.Context) error { panic("seed hook boom") }) })
}

// TestBatteryOnStartPanicContained: a panicking battery OnStart must
// surface as an attributed error from App.Start; battery Init is isolated
// (callModuleSafe) one phase earlier and the start phase must match it.
func TestBatteryOnStartPanicContained(t *testing.T) {
	wantStartPanicContained(t, "battery OnStart", func(a *App) {
		a.RegisterBattery(&lcBattery{stubPlugin: stubPlugin{name: "lifecycle-panic"}, onStart: func(context.Context) error { panic("battery OnStart boom") }})
	})
}

// TestBatteryOnStopPanicContained: a panicking battery OnStop must
// surface as App.Shutdown's error while the remaining batteries still
// stop; StopAll runs before lc.Shutdown, so the lifecycle drainer's
// recover never covers battery stop hooks and a SIGTERM shutdown must
// not crash on one battery's bug.
func TestBatteryOnStopPanicContained(t *testing.T) {
	app := quietServeApp()
	app.RegisterBattery(&lcBattery{stubPlugin: stubPlugin{name: "lifecycle-panic"}, onStop: func(context.Context) error { panic("battery OnStop boom") }})
	mustInit(t, app)
	err, panicked := runCapturingPanic(func() error { return app.Shutdown(context.Background()) })
	wantTruef(t, panicked == nil, "SECURITY: [battery-stop-panic] a battery OnStop panic escaped App.Shutdown (panic: %v)", panicked)
	wantErrContains(t, err, "panick")
}

func TestLifecycle_HooksRunInOrder(t *testing.T) {
	app := bareApp()
	var log []string
	app.OnStart(func(context.Context) error { log = append(log, "start1"); return nil })
	app.OnStart(func(context.Context) error { log = append(log, "start2"); return nil })
	app.OnStop(func() error { log = append(log, "stop1"); return nil })
	app.OnStop(func() error { log = append(log, "stop2"); return nil })
	mustf(t, app.runStartHooks(), "start hooks")
	mustf(t, app.Shutdown(context.Background()), "stop")
	// Starts in order, stops in reverse order.
	wantTruef(t, slices.Equal(log, []string{"start1", "start2", "stop2", "stop1"}), "log: got %v", log)
}

func TestLifecycle_StartHookErrorAborts(t *testing.T) {
	app := bareApp()
	var second atomic.Int32
	boom := errors.New("kaboom")
	app.OnStart(func(context.Context) error { return boom })
	app.OnStart(func(context.Context) error { second.Add(1); return nil })
	wantErrIs(t, app.runStartHooks(), boom)
	wantEq(t, second.Load(), int32(0))
}

func TestLifecycle_AddCronStopsScheduler(t *testing.T) {
	app := bareApp()
	s := cron.NewScheduler()
	must(t, s.Register(cron.CronJob{Name: "noop", Spec: "* * * * *", Run: okCheck}))
	app.AddCron(s)
	mustf(t, app.runStartHooks(), "start")
	time.Sleep(10 * time.Millisecond) // Let the scheduler's goroutine enter its loop before stopping.
	mustf(t, waitDone(t, runAsync(func() error { return app.Shutdown(context.Background()) }), 2*time.Second, "scheduler stop"), "stop")
}

func TestLifecycle_AddQueueStartsAndStops(t *testing.T) {
	app := bareApp()
	q := &fakeStartStop{}
	app.AddQueue(q)
	mustf(t, app.runStartHooks(), "start")
	wantEq(t, q.starts.Load(), int32(1))
	mustf(t, app.Shutdown(context.Background()), "stop")
	wantEq(t, q.closes.Load(), int32(1))
}

func TestLifecycle_StartContextCancelledByStop(t *testing.T) {
	app := bareApp()
	cancelled := make(chan struct{})
	app.OnStart(func(ctx context.Context) error { go func() { <-ctx.Done(); close(cancelled) }(); return nil })
	must(t, app.runStartHooks())
	must(t, app.Shutdown(context.Background()))
	waitClosed(t, cancelled, time.Second, "start context not cancelled within 1s of Stop")
}

func TestLifecycle_StopIdempotent(t *testing.T) {
	app := bareApp()
	must(t, app.runStartHooks())
	must(t, app.Shutdown(context.Background()))
	mustf(t, app.Shutdown(context.Background()), "second Stop")
}

// A recovered module panic logs where it happened and the scrubbed panic value
// with its type to the operator log. GOTRACEBACK prints nothing for a panic
// that was recovered, so the stack must reach the log or the error names a
// panic nobody can find. The panic value stays out of the returned error.
func TestModulePanicLogsStack(t *testing.T) {
	buf := withDefaultLogger(t)
	bm := NewBatteryManager()
	_ = bm.Register(&panicBattery{name: "panicky"})
	err := bm.InitAll(&App{})
	wantErr(t, err, "a panicking Init returned no error")
	checkNotContains(t, err.Error(), "GOTRACEBACK")
	checkNotContains(t, err.Error(), "init kaboom")
	for _, want := range []string{"panicBattery).Init", "init kaboom", "panic_type=string"} {
		checkContains(t, buf.String(), want)
	}
}

// startPanicBattery panics in OnStart.
type startPanicBattery struct{ countBattery }

func (*startPanicBattery) OnStart(context.Context) error { panic("start kaboom") }
func (*startPanicBattery) OnStop(context.Context) error  { return nil }

// The stack goes to the App's logger, the destination WithLogger chose,
// not to slog.Default: an app that routes its logs elsewhere would
// otherwise lose the only record of where a module panicked.
func TestModulePanicLogsToAppLogger(t *testing.T) {
	deflt := withDefaultLogger(t)
	own, ownLog := newTextLogger()
	app := NewApp(WithLogger(ownLog))
	_ = app.Batteries.Register(&panicBattery{name: "panicky"})
	wantErr(t, app.Batteries.InitAll(app))
	checkContains(t, own.String(), "panicBattery).Init")
	plug, plugLog := newTextLogger()
	plugged := NewApp(WithLogger(plugLog))
	_ = plugged.Plugins.Register(&panicBattery{name: "panicky-plugin"})
	wantErr(t, plugged.Plugins.InitAll(plugged))
	checkContains(t, plug.String(), "panicBattery).Init")
	starter := NewApp(WithLogger(ownLog))
	_ = starter.Batteries.Register(&startPanicBattery{countBattery{name: "starter"}})
	must(t, starter.Batteries.InitAll(starter))
	wantErr(t, starter.Batteries.StartAll(context.Background()))
	checkContains(t, own.String(), "startPanicBattery).OnStart")
	checkNotContains(t, deflt.String(), "recovered panic")
}

// locatedHandler is a slog handler that says where its records land, the
// way battery/log's default file sink does.
type locatedHandler struct {
	slog.Handler
	where string
}

func (h locatedHandler) LogLocation() string { return h.where }

// The error says where the stack went. battery/log writes it to a file
// under the OS state dir, not to the terminal, so "its stack is logged"
// sent a developer whose boot died looking at stderr for a record that
// sat in ~/.local/state/<app>/server.log.
func TestModulePanicNamesLogFile(t *testing.T) {
	var buf bytes.Buffer
	const where = "/state/Shop/server.log"
	initPanic := func(h slog.Handler) error {
		a := NewApp(WithLogger(slog.New(h)))
		_ = a.Batteries.Register(&panicBattery{name: "panicky"})
		return a.Batteries.InitAll(a)
	}
	wantErrContains(t, initPanic(locatedHandler{slog.NewTextHandler(&buf, nil), where}), where)
	checkContains(t, buf.String(), "panicBattery).Init")
	err := initPanic(slog.NewTextHandler(&buf, nil))
	wantErr(t, err)
	checkNotContains(t, err.Error(), "logged to")
	// The location is quoted: a path or custom handler carrying terminal controls must not write them live into the boot error.
	err = initPanic(locatedHandler{slog.NewTextHandler(&buf, nil), "/state/\x1b[2J\nok/server.log"})
	wantErr(t, err)
	checkFalsef(t, strings.ContainsAny(err.Error(), "\x1b\n"), "the boot error carries a live control byte: %q", err)
}

type badStringer struct{}

func (badStringer) String() string { panic(badStringer{}) }

// StopAll continues stopping remaining batteries even when an earlier battery
// panics with a cyclic value or a panicking fmt.Stringer.
func TestBatteryStopAllSurvivesFormattingPanic(t *testing.T) {
	cyclic := map[string]any{}
	cyclic["self"] = cyclic
	for name, val := range map[string]any{"cyclic-map": cyclic, "panicking-stringer": badStringer{}} {
		t.Run(name, func(t *testing.T) {
			_, logger := newTextLogger()
			app := NewApp(WithLogger(logger))
			var secondStopped bool
			_ = app.Batteries.Register(&lcBattery{stubPlugin: stubPlugin{name: "a-second"}, onStop: func(context.Context) error { secondStopped = true; return nil }})
			_ = app.Batteries.Register(&lcBattery{stubPlugin: stubPlugin{name: "z-first"}, onStop: func(context.Context) error { panic(val) }})
			must(t, app.Batteries.InitAll(app))
			wantErr(t, app.Batteries.StopAll(context.Background()), "expected error from panicking OnStop")
			wantTrue(t, secondStopped, "StopAll aborted before stopping remaining battery")
		})
	}
}

type renderFailureTB struct {
	testing.TB
	messages []string
}

func (t *renderFailureTB) Errorf(format string, args ...any) {
	t.messages = append(t.messages, fmt.Sprintf(format, args...))
}

type hiddenRenderFailure struct{}

func (hiddenRenderFailure) Render() render.HTML           { panic("sidebar exploded") }
func (hiddenRenderFailure) RenderError(error) render.HTML { return "normal-looking fallback" }

func TestHarnessReportsRecoveredRenderPanic(t *testing.T) {
	logs := withDefaultLogger(t)
	app := bareApp()
	app.Router().Get("/broken", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := component.SafeRenderCtx(r.Context(), hiddenRenderFailure{})
		fmt.Fprint(w, body)
	}))
	app.Router().Get("/healthy", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "healthy") }))
	reporter := &renderFailureTB{TB: t}
	harness := TestHarness(reporter, app)
	harness.Get("/healthy")
	wantEq(t, len(reporter.messages), 0)
	for _, request := range []func() *TestResponse{
		func() *TestResponse { return harness.Get("/broken") },
		func() *TestResponse { return harness.AsUser("alice").Request("GET", "/broken", nil).Execute() },
	} {
		reporter.messages = nil
		response := request()
		wantEq(t, response.Status(), 200)
		wantEq(t, response.Body(), "normal-looking fallback")
		wantEq(t, len(reporter.messages), 1)
		wantContains(t, reporter.messages[0], "hiddenRenderFailure: sidebar exploded")
	}
	for _, want := range []string{"level=ERROR", "stack=", "hiddenRenderFailure.Render"} {
		wantContains(t, logs.String(), want)
	}
}

func mountSite(name string, reg func(*app.App), opts ...AppOption) *App {
	site := app.NewApp(name)
	reg(site)
	return bareApp(opts...).Mount(uihost.New(site))
}

func doNavRequest(t *testing.T, srv *httptest.Server, path string, cookies []*http.Cookie, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	must(t, err)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := srv.Client().Do(req)
	must(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	must(t, err)
	return resp, string(body)
}

func TestPlainRouterRenderPanicStatus(t *testing.T) {
	srv := httptest.NewServer(mountSite("panic-status", func(site *app.App) {
		site.Register("/broken", hiddenRenderFailure{}, nil, app.InterceptFrom("/healthy", app.ScreenDrawer))
		site.Register("/healthy", healthyRenderStatus{}, nil)
	}).Router())
	defer srv.Close()
	for _, tc := range []struct {
		mode string
		hdrs map[string]string
	}{
		{"full", nil},
		{"navigate", map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/healthy"}},
		{"intercept", map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/healthy", "X-Gofastr-Intercept": "1"}},
		{"fills", map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/healthy", "X-Gofastr-Fills": "2"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			resp, body := doNavRequest(t, srv, "/broken", nil, tc.hdrs)
			checkEq(t, resp.StatusCode, http.StatusInternalServerError)
			checkFalse(t, tc.mode == "intercept" && resp.Header.Get("X-Gofastr-Overlay") == "", "intercept mode answered without X-Gofastr-Overlay")
			checkContains(t, body, "normal-looking fallback")
		})
	}
	resp, _ := doNavRequest(t, srv, "/healthy", nil, nil)
	wantEq(t, resp.StatusCode, http.StatusOK)
}

type healthyRenderStatus struct{}

func (healthyRenderStatus) Render() render.HTML { return "healthy" }

func TestPlainRouterLayoutRenderPanicStatus(t *testing.T) {
	srv := httptest.NewServer(mountSite("layout-status", func(site *app.App) {
		aside := app.NewOutlet("aside", app.OutletOptions{Deferred: true, Loading: &app.Loading{Show: app.LoadingComponent("loading")}})
		shell := app.NewLayout("shell", app.LayoutSpec{Outlets: []*app.Outlet{aside}}, func(_ context.Context, tree *app.LayoutTree) render.HTML {
			return render.Join(tree.Primary(), tree.Place(aside))
		})
		site.SetDefaultLayout(shell)
		site.RegisterScreen(app.NewScreen("/broken", healthyRenderStatus{}).Fill(aside, hiddenRenderFailure{}), nil)
		site.Register("/healthy", healthyRenderStatus{}, nil)
	}).Router())
	defer srv.Close()
	// Obtain a real session so a part reaches rendering rather than the dead-session reset.
	page, _ := doNavRequest(t, srv, "/healthy", nil, nil)
	for _, tc := range []struct {
		mode string
		hdrs map[string]string
	}{
		{"full", nil},
		{"envelope", map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/healthy", "X-Gofastr-Fills": "2"}},
		{"part", map[string]string{"X-Gofastr-Navigate": "1", "X-Gofastr-From": "/healthy", "X-Gofastr-Fills": "2", "X-Gofastr-Part": "l:shell#aside"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			resp, body := doNavRequest(t, srv, "/broken", page.Cookies(), tc.hdrs)
			checkTruef(t, resp.StatusCode == http.StatusInternalServerError, "recovered outlet panic status = %d, want 500; body %s", resp.StatusCode, body)
			checkFalse(t, tc.mode == "envelope" && resp.Header.Get("X-Gofastr-Envelope") != "2", "request did not exercise fills envelope")
		})
	}
}

func TestAllowRenderPanicsIsolationAndCleanup(t *testing.T) {
	plain := mountSite("intentional-panic", func(s *app.App) { s.Register("/broken", hiddenRenderFailure{}, nil) }).Router()
	check := func(t *testing.T, handler http.Handler, want int) {
		t.Helper()
		rr := serveReq(t, handler, http.MethodGet, "/broken", nil)
		wantStatus(t, rr, want)
		wantContains(t, rr.Body.String(), "normal-looking fallback")
	}
	var exempt http.Handler
	t.Run("parallel", func(t *testing.T) {
		t.Run("intentional", func(t *testing.T) {
			t.Parallel()
			exempt = testkit.AllowRenderPanics(t, plain)
			check(t, exempt, http.StatusOK)
		})
		t.Run("ordinary", func(t *testing.T) { t.Parallel(); check(t, plain, http.StatusInternalServerError) })
	})
	// Cleanup revokes even a wrapper retained after its owning test finishes.
	check(t, exempt, http.StatusInternalServerError)
}

// retiredFixtureSet is shaped like the shipped table: one breaking note
// retiring a class and a data-fui-* attribute plus an attribute family
// (the trailing "-" retires every extension).
func retiredFixtureSet() *retired.Set {
	note := &names.Note{Version: "v9.0.0", Change: "the ui-button class is gone"}
	return retired.New([]names.Entry{{Kind: "class", Name: "ui-button", Note: note}, {Kind: "attr", Name: "data-fui-signal", Note: note}, {Kind: "attr", Name: "data-fui-toggle-", Note: note}})
}

// retiredScreen renders its markup at run time: the classes and
// attribute names reach the page through Sprintf, exactly the shapes a
// source scan cannot see but a rendered response can.
type retiredScreen struct{ kind, attr, value string }

func (s retiredScreen) Render() render.HTML {
	if s.kind == "" {
		return render.HTML(`<button class="fui-button" data-fui-comp="ui-sidebar">ok</button>`)
	}
	return render.HTML(fmt.Sprintf(`<div class="ui-%s %s-x" DATA-%s="%s">old</div>`, s.kind, s.kind, s.attr, s.value))
}

func retiredHarness(t *testing.T, s retiredScreen) (*TestApp, *renderFailureTB) {
	t.Helper()
	retired.UseForTest(t, retiredFixtureSet())
	reporter := &renderFailureTB{TB: t}
	return TestHarness(reporter, mountSite("retired-check", func(site *app.App) { site.Register("/", s, nil) })), reporter
}

func TestHarnessReportsRetiredMarkup(t *testing.T) {
	harness, reporter := retiredHarness(t, retiredScreen{kind: "button", attr: "fui-signal", value: "s"})
	resp := harness.Get("/")
	wantEq(t, resp.Status(), 200)
	wantContains(t, resp.Body(), `class="ui-button`)
	want := []string{
		`GET /: retired markup: class "ui-button" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
		`GET /: retired markup: attr "DATA-fui-signal" (v9.0.0: the ui-button class is gone); run gofastr upgrade`,
	}
	wantTruef(t, slices.Equal(reporter.messages, want), "harness reports = %q, want %q", reporter.messages, want)
}

func TestHarnessSilentOnMigratedMarkup(t *testing.T) {
	harness, reporter := retiredHarness(t, retiredScreen{})
	harness.Get("/")
	wantEq(t, len(reporter.messages), 0)
}

// The SPA-nav partial of the same screen is scanned too.
func TestHarnessScansNavPartials(t *testing.T) {
	harness, reporter := retiredHarness(t, retiredScreen{kind: "button", attr: "fui-signal", value: "s"})
	harness.Request("GET", "/", nil).WithHeader("X-Gofastr-Navigate", "1").WithHeader("X-Gofastr-From", "/x").Execute()
	wantFalse(t, len(reporter.messages) == 0, "navigation partial was not scanned")
	for _, m := range reporter.messages {
		wantTruef(t, strings.Contains(m, "ui-button") || strings.Contains(m, "DATA-fui-signal"), "unexpected report: %s", m)
	}
}

// Island RPC answers, widget chrome and widget state are app-router
// routes like any page: an island that renders a
// retired class only after a click is reported, as an HTML
// fragment or as a JSON signal value. WithoutDefaultMiddleware does
// not opt out. (A real widget is not mounted here: core-ui/widget's
// registry is process-global, and every later page in this package
// would SSR its chrome.)
func TestHarnessScansIslandResponses(t *testing.T) {
	retired.UseForTest(t, retiredFixtureSet())
	app := bareApp()
	app.Router().Post("/api/island", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<ul class="ui-%s"><li>row</li></ul>`, "button")
	}))
	app.Router().Post("/api/signal", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"list":"<li data-%s=\"x\">row</li>"}`, "fui-signal")
	}))
	reporter := &renderFailureTB{TB: t}
	harness := TestHarness(reporter, app)
	for _, c := range []struct{ method, path, want string }{
		{"POST", "/api/island", `POST /api/island: retired markup: class "ui-button"`},
		{"POST", "/api/signal", `POST /api/signal: retired markup: attr "data-fui-signal"`},
	} {
		reporter.messages = nil
		wantEq(t, harness.Request(c.method, c.path, nil).Execute().Status(), 200)
		checkTruef(t, slices.ContainsFunc(reporter.messages, func(m string) bool { return strings.HasPrefix(m, c.want) }), "%s %s: reports = %q, want one starting %q", c.method, c.path, reporter.messages, c.want)
	}
}

// The harness reads the shipped retired table, once, and uihost's own
// page shell (runtime injection, layout markers) carries nothing it
// retires. Whether the kit's components and widget chrome are clean is
// framework/gallery's retired_markup_test.go, which renders all of them.
func TestHarnessUsesShippedTable(t *testing.T) {
	retired.ResetForTest(t)
	reporter := &renderFailureTB{TB: t}
	wantEq(t, TestHarness(reporter, mountSite("retired-kit-check", func(s *app.App) { s.Register("/", kitChromeScreen{}, nil) })).Get("/").Status(), 200)
	wantEq(t, retired.Loads(), 1)
	wantEq(t, len(reporter.messages), 0)
}

// End to end through the real uihost handler: under ProductionScan
// (and with GOFASTR_DEV unset), serving a page that carries retired
// markup loads the table zero times. The guard is proven by the
// tests above, which load it exactly once for the same page.
func TestProductionScanServesWithoutLoad(t *testing.T) {
	retired.ResetForTest(t)
	t.Setenv("GOFASTR_DEV", "")
	r := mountSite("retired-prod", func(s *app.App) { s.Register("/", retiredScreen{kind: "button", attr: "fui-signal", value: "s"}, nil) }).Router()
	rec := serveReq(t, retired.ProductionScan(t, r), http.MethodGet, "/", nil)
	wantStatus(t, rec, http.StatusOK)
	wantContains(t, rec.Body.String(), `class="ui-button`)
	wantEq(t, retired.Loads(), 0)
}

// kitChromeScreen composes real kit primitives, not raw markup, so the
// page body is what the design system itself emits.
type kitChromeScreen struct{}

func (kitChromeScreen) Render() render.HTML {
	return html.Div(html.DivConfig{}, html.Heading(html.HeadingConfig{Level: 1}, render.Text("Kit page")), html.Paragraph(html.TextConfig{}, render.Text("composed from core-ui/html")))
}

func wsCfg(closeTimeout time.Duration) stream.WSConfig {
	return stream.WSConfig{CheckOrigin: func(*http.Request) bool { return true }, CloseTimeout: closeTimeout}
}

func wsDrainHandler(returned chan<- struct{}, closeTimeout time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		c, err := stream.Upgrade(w, r, wsCfg(closeTimeout))
		if err != nil {
			return
		}
		go func() {
			for {
				if _, err := c.Read(); err != nil {
					return
				}
			}
		}()
	}
}

func startWSDrain(t *testing.T, closeTimeout time.Duration) (*App, string, chan error, net.Conn, *bufio.Reader) {
	t.Helper()
	a, returned := bareApp(), make(chan struct{})
	a.Router().Get("/ws", wsDrainHandler(returned, closeTimeout))
	addr, done := startStreamApp(t, a)
	conn, br := wsHandshake(t, addr, "/ws")
	<-returned
	settleAfterHandler()
	return a, addr, done, conn, br
}

// Shutdown closed the connections sitting in StateNew, then waited on
// the WebSocket close handshakes, then called Server.Shutdown. The
// listener was still accepting during that wait, so a connection that
// arrived then sat in StateNew and Server.Shutdown spared it for five
// seconds (go.dev/issue/22682), the stall the first close removed.
func TestShutdownClosesNewConnAcceptedDuringStreamEnd(t *testing.T) {
	a, addr, done, conn, br := startWSDrain(t, 1500*time.Millisecond)
	started := time.Now()
	shut := runAsync(func() error { return shutdownWithTimeout(a, 10*time.Second) })
	// The close frame means endAll is running and waiting on this peer.
	mustf(t, err2(readWSCloseCode(conn, br, 3*time.Second)), "no close frame from the drain")
	late, err := net.Dial("tcp", addr)
	mustf(t, err, "the listener was already closed during endAll; the test cannot reach the window")
	defer late.Close()
	mustf(t, <-shut, "Shutdown")
	wantFalsef(t, time.Since(started) > 3500*time.Millisecond, "Shutdown took %v; waited on a connection accepted during stream end", time.Since(started))
	_ = late.SetReadDeadline(time.Now().Add(time.Second))
	wantErr(t, err2(late.Read(make([]byte, 1))), "the late connection is still open after Shutdown")
	<-done
}

// Shutdown promises "safe to call multiple times; subsequent calls are
// no-ops", but a second call found the server already detached and went
// straight to stopping batteries: sequentially every OnStop ran twice,
// and concurrently (a signal handler plus a deferred Shutdown) the second
// caller closed batteries under requests the first was still draining
// (2026-10-27 S3).
func TestShutdownRunsOnce(t *testing.T) {
	app := bareApp()
	var stops atomic.Int32
	app.RegisterBattery(&lcBattery{stubPlugin: stubPlugin{name: "stop-counter"}, onStop: func(context.Context) error { stops.Add(1); return nil }})
	release, inFlight := make(chan struct{}), make(chan struct{})
	app.Router().Get("/slow", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { close(inFlight); <-release; w.WriteHeader(http.StatusOK) }))
	addr, done := startForTest(t, app)
	_, br := dialRaw(t, addr, "GET /slow HTTP/1.1\r\nHost: test\r\n\r\n")
	<-inFlight
	first := runAsync(func() error { return shutdownWithTimeout(app, 10*time.Second) })
	waitDetached(t, app)
	second := runAsync(func() error { return shutdownWithTimeout(app, 10*time.Second) })
	select {
	case <-second:
		t.Fatal("a concurrent Shutdown returned while the first was still draining a request")
	case <-time.After(300 * time.Millisecond):
	}
	wantEq(t, stops.Load(), int32(0))
	close(release)
	wantHTTP200Line(t, br)
	for _, ch := range []chan error{first, second} {
		mustf(t, waitDone(t, ch, 5*time.Second, "Shutdown"), "Shutdown")
	}
	<-done
	mustf(t, app.Shutdown(context.Background()), "a later Shutdown")
	wantEq(t, stops.Load(), int32(1))
}

// A Shutdown called from inside the teardown (here an OnStop hook) waits
// on its own context, so it returns at its deadline instead of waiting
// forever on the teardown it is part of.
func TestShutdownFromStopHookIsBounded(t *testing.T) {
	app := bareApp()
	inner := make(chan error, 1)
	app.OnStop(func() error { inner <- shutdownWithTimeout(app, 100*time.Millisecond); return nil })
	_, done := startForTest(t, app)
	_ = waitDone(t, runAsync(func() error { return app.Shutdown(context.Background()) }), 5*time.Second, "Shutdown")
	wantErrIs(t, <-inner, context.DeadlineExceeded)
	<-done
}

// waitDetached waits until a Shutdown has taken the server, so the
// drain is under way.
func waitDetached(t *testing.T, app *App) {
	t.Helper()
	wantTrue(t, pollUntil(5*time.Second, 5*time.Millisecond, func() bool {
		app.serverMu.Lock()
		defer app.serverMu.Unlock()
		return app.server == nil
	}), "Shutdown never took the server")
}

// hijackHook is a ResponseWriter whose Hijack runs before first, the
// way a drain can land between a stream joining the open set and its
// connection being handed back.
type hijackHook struct {
	http.ResponseWriter
	before func()
	conn   net.Conn
}

func (h *hijackHook) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.before()
	return h.conn, bufio.NewReadWriter(bufio.NewReader(h.conn), bufio.NewWriter(h.conn)), nil
}

// A drain that ran after Hijack joined the set, but before the
// connection was recorded, found nothing to close and finished; the
// hijack then handed the handler a live connection outside shutdown.
// A connection that arrives after its stream was ended is closed and
// the hijack refused.
func TestHijackAfterEndIsClosed(t *testing.T) {
	a := &App{}
	server, client := net.Pipe()
	defer client.Close()
	w := &hijackHook{ResponseWriter: httptest.NewRecorder(), conn: server, before: func() { a.streams.endAll(context.Background()) }}
	var hijackErr error
	var got net.Conn
	h := a.endStreamsOnShutdown(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		got, _, hijackErr = http.NewResponseController(w).Hijack()
	}))
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ws", nil))
	wantErrIs(t, hijackErr, errDraining)
	wantTrue(t, got == nil, "hijack returned non-nil conn")
	_ = client.SetReadDeadline(time.Now().Add(time.Second))
	_, err := client.Read(make([]byte, 1))
	wantTruef(t, errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe), "the late connection is still open: %v", err)
}

// An HTTP/2 event stream joins the set when it flushes; a Hijack it then
// tries fails (HTTP/2 has none) and must not take the stream back out:
// the drain would then never end it.
func TestFailedHijackKeepsStream(t *testing.T) {
	a := &App{}
	var ctxErr error
	h := a.endStreamsOnShutdown(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_ = http.NewResponseController(w).Flush()
		checkErr(t, err3(http.NewResponseController(w).Hijack()), "the recorder hijacked")
		a.streams.endAll(context.Background())
		ctxErr = r.Context().Err()
	}))
	serveReq(t, h, http.MethodGet, "/events", nil)
	wantErr(t, ctxErr, "the drain did not end an event stream whose hijack failed")
}

// flushErrWriter reports a flush failure, as an HTTP/2 stream the
// client reset does.
type flushErrWriter struct {
	http.ResponseWriter
	err error
}

func (f *flushErrWriter) FlushError() error { return f.err }

// The wrapper's void Flush hid FlushError from ResponseController, so a
// stream never learned its client had reset it.
func TestFlushErrorPassesThrough(t *testing.T) {
	a, reset := &App{}, errors.New("stream reset")
	var got error
	h := a.endStreamsOnShutdown(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		got = http.NewResponseController(w).Flush()
	}))
	h.ServeHTTP(&flushErrWriter{ResponseWriter: httptest.NewRecorder(), err: reset}, httptest.NewRequest(http.MethodGet, "/events", nil))
	wantErrIs(t, got, reset)
}

// A WebSocket whose peer never answers the close frame held its TCP
// connection and read loop for the whole WSConfig.CloseTimeout after
// Shutdown stopped waiting, under batteries already torn down. What is
// still open when the budget ends is closed.
func TestUnackedCloseIsForced(t *testing.T) {
	a := bareApp()
	a.Router().Get("/ws", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = stream.Upgrade(w, r, wsCfg(time.Minute)) }))
	addr, done := startStreamApp(t, a)
	conn, br := wsHandshake(t, addr, "/ws")
	shutdownFast(t, a, done)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	mustf(t, err2(io.Copy(io.Discard, br)), "connection still open after Shutdown returned")
}

// A WebSocket handed over after its stream was ended (Upgrade's hook
// runs after the hijack) closes with 1001 at once.
func TestLateWebSocketClosed(t *testing.T) {
	ln := listenTCP(t)
	opened := make(chan *stream.WebSocketConn, 1)
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := stream.Upgrade(w, r, wsCfg(50*time.Millisecond)); err == nil {
			opened <- c
		}
	}))
	conn, br := wsHandshake(t, ln.Addr().String(), "/ws")
	l := &longLived{cancel: func() {}, set: &openStreams{}}
	l.end()
	l.setWS(<-opened)
	code, err := readWSCloseCode(conn, br, 2*time.Second)
	mustf(t, err, "no close frame for a WebSocket handed over after the end")
	wantEq(t, code, shutdownCloseCode)
}

// startStreamApp starts a on a loopback port and returns its address and
// the channel Start's result arrives on.
func startStreamApp(t *testing.T, a *App) (string, chan error) {
	t.Helper()
	a.Config.DisableSignalHandling = true
	return startForTest(t, a)
}

func shutdownFastWithin(t *testing.T, a *App, done chan error, maxDur time.Duration) {
	t.Helper()
	started := time.Now()
	mustf(t, shutdownWithTimeout(a, 5*time.Second), "Shutdown")
	wantFalsef(t, time.Since(started) > maxDur, "Shutdown took %v; the drain waited on an open stream", time.Since(started))
	<-done
}

// shutdownFast shuts a down and fails when the drain took long enough to
// mean it waited on an open stream.
func shutdownFast(t *testing.T, a *App, done chan error) {
	t.Helper()
	shutdownFastWithin(t, a, done, 3*time.Second)
}

// wsHandshake dials addr and completes a WebSocket handshake on path.
func wsHandshake(t *testing.T, addr, path string) (net.Conn, *bufio.Reader) {
	t.Helper()
	var key [16]byte
	_, _ = rand.Read(key[:])
	req := "GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + base64.StdEncoding.EncodeToString(key[:]) + "\r\nSec-WebSocket-Version: 13\r\n\r\n"
	conn, br := dialRaw(t, addr, req)
	resp, err := http.ReadResponse(br, nil)
	wantFalsef(t, err != nil || resp.StatusCode != http.StatusSwitchingProtocols, "handshake: %v %v", resp, err)
	return conn, br
}

// A WebSocket is a hijacked connection: Server.Shutdown neither waits
// for it nor closes it, so it outlived Shutdown and kept a handler
// working against stopped batteries. Shutdown closes a core/stream
// connection with 1001, going away, even after the handler that opened
// it returned.
func TestShutdownClosesWebSocket(t *testing.T) {
	a, _, done, conn, br := startWSDrain(t, 0)
	got := make(chan uint16, 1)
	go func() { code, _ := readWSCloseCode(conn, br, 4*time.Second); got <- code }()
	shutdownFast(t, a, done)
	wantEq(t, <-got, shutdownCloseCode)
}

// A handler that hijacks by hand gets no close frame, but its connection
// is closed: nothing keeps serving past Shutdown.
func TestShutdownClosesHijackedConn(t *testing.T) {
	a := bareApp()
	a.Router().Get("/raw", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: x-raw\r\nConnection: Upgrade\r\n\r\n")
		_ = rw.Flush()
		go func() { _, _ = io.Copy(io.Discard, conn) }()
	}))
	addr, done := startStreamApp(t, a)
	conn, br := dialRaw(t, addr, "GET /raw HTTP/1.1\r\nHost: test\r\nUpgrade: x-raw\r\nConnection: Upgrade\r\n\r\n")
	resp, err := http.ReadResponse(br, nil)
	wantFalsef(t, err != nil || resp.StatusCode != http.StatusSwitchingProtocols, "upgrade: %v %v", resp, err)
	shutdownFast(t, a, done)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	wantErrIs(t, err2(br.ReadByte()), io.EOF)
}

// The island bus (/__gofastr/sse) is an event stream like any other:
// Shutdown does not wait out its deadline on an open tab.
func TestShutdownEndsIslandBus(t *testing.T) {
	a, host := bareApp(), uihost.New(app.NewApp("bus"))
	a.Mount(host)
	sess := host.CreateSession()
	addr, done := startStreamApp(t, a)
	_, br := dialRaw(t, addr, "GET /__gofastr/sse?session="+sess.ID+" HTTP/1.1\r\nHost: 127.0.0.1\r\nAccept: text/event-stream\r\nCookie: gofastr-session="+sess.Token+"\r\n\r\n")
	wantHTTP200Line(t, br)
	shutdownFast(t, a, done)
}

// A hijack once the drain has ended the others is refused: a connection
// taken over then would outlive Shutdown.
func TestUpgradeDuringDrainRefused(t *testing.T) {
	a := &App{}
	a.streams.endAll(context.Background())
	var hijackErr error
	h := a.endStreamsOnShutdown(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _, hijackErr = http.NewResponseController(w).Hijack() }))
	serveReq(t, h, http.MethodGet, "/ws", nil)
	wantErrIs(t, hijackErr, errDraining)
}

// A stream is a stream because the handler answers with one, not because
// the client asked: curl -N sends Accept: */* and still gets an event
// stream, which must not hold the drain.
func TestStreamWithoutAcceptEnds(t *testing.T) {
	a := bareApp()
	a.Router().Get("/events", sseHangHandler("text/event-stream; charset=utf-8"))
	addr, done := startStreamApp(t, a)
	conn, br := dialRaw(t, addr, "GET /events HTTP/1.1\r\nHost: test\r\nAccept: */*\r\n\r\n")
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	wantHTTP200Line(t, br)
	shutdownFast(t, a, done)
}

// A JSON GET whose Accept lists text/event-stream (here at q=0) is an
// ordinary request: Shutdown drains it, it does not cancel it.
func TestJSONGetDrainsNormally(t *testing.T) {
	a := &App{}
	var ctxErr error
	h := a.endStreamsOnShutdown(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.streams.endAll(context.Background())
		ctxErr = r.Context().Err()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	serveReq(t, h, http.MethodGet, "/api/items", nil, withHeader("Accept", "application/json, text/event-stream;q=0"))
	mustf(t, ctxErr, "a JSON GET was cancelled by the drain")
}

// A WebSocket leaves the open set when its connection closes, not when
// its handler returns, and not never: a long-running server must not
// keep every connection it ever served.
func TestClosedWebSocketLeavesSet(t *testing.T) {
	a := bareApp()
	opened, returned := make(chan *stream.WebSocketConn, 1), make(chan struct{})
	a.Router().Get("/ws", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(returned)
		if c, err := stream.Upgrade(w, r, wsCfg(50*time.Millisecond)); err == nil {
			opened <- c
		}
	}))
	addr, done := startStreamApp(t, a)
	t.Cleanup(func() { shutdownFast(t, a, done) })
	wsHandshake(t, addr, "/ws")
	c := <-opened
	<-returned
	settleAfterHandler()
	wantEq(t, openCount(a), 1)
	_ = c.Close()
	wantTruef(t, pollUntil(2*time.Second, 5*time.Millisecond, func() bool { return openCount(a) == 0 }), "open set still holds %d after the connection closed", openCount(a))
}

// settleAfterHandler gives the middleware around a handler that just
// returned time to finish its own deferred work, so a test sees the
// state a long-lived connection is in once its handler is long gone.
func settleAfterHandler() { time.Sleep(100 * time.Millisecond) }

func openCount(a *App) int {
	a.streams.mu.Lock()
	defer a.streams.mu.Unlock()
	return len(a.streams.open)
}

// TestStart_BindFailureRunsShutdown pins the cleanup contract: when
// ListenAndServe fails (the canonical case being the port already in use),
// Start must still drain, running OnStop hooks and cancelling the lifecycle
// context, instead of returning early and leaking every worker, cron, and
// queue an earlier start phase spawned.
func TestStart_BindFailureRunsShutdown(t *testing.T) {
	// Pin bind-FAILURE contract: disable worktree isolation so Start cannot remap the occupied port.
	t.Setenv("GOFASTR_ISOLATION", "off")
	ln := listenTCP(t)
	app := NewApp()
	var output bytes.Buffer
	app.startupOutput = &output
	var stopRan atomic.Bool
	app.OnStop(func() error { stopRan.Store(true); return nil })
	wantErr(t, waitDone(t, runAsync(func() error { return app.Start(ln.Addr().String()) }), 3*time.Second, "Start after bind failure"), "Start on an occupied port should return an error")
	checkTrue(t, stopRan.Load(), "bind failure did not run OnStop hooks — Shutdown was skipped (leak)")
	checkEq(t, output.Len(), 0)
	app.serverMu.Lock()
	ctx := app.appCtx
	app.serverMu.Unlock()
	if ctx != nil {
		checkTrue(t, ctx.Err() != nil, "lifecycle context not cancelled after bind failure")
	}
}

func TestParseCgroupMemoryLimit(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
		ok   bool
	}{
		{"max\n", 0, false},
		{"", 0, false},
		{"not-a-number", 0, false},
		{"1048576\n", 0, false},
		{"9223372036854771712\n", 0, false},
		{"536870912\n", 536870912, true},
		{" 1073741824 ", 1073741824, true},
	}
	for _, tc := range cases {
		got, ok := parseCgroupMemoryLimit(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseCgroupMemoryLimit(%q) = (%d, %v), want (%d, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}
}

func untunedProcess(t *testing.T) {
	t.Helper()
	for _, key := range []string{"GOGC", "GOMEMLIMIT"} {
		t.Setenv(key, "")
		os.Unsetenv(key)
	}
	percent, limit := debug.SetGCPercent(goDefaultGCPercent), debug.SetMemoryLimit(math.MaxInt64)
	t.Cleanup(func() {
		debug.SetGCPercent(percent)
		debug.SetMemoryLimit(limit)
	})
}

func gcPercent() int {
	p := debug.SetGCPercent(goDefaultGCPercent)
	debug.SetGCPercent(p)
	return p
}

func TestProdMemoryPolicyCollectsAt50Percent(t *testing.T) {
	untunedProcess(t)
	configureProdRuntimeMemory()
	if got := gcPercent(); got != 50 {
		t.Errorf("GC percent on an untuned process = %d, deploy.md says 50", got)
	}
}

func TestProdMemoryLimitIs80PercentOfAContainerOf64MiBOrMore(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cgroups are Linux only")
	}
	files, membership := cgroupMemoryLimitFiles, cgroupMembershipFile
	t.Cleanup(func() { cgroupMemoryLimitFiles, cgroupMembershipFile = files, membership })
	cgroupMembershipFile = filepath.Join(t.TempDir(), "none")
	for _, tc := range []struct {
		container string
		want      int64
	}{
		{"1000000000\n", 800_000_000},
		{"67108864\n", 53_687_088},
		{"67108863\n", math.MaxInt64},
		{"max\n", math.MaxInt64},
	} {
		t.Run(strings.TrimSpace(tc.container), func(t *testing.T) {
			untunedProcess(t)
			file := filepath.Join(t.TempDir(), "memory.max")
			if err := os.WriteFile(file, []byte(tc.container), 0o600); err != nil {
				t.Fatal(err)
			}
			cgroupMemoryLimitFiles = []string{file}
			configureProdRuntimeMemory()
			if got := debug.SetMemoryLimit(-1); got != tc.want {
				t.Errorf("memory limit = %d in a container of %s, want %d", got, tc.container, tc.want)
			}
		})
	}
}

// A systemd unit's MemoryMax sits on the unit's own cgroup, which a container's
// root file does not show.
func TestProdMemoryLimitFollowsTheSystemdUnit(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("cgroups are Linux only")
	}
	files, membership, root := cgroupMemoryLimitFiles, cgroupMembershipFile, cgroupRoot
	t.Cleanup(func() { cgroupMemoryLimitFiles, cgroupMembershipFile, cgroupRoot = files, membership, root })
	for _, tc := range []struct {
		name, membership string
		limits           map[string]string
		want             int64
	}{
		{"unit", "0::/system.slice/app.service\n", map[string]string{"system.slice/app.service/memory.max": "268435456\n", "system.slice/memory.max": "max\n"}, 268435456 / 5 * 4},
		{"tighter slice", "0::/system.slice/app.service\n", map[string]string{"system.slice/app.service/memory.max": "1000000000\n", "system.slice/memory.max": "500000000\n"}, 400_000_000},
		{"cgroup v1", "3:cpu,cpuacct:/x\n5:memory:/system.slice/app.service\n", map[string]string{"memory/system.slice/app.service/memory.limit_in_bytes": "500000000\n"}, 400_000_000},
		{"below 64 MiB under a large slice", "0::/a.slice/app.service\n", map[string]string{"a.slice/app.service/memory.max": "1048576\n", "a.slice/memory.max": "1000000000\n"}, math.MaxInt64},
		{"no limit", "0::/system.slice/app.service\n", map[string]string{"system.slice/app.service/memory.max": "max\n"}, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			untunedProcess(t)
			cgroupRoot, cgroupMemoryLimitFiles = t.TempDir(), nil
			cgroupMembershipFile = filepath.Join(cgroupRoot, "membership")
			must(t, os.WriteFile(cgroupMembershipFile, []byte(tc.membership), 0o600))
			for name, body := range tc.limits {
				path := filepath.Join(cgroupRoot, name)
				must(t, os.MkdirAll(filepath.Dir(path), 0o700))
				must(t, os.WriteFile(path, []byte(body), 0o600))
			}
			configureProdRuntimeMemory()
			if got := debug.SetMemoryLimit(-1); got != tc.want {
				t.Errorf("memory limit = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestProdMemoryPolicyKeepsTheAppsOwnTuning(t *testing.T) {
	untunedProcess(t)
	const ownLimit = 3 << 30
	debug.SetGCPercent(200)
	debug.SetMemoryLimit(ownLimit)
	configureProdRuntimeMemory()
	if got := gcPercent(); got != 200 {
		t.Errorf("GC percent = %d after the app set 200", got)
	}
	if got := debug.SetMemoryLimit(-1); got != ownLimit {
		t.Errorf("memory limit = %d after the app set %d", got, int64(ownLimit))
	}

	debug.SetGCPercent(goDefaultGCPercent)
	t.Setenv("GOGC", "100")
	configureProdRuntimeMemory()
	if got := gcPercent(); got != goDefaultGCPercent {
		t.Errorf("GC percent = %d with GOGC=100 in the environment", got)
	}
}
