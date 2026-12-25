package mcpserver

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
)

// roundsProvider answers each request with the next round of events; ahead, when set, runs before each.
type roundsProvider struct {
	fakeProvider
	rounds [][]provider.StreamEvent
	ahead  func(round int)
	served atomic.Int32
}

func (p *roundsProvider) Chat(context.Context, *provider.Request) (<-chan provider.StreamEvent, error) {
	n := int(p.served.Add(1)) - 1
	if p.ahead != nil {
		p.ahead(n)
	}
	if n >= len(p.rounds) {
		return nil, errors.New("no round left")
	}
	ch := make(chan provider.StreamEvent, len(p.rounds[n]))
	for _, ev := range p.rounds[n] {
		ch <- ev
	}
	close(ch)
	return ch, nil
}

func says(text string) []provider.StreamEvent {
	return []provider.StreamEvent{
		{Kind: provider.KindTextDelta, Text: text},
		{Kind: provider.KindStop, FinishReason: "stop"},
	}
}

var callsAMissingTool = []provider.StreamEvent{
	{Kind: provider.KindToolUseStart, ToolUse: &control.ToolUse{ID: "call_1", Name: "nope"}},
	{Kind: provider.KindToolUseStop},
	{Kind: provider.KindStop, FinishReason: "tool_calls"},
}

func runTurn(t *testing.T, s *Server, session ids.SessionID) (text, failure string) {
	t.Helper()
	resp := runMCPRequest(t, s, callTool(7, "harness.run_agent_with_shell_access", map[string]any{
		"sessionId": string(session), "prompt": "hi", "wait": "turn",
	}))
	if e, ok := resp["error"].(map[string]any); ok {
		failure, _ = e["message"].(string)
		return "", failure
	}
	content := resp["result"].(map[string]any)["content"].([]any)
	return content[0].(map[string]any)["text"].(string), ""
}

// The engine hands a failed tool call back to the model, so the turn goes on after its Error event.
func TestWaitTurnReturnsTheAnswerAfterAToolError(t *testing.T) {
	s, session, mux := newTestServer(t)
	mux.EngineFor(session).Provider = &roundsProvider{rounds: [][]provider.StreamEvent{
		callsAMissingTool, says("answer without the tool"),
	}}
	if text, failure := runTurn(t, s, session); text != "answer without the tool" {
		t.Fatalf("text %q, error %q; want the answer that follows the tool's error", text, failure)
	}
}

func TestWaitTurnAnswersAnErrorWhenTheTurnFails(t *testing.T) {
	brokenOff := []provider.StreamEvent{
		{Kind: provider.KindTextDelta, Text: "half an ans"},
		{Kind: provider.KindError, Err: errors.New("upstream went away")},
	}
	for name, tc := range map[string]struct {
		rounds [][]provider.StreamEvent
		want   []string
	}{
		"the stream breaks off":           {[][]provider.StreamEvent{brokenOff}, []string{"error", "upstream went away"}},
		"the request after a tool fails":  {[][]provider.StreamEvent{callsAMissingTool}, []string{"error", "no round left"}},
		"the model says nothing":          {[][]provider.StreamEvent{says("")}, []string{"empty", "no content"}},
		"the stream ends without a stop":  {[][]provider.StreamEvent{{{Kind: provider.KindTextDelta, Text: "half"}}}, []string{"error"}},
		"the model never stops for tools": {repeat(callsAMissingTool, 30), []string{"iteration_limit"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, session, mux := newTestServer(t)
			mux.EngineFor(session).Provider = &roundsProvider{rounds: tc.rounds}
			text, failure := runTurn(t, s, session)
			for _, want := range tc.want {
				if !strings.Contains(failure, want) {
					t.Errorf("text %q, error %q; want an error with %q", text, failure, want)
				}
			}
		})
	}
}

func repeat(round []provider.StreamEvent, n int) (out [][]provider.StreamEvent) {
	for range n {
		out = append(out, round)
	}
	return out
}

// The session is closed under a running turn, so no TurnEnded reaches the call.
func TestWaitTurnAnswersAnErrorWhenTheSessionCloses(t *testing.T) {
	s, session, mux := newTestServer(t)
	eng := mux.EngineFor(session)
	closed := make(chan struct{})
	eng.Provider = &roundsProvider{
		rounds: [][]provider.StreamEvent{says("too late")},
		ahead: func(int) {
			eng.Bus.Close()
			close(closed)
		},
	}
	text, failure := runTurn(t, s, session)
	<-closed
	if failure == "" {
		t.Fatalf("answered %q as a finished turn; want an error, the turn's end was never seen", text)
	}
}

// The turn slot is free just before the last turn's TurnEnded goes out, so a call can start its turn in between.
func TestWaitTurnSkipsTheEndOfTheTurnBefore(t *testing.T) {
	s, session, mux := newTestServer(t)
	eng := mux.EngineFor(session)
	hooked, secondRuns, firstOver := make(chan struct{}), make(chan struct{}), make(chan struct{})
	eng.Provider = &roundsProvider{
		rounds: [][]provider.StreamEvent{says("first"), says("second")},
		ahead: func(round int) {
			if round == 0 {
				<-hooked
				return
			}
			close(secondRuns)
			<-firstOver
		},
	}
	ended := eng.Bus.Subscribe(t.Context())
	first := &mcpClient{id: ids.NewClientID()}
	if err := mux.Dispatch(t.Context(), first, control.SendInput{SessionID: session, Content: engine.SimpleInput("one")}); err != nil {
		t.Fatal(err)
	}
	var text, failure string
	answered := make(chan struct{})
	release := eng.OnTurnEnd
	eng.OnTurnEnd = func() {
		release()
		go func() {
			defer close(answered)
			text, failure = runTurn(t, s, session)
		}()
		<-secondRuns
	}
	close(hooked)
	for env := range ended {
		if env.Kind == "TurnEnded" {
			break
		}
	}
	close(firstOver)
	<-answered
	if text != "second" {
		t.Fatalf("text %q, error %q; want the answer of the call's own turn", text, failure)
	}
}
