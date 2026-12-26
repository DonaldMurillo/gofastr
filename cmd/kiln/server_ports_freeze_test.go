package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func kilnCmd(t *testing.T, bin string, args ...string) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	var stderr strings.Builder
	cmd := exec.CommandContext(ctx, bin, append(args, "--journal", ":memory:")...)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+cmd.Dir, "USERPROFILE="+cmd.Dir)
	cmd.Stderr = &stderr
	return cmd, &stderr
}

func busyAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

func askInitialize(t *testing.T, cmd *exec.Cmd) (string, error) {
	t.Helper()
	stdin, inErr := cmd.StdinPipe()
	stdout, outErr := cmd.StdoutPipe()
	if err := errors.Join(inErr, outErr, cmd.Start()); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`+"\n")
	answer, _ := bufio.NewReader(stdout).ReadString('\n')
	stdin.Close()
	return answer, cmd.Wait()
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

func withCustomAgentRouter() (*router.Router, func()) {
	prevAllow := allowCustomAgent
	allowCustomAgent = true
	r := router.New()
	mountAgentRoutes(r, NewAdapterStore(Adapter{}), nil)
	return r, func() { allowCustomAgent = prevAllow }
}

func freezeDiffOf(edit func(w *world.World)) string {
	sess := journal.NewSession()
	edit(sess.World)
	var buf bytes.Buffer
	printFreezeDiff(&buf, sess)
	return buf.String()
}

// --- Bind, busy ports, pickPort, portFree, waitReady ---

func TestDefaultBindIsLoopback(t *testing.T) {
	if opts := parseFlags(nil); opts.addr != "127.0.0.1:8765" {
		t.Fatalf("default --addr = %q, want 127.0.0.1:8765", opts.addr)
	}
}

func TestExplicitAddrHonored(t *testing.T) {
	for _, addr := range []string{":7777", "0.0.0.0:9000"} {
		if opts := parseFlags([]string{"--addr", addr}); opts.addr != addr {
			t.Fatalf("explicit --addr = %q, want %q", opts.addr, addr)
		}
	}
}

func TestPublicBindWarns(t *testing.T) {
	for addr, warns := range map[string]bool{
		"127.0.0.1:8765": false, "localhost:8765": false, "[::1]:8765": false,
		"0.0.0.0:8765": true, ":8765": true, "192.168.1.4:8765": true,
	} {
		var out strings.Builder
		printBanner(log.New(&out, "", 0), addr, false)
		if got := strings.Contains(out.String(), "unauthenticated"); got != warns {
			t.Errorf("--addr %s: warned=%v want=%v:\n%s", addr, got, warns, out.String())
		}
	}
}

func TestBusyPortEndsServe(t *testing.T) {
	cmd, stderr := kilnCmd(t, buildKiln(t), "serve", "--addr", busyAddr(t), "--agent", "none")
	err := cmd.Run()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("run ended with %v, want exit 1", err)
	}
	if out := stderr.String(); strings.Contains(out, "runtime ready") || !strings.Contains(out, "--addr") {
		t.Errorf("stderr should name --addr and not say runtime ready:\n%s", out)
	}
}

func TestBusyPortKeepsStdio(t *testing.T) {
	bin := buildKiln(t)
	for _, mode := range []string{"mcp", "acp"} {
		t.Run(mode, func(t *testing.T) {
			cmd, stderr := kilnCmd(t, bin, mode, "--addr", busyAddr(t), "--agent", "some-agent -p")
			answer, err := askInitialize(t, cmd)
			if err != nil || !strings.Contains(answer, `"result"`) {
				t.Errorf("answered %q err=%v", answer, err)
			}
			out := stderr.String()
			if strings.Contains(out, "runtime ready") || !strings.Contains(out, "http:      off") ||
				!strings.Contains(out, "--addr") || !strings.Contains(out, "some-agent -p not started") {
				t.Errorf("unexpected stderr:\n%s", out)
			}
		})
	}
}

func TestAddrThatNamesNoPortIsAUsageError(t *testing.T) {
	bin := buildKiln(t)
	for _, addr := range []string{"8765", "localhost", "127.0.0.1:abc", "127.0.0.1:99999", "127.0.0.1:", ":", ""} {
		for _, mode := range []string{"mcp", "serve"} {
			cmd, stderr := kilnCmd(t, bin, mode, "--addr="+addr)
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(stderr.String(), "-addr") {
				t.Errorf("%s --addr=%q: err=%v stderr=%s", mode, addr, err, stderr)
			}
		}
	}
}

func TestNoHTTPStartsNoAgent(t *testing.T) {
	cmd, stderr := kilnCmd(t, buildKiln(t), "mcp", "--no-http", "--agent", "some-agent -p")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run ended with %v\n%s", err, stderr)
	}
	if !strings.Contains(stderr.String(), "some-agent -p not started") {
		t.Fatalf("stderr missing skipped agent notice:\n%s", stderr)
	}
}

func TestRunHTTPNamesTheBoundPort(t *testing.T) {
	l := newTestLive(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	opts := runOptions{addr: "127.0.0.1:0"}
	if on, err := startHTTP(ctx, log.New(io.Discard, "", 0), &opts, l, false); err != nil || !on {
		t.Fatalf("startHTTP = %v, %v", on, err)
	}
	resp, err := http.Get("http://" + opts.addr + "/kiln/world")
	if err != nil {
		t.Fatalf("GET %s: %v", opts.addr, err)
	}
	resp.Body.Close()
}

func closeListeners(held []net.Listener) {
	for _, ln := range held {
		_ = ln.Close()
	}
}

func tryHoldConsecutivePorts(t *testing.T, n int) (int, []net.Listener, bool) {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := probe.Addr().(*net.TCPAddr).Port
	held := []net.Listener{probe}
	for p := base + 1; p < base+n; p++ {
		ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			closeListeners(held)
			return 0, nil, false
		}
		held = append(held, ln)
	}
	return base, held, true
}

func busyRange(t *testing.T, n int) int {
	t.Helper()
	for range 20 {
		if base, held, ok := tryHoldConsecutivePorts(t, n); ok {
			t.Cleanup(func() { closeListeners(held) })
			return base
		}
	}
	t.Skip("could not hold consecutive loopback ports")
	return 0
}

func TestPickPortFallbackIsARealPort(t *testing.T) {
	base := busyRange(t, 10)
	p := pickPort(base)
	if p == 0 || (p >= base && p < base+10) || !portFree(p) {
		t.Fatalf("pickPort(%d) = %d", base, p)
	}
}

func TestPortFreeBounded(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 1)
	go func() { portFree(port); done <- struct{}{} }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Errorf("SECURITY: portFree(%d) blocked past 3s", port)
	}
}

func TestKilnWaitReadyRefusesImpostor(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-kiln"))
	}))
	defer srv.Close()
	if err := waitReady(srv.URL+"/kiln/world", 2*time.Second); err == nil {
		t.Errorf("SECURITY: waitReady accepted non-kiln responder")
	}
}

// --- Freeze ---

func TestFreezeDoesNotTouchJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "j.jsonl")
	body := `{"id":"1","ts":"2026-01-01T00:00:00Z","kind":"chat_user","payload":{"text":"hi"}}` + "\n" + `{"id":"2","kind":"chat_us`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := runFreeze([]string{"--journal", path, "--diff"}); code != 0 {
		t.Fatalf("runFreeze --diff = %d, want 0", code)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != body {
		t.Fatalf("freeze rewrote journal: err=%v got=%q", err, got)
	}
}

func TestPrintFreezeDiffEmpty(t *testing.T) {
	if out := freezeDiffOf(func(*world.World) {}); !strings.Contains(out, "(empty world") {
		t.Errorf("expected empty-world note: %q", out)
	}
}

func TestPrintFreezeDiffPopulated(t *testing.T) {
	sess := journal.NewSession()
	sess.World.App = world.AppConfig{Name: "demo", JSONCase: "camel"}
	sess.World.Entities["posts"] = &world.Entity{
		Name: "posts", SoftDelete: true, MCP: true,
		Fields: []world.Field{{Name: "title", Type: "string", Required: true}, {Name: "author_id", Type: "relation", To: "users"}},
	}
	sess.World.Pages["/dashboard"] = &world.Page{Path: "/dashboard", Title: "Dashboard", Tree: world.Node{Kind: "div"}}
	sess.World.Hooks = []*world.Hook{{ID: "audit", Entity: "posts", When: "after_create", Action: world.Action{Kind: "emit_event"}}}
	sess.World.Routes = []*world.Route{{Method: "GET", Path: "/health", Action: world.Action{Kind: "respond_json"}}}
	sess.World.Seeds = []*world.Seed{{Entity: "posts", Rows: []map[string]any{{"title": "first"}, {"title": "second"}}}}
	sess.Plans["p1"] = &journal.Plan{PlanID: "p1", Steps: []string{"drop posts"}, Approved: true, Targets: []journal.PlanTarget{{Op: "delete_entity", Name: "posts"}}}

	var buf bytes.Buffer
	printFreezeDiff(&buf, sess)
	out := buf.String()
	for _, want := range []string{
		`app: "demo"`, "json: camel", "entities (1):", "+ posts [2 fields] soft_delete mcp",
		"- title : string (required)", "- author_id : relation (→users)",
		"pages (1):", `/dashboard: "Dashboard"`, "hooks (1):", "audit on posts/after_create: emit_event",
		"routes (1):", "GET /health: respond_json", "seeds (1):", "+ posts [2 rows]",
		"plans (1):", "p1 [approved]", "targets: 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q\n%s", want, out)
		}
	}
}

func checkFreezeDiffCase(t *testing.T, name string, edit func(*world.World), wants []string) {
	t.Helper()
	out := freezeDiffOf(edit)
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("%s: missing %q:\n%s", name, want, out)
		}
	}
	if strings.Contains(out, "empty world") || strings.Contains(out, "hunter2") {
		t.Errorf("%s: empty-world or password leaked:\n%s", name, out)
	}
}

func TestFreezeDiffShowsEveryKindOfEdit(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(w *world.World)
		want []string
	}{
		"nav": {func(w *world.World) {
			w.Nav = []world.NavItem{{Label: "Home", Href: "/", Items: []world.NavItem{{Label: "News", Href: "/news"}}}}
		}, []string{"nav (1):", `"Home" → /`, `"News" → /news`}},
		"theme": {func(w *world.World) {
			w.App.Theme = map[string]string{"primary": "#123456"}
			w.App.ThemeDark = map[string]string{"primary": "#abcdef"}
		}, []string{"theme (2):", "+ primary: #123456", "+ dark primary: #abcdef"}},
		"middleware":      {func(w *world.World) { w.Middleware = []*world.Middleware{{Name: "cors"}} }, []string{"middleware (1):", "+ cors"}},
		"middleware stub": {func(w *world.World) { w.MiddlewareStubs = []world.NamedStub{{Name: "audit"}} }, []string{"middleware stubs (1):", "+ audit"}},
		"plugin":          {func(w *world.World) { w.Plugins = []world.NamedStub{{Name: "billing"}} }, []string{"plugins (1):", "+ billing"}},
		"helper":          {func(w *world.World) { w.Helpers = []world.NamedStub{{Name: "slug"}} }, []string{"helpers (1):", "+ slug"}},
		"endpoint": {func(w *world.World) {
			w.Endpoints = []*world.EndpointStub{{Method: "POST", Path: "/publish", Entity: "posts"}}
		}, []string{"endpoints (1):", "+ POST /publish on posts"}},
		"app settings": {func(w *world.World) {
			w.App = world.AppConfig{
				Module: "example.com/demo", DebugEndpoints: true, DBDriver: "postgres", DBURL: "postgres://u:hunter2@db/app",
				StaticDir: "public", OutputDir: "out", LLMMD: true,
				Admin: world.AdminConfig{SeedPassword: "hunter2"}, PWA: world.PWAConfig{Enabled: true}, // not-a-secret: test fixture
			}
		}, []string{"app settings (11):", "+ api_prefix", "+ auth", "+ db_url", "+ admin", "+ pwa"}},
		"seed made by count": {func(w *world.World) {
			w.Seeds = []*world.Seed{{Entity: "posts", Rows: []map[string]any{{"title": "a"}}, Count: 20}}
		}, []string{"seeds (1):", "+ posts [21 rows]"}},
		"app name": {func(w *world.World) { w.App.Name = "demo" }, []string{`app: "demo"`}},
	} {
		checkFreezeDiffCase(t, name, tc.edit, tc.want)
	}
}

func TestFreezeDiffKnowsEveryAppSetting(t *testing.T) {
	if n := reflect.TypeFor[world.AppConfig]().NumField(); n != 11+4 {
		t.Errorf("world.AppConfig has %d fields, expected 15", n)
	}
}

func TestFreezeDiffNamesTheJSONCaseTheAppServes(t *testing.T) {
	if out := freezeDiffOf(func(*world.World) {}); !strings.Contains(out, "(json: camelCase)") {
		t.Errorf("default json_case missing:\n%s", out)
	}
}

func TestFreezeDiffPrintsNoControlCodes(t *testing.T) {
	bad := "x\x1b[2J\n  + forged"
	out := freezeDiffOf(func(w *world.World) {
		w.App.JSONCase = bad
		w.App.Theme = map[string]string{bad: bad}
		w.Entities["posts"] = &world.Entity{Name: "posts", Fields: []world.Field{{Name: "title", Type: "string", Default: bad}}}
		w.Pages["/a"] = &world.Page{Path: "/a" + bad, Title: bad, Tree: world.Node{Kind: bad}}
		w.Nav = []world.NavItem{{Label: bad, Href: bad}}
		w.Hooks = []*world.Hook{{ID: bad}}
		w.Routes = []*world.Route{{Method: "GET", Path: bad}}
		w.Seeds = []*world.Seed{{Entity: bad}}
		w.Middleware = []*world.Middleware{{Name: bad}}
	})
	if strings.Contains(out, "\x1b") || strings.Contains(out, "\n  + forged") {
		t.Errorf("control codes or forged line leaked:\n%q", out)
	}
	if !strings.Contains(out, "default=x%1b[2J%0a  + forged") {
		t.Errorf("escaped default missing:\n%s", out)
	}
}

func TestArgumentNoFlagTakesIsAUsageError(t *testing.T) {
	bin := buildKiln(t)
	for _, args := range [][]string{
		{"freeze", "myapp"},
		{"serve", "--keep-db", "true", "--addr", "127.0.0.1:0"},
		{"mcp", "--no-http", "extra"},
	} {
		cmd, stderr := kilnCmd(t, bin, args...)
		if err := os.WriteFile(filepath.Join(cmd.Dir, ".kiln.session.jsonl"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(stderr.String(), "unexpected argument") {
			t.Errorf("kiln %s: err=%v stderr=%s", strings.Join(args, " "), err, stderr)
		}
		if _, err := os.Stat(filepath.Join(cmd.Dir, "build")); !os.IsNotExist(err) {
			t.Errorf("kiln %s wrote build/ (%v)", strings.Join(args, " "), err)
		}
	}
}

// --- Origin guard, DNS rebinding, strict JSON keys, and workdir symlink security ---

func TestOriginGuard(t *testing.T) {
	h := originGuard(okHandler())
	for _, c := range []struct {
		name, method, origin, host string
		want                       int
	}{
		{"no-origin POST (curl/MCP)", http.MethodPost, "", "127.0.0.1:8765", http.StatusOK},
		{"same-origin POST", http.MethodPost, "http://127.0.0.1:8765", "127.0.0.1:8765", http.StatusOK},
		{"cross-origin POST refused", http.MethodPost, "http://evil.example", "127.0.0.1:8765", http.StatusForbidden},
		{"cross-origin GET allowed", http.MethodGet, "http://evil.example", "127.0.0.1:8765", http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "/kiln/tool/add_entity", nil)
			req.Host = c.host
			if c.origin != "" {
				req.Header.Set("Origin", c.origin)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			if rr.Code != c.want {
				t.Errorf("%s = %d, want %d", c.name, rr.Code, c.want)
			}
		})
	}
}

func TestOriginGuardRejectsReboundHost(t *testing.T) {
	prev := kilnLoopbackBound
	kilnLoopbackBound = true
	t.Cleanup(func() { kilnLoopbackBound = prev })
	guarded := originGuard(okHandler())
	call := func(method, host, origin string) int {
		r := httptest.NewRequest(method, "/kiln/agent", nil)
		r.Host = host
		if origin != "" {
			r.Header.Set("Origin", origin)
		}
		w := httptest.NewRecorder()
		guarded.ServeHTTP(w, r)
		return w.Code
	}
	if got := call("POST", "evil.test:8765", "http://evil.test:8765"); got != http.StatusForbidden {
		t.Errorf("rebound POST = %d, want 403", got)
	}
	if got := call("GET", "evil.test:8765", ""); got != http.StatusForbidden {
		t.Errorf("rebound GET = %d, want 403", got)
	}
	for _, h := range []string{"127.0.0.1:8765", "localhost:8765", "[::1]:8765"} {
		if got := call("POST", h, ""); got != http.StatusOK {
			t.Errorf("loopback Host %q = %d, want 200", h, got)
		}
	}
	if got := call("POST", "127.0.0.1:8765", "http://evil.test"); got != http.StatusForbidden {
		t.Errorf("cross-origin POST = %d, want 403", got)
	}
}

func TestLoopbackBindDetection(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:8765": true, "localhost:8765": true, "[::1]:8765": true,
		"0.0.0.0:8765": false, ":8765": false, "192.168.1.5:87": false,
	} {
		if got := isLoopbackBindAddr(addr); got != want {
			t.Errorf("isLoopbackBindAddr(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestCustomAgentDisabledByDefault(t *testing.T) {
	prev := allowCustomAgent
	allowCustomAgent = false
	t.Cleanup(func() { allowCustomAgent = prev })
	r := router.New()
	mountAgentRoutes(r, NewAdapterStore(Adapter{Name: "none"}), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kiln/agent", bytes.NewBufferString(`{"name":"custom","custom":"sh -c id"}`)))
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] == true {
		t.Fatalf("custom argv accepted without opt-in: %s", rec.Body.String())
	}
}

func assertCustomAgentBadRequest(t *testing.T, body string) {
	t.Helper()
	r, restore := withCustomAgentRouter()
	defer restore()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kiln/agent", bytes.NewBufferString(body)))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST /kiln/agent returned %d (%.200s), want 400", rec.Code, rec.Body.String())
	}
}

func TestAgentEndpointRejectsDuplicateKeys(t *testing.T) {
	assertCustomAgentBadRequest(t, `{"name":"custom","custom":"/bin/echo benign-first","custom":"/bin/echo attacker-second"}`)
}

func TestAgentEndpointRejectsCaseFoldedKeys(t *testing.T) {
	assertCustomAgentBadRequest(t, `{"name":"custom","custom":"/bin/echo benign-first","Custom":"/bin/echo attacker-second"}`)
}

func TestAgentWorkDirOwnerOnlyUnique(t *testing.T) {
	fixedCount := 0
	for _, a := range adapters {
		if a.Dir != "" {
			fixedCount++
		}
	}
	if fixedCount == 0 {
		t.Fatal("no built-in adapter carries a Dir")
	}
	l := newTestLive(t)
	fixed := filepath.Join(t.TempDir(), "kiln-pinned")
	adapter := Adapter{Name: "pinned", Dir: fixed, BuildArgs: func(string) []string { return []string{"/bin/pwd"} }}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "pinned turn")
	filepermtest.AssertOwnerOnly(t, fixed, 0o700)
	if entries, err := os.ReadDir(fixed); err != nil || len(entries) != 0 {
		t.Errorf("agent working dir entries=%d err=%v, want 0", len(entries), err)
	}
}

func touchMarkerArgs(marker string) func(string) []string {
	if runtime.GOOS == "windows" {
		return func(string) []string { return []string{"cmd.exe", "/c", "copy", "/y", "NUL", marker} }
	}
	return func(string) []string { return []string{"/usr/bin/touch", marker} }
}

func makeVictimDir(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	victim := filepath.Join(root, "public_html")
	if err := os.Mkdir(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	return root, victim
}

func assertVictimUntouched(t *testing.T, victim, marker string) {
	t.Helper()
	fi, err := os.Stat(victim)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
		t.Errorf("victim mode became %o", fi.Mode().Perm())
	}
	if entries, _ := os.ReadDir(victim); len(entries) != 0 {
		t.Errorf("wrote %d entries into victim", len(entries))
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("agent ran despite bad work dir")
	}
}

func TestAgentWorkDirRefusesSymlink(t *testing.T) {
	l := newTestLive(t)
	root, victim := makeVictimDir(t)
	planted := filepath.Join(root, "kiln-pinned")
	if err := os.Symlink(victim, planted); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("os.Symlink needs developer mode on windows")
		}
		t.Fatal(err)
	}
	marker := filepath.Join(root, "ran")
	adapter := Adapter{Name: "pinned", Dir: planted, BuildArgs: touchMarkerArgs(marker)}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "turn")
	assertVictimUntouched(t, victim, marker)
}

func TestAgentWorkDirSwapRefused(t *testing.T) {
	l := newTestLive(t)
	tools := protocol.New(l)
	root, victim := makeVictimDir(t)
	planted := filepath.Join(root, "kiln-swapped")
	if err := os.Mkdir(planted, 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		assertWindowsWorkDirSwapBlocked(t, tools, planted, victim)
		return
	}
	adapterDirOpened = func() {
		if err := os.Rename(planted, planted+".old"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(victim, planted); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { adapterDirOpened = func() {} })
	marker := filepath.Join(root, "ran")
	adapter := Adapter{Name: "swapped", Dir: planted, BuildArgs: func(string) []string { return []string{"/usr/bin/touch", marker} }}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), tools, adapter, "http://127.0.0.1:1", "turn")
	assertVictimUntouched(t, victim, marker)
}

func assertWindowsWorkDirSwapBlocked(t *testing.T, tools *protocol.Tools, planted, victim string) {
	t.Helper()
	var hookCalled bool
	var renameErr, removeErr error
	adapterDirOpened = func() {
		hookCalled = true
		renameErr = os.Rename(planted, planted+".old")
		removeErr = os.Remove(planted)
	}
	t.Cleanup(func() { adapterDirOpened = func() {} })
	adapter := Adapter{Name: "swapped", Dir: planted, BuildArgs: func(string) []string { return []string{"cmd.exe", "/c", "exit", "0"} }}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), tools, adapter, "http://127.0.0.1:1", "turn")
	if !hookCalled || renameErr == nil || removeErr == nil {
		t.Fatalf("windows swap guard failed: called=%v rename=%v remove=%v", hookCalled, renameErr, removeErr)
	}
	if entries, _ := os.ReadDir(victim); len(entries) != 0 {
		t.Errorf("wrote %d entries into victim", len(entries))
	}
}
