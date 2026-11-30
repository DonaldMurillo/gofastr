package gate_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/stream"

	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/mcpserver"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/rest"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/ws"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

type idleProvider struct{}

func (idleProvider) Name() string { return "idle" }
func (idleProvider) Chat(context.Context, *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent)
	close(ch)
	return ch, nil
}
func (idleProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (idleProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

const (
	goodHost   = "127.0.0.1:7777"
	goodOrigin = "http://127.0.0.1:7777"
)

type transport struct {
	name string
	h    http.Handler
	// gated is a request on a token-gated route; stream opens a long-lived stream.
	gated, stream func() *http.Request
}

type fixture struct {
	sess   ids.SessionID
	enc    *auth.Encoder
	rl     *auth.RevocationList
	seats  *control.SeatTable
	byName []transport
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	mux := multiplex.New()
	mux.RegisterEngine(engine.NewEngine(sess, bus, idleProvider{}, "idle", engine.NewDispatcher(bus, tool.NewRegistry())))
	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{sess: sess, enc: auth.NewEncoder(secret), rl: auth.NewRevocationList(), seats: control.NewSeatTable()}
	hosts, origins := []string{goodHost}, []string{goodOrigin}
	restSrv := &rest.Server{Mux: mux, Catalog: resources.NewCatalog(), Encoder: f.enc, Revocations: f.rl,
		AllowedHosts: hosts, AllowedOrigins: origins, Seats: f.seats}
	wsH := &ws.Handler{Mux: mux, Encoder: f.enc, Revocations: f.rl, AllowedHosts: hosts, AllowedOrigins: origins, Seats: f.seats}
	mcpH := mcpserver.NewHTTPHandler(mcpserver.New(mux, resources.NewCatalog()), f.enc, f.rl)
	mcpH.AllowedHosts, mcpH.AllowedOrigins, mcpH.Seats = hosts, origins, f.seats
	wsReq := func() *http.Request {
		r := httptest.NewRequest("GET", "/v1/ws?session="+string(sess), nil)
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
		return r
	}
	f.byName = []transport{
		{"rest", restSrv.Handler(),
			func() *http.Request { return httptest.NewRequest("GET", "/v1/sessions", nil) },
			func() *http.Request { return httptest.NewRequest("GET", "/v1/sessions/"+string(sess)+"/events", nil) }},
		{"ws", wsH, wsReq, wsReq},
		{"mcpserver", mcpH,
			func() *http.Request {
				r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
				r.Header.Set("Content-Type", "application/json")
				return r
			},
			func() *http.Request { return httptest.NewRequest("GET", "/mcp", nil) }},
	}
	return f
}

func (f *fixture) token(t *testing.T) (string, ids.JTI) {
	t.Helper()
	jti := ids.NewJTI()
	tok, err := f.enc.Encode(auth.Claims{JTI: jti, IdentityClass: control.IdentityHuman})
	if err != nil {
		t.Fatal(err)
	}
	return tok, jti
}

// serve runs r with a deadline, so a stream that was admitted ends.
func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r.WithContext(ctx))
	return rec
}

func outcome(code int) string {
	switch code {
	case http.StatusForbidden:
		return "403"
	case http.StatusUnauthorized:
		return "401"
	case http.StatusTooManyRequests:
		return "429"
	}
	return "admitted"
}

// One table of requests runs through rest, ws and the MCP HTTP handler, and
// every transport must give the same answer through the shared gate.
func TestTransportsGateRequestsAlike(t *testing.T) {
	f := newFixture(t)
	tok, jti := f.token(t)
	revoked, revokedJTI := f.token(t)
	f.rl.Revoke(revokedJTI)
	for _, tc := range []struct {
		name  string
		setup func(r *http.Request)
		want  string
	}{
		{"X-Harness-Token", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok) }, "admitted"},
		{"Bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }, "admitted"},
		{"query token", func(r *http.Request) { r.URL.RawQuery += "&token=" + tok }, "admitted"},
		{"listed Origin", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok); r.Header.Set("Origin", goodOrigin) }, "admitted"},
		{"no token", func(*http.Request) {}, "401"},
		{"revoked token", func(r *http.Request) { r.Header.Set("X-Harness-Token", revoked) }, "401"},
		{"Basic auth", func(r *http.Request) { r.Header.Set("Authorization", "Basic "+tok) }, "401"},
		{"rebound Host", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok); r.Host = "attacker.example:7777" }, "403"},
		{"foreign Origin", func(r *http.Request) {
			r.Header.Set("X-Harness-Token", tok)
			r.Header.Set("Origin", "http://evil.example")
		}, "403"},
		{"null Origin", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok); r.Header.Set("Origin", "null") }, "403"},
	} {
		for _, tr := range f.byName {
			r := tr.gated()
			r.Host = goodHost
			tc.setup(r)
			rec := serve(tr.h, r)
			if got := outcome(rec.Code); got != tc.want {
				t.Errorf("%s via %s: %s (%d), want %s", tc.name, tr.name, got, rec.Code, tc.want)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("%s via %s: Cache-Control %q, want no-store", tc.name, tr.name, cc)
			}
		}
	}

	for _, tr := range f.byName {
		r := tr.stream()
		r.Host = goodHost
		r.Header.Set("X-Harness-Token", tok)
		if rec := serve(tr.h, r); rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("stream via %s: %d, Cache-Control %q, want no-store", tr.name, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}
	for range control.DefaultStreamSeats {
		if _, ok := f.seats.AcquireSeat(string(jti), 0, stream.SeatOverflowRefuse); !ok {
			t.Fatal("could not fill the seats")
		}
	}
	for _, tr := range f.byName {
		r := tr.stream()
		r.Host = goodHost
		r.Header.Set("X-Harness-Token", tok)
		rec := serve(tr.h, r)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || rec.Body.Len() == 0 {
			t.Errorf("stream past the seat cap via %s: %d, Retry-After %q", tr.name, rec.Code, rec.Header().Get("Retry-After"))
		}
	}
}

// A command body past MaxCommandBytes is refused by every transport that reads one over HTTP.
func TestTransportsCapCommandBodies(t *testing.T) {
	f := newFixture(t)
	tok, _ := f.token(t)
	big := `{"content":[{"type":"text","text":"` + strings.Repeat("a", gate.MaxCommandBytes) + `"}]}`
	for _, tc := range []struct {
		name string
		h    http.Handler
		path string
	}{
		{"rest", f.byName[0].h, "/v1/sessions/" + string(f.sess) + "/input"},
		{"mcpserver", f.byName[2].h, "/mcp"},
	} {
		r := httptest.NewRequest("POST", tc.path, strings.NewReader(big))
		r.Host = goodHost
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Harness-Token", tok)
		rec := serve(tc.h, r)
		if rec.Code != http.StatusBadRequest && rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s accepted a %d-byte command body: %d", tc.name, len(big), rec.Code)
		}
	}
}
