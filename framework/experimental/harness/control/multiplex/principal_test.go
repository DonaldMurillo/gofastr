package multiplex

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// heldProvider streams nothing until release closes, so a turn stays running.
type heldProvider struct{ release chan struct{} }

func (heldProvider) Name() string { return "held" }
func (p heldProvider) Chat(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent, 1)
	go func() {
		defer close(ch)
		select {
		case <-p.release:
			ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
		case <-ctx.Done():
		}
	}()
	return ch, nil
}
func (heldProvider) Models(_ context.Context) ([]provider.Model, error) { return nil, nil }
func (heldProvider) TokenCount(_ context.Context, _ string, _ []provider.Message) (int, error) {
	return 0, nil
}

// heldTurn starts a turn from owner that runs until the test ends.
func heldTurn(t *testing.T, m *Mux, owner control.Client) ids.SessionID {
	t.Helper()
	session := ids.NewSessionID()
	bus := engine.NewBus(session)
	release := make(chan struct{})
	e := engine.NewEngine(session, bus, heldProvider{release: release}, "m", engine.NewDispatcher(bus, tool.NewRegistry()))
	m.RegisterEngine(e)
	t.Cleanup(func() {
		close(release)
		for deadline := time.Now().Add(2 * time.Second); m.engines[session].turnBusy.Load() && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		bus.Close()
	})
	if err := m.Dispatch(context.Background(), owner, control.SendInput{
		SessionID: session, Content: engine.SimpleInput("go"),
	}); err != nil {
		t.Fatalf("owner's SendInput: %v", err)
	}
	return session
}

// Two sockets of one token are two connections with one principal: both
// attach, and a second SendInput is refused with the running turn's
// connection on the error and no one named in its message.
func TestTurnOwnerIsThePrincipal(t *testing.T) {
	m := New()
	tok := ids.Principal(ids.NewJTI())
	a := stubClient{id: ids.NewClientID(), class: control.IdentityAgent, principal: tok}
	b := stubClient{id: ids.NewClientID(), class: control.IdentityAgent, principal: tok}
	session := heldTurn(t, m, a)
	if err := m.Attach(session, a); err != nil {
		t.Fatalf("attach first socket: %v", err)
	}
	if err := m.Attach(session, b); err != nil {
		t.Fatalf("attach second socket of the same token: %v", err)
	}
	err := m.Dispatch(context.Background(), b, control.SendInput{SessionID: session, Content: engine.SimpleInput("again")})
	var tip *TurnInProgressError
	if !errors.As(err, &tip) {
		t.Fatalf("second SendInput: %v, want TurnInProgressError", err)
	}
	if tip.OriginatorID != a.ID() {
		t.Errorf("TurnInProgressError.OriginatorID %s, want %s", tip.OriginatorID, a.ID())
	}
	if msg := tip.Error(); strings.Contains(msg, string(tok)) || strings.Contains(msg, string(a.ID())) {
		t.Errorf("TurnInProgressError says %q, naming who holds the turn", msg)
	}
	call := ids.NewCallID()
	m.Subscribe(session, call)
	defer m.Unsubscribe(session, call)
	if got := m.engines[session].pendingPerms[call].principal; got != tok {
		t.Errorf("prompt raised in the turn records principal %q, want %q", got, tok)
	}
}

// An agent cannot approve its own prompt from a second connection of the
// same principal, even on a prompt that lets agents answer; another
// principal's agent can.
func TestAgentCannotSelfApproveFromSecondConnection(t *testing.T) {
	m := New()
	tok := ids.Principal(ids.NewJTI())
	raiser := stubClient{id: ids.NewClientID(), class: control.IdentityAgent, principal: tok}
	sibling := stubClient{id: ids.NewClientID(), class: control.IdentityAgent, principal: tok}
	other := stubClient{id: ids.NewClientID(), class: control.IdentityAgent, principal: ids.Principal(ids.NewJTI())}
	session := heldTurn(t, m, raiser)
	call := ids.NewCallID()
	answers := m.Subscribe(session, call)
	defer m.Unsubscribe(session, call)
	m.engines[session].pendingPerms[call].autoApprove = true

	answer := control.AnswerPermission{SessionID: session, CallID: call, Decision: control.DecisionAllow}
	if err := m.Dispatch(context.Background(), sibling, answer); !errors.Is(err, ErrAgentCannotSelfApprove) {
		t.Fatalf("same-principal agent on a second connection: %v, want ErrAgentCannotSelfApprove", err)
	}
	if err := m.Dispatch(context.Background(), other, answer); err != nil {
		t.Fatalf("another principal's agent: %v, want the answer delivered", err)
	}
	select {
	case a := <-answers:
		if a.Source != other.ID() {
			t.Errorf("answer source %s, want %s", a.Source, other.ID())
		}
	case <-time.After(time.Second):
		t.Fatal("other agent's answer never arrived")
	}
}
