package tui

import (
	"strings"
	"testing"
)

// A tool call's arguments are drawn as the tool got them: `**` in a shell
// command or a glob is not bold, on the first row, on the rows it wraps
// onto and on the lines of a multi-line call, while the reply after it
// keeps its markdown.
func TestDrawLeavesToolCallArgumentsAsWritten(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.height = 40
	tui.width = 60
	tui.scrollback = []string{"● Bash(echo **literal**)"}
	tui.scrollback = append(tui.scrollback, "● Glob("+strings.Repeat("x", 60)+" **/wrapped**.go)")
	tui.appendMultiline("● ", "Bash({\"cmd\":\n\"echo **second-line**\"})")
	tui.scrollback = append(tui.scrollback, "← **done**")
	tui.draw()
	raw := buf.String()
	out := stripANSI(raw)
	for _, want := range []string{"**literal**", "**/wrapped**", "**second-line**"} {
		if !strings.Contains(out, want) {
			t.Errorf("tool-call text %q lost its stars; drawn:\n%s", want, out)
		}
	}
	for _, styled := range []string{"literal", "/wrapped", "second-line"} {
		if strings.Contains(raw, ansiBold+styled) {
			t.Errorf("tool-call text %q drew bold", styled)
		}
	}
	if !strings.Contains(raw, ansiBold+"done") {
		t.Errorf("the reply after the tool calls lost its bold; drawn:\n%q", raw)
	}
}
