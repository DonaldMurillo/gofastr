package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	harnessTool "github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
)

const snapshotDir = "testdata/snapshots"

func checkSnapshot(t *testing.T, tui *TUI, name string) {
	t.Helper()
	if rb, ok := tui.out.(*bytes.Buffer); ok {
		rb.Reset()
	}
	tui.draw()
	frame := vtGrid(tui.out.(*bytes.Buffer).String(), tui.width, tui.height)
	writeSnapshot(t, name, frame)
}

func parseCSICursor(params string) (int, int) {
	r, c := 1, 1
	if params != "" {
		parts := strings.Split(params, ";")
		if parts[0] != "" {
			_, _ = fmt.Sscanf(parts[0], "%d", &r)
		}
		if len(parts) > 1 && parts[1] != "" {
			_, _ = fmt.Sscanf(parts[1], "%d", &c)
		}
	}
	return max(r-1, 0), max(c-1, 0)
}

func skipCSI(runes []rune, start int) (params string, final rune, end int) {
	j := start + 2
	for j < len(runes) && (runes[j] < '@' || runes[j] > '~') {
		j++
	}
	if j >= len(runes) {
		return "", 0, len(runes)
	}
	return string(runes[start+2 : j]), runes[j], j
}

func vtStep(grid [][]rune, row, col *int, c rune, w, h int) {
	switch c {
	case '\r':
		*col = 0
	case '\n':
		*row++
	case '\b':
		*col = max(*col-1, 0)
	default:
		if *row >= 0 && *row < h && *col >= 0 && *col < w {
			grid[*row][*col] = c
		}
		*col = min(*col+1, w-1)
	}
}

func vtGrid(raw string, w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	grid := make([][]rune, h)
	for i := range grid {
		grid[i] = []rune(strings.Repeat(" ", w))
	}
	runes := []rune(raw)
	row, col := 0, 0
	for i := 0; i < len(runes); i++ {
		if runes[i] == 0x1b && i+1 < len(runes) && runes[i+1] == '[' {
			params, final, end := skipCSI(runes, i)
			i = end
			if final == 'H' || final == 'f' {
				row, col = parseCSICursor(params)
			}
			continue
		}
		vtStep(grid, &row, &col, runes[i], w, h)
	}
	lines := make([]string, h)
	for i, r := range grid {
		lines[i] = strings.TrimRight(string(r), " ")
	}
	return strings.Join(lines, "\r\n")
}

func writeSnapshot(t *testing.T, name, frame string) {
	t.Helper()
	path := filepath.Join(snapshotDir, name+".txt")
	if err := os.MkdirAll(snapshotDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", snapshotDir, err)
	}
	body := fmt.Sprintf("# snapshot: %s\n# (lines below are the rendered frame, ANSI stripped)\n#\n%s", name, frame)
	if os.Getenv("GOFASTR_UPDATE_SNAPSHOTS") == "1" {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write snapshot: %v", err)
		}
		return
	}
	existing, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write initial snapshot: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("read snapshot: %v", err)
	}
	norm := func(s string) string { return strings.TrimSuffix(strings.ReplaceAll(s, "\r\n", "\n"), "\n") }
	if norm(string(existing)) != norm(body) {
		_ = os.WriteFile(path+".new", []byte(body), 0o644)
		t.Errorf("snapshot drift: %s", path)
	}
}

func fileList(n int) string {
	lines := make([]string, n)
	for i := range n {
		lines[i] = fmt.Sprintf("file-%02d.so", i+1)
	}
	return strings.Join(lines, "\n")
}

func assertModalContains(t *testing.T, tui *TUI, cmd string, wants ...string) {
	t.Helper()
	if handled, _ := tui.dispatchLocalSlash(cmd); !handled || tui.modal == nil {
		t.Fatalf("%s did not open modal (handled=%v)", cmd, handled)
	}
	body := strings.Join(tui.modal.lines, "\n")
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("%s modal missing %q:\n%s", cmd, want, body)
		}
	}
}

func TestSnapshot_Welcome(t *testing.T) {
	tui := newSnapshotTUI()
	tui.Session = "sess_01HARNESSWELCOMESNAPSHOT"
	tui.showWelcome()
	checkSnapshot(t, tui, "welcome")
}

func TestSnapshot_FullSession(t *testing.T) {
	tui := newSnapshotTUI()
	freezeClock(t, 1_700_000_000_000_000_000)

	typeLine(tui, "explain the changes on this worktree")
	pushThinking(t, tui, 1, "Looking at git status... ")
	pushThinking(t, tui, 2, "then I'll diff and read untracked files.")
	pushBashCall(t, tui, 3, `{"cmd":"git status"}`)
	pushResult(t, tui, 4, "On branch feature/i18n\nChanges not staged for commit:\n  (use \"git add <file>...\" to update what will be committed)\n\n\tmodified:   framework/experimental/harness/client/tui/terminal.go")
	pushText(t, tui, 5, "The worktree adds a new permission UI and fixes tool-result wrapping.\n\n### Highlights\n\n- **Multi-line results** are now split per source line\n- `[permission]` prompts route to `AnswerPermission`\n- Glyphs use text-presentation Unicode (no emoji)")
	pushEvent(t, tui, 6, control.CostIncremented{Provider: "zai", Model: "glm-5.1", InputTokens: 412, OutputTokens: 158, USD: 0.0093})
	pushEvent(t, tui, 7, control.TurnEnded{Turn: 1, Reason: "complete"})

	typeLine(tui, "now stash any local changes")
	pushThinking(t, tui, 7, "Stash is mutating; let me request permission first.")
	pushEvent(t, tui, 8, control.PermissionRequested{CallID: ids.NewCallID(), Tool: "Bash", Args: json.RawMessage(`{"cmd":"git stash push -m 'snapshot'"}`)})
	checkSnapshot(t, tui, "full_session")
}

func TestSnapshot_MultilineToolResult(t *testing.T) {
	tui := newSnapshotTUI()
	typeLine(tui, "git log")
	pushBashCall(t, tui, 1, `{"cmd":"git log --all --oneline --graph -10"}`)
	pushResult(t, tui, 2, "* 3066b37 docs(roadmap,ui,entities): capture framework DX feedback\n| *   f1e9bd6 On feature/i18n: deep-auto-attempt-2\n|/|\\\n| | * d14a38c untracked files on feature/i18n: …\n| * 7c1b2a0 wip\n* a23f868 Merge pull request #16 from DonaldMurillo/codex/worktree-isolation-mode")
	checkSnapshot(t, tui, "multiline_tool_result")
}

func TestSnapshot_LongToolResultTruncates(t *testing.T) {
	tui := newSnapshotTUI()
	typeLine(tui, "list everything")
	pushBashCall(t, tui, 1, `{"cmd":"ls -1 /usr/lib"}`)
	pushResult(t, tui, 2, fileList(20))
	pushBashCall(t, tui, 3, `{"cmd":"pwd"}`)
	pushResult(t, tui, 4, "/Users/dom/programming/gofastr")
	checkSnapshot(t, tui, "long_tool_result_truncates")
	if !hasLine(tui.scrollback, "(+16 line") {
		t.Errorf("missing truncation hint: %v", tui.scrollback)
	}
}

func TestSnapshot_SlashPopupOnSolitarySlash(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/")
	checkSnapshot(t, tui, "slash_popup_all")
}

func TestSnapshot_SlashPopupNarrows(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/c")
	checkSnapshot(t, tui, "slash_popup_narrowed")
}

func TestSlashPopupItemsAll(t *testing.T) {
	if rows, _, total := slashPopupItems("/", 8); total < 15 || len(rows) != 8 || !strings.Contains(rows[len(rows)-1], "more") {
		t.Errorf("slashPopupItems('/') mismatch: total=%d rows=%v", total, rows)
	}
}

func TestSlashPopupItemsFiltered(t *testing.T) {
	rows, _, total := slashPopupItems("/c", 8)
	if total != 3 {
		t.Errorf("total = %d, want 3: %v", total, rows)
	}
	for _, row := range rows {
		if !strings.HasPrefix(row, "/c") {
			t.Errorf("non-matching row: %q", row)
		}
	}
}

func TestSlashPopupItemsNonSlash(t *testing.T) {
	if rows, _, total := slashPopupItems("hello", 8); rows != nil || total != 0 {
		t.Errorf("non-slash returned popup: %v %d", rows, total)
	}
}

func TestTabCompletesToFirstChoice(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/c")
	tui.handleTab()
	if string(tui.input) != "/clear " {
		t.Errorf("Tab on /c => %q, want /clear ", string(tui.input))
	}
}

func TestArrowNavigatesPopup(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/c")
	if !tui.popupActive() {
		t.Fatal("popup not active for /c")
	}
	tui.handleEscape([]byte("\x1b[B"))
	if tui.popupIdx != 1 {
		t.Errorf("idx = %d, want 1", tui.popupIdx)
	}
	tui.handleTab()
	if string(tui.input) != "/compact " {
		t.Errorf("Tab => %q, want /compact ", string(tui.input))
	}
}

func TestArrowWrapsAtEnds(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/c")
	tui.handleEscape([]byte("\x1b[A"))
	if tui.popupIdx != 2 {
		t.Errorf("Up from 0 = %d, want 2", tui.popupIdx)
	}
	tui.handleEscape([]byte("\x1b[B"))
	if tui.popupIdx != 0 {
		t.Errorf("Down from last = %d, want 0", tui.popupIdx)
	}
}

func TestTypingResetsPopupIdx(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input, tui.popupIdx = []rune("/c"), 2
	tui.handleKey([]byte{'l'})
	if tui.popupIdx != 0 {
		t.Errorf("typing left popupIdx = %d", tui.popupIdx)
	}
	tui.popupIdx = 1
	tui.handleKey([]byte{0x7f})
	if tui.popupIdx != 0 {
		t.Errorf("backspace left popupIdx = %d", tui.popupIdx)
	}
}

func TestEnterCompletesWhenPopupAmbiguous(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/c")
	if tui.handleKey([]byte{0x0d}) || string(tui.input) != "/clear " || hasLine(tui.scrollback, "→ /c") {
		t.Errorf("Enter on ambiguous /c failed: input=%q scroll=%v", string(tui.input), tui.scrollback)
	}
}

func TestEnterAfterCompletionSubmits(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/hel")
	tui.handleKey([]byte{0x0d})
	if string(tui.input) != "/help " {
		t.Fatalf("first Enter => %q", string(tui.input))
	}
	tui.handleKey([]byte{0x0d})
	if string(tui.input) != "" || tui.modal == nil || !hasLine(tui.scrollback, "→ /help") {
		t.Errorf("second Enter failed: input=%q modal=%v scroll=%v", string(tui.input), tui.modal, tui.scrollback)
	}
}

func TestEnterSubmitsWhenInputIsExactMatch(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/clear")
	if tui.popupAcceptsEnter() {
		t.Error("popupAcceptsEnter should be false on exact match")
	}
	tui.handleKey([]byte{0x0d})
	if string(tui.input) != "" {
		t.Errorf("Enter did not submit: %q", string(tui.input))
	}
}

func TestEnterAfterDownArrow(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/c")
	tui.handleEscape([]byte("\x1b[B"))
	tui.handleKey([]byte{0x0d})
	if string(tui.input) != "/compact " {
		t.Errorf("Down+Enter => %q, want /compact ", string(tui.input))
	}
}

func TestTurnStartedFromOtherClientRenders(t *testing.T) {
	tui := newSnapshotTUI()
	other := ids.NewClientID()
	env, _ := control.EncodeEvent(1, control.TurnStarted{Turn: 1, Originator: other, Content: []control.ContentBlock{{Type: "text", Text: "hello from the browser"}}}, tui.Session, other, time.Now())
	tui.renderEvent(env)
	if !hasLine(tui.scrollback, "→ hello from the browser") {
		t.Errorf("other client TurnStarted missing: %v", tui.scrollback)
	}
}

func TestTurnStartedFromSelfIsSkipped(t *testing.T) {
	tui := newSnapshotTUI()
	tui.ClientID = ids.NewClientID()
	env, _ := control.EncodeEvent(1, control.TurnStarted{Turn: 1, Originator: tui.ClientID, Content: []control.ContentBlock{{Type: "text", Text: "my own message"}}}, tui.Session, tui.ClientID, time.Now())
	tui.renderEvent(env)
	if hasLine(tui.scrollback, "my own message") {
		t.Errorf("self TurnStarted leaked: %v", tui.scrollback)
	}
}

func TestSlashWebShowsUrlAndToken(t *testing.T) {
	tui := newSnapshotTUI()
	tui.WebURL = "http://127.0.0.1:18424"
	tui.WebToken = "eyJ2ZXIiOjEsImp0aSI6IkFCQyJ9.signature-bytes" // not-a-secret: dummy token, payload is {"ver":1,"jti":"ABC"}
	assertModalContains(t, tui, "/web", tui.WebURL, tui.WebToken, "curl", "Bearer", "/v1/sessions")
}

func TestSlashWebWithoutUrlShowsHelp(t *testing.T) {
	tui := newSnapshotTUI()
	tui.WebURL = ""
	assertModalContains(t, tui, "/web", "-web")
}

func TestEnterOnNonSlashSubmitsImmediately(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("hello world")
	tui.handleKey([]byte{0x0d})
	if string(tui.input) != "" || !hasLine(tui.scrollback, "→ hello world") {
		t.Errorf("Enter on text failed: input=%q scroll=%v", string(tui.input), tui.scrollback)
	}
}

func TestArrowStillScrollsWhenPopupInactive(t *testing.T) {
	tui := newSnapshotTUI()
	tui.scrollback = make([]string, 50)
	tui.input = []rune("hello world")
	tui.handleEscape([]byte("\x1b[A"))
	if tui.scrollOffset == 0 {
		t.Error("Up arrow did not scroll")
	}
}

func TestSnapshot_CtrlOExpandsTruncated(t *testing.T) {
	tui := newSnapshotTUI()
	typeLine(tui, "list")
	pushBashCall(t, tui, 1, `{"cmd":"ls /usr/lib"}`)
	pushResult(t, tui, 2, fileList(10))
	tui.handleKey([]byte{0x0f})
	checkSnapshot(t, tui, "ctrl_o_expand")
	for i := 1; i <= 10; i++ {
		if !hasLine(tui.scrollback, fmt.Sprintf("file-%02d.so", i)) {
			t.Errorf("missing file-%02d.so after Ctrl-O", i)
		}
	}
	if len(tui.truncated) != 0 {
		t.Errorf("truncated not empty: %d", len(tui.truncated))
	}
}

func TestSnapshot_HelpModal(t *testing.T) {
	tui := newSnapshotTUI()
	typeLine(tui, "/help")
	checkSnapshot(t, tui, "help_modal")
	if tui.modal == nil || tui.modal.title != "Help" {
		t.Errorf("help modal mismatch: %+v", tui.modal)
	}
}

func TestModalDismissedByEscape(t *testing.T) {
	tui := newSnapshotTUI()
	tui.openModal("Test", []string{"hi"})
	tui.modalKey([]byte{0x1b})
	if tui.modal != nil {
		t.Error("Esc did not dismiss modal")
	}
}

func TestModalRoutesKeysAway(t *testing.T) {
	tui := newSnapshotTUI()
	tui.openModal("Test", []string{"hi"})
	tui.handleKey([]byte{'a'})
	if string(tui.input) != "" || tui.modal == nil {
		t.Errorf("modal did not absorb key: input=%q modal=%v", string(tui.input), tui.modal)
	}
	tui.handleKey([]byte{0x0d})
	if tui.modal != nil {
		t.Error("Enter did not close modal")
	}
}

func TestScrollbackSearch_FindsCaseInsensitive(t *testing.T) {
	if hits := searchScrollback([]string{"first line about Bash", "middle", "bashing", "BASH"}, "bash"); len(hits) != 3 || hits[0] != 0 || hits[1] != 2 || hits[2] != 3 {
		t.Errorf("hits = %v, want [0 2 3]", hits)
	}
}

func TestScrollbackSearch_EmptyQueryReturnsNothing(t *testing.T) {
	if hits := searchScrollback([]string{"a", "b"}, ""); len(hits) != 0 {
		t.Errorf("empty query returned %v", hits)
	}
}

func TestSearchModeActivation(t *testing.T) {
	tui := newSnapshotTUI()
	tui.scrollback = []string{"hello world", "foo bar", "say hello again"}
	for _, b := range append([]byte{0x12}, []byte("hello")...) {
		tui.handleKey([]byte{b})
	}
	if !tui.searchActive || tui.searchQuery != "hello" || len(tui.searchHits) != 2 {
		t.Fatalf("search state mismatch: active=%v q=%q hits=%v", tui.searchActive, tui.searchQuery, tui.searchHits)
	}
	tui.handleKey([]byte{0x1b})
	if tui.searchActive || tui.searchQuery != "" {
		t.Error("Esc did not cancel search")
	}
}

func TestMultilineInput_CtrlJInsertsNewline(t *testing.T) {
	tui := newSnapshotTUI()
	for _, b := range []byte{'a', 'b', 0x0a, 'c'} {
		if tui.handleKey([]byte{b}) {
			t.Fatal("unexpected exit")
		}
	}
	if string(tui.input) != "ab\nc" {
		t.Errorf("input = %q, want ab\\nc", string(tui.input))
	}
}

func TestMultilineInput_EnterStillSubmits(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("hello")
	tui.handleKey([]byte{0x0d})
	if string(tui.input) != "" {
		t.Errorf("Enter didn't submit: %q", string(tui.input))
	}
}

func TestSpinnerFrameCycles(t *testing.T) {
	seen := map[rune]bool{}
	for i := range 12 {
		seen[spinnerGlyph(i)] = true
	}
	if len(seen) < 8 {
		t.Errorf("spinner only has %d unique frames", len(seen))
	}
}

func TestTurnStartedShowsSpinnerRow(t *testing.T) {
	tui := newSnapshotTUI()
	tui.ClientID = ids.NewClientID()
	typeLine(tui, "hello")
	env, _ := control.EncodeEvent(1, control.TurnStarted{Turn: 1, Originator: tui.ClientID, Content: []control.ContentBlock{{Type: "text", Text: "hello"}}}, tui.Session, tui.ClientID, time.Now())
	tui.renderEvent(env)
	tui.draw()
	frame := vtGrid(tui.out.(*bytes.Buffer).String(), tui.width, tui.height)
	for _, r := range frame {
		if r >= 0x2800 && r <= 0x28FF {
			return
		}
	}
	t.Errorf("no Braille spinner glyph in frame:\n%s", frame)
}

func TestSlash_Profile_OpensModal(t *testing.T) {
	assertModalContains(t, newSnapshotTUI(), "/profile", "default", "zai:glm-5.1")
}

func TestSlash_Cost_OpensModal(t *testing.T) {
	tui := newSnapshotTUI()
	tui.costUSD = 0.0123
	assertModalContains(t, tui, "/cost", "$0.0123")
}

func TestSlash_Health_OpensModal(t *testing.T) {
	tui := newSnapshotTUI()
	tui.WebURL = "http://127.0.0.1:18421"
	assertModalContains(t, tui, "/health", "http://127.0.0.1:18421")
}

func TestSlash_Model_NoArg_ShowsCurrent(t *testing.T) {
	assertModalContains(t, newSnapshotTUI(), "/model", "zai:glm-5.1")
}

func TestSlash_Compact_DispatchesLocally(t *testing.T) {
	tui := newSnapshotTUI()
	if handled, _ := tui.dispatchLocalSlash("/compact"); !handled || (tui.modal == nil && len(tui.scrollback) == 0) {
		t.Error("/compact not handled or no feedback")
	}
}

func TestSlashTasksShowsPlanInModal(t *testing.T) {
	tui := newSnapshotTUI()
	defer builtins.ResetTasks(tui.Session)
	raw, _ := json.Marshal(map[string]any{"tasks": []builtins.TaskItem{
		{Content: "audit imports", Status: "completed"},
		{Content: "fix race", Status: "in_progress", ActiveForm: "Fixing race"},
		{Content: "ship it", Status: "pending"},
	}})
	if _, err := (builtins.TaskList{}).Run(harnessTool.WithSession(context.Background(), tui.Session), harnessTool.ToolCall{Name: "TaskList", Input: raw}, nil); err != nil {
		t.Fatal(err)
	}
	assertModalContains(t, tui, "/tasks", "✓", "audit imports", "▸", "Fixing race", "○", "ship it", "Last updated")
}

func TestSlashTasksEmpty(t *testing.T) {
	tui := newSnapshotTUI()
	builtins.ResetTasks(tui.Session)
	assertModalContains(t, tui, "/tasks", "No plan yet")
}

func TestSnapshot_PermissionPrompt(t *testing.T) {
	tui := newSnapshotTUI()
	typeLine(tui, "delete the build dir")
	pushEvent(t, tui, 1, control.PermissionRequested{CallID: ids.NewCallID(), Tool: "Bash", Args: json.RawMessage(`{"cmd":"rm -rf dist/"}`)})
	checkSnapshot(t, tui, "permission_prompt")
}

func TestSnapshot_ThinkingCollapse(t *testing.T) {
	tui := newSnapshotTUI()
	clock := freezeClock(t, 1_000_000_000)
	typeLine(tui, "what is 2+2")
	pushThinking(t, tui, 1, "Let me work through this carefully. ")
	*clock += 3 * 1_000_000_000
	pushThinking(t, tui, 2, "Two plus two equals four. ")
	pushThinking(t, tui, 3, "I am confident in that answer.")
	*clock += 5 * 1_000_000_000
	pushText(t, tui, 4, "4.")
	pushEvent(t, tui, 5, control.TurnEnded{Turn: 1, Reason: "complete"})
	checkSnapshot(t, tui, "thinking_collapse")
}

func TestSnapshot_SlashHelp(t *testing.T) {
	tui := newSnapshotTUI()
	typeLine(tui, "/help")
	checkSnapshot(t, tui, "slash_help")
}

func TestSnapshot_TabCompletionPartial(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/he")
	tui.handleTab()
	checkSnapshot(t, tui, "tab_completion_partial")
}

func TestSnapshot_TabCompletionAmbiguous(t *testing.T) {
	tui := newSnapshotTUI()
	tui.input = []rune("/c")
	tui.handleTab()
	checkSnapshot(t, tui, "tab_completion_ambiguous")
}

func TestSlashCompletionLogic(t *testing.T) {
	for _, c := range []struct {
		in, want string
		multi    bool
	}{
		{"/hel", "/help", false}, {"/hea", "/health", false}, {"/he", "/he", true},
		{"/clear", "/clear", false}, {"/zzz", "", false}, {"hi", "", false},
	} {
		comp, matches := completeSlash(c.in)
		if comp != c.want || (c.multi && len(matches) < 2) || (!c.multi && len(matches) > 0) {
			t.Errorf("completeSlash(%q) = (%q, %v), want (%q, multi=%v)", c.in, comp, matches, c.want, c.multi)
		}
	}
}

func TestDispatchLocalSlashClear(t *testing.T) {
	tui := newSnapshotTUI()
	tui.scrollback = []string{"old line 1", "old line 2"}
	if handled, exit := tui.dispatchLocalSlash("/clear"); !handled || exit || hasLine(tui.scrollback, "old line") || !hasLine(tui.scrollback, "gofastr harness") {
		t.Errorf("/clear failed: scroll=%v", tui.scrollback)
	}
}

func TestDispatchLocalSlashQuit(t *testing.T) {
	if handled, exit := newSnapshotTUI().dispatchLocalSlash("/quit"); !handled || !exit {
		t.Errorf("/quit handled=%v exit=%v, want true/true", handled, exit)
	}
}

func TestInputHistoryRecall(t *testing.T) {
	tui := newSnapshotTUI()
	for _, msg := range []string{"first", "second", "third"} {
		typeLine(tui, msg)
	}
	for _, step := range []struct {
		delta int
		want  string
	}{{-1, "third"}, {-1, "second"}, {-1, "first"}, {-1, "first"}, {+1, "second"}, {+1, "third"}, {+1, ""}} {
		tui.recallHistory(step.delta)
		if string(tui.input) != step.want {
			t.Errorf("recall(%d) => %q, want %q", step.delta, string(tui.input), step.want)
		}
	}
}

func TestCostIncrementedUpdatesStatusLine(t *testing.T) {
	tui := newSnapshotTUI()
	pushEvent(t, tui, 1, control.CostIncremented{Provider: "zai", Model: "glm-5.1", InputTokens: 100, OutputTokens: 50, USD: 0.0123})
	pushEvent(t, tui, 2, control.CostIncremented{Provider: "zai", Model: "glm-5.1", InputTokens: 50, OutputTokens: 25, USD: 0.0050})
	if status := tui.statusLine(); !strings.Contains(status, "$0.0173") {
		t.Errorf("status missing cost: %q", status)
	}
}
