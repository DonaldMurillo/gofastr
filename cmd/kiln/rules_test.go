package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
)

func buildKiln(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "kiln")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build kiln: %v\n%s", err, out)
	}
	return bin
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func do(t *testing.T, client *http.Client, req *http.Request) (int, string) {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func runWithin(cmd *exec.Cmd, limit time.Duration) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		_ = cmd.Process.Kill()
		<-done
		return os.ErrDeadlineExceeded
	}
}

func waitForHTTP(t *testing.T, client *http.Client, url string) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("kiln serve never answered: %v", err)
		}
	}
}

func TestServeRunsBehindTheGuard(t *testing.T) {
	bin := buildKiln(t)
	port := freeLoopbackPort(t)
	addr := "127.0.0.1:" + strconv.Itoa(port)
	cmd := exec.Command(bin, "serve", "--addr", addr, "--journal", ":memory:", "--agent", "none")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+cmd.Dir, "USERPROFILE="+cmd.Dir)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	base := "http://" + addr
	client := &http.Client{Timeout: 2 * time.Second}
	waitForHTTP(t, client, base+"/kiln/world")

	rebound, _ := http.NewRequest(http.MethodGet, base+"/kiln/world", nil)
	rebound.Host = "attacker.example:" + strconv.Itoa(port)
	if code, body := do(t, client, rebound); code != http.StatusForbidden || !strings.Contains(body, "DNS-rebinding") {
		t.Errorf("rebound Host: %d %q", code, body)
	}
	cross, _ := http.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{}`))
	cross.Header.Set("Origin", "http://attacker.example")
	if code, body := do(t, client, cross); code != http.StatusForbidden || !strings.Contains(body, "cross-origin") {
		t.Errorf("cross-origin POST: %d %q", code, body)
	}
}

func checkStdioJSONRPC(t *testing.T, mode, stdout string) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n") {
		if line == "" {
			continue
		}
		var frame struct {
			JSONRPC string `json:"jsonrpc"`
		}
		if err := json.Unmarshal([]byte(line), &frame); err != nil || frame.JSONRPC != "2.0" {
			t.Errorf("%s: non-JSON-RPC line on stdout: %q", mode, line)
		}
	}
}

func TestStdioModesWriteOnlyFrames(t *testing.T) {
	bin, dir := buildKiln(t), t.TempDir()
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}` + "\n"
	for _, mode := range []struct{ name, stdin string }{{"mcp", initialize}, {"acp", ""}} {
		cmd := exec.Command(bin, mode.name, "--no-http", "--journal", ":memory:")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "HOME="+dir, "USERPROFILE="+dir)
		cmd.Stdin = strings.NewReader(mode.stdin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := runWithin(cmd, 30*time.Second); err != nil {
			t.Fatalf("%s: %v\n%s", mode.name, err, stderr.String())
		}
		if stderr.Len() == 0 {
			t.Errorf("%s: expected startup log on stderr", mode.name)
		}
		checkStdioJSONRPC(t, mode.name, stdout.String())
	}
}

func isExecCommandExe(call *ast.CallExpr) (matched, viaServeArgs bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Command" {
		return false, false
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Name != "exec" || len(call.Args) != 2 || call.Ellipsis == token.NoPos {
		return false, false
	}
	if id, ok := call.Args[0].(*ast.Ident); !ok || id.Name != "exe" {
		return false, false
	}
	if inner, ok := call.Args[1].(*ast.CallExpr); ok {
		if fn, ok := inner.Fun.(*ast.Ident); ok && fn.Name == "serveArgs" {
			return true, true
		}
	}
	return true, false
}

func findFuncDecl(file *ast.File, name string) *ast.FuncDecl {
	for _, d := range file.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return fn
		}
	}
	return nil
}

func TestRunAgentStartsServeWithServeArgs(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	runAgentFn := findFuncDecl(file, "runAgent")
	if runAgentFn == nil {
		t.Fatal("runAgent not found")
	}
	commands, viaServeArgs := 0, 0
	ast.Inspect(runAgentFn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if m, v := isExecCommandExe(call); m {
				commands++
				if v {
					viaServeArgs++
				}
			}
		}
		return true
	})
	if commands != 1 || viaServeArgs != 1 {
		t.Fatalf("commands=%d viaServeArgs=%d, want 1/1", commands, viaServeArgs)
	}
}

// --- Sweep rules ---

func TestAgentBodyIsCapped(t *testing.T) {
	r := router.New()
	mountAgentRoutes(r, NewAdapterStore(Adapter{}), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kiln/agent", strings.NewReader(`{"name":"`+strings.Repeat("a", maxAgentBody)+`"}`)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized body: status %d, want 400", rec.Code)
	}
}

func TestAgentStateListsAdaptersInNameOrder(t *testing.T) {
	avail := agentState(NewAdapterStore(Adapter{}))["available"].([]map[string]any)
	names := make([]string, 0, len(avail))
	for _, a := range avail {
		if _, ok := a["installed"].(bool); !ok {
			t.Fatalf("adapter %v missing installed flag", a["name"])
		}
		names = append(names, a["name"].(string))
	}
	if !sort.StringsAreSorted(names) || len(names) != len(adapters) {
		t.Fatalf("available = %v", names)
	}
}

func TestAgentCancelEndpointKeepsAdapter(t *testing.T) {
	store := NewAdapterStore(Adapter{Name: "kept", BuildArgs: func(string) []string { return nil }})
	causes := make(chan error, 1)
	store.SetTurnCancel(func(c error) { causes <- c })
	r := router.New()
	mountAgentRoutes(r, store, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kiln/agent/cancel", nil))
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["cancelled"] != true {
		t.Fatalf("cancel answered %s", rec.Body.String())
	}
	select {
	case c := <-causes:
		if !errors.Is(c, errCancelledByUser) {
			t.Fatalf("cause = %v", c)
		}
	default:
		t.Fatal("in-flight turn was not cancelled")
	}
	if store.Get().Name != "kept" || store.InFlight() {
		t.Fatalf("cancel changed adapter or left in-flight")
	}
}

func TestCancelHookPanicIsRecovered(t *testing.T) {
	store := NewAdapterStore(Adapter{})
	store.SetTurnCancel(func(error) { panic("hook\nforged line") })
	store.SetTurnCancel(func(error) {})
	store.Set(Adapter{})
	store.SetTurnCancel(func(error) { panic("again") })
	store.CancelInFlight()
}

func TestSafeBuildArgsRecoversPanic(t *testing.T) {
	a := Adapter{Name: "boom", BuildArgs: func(string) []string { panic("argv") }}
	if argv := safeBuildArgs(log.New(io.Discard, "", 0), a, "hi"); argv != nil {
		t.Fatalf("argv = %v, want nil", argv)
	}
}

func TestDestructiveIntentForcesPlan(t *testing.T) {
	for _, msg := range []string{
		"delete the posts entity", "remove the field", "drop users", "please WIPE everything", "rebuild it",
		"reset the seeds", "Clear All pages", "scrap that", "tear down the app",
	} {
		if got := enrichPrompt(msg); !strings.Contains(got, "propose_plan") || !strings.Contains(got, "Wait for the user's next message confirming") || !strings.HasSuffix(got, msg) {
			t.Errorf("enrichPrompt(%q) = %q", msg, got)
		}
	}
	if got := enrichPrompt("add a posts entity"); got != "add a posts entity" {
		t.Errorf("constructive request rewritten: %q", got)
	}
}

func TestAgentStdoutCap(t *testing.T) {
	if maxAgentStdout != 4<<20 {
		t.Fatalf("maxAgentStdout = %d, want 4 MiB", maxAgentStdout)
	}
}

func TestShutdownWaitOutlastsTurnWaitDelay(t *testing.T) {
	if agentShutdownWait <= agentTurnWaitDelay {
		t.Fatalf("agentShutdownWait %v <= agentTurnWaitDelay %v", agentShutdownWait, agentTurnWaitDelay)
	}
}

func checkCancelCauseNote(t *testing.T, cause error, want string) {
	t.Helper()
	l := newTestLive(t)
	ctx, cancel := context.WithCancelCause(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel(cause) }()
	a := Adapter{Name: "sleep", BuildArgs: func(string) []string { return []string{"/bin/sleep", "5"} }}
	runOneAgentTurn(ctx, log.New(io.Discard, "", 0), protocol.New(l), a, "http://127.0.0.1:1", "hi")
	if text := sessionChatText(l, 0); !strings.Contains(text, want) || !strings.Contains(text, "partial work above is preserved") {
		t.Errorf("cause %v: chat %q missing %q", cause, text, want)
	}
}

func TestCancelledTurnJournalsItsCause(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sleep")
	}
	for cause, want := range map[error]string{
		errAgentSwitched:          "superseded by agent harness switch",
		errSupersededByNewMessage: "superseded by newer message",
		errCancelledByUser:        "cancelled by user",
		errors.New("other"):       "(turn cancelled:",
	} {
		checkCancelCauseNote(t, cause, want)
	}
}

func TestInstallSkillSyncsEmbeddedCopy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path, err := installSkill()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".claude", "skills", "kiln", "SKILL.md"); path != want {
		t.Fatalf("path = %s, want %s", path, want)
	}
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := installSkill(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != kilnSkillContent || kilnSkillPath() != path {
		t.Fatal("stale skill not replaced or path mismatch")
	}
}

func TestAgentServeBindsLoopback(t *testing.T) {
	args := serveArgs(8765, "/j.jsonl")
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--addr 127.0.0.1:8765") || !isLoopbackBindAddr("127.0.0.1:8765") || !strings.Contains(joined, "--journal /j.jsonl") || args[0] != "serve" {
		t.Fatalf("serve args %q", joined)
	}
}

func TestPrintFreezeDiffIsSorted(t *testing.T) {
	sess := journal.NewSession()
	for _, n := range []string{"zeta", "alpha", "mid", "beta", "omega"} {
		sess.World.Entities[n] = &world.Entity{Name: n}
	}
	for _, p := range []string{"/z", "/a", "/m"} {
		sess.World.Pages[p] = &world.Page{Path: p}
	}
	var buf bytes.Buffer
	printFreezeDiff(&buf, sess)
	out := buf.String()
	order := func(items ...string) {
		last := -1
		for _, it := range items {
			if at := strings.Index(out, it); at <= last {
				t.Fatalf("%q out of order in:\n%s", it, out)
			} else {
				last = at
			}
		}
	}
	order("+ alpha", "+ beta", "+ mid", "+ omega", "+ zeta")
	order("+ /a:", "+ /m:", "+ /z:")
}

func TestInstalledSkillReachesEveryAdapter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path, err := installSkill()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(adapters["pi"].BuildArgs("hi"), "\x00"), "--skill\x00"+path) {
		t.Errorf("pi argv has no --skill %s", path)
	}
	for _, name := range []string{"codex", "claude-code", "omp"} {
		if !strings.Contains(strings.Join(adapters[name].BuildArgs("hi"), " "), "<kiln-skill>") {
			t.Errorf("%s argv missing <kiln-skill>", name)
		}
	}
}

func TestContractForbidsFileTools(t *testing.T) {
	if !strings.Contains(kilnContractPreamble, "Do NOT use Read, Write, Edit") {
		t.Fatal("contract preamble missing file tool prohibition")
	}
}

func TestTurnRunsInAFreshChildDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/pwd")
	}
	l := newTestLive(t)
	fixed := filepath.Join(t.TempDir(), "kiln-fixed")
	a := Adapter{Name: "pwd", Dir: fixed, BuildArgs: func(string) []string { return []string{"/bin/pwd"} }}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), protocol.New(l), a, "http://127.0.0.1:1", "hi")
	var cwd string
	l.ReadSession(func(s *journal.Session) {
		for _, e := range s.Chat {
			if e.Message != nil && strings.Contains(e.Message.Text, "kiln-fixed") {
				cwd = strings.TrimSpace(e.Message.Text)
			}
		}
	})
	real, _ := filepath.EvalSymlinks(fixed)
	if filepath.Dir(cwd) != real || !strings.HasPrefix(filepath.Base(cwd), "turn-") {
		t.Fatalf("turn ran in %q, want turn-* under %q", cwd, real)
	}
}

func TestSupersedeCancelsWithNewMessageCause(t *testing.T) {
	store := NewAdapterStore(Adapter{})
	causes := make(chan error, 1)
	store.SetTurnCancel(func(c error) { causes <- c })
	store.SetTurnCancel(func(error) {})
	if c := <-causes; !errors.Is(c, errSupersededByNewMessage) {
		t.Fatalf("cause = %v", c)
	}
}

func TestCustomAgentFlagDefaultsOff(t *testing.T) {
	if parseFlags(nil).allowCustom {
		t.Fatal("--allow-custom-agent defaults on")
	}
}

func TestEveryBuiltinAdapterHasIsolatedDir(t *testing.T) {
	for name, a := range adapters {
		if a.Dir == "" || filepath.Dir(a.Dir) != filepath.Clean(os.TempDir()) {
			t.Errorf("adapter %q Dir = %q", name, a.Dir)
		}
	}
}

func TestFreezeDiffWritesNothing(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "j.jsonl")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "out")
	if code := runFreeze([]string{"--journal", path, "--dir", out, "--diff"}); code != 0 {
		t.Fatalf("runFreeze --diff = %d", code)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("--diff created %s (%v)", out, err)
	}
}
