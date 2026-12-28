package gate_test

import (
	"context"
	"io"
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
	name          string
	h             http.Handler
	admitted      int
	gated, stream func() *http.Request
	do            func(t *testing.T, r *http.Request) (int, http.Header, int)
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
	sess, mux := ids.NewSessionID(), multiplex.New()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	mux.RegisterEngine(engine.NewEngine(sess, bus, idleProvider{}, "idle", engine.NewDispatcher(bus, tool.NewRegistry())))
	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{sess: sess, enc: auth.NewEncoder(secret), rl: auth.NewRevocationList(), seats: control.NewSeatTable()}
	hosts, origins := []string{goodHost}, []string{goodOrigin}
	restSrv := &rest.Server{Mux: mux, Catalog: resources.NewCatalog(), Encoder: f.enc, Revocations: f.rl, AllowedHosts: hosts, AllowedOrigins: origins, Seats: f.seats}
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
	wsSrv := httptest.NewServer(wsH)
	t.Cleanup(wsSrv.Close)
	f.byName = []transport{
		{"rest", restSrv.Handler(), 200,
			func() *http.Request { return httptest.NewRequest("GET", "/v1/sessions", nil) },
			func() *http.Request { return httptest.NewRequest("GET", "/v1/sessions/"+string(sess)+"/events", nil) },
			recorded(restSrv.Handler())},
		{"ws", wsH, http.StatusSwitchingProtocols, wsReq, wsReq, overTheWire(wsSrv)},
		{"mcpserver", mcpH, 200,
			func() *http.Request {
				r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
				r.Header.Set("Content-Type", "application/json")
				return r
			},
			func() *http.Request { return httptest.NewRequest("GET", "/mcp", nil) },
			recorded(mcpH)},
	}
	return f
}

func recorded(h http.Handler) func(*testing.T, *http.Request) (int, http.Header, int) {
	return func(_ *testing.T, r *http.Request) (int, http.Header, int) {
		rec := serve(h, r)
		return rec.Code, rec.Header(), rec.Body.Len()
	}
}

func overTheWire(srv *httptest.Server) func(*testing.T, *http.Request) (int, http.Header, int) {
	return func(t *testing.T, r *http.Request) (int, http.Header, int) {
		t.Helper()
		out, _ := http.NewRequestWithContext(t.Context(), r.Method, srv.URL+r.URL.RequestURI(), r.Body)
		out.Header, out.Host = r.Header.Clone(), r.Host
		resp, err := srv.Client().Do(out)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusSwitchingProtocols {
			return resp.StatusCode, resp.Header, 0
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return resp.StatusCode, resp.Header, len(body)
	}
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

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	ctx, cancel := context.WithTimeout(r.Context(), 50*time.Millisecond)
	defer cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r.WithContext(ctx))
	return rec
}

func noStoreHolds(code int, h http.Header) bool {
	return code == http.StatusSwitchingProtocols || h.Get("Cache-Control") == "no-store"
}

func checkTransportCase(t *testing.T, f *fixture, name string, want int, setup func(*http.Request)) {
	t.Helper()
	for _, tr := range f.byName {
		r := tr.gated()
		r.Host = goodHost
		setup(r)
		exp := want
		if exp == 0 {
			exp = tr.admitted
		}
		if code, hdr, _ := tr.do(t, r); code != exp || !noStoreHolds(code, hdr) {
			t.Errorf("%s via %s: %d cc=%q, want %d no-store", name, tr.name, code, hdr.Get("Cache-Control"), exp)
		}
	}
}

func checkTransportStreamsAndSeats(t *testing.T, f *fixture, tok string) {
	t.Helper()
	for _, tr := range f.byName {
		r := tr.stream()
		r.Host = goodHost
		r.Header.Set("X-Harness-Token", tok)
		if code, hdr, _ := tr.do(t, r); !noStoreHolds(code, hdr) {
			t.Errorf("stream via %s: %d, Cache-Control %q, want no-store", tr.name, code, hdr.Get("Cache-Control"))
		}
	}
	tok, jti := f.token(t)
	for range control.DefaultStreamSeats {
		if _, ok := f.seats.AcquireSeat(string(jti), 0, stream.SeatOverflowRefuse); !ok {
			t.Fatal("could not fill seats")
		}
	}
	for _, tr := range f.byName {
		r := tr.stream()
		r.Host = goodHost
		r.Header.Set("X-Harness-Token", tok)
		if code, hdr, n := tr.do(t, r); code != 429 || hdr.Get("Retry-After") == "" || n == 0 {
			t.Errorf("stream past cap via %s: %d, Retry-After %q", tr.name, code, hdr.Get("Retry-After"))
		}
	}
}

func TestTransportsGateRequestsAlike(t *testing.T) {
	f := newFixture(t)
	tok, _ := f.token(t)
	revoked, revokedJTI := f.token(t)
	f.rl.Revoke(revokedJTI)
	for _, tc := range []struct {
		name  string
		setup func(*http.Request)
		want  int
	}{
		{"X-Harness-Token", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok) }, 0},
		{"Bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }, 0},
		{"query token", func(r *http.Request) { r.URL.RawQuery += "&token=" + tok }, 0},
		{"listed Origin", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok); r.Header.Set("Origin", goodOrigin) }, 0},
		{"no token", func(*http.Request) {}, 401},
		{"revoked token", func(r *http.Request) { r.Header.Set("X-Harness-Token", revoked) }, 401},
		{"Basic auth", func(r *http.Request) { r.Header.Set("Authorization", "Basic "+tok) }, 401},
		{"rebound Host", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok); r.Host = "attacker.example:7777" }, 403},
		{"foreign Origin", func(r *http.Request) {
			r.Header.Set("X-Harness-Token", tok)
			r.Header.Set("Origin", "http://evil.example")
		}, 403},
		{"null Origin", func(r *http.Request) { r.Header.Set("X-Harness-Token", tok); r.Header.Set("Origin", "null") }, 403},
	} {
		checkTransportCase(t, f, tc.name, tc.want, tc.setup)
	}
	checkTransportStreamsAndSeats(t, f, tok)
}

func TestMultiOriginRefusedAcrossTransports(t *testing.T) {
	f := newFixture(t)
	tok, _ := f.token(t)
	for _, tc := range []struct {
		name    string
		origins []string
		want    int
	}{
		{"single allowed origin", []string{goodOrigin}, 0},
		{"empty then foreign origin", []string{"", "https://evil.example"}, 403},
		{"allowed then foreign origin", []string{goodOrigin, "https://evil.example"}, 403},
		{"explicit empty origin", []string{""}, 403},
	} {
		checkTransportCase(t, f, tc.name, tc.want, func(r *http.Request) {
			r.Header.Set("X-Harness-Token", tok)
			r.Header["Origin"] = append([]string(nil), tc.origins...)
		})
	}
}

func TestTransportsCapCommandBodies(t *testing.T) {
	f := newFixture(t)
	tok, _ := f.token(t)
	big := `{"content":[{"type":"text","text":"` + strings.Repeat("a", gate.MaxCommandBytes) + `"}]}`
	for _, tc := range []struct {
		name, path string
		h          http.Handler
	}{{"rest", "/v1/sessions/" + string(f.sess) + "/input", f.byName[0].h}, {"mcpserver", "/mcp", f.byName[2].h}} {
		r := httptest.NewRequest("POST", tc.path, strings.NewReader(big))
		r.Host = goodHost
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Harness-Token", tok)
		if rec := serve(tc.h, r); rec.Code != 413 {
			t.Errorf("%s answered %d for %d-byte body, want 413", tc.name, rec.Code, len(big))
		}
	}
}
