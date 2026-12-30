package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/internal/fileperm/filepermtest"
	"github.com/DonaldMurillo/gofastr/internal/outputtest"
	"github.com/DonaldMurillo/gofastr/kiln/chat"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
	"github.com/DonaldMurillo/gofastr/kiln/world"
	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"
)

func newTestLive(t *testing.T) *live.Live {
	t.Helper()
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp() })
	if err != nil {
		t.Fatalf("live.New: %v", err)
	}
	return l
}

func newEphemeralLive(t *testing.T, name string) *live.Live {
	t.Helper()
	d, cleanup, err := db.EphemeralSQLite(name)
	if err != nil {
		t.Fatalf("ephemeral db: %v", err)
	}
	t.Cleanup(cleanup)
	l, err := live.New(journal.NewMemory(), func() *framework.App { return framework.NewApp(framework.WithDB(d)) })
	if err != nil {
		t.Fatalf("live.New: %v", err)
	}
	return l
}

func sessionChatText(l *live.Live, from int) string {
	var b strings.Builder
	l.ReadSession(func(sess *journal.Session) {
		for _, e := range sess.Chat[from:] {
			if e.Message != nil {
				b.WriteString(e.Message.Text)
			}
		}
	})
	return b.String()
}

// --- Adapter resolution & contracts ---

func TestResolveAdapter(t *testing.T) {
	for _, tc := range []struct {
		name, input, wantArgv0 string
		wantOK                 bool
	}{
		{"empty is none", "", "", false},
		{"explicit none", "none", "", false},
		{"custom freeform cmd", "/bin/echo hi", "/bin/echo", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, ok := resolveAdapter(tc.input)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			argv := a.BuildArgs("hello")
			if len(argv) == 0 || argv[0] != tc.wantArgv0 || argv[len(argv)-1] != "hello" {
				t.Fatalf("argv = %#v, want [%q ... \"hello\"]", argv, tc.wantArgv0)
			}
		})
	}
}

func TestResolveAdapterCustomBuildArgs(t *testing.T) {
	a, ok := resolveAdapter("custombin --flag1 value1 --flag2")
	want := []string{"custombin", "--flag1", "value1", "--flag2", "--", "the prompt"}
	if !ok || !reflect.DeepEqual(a.BuildArgs("the prompt"), want) {
		t.Fatalf("ok=%v got=%#v want=%#v", ok, a.BuildArgs("the prompt"), want)
	}
}

func TestOMPAdapterPinsGLM52AndKilnBoundary(t *testing.T) {
	a := adapters["omp"]
	argv := a.BuildArgs("build the app")
	joined := strings.Join(argv, " ")
	for _, want := range []string{"omp", "--model glm-5.2", "--tools bash", "--append-system-prompt", "--auto-approve", "--no-session", "$KILN_URL"} {
		if !strings.Contains(joined, want) {
			t.Errorf("OMP argv missing %q: %v", want, argv)
		}
	}
	if argv[len(argv)-1] != "build the app" || a.Dir == "" {
		t.Errorf("OMP trailing prompt or Dir invalid: last=%q dir=%q", argv[len(argv)-1], a.Dir)
	}
}

func TestAdapterAutoOrderPrefersOMP(t *testing.T) {
	if len(adapterAutoOrder) == 0 || adapterAutoOrder[0] != "omp" {
		t.Fatalf("adapterAutoOrder = %v, want omp first", adapterAutoOrder)
	}
}

func TestPiAdapterIncludesSkillFlag(t *testing.T) {
	if kilnSkillPath() == "" {
		t.Skip("kiln skill not installed at ~/.claude/skills/kiln/SKILL.md")
	}
	argv := adapters["pi"].BuildArgs("hi")
	for i := 0; i < len(argv)-1; i++ {
		if argv[i] == "--skill" && strings.HasSuffix(argv[i+1], "SKILL.md") {
			return
		}
	}
	t.Errorf("pi argv missing '--skill <kiln-skill-path>': %v", argv)
}

func TestCodexAdapterPrependsSkillToPrompt(t *testing.T) {
	if kilnSkillPath() == "" {
		t.Skip("kiln skill not installed at ~/.claude/skills/kiln/SKILL.md")
	}
	a := adapters["codex"]
	argv := a.BuildArgs("real prompt")
	if len(argv) < 3 {
		t.Fatalf("codex argv too short: %v", argv)
	}
	prompt := argv[len(argv)-1]
	for _, want := range []string{"<kiln-system>", "<kiln-skill>", "real prompt"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("codex prompt missing %q", want)
		}
	}
	if a.Dir == "" {
		t.Error("codex adapter should set Dir")
	}
}

func flagValue(argv []string, flag string) (string, bool) {
	for i := 0; i < len(argv)-1; i++ {
		if argv[i] == flag {
			return argv[i+1], true
		}
	}
	return "", false
}

func TestClaudeCodeAdapterEnforcesKilnContract(t *testing.T) {
	a := adapters["claude-code"]
	argv := a.BuildArgs("real prompt")
	if len(argv) == 0 || argv[0] != "claude" {
		t.Fatalf("claude argv malformed: %v", argv)
	}
	if tools, ok := flagValue(argv, "--tools"); !ok || tools != "Bash" {
		t.Errorf("--tools = %q (ok=%v), want Bash", tools, ok)
	}
	if sys, ok := flagValue(argv, "--append-system-prompt"); !ok || !strings.Contains(sys, "$KILN_URL") {
		t.Errorf("--append-system-prompt missing $KILN_URL (ok=%v)", ok)
	}
	if a.Dir == "" || argv[len(argv)-1] != "real prompt" {
		t.Errorf("claude Dir=%q last=%q", a.Dir, argv[len(argv)-1])
	}
}

func TestPiAdapterIncludesContractPreamble(t *testing.T) {
	argv := adapters["pi"].BuildArgs("real prompt")
	last := argv[len(argv)-1]
	if !strings.Contains(last, "<kiln-system>") || !strings.Contains(last, "real prompt") {
		t.Errorf("pi prompt missing contract or text: %q", last)
	}
}

func TestKilnContractPreambleMentionsTheBoundary(t *testing.T) {
	for _, needle := range []string{"$KILN_URL", "world", "Do NOT"} {
		if !strings.Contains(kilnContractPreamble, needle) {
			t.Errorf("kilnContractPreamble missing %q", needle)
		}
	}
}

func anyTokenHasWhitespace(args []string) bool {
	for _, a := range args {
		if strings.ContainsAny(a, " \t\n\r") {
			return true
		}
	}
	return false
}

func TestResolveAdapterFreeformMatchesBuiltin(t *testing.T) {
	for name, want := range adapters {
		prefix := spawnPrefix(want.BuildArgs(""))
		if anyTokenHasWhitespace(prefix) {
			continue
		}
		spawn := strings.Join(prefix, " ")
		if got, ok := resolveAdapter(spawn); !ok || got.Name != name {
			t.Errorf("%s: resolveAdapter(%q) = (%q, %v), want %q", name, spawn, got.Name, ok, name)
		}
	}
}

func countArg(argv []string, target string) int {
	n := 0
	for _, a := range argv {
		if a == target {
			n++
		}
	}
	return n
}

func TestDashPromptIsNotAFlag(t *testing.T) {
	const msg = "--tools=Read fix the header"
	custom, ok := resolveAdapter("mycli --json")
	if !ok {
		t.Fatal("custom freeform should resolve")
	}
	given, _ := resolveAdapter("mycli --json --")
	for name, a := range map[string]Adapter{
		"omp": adapters["omp"], "claude-code": adapters["claude-code"],
		"custom": custom, "custom --": given,
	} {
		argv := a.BuildArgs(msg)
		if n := len(argv); n < 2 || argv[n-1] != msg || argv[n-2] != "--" || countArg(argv, "--") != 1 {
			t.Errorf("%s: bad end-of-options tail in %q", name, argv)
		}
	}
	if got := spawnPrefix([]string{"x", "-p", "--", "msg"}); !reflect.DeepEqual(got, []string{"x", "-p"}) {
		t.Errorf("spawnPrefix kept marker: %q", got)
	}
	for _, name := range []string{"pi", "codex"} {
		last := adapters[name].BuildArgs(msg)
		if p := last[len(last)-1]; !strings.HasPrefix(p, "<kiln-system>\n") || !strings.HasSuffix(p, msg) {
			t.Errorf("%s: prompt missing <kiln-system> lead: %q", name, p)
		}
	}
}

func TestResolveAdapterUnknownName(t *testing.T) {
	a, ok := resolveAdapter("not-a-real-agent-name-xyz")
	if !ok {
		t.Skip("unknown bare name treated as a custom command name")
	}
	if a.Detect == nil || a.Detect() {
		t.Errorf("bogus name Detect invalid (nil=%v)", a.Detect == nil)
	}
}

// --- Agent HTTP endpoints, store, stdout cap, watcher summary, skill JSON ---

func TestWriteJSONAnswersEncodingFailure(t *testing.T) {
	for _, value := range []any{math.NaN(), make(chan int)} {
		w := httptest.NewRecorder()
		writeJSON(w, value)
		if w.Code != http.StatusInternalServerError || w.Body.Len() == 0 || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("response = %d %q hdr=%v", w.Code, w.Body.String(), w.Header())
		}
	}
}

func TestAgentHTTPGetReturnsCurrentAndAvailable(t *testing.T) {
	r := router.New()
	mountAgentRoutes(r, NewAdapterStore(Adapter{}), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/kiln/agent", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	cur, _ := got["current"].(map[string]any)
	avail, _ := got["available"].([]any)
	if cur["name"] != "none" || len(avail) != len(adapters) || got["in_flight"] != false {
		t.Errorf("unexpected agent state: %v", got)
	}
}

func TestAgentHTTPSetAcceptsCustomAndCancelsInflight(t *testing.T) {
	store := NewAdapterStore(Adapter{})
	r := router.New()
	mountAgentRoutes(r, store, nil)

	cancelled := make(chan error, 1)
	store.SetTurnCancel(func(cause error) { cancelled <- cause })
	if !store.InFlight() {
		t.Fatal("expected in_flight=true")
	}
	prevAllow := allowCustomAgent
	allowCustomAgent = true
	t.Cleanup(func() { allowCustomAgent = prevAllow })

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kiln/agent", bytes.NewBufferString(`{"name":"custom","custom":"echo hi"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] != true {
		t.Errorf("ok = %v", got["ok"])
	}
	select {
	case cause := <-cancelled:
		if !errors.Is(cause, errAgentSwitched) {
			t.Errorf("cancel cause = %v", cause)
		}
	default:
		t.Fatal("Set() did not cancel in-flight turn")
	}
	if store.Get().BuildArgs("ping") == nil || store.InFlight() {
		t.Errorf("custom adapter not active or still in-flight")
	}
}

func TestAgentHTTPSetUnknownReturnsError(t *testing.T) {
	r := router.New()
	mountAgentRoutes(r, NewAdapterStore(Adapter{}), nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/kiln/agent", bytes.NewBufferString(`{"name":"nonexistent-binary-xyz"}`)))
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["ok"] == true {
		t.Errorf("expected ok=false, got %v", got)
	}
}

func TestAgentTurnStdoutIsCapped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell probe")
	}
	l := newEphemeralLive(t, "kiln-agent-stdout-cap")
	adapter := Adapter{Name: "flood", BuildArgs: func(string) []string {
		return []string{"/bin/sh", "-c", "head -c 6291456 /dev/zero | tr '\\0' 'a'"}
	}}
	runOneAgentTurn(context.Background(), log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "hello")
	var reply int
	l.ReadSession(func(sess *journal.Session) {
		for _, e := range sess.Chat {
			if e.Kind == journal.KindChatAssistant && e.Message != nil {
				reply = len(e.Message.Text)
			}
		}
	})
	if reply == 0 || reply > maxAgentStdout {
		t.Fatalf("assistant reply is %d bytes, want 1..%d", reply, maxAgentStdout)
	}
}

func TestStaleTurnClearKeepsLiveCancel(t *testing.T) {
	store := NewAdapterStore(Adapter{Name: "test"})
	ctxA, cancelA := context.WithCancelCause(context.Background())
	defer cancelA(nil)
	regA := store.SetTurnCancel(cancelA)

	ctxB, cancelB := context.WithCancelCause(context.Background())
	defer cancelB(nil)
	regB := store.SetTurnCancel(cancelB)

	<-ctxA.Done()
	store.ClearTurnCancel(regA)
	if !store.InFlight() {
		t.Fatalf("stale clear ended live turn B")
	}
	store.ClearTurnCancel(regB)
	if store.InFlight() {
		t.Fatalf("own-token clear did not end turn")
	}

	regA = store.SetTurnCancel(cancelA)
	_ = store.SetTurnCancel(cancelB)
	<-ctxA.Done()
	store.ClearTurnCancel(regA)
	if !store.CancelInFlight() {
		t.Fatal("SECURITY: CancelInFlight failed after stale clear")
	}
	select {
	case <-ctxB.Done():
	default:
		t.Fatal("SECURITY: live turn B was not cancelled")
	}
}

func killPIDFromFile(path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Signal(os.Kill)
		}
	}
}

func TestKilnAgentTurnPipeWedge(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX process-group probe")
	}
	l := newEphemeralLive(t, "kiln-agentturn-red")
	pidFile := filepath.Join(t.TempDir(), "holder.pid")
	script := filepath.Join(t.TempDir(), "adapter.sh")
	if err := os.WriteFile(script, []byte("sleep 300 &\necho $! > \""+pidFile+"\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	adapter := Adapter{Name: "red-wedge", BuildArgs: func(string) []string { return []string{"/bin/sh", script} }}

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	started := time.Now()
	go func() {
		runOneAgentTurn(ctx, log.New(io.Discard, "", 0), protocol.New(l), adapter, "http://127.0.0.1:1", "hello")
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Errorf("SECURITY: runOneAgentTurn still blocked %s after context fired", time.Since(started).Round(time.Millisecond))
	}
	killPIDFromFile(pidFile)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

func TestTurnSummary(t *testing.T) {
	for _, tc := range []struct {
		name          string
		tools, errors int
		dur           time.Duration
		wantParts     []string
	}{
		{"happy path many tools", 5, 0, 23 * time.Second, []string{"✓", "turn complete", "5 tools", "23s"}},
		{"single tool singularizes", 1, 0, 800 * time.Millisecond, []string{"1 tool", "800ms"}},
		{"errors flip prefix and add count", 11, 2, 47 * time.Second, []string{"⚠", "11 tools", "2 errors", "47s"}},
		{"single error singularizes", 3, 1, 5 * time.Second, []string{"⚠", "1 error", "5.0s"}},
		{"chat-only reply mentions no tools", 0, 0, 1200 * time.Millisecond, []string{"no tools used", "1.2s"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := turnSummary(tc.tools, tc.errors, tc.dur)
			if !strings.HasPrefix(got, "[") || !strings.HasSuffix(got, "]") {
				t.Errorf("not bracketed: %q", got)
			}
			for _, p := range tc.wantParts {
				if !strings.Contains(got, p) {
					t.Errorf("summary %q missing %q", got, p)
				}
			}
		})
	}
}

func TestTurnCountsItsToolsAcrossAReset(t *testing.T) {
	l := newTestLive(t)
	chat.New(l, protocol.New(l)).Mount(l.Aux())
	call := func(tool string) {
		req := httptest.NewRequest(http.MethodPost, "/kiln/tool/"+tool, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		l.Aux().ServeHTTP(httptest.NewRecorder(), req)
	}
	for range 5 {
		call("add_page")
	}
	priorIDs := chatEntryIDs(l)
	if len(priorIDs) == 0 {
		t.Fatal("expected chat entry ids after prior tool calls")
	}
	if calls, errs := countToolsAndErrors(l, priorIDs); calls != 0 || errs != 0 {
		t.Errorf("before turn: %d tools, %d errors", calls, errs)
	}
	call("add_page")
	if calls, errs := countToolsAndErrors(l, priorIDs); calls != 1 || errs != 1 {
		t.Errorf("after one call: %d tools, %d errors, want 1/1", calls, errs)
	}
	priorIDs = chatEntryIDs(l)
	for _, tool := range []string{"reset_session", "add_page", "add_page"} {
		call(tool)
	}
	if calls, errs := countToolsAndErrors(l, priorIDs); calls != 2 || errs != 2 {
		t.Errorf("after reset: %d tools, %d errors, want 2/2", calls, errs)
	}
}

func TestTurnCountsItsToolsAcrossUndo(t *testing.T) {
	l := newTestLive(t)
	chat.New(l, protocol.New(l)).Mount(l.Aux())
	call := func(tool, body string) protocol.Result {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/kiln/tool/"+tool, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		l.Aux().ServeHTTP(rec, req)
		var res protocol.Result
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("POST /kiln/tool/%s: decode %v: %s", tool, err, rec.Body.String())
		}
		return res
	}
	call("add_page", `{}`)
	call("add_page", `{}`)
	if res := call("add_entity", `{"entity":{"name":"posts","fields":[{"name":"title","type":"string"}]}}`); !res.OK {
		t.Fatalf("add_entity: %+v", res)
	}
	call("add_page", `{}`)
	priorIDs := chatEntryIDs(l)
	if res := call("undo", `{}`); !res.OK {
		t.Fatalf("undo: %+v", res)
	}
	var retained int
	l.ReadSession(func(sess *journal.Session) { retained = len(sess.Chat) })
	if retained == 0 || retained >= len(priorIDs) {
		t.Fatalf("retained chat entries = %d (prior %d), want partial truncation", retained, len(priorIDs))
	}
	if calls, errs := countToolsAndErrors(l, priorIDs); calls != 0 || errs != 0 {
		t.Errorf("after undo: %d tools, %d errors, want 0/0", calls, errs)
	}
	call("add_page", `{}`)
	if calls, errs := countToolsAndErrors(l, priorIDs); calls != 1 || errs != 1 {
		t.Errorf("after post-undo call: %d tools, %d errors, want 1/1", calls, errs)
	}
}

func TestSkillJSONExamplesParse(t *testing.T) {
	blocks := strings.Split(kilnSkillContent, "```json")
	if len(blocks) < 2 {
		t.Fatal("skill.md lost its json examples")
	}
	for i, rest := range blocks[1:] {
		body, _, ok := strings.Cut(rest, "```")
		if !ok {
			t.Fatalf("json block %d unterminated", i+1)
		}
		var v any
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Errorf("json block %d failed: %v\n%s", i+1, err, body)
		}
	}
}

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

func runInProcess(t *testing.T, stdin string, mcpStdio, acpStdio bool, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, "stdin")
	if err := os.WriteFile(path, []byte(stdin), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	oldIn, loopback, custom := os.Stdin, kilnLoopbackBound, allowCustomAgent
	os.Stdin = in
	defer func() {
		os.Stdin, kilnLoopbackBound, allowCustomAgent = oldIn, loopback, custom
		in.Close()
		signal.Reset(os.Interrupt, syscall.SIGTERM)
	}()
	stderr = outputtest.Stderr(t, func() {
		stdout = outputtest.Stdout(t, func() { code = run(args, mcpStdio, acpStdio) })
	})
	return code, stdout, stderr
}

func TestRunInProcess(t *testing.T) {
	initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}` + "\n"
	journalFile := filepath.Join(t.TempDir(), "s.jsonl")
	notAFile := t.TempDir()
	for _, tc := range []struct {
		name     string
		mcp, acp bool
		stdin    string
		args     []string
		code     int
		stdout   string
		stderr   []string
	}{
		{"mcp answers initialize without http", true, false, initialize, []string{"--no-http", "--journal", ":memory:", "--agent", "some-agent -p"}, 0,
			`"serverInfo"`, []string{"journal:   (in-memory", "custom: some-agent -p not started: an agent works over HTTP, which is off"}},
		{"acp over a journal file", false, true, "", []string{"--no-http", "--journal", journalFile}, 0, "", []string{"journal:   " + journalFile}},
		{"stdio with http starts the agent watcher", true, false, "", []string{"--addr", "127.0.0.1:0", "--journal", ":memory:", "--agent", "some-agent -p"}, 0,
			"", []string{"Kiln runtime ready", "stdio transport active", "SKILL.md (synced)", "agent:     custom: some-agent -p"}},
		{"stdio survives a busy port", false, true, "", []string{"--addr", busyAddr(t), "--journal", ":memory:"}, 0, "", []string{"http:      off, and the panel with it"}},
		{"serve ends on a busy port", false, false, "", []string{"--addr", busyAddr(t), "--journal", ":memory:"}, 1, "", []string{"pass another --addr"}},
		{"journal that cannot be opened", true, false, initialize, []string{"--no-http", "--journal", notAFile}, 1, "", []string{"open journal " + notAFile}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runInProcess(t, tc.stdin, tc.mcp, tc.acp, tc.args...)
			if code != tc.code || !strings.Contains(stdout, tc.stdout) || (tc.stdout == "") != (stdout == "") {
				t.Errorf("exit %d with stdout %q, want exit %d and stdout containing %q\n%s", code, stdout, tc.code, tc.stdout, stderr)
			}
			for _, want := range tc.stderr {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr lacks %q:\n%s", want, stderr)
				}
			}
			checkStdioJSONRPC(t, tc.name, stdout)
		})
	}
}

func TestAnnounceAgentSaysWhyNoAgentRuns(t *testing.T) {
	for agentCmd, want := range map[string]string{
		"":          "(none: pass --agent auto to pick an installed CLI,",
		"auto":      "auto-detect found nothing on PATH (omp, claude-code, pi, codex)",
		"none":      "(none: explicit)",
		"bogus-cli": `"bogus-cli" is not a known adapter and its binary isn't on PATH`,
	} {
		var served, stdio bytes.Buffer
		if !announceAgent(log.New(&served, "", 0), agentCmd, Adapter{}, false, false, true) || !strings.Contains(served.String(), want) {
			t.Errorf("--agent %q over HTTP: log %q lacks %q, or the watcher was not started", agentCmd, served.String(), want)
		}
		if announceAgent(log.New(&stdio, "", 0), agentCmd, Adapter{}, false, true, true) || stdio.Len() != 0 {
			t.Errorf("--agent %q in a stdio mode must stay silent and start no watcher, logged %q", agentCmd, stdio.String())
		}
	}
}

func TestMainHelpAndAgentWithoutOMP(t *testing.T) {
	args := os.Args
	t.Cleanup(func() { os.Args = args })
	os.Args = []string{"kiln", "--help"}
	help := outputtest.Stderr(t, main)
	for _, want := range []string{"kiln agent [omp-args…]", "kiln serve [flags]", "kiln mcp   [flags]", "kiln acp   [flags]", "kiln freeze [flags]", "--journal path"} {
		if !strings.Contains(help, want) {
			t.Errorf("usage lacks %q", want)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PATH", home)
	var code int
	out := outputtest.Stderr(t, func() { code = runAgent(nil) })
	if code != 1 || !strings.Contains(out, "omp not found in PATH") {
		t.Fatalf("runAgent without omp = %d, stderr %q", code, out)
	}
	if got, err := os.ReadFile(filepath.Join(home, ".claude", "skills", "kiln", "SKILL.md")); err != nil || string(got) != kilnSkillContent {
		t.Fatalf("runAgent must sync the skill before it looks for omp: %v", err)
	}
}

func TestResolveAdapterNeedsTheCLIInstalled(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	for _, value := range []string{"auto", "omp", "claude-code", "--", "   "} {
		if a, ok := resolveAdapter(value); ok {
			t.Errorf("resolveAdapter(%q) = %q with nothing installed, want none", value, a.Name)
		}
	}
	name := "claude"
	if runtime.GOOS == "windows" {
		name += ".bat"
	}
	if err := os.WriteFile(filepath.Join(bin, name), []byte("exit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"auto", "claude-code"} {
		if a, ok := resolveAdapter(value); !ok || a.Name != "claude-code" {
			t.Errorf("resolveAdapter(%q) = %q, %v with only claude installed, want claude-code", value, a.Name, ok)
		}
	}
	if got := spawnPrefix(nil); len(got) != 0 {
		t.Errorf("spawnPrefix(nil) = %v", got)
	}
}

func TestRunFreezeWritesTheAppSpecAndReportsRefusals(t *testing.T) {
	dir := t.TempDir()
	journalOf := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	edit := func(id, op, payload string) string {
		return `{"id":"` + id + `","ts":"2026-01-01T00:00:00Z","kind":"world_edit","op":"` + op + `","payload":` + payload + "}\n"
	}
	good := journalOf("good.jsonl", edit("1", "set_app_config", `{"config":{"name":"blog","api_prefix":"api","debug_endpoints":true,"auth":{},"admin":{},"pwa":{}}}`)+
		edit("2", "add_entity", `{"entity":{"name":"posts","fields":[{"name":"title","type":"string","required":true}]}}`))
	out := filepath.Join(dir, "build")
	for _, tc := range []struct {
		name string
		args []string
		code int
		want []string
	}{
		{"writes", []string{"--journal", good, "--dir", out}, 0, []string{"[kiln freeze] warning: ", "[kiln freeze] wrote to " + out + "/", "  entities: 1  pages: 0  hooks: 0  routes: 0", "gofastr validate " + out + "/gofastr.yml"}},
		{"missing journal", []string{"--journal", filepath.Join(dir, "absent.jsonl")}, 1, []string{"absent.jsonl not found"}},
		{"corrupt journal", []string{"--journal", journalOf("corrupt.jsonl", "{not json}\n"+edit("2", "add_entity", `{"entity":{"name":"posts"}}`))}, 1, []string{"[kiln freeze] read: "}},
		{"unreplayable journal", []string{"--journal", journalOf("replay.jsonl", edit("1", "add_field", `{"entity":"ghosts","field":{"name":"a","type":"string"}}`))}, 1, []string{"[kiln freeze] replay: journal: apply entry 1"}},
		{"unwritable dir", []string{"--journal", good, "--dir", good}, 1, []string{"[kiln freeze] write: "}},
	} {
		var code int
		stderr := outputtest.Stderr(t, func() { code = runFreeze(tc.args) })
		if code != tc.code {
			t.Errorf("%s: exit %d, want %d\n%s", tc.name, code, tc.code, stderr)
		}
		for _, want := range tc.want {
			if !strings.Contains(stderr, want) {
				t.Errorf("%s: stderr lacks %q:\n%s", tc.name, want, stderr)
			}
		}
	}
	for _, name := range []string{"gofastr.yml", "world.json"} {
		if body, err := os.ReadFile(filepath.Join(out, name)); err != nil || !strings.Contains(string(body), "posts") {
			t.Errorf("%s: %v, want the posts entity in it", name, err)
		}
	}
}
