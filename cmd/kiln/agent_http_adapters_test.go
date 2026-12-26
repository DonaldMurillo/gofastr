package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/DonaldMurillo/gofastr/sqlite/stdlib"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/kiln/chat"
	"github.com/DonaldMurillo/gofastr/kiln/db"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
	"github.com/DonaldMurillo/gofastr/kiln/live"
	"github.com/DonaldMurillo/gofastr/kiln/protocol"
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
	start := time.Now()
	if calls, errs := countToolsAndErrors(l, start); calls != 0 || errs != 0 {
		t.Errorf("before turn: %d tools, %d errors", calls, errs)
	}
	for _, tool := range []string{"reset_session", "add_page", "add_page"} {
		call(tool)
	}
	if calls, errs := countToolsAndErrors(l, start); calls != 2 || errs != 2 {
		t.Errorf("after reset: %d tools, %d errors, want 2/2", calls, errs)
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
