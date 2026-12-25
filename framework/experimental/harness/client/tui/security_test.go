package tui

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
)

type stripShape struct{ name, payload string }
type stripSurface struct {
	name string
	ev   func(string) control.Event
}

func ctrlByte(s string) (byte, bool) {
	for i := range len(s) {
		if (s[i] < 0x20 && s[i] != '\t') || s[i] == 0x7f {
			return s[i], true
		}
	}
	return 0, false
}

func hostileRuneIn(s string) (rune, bool) {
	for _, r := range s {
		if (r >= 0x80 && r <= 0x9f) || r == 0x202E || r == 0x2066 || r == 0x202A || r == 0x2069 || r == 0x200B || r == 0xFEFF || r == 0x200D || r == 0x2060 {
			return r, true
		}
	}
	return 0, false
}

func checkScrollbackBytes(t *testing.T, tui *TUI, label string) {
	t.Helper()
	for i, ln := range tui.scrollback {
		if strings.HasPrefix(ln, spinnerLineMarker) {
			continue
		}
		if c, bad := ctrlByte(ln); bad {
			t.Errorf("SECURITY: %s: scrollback[%d] stores control byte %#02x: %q", label, i, c, ln)
			return
		}
	}
}

func assertCleanPasses(t *testing.T, s stripSurface, clean string) {
	t.Helper()
	tui, buf := newRenderTestTUI(t)
	pushEvent(t, tui, 1, s.ev(clean))
	tui.draw()
	if !strings.Contains(buf.String(), clean) {
		t.Errorf("%s: clean text did not reach terminal output: %q", s.name, buf.String())
	}
}

func assertStripsTerminalEscapes(t *testing.T, surfaces []stripSurface, shapes []stripShape, clean string) {
	t.Helper()
	for _, s := range surfaces {
		assertCleanPasses(t, s, clean)
		for _, shape := range shapes {
			tui, buf := newRenderTestTUI(t)
			pushEvent(t, tui, 1, s.ev(shape.payload))
			checkScrollbackBytes(t, tui, s.name+" / "+shape.name)
			buf.Reset()
			tui.draw()
			if strings.Contains(buf.String(), shape.payload) {
				t.Errorf("SECURITY: %s / %s: payload reached terminal verbatim: %q", s.name, shape.name, shape.payload)
			}
		}
	}
}

func TestScrollbackStripsTerminalEscapes(t *testing.T) {
	shapes := []stripShape{
		{"osc52 clipboard write", "\x1b]52;c;aG90IGNsaXBib2FyZA==\x07"},
		{"osc title rewrite", "\x1b]0;pwned\x07"},
		{"csi alt screen flip", "\x1b[?1049h"},
		{"csi private mode", "\x1b[?1000;1006h"},
		{"c0 row overwrite", "ok\rEVIL\x07\x08"},
	}
	surfaces := []stripSurface{
		{"TextDelta text", func(text string) control.Event { return control.TextDelta{Text: "say " + text} }},
		{"ThinkingDelta block", func(text string) control.Event { return control.ThinkingDelta{Block: jsonStr(t, text)} }},
		{"ToolResult content", func(text string) control.Event {
			return control.ToolResult{Content: []control.ContentBlock{{Type: "text", Text: text}}}
		}},
		{"Error message", func(text string) control.Event {
			return control.Error{Reason: "upstream", Message: "HTTP 500: " + text}
		}},
		{"TurnStarted user text", func(text string) control.Event {
			return control.TurnStarted{Turn: 1, Content: []control.ContentBlock{{Type: "text", Text: text}}}
		}},
	}
	assertStripsTerminalEscapes(t, surfaces, shapes, "Hello world 100%")
}

func TestProgressLinesStripTerminalEscapes(t *testing.T) {
	shapes := []stripShape{
		{"osc52 clipboard write", "building \x1b]52;c;aG90IGNsaXBib2FyZA==\x07 done"},
		{"csi alt screen flip", "\x1b[?1049h"},
		{"csi private mode", "step 1 \x1b[?1000;1006h step 2"},
		{"c0 row overwrite", "ok\rEVIL\x07\x08"},
	}
	surfaces := []stripSurface{
		{"ToolCallProgress partial", func(text string) control.Event {
			return control.ToolCallProgress{CallID: ids.NewCallID(), Partial: text}
		}},
		{"PermissionRequested args", func(text string) control.Event {
			args, err := json.Marshal(map[string]string{"cmd": "echo " + text})
			if err != nil {
				t.Fatal(err)
			}
			return control.PermissionRequested{CallID: ids.NewCallID(), Tool: "Bash", Args: args}
		}},
	}
	assertStripsTerminalEscapes(t, surfaces, shapes, "compiling 42%")
}

func TestTranscriptScrubC1AndBidi(t *testing.T) {
	shapes := []stripShape{
		{"csi-8bit alt screen", "\u009b?1049h"},
		{"osc-8bit title rewrite", "\u009d0;pwned\u009c"},
		{"rlo display reorder", "safe;\u202E;rm -rf ~"},
		{"zero-width smuggle", "ap\u200Bprove\uFEFF"},
	}
	surfaces := []stripSurface{
		{"TextDelta text", func(text string) control.Event { return control.TextDelta{Text: "say " + text} }},
		{"ThinkingDelta block", func(text string) control.Event { return control.ThinkingDelta{Block: jsonStr(t, text)} }},
		{"ToolResult content", func(text string) control.Event {
			return control.ToolResult{Content: []control.ContentBlock{{Type: "text", Text: text}}}
		}},
	}
	for _, s := range surfaces {
		assertCleanPasses(t, s, "Hello world 100%")
		for _, shape := range shapes {
			checkNoHostileRunes(t, s, shape)
		}
	}
}

func checkNoHostileRunes(t *testing.T, s stripSurface, shape stripShape) {
	t.Helper()
	tui, buf := newRenderTestTUI(t)
	pushEvent(t, tui, 1, s.ev(shape.payload))
	for i, ln := range tui.scrollback {
		if !strings.HasPrefix(ln, spinnerLineMarker) {
			if r, bad := hostileRuneIn(ln); bad {
				t.Errorf("SECURITY: %s / %s: scrollback[%d] stores hostile rune %#04x: %q", s.name, shape.name, i, r, ln)
				break
			}
		}
	}
	buf.Reset()
	tui.draw()
	if r, bad := hostileRuneIn(buf.String()); bad {
		t.Errorf("SECURITY: %s / %s: hostile rune %#04x reached terminal output", s.name, shape.name, r)
	}
}

func TestModalRedEscapesInjectedTasks(t *testing.T) {
	tui, buf := newRenderTestTUI(t)
	tui.height = 30
	t.Cleanup(func() { builtins.ResetTasks(tui.Session) })
	input := json.RawMessage(`{"tasks":[{"content":"step one \u001b]0;pwned\u0007\u001b[?1049h","status":"pending"},{"content":"ok\rEVIL","status":"in_progress","activeForm":"doing \u001b[?1000;1006h"}]}`)
	if _, err := (builtins.TaskList{}).Run(tool.WithSession(context.Background(), tui.Session), tool.ToolCall{Input: input}, nil); err != nil {
		t.Fatalf("seed TaskList: %v", err)
	}
	if handled, _ := tui.dispatchLocalSlash("/tasks"); !handled {
		t.Fatal("/tasks not handled locally")
	}
	tui.draw()
	out := buf.String()
	for _, bad := range []string{"\x1b]0;", "?1049", "?1000", "ok\rEVIL"} {
		if strings.Contains(out, bad) {
			t.Errorf("SECURITY: [tui-modal-escape-injection] %q reached terminal", bad)
		}
	}
	if !strings.Contains(out, "step one") {
		t.Error("SECURITY: visible task text blanked")
	}
}

func TestToolEventRedNameScrubbed(t *testing.T) {
	legs := []stripSurface{
		{"ToolCallStarted", func(name string) control.Event {
			return control.ToolCallStarted{CallID: ids.NewCallID(), Tool: name, Args: json.RawMessage(`{}`)}
		}},
		{"PermissionRequested", func(name string) control.Event {
			return control.PermissionRequested{CallID: ids.NewCallID(), Tool: name, Args: json.RawMessage(`{}`)}
		}},
	}
	payload := "bad\x1b]0;pwned\x07name\u009b31m"
	for _, leg := range legs {
		tui, buf := newRenderTestTUI(t)
		pushEvent(t, tui, 1, leg.ev(payload))
		if len(tui.scrollback) == 0 {
			t.Fatalf("%s produced no scrollback", leg.name)
		}
		checkScrollbackBytes(t, tui, "[tui-toolname-scrub] "+leg.name)
		buf.Reset()
		tui.draw()
		out := buf.String()
		if strings.Contains(out, "\x1b]0;") || strings.Contains(out, "\u009b") {
			t.Errorf("SECURITY: [tui-toolname-scrub] %s: raw escape reached terminal: %q", leg.name, out)
		}
		if !strings.Contains(out, "bad") || !strings.Contains(out, "name") {
			t.Errorf("SECURITY: [tui-toolname-scrub] %s: visible tool name blanked: %q", leg.name, out)
		}
	}
}

func TestModalTextStrips8BitStringSequences(t *testing.T) {
	for in, want := range map[string]string{
		"a\u0090qpayload\u009cb": "ab", "a\u0098sos body\u009cb": "ab",
		"a\u009b31mb": "ab", "a\u0090qx\u009cb \x1b[1mc": "ab c",
	} {
		if got := sanitizeModalText(in); got != want {
			t.Errorf("sanitizeModalText(%q) = %q, want %q", in, got, want)
		}
	}
}
