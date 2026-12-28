package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

type modalPanel struct {
	title string
	lines []string
}

func (t *TUI) openModal(title string, lines []string) {
	clean := make([]string, len(lines))
	for i, ln := range lines {
		clean[i] = sanitizeModalText(ln)
	}
	t.mu.Lock()
	t.modal = &modalPanel{title: sanitizeModalText(title), lines: clean}
	t.mu.Unlock()
}

func (t *TUI) modalKey(bs []byte) bool {
	if len(bs) == 0 {
		return false
	}
	if (bs[0] == 0x1b && len(bs) == 1) || bs[0] == 0x0d || bs[0] == 0x0a || bs[0] == 'q' || bs[0] == 'Q' {
		t.mu.Lock()
		t.modal = nil
		t.mu.Unlock()
	}
	return true
}

func (t *TUI) drawModal() {
	if t.modal == nil {
		return
	}
	maxW := min(max(t.width-8, 20), 80)
	var body []string
	for _, ln := range t.modal.lines {
		body = append(body, wrapLine(ln, max(maxW-4, 10))...)
	}
	totalH := min(len(body)+4, t.height-6)
	bodyH := max(totalH-4, 0)
	body = body[:min(len(body), bodyH)]
	startRow, startCol := 1+(t.height-totalH)/2, 1+(t.width-maxW)/2
	put := func(row int, parts ...any) {
		_, _ = fmt.Fprintf(t.out, "\x1b[%d;%dH", startRow+row, startCol)
		_, _ = fmt.Fprint(t.out, parts...)
	}
	pad := func(s string) string { return s + strings.Repeat(" ", max(maxW-4-utf8.RuneCountInString(s), 0)) }
	title, blank := " "+t.modal.title+" ", "│"+strings.Repeat(" ", maxW-2)+"│"
	put(0, ansiBold, "╭─"+title+strings.Repeat("─", max(maxW-3-utf8.RuneCountInString(title), 0))+"╮", ansiReset)
	put(1, blank)
	for i, ln := range body {
		put(2+i, "│ "+pad(ln)+" │")
	}
	put(2+bodyH, blank)
	put(3+bodyH, "│ ", ansiDim, pad("Press Esc or Enter to close"), ansiReset, " │")
	put(4+bodyH, ansiBold, "╰"+strings.Repeat("─", maxW-2)+"╯", ansiReset)
}
