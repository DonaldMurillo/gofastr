package chat

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/DonaldMurillo/gofastr/kiln/journal"
)

func TestToolCallPreviewRuneBoundary(t *testing.T) {
	prefix := strings.Repeat("a", 70) + "日"
	call := &journal.ChatEvent{Call: &journal.ToolCallPayload{
		CallID: "call-1", Name: "test_tool", Args: map[string]any{"x": prefix + "本語tail"},
	}}
	failure := &journal.ChatEvent{Result: &journal.ToolResultPayload{CallID: "call-1"}}
	var b strings.Builder
	renderChatEvent(&b, call, nil, nil)
	renderChatEvent(&b, failure, nil, map[string]*journal.ChatEvent{"call-1": call})

	got := b.String()
	want := prefix + "…"
	if !utf8.ValidString(got) || strings.Count(got, want) != 2 {
		t.Fatalf("tool-call row and retry prompt must both contain %q, got %q", want, got)
	}
}
