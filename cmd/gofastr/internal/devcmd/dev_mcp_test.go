package devcmd

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/cmd/gofastr/internal/clitest"
	"github.com/DonaldMurillo/gofastr/core/mcp"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/internal/devstate"
)

func init() {
	bridgePoll, bridgeWait, bridgeStart = 5*time.Millisecond, 2*time.Second, 200*time.Millisecond
}

// bridgeOwn are the tools the bridge has with or without an app.
var bridgeOwn = []string{
	"browser_act", "browser_audit", "browser_audit_ui", "browser_eval", "browser_open", "browser_page", "browser_screenshot", "browser_taste_profile", "dev_call", "dev_output", "dev_recipes", "dev_restart", "dev_status", "dev_verify",
}

// bridgeClient speaks the stdio protocol to a bridge.
type bridgeClient struct {
	t       *testing.T
	in      io.Writer
	answers chan map[string]any
	notes   chan string
}

func startBridge(t *testing.T, project string) *bridgeClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	b, err := newDevBridge(devstate.Dir(project), outW)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		served <- b.serve(context.Background(), inR)
		outW.Close()
	}()
	c := &bridgeClient{t: t, in: inW, answers: make(chan map[string]any, 10), notes: make(chan string, 10)}
	go func() {
		lines := bufio.NewScanner(outR)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			var msg map[string]any
			if json.Unmarshal(lines.Bytes(), &msg) != nil {
				t.Errorf("not a protocol line: %q", lines.Text())
			} else if method, ok := msg["method"].(string); ok {
				c.notes <- method
			} else {
				c.answers <- msg
			}
		}
		if err := lines.Err(); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		inW.Close()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("the bridge ended with %v when its client hung up", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the bridge outlived its client")
		}
	})
	c.ask("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	return c
}

func (c *bridgeClient) send(msg map[string]any) {
	c.t.Helper()
	msg["jsonrpc"] = "2.0"
	data, _ := json.Marshal(msg)
	if _, err := c.in.Write(append(data, '\n')); err != nil {
		c.t.Fatal(err)
	}
}

func (c *bridgeClient) initialized() {
	c.t.Helper()
	c.send(map[string]any{"method": "notifications/initialized"})
}

func (c *bridgeClient) ask(method string, params any) map[string]any {
	c.t.Helper()
	c.send(map[string]any{"id": 1, "method": method, "params": params})
	select {
	case msg := <-c.answers:
		return msg
	case <-time.After(10 * time.Second):
		c.t.Fatalf("no answer to %s", method)
		return nil
	}
}

func (c *bridgeClient) call(tool string, args map[string]any) (text string, isError bool) {
	c.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	msg := c.ask("tools/call", map[string]any{"name": tool, "arguments": args})
	result, ok := msg["result"].(map[string]any)
	if !ok {
		c.t.Fatalf("%s answered %v", tool, msg)
	}
	isError, _ = result["isError"].(bool)
	return result["content"].([]any)[0].(map[string]any)["text"].(string), isError
}

func (c *bridgeClient) tools() []string {
	c.t.Helper()
	var names []string
	for _, tool := range c.ask("tools/list", map[string]any{})["result"].(map[string]any)["tools"].([]any) {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	slices.Sort(names)
	return names
}

func (c *bridgeClient) awaitToolsChanged() {
	c.t.Helper()
	select {
	case got := <-c.notes:
		if got != "notifications/tools/list_changed" {
			c.t.Fatalf("notification %q", got)
		}
	case <-time.After(5 * time.Second):
		c.t.Fatal("no notifications/tools/list_changed")
	}
}

func newRecord(t *testing.T, project, addr string) *devstate.Recorder {
	t.Helper()
	r, err := devstate.NewRecorder(project, addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return r
}

// fakeApp serves an app's /mcp with the named tools; each counts its calls and answers its own name.
func fakeApp(t *testing.T, calls *atomic.Int32, names ...string) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer()
	for _, name := range names {
		if err := srv.RegisterTool(name, "about "+name, map[string]any{"type": "object"}, func(_ context.Context, p map[string]any) (any, error) {
			calls.Add(1)
			return mcp.ToolResult{Content: []mcp.Content{mcp.TextContent(name)}, Structured: p}, nil
		}, mcp.WithLaxArgs(), mcp.WithAnnotations(mcp.Annotations{DestructiveHint: mcp.Bool(true)})); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	app := httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return app
}

func appAddr(app *httptest.Server) string { return strings.TrimPrefix(app.URL, "http://") }

func TestBridgeAnswersWithoutADevServer(t *testing.T) {
	c := startBridge(t, t.TempDir())
	if got := c.tools(); !slices.Equal(got, bridgeOwn) {
		t.Fatalf("tools = %v", got)
	}
	if got, isErr := c.call("dev_status", nil); isErr || !strings.Contains(got, "Start `gofastr dev`") {
		t.Fatalf("dev_status = %s", got)
	}
}

func TestBridgeServesTheAppsTools(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "app_routes", "dev_status", "browser_eval", devstate.SessionTool)
	project := t.TempDir()
	c := startBridge(t, project)
	record := newRecord(t, project, appAddr(app))
	record.Started(1)

	select {
	case got := <-c.notes:
		t.Fatalf("%s reached a client that is not initialized", got)
	case <-time.After(100 * time.Millisecond):
	}
	c.initialized()
	c.awaitToolsChanged()
	if got := c.tools(); !slices.Equal(got, append([]string{"app_routes"}, bridgeOwn...)) {
		t.Fatalf("tools = %v", got)
	}
	msg := c.ask("tools/call", map[string]any{"name": "app_routes", "arguments": map[string]any{"q": "x"}})
	result := msg["result"].(map[string]any)
	if result["content"].([]any)[0].(map[string]any)["text"] != "app_routes" || result["structuredContent"].(map[string]any)["q"] != "x" {
		t.Errorf("app_routes = %v", msg)
	}
	if got, _ := c.call("dev_status", nil); !strings.Contains(got, `"running"`) || calls.Load() != 1 {
		t.Errorf("dev_status must come from the record, not the app: %s", got)
	}
}

func TestDevCallReachesAToolTheClientDoesNotKnow(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "seed_posts", devstate.SessionTool)
	project := t.TempDir()
	c := startBridge(t, project)
	if got, isErr := c.call("dev_call", nil); !isErr || !strings.Contains(got, "did not run") {
		t.Errorf("with no app = %s", got)
	}
	newRecord(t, project, appAddr(app)).Started(1)
	if got, _ := c.call("dev_call", nil); !strings.Contains(got, `"about seed_posts"`) || strings.Contains(got, devstate.SessionTool) {
		t.Errorf("list = %s", got)
	}
	if got, isErr := c.call("dev_call", map[string]any{"tool": "seed_posts", "arguments": map[string]any{"count": 3}}); isErr || got != "seed_posts" || calls.Load() != 1 {
		t.Errorf("seed_posts = %s after %d calls", got, calls.Load())
	}
	for _, name := range []string{devstate.SessionTool, "dev_call", "browser_open"} {
		if got, isErr := c.call("dev_call", map[string]any{"tool": name}); !isErr || !strings.Contains(got, "not one of the app's tools") {
			t.Errorf("SECURITY: [session-exposure] dev_call %s = %s", name, got)
		}
	}
	if calls.Load() != 1 {
		t.Error("a refused call reached the app")
	}
}

func TestBridgeSendsTheKeyOfTheLoopThatRuns(t *testing.T) {
	project := t.TempDir()
	keys := make(chan string, 100)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get(devstate.KeyHeader)
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer app.Close()
	b, err := newDevBridge(devstate.Dir(project), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		record := newRecord(t, project, appAddr(app))
		if err := b.ask(t.Context(), devstate.State{Addr: appAddr(app), AppPID: 7}, "tools/list", nil, &struct{}{}); err != nil {
			t.Fatal(err)
		}
		if got, want := <-keys, devstate.Proof(record.Dir(), 7); got != want || got == "" {
			t.Errorf("sent the proof %q, the loop's for that process is %q", got, want)
		}
		record.Close()
	}
}

func TestBridgeRestartAsksTheLoop(t *testing.T) {
	project := t.TempDir()
	c := startBridge(t, project)
	if got, _ := c.call("dev_restart", nil); !strings.Contains(got, "Start `gofastr dev`") {
		t.Errorf("dev_restart with no loop = %s", got)
	}
	record := newRecord(t, project, "127.0.0.1:1")
	record.Phase(devstate.BuildFailed, "old error")
	h := newTestHold(t)
	h.record = record
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	asked := h.restarts(ctx)
	go func() {
		id := <-asked
		record.Phase(devstate.Building, "")
		record.Phase(devstate.BuildFailed, "a save's error")
		time.Sleep(10 * bridgePoll)
		record.Restarting(id)
		record.Phase(devstate.Building, "")
		record.Phase(devstate.BuildFailed, "new error")
	}()
	if got, _ := c.call("dev_restart", nil); !strings.Contains(got, "new error") {
		t.Errorf("dev_restart = %s", got)
	}
	if (*devHold)(nil).restarts(ctx) != nil {
		t.Error("a loop with no hold restarts")
	}
}

func TestBrowserOpensOnlyThisApp(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "app_routes")
	project := t.TempDir()
	c := startBridge(t, project)
	if got, isErr := c.call("browser_open", map[string]any{"path": "/"}); !isErr || !strings.Contains(got, "did not run") {
		t.Errorf("browser_open with no app = %s", got)
	}
	if got, isErr := c.call("browser_screenshot", nil); !isErr || !strings.Contains(got, "browser_open first") {
		t.Errorf("browser_screenshot with no page = %s", got)
	}
	newRecord(t, project, appAddr(app)).Started(1)
	for _, path := range []string{"http://example.com/", "//example.com/", `/\example.com/`, "file:///etc/passwd", ""} {
		if got, isErr := c.call("browser_open", map[string]any{"path": path}); !isErr || !strings.Contains(got, "only this app") {
			t.Errorf("SECURITY: [ssrf] browser_open %q = %s", path, got)
		}
	}
	if got, isErr := c.call("browser_open", map[string]any{"path": "/", "as": "a@b.c"}); !isErr || !strings.Contains(got, "battery/auth") {
		t.Errorf("browser_open as a user of an app without accounts = %s", got)
	}
}

func TestBridgeSaysWhyTheAppIsDown(t *testing.T) {
	var calls atomic.Int32
	app := fakeApp(t, &calls, "app_routes")
	project := t.TempDir()
	record := newRecord(t, project, appAddr(app))
	record.Started(1)
	c := startBridge(t, project)
	c.initialized()

	record.Phase(devstate.Building, "")
	record.Phase(devstate.BuildFailed, "main.go:7: undefined: nope")
	if got, isErr := c.call("app_routes", nil); !isErr || !strings.Contains(got, "undefined: nope") {
		t.Errorf("a call during a failed build = %s, isError %v", got, isErr)
	}
	record.Phase(devstate.Building, "")
	io.WriteString(record.Tee(io.Discard), "panic: DATABASE_URL missing\n")
	record.Phase(devstate.Exited, "exit status 2")
	if got, isErr := c.call("app_routes", nil); !isErr || !strings.Contains(got, "DATABASE_URL missing") {
		t.Errorf("a call after a crash = %s, isError %v", got, isErr)
	}
	if calls.Load() != 0 {
		t.Error("the call reached the app")
	}

	record.Phase(devstate.Building, "")
	time.AfterFunc(100*time.Millisecond, func() { record.Started(2) })
	if got, isErr := c.call("app_routes", nil); isErr || got != "app_routes" {
		t.Errorf("a call during a build must wait for the app: %s, isError %v", got, isErr)
	}
}

func TestBrowserToolsWaitForTheBuild(t *testing.T) {
	var calls atomic.Int32
	project := t.TempDir()
	record := newRecord(t, project, appAddr(fakeApp(t, &calls)))
	c := startBridge(t, project)
	for tool, args := range map[string]map[string]any{
		"browser_page": nil, "browser_eval": {"js": "1"}, "browser_screenshot": nil, "browser_audit": nil,
		"browser_act": {"steps": []any{map[string]any{"do": "click", "target": "h1"}}},
	} {
		record.Phase(devstate.Building, "")
		if got, isErr := c.call(tool, args); !isErr || !strings.Contains(got, tool+" did not run: it needs the app") {
			t.Errorf("%s in a build that goes on = %s, isError %v", tool, got, isErr)
		}
		began := time.Now()
		time.AfterFunc(100*time.Millisecond, func() { record.Started(1) })
		if got, _ := c.call(tool, args); !strings.Contains(got, "browser_open first") || time.Since(began) < 100*time.Millisecond {
			t.Errorf("%s during a build = %s after %v", tool, got, time.Since(began))
		}
	}
	record.Phase(devstate.BuildFailed, "main.go:7: undefined: nope")
	if got, _ := c.call("browser_page", nil); !strings.Contains(got, "browser_open first") {
		t.Errorf("browser_page after a failed build = %s", got)
	}
}

func TestBridgeStatusWaitsForTheNextBuild(t *testing.T) {
	project := t.TempDir()
	record := newRecord(t, project, "127.0.0.1:1")
	record.Phase(devstate.BuildFailed, "old error")
	c := startBridge(t, project)
	time.AfterFunc(100*time.Millisecond, func() {
		record.Phase(devstate.Building, "")
		time.Sleep(50 * time.Millisecond)
		record.Phase(devstate.BuildFailed, "new error")
	})
	if got, _ := c.call("dev_status", map[string]any{"after_build": 1}); !strings.Contains(got, "new error") {
		t.Errorf("dev_status after_build 1 = %s", got)
	}
	if got, _ := c.call("dev_status", map[string]any{"after_build": 2}); !strings.Contains(got, "No build newer than 2") {
		t.Errorf("dev_status with no newer build = %s", got)
	}
}

func TestBridgeNeverRepeatsACall(t *testing.T) {
	var calls atomic.Int32
	project := t.TempDir()
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "tools/list") {
			io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"tools":[{"name":"orders_create","description":"d","inputSchema":{"type":"object"}}]}}`)
			return
		}
		calls.Add(1)
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}))
	defer app.Close()
	newRecord(t, project, appAddr(app)).Started(1)
	c := startBridge(t, project)
	if got, isErr := c.call("orders_create", nil); !isErr || !strings.Contains(got, "may or may not have run") || calls.Load() != 1 {
		t.Errorf("a broken call = %s, isError %v, sent %d times", got, isErr, calls.Load())
	}
}

func TestBridgeStaysOnThisMachine(t *testing.T) {
	b, err := newDevBridge(t.TempDir(), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Errorf("SECURITY: [ssrf] a record's address sent a call to %s", r.URL.Host)
		return nil, io.EOF
	})
	for _, addr := range []string{"192.0.2.1:80", "example.com:80", "127.0.0.1.example.com:80"} {
		if err := b.ask(context.Background(), devstate.State{Addr: addr}, "tools/list", nil, nil); err == nil {
			t.Errorf("ask(%s) succeeded", addr)
		}
	}
}

func TestBridgeFollowsNoRedirect(t *testing.T) {
	project := t.TempDir()
	newRecord(t, project, "127.0.0.1:1")
	b, err := newDevBridge(devstate.Dir(project), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	stranger := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("SECURITY: [credential-leak] %s with %q followed a redirect", r.Method, r.Header.Get(devstate.KeyHeader))
	}))
	defer stranger.Close()
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		app := httptest.NewServer(http.RedirectHandler(stranger.URL, code))
		defer app.Close()
		if err := b.ask(t.Context(), devstate.State{Addr: appAddr(app), AppPID: 7}, "tools/list", nil, nil); err == nil {
			t.Errorf("a %d passed for an answer", code)
		}
	}
}

func TestHandshakeIsReadAsJSON(t *testing.T) {
	const initialized = `{"jsonrpc":"2.0","method":"notifications\/initialized"}`
	for in, want := range map[string]bool{
		initialized + "\n": true,
		`{"method":"ping"}` + "\n" + initialized + "\n":              true,
		`{"method":"x","params":"notifications/initialized"}` + "\n": false,
		initialized: false,
	} {
		h := &handshakeReader{r: iotest.OneByteReader(strings.NewReader(in)), ready: make(chan struct{})}
		if got, err := io.ReadAll(h); err != nil || string(got) != in || closed(h.ready) != want {
			t.Errorf("%q: ready %v, want %v, passed on %q, %v", in, closed(h.ready), want, got, err)
		}
	}
}

func TestStoppedAppsOutputStaysInItsBuild(t *testing.T) {
	project := t.TempDir()
	h := newTestHold(t)
	h.record = newRecord(t, project, "127.0.0.1:1")
	h.awaitOutput()
	drained := h.appOutput()
	time.AfterFunc(20*time.Millisecond, func() {
		io.WriteString(h.record.Tee(io.Discard), "last words\n")
		close(drained)
	})
	h.awaitOutput()
	h.show(holdBuilding, "")
	<-drained
	got, err := devstate.Output(devstate.Dir(project), devstate.Query{Lines: 10})
	if err != nil || strings.Contains(got["output"].(string), "last words") {
		t.Errorf("the next build's output = %v, %v", got, err)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func recordedHold(t *testing.T, dir, shareMode string) *devHold {
	t.Helper()
	h := newTestHold(t)
	t.Cleanup(recordDevLoop(h, dir, h.addr, shareMode))
	return h
}

func TestDevRecordsByDefault(t *testing.T) {
	t.Setenv(dev.MCPOptOutEnv, "")
	t.Setenv("GOFASTR_ENV", "")
	dir := t.TempDir()
	writeDevFile(t, filepath.Join(dir, "go.mod"), "module rectest\n\ngo 1.21\n")
	writeDevFile(t, filepath.Join(dir, "main.go"), `package main

import "os"

func main() {
	println("state at " + os.Getenv("GOFASTR_DEV_STATE"))
	os.Exit(3)
}
`)
	h := recordedHold(t, dir, "")
	var mu sync.Mutex
	var cmd *exec.Cmd
	terminal := clitest.CovT_capOutput(t, func() {
		buildAndServe(dir, ".", h.addr, nil, &mu, &cmd, true, h, nil)
		pollHold(t, h.addr, "exit status 3")
	})
	want := "state at " + devstate.Dir(dir)
	got := devstate.Status(devstate.Dir(dir))
	if out, _ := got["output"].(string); got["phase"] != devstate.Exited || !strings.Contains(out, want) {
		t.Errorf("status = %v, want the exit with %q", got, want)
	}
	if !strings.Contains(terminal, want) {
		t.Errorf("the terminal lost the app's output: %q", terminal)
	}

	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() { nope() }\n")
	h.show(holdBuilding, "")
	clitest.CovT_capOutput(t, func() { buildAndServe(dir, ".", h.addr, nil, &mu, &cmd, true, h, nil) })
	if got := devstate.Status(devstate.Dir(dir)); got["build"] != 2 || !strings.Contains(got["error"].(string), "undefined: nope") {
		t.Errorf("status = %v, want build 2's compile error", got)
	}
}

func TestDevRecordOptOuts(t *testing.T) {
	for _, tc := range []struct{ name, optOut, env, share string }{
		{"GOFASTR_DEV_MCP=0", "0", "", ""},
		{"production", "", "production", ""},
		{"shared", "", "", "cloudflare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(dev.MCPOptOutEnv, tc.optOut)
			t.Setenv("GOFASTR_ENV", tc.env)
			dir := t.TempDir()
			h := recordedHold(t, dir, tc.share)
			if _, err := os.Stat(devstate.Dir(dir)); err == nil || h.recorder() != nil {
				t.Errorf("a record exists: %v", h.recorder())
			}
			if env := recordEnv([]string{"A=1"}, h.recorder()); len(env) != 1 || h.recorder().Tee(os.Stdout) != io.Writer(os.Stdout) {
				t.Errorf("the app must start as it did before: %v", env)
			}
		})
	}
}

func TestNoMCPFlagTurnsTheAppsDevToolsOff(t *testing.T) {
	t.Setenv(dev.MCPOptOutEnv, "")
	var share devShareOptions
	if _, _, _, _, err := parseDevFlags([]string{"--no-mcp"}, &share); err != nil || !share.noMCP {
		t.Fatalf("--no-mcp: %+v, %v", share, err)
	}
	clitest.CovT_capExit(t, func() { RunDev([]string{"--no-mcp", "--dir", filepath.Join(t.TempDir(), "missing")}) })
	if got := os.Getenv(dev.MCPOptOutEnv); got != "0" {
		t.Errorf("%s = %q after --no-mcp, want 0 for the app to inherit", dev.MCPOptOutEnv, got)
	}
}

func TestBridgeRemovesAKilledCommandsProfile(t *testing.T) {
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	ended := exec.Command(os.Args[0], "-test.run=^$")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(temp, "gofastr-dev-browser-1")
	if err := os.Mkdir(left, 0o700); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf("%d 1\n", ended.Process.Pid)
	if err := os.WriteFile(filepath.Join(left, "gofastr.lock"), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	startBridge(t, t.TempDir())
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if found, err := os.ReadDir(temp); err == nil && len(found) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the profile a killed command left is still there")
		}
	}
}

func TestDevVerifyResolvesProjectRootFromDevStateDir(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "go.mod"), []byte("module example.com/devverify\n\ngo 1.26\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "main_test.go"), []byte("package main\nimport \"testing\"\nfunc TestMain(t *testing.T) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	b, err := newDevBridge(devstate.Dir(project), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.projectRoot(); got != filepath.Clean(project) {
		t.Fatalf("projectRoot() = %q, want %q (devstate.Dir=%q)", got, project, devstate.Dir(project))
	}
	ans, err := b.verifyCode(context.Background(), map[string]any{})
	if err != nil {
		t.Fatalf("dev_verify failed when initialized from devstate.Dir(project): %v", err)
	}
	if ans == nil {
		t.Fatal("dev_verify returned nil answer")
	}
}
