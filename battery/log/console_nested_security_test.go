package log

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

type nestedValuer string

func (v nestedValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("inner", string(v)))
}

func consoleLine(t *testing.T, args ...any) string {
	t.Helper()
	var buf bytes.Buffer
	slog.New(newFanoutHandler([]Sink{sinkFor(&buf, false)}, nil)).Info("m", args...)
	return strings.TrimSuffix(buf.String(), "\n")
}

func TestConsoleSinkEscapesNestedValues(t *testing.T) {
	const bad = "a\x00\x1b[31m\n\x7f\u0085\u009b2J\u200b\u202e\u2028\U000e0041z"
	cases := map[string][]any{
		"group value":     {slog.Group("req", "ua", bad)},
		"group key":       {slog.Group("req", bad, "v")},
		"error in group":  {slog.Group("req", "err", errors.New(bad))},
		"valuer in group": {slog.Group("req", "who", nestedValuer(bad))},
		"slice":           {"tags", []string{"ok", bad}},
		"map value":       {"hdr", map[string]string{"k": bad}},
		"map key":         {"hdr", map[string]string{bad: "v"}},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			line := consoleLine(t, args...)
			if textsafe.ContainsUnsafe(line) {
				t.Errorf("console line carries a live control or invisible rune: %q", line)
			}
			if !strings.Contains(line, `\u009b`) || !strings.Contains(line, `\u202e`) {
				t.Errorf("console line lost the escaped runes: %q", line)
			}
		})
	}
}

func TestConsoleSinkReplacesRawC1Bytes(t *testing.T) {
	if line := consoleLine(t, "raw", json.RawMessage("[\"\x9b2J\"]")); strings.Contains(line, "\x9b") {
		t.Errorf("a json.RawMessage put a raw C1 byte on the console: %q", line)
	}
	var buf bytes.Buffer
	if err := sinkFor(&buf, false).Write([]byte("not json \x9b2J")); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "\x9b") {
		t.Errorf("a malformed entry put a raw C1 byte on the console: %q", buf.String())
	}
}

func TestConsoleSinkKeepsNestedTextAsIs(t *testing.T) {
	const flag = "\U0001f3f4\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f"
	line := consoleLine(t, slog.Group("g", "s", `say "hé" \ 日本 `+flag, "n", 7), "l", []any{1.5, true, nil})
	want := `g={"s":"say \"hé\" \\ 日本 ` + flag + `","n":7} l=[1.5,true,null]`
	if !strings.HasSuffix(line, want) {
		t.Errorf("console line = %q, want it to end in %q", line, want)
	}
}
