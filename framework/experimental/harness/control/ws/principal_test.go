package ws

import (
	"context"
	"net"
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

// heldProvider streams nothing until the turn's context ends.
type heldProvider struct{ fakeProvider }

func (heldProvider) Chat(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent)
	go func() { <-ctx.Done(); close(ch) }()
	return ch, nil
}

// readUntil reads frames until want appears or two seconds pass.
func readUntil(t *testing.T, conn net.Conn, want string) string {
	t.Helper()
	var all []byte
	buf := make([]byte, 4096)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, err := conn.Read(buf)
		all = append(all, buf[:n]...)
		if strings.Contains(string(all), want) {
			break
		}
		if ne, ok := err.(net.Error); err != nil && !(ok && ne.Timeout()) {
			break
		}
	}
	return string(all)
}

// Two sockets dialled with one agent token are two connections of one
// principal: both attach and see the turn one of them starts, the other's
// input is refused without naming the token's JTI, and its answer to a
// prompt raised in that turn is refused as self-approval, which a socket of
// another agent token's is not.
func TestWSTwoSocketsOfOneTokenOnePrincipal(t *testing.T) {
	session := ids.NewSessionID()
	bus := engine.NewBus(session)
	mux := multiplex.New()
	mux.RegisterEngine(engine.NewEngine(session, bus, heldProvider{}, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	secret, _ := auth.GenerateSecret()
	enc := auth.NewEncoder(secret)
	jti := ids.NewJTI()
	tok, err := enc.Encode(auth.Claims{JTI: jti, Sessions: []ids.SessionID{session}, IdentityClass: control.IdentityAgent})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&Handler{Mux: mux, Encoder: enc, Revocations: auth.NewRevocationList()})
	defer func() { srv.Close(); bus.Close() }()
	host := strings.TrimPrefix(srv.URL, "http://")
	first := dialWS(t, host, session, tok)
	defer first.Close()
	second := dialWS(t, host, session, tok)
	defer second.Close()

	for _, conn := range []net.Conn{first, second} {
		if _, err := conn.Write(maskedFrame([]byte(`{"frame":"ping"}`))); err != nil {
			t.Fatalf("write: %v", err)
		}
		if got := readUntil(t, conn, "expected frame=command"); !strings.Contains(got, "expected frame=command") {
			t.Fatalf("socket of the shared token is not attached: %q", got)
		}
	}
	input := control.SendInput{SessionID: session, Content: engine.SimpleInput("hello")}
	sendCommandFrame(t, first, input)
	defer sendCommandFrame(t, first, control.CancelTurn{SessionID: session})
	if got := readUntil(t, second, "TurnStarted"); !strings.Contains(got, "TurnStarted") {
		t.Fatalf("second socket missed the turn the first started: %q", got)
	}
	sendCommandFrame(t, second, input)
	if got := readUntil(t, second, "sending input"); !strings.Contains(got, "another client is sending input") || strings.Contains(got, string(jti)) {
		t.Fatalf("second socket's input: %q, want a turn-in-progress refusal naming no principal", got)
	}

	call := ids.NewCallID()
	mux.Subscribe(session, call)
	defer mux.Unsubscribe(session, call)
	answer := control.AnswerPermission{SessionID: session, CallID: call, Decision: control.DecisionAllow}
	sendCommandFrame(t, second, answer)
	if want := multiplex.ErrAgentCannotSelfApprove.Error(); !strings.Contains(readUntil(t, second, want), want) {
		t.Errorf("second socket of the agent token answered its own turn's prompt without a self-approval refusal")
	}
	otherTok, err := enc.Encode(auth.Claims{JTI: ids.NewJTI(), Sessions: []ids.SessionID{session}, IdentityClass: control.IdentityAgent})
	if err != nil {
		t.Fatal(err)
	}
	other := dialWS(t, host, session, otherTok)
	defer other.Close()
	sendCommandFrame(t, other, answer)
	if want := multiplex.ErrHumanAnswerRequired.Error(); !strings.Contains(readUntil(t, other, want), want) {
		t.Errorf("another agent token's answer was not refused as needing a human")
	}
}
