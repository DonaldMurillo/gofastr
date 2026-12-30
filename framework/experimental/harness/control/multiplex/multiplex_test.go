package multiplex

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

type chatProvider func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error)

func (f chatProvider) Name() string { return "fake" }
func (f chatProvider) Chat(ctx context.Context, r *provider.Request) (<-chan provider.StreamEvent, error) {
	return f(ctx, r)
}
func (chatProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (chatProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

func okStream(text string) <-chan provider.StreamEvent {
	ch := make(chan provider.StreamEvent, 2)
	ch <- provider.StreamEvent{Kind: provider.KindTextDelta, Text: text}
	ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
	close(ch)
	return ch
}

func okProv() provider.Provider {
	return chatProvider(func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error) {
		return okStream("ok"), nil
	})
}

type stubClient struct {
	id        ids.ClientID
	class     control.IdentityClass
	principal ids.Principal
}

func newStub(class control.IdentityClass, principal ids.Principal) stubClient {
	return stubClient{id: ids.NewClientID(), class: class, principal: principal}
}
func (s stubClient) ID() ids.ClientID { return s.id }
func (s stubClient) Principal() ids.Principal {
	if s.principal != "" {
		return s.principal
	}
	return ids.Principal(s.id)
}
func (s stubClient) IdentityClass() control.IdentityClass { return s.class }
func (stubClient) Subscribe(context.Context) <-chan control.EventEnvelope {
	ch := make(chan control.EventEnvelope)
	close(ch)
	return ch
}
func (stubClient) Send(context.Context, control.Command) error { return nil }
func (stubClient) Close() error                                { return nil }

func registerWith(t *testing.T, m *Mux, p provider.Provider) *engine.Engine {
	t.Helper()
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	e := engine.NewEngine(sess, bus, p, "m", engine.NewDispatcher(bus, tool.NewRegistry()))
	m.RegisterEngine(e)
	return e
}

func heldTurn(t *testing.T, m *Mux, owner control.Client) ids.SessionID {
	t.Helper()
	release := make(chan struct{})
	e := registerWith(t, m, chatProvider(func(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
		ch := make(chan provider.StreamEvent, 1)
		go func() {
			defer close(ch)
			select {
			case <-release:
				ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
			case <-ctx.Done():
			}
		}()
		return ch, nil
	}))
	t.Cleanup(func() {
		close(release)
		for deadline := time.Now().Add(2 * time.Second); m.engines[e.Session].turnBusy.Load() && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		}
	})
	if err := m.Dispatch(context.Background(), owner, control.SendInput{SessionID: e.Session, Content: engine.SimpleInput("go")}); err != nil {
		t.Fatalf("owner SendInput: %v", err)
	}
	return e.Session
}

func turnEnd(t *testing.T, sub <-chan control.EventEnvelope) string {
	t.Helper()
	for deadline := time.After(3 * time.Second); ; {
		select {
		case env := <-sub:
			if env.Kind != "TurnEnded" {
				continue
			}
			ev, err := control.DecodeEvent(env)
			if err != nil {
				t.Fatal(err)
			}
			return ev.(control.TurnEnded).Reason
		case <-deadline:
			t.Fatal("no TurnEnded")
			return ""
		}
	}
}

func assertApproved(t *testing.T, m *Mux, human control.Client, sess ids.SessionID, callID ids.CallID, ch <-chan engine.PermissionAnswer) {
	t.Helper()
	if err := m.Dispatch(context.Background(), human, control.AnswerPermission{SessionID: sess, CallID: callID, Decision: control.DecisionAllow}); err != nil {
		t.Fatalf("human answer: %v", err)
	}
	select {
	case ans := <-ch:
		if !ans.Allow {
			t.Errorf("Allow=%v, want true", ans.Allow)
		}
	case <-time.After(time.Second):
		t.Fatal("approval never arrived")
	}
}

func assertClosedCh(t *testing.T, ch <-chan engine.PermissionAnswer) {
	t.Helper()
	select {
	case _, ok := <-ch:
		if ok {
			t.Fatal("colliding Subscribe delivered an answer")
		}
	default:
		t.Fatal("colliding Subscribe did not fail closed")
	}
}

func TestAttachDetach(t *testing.T) {
	m := New()
	e, c := registerWith(t, m, okProv()), newStub(control.IdentityHuman, "")
	if err := m.Attach(e.Session, c); err != nil || !m.HasHumanAttached(e.Session) {
		t.Fatalf("Attach/HasHumanAttached failed: %v", err)
	}
	m.Detach(e.Session, c.ID())
	if m.HasHumanAttached(e.Session) {
		t.Error("client not detached")
	}
}

func TestSendInputRejectsMidTurn(t *testing.T) {
	m := New()
	c1, c2 := newStub(control.IdentityHuman, ""), newStub(control.IdentityHuman, "")
	sess := heldTurn(t, m, c1)
	err := m.Dispatch(context.Background(), c2, control.SendInput{SessionID: sess, Content: engine.SimpleInput("second")})
	if tip, ok := errors.AsType[*TurnInProgressError](err); !ok || tip.OriginatorID != c1.ID() {
		t.Fatalf("err = %v, want TurnInProgressError(%s)", err, c1.ID())
	}
}

func TestAnswerPermissionAgentCannotSelfApprove(t *testing.T) {
	m := New()
	e, agent, callID := registerWith(t, m, okProv()), newStub(control.IdentityAgent, ""), ids.NewCallID()
	m.engines[e.Session].pendingPerms[callID] = &pendingPermission{principal: agent.Principal(), answerCh: make(chan engine.PermissionAnswer, 1)}
	if err := m.Dispatch(context.Background(), agent, control.AnswerPermission{SessionID: e.Session, CallID: callID, Decision: control.DecisionAllow}); !errors.Is(err, ErrAgentCannotSelfApprove) {
		t.Fatalf("err = %v, want ErrAgentCannotSelfApprove", err)
	}
}

func TestAnswerPermissionHumanAllowed(t *testing.T) {
	m := New()
	e, human, callID, ch := registerWith(t, m, okProv()), newStub(control.IdentityHuman, ""), ids.NewCallID(), make(chan engine.PermissionAnswer, 1)
	m.engines[e.Session].pendingPerms[callID] = &pendingPermission{principal: ids.Principal(ids.NewJTI()), answerCh: ch}
	if err := m.Dispatch(context.Background(), human, control.AnswerPermission{SessionID: e.Session, CallID: callID, Decision: control.DecisionAllow, Scope: control.ScopeArgvGlob}); err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	select {
	case ans := <-ch:
		if !ans.Allow || ans.Scope != control.ScopeArgvGlob {
			t.Fatalf("got %+v", ans)
		}
	case <-time.After(time.Second):
		t.Fatal("answer not delivered")
	}
}

func TestOtherAgentNeedsHumanToAnswer(t *testing.T) {
	m := New()
	e, other, callID := registerWith(t, m, okProv()), newStub(control.IdentityAgent, ""), ids.NewCallID()
	m.engines[e.Session].pendingPerms[callID] = &pendingPermission{principal: ids.Principal(ids.NewJTI()), answerCh: make(chan engine.PermissionAnswer, 1)}
	if err := m.Dispatch(context.Background(), other, control.AnswerPermission{SessionID: e.Session, CallID: callID, Decision: control.DecisionAllow}); !errors.Is(err, ErrHumanAnswerRequired) {
		t.Fatalf("err = %v, want ErrHumanAnswerRequired", err)
	}
}

func TestDuplicateCallIDCannotHijackApproval(t *testing.T) {
	m, human := New(), newStub(control.IdentityHuman, "")
	sess := heldTurn(t, m, human)
	t.Run("duplicate unsubscribes first", func(t *testing.T) {
		callID := ids.NewCallID()
		firstCh, unsubFirst := m.Subscribe(sess, callID)
		defer unsubFirst()
		secondCh, unsubSecond := m.Subscribe(sess, callID)
		assertClosedCh(t, secondCh)
		unsubSecond()
		assertApproved(t, m, human, sess, callID, firstCh)
	})
	t.Run("owner unsubscribes first", func(t *testing.T) {
		callID := ids.NewCallID()
		_, unsubFirst := m.Subscribe(sess, callID)
		dupCh, unsubDup := m.Subscribe(sess, callID)
		assertClosedCh(t, dupCh)
		unsubFirst()
		if err := m.Dispatch(context.Background(), human, control.AnswerPermission{SessionID: sess, CallID: callID, Decision: control.DecisionAllow}); !errors.Is(err, ErrNoPendingPermission) {
			t.Fatalf("after owner unsub: %v, want ErrNoPendingPermission", err)
		}
		reusedCh, unsubReused := m.Subscribe(sess, callID)
		defer unsubReused()
		unsubDup()
		assertApproved(t, m, human, sess, callID, reusedCh)
	})
}

func sendWhenIdle(t *testing.T, ctx context.Context, m *Mux, c control.Client, sess ids.SessionID, text string) {
	t.Helper()
	var err error
	for range 50 {
		if err = m.Dispatch(ctx, c, control.SendInput{SessionID: sess, Content: engine.SimpleInput(text)}); err == nil {
			return
		}
		if _, busy := errors.AsType[*TurnInProgressError](err); !busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("send %q: %v", text, err)
}

func cancelOneTurn(t *testing.T, failChat bool) {
	m := New()
	var calls atomic.Int32
	e := registerWith(t, m, chatProvider(func(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
		if calls.Add(1) != 1 {
			return okStream("ok"), nil
		}
		if failChat {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ch := make(chan provider.StreamEvent)
		go func() { <-ctx.Done(); close(ch) }()
		return ch, nil
	}))
	c, ctx := newStub(control.IdentityHuman, ""), t.Context()
	sub := e.Bus.Subscribe(ctx)
	sendWhenIdle(t, ctx, m, c, e.Session, "first")
	time.Sleep(50 * time.Millisecond)
	if err := m.Dispatch(ctx, c, control.CancelTurn{SessionID: e.Session}); err != nil {
		t.Fatal(err)
	}
	if r := turnEnd(t, sub); r != "cancelled" {
		t.Fatalf("cancelled turn ended %q", r)
	}
	sendWhenIdle(t, ctx, m, c, e.Session, "second")
	if r := turnEnd(t, sub); r != "complete" {
		t.Fatalf("turn after cancel ended %q", r)
	}
	_ = m.Dispatch(ctx, c, control.CancelTurn{SessionID: e.Session})
	sendWhenIdle(t, ctx, m, c, e.Session, "third")
	if r := turnEnd(t, sub); r != "complete" {
		t.Fatalf("turn after idle cancel ended %q", r)
	}
}

func TestCancelEndsOnlyThatTurn(t *testing.T) {
	t.Run("mid-stream", func(t *testing.T) { cancelOneTurn(t, false) })
	t.Run("while connecting", func(t *testing.T) { cancelOneTurn(t, true) })
}

func TestTurnOwnerIsThePrincipal(t *testing.T) {
	m, tok := New(), ids.Principal(ids.NewJTI())
	a, b := newStub(control.IdentityAgent, tok), newStub(control.IdentityAgent, tok)
	sess := heldTurn(t, m, a)
	if err := m.Attach(sess, a); err != nil {
		t.Fatal(err)
	}
	if err := m.Attach(sess, b); err != nil {
		t.Fatal(err)
	}
	err := m.Dispatch(context.Background(), b, control.SendInput{SessionID: sess, Content: engine.SimpleInput("again")})
	tip, ok := errors.AsType[*TurnInProgressError](err)
	if !ok || tip.OriginatorID != a.ID() || strings.Contains(tip.Error(), string(tok)) || strings.Contains(tip.Error(), string(a.ID())) {
		t.Fatalf("second SendInput = %v, want clean TurnInProgressError(%s)", err, a.ID())
	}
	call := ids.NewCallID()
	_, unsub := m.Subscribe(sess, call)
	defer unsub()
	if got := m.engines[sess].pendingPerms[call].principal; got != tok {
		t.Errorf("prompt principal %q, want %q", got, tok)
	}
}

func TestAgentCannotSelfApproveFromSecondConnection(t *testing.T) {
	m, tok := New(), ids.Principal(ids.NewJTI())
	raiser, sibling, other := newStub(control.IdentityAgent, tok), newStub(control.IdentityAgent, tok), newStub(control.IdentityAgent, ids.Principal(ids.NewJTI()))
	sess, call := heldTurn(t, m, raiser), ids.NewCallID()
	answers, unsub := m.Subscribe(sess, call)
	defer unsub()
	m.engines[sess].pendingPerms[call].autoApprove = true
	ans := control.AnswerPermission{SessionID: sess, CallID: call, Decision: control.DecisionAllow}
	if err := m.Dispatch(context.Background(), sibling, ans); !errors.Is(err, ErrAgentCannotSelfApprove) {
		t.Fatalf("sibling = %v, want ErrAgentCannotSelfApprove", err)
	}
	if err := m.Dispatch(context.Background(), other, ans); err != nil {
		t.Fatalf("other = %v", err)
	}
	select {
	case a := <-answers:
		if a.Source != other.ID() {
			t.Errorf("source %s, want %s", a.Source, other.ID())
		}
	case <-time.After(time.Second):
		t.Fatal("other agent answer never arrived")
	}
}

func TestTurnOutlivesDispatchContext(t *testing.T) {
	m, c := New(), newStub(control.IdentityHuman, "")
	e := registerWith(t, m, chatProvider(func(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
		ch := make(chan provider.StreamEvent)
		go func() { <-ctx.Done(); close(ch) }()
		return ch, nil
	}))
	ctx, cancel := context.WithCancel(context.Background())
	if err := m.Dispatch(ctx, c, control.SendInput{SessionID: e.Session, Content: engine.SimpleInput("hi")}); err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(200 * time.Millisecond)
	if _, busy := errors.AsType[*TurnInProgressError](m.Dispatch(context.Background(), c, control.SendInput{SessionID: e.Session, Content: engine.SimpleInput("again")})); !busy {
		t.Fatal("turn ended with dispatch ctx")
	}
	_ = m.Dispatch(context.Background(), c, control.CancelTurn{SessionID: e.Session})
}

func TestSlotFreeWhenTurnEndedArrives(t *testing.T) {
	m, c := New(), newStub(control.IdentityHuman, "")
	e := registerWith(t, m, okProv())
	sub := e.Bus.Subscribe(t.Context())
	for i := range 1000 {
		if err := m.Dispatch(t.Context(), c, control.SendInput{SessionID: e.Session, Content: engine.SimpleInput("go")}); err != nil {
			t.Fatalf("send %d right after TurnEnded: %v", i, err)
		}
		turnEnd(t, sub)
	}
}

func TestUnknownSessionsAndCommandsAreRefusedByName(t *testing.T) {
	m, human, agent := New(), newStub(control.IdentityHuman, ""), newStub(control.IdentityAgent, "")
	e, ghost, ctx := registerWith(t, m, okProv()), ids.NewSessionID(), context.Background()
	if m.EngineFor(e.Session) != e || m.EngineFor(ghost) != nil {
		t.Errorf("EngineFor = %p and %p, want the registered engine and nil", m.EngineFor(e.Session), m.EngineFor(ghost))
	}
	if err := m.Attach(ghost, human); !errors.Is(err, ErrUnknownSession) || m.HasHumanAttached(ghost) {
		t.Errorf("Attach to an unknown session = %v", err)
	}
	if err := m.Attach(e.Session, agent); err != nil || m.HasHumanAttached(e.Session) {
		t.Errorf("an attached agent counted as a human (Attach = %v)", err)
	}
	if err := m.Attach(e.Session, agent); err == nil || err.Error() != "multiplex: client already attached" {
		t.Errorf("second Attach of one client = %v", err)
	}
	if err := m.Dispatch(ctx, human, control.SetModel{SessionID: e.Session}); !errors.Is(err, ErrUnhandledCommand) {
		t.Errorf("Dispatch(SetModel) = %v, want ErrUnhandledCommand", err)
	}
	if err := m.Dispatch(ctx, human, control.CancelTurn{SessionID: ghost}); !errors.Is(err, ErrUnknownSession) {
		t.Errorf("Dispatch to an unknown session = %v, want ErrUnknownSession", err)
	}
	if err := m.Dispatch(ctx, human, control.CancelTurn{SessionID: e.Session}); err != nil {
		t.Errorf("CancelTurn with no turn running = %v, want nil", err)
	}
	ch, unsub := m.Subscribe(ghost, ids.NewCallID())
	assertClosedCh(t, ch)
	unsub()

	callID, full := ids.NewCallID(), make(chan engine.PermissionAnswer)
	m.engines[e.Session].pendingPerms[callID] = &pendingPermission{principal: "someone-else", answerCh: full}
	answer := control.AnswerPermission{SessionID: e.Session, CallID: callID, Decision: control.DecisionAllow}
	if err := m.Dispatch(ctx, human, answer); !errors.Is(err, ErrAnswerChannelFull) {
		t.Errorf("answer nobody is waiting to read = %v, want ErrAnswerChannelFull", err)
	}
	m.UnregisterEngine(e.Session)
	if err := m.Dispatch(ctx, human, answer); !errors.Is(err, ErrUnknownSession) || m.EngineFor(e.Session) != nil {
		t.Errorf("Dispatch after UnregisterEngine = %v, want ErrUnknownSession", err)
	}
}
