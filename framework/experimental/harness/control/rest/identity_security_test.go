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
			answers, unsub := s.Mux.Subscribe(session, call)
			defer unsub()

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

// restPoster posts a verb to the REST server for a session, with a token.
type restPoster func(sess ids.SessionID, tok, verb, body string) *httptest.ResponseRecorder

// posterFor answers a restPoster on s.
func posterFor(t *testing.T, s *Server) restPoster {
	t.Helper()
	return func(sess ids.SessionID, tok, verb, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/sessions/"+string(sess)+"/"+verb, strings.NewReader(body))
		req.Header.Set("X-Harness-Token", tok)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
}

const restInput = `{"content":[{"type":"text","text":"hi"}]}`

// originatorOf posts one input as tok and answers the ClientID the turn's
// TurnStarted named as its originator.
func originatorOf(t *testing.T, eng *engine.Engine, post restPoster, sess ids.SessionID, tok string) ids.ClientID {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := eng.Bus.Subscribe(ctx)
	if rec := post(sess, tok, "input", restInput); rec.Code != http.StatusAccepted {
		t.Fatalf("input: status %d (%s)", rec.Code, rec.Body)
	}
	return waitOriginator(t, events)
}

// waitOriginator reads the bus until one turn ends and answers the ClientID
// its TurnStarted named.
func waitOriginator(t *testing.T, events <-chan control.EventEnvelope) ids.ClientID {
	t.Helper()
	var who ids.ClientID
	deadline := time.After(2 * time.Second)
	for {
		select {
		case env := <-events:
			ev, err := control.DecodeEvent(env)
			if err != nil {
				t.Fatal(err)
			}
			if started, ok := ev.(control.TurnStarted); ok {
				who = started.Originator
			} else if _, ended := ev.(control.TurnEnded); ended {
				return who
			}
		case <-deadline:
			t.Fatal("turn never ended")
		}
	}
}

// registerHeldEngine registers on the mux an engine whose provider holds
// every turn open until it is cancelled, and answers its session id.
func registerHeldEngine(t *testing.T, s *Server) ids.SessionID {
	t.Helper()
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	s.Mux.RegisterEngine(engine.NewEngine(sess, bus, heldProvider{}, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	return sess
}

// Every REST request is its own connection, with a fresh ClientID.
func TestRestConnectionPerRequest(t *testing.T) {
	s, session, eng, _ := newWiredTestServer(t)
	post := posterFor(t, s)
	tokA := classToken(t, s, session, control.IdentityHuman)
	a1, a2 := originatorOf(t, eng, post, session, tokA), originatorOf(t, eng, post, session, tokA)
	if !ids.ValidClient(a1) || !ids.ValidClient(a2) {
		t.Errorf("client ids %q, %q are not valid ClientIDs", a1, a2)
	}
	if a1 == a2 {
		t.Errorf("two requests of one token dispatched as one connection %q", a1)
	}
}

// Every request made with one token is that token's principal: a second
// input while the first one's turn runs is refused without naming the JTI.
func TestRestHeldTurnRefusesSecondInputOfToken(t *testing.T) {
	s, _, _, _ := newWiredTestServer(t)
	post := posterFor(t, s)
	held := registerHeldEngine(t, s)
	jti := ids.NewJTI()
	tok := jtiToken(t, s, held, control.IdentityHuman, jti)
	if rec := post(held, tok, "input", restInput); rec.Code != http.StatusAccepted {
		t.Fatalf("held input: status %d (%s)", rec.Code, rec.Body)
	}
	t.Cleanup(func() { post(held, tok, "cancel", `{}`) })
	rec := post(held, tok, "input", restInput)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "TurnInProgress") || strings.Contains(rec.Body.String(), string(jti)) {
		t.Fatalf("second input of the same token: %d %s, want 409 TurnInProgress naming no principal", rec.Code, rec.Body)
	}
}

// An agent token answering a prompt raised in its own turn from another
// request is refused as self-approval, which another agent token is not.
func TestRestAgentTokenCannotApproveItsOwnPrompt(t *testing.T) {
	s, _, _, _ := newWiredTestServer(t)
	post := posterFor(t, s)
	agentSess := registerHeldEngine(t, s)
	agent := classToken(t, s, agentSess, control.IdentityAgent)
	if rec := post(agentSess, agent, "input", restInput); rec.Code != http.StatusAccepted {
		t.Fatalf("agent input: status %d (%s)", rec.Code, rec.Body)
	}
	t.Cleanup(func() { post(agentSess, agent, "cancel", `{}`) })
	call := ids.NewCallID()
	_, unsub := s.Mux.Subscribe(agentSess, call)
	t.Cleanup(unsub)
	answer := `{"callId":"` + string(call) + `","decision":"allow"}`
	if rec := post(agentSess, agent, "permission", answer); !strings.Contains(rec.Body.String(), multiplex.ErrAgentCannotSelfApprove.Error()) {
		t.Errorf("the agent token answering its own turn's prompt: %d %s, want self-approval refused", rec.Code, rec.Body)
	}
	other := classToken(t, s, agentSess, control.IdentityAgent)
	if rec := post(agentSess, other, "permission", answer); !strings.Contains(rec.Body.String(), multiplex.ErrHumanAnswerRequired.Error()) {
		t.Errorf("another agent token answering: %d %s, want a human answer required", rec.Code, rec.Body)
	}
}
