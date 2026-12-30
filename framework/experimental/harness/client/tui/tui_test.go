package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/inproc"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

func newRenderTestTUI(t *testing.T) (*TUI, *bytes.Buffer) {
	t.Helper()
	buf := &bytes.Buffer{}
	return &TUI{
		Session: ids.NewSessionID(), Profile: "default", Model: "zai:glm-5.1", WebURL: "http://localhost:8421",
		out: buf, width: 120, height: 10,
	}, buf
}

func newSnapshotTUI() *TUI {
	return &TUI{
		Session: ids.NewSessionID(), Profile: "default", Model: "zai:glm-5.1", WebURL: "http://localhost:8421",
		out: &bytes.Buffer{}, width: 120, height: 40,
	}
}

func newBareTUI() *TUI { return &TUI{Session: ids.NewSessionID(), out: &bytes.Buffer{}} }

type recordingDispatcher struct {
	mu   sync.Mutex
	cmds []control.Command
}

func (r *recordingDispatcher) Dispatch(_ context.Context, _ control.Client, cmd control.Command) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, cmd)
	return nil
}

func newRecordingTUI() (*TUI, *recordingDispatcher) {
	rec := &recordingDispatcher{}
	return &TUI{
		Session: ids.NewSessionID(),
		Client:  inproc.New(ids.NewClientID(), control.IdentityHuman, nil, rec),
		out:     &bytes.Buffer{},
	}, rec
}

func pushEvent(t *testing.T, tui *TUI, seq uint64, ev control.Event) {
	t.Helper()
	env, err := control.EncodeEvent(seq, ev, tui.Session, ids.NewClientID(), time.Now())
	if err != nil {
		t.Fatalf("encode event: %v", err)
	}
	tui.renderEvent(env)
}

func pushText(t *testing.T, tui *TUI, seq uint64, text string) {
	t.Helper()
	pushEvent(t, tui, seq, control.TextDelta{Text: text})
}

func pushThinking(t *testing.T, tui *TUI, seq uint64, text string) {
	t.Helper()
	pushEvent(t, tui, seq, control.ThinkingDelta{Block: jsonStr(t, text)})
}

func pushBashCall(t *testing.T, tui *TUI, seq uint64, args string) {
	t.Helper()
	pushEvent(t, tui, seq, control.ToolCallStarted{CallID: ids.NewCallID(), Tool: "Bash", Args: json.RawMessage(args)})
}

func pushResult(t *testing.T, tui *TUI, seq uint64, text string) {
	t.Helper()
	pushEvent(t, tui, seq, control.ToolResult{CallID: ids.NewCallID(), Content: []control.ContentBlock{{Type: "text", Text: text}}})
}

func askFor(tool string) control.PermissionRequested {
	return control.PermissionRequested{CallID: ids.NewCallID(), Tool: tool, Args: json.RawMessage(`{}`)}
}

func typeLine(tui *TUI, line string) {
	tui.input = []rune(line)
	tui.submit()
}

func jsonStr(t *testing.T, s string) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func numbered(prefix string, n int) string {
	lines := make([]string, n)
	for i := range lines {
		lines[i] = fmt.Sprintf("%s-%04d", prefix, i)
	}
	return strings.Join(lines, "\n")
}

func hasLine(lines []string, sub string) bool {
	for _, ln := range lines {
		if strings.Contains(ln, sub) {
			return true
		}
	}
	return false
}

func freezeClock(t *testing.T, start int64) *int64 {
	t.Helper()
	clock := start
	prev := nowFn
	nowFn = func() int64 { return clock }
	t.Cleanup(func() { nowFn = prev })
	return &clock
}

// ---------- Alt screen, signals, Ctrl-C, truncate ----------

func TestAltScreenEnablesAltScrollNotMouseTracking(t *testing.T) {
	buf := &bytes.Buffer{}
	(&TUI{out: buf}).enterAltScreen()
	got := buf.String()
	if !strings.Contains(got, "\x1b[?1007h") {
		t.Errorf("enterAltScreen missing ?1007h: %q", got)
	}
	for _, bad := range []string{"\x1b[?1000h", "\x1b[?1002h", "\x1b[?1003h", "\x1b[?1006h"} {
		if strings.Contains(got, bad) {
			t.Errorf("enterAltScreen enabled mouse tracking %q", bad)
		}
	}
}

func TestExitAltScreenDisablesAltScroll(t *testing.T) {
	buf := &bytes.Buffer{}
	(&TUI{out: buf}).exitAltScreen()
	got := buf.String()
	if !strings.Contains(got, "\x1b[?1007l") || !strings.Contains(got, "\x1b[?1049l") {
		t.Errorf("exitAltScreen missing disable sequences: %q", got)
	}
}

func TestTruncate(t *testing.T) {
	for _, c := range []struct {
		in, want string
		max      int
	}{{"hello", "hello", 10}, {"hello world", "hello…", 6}, {"x", "x", 1}, {"", "", 0}} {
		if got := truncate(c.in, c.max); got != c.want {
			t.Errorf("truncate(%q, %d) = %q, want %q", c.in, c.max, got, c.want)
		}
	}
}

func TestCtrlCWindow(t *testing.T) {
	clock := freezeClock(t, 1_000_000_000)
	tui := &TUI{}
	if tui.handleCtrlC() {
		t.Fatal("first Ctrl-C shouldn't exit")
	}
	*clock = 2_500_000_000
	if !tui.handleCtrlC() {
		t.Fatal("second Ctrl-C within 2s should exit")
	}
	tui.lastCtrlC = 0
	*clock = 10_000_000_000
	if tui.handleCtrlC() {
		t.Fatal("fresh Ctrl-C shouldn't exit")
	}
	*clock = 13_000_000_000
	if tui.handleCtrlC() {
		t.Fatal("Ctrl-C >2s apart shouldn't exit")
	}
}

func TestASecondQuitSignalEndsTheLoop(t *testing.T) {
	tui, _ := newRenderTestTUI(t)
	sig := make(chan os.Signal, 2)
	sig <- syscall.SIGINT
	sig <- syscall.SIGTERM
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := tui.loop(ctx, nil, nil, sig, nil, nil); err != nil {
		t.Fatalf("second quit signal did not end loop: %v", err)
	}
}

// ---------- Markdown, fences, tool-call literals, markers ----------

func TestDrawLeavesFencedCodeAsWritten(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.height = 40
	tui.scrollback = []string{
		"← Run this:", "```bash", "# install the deps", "pip install -r requirements.txt", "```",
		"and call `f(**opts)`:", "```python", "def f(*args, **kwargs): return g(**kwargs)", "```",
		"# After", "→ next prompt", "```", "# unclosed fence stays in one message", "← **done**",
	}
	tui.draw()
	raw := buf.String()
	out := stripANSI(raw)
	for _, want := range []string{"# install the deps", "def f(*args, **kwargs): return g(**kwargs)"} {
		if !strings.Contains(out, want) {
			t.Errorf("fenced code line %q rewritten:\n%s", want, out)
		}
	}
	if strings.Contains(raw, ansiBold+"install the deps") || !strings.Contains(raw, ansiBold+"After") || strings.Contains(out, "**done**") || !strings.Contains(raw, ansiBold+"done") {
		t.Errorf("fence/markdown styling mismatch:\n%q", raw)
	}
}

func TestDrawKnowsAFenceOpenedAboveTheWindow(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.scrollback = []string{"← Script:", "```bash"}
	for range 30 {
		tui.scrollback = append(tui.scrollback, "# step")
	}
	tui.draw()
	if strings.Count(stripANSI(buf.String()), "# step") == 0 {
		t.Errorf("scrolled-off fence not tracked:\n%s", stripANSI(buf.String()))
	}
}

func TestAMarkerLineInsideAFencedReplyStaysCode(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.height = 40
	pushEvent(t, tui, 1, control.TextDelta{Text: "Output:\n```\n● literal\n# keep this hash\n```\n# After"})
	tui.draw()
	raw := buf.String()
	if strings.Contains(raw, ansiBold+"keep this hash") || !strings.Contains(raw, ansiBold+"After") {
		t.Errorf("marker inside fenced reply broke fence tracking:\n%q", raw)
	}
}

func TestDrawLeavesToolCallArgumentsAsWritten(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.width, tui.height = 60, 40
	tui.scrollback = []string{"● Bash(echo **literal**)", "● Glob(" + strings.Repeat("x", 60) + " **/wrapped**.go)"}
	tui.appendMultiline("● ", "Bash({\"cmd\":\n\"echo **second-line**\"})")
	tui.scrollback = append(tui.scrollback, "← **done**")
	tui.draw()
	raw := buf.String()
	out := stripANSI(raw)
	for _, want := range []string{"**literal**", "**/wrapped**", "**second-line**"} {
		if !strings.Contains(out, want) {
			t.Errorf("tool-call text %q lost stars:\n%s", want, out)
		}
	}
	for _, s := range []string{"literal", "/wrapped", "second-line"} {
		if strings.Contains(raw, ansiBold+s) {
			t.Errorf("tool-call text %q drew bold", s)
		}
	}
	if !strings.Contains(raw, ansiBold+"done") {
		t.Errorf("reply after tool calls lost bold:\n%q", raw)
	}
}

func TestEntryMarkersAreOneList(t *testing.T) {
	for _, m := range entryMarkers {
		line := m.glyph + " Glob(src/*.go, *_test.go)"
		if got := bodyLine(line); !strings.HasPrefix(got, bodyLineMarker) {
			t.Errorf("%s: bodyLine did not guard marker: %q", m.glyph, got)
		}
		f := fenceTracker{open: true}
		if f.next(line) || f.open {
			t.Errorf("%s: entry line did not end open fence", m.glyph)
		}
		if m.wholeLine {
			if got := colorizeMarker(line); got != m.color+line+ansiReset {
				t.Errorf("%s: whole-line marker = %q", m.glyph, got)
			}
			continue
		}
		want := m.color + m.glyph + ansiReset + " "
		colored := colorizeMarker(line)
		if !strings.HasPrefix(renderMarkdownInline(colored), want) {
			t.Errorf("%s: marker altered by markdown", m.glyph)
		}
		if p, _ := splitColoredMarker(colored); p != want {
			t.Errorf("%s: splitColoredMarker = %q, want %q", m.glyph, p, want)
		}
	}
}

func TestAToolCallEndsAnUnclosedFence(t *testing.T) {
	var f fenceTracker
	f.next("← Run:")
	f.next("```bash")
	if f.next("● Bash(ls)") {
		t.Fatal("tool call line after unclosed fence drawn as code")
	}
}

func TestRenderMarkdownInlineBold(t *testing.T) {
	got := renderMarkdownInline("hello **world**")
	if !strings.Contains(got, ansiBold) || !strings.Contains(got, "world") || strings.Contains(stripANSI(got), "**") {
		t.Errorf("bold render mismatch: %q", got)
	}
}

func TestRenderMarkdownInlineCode(t *testing.T) {
	got := renderMarkdownInline("run `ls -la` first")
	if !strings.Contains(got, ansiDim) || !strings.Contains(stripANSI(got), "`ls -la`") {
		t.Errorf("code render mismatch: %q", got)
	}
}

func TestRenderMarkdownHeadingsBolded(t *testing.T) {
	got := renderMarkdownInline("### File Operations")
	if !strings.Contains(got, ansiBold) || strings.Contains(stripANSI(got), "### ") || !strings.Contains(stripANSI(got), "File Operations") {
		t.Errorf("heading render mismatch: %q", got)
	}
}

func TestMarkdownLeavesUnmarkedTextAlone(t *testing.T) {
	if got := renderMarkdownInline("plain text with no markup"); got != "plain text with no markup" {
		t.Errorf("plain text modified: %q", got)
	}
}

// ---------- Permissions ----------

func TestPermissionPromptsQueueInOrder(t *testing.T) {
	tui, rec := newRecordingTUI()
	bash, write := askFor("Bash"), askFor("Write")
	pushEvent(t, tui, 1, bash)
	pushEvent(t, tui, 2, write)
	typeLine(tui, "y")
	typeLine(tui, "n")
	if len(rec.cmds) != 2 {
		t.Fatalf("sent %d commands, want 2", len(rec.cmds))
	}
	first, ok1 := rec.cmds[0].(control.AnswerPermission)
	second, ok2 := rec.cmds[1].(control.AnswerPermission)
	if !ok1 || !ok2 || first.CallID != bash.CallID || first.Decision != control.DecisionAllow || second.CallID != write.CallID || second.Decision != control.DecisionDeny {
		t.Errorf("unexpected permission answers: %+v", rec.cmds)
	}
}

func TestResolvedPromptFreesInput(t *testing.T) {
	for name, resolve := range map[string]func(control.PermissionRequested) control.Event{
		"tool result": func(p control.PermissionRequested) control.Event {
			return control.ToolResult{CallID: p.CallID, IsError: true}
		},
		"turn ended": func(control.PermissionRequested) control.Event { return control.TurnEnded{} },
		"cancelled":  func(control.PermissionRequested) control.Event { return control.Cancelled{} },
	} {
		t.Run(name, func(t *testing.T) {
			tui, rec := newRecordingTUI()
			p := askFor("Bash")
			pushEvent(t, tui, 1, p)
			pushEvent(t, tui, 2, resolve(p))
			typeLine(tui, "fix the test")
			if len(rec.cmds) != 1 {
				t.Fatalf("sent %d commands", len(rec.cmds))
			}
			if _, ok := rec.cmds[0].(control.SendInput); !ok {
				t.Fatalf("sent %T, want SendInput", rec.cmds[0])
			}
		})
	}
}

func TestRenderEventPermissionRequestedSurfaces(t *testing.T) {
	tui := newBareTUI()
	pushEvent(t, tui, 1, control.PermissionRequested{CallID: ids.NewCallID(), Tool: "Bash", Args: json.RawMessage(`{"cmd":"rm -rf /"}`)})
	if !hasLine(tui.scrollback, "Bash") || len(tui.pendingPermissions) != 1 {
		t.Errorf("permission not surfaced/queued: %v", tui.scrollback)
	}
}

func TestDecodePermissionAnswer(t *testing.T) {
	for _, c := range []struct {
		in    string
		dec   control.Decision
		scope control.PermitScope
	}{
		{"y", control.DecisionAllow, control.ScopeOnce},
		{"YES", control.DecisionAllow, control.ScopeOnce},
		{"a", control.DecisionAllow, control.ScopeSessionWide},
		{"t", control.DecisionAllow, control.ScopeTool},
		{"", control.DecisionDeny, control.ScopeOnce},
		{"n", control.DecisionDeny, control.ScopeOnce},
		{"garbage", control.DecisionDeny, control.ScopeOnce},
	} {
		if dec, scope, _ := decodePermissionAnswer(c.in); dec != c.dec || scope != c.scope {
			t.Errorf("decodePermissionAnswer(%q) = (%s,%s), want (%s,%s)", c.in, dec, scope, c.dec, c.scope)
		}
	}
}

func TestSubmitAnswersPendingPermission(t *testing.T) {
	tui := newBareTUI()
	tui.pendingPermissions = []control.PermissionRequested{askFor("Bash")}
	typeLine(tui, "y")
	if len(tui.pendingPermissions) != 0 || !hasLine(tui.scrollback, "allow once") {
		t.Errorf("submit did not answer pending permission: pending=%d scroll=%v", len(tui.pendingPermissions), tui.scrollback)
	}
}

// ---------- Rendering, polish, events ----------

func TestDrawAppliesGutter(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.scrollback = []string{"hello"}
	tui.draw()
	for i, line := range strings.Split(stripANSI(buf.String()), "\r\n") {
		if i > 0 && line != "" {
			if !strings.HasPrefix(line, "  ") {
				t.Errorf("line %d missing gutter: %q", i, line)
			}
			break
		}
	}
}

func TestColorizeMarkerWrapsMarkerOnly(t *testing.T) {
	got := colorizeMarker("← assistant text")
	if !strings.Contains(got, ansiCyan) || !strings.Contains(got, "assistant text") {
		t.Errorf("colorizeMarker mismatch: %q", got)
	}
}

func TestThinkingCollapseAfterText(t *testing.T) {
	clock := freezeClock(t, 1_000_000_000)
	tui := newBareTUI()
	pushThinking(t, tui, 1, "Let me think about this hard problem")
	*clock += 5 * 1_000_000_000
	pushText(t, tui, 2, "Here's my answer")
	if !hasLine(tui.scrollback, "cogitated for 5s") || hasLine(tui.scrollback, "Let me think") {
		t.Errorf("thinking collapse mismatch: %v", tui.scrollback)
	}
}

func TestCogitatedFor(t *testing.T) {
	for ns, want := range map[int64]string{
		1_000_000_000: "cogitated for 1s", 8 * 1_000_000_000: "cogitated for 8s",
		67 * 1_000_000_000: "cogitated for 1m 7s", (8*60 + 7) * 1_000_000_000: "cogitated for 8m 7s",
	} {
		if got := cogitatedFor(ns); got != want {
			t.Errorf("cogitatedFor(%d) = %q, want %q", ns, got, want)
		}
	}
}

func TestTurnEndedAddsSeparator(t *testing.T) {
	tui, _ := newRenderTestTUI(t)
	tui.width = 80
	pushEvent(t, tui, 1, control.TurnEnded{Turn: 1, Reason: "complete"})
	if len(tui.scrollback) < 2 || !strings.HasPrefix(tui.scrollback[len(tui.scrollback)-2], "── ") {
		t.Errorf("missing separator rule: %v", tui.scrollback)
	}
}

func TestDrawIncludesStatusLine(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.draw()
	out := buf.String()
	for _, want := range []string{"default", "zai:glm-5.1", "http://localhost:8421"} {
		if !strings.Contains(out, want) {
			t.Errorf("status line missing %q", want)
		}
	}
	if !strings.HasPrefix(out, "\x1b[2J\x1b[H") {
		t.Errorf("missing clear+home prefix")
	}
}

func TestDrawIncludesScrollbackContents(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.scrollback = []string{"→ user input line", "← assistant reply"}
	tui.draw()
	if out := stripANSI(buf.String()); !strings.Contains(out, "→ user input line") || !strings.Contains(out, "← assistant reply") {
		t.Errorf("scrollback missing from draw: %q", out)
	}
}

func TestDrawIncludesInputPrompt(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.input = []rune("hello world")
	tui.draw()
	if out := buf.String(); !strings.Contains(out, "> ") || !strings.Contains(out, "hello world") {
		t.Errorf("input prompt/buffer missing: %q", out)
	}
}

func TestDrawTruncatesLongLines(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.scrollback = []string{strings.Repeat("x", 500)}
	tui.draw()
	for line := range strings.SplitSeq(buf.String(), "\r\n") {
		if strings.Contains(line, "xxxxxxxxxxxxxxxxxxxx") && len(line) > tui.width+10 {
			t.Errorf("line not truncated: len=%d width=%d", len(line), tui.width)
		}
	}
}

func TestRenderEventAppendsTextDeltaToLastAssistantLine(t *testing.T) {
	tui := newBareTUI()
	pushText(t, tui, 1, "Hello, ")
	pushText(t, tui, 2, "world.")
	if len(tui.scrollback) != 1 || !strings.Contains(tui.scrollback[0], "Hello, world.") {
		t.Errorf("text deltas not coalesced: %v", tui.scrollback)
	}
}

func TestRenderEventNewLineAfterTurnEnded(t *testing.T) {
	tui := newBareTUI()
	pushText(t, tui, 1, "first")
	pushEvent(t, tui, 2, control.TurnEnded{Turn: 1, Reason: "complete"})
	pushText(t, tui, 3, "second")
	if len(tui.scrollback) < 2 {
		t.Fatalf("expected separate lines after TurnEnded: %v", tui.scrollback)
	}
}

func TestRenderEventSurfacesError(t *testing.T) {
	tui := newBareTUI()
	pushEvent(t, tui, 1, control.Error{Reason: control.ReasonRateLimited, Message: "rate limit hit"})
	if !hasLine(tui.scrollback, "rate limit hit") {
		t.Errorf("error not surfaced: %v", tui.scrollback)
	}
}

func TestHandleKeyTypingAndBackspace(t *testing.T) {
	tui := newBareTUI()
	for _, c := range []byte("abc") {
		if tui.handleKey([]byte{c}) {
			t.Fatalf("typing %q triggered exit", c)
		}
	}
	if string(tui.input) != "abc" {
		t.Errorf("input = %q, want abc", string(tui.input))
	}
	tui.handleKey([]byte{0x7f})
	if string(tui.input) != "ab" {
		t.Errorf("after backspace = %q, want ab", string(tui.input))
	}
}

func TestHandleKeyEnterSubmitsViaClient(t *testing.T) {
	tui := newBareTUI()
	typeLine(tui, "hello")
	if !hasLine(tui.scrollback, "hello") || string(tui.input) != "" {
		t.Errorf("submit failed: scroll=%v input=%q", tui.scrollback, string(tui.input))
	}
}

func TestHandleKeyCtrlDOnEmptyExits(t *testing.T) {
	if !newBareTUI().handleKey([]byte{0x04}) {
		t.Error("Ctrl-D on empty buffer should exit")
	}
}

func TestHandleKeyCtrlDWithBufferDoesNotExit(t *testing.T) {
	tui := newBareTUI()
	tui.input = []rune("x")
	if tui.handleKey([]byte{0x04}) {
		t.Error("Ctrl-D with text should not exit")
	}
}

func TestToolResultSplitsEmbeddedNewlines(t *testing.T) {
	tui := newBareTUI()
	pushResult(t, tui, 1, "first line\nsecond line\nthird")
	for i, line := range tui.scrollback {
		if strings.Contains(line, "\n") {
			t.Errorf("scrollback[%d] has embedded newline: %q", i, line)
		}
	}
	for _, want := range []string{"first line", "second line", "third"} {
		if !hasLine(tui.scrollback, want) {
			t.Errorf("lost line %q: %v", want, tui.scrollback)
		}
	}
}

func TestToolResultEmptyShowsNoOutput(t *testing.T) {
	tui := newBareTUI()
	pushResult(t, tui, 1, "")
	if !hasLine(tui.scrollback, "(no output)") {
		t.Errorf("empty result not shown as (no output): %v", tui.scrollback)
	}
}

func TestRenderToolCallStartedShowsToolName(t *testing.T) {
	tui := newBareTUI()
	pushBashCall(t, tui, 1, `{"cmd":"ls"}`)
	if !hasLine(tui.scrollback, "Bash") || !hasLine(tui.scrollback, "●") {
		t.Errorf("ToolCallStarted mismatch: %v", tui.scrollback)
	}
}

func TestRenderToolResultShowsResult(t *testing.T) {
	tui := newBareTUI()
	pushResult(t, tui, 1, "file contents")
	if !hasLine(tui.scrollback, "⎿") {
		t.Errorf("success result missing ⎿: %v", tui.scrollback)
	}
	tui = newBareTUI()
	pushEvent(t, tui, 1, control.ToolResult{CallID: ids.NewCallID(), Content: []control.ContentBlock{{Type: "text", Text: "boom"}}, IsError: true})
	if !hasLine(tui.scrollback, "⎿") || !hasLine(tui.scrollback, "✗") {
		t.Errorf("error result missing ⎿ or ✗: %v", tui.scrollback)
	}
}

func TestRenderThinkingDeltaShowsBubble(t *testing.T) {
	tui := newBareTUI()
	pushThinking(t, tui, 1, "Let me think about this...")
	if !hasLine(tui.scrollback, "…") || !hasLine(tui.scrollback, "Let me think") {
		t.Errorf("thinking mismatch: %v", tui.scrollback)
	}
}

func TestThinkingCoalesces(t *testing.T) {
	tui := newBareTUI()
	for i, chunk := range []string{"part1 ", "part2 ", "part3"} {
		pushThinking(t, tui, uint64(i+1), chunk)
	}
	if len(tui.scrollback) != 1 || !strings.Contains(tui.scrollback[0], "part1 part2 part3") {
		t.Errorf("thinking didn't coalesce: %v", tui.scrollback)
	}
}

func TestContinuationLinesAreFlushLeft(t *testing.T) {
	tui := newBareTUI()
	pushText(t, tui, 1, "intro\n## Section\n- bullet item")
	if len(tui.scrollback) < 3 {
		t.Fatalf("not split: %v", tui.scrollback)
	}
	for _, line := range tui.scrollback {
		if strings.Contains(line, "## Section") && strings.HasPrefix(line, " ") {
			t.Errorf("heading indented: %q", line)
		}
	}
}

func TestTextDeltaWithEmbeddedNewlines(t *testing.T) {
	tui := newBareTUI()
	pushText(t, tui, 1, "Great question! Here's what I can help you with:\n\n## Scaffolding\n\n- Generate entities")
	for i, line := range tui.scrollback {
		if strings.ContainsAny(line, "\r\n") {
			t.Errorf("scrollback[%d] has CR/LF: %q", i, line)
		}
	}
	if len(tui.scrollback) == 0 || !strings.HasPrefix(tui.scrollback[0], "← ") || !slices.ContainsFunc(tui.scrollback, func(line string) bool { return strings.TrimSpace(line) == "## Scaffolding" }) {
		t.Errorf("multiline text delta mismatch: %v", tui.scrollback)
	}
}

func TestTextDeltaStreamingPreservesCoalescing(t *testing.T) {
	tui := newBareTUI()
	for i, chunk := range []string{"Hello", ", ", "world", "!"} {
		pushText(t, tui, uint64(i+1), chunk)
	}
	if len(tui.scrollback) != 1 || !strings.HasSuffix(tui.scrollback[0], "Hello, world!") {
		t.Errorf("coalescing mismatch: %v", tui.scrollback)
	}
}

// ---------- Wrapping & scrolling ----------

func TestWrapLineBreaksAtWidth(t *testing.T) {
	long := strings.Repeat("x", 250)
	visual := wrapLine(long, 80)
	if len(visual) < 3 || strings.Join(visual, "") != long {
		t.Fatalf("wrap mismatch: %d lines", len(visual))
	}
	for i, line := range visual {
		if utf8.RuneCountInString(line) > 80 {
			t.Errorf("line %d exceeds width: %d", i, utf8.RuneCountInString(line))
		}
	}
}

func TestWrapLineShortStaysSingle(t *testing.T) {
	if got := wrapLine("hello", 80); len(got) != 1 || got[0] != "hello" {
		t.Errorf("short line modified: %v", got)
	}
}

func TestDrawWrapsLongScrollbackLine(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.width, tui.height = 40, 10
	tui.scrollback = []string{strings.Repeat("a", 100)}
	tui.draw()
	if rows := strings.Count(buf.String(), "aaaaaaaaaaaaaaaaaaaa"); rows < 3 {
		t.Errorf("100-char line rendered as %d rows, want >= 3", rows)
	}
}

func TestPageUpScrollsBack(t *testing.T) {
	tui, _ := newRenderTestTUI(t)
	tui.height = 6
	tui.scrollback = make([]string, 50)
	tui.handleKey([]byte("\x1b[5~"))
	if tui.scrollOffset == 0 {
		t.Error("PageUp didn't scroll")
	}
	tui.handleKey([]byte("\x1b[6~"))
	if tui.scrollOffset != 0 {
		t.Errorf("PageDown offset = %d, want 0", tui.scrollOffset)
	}
}

func TestSubmitResetsScrollOffset(t *testing.T) {
	tui := newBareTUI()
	tui.scrollOffset = 50
	typeLine(tui, "hi")
	if tui.scrollOffset != 0 {
		t.Errorf("scrollOffset = %d, want 0", tui.scrollOffset)
	}
}

func TestTurnEndedClosesAssistantLine(t *testing.T) {
	tui := newBareTUI()
	pushText(t, tui, 1, "first turn")
	pushEvent(t, tui, 2, control.TurnEnded{Turn: 1, Reason: "complete"})
	pushText(t, tui, 3, "second turn")
	if !hasLine(tui.scrollback, "← second turn") {
		t.Errorf("second turn didn't open fresh assistant line: %v", tui.scrollback)
	}
}

func TestWordWrapBreaksAtSpaces(t *testing.T) {
	out := wrapLine("authentication, database connections, or configuration, I can provide accurate, framework-specific guidance and code snippets without", 40)
	if len(out) < 3 {
		t.Fatalf("expected >=3 lines, got %d", len(out))
	}
	for i, line := range out {
		if utf8.RuneCountInString(line) > 40 || strings.HasSuffix(line, "authent") {
			t.Errorf("bad wrap line %d: %q", i, line)
		}
	}
}

func TestWordWrapNeverBreaksShortWord(t *testing.T) {
	rejoined := strings.Join(wrapLine("the quick brown fox jumps over the lazy dog", 20), " ")
	for _, w := range []string{"the quick brown", "jumps", "over"} {
		if !strings.Contains(rejoined, w) {
			t.Errorf("word %q lost: %q", w, rejoined)
		}
	}
}

func TestWordWrapHardBreakOnLongToken(t *testing.T) {
	if out := wrapLine(strings.Repeat("x", 100), 40); len(out) < 2 {
		t.Errorf("long token didn't hard-break: %v", out)
	}
}

func TestArrowUpScrollsBack(t *testing.T) {
	tui := newBareTUI()
	tui.handleKey([]byte("\x1b[A"))
	tui.handleKey([]byte("\x1b[A"))
	if tui.scrollOffset != 2 {
		t.Errorf("two Ups: offset = %d, want 2", tui.scrollOffset)
	}
	tui.handleKey([]byte("\x1b[B"))
	if tui.scrollOffset != 1 {
		t.Errorf("Down: offset = %d, want 1", tui.scrollOffset)
	}
}

func TestMouseWheelScroll(t *testing.T) {
	tui := newBareTUI()
	tui.handleKey([]byte("\x1b[<64;10;20M"))
	if tui.scrollOffset != 3 {
		t.Errorf("wheel up = %d, want 3", tui.scrollOffset)
	}
	tui.handleKey([]byte("\x1b[<65;10;20M"))
	if tui.scrollOffset != 0 {
		t.Errorf("wheel down = %d, want 0", tui.scrollOffset)
	}
}

func TestHomeKeyScrollsToTop(t *testing.T) {
	tui, _ := newRenderTestTUI(t)
	tui.scrollback = make([]string, 200)
	tui.handleKey([]byte("\x1b[H"))
	tui.draw()
	if tui.scrollOffset == 0 {
		t.Error("Home didn't scroll")
	}
}

func TestEndKeyReturnsToTail(t *testing.T) {
	tui := newBareTUI()
	tui.scrollOffset = 50
	tui.handleKey([]byte("\x1b[F"))
	if tui.scrollOffset != 0 {
		t.Errorf("End offset = %d, want 0", tui.scrollOffset)
	}
}

func TestCtrlOExpandsInPlaceAfterTheScrollbackCapTrims(t *testing.T) {
	tui := newSnapshotTUI()
	pushBashCall(t, tui, 1, `{}`)
	pushResult(t, tui, 2, numbered("file", 10))
	pushText(t, tui, 3, numbered("line", 996))
	if len(tui.scrollback) != maxScrollback {
		t.Fatalf("len = %d, want %d", len(tui.scrollback), maxScrollback)
	}
	tui.handleKey([]byte{0x0f})
	if len(tui.scrollback) > maxScrollback {
		t.Fatalf("Ctrl-O grew past cap: %d", len(tui.scrollback))
	}
	all := strings.Join(tui.scrollback, "\n")
	if strings.Contains(all, "Ctrl-O to expand") {
		t.Fatal("hint line still present after Ctrl-O")
	}
	for i := range 996 {
		if want := fmt.Sprintf("line-%04d", i); !strings.Contains(all, want) {
			t.Fatalf("Ctrl-O overwrote %q", want)
		}
	}
}

func TestThinkingCollapsesWholeAfterTheScrollbackCapTrims(t *testing.T) {
	tui := newSnapshotTUI()
	pushText(t, tui, 1, numbered("keep", 10))
	pushEvent(t, tui, 2, control.TurnEnded{})
	pushThinking(t, tui, 3, numbered("think", 995))
	if len(tui.scrollback) != maxScrollback {
		t.Fatalf("len = %d, want %d", len(tui.scrollback), maxScrollback)
	}
	pushText(t, tui, 4, "answer")
	if hasLine(tui.scrollback, "think-") {
		t.Fatal("thinking line survived collapse after cap trim")
	}
}

func TestProgressTruncationKeepsUTF8Whole(t *testing.T) {
	tui := newSnapshotTUI()
	pushEvent(t, tui, 1, control.ToolCallProgress{CallID: ids.NewCallID(), Partial: strings.Repeat("é", 300)})
	for _, line := range tui.scrollback {
		if !utf8.ValidString(line) {
			t.Fatalf("invalid UTF-8: %q", line)
		}
	}
}

func TestAnErrorResultShowsEightLines(t *testing.T) {
	tui := newSnapshotTUI()
	pushEvent(t, tui, 1, control.ToolResult{CallID: ids.NewCallID(), IsError: true, Content: []control.ContentBlock{{Type: "text", Text: numbered("err", 12)}}})
	all := strings.Join(tui.scrollback, "\n")
	if !strings.Contains(all, "err-0007") || strings.Contains(all, "err-0008") || !strings.Contains(all, "+4 lines") {
		t.Fatalf("error result did not show first 8 lines:\n%s", all)
	}
}

func TestWrapLineBreaksAtTheLastSpaceThatFits(t *testing.T) {
	if got := strings.Join(wrapLine("aaa bbbbb cc", 6), "|"); got != "aaa|bbbbb|cc" {
		t.Fatalf("wrapLine = %q", got)
	}
}

func TestModalLineHoldsNoNewline(t *testing.T) {
	if got := sanitizeModalText("a\nb"); got != "a b" {
		t.Fatalf("sanitizeModalText = %q, want %q", got, "a b")
	}
}

func TestSlashCommandsSplitBetweenLocalAndEngine(t *testing.T) {
	tui, rec := newRecordingTUI()
	typeLine(tui, "/help")
	if len(rec.cmds) != 0 || tui.modal == nil {
		t.Fatalf("/help sent %d cmds, modal=%v", len(rec.cmds), tui.modal != nil)
	}
	typeLine(tui, "/sessions:list")
	if len(rec.cmds) != 1 {
		t.Fatalf("unclaimed slash sent %d cmds, want 1", len(rec.cmds))
	}
	if in, ok := rec.cmds[0].(control.SendInput); !ok || !strings.Contains(fmt.Sprint(in.Content), "/sessions:list") {
		t.Fatalf("sent %#v, want SendInput", rec.cmds[0])
	}
}

func TestSearchLeavesTheQuitKeysWorking(t *testing.T) {
	tui := newBareTUI()
	tui.handleKey([]byte{0x12})
	if tui.handleKey([]byte{0x03}) || !tui.handleKey([]byte{0x03}) {
		t.Error("with Ctrl-R search open, the second Ctrl-C should exit")
	}
	tui = newBareTUI()
	tui.handleKey([]byte{0x12})
	if !tui.handleKey([]byte{0x04}) {
		t.Error("with Ctrl-R search open, Ctrl-D on an empty buffer should exit")
	}
}

func TestNewBindsTheClientAndStdio(t *testing.T) {
	c := inproc.New(ids.NewClientID(), control.IdentityHuman, nil, &recordingDispatcher{})
	tui := New(c, "sess-1")
	if tui.Client != c || tui.ClientID != c.ID() || tui.Session != "sess-1" || tui.out != os.Stdout || tui.in != os.Stdin {
		t.Errorf("New(client) = client %v id %q session %q, want the client's id on stdio", tui.Client, tui.ClientID, tui.Session)
	}
	if bare := New(nil, "sess-2"); bare.ClientID != "" || bare.Client != nil {
		t.Errorf("New(nil) carries client id %q", bare.ClientID)
	}
}

func TestRunRefusesAStdinThatIsNoTerminal(t *testing.T) {
	if term.IsTerminal(int(os.Stdin.Fd())) {
		t.Skip("stdin is a terminal; Run would take it over")
	}
	tui, out := newRenderTestTUI(t)
	err := tui.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "stdin is not a terminal") || out.Len() != 0 {
		t.Fatalf("Run = %v after writing %q, want a refusal before any output", err, out.String())
	}
}

func TestLoopServesEverySourceUntilTheKeysClose(t *testing.T) {
	tui, out := newRenderTestTUI(t)
	events, keys := make(chan control.EventEnvelope), make(chan []byte)
	winch, spin := make(chan os.Signal), make(chan time.Time)
	done := make(chan error, 1)
	go func() { done <- tui.loop(context.Background(), events, keys, nil, winch, spin) }()

	spin <- time.Time{}
	env, err := control.EncodeEvent(1, control.TurnStarted{Turn: 1, Content: []control.ContentBlock{{Type: "text", Text: "hello"}}}, tui.Session, ids.NewClientID(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	events <- env
	spin <- time.Time{}
	spin <- time.Time{}
	winch <- syscall.SIGINT
	keys <- []byte("héllo")
	keys <- nil
	close(keys)
	if err := <-done; err != nil {
		t.Fatalf("loop = %v, want nil once the keys close", err)
	}
	if tui.spinnerFrame != 2 || string(tui.input) != "héllo" || !hasLine(tui.scrollback, "→ hello") {
		t.Errorf("spinner at frame %d, input %q, scrollback %q; want frame 2, the pasted input and the turn's text", tui.spinnerFrame, string(tui.input), tui.scrollback)
	}
	if tui.width == 120 && tui.height == 10 {
		t.Error("a resize signal did not re-read the terminal size")
	}
	if !strings.Contains(stripANSI(out.String()), "working…") {
		t.Errorf("the spinner line was never drawn: %q", stripANSI(out.String()))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := tui.loop(ctx, nil, nil, nil, nil, nil); err != context.Canceled {
		t.Errorf("loop under a cancelled context = %v, want context.Canceled", err)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func TestReadKeysForwardsEachReadAndClosesAtTheEnd(t *testing.T) {
	collect := func(ctx context.Context, in io.Reader) []string {
		tui, keys := &TUI{in: in}, make(chan []byte, 4)
		tui.readKeys(ctx, keys)
		var got []string
		for bs := range keys {
			got = append(got, string(bs))
		}
		return got
	}
	if got := collect(context.Background(), iotest.OneByteReader(strings.NewReader("ab"))); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("keys = %q, want one send per read until EOF", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := collect(ctx, strings.NewReader("ab")); got != nil {
		t.Errorf("a cancelled reader still forwarded %q", got)
	}

	ctx, cancel = context.WithCancel(context.Background())
	tui, unread := &TUI{in: readFunc(func(p []byte) (int, error) { cancel(); return copy(p, "x"), nil })}, make(chan []byte)
	tui.readKeys(ctx, unread)
	if _, open := <-unread; open {
		t.Error("readKeys sent a key after its context ended")
	}
}

func TestQuietInputsLeaveTheScreenAlone(t *testing.T) {
	tui, _ := newRenderTestTUI(t)
	pushEvent(t, tui, 1, control.TurnStarted{Turn: 1})
	before := slices.Clone(tui.scrollback)
	tui.renderEvent(control.EventEnvelope{Kind: "no-such-event"})
	if tui.handleKey(nil) || !slices.Equal(tui.scrollback, before) || !tui.hasActiveSpinner() {
		t.Fatalf("an undecodable event or an empty key changed the scrollback from %q to %q", before, tui.scrollback)
	}
	pushEvent(t, tui, 2, control.ThinkingDelta{Block: json.RawMessage("null")})
	pushThinking(t, tui, 3, "\x07\x1b")
	if tui.hasActiveSpinner() || tui.spinnerIdx != -1 || len(tui.scrollback) != 0 {
		t.Fatalf("empty thinking left the spinner or wrote a line: %q", tui.scrollback)
	}
	pushText(t, tui, 4, "answer")
	if !slices.Equal(tui.scrollback, []string{"← answer"}) {
		t.Errorf("scrollback = %q, want only the answer", tui.scrollback)
	}

	tui.searchActive, tui.searchQuery = true, "answex"
	tui.handleKey([]byte{0x7f})
	tui.handleKey([]byte{0x08})
	tui.handleKey([]byte{'e'})
	if tui.searchQuery != "answe" || len(tui.searchHits) != 1 {
		t.Errorf("search query %q with hits %v, want answe matching the one answer line", tui.searchQuery, tui.searchHits)
	}
	long := strings.Repeat("a", 81)
	if got := summarizeArgs([]byte(long)); got != long[:77]+"…" || summarizeArgs([]byte(long[:80])) != long[:80] {
		t.Errorf("summarizeArgs of 81 bytes = %q", got)
	}
}
