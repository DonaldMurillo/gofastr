package kilntest

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/DonaldMurillo/gofastr/kiln/agent"
)

func TestScriptedProviderReplaysTurnsInOrderThenEnds(t *testing.T) {
	p := &ScriptedProvider{Turns: []agent.Turn{{Text: "first"}, {Text: "second", StopReason: "tool_use"}}}
	for i, want := range []agent.Turn{{Text: "first"}, {Text: "second", StopReason: "tool_use"}, {StopReason: "end_turn"}} {
		got, err := p.Stream(context.Background(), agent.Request{System: "sys"})
		if err != nil || got.Text != want.Text || got.StopReason != want.StopReason {
			t.Fatalf("turn %d = %+v, %v; want %+v", i, got, err, want)
		}
	}
	if len(p.Seen) != 3 || p.Seen[2].System != "sys" || len(p.Turns) != 0 {
		t.Fatalf("recorded %d requests with %d turns left, want 3 and 0", len(p.Seen), len(p.Turns))
	}
}

type recordingWriter struct {
	bytes.Buffer
	closed bool
}

func (w *recordingWriter) Close() error { w.closed = true; return nil }

func TestPipeDialogFramesRequestsAndDecodesReplies(t *testing.T) {
	sent := &recordingWriter{}
	t.Run("dialog", func(t *testing.T) {
		d := StartPipeDialog(t, sent, strings.NewReader("not json\n"+`{"id":7,"result":{"sessionId":"s1"}}`+"\n"))
		d.Request(7, "session/new", map[string]any{"cwd": "/tmp"})
		d.Request(8, "ping", nil)
		want := `{"id":7,"jsonrpc":"2.0","method":"session/new","params":{"cwd":"/tmp"}}` + "\n" +
			`{"id":8,"jsonrpc":"2.0","method":"ping"}` + "\n"
		if sent.String() != want {
			t.Fatalf("request frames = %q, want %q", sent.String(), want)
		}
		f := d.Frame()
		if result, _ := f["result"].(map[string]any); result["sessionId"] != "s1" {
			t.Fatalf("frame = %v, want the reply after the undecodable line", f)
		}
	})
	if !sent.closed {
		t.Fatal("the request writer must be closed when the test that started the dialog ends")
	}
}

func TestNewToolsServesAnEmptyWorld(t *testing.T) {
	tools := NewTools(t, "kilntest")
	if len(tools.List()) == 0 {
		t.Fatal("NewTools returned a tool set with no descriptors")
	}
	if w := tools.Live().Session().World; w == nil || len(w.Entities) != 0 || len(w.Pages) != 0 {
		t.Fatalf("fresh session world = %+v, want empty", w)
	}
}
