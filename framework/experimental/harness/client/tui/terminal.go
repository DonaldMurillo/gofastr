// Package tui is the harness's raw-mode terminal client, built on the standard library and golang.org/x/term.
package tui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/inproc"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/slash"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
)

const (
	ansiReset         = "\x1b[0m"
	ansiDim           = "\x1b[2m"
	ansiBold          = "\x1b[1m"
	ansiCyan          = "\x1b[36m"
	ansiReverse       = "\x1b[7m"
	gutterStr         = "    "
	gutterWidth       = 4
	spinnerLineMarker = "\x00SPIN\x00"
	maxScrollback     = 1000
)

var (
	spinnerFrames = []rune{'⠋', '⠙', '⠹', '⠸', '⠼', '⠴', '⠦', '⠧', '⠇', '⠏'}
	entryMarkers  = []entryMarker{
		{glyph: "←", color: ansiCyan}, {glyph: "→", color: "\x1b[34m"},
		{glyph: "●", color: "\x1b[33m"}, {glyph: "✓", color: "\x1b[32m"},
		{glyph: "✗", color: "\x1b[31m"}, {glyph: "…", color: ansiDim, wholeLine: true},
		{glyph: "──", color: ansiDim, wholeLine: true},
	}
	nowFn = func() int64 { return time.Now().UnixNano() }
)

type (
	entryMarker struct {
		glyph, color string
		wholeLine    bool
	}
	truncatedSpan struct {
		fullLines           []string
		shownLines, hintIdx int
		indent              string
	}
	visualLine struct {
		text                string
		code, body, literal bool
	}
)

// TUI is the bundled terminal client: it attaches to an engine through inproc and renders to stdout in raw mode.
type TUI struct {
	Client   *inproc.Client
	ClientID ids.ClientID // Client.ID(); its own TurnStarted echoes are not drawn again
	Session  ids.SessionID

	// Status line metadata, set by the caller before Run.
	Profile  string
	Model    string
	WebURL   string
	WebToken string

	mu                                                                                            sync.Mutex
	width, height, scrollOffset, spinnerIdx, spinnerFrame, historyIdx, popupIdx, thinkingStartIdx int
	thinkingStartedAt, lastCtrlC                                                                  int64
	assistantOpen, thinkingOpen, tailIsBody, searchActive                                         bool
	searchQuery                                                                                   string
	out                                                                                           io.Writer
	in                                                                                            io.Reader
	scrollback, inputHistory                                                                      []string
	input                                                                                         []rune
	searchHits                                                                                    []int
	pendingPermissions                                                                            []control.PermissionRequested
	truncated                                                                                     []*truncatedSpan
	modal                                                                                         *modalPanel
	costUSD                                                                                       float64
}

// New constructs a TUI bound to the given inproc Client.
func New(c *inproc.Client, session ids.SessionID) *TUI {
	t := &TUI{Client: c, Session: session, out: os.Stdout, in: os.Stdin}
	if c != nil {
		t.ClientID = c.ID()
	}
	return t
}

// Run takes over the terminal and pumps events and keys until the user exits.
func (t *TUI) Run(ctx context.Context) error {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return fmt.Errorf("tui: stdin is not a terminal; run with --no-tui or pipe input via gofastr harness --prompt")
	}
	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer func() { _ = term.Restore(fd, oldState) }()
	t.enterAltScreen()
	defer t.exitAltScreen()

	winch, sigQuit := make(chan os.Signal, 1), make(chan os.Signal, 1)
	notifyWindowResize(winch)
	signal.Notify(sigQuit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(winch)
	defer signal.Stop(sigQuit)
	t.readSize()
	t.showWelcome()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	keys := make(chan []byte, 16)
	go t.readKeys(runCtx, keys)
	spinTick := time.NewTicker(100 * time.Millisecond)
	defer spinTick.Stop()
	return t.loop(runCtx, t.Client.Subscribe(runCtx), keys, sigQuit, winch, spinTick.C)
}

func (t *TUI) loop(runCtx context.Context, events <-chan control.EventEnvelope, keys <-chan []byte, sigQuit, winch <-chan os.Signal, spin <-chan time.Time) error {
	t.draw()
	for {
		select {
		case <-runCtx.Done():
			return runCtx.Err()
		case <-spin:
			if t.advanceSpinner() {
				t.draw()
			}
		case <-winch:
			t.readSize()
			t.draw()
		case <-sigQuit:
			if t.handleCtrlC() {
				return nil
			}
			t.draw()
		case env := <-events:
			t.renderEvent(env)
			t.draw()
		case bs, ok := <-keys:
			if !ok || t.handleKey(bs) {
				return nil
			}
			t.draw()
		}
	}
}

func (t *TUI) hasActiveSpinner() bool {
	return t.spinnerIdx >= 0 && t.spinnerIdx < len(t.scrollback) && strings.HasPrefix(t.scrollback[t.spinnerIdx], spinnerLineMarker)
}

func (t *TUI) advanceSpinner() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hasActiveSpinner() {
		t.spinnerFrame++
		return true
	}
	return false
}

func (t *TUI) enterAltScreen() { _, _ = t.out.Write([]byte("\x1b[?1049h\x1b[2J\x1b[H\x1b[?1007h")) }
func (t *TUI) exitAltScreen() {
	_, _ = t.out.Write([]byte("\x1b[?1007l\x1b[?1006l\x1b[?1000l\x1b[?1049l"))
}

func (t *TUI) readSize() {
	w, h, err := term.GetSize(int(os.Stdin.Fd()))
	if err != nil {
		w, h = 80, 24
	}
	t.mu.Lock()
	t.width, t.height = w, h
	t.mu.Unlock()
}

func (t *TUI) readKeys(ctx context.Context, out chan<- []byte) {
	defer close(out)
	buf := make([]byte, 256)
	for ctx.Err() == nil {
		n, err := t.in.Read(buf)
		if err != nil {
			return
		}
		select {
		case out <- slices.Clone(buf[:n]):
		case <-ctx.Done():
			return
		}
	}
}

func (t *TUI) renderEvent(env control.EventEnvelope) {
	e, err := control.DecodeEvent(env)
	if err != nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch v := e.(type) {
	case control.TextDelta:
		t.dismissSpinner()
		t.collapseThinkingBurst()
		t.ingestLines(textsafe.ScrubTerminal(v.Text), "← ", &t.assistantOpen)
	case control.ThinkingDelta:
		t.dismissSpinner()
		t.ingestThinking(string(v.Block))
	case control.ToolCallStarted:
		t.dismissSpinner()
		t.collapseThinkingBurst()
		t.ensureBlankBefore()
		t.appendMultiline(toolCallPrefix, fmt.Sprintf("%s(%s)", textsafe.ScrubTerminal(v.Tool), textsafe.ScrubTerminal(summarizeArgs(v.Args))))
		t.assistantOpen = false
	case control.ToolCallProgress:
		t.appendMultiline("  ⎿ ", truncate(textsafe.ScrubTerminal(v.Partial), 400))
		t.assistantOpen = false
	case control.ToolResult:
		t.dropPermission(v.CallID)
		prefix, limit := "  ⎿ ", 4
		if v.IsError {
			prefix, limit = "  ⎿ ✗ ", 8
		}
		t.appendCappedMultiline(prefix, nonempty(strings.TrimSpace(textsafe.ScrubTerminal(summarizeContent(v.Content))), "(no output)"), limit)
		t.assistantOpen = false
	case control.TurnEnded:
		t.pendingPermissions = nil
		t.collapseThinkingBurst()
		t.ensureBlankBefore()
		t.scrollback = append(t.scrollback, "── "+strings.Repeat("─", max(0, t.width-gutterWidth-3)), "")
		t.assistantOpen, t.thinkingOpen = false, false
	case control.Error:
		t.ensureBlankBefore()
		t.scrollback = append(t.scrollback, "[error] "+textsafe.ScrubTerminal(v.Message))
		t.assistantOpen, t.thinkingOpen = false, false
	case control.Cancelled, control.SessionEnded:
		t.pendingPermissions = nil
	case control.CostIncremented:
		t.costUSD += v.USD
	case control.TurnStarted:
		t.renderTurnStarted(env, v)
	case control.PermissionRequested:
		t.ensureBlankBefore()
		t.appendMultiline(fmt.Sprintf("[permission] %s requested — ", textsafe.ScrubTerminal(v.Tool)), textsafe.ScrubTerminal(summarizeArgs(v.Args)))
		t.scrollback = append(t.scrollback, "             y = allow once, a = allow session, t = allow tool, enter/n = deny")
		t.dropPermission(v.CallID)
		t.pendingPermissions = append(t.pendingPermissions, v)
		t.assistantOpen = false
	}
	t.capScrollback()
}

func (t *TUI) renderTurnStarted(env control.EventEnvelope, v control.TurnStarted) {
	if t.ClientID == "" || env.Originator != t.ClientID {
		for _, b := range v.Content {
			if b.Type == "text" && b.Text != "" {
				t.ensureBlankBefore()
				t.scrollback = append(t.scrollback, "→ "+textsafe.ScrubTerminal(b.Text))
				t.assistantOpen = false
			}
		}
	}
	t.ensureBlankBefore()
	t.spinnerIdx = len(t.scrollback)
	t.scrollback = append(t.scrollback, spinnerLineMarker+" working…")
}

func (t *TUI) ingestThinking(text string) {
	if text == "" || text == "null" {
		return
	}
	var unquoted string
	if len(text) >= 2 && text[0] == '"' && json.Unmarshal([]byte(text), &unquoted) == nil {
		text = unquoted
	}
	if text = textsafe.ScrubTerminal(text); text == "" {
		return
	}
	if !t.thinkingOpen || len(t.scrollback) == 0 {
		t.ensureBlankBefore()
		t.thinkingStartedAt, t.thinkingStartIdx = nowFn(), len(t.scrollback)
	}
	t.ingestLines(text, "… ", &t.thinkingOpen)
}

func (t *TUI) ingestLines(text, prefix string, open *bool) {
	if text == "" {
		return
	}
	for i, part := range strings.Split(text, "\n") {
		if i > 0 {
			t.scrollback, t.tailIsBody = append(t.scrollback, bodyLine(part)), true
		} else if *open && len(t.scrollback) > 0 {
			last := len(t.scrollback) - 1
			t.scrollback[last] += part
			if t.tailIsBody {
				t.scrollback[last] = bodyLine(t.scrollback[last])
			}
		} else {
			t.ensureBlankBefore()
			t.scrollback = append(t.scrollback, prefix+part)
			*open, t.tailIsBody = true, false
		}
	}
	t.capScrollback()
}

func (t *TUI) dismissSpinner() {
	if t.hasActiveSpinner() {
		t.scrollback = slices.Delete(t.scrollback, t.spinnerIdx, t.spinnerIdx+1)
		t.spinnerIdx = -1
	}
}

func (t *TUI) ensureBlankBefore() {
	if len(t.scrollback) > 0 && t.scrollback[len(t.scrollback)-1] != "" {
		t.scrollback = append(t.scrollback, "")
	}
}

func (t *TUI) appendMultiline(prefix, text string) { t.appendCappedMultiline(prefix, text, 0) }

func (t *TUI) appendCappedMultiline(prefix, text string, maxLines int) {
	parts := strings.Split(text, "\n")
	indent := strings.Repeat(" ", utf8.RuneCountInString(prefix))
	limit := len(parts)
	if maxLines > 0 {
		limit = min(limit, maxLines)
	}
	for i := range limit {
		lead := indent
		if i == 0 {
			lead = prefix
		}
		t.scrollback = append(t.scrollback, lead+parts[i])
	}
	if extra := len(parts) - limit; extra > 0 {
		s := "s"
		if extra == 1 {
			s = ""
		}
		t.scrollback = append(t.scrollback, fmt.Sprintf("%s… (+%d line%s, Ctrl-O to expand)", indent, extra, s))
		t.truncated = append(t.truncated, &truncatedSpan{fullLines: parts, shownLines: limit, hintIdx: len(t.scrollback) - 1, indent: indent})
	}
	t.capScrollback()
}

func (t *TUI) expandLastTruncated() {
	if len(t.truncated) == 0 {
		return
	}
	last := t.truncated[len(t.truncated)-1]
	t.truncated = t.truncated[:len(t.truncated)-1]
	if last.hintIdx < 0 || last.hintIdx >= len(t.scrollback) {
		return
	}
	exp := make([]string, len(last.fullLines)-last.shownLines)
	for i, ln := range last.fullLines[last.shownLines:] {
		exp[i] = last.indent + ln
	}
	t.scrollback = slices.Replace(t.scrollback, last.hintIdx, last.hintIdx+1, exp...)
	for _, sp := range t.truncated {
		if sp.hintIdx > last.hintIdx {
			sp.hintIdx += len(exp) - 1
		}
	}
	t.capScrollback()
}

func (t *TUI) collapseThinkingBurst() {
	if !t.thinkingOpen || t.thinkingStartedAt == 0 {
		return
	}
	if t.thinkingStartIdx < len(t.scrollback) {
		t.scrollback = append(slices.Clone(t.scrollback[:t.thinkingStartIdx]), "… "+cogitatedFor(nowFn()-t.thinkingStartedAt))
	}
	t.thinkingOpen, t.thinkingStartedAt, t.thinkingStartIdx = false, 0, 0
}

func cogitatedFor(nanos int64) string {
	if nanos <= 0 {
		return "thinking complete"
	}
	if secs := nanos / 1_000_000_000; secs < 60 {
		return fmt.Sprintf("cogitated for %ds", secs)
	} else {
		return fmt.Sprintf("cogitated for %dm %ds", secs/60, secs%60)
	}
}

func (t *TUI) capScrollback() {
	if n := len(t.scrollback) - maxScrollback; n > 0 {
		t.scrollback = t.scrollback[n:]
		if t.spinnerIdx -= n; t.spinnerIdx < 0 {
			t.spinnerIdx = -1
		}
		t.thinkingStartIdx = max(t.thinkingStartIdx-n, 0)
		t.truncated = slices.DeleteFunc(t.truncated, func(sp *truncatedSpan) bool { sp.hintIdx -= n; return sp.hintIdx < 0 })
	}
}

func (t *TUI) handleKey(bs []byte) bool {
	if len(bs) == 0 {
		return false
	}
	t.mu.Lock()
	hasModal, searchOn := t.modal != nil, t.searchActive
	t.mu.Unlock()
	switch {
	case hasModal:
		t.modalKey(bs)
	case searchOn && len(bs) == 1 && t.handleSearchKey(bs[0]):
	case len(bs) == 1:
		return t.handleSingleKey(bs[0])
	case bs[0] == 0x1b:
		t.handleEscape(bs)
	default:
		t.mu.Lock()
		t.input = append(t.input, []rune(string(bs))...)
		t.mu.Unlock()
	}
	return false
}

func (t *TUI) handleSearchKey(c byte) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch c {
	case 0x1b:
		t.searchActive, t.searchQuery, t.searchHits = false, "", nil
		return true
	case 0x0d:
		t.searchActive = false
		return true
	case 0x7f, 0x08:
		if len(t.searchQuery) > 0 {
			t.searchQuery = t.searchQuery[:len(t.searchQuery)-1]
		}
	default:
		if c < 32 {
			return false
		}
		t.searchQuery += string(rune(c))
	}
	t.searchHits = searchScrollback(t.scrollback, t.searchQuery)
	return true
}

func (t *TUI) handleSingleKey(c byte) bool {
	switch c {
	case 0x03:
		return t.handleCtrlC()
	case 0x09:
		t.handleTab()
	case 0x10:
		t.recallHistory(-1)
	case 0x0e:
		t.recallHistory(+1)
	case 0x0d:
		if t.popupAcceptsEnter() {
			t.handleTab()
		} else {
			return t.submit()
		}
	default:
		return t.handleLockedKey(c)
	}
	return false
}

func (t *TUI) handleLockedKey(c byte) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch c {
	case 0x04:
		return len(t.input) == 0
	case 0x0f:
		t.expandLastTruncated()
	case 0x12:
		t.searchActive, t.searchQuery, t.searchHits = true, "", nil
	case 0x0a:
		t.input, t.popupIdx = append(t.input, '\n'), 0
	case 0x7f, 0x08:
		if len(t.input) > 0 {
			t.input = t.input[:len(t.input)-1]
		}
		t.popupIdx = 0
	default:
		if c >= 32 && c != 0x7f {
			t.input, t.popupIdx = append(t.input, rune(c)), 0
		}
	}
	return false
}

func (t *TUI) handleEscape(bs []byte) {
	s := string(bs)
	t.mu.Lock()
	defer t.mu.Unlock()
	if names := t.popupNamesLocked(); (s == "\x1b[A" || s == "\x1b[B") && len(names) > 0 {
		delta := 1
		if s == "\x1b[A" {
			delta = -1
		}
		t.popupIdx = ((t.popupIdx+delta)%len(names) + len(names)) % len(names)
		return
	}
	page := max(t.height-3, 1)
	d := map[string]int{
		"\x1b[A": 1, "\x1b[B": -1, "\x1b[5~": page, "\x1b[6~": -page,
		"\x1b[H": 1 << 30, "\x1b[1~": 1 << 30, "\x1b[F": -(1 << 30), "\x1b[4~": -(1 << 30),
	}[s]
	if d == 0 && strings.HasPrefix(s, "\x1b[<") && strings.HasSuffix(s, "M") {
		if strings.Contains(s, "<64;") {
			d = 3
		} else if strings.Contains(s, "<65;") {
			d = -3
		}
	}
	if d != 0 {
		t.scrollOffset = min(max(t.scrollOffset+d, 0), 1<<30)
	}
}

func (t *TUI) handleCtrlC() bool {
	if now := nowFn(); t.lastCtrlC > 0 && now-t.lastCtrlC < 2_000_000_000 {
		return true
	} else {
		t.lastCtrlC = now
	}
	t.sendCmd(control.CancelTurn{SessionID: t.Session})
	t.mu.Lock()
	t.scrollback = append(t.scrollback, "[ctrl-c] press again within 2s to exit")
	t.mu.Unlock()
	return false
}

func (t *TUI) submit() bool {
	t.mu.Lock()
	line := string(t.input)
	t.input, t.scrollOffset, t.assistantOpen = nil, 0, false
	if len(t.pendingPermissions) > 0 {
		pending := t.pendingPermissions[0]
		dec, scope, label := decodePermissionAnswer(line)
		t.ensureBlankBefore()
		t.scrollback = append(t.scrollback, "→ "+label)
		t.dropPermission(pending.CallID)
		if len(t.pendingPermissions) > 0 {
			t.scrollback = append(t.scrollback, fmt.Sprintf("[permission] next: %s", textsafe.ScrubTerminal(t.pendingPermissions[0].Tool)))
		}
		t.mu.Unlock()
		t.sendCmd(control.AnswerPermission{SessionID: t.Session, CallID: pending.CallID, Decision: dec, Scope: scope})
		return false
	}
	if line != "" {
		t.inputHistory, t.historyIdx = append(t.inputHistory, line), -1
		t.ensureBlankBefore()
		t.scrollback = append(t.scrollback, "→ "+line)
	}
	t.mu.Unlock()
	if line == "" {
		return false
	}
	if strings.HasPrefix(line, "/") {
		if handled, exit := t.dispatchLocalSlash(line); handled {
			return exit
		}
	}
	t.sendCmd(control.SendInput{SessionID: t.Session, Content: engine.SimpleInput(line)})
	return false
}

func (t *TUI) showWelcome() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.scrollback) > 0 {
		return
	}
	short := string(t.Session)
	if len(short) > 12 {
		short = short[:12] + "…"
	}
	t.scrollback = append(t.scrollback,
		ansiBold+"gofastr harness"+ansiReset,
		ansiDim+"model · "+nonempty(t.Model, "(no model)")+"   profile · "+nonempty(t.Profile, "(no profile)")+"   session · "+short+ansiReset, "",
		ansiDim+"Tab           slash-command completion"+ansiReset,
		ansiDim+"Ctrl-P / N    input history"+ansiReset,
		ansiDim+"PgUp / Down   scroll  •  Home / End   top / tail"+ansiReset,
		ansiDim+"Ctrl-C × 2    exit  •  /help          list commands"+ansiReset, "",
	)
}

func (t *TUI) recallHistory(delta int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.inputHistory)
	if n == 0 || (t.historyIdx == -1 && delta > 0) {
		return
	}
	next := n - 1
	if t.historyIdx != -1 {
		if next = max(t.historyIdx+delta, 0); next >= n {
			t.input, t.historyIdx = nil, -1
			return
		}
	}
	t.historyIdx, t.input = next, []rune(t.inputHistory[next])
}

func (t *TUI) handleTab() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if names := t.popupNamesLocked(); len(names) > 0 {
		idx := 0
		if t.popupIdx >= 0 && t.popupIdx < len(names) {
			idx = t.popupIdx
		}
		chosen := names[idx]
		if !strings.HasSuffix(chosen, ":") {
			chosen += " "
		}
		t.input, t.popupIdx = []rune(chosen), 0
	}
}

func (t *TUI) dropPermission(id ids.CallID) {
	t.pendingPermissions = slices.DeleteFunc(t.pendingPermissions, func(p control.PermissionRequested) bool { return p.CallID == id })
}

func decodePermissionAnswer(line string) (control.Decision, control.PermitScope, string) {
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return control.DecisionAllow, control.ScopeOnce, "allow once"
	case "a", "all", "session":
		return control.DecisionAllow, control.ScopeSessionWide, "allow for this session"
	case "t", "tool":
		return control.DecisionAllow, control.ScopeTool, "allow this tool"
	default:
		return control.DecisionDeny, control.ScopeOnce, "deny"
	}
}

func (t *TUI) draw() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.width == 0 || t.height == 0 {
		return
	}
	_, _ = fmt.Fprintf(t.out, "\x1b[2J\x1b[H\x1b[7m%-*s\x1b[0m\r\n", t.width, truncate(t.statusLine(), t.width))
	boxed := t.width >= 24 && t.height >= 8
	inputRows := 1
	if boxed {
		inputRows = 3
	}
	var popupItems, popupNames []string
	if maxPopup := min((t.height-1-inputRows)/2, 8); t.modal == nil && maxPopup >= 2 {
		popupItems, popupNames, _ = slashPopupItems(string(t.input), maxPopup)
	}
	t.popupIdx = max(min(t.popupIdx, len(popupNames)-1), 0)
	t.drawScrollback(t.buildVisualLines(max(t.width-gutterWidth, 10)), max(t.height-1-inputRows-len(popupItems), 0))
	for i, row := range popupItems {
		style := ansiDim
		if i == t.popupIdx && i < len(popupNames) {
			style = ansiReverse
		}
		_, _ = fmt.Fprintf(t.out, "%s%s%s%s\r\n", gutterStr, style, row, ansiReset)
	}
	t.drawInput(boxed)
	t.drawModal()
}

func (t *TUI) buildVisualLines(contentWidth int) []visualLine {
	lines := make([]visualLine, 0, len(t.scrollback)*2)
	var fence fenceTracker
	var calls toolCallTracker
	for _, line := range t.scrollback {
		if rest, ok := strings.CutPrefix(line, spinnerLineMarker); ok {
			line = string(spinnerGlyph(t.spinnerFrame)) + rest
		}
		inCode, inCall := fence.next(line), calls.next(line)
		line, isBody := strings.CutPrefix(line, bodyLineMarker)
		for j, row := range wrapLine(line, contentWidth) {
			lines = append(lines, visualLine{text: row, code: inCode, body: isBody && j == 0, literal: inCall})
		}
	}
	return lines
}

func (t *TUI) drawScrollback(visual []visualLine, scrollRows int) {
	t.scrollOffset = min(t.scrollOffset, max(len(visual)-scrollRows, 0))
	end := max(len(visual)-t.scrollOffset, 0)
	start := max(end-scrollRows, 0)
	for _, vl := range visual[start:end] {
		styled := vl.text
		if !vl.body {
			styled = colorizeMarker(styled)
		}
		if !vl.code && !vl.literal {
			styled = renderMarkdownInline(styled)
		}
		_, _ = fmt.Fprintf(t.out, "%s%s\r\n", gutterStr, styled)
	}
	_, _ = t.out.Write([]byte(strings.Repeat("\r\n", scrollRows-(end-start))))
}

func (t *TUI) drawInput(boxed bool) {
	indicator, prompt := "", "> "
	if t.scrollOffset > 0 {
		indicator = fmt.Sprintf("[scrolled -%d, End to follow]  ", t.scrollOffset)
	}
	if len(t.pendingPermissions) > 0 {
		prompt = "permit? [y/a/t/N] "
	}
	if !boxed {
		_, _ = fmt.Fprintf(t.out, "%s%s%s%s%s%s%s", gutterStr, ansiBold, prompt, ansiReset, ansiDim+indicator+ansiReset, string(t.input), ansiReset)
		return
	}
	frameW := max(t.width-gutterWidth, 8)
	innerW, rule := max(frameW-4, 4), strings.Repeat("─", frameW-2)
	visible, prefixLen := string(t.input), utf8.RuneCountInString(prompt)+utf8.RuneCountInString(indicator)
	if visLen := utf8.RuneCountInString(visible); prefixLen+visLen > innerW {
		if overflow := prefixLen + visLen - innerW + 1; overflow < visLen {
			visible = "…" + string([]rune(visible)[overflow:])
		}
	}
	usedLen := prefixLen + utf8.RuneCountInString(visible)
	inner := ansiBold + prompt + ansiReset + ansiDim + indicator + ansiReset + visible + ansiReset
	_, _ = fmt.Fprintf(t.out, "%s%s╭%s╮%s\r\n%s%s│%s %s%s %s│%s\r\n%s%s╰%s╯%s\x1b[%d;%dH",
		gutterStr, ansiDim, rule, ansiReset,
		gutterStr, ansiDim, ansiReset, inner, strings.Repeat(" ", max(innerW-usedLen, 0)), ansiDim, ansiReset,
		gutterStr, ansiDim, rule, ansiReset, t.height-1, gutterWidth+2+usedLen+1)
}

func (t *TUI) statusLine() string {
	s := fmt.Sprintf(" gofastr harness  •  %s  •  %s", t.Profile, t.Model)
	if t.costUSD > 0 {
		s += fmt.Sprintf("  •  $%.4f", t.costUSD)
	}
	if t.WebURL != "" {
		s += "  •  web: " + t.WebURL
	}
	return s
}

func (t *TUI) sendCmd(cmd control.Command) {
	if t.Client != nil {
		_ = t.Client.Send(context.Background(), cmd)
	}
}

func (t *TUI) appendNotice(line string) {
	t.mu.Lock()
	t.ensureBlankBefore()
	t.scrollback = append(t.scrollback, line)
	t.mu.Unlock()
}

func nonempty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func spinnerGlyph(n int) rune { return spinnerFrames[max(n, -n)%len(spinnerFrames)] }

func entryMarkerOf(line string) (entryMarker, bool) {
	for _, m := range entryMarkers {
		if strings.HasPrefix(line, m.glyph+" ") {
			return m, true
		}
	}
	return entryMarker{}, false
}

func colorizeMarker(line string) string {
	if m, ok := entryMarkerOf(line); ok {
		if m.wholeLine {
			return m.color + line + ansiReset
		}
		return m.color + m.glyph + ansiReset + line[len(m.glyph):]
	}
	switch {
	case strings.HasPrefix(line, "  ⎿ ✗"):
		return "  " + ansiDim + "⎿" + ansiReset + " \x1b[31m✗" + ansiReset + line[len("  ⎿ ✗"):]
	case strings.HasPrefix(line, "  ⎿"):
		return "  " + ansiDim + "⎿" + ansiReset + line[len("  ⎿"):]
	case strings.Contains(line, "… (+") && strings.HasSuffix(strings.TrimRight(line, " "), ")"):
		return ansiDim + line + ansiReset
	case strings.HasPrefix(line, "[error]"):
		return "\x1b[31m" + line + ansiReset
	case strings.HasPrefix(line, "[permission]"):
		return "\x1b[33m" + line + ansiReset
	default:
		return line
	}
}

func searchScrollback(lines []string, query string) []int {
	if query == "" {
		return nil
	}
	q := strings.ToLower(query)
	var hits []int
	for i, line := range lines {
		if strings.Contains(strings.ToLower(line), q) {
			hits = append(hits, i)
		}
	}
	return hits
}

func summarizeArgs(raw []byte) string {
	if len(raw) > 80 {
		return string(raw[:77]) + "…"
	}
	return string(raw)
}

func summarizeContent(blocks []control.ContentBlock) string {
	for _, b := range blocks {
		if b.Type == "text" {
			return truncate(b.Text, 4000)
		}
	}
	return "(no text content)"
}

func wrapLine(s string, width int) []string {
	runes := []rune(s)
	if width <= 0 || len(runes) <= width {
		return []string{s}
	}
	var out []string
	for len(runes) > width {
		breakAt := width
		for i := width; i > 0; i-- {
			if runes[i-1] == ' ' || runes[i-1] == '\t' {
				breakAt = i
				break
			}
		}
		out = append(out, strings.TrimRight(string(runes[:breakAt]), " \t"))
		runes = []rune(strings.TrimLeft(string(runes[breakAt:]), " \t"))
	}
	if len(runes) > 0 {
		out = append(out, string(runes))
	}
	return out
}

func truncate(s string, maxLen int) string {
	if maxLen <= 0 || len(s) <= maxLen {
		return s
	}
	if maxLen == 1 {
		return "…"
	}
	cut := maxLen - 1
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

func completeSlash(input string) (string, []string) {
	prefix, ok := strings.CutPrefix(input, "/")
	if !ok {
		return "", nil
	}
	var hits []string
	for _, b := range slash.AllBuiltins() {
		if strings.HasPrefix(b.Name, prefix) {
			hits = append(hits, b.Name)
		}
	}
	for _, ns := range slash.AllNamespaces() {
		if c := ns + ":"; strings.HasPrefix(c, prefix) {
			hits = append(hits, c)
		}
	}
	slices.Sort(hits)
	if len(hits) == 0 {
		return "", nil
	}
	if len(hits) == 1 {
		return "/" + hits[0], nil
	}
	p, last := hits[0], hits[len(hits)-1]
	for !strings.HasPrefix(last, p) {
		p = p[:len(p)-1]
	}
	return "/" + p, hits
}

func slashPopupItems(input string, maxRows int) (rows, names []string, total int) {
	prefix, ok := strings.CutPrefix(input, "/")
	if !ok {
		return nil, nil, 0
	}
	for _, b := range slash.AllBuiltins() {
		if strings.HasPrefix(b.Name, prefix) {
			names = append(names, "/"+b.Name)
			rows = append(rows, fmt.Sprintf("/%-14s %s", b.Name, b.Description))
		}
	}
	for _, ns := range slash.AllNamespaces() {
		if strings.HasPrefix(ns, prefix) {
			names = append(names, "/"+ns+":")
			rows = append(rows, fmt.Sprintf("/%-14s (namespace: type to scope)", ns+":"))
		}
	}
	if total = len(names); total <= maxRows {
		return rows, names, total
	}
	cut := maxRows - 1
	return append(rows[:cut:cut], fmt.Sprintf("… (+%d more — keep typing to narrow)", total-cut)), names[:cut:cut], total
}

func (t *TUI) popupNamesLocked() []string {
	if t.modal != nil {
		return nil
	}
	_, names, _ := slashPopupItems(string(t.input), 8)
	return names
}

func (t *TUI) popupActive() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.popupNamesLocked()) > 0
}

func (t *TUI) popupAcceptsEnter() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	names := t.popupNamesLocked()
	return len(names) > 0 && !slices.Contains(names, string(t.input))
}

func (t *TUI) openModalText(title, body string) { t.openModal(title, strings.Split(body, "\n")) }

func (t *TUI) dispatchLocalSlash(input string) (handled, exit bool) {
	c, err := slash.Parse(input)
	if err != nil {
		return false, false
	}
	switch c.Name {
	case "clear":
		t.mu.Lock()
		t.scrollback, t.assistantOpen, t.thinkingOpen, t.scrollOffset = nil, false, false, 0
		t.mu.Unlock()
		t.showWelcome()
	case "quit":
		return true, true
	case "help":
		t.openModal("Help", slashHelpLines())
	case "tasks":
		t.openModal("Plan", t.slashTasksLines())
	case "web":
		t.openModalText("Web sidecar", t.slashWebText())
	case "profile":
		t.openModalText("Profile", fmt.Sprintf("Profile · %s\nModel   · %s\nSession · %s\n\nPer-profile tool packs and skills are loaded at boot.\nTo switch profile, restart with `gofastr harness -profile <path>`.",
			nonempty(t.Profile, "(none)"), nonempty(t.Model, "(none)"), t.Session))
	case "cost":
		t.mu.Lock()
		usd := t.costUSD
		t.mu.Unlock()
		t.openModalText("Cost", fmt.Sprintf("Session cost · $%.4f\n\nPer-turn costs accumulate from CostIncremented events.\nRates come from the provider's pricing table (zai static,\nopenrouter dynamic from /models).", usd))
	case "health":
		s := fmt.Sprintf("Subsystem status:\n\n  TUI         · live\n  Session     · %s\n  Web sidecar · %s", t.Session, nonempty(t.WebURL, "(not running: start with -web)"))
		if t.WebURL != "" {
			s += "\n\nFor deep checks, hit " + t.WebURL + "/v1/health"
		}
		t.openModalText("Health", s)
	case "model":
		if rest := strings.TrimSpace(strings.Join(c.Args, " ")); rest == "" {
			t.openModalText("Model", "Current model · "+nonempty(t.Model, "(none)")+"\n\nTo switch: /model <provider:id>\ne.g. /model zai:glm-5.1\n\nNote: actual model-switch dispatch is in v0.2; for v0.1\nthis command reports the current model only.")
		} else {
			t.sendCmd(control.SetModel{SessionID: t.Session, Model: rest})
			t.appendNotice(fmt.Sprintf("[model] requested switch to %q", rest))
		}
	case "compact":
		t.sendCmd(control.CustomCommand{SessionID: t.Session, Verb: "compact"})
		t.appendNotice("[compact] requested: engine-side compaction lands in v0.2")
	default:
		return false, false
	}
	return true, false
}

func slashHelpLines() []string {
	lines := []string{"Built-in slash commands:", ""}
	for _, b := range slash.AllBuiltins() {
		line := "  /" + b.Name
		if b.ArgsHelp != "" {
			line += " " + b.ArgsHelp
		}
		lines = append(lines, line+strings.Repeat(" ", max(18-utf8.RuneCountInString(line), 1))+b.Description)
	}
	return append(lines, strings.Split("\nReserved namespaces (plugin-claimable):\n  "+strings.Join(slash.AllNamespaces(), ", ")+"\n\nKeyboard shortcuts:\n  Tab          slash-command completion\n  Ctrl-P / N   input history\n  Ctrl-O       expand last truncated tool result\n  PgUp/Down    scroll scrollback\n  Ctrl-C × 2   exit", "\n")...)
}

func (t *TUI) slashTasksLines() []string {
	items, updated := builtins.TaskListSnapshot(t.Session)
	if len(items) == 0 {
		return []string{"No plan yet.", "", "The agent records its plan by calling the TaskList tool. Ask it to break a task into steps and it'll show up here."}
	}
	marks := map[string]string{"in_progress": "▸", "completed": "✓"}
	lines := make([]string, 0, len(items)+2)
	for i, it := range items {
		label := it.Content
		if it.Status == "in_progress" && it.ActiveForm != "" {
			label = it.ActiveForm + "  (" + it.Content + ")"
		}
		lines = append(lines, fmt.Sprintf("  %s  %d. %s", nonempty(marks[it.Status], "○"), i+1, label))
	}
	return append(lines, "", "Last updated: "+updated.Format("15:04:05"))
}

func (t *TUI) slashWebText() string {
	if t.WebURL == "" {
		return "The HTTP control plane isn't running.\n\nStart it with one of:\n  gofastr harness            # auto-enabled in interactive TTY\n  gofastr harness -web       # force-enable\n  gofastr harness -listen 127.0.0.1:8421"
	}
	s := "URL:    " + t.WebURL + "\n\nOpen the URL in a browser for the SSR landing page,\nor use the REST endpoints with the bearer token below.\n\n"
	if t.WebToken == "" {
		return s + "Token: (none: running without auth)"
	}
	return s + fmt.Sprintf("Token (24h, session-scoped):\n  %s\n\nCurl example:\n  curl -H 'Authorization: Bearer %s…' \\\n       %s/v1/sessions",
		t.WebToken, t.WebToken[:min(len(t.WebToken), 12)], t.WebURL)
}
