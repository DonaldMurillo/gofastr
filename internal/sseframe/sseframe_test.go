package sseframe

import (
	"strings"
	"testing"
)

func TestFramesKeepControlCharactersOutOfFields(t *testing.T) {
	for _, tc := range []struct {
		name, id, event string
		eventLine       bool
		data, want      string
		write           func(*strings.Builder, string, string, bool, string)
	}{
		{"plain", "7", "tick", false, "a\nb", "id: 7\nevent: tick\ndata: a\ndata: b\n\n", Append},
		{"no id or event", "", "", false, "x", "data: x\n\n", Append},
		{"forced empty event line", "", "", true, "x", "event: \ndata: x\n\n", Append},
		{"field cut at a line break", "7\nevent: evil", "tick\rdata: evil", false, "x", "id: 7\nevent: tick\ndata: x\n\n", Append},
		{"field cut at NUL", "7\x00z", "", false, "x", "id: 7\ndata: x\n\n", Append},
		{"text drops CR and NUL", "", "", false, "a\r\nb\x00c\rd", "data: a\ndata: bcd\n\n", Append},
		{"bytes turn CR into a line", "", "", false, "a\r\nb\rc\x00d", "data: a\ndata: b\ndata: c\x00d\n\n", AppendBytes},
	} {
		var b strings.Builder
		tc.write(&b, tc.id, tc.event, tc.eventLine, tc.data)
		if b.String() != tc.want {
			t.Errorf("%s: frame %q, want %q", tc.name, b.String(), tc.want)
		}
	}
}
