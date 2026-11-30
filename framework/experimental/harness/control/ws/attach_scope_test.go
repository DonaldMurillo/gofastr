package ws

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

// Every session-naming command a frame carries is checked against the
// token's sessions, AttachSession and DetachSession included.
func TestWSAttachOutsideTokenScopeRefused(t *testing.T) {
	sessionA, sessionB := ids.NewSessionID(), ids.NewSessionID()
	bus := engine.NewBus(sessionA)
	t.Cleanup(bus.Close)
	mux := multiplex.New()
	mux.RegisterEngine(engine.NewEngine(sessionA, bus, fakeProvider{}, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	enc := auth.NewEncoder(secret)
	tok, err := enc.Encode(auth.Claims{
		Sessions:      []ids.SessionID{sessionA},
		IdentityClass: control.IdentityHuman,
		ExpiresAt:     time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(&Handler{Mux: mux, Encoder: enc, Revocations: auth.NewRevocationList()})
	t.Cleanup(srv.Close)
	for _, cmd := range []control.Command{control.AttachSession{SessionID: sessionB}, control.DetachSession{SessionID: sessionB}} {
		conn := dialWS(t, strings.TrimPrefix(srv.URL, "http://"), sessionA, tok)
		sendCommandFrame(t, conn, cmd)
		if got := readRefusalFrame(t, conn); !strings.Contains(got, "not scoped for session") {
			t.Errorf("%s naming an unscoped session was not refused by the scope check: %q", cmd.CommandKind(), got)
		}
		_ = conn.Close()
	}
}
