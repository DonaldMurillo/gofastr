package rest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// classToken mints a token for session with the given identity class.
func classToken(t *testing.T, s *Server, session ids.SessionID, class control.IdentityClass) string {
	t.Helper()
	return jtiToken(t, s, session, class, ids.NewJTI())
}

// jtiToken mints a token with an explicit JTI.
func jtiToken(t *testing.T, s *Server, session ids.SessionID, class control.IdentityClass, jti ids.JTI) string {
	t.Helper()
	tok, err := s.Encoder.Encode(auth.Claims{
		Ver:           auth.VerCurrent,
		JTI:           jti,
		Sessions:      []ids.SessionID{session},
		IdentityClass: class,
		ExpiresAt:     time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatalf("encode token: %v", err)
	}
	return tok
}

// A REST command runs as the token's identity class. An agent-class
// token cannot answer a permission prompt, which needs a human; a
// human-class token can. Every REST caller used to be stamped human.
func TestRestAnswerUsesTokenClass(t *testing.T) {
	for _, tc := range []struct {
		class control.IdentityClass
		want  int
	}{
		{control.IdentityAgent, http.StatusConflict},
		{control.IdentityHuman, http.StatusAccepted},
	} {
		t.Run(tc.class.String(), func(t *testing.T) {
			s, session, _, _ := newWiredTestServer(t)
			tok := classToken(t, s, session, tc.class)
			call := ids.NewCallID()
			answers := s.Mux.Subscribe(session, call)
			defer s.Mux.Unsubscribe(session, call)

			req := httptest.NewRequest("POST", "/v1/sessions/"+string(session)+"/permission",
				strings.NewReader(`{"callId":"`+string(call)+`","decision":"allow"}`))
			req.Header.Set("X-Harness-Token", tok)
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("%s token answer: status %d, want %d (%s)", tc.class, rec.Code, tc.want, rec.Body)
			}
			select {
			case a := <-answers:
				if tc.class != control.IdentityHuman {
					t.Fatalf("%s token's answer reached the prompt: %+v", tc.class, a)
				}
			default:
				if tc.class == control.IdentityHuman {
					t.Fatal("human answer never reached the prompt")
				}
			}
		})
	}
}

// heldProvider streams nothing until the turn's context ends.
type heldProvider struct{ strictWireProvider }

func (heldProvider) Chat(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// Every REST request is its own connection, with a fresh ClientID, and
// every request made with one token is that token's principal: a second
// input while the first one's turn runs is refused without naming the JTI,
// and an agent token answering a prompt raised in its own turn from another
// request is refused as self-approval, which another agent token is not.
func TestRestConnectionPerRequestPrincipalPerToken(t *testing.T) {
	s, session, eng, _ := newWiredTestServer(t)
	tokA := classToken(t, s, session, control.IdentityHuman)
	post := func(sess ids.SessionID, tok, verb, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/sessions/"+string(sess)+"/"+verb, strings.NewReader(body))
		req.Header.Set("X-Harness-Token", tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	const input = `{"content":[{"type":"text","text":"hi"}]}`
	originator := func(tok string) ids.ClientID {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		events := eng.Bus.Subscribe(ctx)
		if rec := post(session, tok, "input", input); rec.Code != http.StatusAccepted {
			t.Fatalf("input: status %d (%s)", rec.Code, rec.Body)
		}
		var who ids.ClientID
		deadline := time.After(2 * time.Second)
		for {
			select {
			case env := <-events:
				ev, err := control.DecodeEvent(env)
				if err != nil {
					t.Fatal(err)
				}
				switch e := ev.(type) {
				case control.TurnStarted:
					who = e.Originator
				case control.TurnEnded:
					return who
				}
			case <-deadline:
				t.Fatal("turn never ended")
			}
		}
	}
	a1, a2 := originator(tokA), originator(tokA)
	if !ids.ValidClient(a1) || !ids.ValidClient(a2) {
		t.Errorf("client ids %q, %q are not valid ClientIDs", a1, a2)
	}
	if a1 == a2 {
		t.Errorf("two requests of one token dispatched as one connection %q", a1)
	}

	held := ids.NewSessionID()
	bus := engine.NewBus(held)
	t.Cleanup(bus.Close)
	s.Mux.RegisterEngine(engine.NewEngine(held, bus, heldProvider{}, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	jti := ids.NewJTI()
	tok := jtiToken(t, s, held, control.IdentityHuman, jti)
	if rec := post(held, tok, "input", input); rec.Code != http.StatusAccepted {
		t.Fatalf("held input: status %d (%s)", rec.Code, rec.Body)
	}
	defer post(held, tok, "cancel", `{}`)
	rec := post(held, tok, "input", input)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "TurnInProgress") || strings.Contains(rec.Body.String(), string(jti)) {
		t.Fatalf("second input of the same token: %d %s, want 409 TurnInProgress naming no principal", rec.Code, rec.Body)
	}

	agentSess := ids.NewSessionID()
	agentBus := engine.NewBus(agentSess)
	t.Cleanup(agentBus.Close)
	s.Mux.RegisterEngine(engine.NewEngine(agentSess, agentBus, heldProvider{}, "fake", engine.NewDispatcher(agentBus, tool.NewRegistry())))
	agent := classToken(t, s, agentSess, control.IdentityAgent)
	if rec := post(agentSess, agent, "input", input); rec.Code != http.StatusAccepted {
		t.Fatalf("agent input: status %d (%s)", rec.Code, rec.Body)
	}
	defer post(agentSess, agent, "cancel", `{}`)
	call := ids.NewCallID()
	s.Mux.Subscribe(agentSess, call)
	defer s.Mux.Unsubscribe(agentSess, call)
	answer := `{"callId":"` + string(call) + `","decision":"allow"}`
	if rec := post(agentSess, agent, "permission", answer); !strings.Contains(rec.Body.String(), multiplex.ErrAgentCannotSelfApprove.Error()) {
		t.Errorf("the agent token answering its own turn's prompt: %d %s, want self-approval refused", rec.Code, rec.Body)
	}
	other := classToken(t, s, agentSess, control.IdentityAgent)
	if rec := post(agentSess, other, "permission", answer); !strings.Contains(rec.Body.String(), multiplex.ErrHumanAnswerRequired.Error()) {
		t.Errorf("another agent token answering: %d %s, want a human answer required", rec.Code, rec.Body)
	}
}
