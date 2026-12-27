package acp_test

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	acpcore "github.com/DonaldMurillo/gofastr/core/acp"
	kilnacp "github.com/DonaldMurillo/gofastr/kiln/acp"
	"github.com/DonaldMurillo/gofastr/kiln/agent"
	"github.com/DonaldMurillo/gofastr/kiln/internal/kilntest"
	"github.com/DonaldMurillo/gofastr/kiln/journal"
)

// kilnMintShape is the timestamp+counter shape the session id must never
// have again: kiln-<UnixNano digits>-<counter digits>.
var kilnMintShape = regexp.MustCompile(`^kiln-[0-9]+-[0-9]+$`)

// randShape is the shape kid.Hex(16) mints: 32 lowercase hex characters,
// 128 bits of crypto/rand. A positive shape check is the honest pin: a
// "no long digit run" heuristic fails on random hex itself about one
// time in a hundred, since ten of the sixteen hex characters are digits.
var randShape = regexp.MustCompile(`^kiln-[0-9a-f]{32}$`)

// allDigits is a zero-padded decimal timestamp wearing the hex shape;
// 16 random bytes are all digits with probability (10/16)^32, never.
var allDigits = regexp.MustCompile(`^kiln-[0-9]{32}$`)

// Property: the ACP session id is a capability (session/load replays the
// whole journaled conversation on the bare id), so it is minted from
// crypto/rand — never from a wall-clock timestamp or a counter, which
// collapse the id space to a guessable window.
func TestAcpSessionIDUnpredictable(t *testing.T) {
	tools := newTools(t)
	a := kilnacp.New(tools)

	var ids []string
	for range 2 {
		s, err := a.NewSession(context.Background(), "")
		if err != nil {
			t.Fatalf("NewSession: %v", err)
		}
		ids = append(ids, s.ID())
	}
	if ids[0] == ids[1] {
		t.Fatalf("minted two sessions with the same id %q — test premise broken", ids[0])
	}

	for _, id := range ids {
		if kilnMintShape.MatchString(id) {
			t.Errorf("ACP session id %q is the exact kiln-<UnixNano>-<counter> shape — zero unpredictable bits; session/load treats the bare id as the replay capability, so it must be minted from crypto/rand", id)
		}
		if allDigits.MatchString(id) {
			t.Errorf("ACP session id %q is all digits: a padded timestamp, not 16 bytes of crypto/rand", id)
		}
		if !randShape.MatchString(id) {
			t.Errorf("ACP session id %q is not kiln-<32 hex> (16 bytes of crypto/rand): a timestamp or counter cannot produce that shape, anything else is a weaker mint", id)
		}
	}
}

// convo renders a provider conversation one message per line, so a
// test can compare what the model was shown.
func convo(msgs []agent.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case "assistant":
			var ids []string
			for _, c := range m.ToolCalls {
				ids = append(ids, c.CallID)
			}
			fmt.Fprintf(&b, "assistant:%s%v\n", m.Text, ids)
		case "tool_result":
			fmt.Fprintf(&b, "tool_result:%s ok=%v\n", m.ToolUseID, m.Result != nil && m.Result.OK)
		default:
			fmt.Fprintf(&b, "%s:%s\n", m.Role, m.Text)
		}
	}
	return b.String()
}

// A second prompt in a session shows the model the first one: its
// text, the tool calls it made and their results (2026-10-27 K7).
func TestPromptSeesEarlierPrompts(t *testing.T) {
	tools := newTools(t)
	prov := &kilntest.ScriptedProvider{Turns: []agent.Turn{
		{ToolCalls: []agent.ToolCall{postsCall("c1")}, StopReason: "tool_use"},
		{Text: "posts added", StopReason: "end_turn"},
		{Text: "second reply", StopReason: "end_turn"},
	}}
	d, sid := handshakedDialog(t, tools, kilnacp.WithProvider(prov))
	d.Request(3, "session/prompt", promptParams(sid, "add posts"))
	d.untilResponseID(3)
	d.Request(4, "session/prompt", promptParams(sid, "now what"))
	d.untilResponseID(4)

	want := "user:add posts\n" +
		"assistant:[c1]\n" +
		"tool_result:c1 ok=true\n" +
		"assistant:posts added[]\n" +
		"user:now what\n"
	if got := convo(prov.Seen[2].Messages); got != want {
		t.Errorf("second prompt showed the model:\n%s\nwant:\n%s", got, want)
	}
}

// Sessions keep their own conversations.
func TestSessionHistoriesAreSeparate(t *testing.T) {
	tools := newTools(t)
	prov := &kilntest.ScriptedProvider{Turns: []agent.Turn{
		{Text: "one", StopReason: "end_turn"},
		{Text: "two", StopReason: "end_turn"},
	}}
	d, sid := handshakedDialog(t, tools, kilnacp.WithProvider(prov))
	d.Request(3, "session/prompt", promptParams(sid, "first"))
	d.untilResponseID(3)
	d.Request(4, "session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})
	other := d.untilResponseID(4)["result"].(map[string]any)["sessionId"].(string)
	d.Request(5, "session/prompt", promptParams(other, "fresh"))
	d.untilResponseID(5)
	if got := convo(prov.Seen[1].Messages); got != "user:fresh\n" {
		t.Errorf("a new session showed the model:\n%s", got)
	}
}

// A prompt cancelled between tool calls leaves every call of that
// assistant turn answered: the one that ran with its result, the one
// that did not with a failure saying so. Anthropic's and OpenAI's APIs
// reject a request holding a tool call with no result, which would
// break every later prompt in the session.
func TestCancelledCallIsAnsweredNext(t *testing.T) {
	tools := newTools(t)
	held, release := make(chan struct{}), make(chan struct{})
	var (
		mu   sync.Mutex
		seen []agent.Request
	)
	prov := &funcProvider{fn: func(_ context.Context, req agent.Request) (agent.Turn, error) {
		mu.Lock()
		seen = append(seen, req)
		n := len(seen)
		mu.Unlock()
		if n > 1 {
			return agent.Turn{StopReason: "end_turn"}, nil
		}
		go tools.Live().ReadSession(func(*journal.Session) {
			close(held)
			<-release
		})
		<-held
		return agent.Turn{ToolCalls: []agent.ToolCall{
			{CallID: "c1", Name: "chat", Args: map[string]any{"role": "assistant", "text": "first"}},
			postsCall("c2"),
		}, StopReason: "tool_use"}, nil
	}}
	d, sid := handshakedDialog(t, tools, kilnacp.WithProvider(prov))
	d.Request(3, "session/prompt", promptParams(sid, "two calls"))
	<-held
	for {
		f := d.Frame()
		if f["method"] != "session/update" {
			continue
		}
		u := f["params"].(map[string]any)["update"].(map[string]any)
		if u["toolCallId"] == "c1" && u["status"] == "in_progress" {
			break
		}
	}
	d.Send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
	d.Request(4, "session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})
	d.untilResponseID(4)
	close(release)
	d.untilResponseID(3)

	d.Request(5, "session/prompt", promptParams(sid, "again"))
	d.untilResponseID(5)
	want := "user:two calls\n" +
		"assistant:[c1 c2]\n" +
		"tool_result:c1 ok=true\n" +
		"tool_result:c2 ok=false\n" +
		"user:again\n"
	mu.Lock()
	defer mu.Unlock()
	if got := convo(seen[1].Messages); got != want {
		t.Fatalf("the prompt after a cancel showed the model:\n%s\nwant:\n%s", got, want)
	}
	if r := seen[1].Messages[3].Result; r == nil || r.Kind != "cancelled" {
		t.Errorf("the call that never ran answered %+v, want kind cancelled", r)
	}
}

// A turn cancelled before its tool calls ran keeps the prompt and
// drops the turn: none of it happened.
func TestCancelBeforeToolsKeepsPrompt(t *testing.T) {
	tools := newTools(t)
	started := make(chan struct{})
	var (
		mu   sync.Mutex
		seen []agent.Request
	)
	prov := &funcProvider{fn: func(ctx context.Context, req agent.Request) (agent.Turn, error) {
		mu.Lock()
		seen = append(seen, req)
		n := len(seen)
		mu.Unlock()
		if n > 1 {
			return agent.Turn{StopReason: "end_turn"}, nil
		}
		close(started)
		<-ctx.Done()
		return agent.Turn{Text: "done anyway", ToolCalls: []agent.ToolCall{postsCall("c1")}, StopReason: "tool_use"}, nil
	}}
	d, sid := handshakedDialog(t, tools, kilnacp.WithProvider(prov))
	d.Request(3, "session/prompt", promptParams(sid, "add posts"))
	<-started
	d.Send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
	d.untilResponseID(3)
	d.Request(4, "session/prompt", promptParams(sid, "next"))
	d.untilResponseID(4)
	mu.Lock()
	defer mu.Unlock()
	if got := convo(seen[1].Messages); got != "user:add posts\nuser:next\n" {
		t.Errorf("the prompt after a cancel showed the model:\n%s", got)
	}
}

// Two connections that load one session take its turns one at a time:
// the second prompt reaches the provider after the first prompt's
// exchange is in the history, never beside it.
func TestSessionTurnsSerializeAcrossConnections(t *testing.T) {
	tools := newTools(t)
	first, release := make(chan struct{}), make(chan struct{})
	second := make(chan agent.Request, 1)
	var calls int
	var mu sync.Mutex
	prov := &funcProvider{fn: func(_ context.Context, req agent.Request) (agent.Turn, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			close(first)
			<-release
			return agent.Turn{Text: "r1", StopReason: "end_turn"}, nil
		}
		second <- req
		return agent.Turn{Text: "r2", StopReason: "end_turn"}, nil
	}}
	d1, d2, sid := sharedSession(t, kilnacp.NewServer(tools, kilnacp.WithProvider(prov)))
	d1.Request(3, "session/prompt", promptParams(sid, "one"))
	<-first
	d2.Request(3, "session/prompt", promptParams(sid, "two"))
	// Give a second prompt that does not wait its turn time to reach
	// the provider while the first is still running.
	select {
	case <-second:
		t.Fatal("the second prompt reached the provider while the first was running")
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	d1.untilResponseID(3)
	d2.untilResponseID(3)
	req := <-second
	if got, want := convo(req.Messages), "user:one\nassistant:r1[]\nuser:two\n"; got != want {
		t.Errorf("the second connection's prompt showed the model:\n%s\nwant:\n%s", got, want)
	}
}

// sharedSession opens two connections to srv: the first creates a
// session and the second loads it.
func sharedSession(t *testing.T, srv *acpcore.Server) (*dialog, *dialog, string) {
	t.Helper()
	d1 := startDialog(t, srv)
	d1.Request(1, "initialize", map[string]any{"protocolVersion": 1})
	d1.untilResponseID(1)
	d1.Request(2, "session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})
	sid := d1.untilResponseID(2)["result"].(map[string]any)["sessionId"].(string)

	d2 := startDialog(t, srv)
	d2.Request(1, "initialize", map[string]any{"protocolVersion": 1})
	d2.untilResponseID(1)
	d2.Request(2, "session/load", map[string]any{"sessionId": sid, "cwd": t.TempDir(), "mcpServers": []any{}})
	if f := d2.untilResponseID(2); f["error"] != nil {
		t.Fatalf("session/load: %v", f["error"])
	}
	return d1, d2, sid
}

// A prompt cancelled while it waits for the session's turn answers
// cancelled at once and leaves nothing behind.
func TestCancelWhileWaitingForTurn(t *testing.T) {
	tools := newTools(t)
	first, release := make(chan struct{}), make(chan struct{})
	var calls int
	var mu sync.Mutex
	prov := &funcProvider{fn: func(context.Context, agent.Request) (agent.Turn, error) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			close(first)
			<-release
		}
		return agent.Turn{Text: "r", StopReason: "end_turn"}, nil
	}}
	d1, d2, sid := sharedSession(t, kilnacp.NewServer(tools, kilnacp.WithProvider(prov)))
	defer close(release)
	d1.Request(3, "session/prompt", promptParams(sid, "one"))
	<-first
	d2.Request(3, "session/prompt", promptParams(sid, "waiting"))
	d2.Send(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
	resp := d2.untilResponseID(3)
	if got := resp["result"].(map[string]any)["stopReason"]; got != acpcore.StopCancelled {
		t.Errorf("stopReason = %v, want cancelled", got)
	}
	tools.Live().ReadSession(func(s *journal.Session) {
		for _, ev := range s.Chat {
			if ev.Message != nil && ev.Message.Text == "waiting" {
				t.Error("the cancelled waiting prompt was journaled")
			}
		}
	})
}
