package textsafe

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestLogPanicRecoversAndScrubs(t *testing.T) {
	for _, test := range []struct {
		name  string
		value any
	}{
		{name: "unsafe characters", value: "boom\n\x1b[31m\u202e"},
		{name: "truncation", value: strings.Repeat("é", maxRecoveredLen)},
		{name: "nil panic"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			func() {
				defer LogPanic(context.Background(), "callback panicked")
				panic(test.value)
			}()
			assertPanicLogRecord(t, output.Bytes(), test.value)
		})
	}
}

func assertPanicLogRecord(t *testing.T, raw []byte, wantValue any) {
	t.Helper()
	if bytes.Count(raw, []byte{'\n'}) != 1 {
		t.Fatalf("want one panic record, got %q", string(raw))
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	if record["level"] != "ERROR" || record["msg"] != "callback panicked" {
		t.Fatalf("unexpected panic record: %v", record)
	}
	logged, ok := record["panic"].(string)
	if !ok || logged == "" || (wantValue != nil && logged != Recovered(wantValue)) {
		t.Fatalf("panic = %q, want scrubbed %q", logged, Recovered(wantValue))
	}
	for _, codepoint := range logged {
		if IsUnsafe(codepoint) {
			t.Fatalf("panic contains unsafe codepoint %U", codepoint)
		}
	}
	if stack, ok := record["stack"].(string); !ok || !strings.Contains(stack, "TestLogPanicRecoversAndScrubs") {
		t.Fatalf("stack = %v, want the panicking frame", record["stack"])
	}
	if pt, ok := record["panic_type"].(string); !ok || pt == "" {
		t.Fatalf("panic_type = %v, want non-empty type name", record["panic_type"])
	}
}

func TestLogPanicWithoutPanicIsSilent(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	func() {
		defer LogPanic(context.Background(), "not panicked")
	}()
	if output.Len() != 0 {
		t.Fatalf("normal return logged %q", output.String())
	}
}

func TestPanicOrigin(t *testing.T) {
	const head = "goroutine 1 [running]:\nruntime/debug.Stack()\n\t/go/stack.go:1\n"
	const body = "app.boom()\n\t/app/boom.go:12\n"
	for name, tc := range map[string]struct{ in, want string }{
		"with panic frame": {head + "panic({0x1, 0x2})\n\t/go/panic.go:860\n" + body, body},
		"no panic frame":   {head + body, head + body},
		"truncated panic":  {head + "panic({0x1, 0x2})", head + "panic({0x1, 0x2})"},
		"nothing after":    {head + "panic({0x1, 0x2})\n\t/go/panic.go:860\n", head + "panic({0x1, 0x2})\n\t/go/panic.go:860\n"},
	} {
		if got := PanicOrigin(tc.in); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestLogRecoveredNilCtxAndExplicitStack(t *testing.T) {
	var output bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&output, nil))
	//nolint:staticcheck // intentionally testing nil ctx fallback
	LogRecovered(nil, log, "explicit stack", "kaboom", []byte("goroutine 1:\npanic(1)\n\tp.go:1\napp.fn()\n\tf.go:9\n"), "in", "test")
	var record map[string]any
	if err := json.Unmarshal(output.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["panic"] != "kaboom" || record["panic_type"] != "string" || record["in"] != "test" {
		t.Fatalf("unexpected log record: %v", record)
	}
	if want := "app.fn()\n\tf.go:9\n"; record["stack"] != want {
		t.Fatalf("stack = %q, want supplied origin %q", record["stack"], want)
	}
}
