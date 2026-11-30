package mcp

import (
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/core/stream"
)

func TestStreamSSEFramesLikeStreamEncode(t *testing.T) {
	for _, c := range []struct{ name, data, want string }{
		{"", "", "data: \n\n"},
		{"tick", "hello", "event: tick\ndata: hello\n\n"},
		{"ok\ndata: pwned", "a\nb\n\nevent: forged", "event: ok\ndata: a\ndata: b\ndata: \ndata: event: forged\n\n"},
		{"x\x00y", "\n\n", "event: x\ndata: \ndata: \ndata: \n\n"},
		{"name", "line1\nline2\nline3", "event: name\ndata: line1\ndata: line2\ndata: line3\n\n"},
	} {
		var b strings.Builder
		StreamSSE(&b, c.name, c.data)
		if b.String() != c.want {
			t.Errorf("StreamSSE(%q, %q) = %q, want %q", c.name, c.data, b.String(), c.want)
		}
		if enc := stream.Encode(stream.Event{Type: stream.Custom, Name: c.name, Data: c.data}); enc != b.String() {
			t.Errorf("StreamSSE and stream.Encode disagree for %q, %q:\nmcp    %q\nstream %q", c.name, c.data, b.String(), enc)
		}
	}
	for _, c := range []struct{ data, want string }{
		{"a\r\nb\rc", "event: e\ndata: a\ndata: b\ndata: c\n\n"},
		{"nul\x00kept", "event: e\ndata: nul\x00kept\n\n"},
	} {
		var b strings.Builder
		StreamSSE(&b, "e", c.data)
		if b.String() != c.want {
			t.Errorf("StreamSSE keeps payload bytes: %q framed %q, want %q", c.data, b.String(), c.want)
		}
	}
}
