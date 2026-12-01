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

// Two sockets dialled with one token are two connections of one
// principal: both attach and see the turn one of them starts, and the
// other's input is refused without naming the token's JTI.
func TestWSTwoSocketsOfOneTokenOnePrincipal(t *testing.T) {
	session := ids.NewSessionID()
	bus := engine.NewBus(session)
	mux := multiplex.New()
	mux.RegisterEngine(engine.NewEngine(session, bus, heldProvider{}, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	secret, _ := auth.GenerateSecret()
	enc := auth.NewEncoder(secret)
	jti := ids.NewJTI()
	tok, err := enc.Encode(auth.Claims{JTI: jti, Sessions: []ids.SessionID{session}, IdentityClass: control.IdentityHuman})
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
}
