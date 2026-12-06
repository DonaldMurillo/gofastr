package tui

import (
	"strings"
	"testing"
)

func TestToolCallArgsRuneBoundary(t *testing.T) {
	prefix := `{"q":"` + strings.Repeat("a", 67) + "日"
	if got, want := summarizeArgs([]byte(prefix+"本語tail"+`"}`)), prefix+"…"; got != want {
		t.Errorf("tool-call preview = %q, want %q", got, want)
	}
	exact := `{"q":"` + strings.Repeat("a", 70) + "é" + `"}`
	if got := summarizeArgs([]byte(exact)); got != exact {
		t.Errorf("80-byte tool-call preview = %q, want it unchanged", got)
	}
}
