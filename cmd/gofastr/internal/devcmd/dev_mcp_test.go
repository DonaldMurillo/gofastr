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

var bridgeOwn = []string{
	"browser_act", "browser_audit", "browser_eval", "browser_open", "browser_page", "browser_screenshot", "dev_call", "dev_output", "dev_restart", "dev_status",
}

type bridgeClient struct {
	t       *testing.T
	in      io.Writer
	answers chan map[string]any
	notes   chan string
}

func testBridge(t *testing.T) *devBridge {
	t.Helper()
	return must(newDevBridge(t.TempDir(), io.Discard))(t)
}

func startBridge(t *testing.T, project string) *bridgeClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	b := must(newDevBridge(devstate.Dir(project), outW))(t)
	served := make(chan error, 1)
	go func() { served <- b.serve(context.Background(), inR); outW.Close() }()
	c := &bridgeClient{t: t, in: inW, answers: make(chan map[string]any, 10), notes: make(chan string, 10)}
	go readBridgeOutput(t, outR, c)
	t.Cleanup(func() {
		inW.Close()
		select {
		case err := <-served:
			if err != nil {
				t.Errorf("bridge ended with %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("bridge outlived client")
		}
	})
	c.ask("initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "t", "version": "1"}})
	return c
}

func readBridgeOutput(t *testing.T, outR io.Reader, c *bridgeClient) {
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
}

func (c *bridgeClient) send(msg map[string]any) {
	c.t.Helper()
	msg["jsonrpc"] = "2.0"
	data, _ := json.Marshal(msg)
	must(c.in.Write(append(data, '\n')))(c.t)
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

func (c *bridgeClient) call(tool string, args map[string]any) (string, bool) {
	c.t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	msg := c.ask("tools/call", map[string]any{"name": tool, "arguments": args})
	result, ok := msg["result"].(map[string]any)
	if !ok {
		c.t.Fatalf("%s answered %v", tool, msg)
	}
	isError, _ := result["isError"].(bool)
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
	r := must(devstate.NewRecorder(project, addr))(t)
	t.Cleanup(r.Close)
	return r
}

func fakeApp(t *testing.T, calls *atomic.Int32, names ...string) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer()
	for _, name := range names {
		noErr(t, srv.RegisterTool(name, "about "+name, map[string]any{"type": "object"}, func(_ context.Context, p map[string]any) (any, error) {
			calls.Add(1)
			return mcp.ToolResult{Content: []mcp.Content{mcp.TextContent(name)}, Structured: p}, nil
		}, mcp.WithLaxArgs(), mcp.WithAnnotations(mcp.Annotations{DestructiveHint: mcp.Bool(true)})))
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
	newRecord(t, project, appAddr(app)).Started(1)
	select {
	case got := <-c.notes:
		t.Fatalf("%s reached uninitialized client", got)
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
		t.Errorf("dev_status = %s", got)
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
		t.Error("refused call reached app")
	}
}

func TestBridgeSendsTheKeyOfTheLoopThatRuns(t *testing.T) {
	project, keys := t.TempDir(), make(chan string, 100)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get(devstate.KeyHeader)
		io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer app.Close()
	b := must(newDevBridge(devstate.Dir(project), io.Discard))(t)
	for range 2 {
		record := newRecord(t, project, appAddr(app))
		noErr(t, b.ask(t.Context(), devstate.State{Addr: appAddr(app), AppPID: 7}, "tools/list", nil, &struct{}{}))
		if got, want := <-keys, devstate.Proof(record.Dir(), 7); got != want || got == "" {
			t.Errorf("proof %q, want %q", got, want)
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
		t.Error("nil hold restarts")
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
		t.Errorf("browser_open as user = %s", got)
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
		t.Errorf("during failed build = %s", got)
	}
	record.Phase(devstate.Building, "")
	io.WriteString(record.Tee(io.Discard), "panic: DATABASE_URL missing\n")
	record.Phase(devstate.Exited, "exit status 2")
	if got, isErr := c.call("app_routes", nil); !isErr || !strings.Contains(got, "DATABASE_URL missing") || calls.Load() != 0 {
		t.Errorf("after crash = %s calls=%d", got, calls.Load())
	}
	record.Phase(devstate.Building, "")
	time.AfterFunc(100*time.Millisecond, func() { record.Started(2) })
	if got, isErr := c.call("app_routes", nil); isErr || got != "app_routes" {
		t.Errorf("during build = %s isErr=%v", got, isErr)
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
			t.Errorf("%s in build = %s", tool, got)
		}
		began := time.Now()
		time.AfterFunc(100*time.Millisecond, func() { record.Started(1) })
		if got, _ := c.call(tool, args); !strings.Contains(got, "browser_open first") || time.Since(began) < 100*time.Millisecond {
			t.Errorf("%s during build = %s", tool, got)
		}
	}
	record.Phase(devstate.BuildFailed, "main.go:7: undefined: nope")
	if got, _ := c.call("browser_page", nil); !strings.Contains(got, "browser_open first") {
		t.Errorf("browser_page after failed build = %s", got)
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
		t.Errorf("after_build 1 = %s", got)
	}
	if got, _ := c.call("dev_status", map[string]any{"after_build": 2}); !strings.Contains(got, "No build newer than 2") {
		t.Errorf("after_build 2 = %s", got)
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
		t.Errorf("broken call = %s, isErr=%v, calls=%d", got, isErr, calls.Load())
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBridgeStaysOnThisMachine(t *testing.T) {
	b := testBridge(t)
	b.client.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Errorf("SECURITY: [ssrf] call sent to %s", r.URL.Host)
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
	b := must(newDevBridge(devstate.Dir(project), io.Discard))(t)
	stranger := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("SECURITY: [credential-leak] %s with %q followed redirect", r.Method, r.Header.Get(devstate.KeyHeader))
	}))
	defer stranger.Close()
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		app := httptest.NewServer(http.RedirectHandler(stranger.URL, code))
		defer app.Close()
		if err := b.ask(t.Context(), devstate.State{Addr: appAddr(app), AppPID: 7}, "tools/list", nil, nil); err == nil {
			t.Errorf("%d passed for an answer", code)
		}
	}
}

func TestHandshakeIsReadAsJSON(t *testing.T) {
	const initialized = `{"jsonrpc":"2.0","method":"notifications\/initialized"}`
	for in, want := range map[string]bool{
		initialized + "\n": true, `{"method":"ping"}` + "\n" + initialized + "\n": true,
		`{"method":"x","params":"notifications/initialized"}` + "\n": false, initialized: false,
	} {
		h := &handshakeReader{r: iotest.OneByteReader(strings.NewReader(in)), ready: make(chan struct{})}
		if got, err := io.ReadAll(h); err != nil || string(got) != in || closed(h.ready) != want {
			t.Errorf("%q: ready=%v want=%v err=%v", in, closed(h.ready), want, err)
		}
	}
}

func TestStoppedAppsOutputStaysInItsBuild(t *testing.T) {
	project, h := t.TempDir(), newTestHold(t)
	h.record = newRecord(t, project, "127.0.0.1:1")
	h.awaitOutput()
	drained := h.appOutput()
	time.AfterFunc(20*time.Millisecond, func() { io.WriteString(h.record.Tee(io.Discard), "last words\n"); close(drained) })
	h.awaitOutput()
	h.show(holdBuilding, "")
	<-drained
	if got, err := devstate.Output(devstate.Dir(project), devstate.Query{Lines: 10}); err != nil || strings.Contains(got["output"].(string), "last words") {
		t.Errorf("next build output = %v, %v", got, err)
	}
}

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
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\nimport \"os\"\nfunc main() { println(\"state at \" + os.Getenv(\"GOFASTR_DEV_STATE\")); os.Exit(3) }\n")
	h := recordedHold(t, dir, "")
	var mu sync.Mutex
	var cmd *exec.Cmd
	terminal := clitest.CovT_capOutput(t, func() {
		buildAndServe(dir, ".", h.addr, nil, &mu, &cmd, true, h, nil)
		pollHold(t, h.addr, "exit status 3")
	})
	want := "state at " + devstate.Dir(dir)
	got := devstate.Status(devstate.Dir(dir))
	if out, _ := got["output"].(string); got["phase"] != devstate.Exited || !strings.Contains(out, want) || !strings.Contains(terminal, want) {
		t.Errorf("status=%v terminal=%q", got, terminal)
	}
	writeDevFile(t, filepath.Join(dir, "main.go"), "package main\n\nfunc main() { nope() }\n")
	h.show(holdBuilding, "")
	clitest.CovT_capOutput(t, func() { buildAndServe(dir, ".", h.addr, nil, &mu, &cmd, true, h, nil) })
	if got := devstate.Status(devstate.Dir(dir)); got["build"] != 2 || !strings.Contains(got["error"].(string), "undefined: nope") {
		t.Errorf("status = %v, want build 2 error", got)
	}
}

func TestDevRecordOptOuts(t *testing.T) {
	for _, tc := range []struct{ name, optOut, env, share string }{
		{"GOFASTR_DEV_MCP=0", "0", "", ""}, {"production", "", "production", ""}, {"shared", "", "", "cloudflare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(dev.MCPOptOutEnv, tc.optOut)
			t.Setenv("GOFASTR_ENV", tc.env)
			dir := t.TempDir()
			h := recordedHold(t, dir, tc.share)
			if _, err := os.Stat(devstate.Dir(dir)); err == nil || h.recorder() != nil {
				t.Errorf("record exists: %v", h.recorder())
			}
			if env := recordEnv([]string{"A=1"}, h.recorder()); len(env) != 1 || h.recorder().Tee(os.Stdout) != io.Writer(os.Stdout) {
				t.Errorf("unexpected env/tee: %v", env)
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
		t.Errorf("%s = %q, want 0", dev.MCPOptOutEnv, got)
	}
}

func TestBridgeRemovesAKilledCommandsProfile(t *testing.T) {
	temp := t.TempDir()
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, temp)
	}
	ended := exec.Command(os.Args[0], "-test.run=^$")
	noErr(t, ended.Run())
	left := filepath.Join(temp, "gofastr-dev-browser-1")
	noErr(t, os.Mkdir(left, 0o700))
	noErr(t, os.WriteFile(filepath.Join(left, "gofastr.lock"), []byte(fmt.Sprintf("%d 1\n", ended.Process.Pid)), 0o600))
	startBridge(t, t.TempDir())
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if found, err := os.ReadDir(temp); err == nil && len(found) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("killed command profile still exists")
		}
	}
}

func sessionApp(t *testing.T, answers map[string]any) devstate.State {
	t.Helper()
	srv := mcp.NewServer()
	noErr(t, srv.RegisterTool(devstate.SessionTool, "signs in", map[string]any{"type": "object"}, func(_ context.Context, p map[string]any) (any, error) {
		var as string
		err := devstate.Arg(p, "as", &as)
		return answers[as], err
	}, mcp.WithLaxArgs()))
	mux := http.NewServeMux()
	mux.Handle("/mcp", srv)
	app := httptest.NewServer(mux)
	t.Cleanup(app.Close)
	return devstate.State{Addr: appAddr(app)}
}

func TestBrowserSignsInWithTheAppsSession(t *testing.T) {
	app := sessionApp(t, map[string]any{
		"ada": devstate.Session{Name: "sid", Value: "v", Secure: true}, "eve": devstate.Refused("no user has the email eve"),
		"odd": map[string]any{"value": "v"}, "none": mcp.ToolResult{Content: []mcp.Content{}},
	})
	b := testBridge(t)
	if cookie, err := b.signIn(t.Context(), app, "ada"); err != nil || cookie.Name != "sid" || cookie.Value != "v" || !cookie.Secure {
		t.Errorf("ada: %+v, %v", cookie, err)
	}
	for who, want := range map[string]string{"eve": "no user has the email eve", "odd": "answered no session", "none": "answered no session"} {
		if cookie, err := b.signIn(t.Context(), app, who); err == nil || (err.Error() != want && !strings.HasSuffix(err.Error(), want)) {
			t.Errorf("%s: %+v, %v", who, cookie, err)
		}
	}
}

func TestBrowserRefusesWhatItCannotDo(t *testing.T) {
	b := testBridge(t)
	for _, tc := range []struct {
		step any
		want string
	}{
		{"click", "step 1 is not an object"}, {map[string]any{"do": "fly"}, `unknown step "fly"`},
		{map[string]any{"do": 1.0}, "step 1: "}, {map[string]any{"do": "click", "target": "h1"}, "browser_open first"},
	} {
		if _, err := b.browserAct(t.Context(), map[string]any{"steps": []any{tc.step}}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.step, err, tc.want)
		}
	}
	if _, err := b.browserOpen(t.Context(), map[string]any{"path": "/", "as": "ada", "signed_out": true}); err == nil || !strings.Contains(err.Error(), "either as or signed_out") {
		t.Errorf("as and signed_out: %v", err)
	}
	for _, path := range []string{"", "about", "//evil.example", `/\evil.example`, "/%2Fevil.example", "https://evil.example/"} {
		if _, err := b.browserOpen(t.Context(), map[string]any{"path": path}); err == nil || !strings.Contains(err.Error(), "single /") {
			t.Errorf("SECURITY: [foreign-address] path %q: %v", path, err)
		}
	}
}

func TestBrowserHoldsItsBounds(t *testing.T) {
	b := testBridge(t)
	step := map[string]any{"do": "click", "target": "h1"}
	for n, want := range map[int]string{0: "give 1 to 30 steps", 30: "browser_open first", 31: "give 1 to 30 steps"} {
		if _, err := b.browserAct(t.Context(), map[string]any{"steps": slices.Repeat([]any{step}, n)}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%d steps: %v, want %q", n, err, want)
		}
	}
	for size, refused := range map[float64]bool{0: true, 199: true, 200: false, 4000: false, 4001: true} {
		for _, name := range []string{"width", "height"} {
			_, err := b.browserOpen(t.Context(), map[string]any{"path": "/", name: size})
			if (err != nil && strings.Contains(err.Error(), name+" must be")) != refused {
				t.Errorf("%s %v: %v, want refused %v", name, size, err, refused)
			}
		}
	}
}

func TestBridgesHintsSayWhatACallChanges(t *testing.T) {
	want := map[string]effect{
		"dev_status": reads, "dev_output": reads, "browser_page": reads, "browser_screenshot": reads,
		"browser_open": movesBrowser, "browser_audit": movesBrowser,
		"dev_restart": acts, "dev_call": acts, "browser_act": acts, "browser_eval": acts,
	}
	listed := testBridge(t).srv.ListTools()
	if len(listed) != len(want) {
		t.Errorf("%d tools, want %d", len(listed), len(want))
	}
	for _, tool := range listed {
		e, ok := want[tool.Name]
		h := tool.Annotations
		if !ok || h == nil || *h.ReadOnlyHint != (e == reads) || *h.DestructiveHint != (e == acts) || *h.IdempotentHint != (e != acts) {
			t.Errorf("%s: hints %+v, want effect %d", tool.Name, h, e)
		}
	}
}

func TestBridgesOwnNamesAreReserved(t *testing.T) {
	for name := range testBridge(t).own {
		if !devstate.Reserved(name) {
			t.Errorf("%s not in devstate.Reserved", name)
		}
	}
	if devstate.Reserved("dev_request") {
		t.Error("dev_request is reserved")
	}
}
