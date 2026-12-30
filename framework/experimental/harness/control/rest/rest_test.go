package rest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/auth"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/gate"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/resources"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/session"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool/builtins"
)

const restInput = `{"content":[{"type":"text","text":"hi"}]}`

type chatProvider func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error)

func (f chatProvider) Name() string { return "fake" }
func (f chatProvider) Chat(ctx context.Context, r *provider.Request) (<-chan provider.StreamEvent, error) {
	return f(ctx, r)
}
func (chatProvider) Models(context.Context) ([]provider.Model, error) { return nil, nil }
func (chatProvider) TokenCount(context.Context, string, []provider.Message) (int, error) {
	return 0, nil
}

func instantProvider() provider.Provider {
	return chatProvider(func(context.Context, *provider.Request) (<-chan provider.StreamEvent, error) {
		ch := make(chan provider.StreamEvent, 2)
		ch <- provider.StreamEvent{Kind: provider.KindTextDelta, Text: "rest-hello"}
		ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
		close(ch)
		return ch, nil
	})
}

func heldProvider() provider.Provider {
	return chatProvider(func(ctx context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
		ch := make(chan provider.StreamEvent)
		go func() { <-ctx.Done(); close(ch) }()
		return ch, nil
	})
}

type fakePastStore struct {
	session.Store
	rows []session.PastSession
}

func (s fakePastStore) ListPastSessions(_ context.Context, limit int, only []ids.SessionID) ([]session.PastSession, error) {
	var out []session.PastSession
	for _, row := range s.rows {
		if len(only) == 0 || slices.Contains(only, row.SessionID) {
			out = append(out, row)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

type streamBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *streamBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *streamBuf) snapshot() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func waitUntil(deadline time.Duration, cond func() bool) bool {
	for end := time.Now().Add(deadline); time.Now().Before(end); time.Sleep(25 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

func newServer(t *testing.T) *Server {
	t.Helper()
	secret, err := auth.GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	return &Server{Mux: multiplex.New(), Catalog: resources.NewCatalog(), Encoder: auth.NewEncoder(secret), Revocations: auth.NewRevocationList(), Features: []string{"rest"}}
}

func addEngine(t *testing.T, s *Server, prov provider.Provider) (ids.SessionID, *engine.Engine) {
	t.Helper()
	sess := ids.NewSessionID()
	bus := engine.NewBus(sess)
	t.Cleanup(bus.Close)
	eng := engine.NewEngine(sess, bus, prov, "fake", engine.NewDispatcher(bus, tool.NewRegistry()))
	s.Mux.RegisterEngine(eng)
	return sess, eng
}

func mintToken(t *testing.T, s *Server, c auth.Claims) (string, ids.JTI) {
	t.Helper()
	if c.JTI == "" {
		c.JTI = ids.NewJTI()
	}
	tok, err := s.Encoder.Encode(c)
	if err != nil {
		t.Fatal(err)
	}
	return tok, c.JTI
}

func newWiredTestServer(t *testing.T) (*Server, ids.SessionID, *engine.Engine, string) {
	t.Helper()
	s := newServer(t)
	sess, eng := addEngine(t, s, instantProvider())
	tok, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: control.IdentityHuman})
	return s, sess, eng, tok
}

func doReq(s *Server, method, path, tok, body string) *httptest.ResponseRecorder {
	return doReqHostOrigin(s, method, path, "", "", tok, body)
}

func doReqHostOrigin(s *Server, method, path, host, origin, tok, body string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if host != "" {
		req.Host = host
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if tok != "" {
		req.Header.Set("X-Harness-Token", tok)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func openEvents(t *testing.T, url, tok, lastID string) (*http.Response, *streamBuf) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	req.Header.Set("X-Harness-Token", tok)
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("open SSE: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	buf := &streamBuf{}
	if resp.StatusCode == http.StatusOK {
		go func() { _, _ = io.Copy(buf, resp.Body) }()
	}
	return resp, buf
}

func postInputAndWait(t *testing.T, s *Server, eng *engine.Engine, sess ids.SessionID, tok, body string) int {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	events := eng.Bus.Subscribe(ctx)
	rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/input", tok, body)
	if rec.Code != 202 {
		return rec.Code
	}
	for deadline := time.After(2 * time.Second); ; {
		select {
		case ev := <-events:
			if ev.Kind == "TurnEnded" {
				return rec.Code
			}
		case <-deadline:
			return rec.Code
		}
	}
}

func waitOriginator(t *testing.T, events <-chan control.EventEnvelope) ids.ClientID {
	t.Helper()
	var who ids.ClientID
	for deadline := time.After(2 * time.Second); ; {
		select {
		case env := <-events:
			ev, err := control.DecodeEvent(env)
			if err != nil {
				t.Fatal(err)
			}
			if s, ok := ev.(control.TurnStarted); ok {
				who = s.Originator
			} else if _, ended := ev.(control.TurnEnded); ended {
				return who
			}
		case <-deadline:
			t.Fatal("turn never ended")
		}
	}
}

func TestHandshakeNoAuth(t *testing.T) {
	rec := doReq(newServer(t), "GET", "/v1/handshake", "", "")
	var hs map[string]any
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &hs) != nil || hs["protocol_version"] == "" {
		t.Fatalf("handshake = %d %s", rec.Code, rec.Body)
	}
}
func TestHealthNoAuth(t *testing.T) {
	if rec := doReq(newServer(t), "GET", "/v1/health", "", ""); rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
}
func TestSessionsRequiresToken(t *testing.T) {
	if rec := doReq(newServer(t), "GET", "/v1/sessions", "", ""); rec.Code != 401 {
		t.Errorf("status = %d, want 401", rec.Code)
	}
}
func TestSessionsWithToken(t *testing.T) {
	s := newServer(t)
	tok, _ := mintToken(t, s, auth.Claims{})
	if rec := doReq(s, "GET", "/v1/sessions", tok, ""); rec.Code != 200 {
		t.Errorf("status = %d body=%s", rec.Code, rec.Body)
	}
}
func TestInvalidHostRejected(t *testing.T) {
	s := newServer(t)
	s.AllowedHosts = []string{"127.0.0.1:8421"}
	if rec := doReqHostOrigin(s, "GET", "/v1/handshake", "evil.com", "", "", ""); rec.Code != 403 {
		t.Errorf("status = %d, want 403", rec.Code)
	}
}
func TestInvalidOriginRejected(t *testing.T) {
	s := newServer(t)
	s.AllowedOrigins = []string{"http://localhost:8421"}
	if rec := doReqHostOrigin(s, "GET", "/v1/handshake", "", "http://attacker.com", "", ""); rec.Code != 403 {
		t.Errorf("status = %d, want 403", rec.Code)
	}
}
func TestSlashCommandsCatalog(t *testing.T) {
	s := newServer(t)
	tok, _ := mintToken(t, s, auth.Claims{})
	if rec := doReq(s, "GET", "/v1/slash-commands", tok, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), "help") {
		t.Fatalf("slash-commands = %d %q", rec.Code, rec.Body)
	}
}

func TestSessionsPastEndpoint(t *testing.T) {
	s := newServer(t)
	s.SessionStore = fakePastStore{rows: []session.PastSession{{SessionID: "sess_01HISTORICAL1", FirstSeenAt: time.Now().Add(-2 * time.Hour), LastSeenAt: time.Now().Add(-time.Hour), EventCount: 42, FirstMessage: "old prompt here"}}}
	tok, _ := mintToken(t, s, auth.Claims{})
	rec := doReq(s, "GET", "/v1/sessions?past=true", tok, "")
	var got []session.PastSession
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got) != 1 || got[0].SessionID != "sess_01HISTORICAL1" {
		t.Fatalf("past = %d %s", rec.Code, rec.Body)
	}
}

func TestSessionTasksEndpoint(t *testing.T) {
	s, sess := newServer(t), ids.NewSessionID()
	defer builtins.ResetTasks(sess)
	raw, _ := json.Marshal(map[string]any{"tasks": []builtins.TaskItem{
		{Content: "audit imports", Status: "completed"},
		{Content: "fix race in bus", Status: "in_progress", ActiveForm: "Fixing race"},
		{Content: "write changelog", Status: "pending"},
	}})
	if _, err := (builtins.TaskList{}).Run(tool.WithSession(context.Background(), sess), tool.ToolCall{Name: "TaskList", Input: raw}, nil); err != nil {
		t.Fatal(err)
	}
	tok, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}})
	rec := doReq(s, "GET", "/v1/sessions/"+string(sess)+"/tasks", tok, "")
	var body struct{ Tasks []builtins.TaskItem }
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &body) != nil || len(body.Tasks) != 3 || body.Tasks[1].Status != "in_progress" || body.Tasks[1].ActiveForm != "Fixing race" {
		t.Fatalf("tasks = %d %s", rec.Code, rec.Body)
	}
}

func TestSessionTasksEndpointRequiresToken(t *testing.T) {
	if rec := doReq(newServer(t), "GET", "/v1/sessions/"+string(ids.NewSessionID())+"/tasks", "", ""); rec.Code != 401 {
		t.Errorf("status = %d, want 401", rec.Code)
	}
}

func TestRestOriginDeniedWhenUnconfigured(t *testing.T) {
	s := newServer(t)
	if rec := doReqHostOrigin(s, "GET", "/v1/handshake", "", "http://evil.example", "", ""); rec.Code != 403 {
		t.Fatalf("browser Origin with no allowlist: %d, want 403", rec.Code)
	}
	if rec := doReq(s, "GET", "/v1/handshake", "", ""); rec.Code != 200 {
		t.Fatalf("originless request: %d, want 200", rec.Code)
	}
}

func TestRestRefusesOversizeBody(t *testing.T) {
	s, sess, _, tok := newWiredTestServer(t)
	body := `{"content":[{"type":"text","text":"` + strings.Repeat("a", gate.MaxCommandBytes) + `"}]}`
	if rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/input", tok, body); rec.Code != 413 || !strings.Contains(rec.Body.String(), "BodyTooLarge") {
		t.Fatalf("oversize = %d %q, want 413 BodyTooLarge", rec.Code, rec.Body)
	}
	badReq, badRec := httptest.NewRequest("POST", "/v1/sessions/"+string(sess)+"/input", iotest.ErrReader(errors.New("broken"))), httptest.NewRecorder()
	badReq.Header.Set("X-Harness-Token", tok)
	s.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != 400 || !strings.Contains(badRec.Body.String(), "InvalidBody") {
		t.Fatalf("read err = %d %q, want 400 InvalidBody", badRec.Code, badRec.Body)
	}
}

func TestRestUnencodableBodyIs500(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSON(rec, 200, math.NaN())
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "InternalError") {
		t.Fatalf("status = %d body = %q", rec.Code, rec.Body)
	}
}

func TestRestProfilesFromCatalog(t *testing.T) {
	s, _, _, tok := newWiredTestServer(t)
	if rec := doReq(s, "GET", "/v1/profiles", tok, ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"framework"`) {
		t.Fatalf("profiles = %d %q", rec.Code, rec.Body)
	}
}

type publishOnFlush struct {
	header  http.Header
	body    streamBuf
	once    sync.Once
	publish func()
}

func (w *publishOnFlush) Header() http.Header         { return w.header }
func (w *publishOnFlush) Write(p []byte) (int, error) { return w.body.Write(p) }
func (w *publishOnFlush) WriteHeader(int)             {}
func (w *publishOnFlush) Flush()                      { w.once.Do(w.publish) }

func TestSSESubscribedBeforeHeaders(t *testing.T) {
	s, sess, eng, tok := newWiredTestServer(t)
	w := &publishOnFlush{header: http.Header{}, publish: func() { _, _ = eng.Bus.Publish(control.TurnStarted{Turn: 1}, "") }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/v1/sessions/"+string(sess)+"/events", nil).WithContext(ctx)
	req.Header.Set("X-Harness-Token", tok)
	done := make(chan struct{})
	go func() { s.Handler().ServeHTTP(w, req); close(done) }()
	ok := waitUntil(2*time.Second, func() bool { return strings.Contains(w.body.snapshot(), "event: TurnStarted") })
	cancel()
	<-done
	if !ok {
		t.Fatalf("event published on flush missed: %q", w.body.snapshot())
	}
}

func TestSSEReplaysAfterLastEventID(t *testing.T) {
	s, sess, eng, tok := newWiredTestServer(t)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	for _, txt := range []string{"one", "two", "three"} {
		_, _ = eng.Bus.Publish(control.TextDelta{Text: txt}, "")
	}
	_, buf := openEvents(t, srv.URL+"/v1/sessions/"+string(sess)+"/events", tok, "1")
	ok := waitUntil(2*time.Second, func() bool { return strings.Contains(buf.snapshot(), "id: 3\n") })
	if got := buf.snapshot(); !ok || !strings.Contains(got, "id: 2\n") || strings.Contains(got, "id: 1\n") || strings.Contains(got, `"one"`) || strings.Index(got, "id: 2\n") > strings.Index(got, "id: 3\n") {
		t.Fatalf("unexpected replay: %q", got)
	}
}

func TestSSERefusesBadLastEventID(t *testing.T) {
	s, sess, _, tok := newWiredTestServer(t)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	if resp, _ := openEvents(t, srv.URL+"/v1/sessions/"+string(sess)+"/events", tok, "abc"); resp.StatusCode != 400 {
		t.Fatalf("got %d, want 400", resp.StatusCode)
	}
}

func TestSSEGapCarriesNoID(t *testing.T) {
	s, sess, eng, tok := newWiredTestServer(t)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	for range 1100 {
		_, _ = eng.Bus.Publish(control.TextDelta{Text: "x"}, "")
	}
	_, buf := openEvents(t, srv.URL+"/v1/sessions/"+string(sess)+"/events", tok, "0")
	if !waitUntil(3*time.Second, func() bool { return strings.Contains(buf.snapshot(), "id: 1100\n") }) {
		t.Fatalf("replay stalled: %d bytes", len(buf.snapshot()))
	}
	if got := buf.snapshot(); !strings.Contains(got, "event: StreamGap") || strings.Contains(got, "id: 0\n") {
		t.Fatalf("bad StreamGap framing in %d bytes", len(got))
	}
}

func TestSSEIdleStreamEndsOnRevocation(t *testing.T) {
	s, sess, _, _ := newWiredTestServer(t)
	tok, jti := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: control.IdentityHuman})
	s.recheck = 20 * time.Millisecond
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/sessions/"+string(sess)+"/events", nil)
	req.Header.Set("X-Harness-Token", tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	s.Revocations.Revoke(jti)
	_, _ = io.Copy(io.Discard, resp.Body)
	if ctx.Err() != nil {
		t.Fatal("idle event stream outlived its revoked token")
	}
}

func TestRESTTokenScopeEnforced(t *testing.T) {
	sessA, sessB := ids.NewSessionID(), ids.NewSessionID()
	for _, tc := range []struct {
		name, method, path, body string
		cmds                     []string
	}{
		{"cross-session permission", "POST", "/v1/sessions/" + string(sessB) + "/permission", `{"decision":"allow"}`, nil},
		{"cross-session input", "POST", "/v1/sessions/" + string(sessB) + "/input", `{"content":[]}`, nil},
		{"cross-session events", "GET", "/v1/sessions/" + string(sessB) + "/events", "", nil},
		{"forbidden command kind", "POST", "/v1/sessions/" + string(sessA) + "/permission", `{"decision":"allow"}`, []string{"SendInput"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newServer(t)
			tok, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sessA}, Commands: tc.cmds})
			if rec := doReq(s, tc.method, tc.path, tok, tc.body); rec.Code != 403 {
				t.Fatalf("status = %d, want 403; body=%s", rec.Code, rec.Body)
			}
		})
	}
}

func assertStrictRestInput(t *testing.T, label, badBody string) {
	t.Helper()
	hs, hsess, heng, htok := newWiredTestServer(t)
	if code := postInputAndWait(t, hs, heng, hsess, htok, `{"content":[{"type":"text","text":"rest-hello"}]}`); code != 202 {
		t.Fatalf("happy path = %d, want 202", code)
	}
	s, sess, eng, tok := newWiredTestServer(t)
	if code := postInputAndWait(t, s, eng, sess, tok, badBody); code != 400 {
		t.Errorf("SECURITY: %s accepted: %d, want 400", label, code)
	}
}
func TestRestInputRejectsDuplicateKeys(t *testing.T) {
	assertStrictRestInput(t, "duplicate top-level key", `{"content":[{"type":"text","text":"first"}],"content":[{"type":"text","text":"second"}]}`)
}
func TestRestInputRejectsCaseFoldedKeys(t *testing.T) {
	assertStrictRestInput(t, "case-folded key", `{"CONTENT":[{"type":"text","text":"rest-hello"}]}`)
}

func TestRestSSEStreamStopsOnRevocation(t *testing.T) {
	s, sess, eng, tokLive := newWiredTestServer(t)
	tokSSE, jtiSSE := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: control.IdentityHuman})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	_, stream := openEvents(t, srv.URL+"/v1/sessions/"+string(sess)+"/events", tokSSE, "")
	if code := postInputAndWait(t, s, eng, sess, tokLive, `{"content":[{"type":"text","text":"control"}]}`); code != 202 {
		t.Fatalf("control turn = %d", code)
	}
	if !waitUntil(2*time.Second, func() bool { return strings.Contains(stream.snapshot(), "event: TurnStarted") }) {
		t.Fatalf("stream missed control turn: %s", stream.snapshot())
	}
	s.Revocations.Revoke(jtiSSE)
	if rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/input", tokSSE, restInput); rec.Code != 401 {
		t.Fatalf("revoked fresh POST = %d, want 401", rec.Code)
	}
	if code := postInputAndWait(t, s, eng, sess, tokLive, `{"content":[{"type":"text","text":"after-revoke"}]}`); code != 202 {
		t.Fatalf("second turn = %d", code)
	}
	waitUntil(2*time.Second, func() bool { return strings.Count(stream.snapshot(), "event: TurnStarted") >= 2 })
	if got := strings.Count(stream.snapshot(), "event: TurnStarted"); got >= 2 {
		t.Errorf("SECURITY: SSE stream delivered %d turns after revocation", got)
	}
}

func TestRestGateCoversEveryRouteAndStatus(t *testing.T) {
	s, sess, eng, tok := newWiredTestServer(t)
	s.AllowedHosts, s.AllowedOrigins = []string{"127.0.0.1:7777"}, []string{"http://127.0.0.1:7777"}
	if rec := doReqHostOrigin(s, "GET", "/v1/handshake", "127.0.0.1:7777", "", "", ""); rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("happy handshake = %d %q", rec.Code, rec.Header().Get("Cache-Control"))
	}
	for _, tc := range []struct {
		name, path, host, origin string
		want                     int
	}{
		{"rebound Host", "/v1/does-not-exist", "attacker.example:7777", "", 403},
		{"foreign Origin", "/v1/does-not-exist", "127.0.0.1:7777", "https://evil.example", 403},
		{"unauth unknown", "/v1/does-not-exist", "127.0.0.1:7777", "", 401},
		{"dot-segment bad Host", "/v1/sessions/x/../../v1/handshake", "attacker.example:7777", "", 403},
	} {
		if rec := doReqHostOrigin(s, "GET", tc.path, tc.host, tc.origin, "", ""); rec.Code != tc.want || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: status=%d cc=%q, want %d no-store", tc.name, rec.Code, rec.Header().Get("Cache-Control"), tc.want)
		}
	}
	sub := eng.Bus.Subscribe(t.Context())
	postRec := doReqHostOrigin(s, "POST", "/v1/sessions/"+string(sess)+"/input", "127.0.0.1:7777", "", tok, restInput)
	for ev := range sub {
		if ev.Kind == "TurnEnded" {
			break
		}
	}
	if postRec.Code != 202 || postRec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("POST 202: status=%d cc=%q", postRec.Code, postRec.Header().Get("Cache-Control"))
	}
}

func TestRestAnswerUsesTokenClass(t *testing.T) {
	for _, tc := range []struct {
		class control.IdentityClass
		want  int
	}{{control.IdentityAgent, 409}, {control.IdentityHuman, 202}} {
		t.Run(tc.class.String(), func(t *testing.T) {
			s, sess, _, _ := newWiredTestServer(t)
			tok, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: tc.class})
			call := ids.NewCallID()
			answers, unsub := s.Mux.Subscribe(sess, call)
			defer unsub()
			if rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/permission", tok, `{"callId":"`+string(call)+`","decision":"allow"}`); rec.Code != tc.want {
				t.Fatalf("%s: status %d, want %d (%s)", tc.class, rec.Code, tc.want, rec.Body)
			}
			select {
			case a := <-answers:
				if tc.class != control.IdentityHuman {
					t.Fatalf("%s answer reached prompt: %+v", tc.class, a)
				}
			default:
				if tc.class == control.IdentityHuman {
					t.Fatal("human answer never reached prompt")
				}
			}
		})
	}
}

func TestRestConnectionPerRequest(t *testing.T) {
	s, sess, eng, tok := newWiredTestServer(t)
	orig := func() ids.ClientID {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		events := eng.Bus.Subscribe(ctx)
		if rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/input", tok, restInput); rec.Code != 202 {
			t.Fatalf("input = %d %s", rec.Code, rec.Body)
		}
		return waitOriginator(t, events)
	}
	if a1, a2 := orig(), orig(); !ids.ValidClient(a1) || !ids.ValidClient(a2) || a1 == a2 {
		t.Errorf("expected distinct valid ClientIDs, got %q and %q", a1, a2)
	}
}

func TestRestHeldTurnRefusesSecondInputOfToken(t *testing.T) {
	s := newServer(t)
	held, _ := addEngine(t, s, heldProvider())
	tok, jti := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{held}, IdentityClass: control.IdentityHuman})
	if rec := doReq(s, "POST", "/v1/sessions/"+string(held)+"/input", tok, restInput); rec.Code != 202 {
		t.Fatalf("held input = %d %s", rec.Code, rec.Body)
	}
	t.Cleanup(func() { doReq(s, "POST", "/v1/sessions/"+string(held)+"/cancel", tok, `{}`) })
	if rec := doReq(s, "POST", "/v1/sessions/"+string(held)+"/input", tok, restInput); rec.Code != 409 || !strings.Contains(rec.Body.String(), "TurnInProgress") || strings.Contains(rec.Body.String(), string(jti)) {
		t.Fatalf("second input = %d %s", rec.Code, rec.Body)
	}
}

func TestRestAgentTokenCannotApproveItsOwnPrompt(t *testing.T) {
	s := newServer(t)
	sess, _ := addEngine(t, s, heldProvider())
	agent, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: control.IdentityAgent})
	if rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/input", agent, restInput); rec.Code != 202 {
		t.Fatalf("agent input = %d %s", rec.Code, rec.Body)
	}
	t.Cleanup(func() { doReq(s, "POST", "/v1/sessions/"+string(sess)+"/cancel", agent, `{}`) })
	call := ids.NewCallID()
	_, unsub := s.Mux.Subscribe(sess, call)
	t.Cleanup(unsub)
	ans := `{"callId":"` + string(call) + `","decision":"allow"}`
	if rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/permission", agent, ans); !strings.Contains(rec.Body.String(), multiplex.ErrAgentCannotSelfApprove.Error()) {
		t.Errorf("self-approval = %d %s", rec.Code, rec.Body)
	}
	other, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}, IdentityClass: control.IdentityAgent})
	if rec := doReq(s, "POST", "/v1/sessions/"+string(sess)+"/permission", other, ans); !strings.Contains(rec.Body.String(), multiplex.ErrHumanAnswerRequired.Error()) {
		t.Errorf("other agent = %d %s", rec.Code, rec.Body)
	}
}

func TestRestJSONRedNoStore(t *testing.T) {
	s := newServer(t)
	tok, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{ids.NewSessionID()}})
	if rec := doReq(s, "GET", "/v1/sessions", tok, ""); rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Type"), "application/json") || !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("SECURITY: GET /v1/sessions %d ct=%q cc=%q", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"))
	}
}

func dialSSEHead(t *testing.T, host string, sess ids.SessionID, tok string) (net.Conn, *bufio.Reader, bool) {
	t.Helper()
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	fmt.Fprintf(conn, "GET /v1/sessions/%s/events HTTP/1.1\r\nHost: %s\r\nX-Harness-Token: %s\r\n\r\n", sess, host, tok)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	br := bufio.NewReader(conn)
	var head bytes.Buffer
	for !bytes.Contains(head.Bytes(), []byte("\r\n\r\n")) {
		chunk := make([]byte, 1024)
		n, rerr := br.Read(chunk)
		head.Write(chunk[:n])
		if rerr != nil {
			break
		}
	}
	h := head.String()
	return conn, br, strings.HasPrefix(h, "HTTP/1.1 200") && strings.Contains(h, "text/event-stream")
}

func connStillOpen(conn net.Conn, br *bufio.Reader) bool {
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	n, err := br.Read(make([]byte, 512))
	if n > 0 || err == nil {
		return true
	}
	nerr, ok := errors.AsType[net.Error](err)
	return ok && nerr.Timeout()
}

func TestSSEStreamsRedCappedPerToken(t *testing.T) {
	s, sess, _, tok := newWiredTestServer(t)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "http://")
	const seats, dials = 16, 17
	conns, readers, admitted := make([]net.Conn, dials), make([]*bufio.Reader, dials), make([]bool, dials)
	for i := range dials {
		conns[i], readers[i], admitted[i] = dialSSEHead(t, host, sess, tok)
	}
	if !admitted[0] {
		t.Fatal("first same-token SSE stream was not admitted")
	}
	time.Sleep(250 * time.Millisecond)
	live := 0
	for i := range conns {
		if admitted[i] && connStillOpen(conns[i], readers[i]) {
			live++
		}
	}
	if live > seats {
		t.Errorf("SECURITY: one token holds %d concurrent SSE streams (bound %d)", live, seats)
	}
}

func TestPastSessionScopeBeforeCap(t *testing.T) {
	s, old := newServer(t), ids.NewSessionID()
	rows := make([]session.PastSession, 60, 61)
	for i := range 60 {
		rows[i] = session.PastSession{SessionID: ids.NewSessionID()}
	}
	s.SessionStore = fakePastStore{rows: append(rows, session.PastSession{SessionID: old, FirstMessage: "mine"})}
	tok, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{old}})
	rec := doReq(s, "GET", "/v1/sessions?past=true", tok, "")
	var got []session.PastSession
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || len(got) != 1 || got[0].SessionID != old {
		t.Fatalf("past scoped = %d %s (%v)", rec.Code, rec.Body, err)
	}
}

func TestSessionsWithoutClaimsIs403(t *testing.T) {
	rec := httptest.NewRecorder()
	newServer(t).handleSessions(rec, httptest.NewRequest("GET", "/v1/sessions", nil))
	if rec.Code != 403 {
		t.Errorf("handleSessions without claims = %d, want 403", rec.Code)
	}
}

func TestSessionListHonoursTokenScope(t *testing.T) {
	s := newServer(t)
	sessA, engA := addEngine(t, s, instantProvider())
	sessB, engB := addEngine(t, s, instantProvider())
	s.Catalog.RegisterEngine(engA)
	s.Catalog.RegisterEngine(engB)
	s.SessionStore = fakePastStore{rows: []session.PastSession{{SessionID: sessA, FirstMessage: "mine"}, {SessionID: sessB, FirstMessage: "someone else's prompt"}}}
	tok, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sessA}})
	for _, path := range []string{"/v1/sessions", "/v1/sessions?past=true"} {
		rec := doReq(s, "GET", path, tok, "")
		var rows []struct {
			Live ids.SessionID `json:"session"`
			Past ids.SessionID `json:"sessionId"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &rows) != nil || len(rows) != 1 || rows[0].Live+rows[0].Past != sessA {
			t.Errorf("SECURITY: GET %s with token bound to %s returned %d %s", path, sessA, rec.Code, rec.Body)
		}
	}
}

type failingPastStore struct{ session.Store }

func (failingPastStore) ListPastSessions(context.Context, int, []ids.SessionID) ([]session.PastSession, error) {
	return nil, errors.New("dsn=secret unreachable")
}

type plainWriter struct{ rec *httptest.ResponseRecorder }

func (w plainWriter) Header() http.Header         { return w.rec.Header() }
func (w plainWriter) Write(p []byte) (int, error) { return w.rec.Write(p) }
func (w plainWriter) WriteHeader(code int)        { w.rec.WriteHeader(code) }

func TestRoutesAnswerByMethodTokenAndPath(t *testing.T) {
	s, sess, eng, tok := newWiredTestServer(t)
	s.Catalog.RegisterEngine(eng)
	s.SessionStore = failingPastStore{}
	ghost := string(ids.NewSessionID())
	unscoped, _ := mintToken(t, s, auth.Claims{})
	elsewhere, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{ids.NewSessionID()}})
	cancelOnly, _ := mintToken(t, s, auth.Claims{Sessions: []ids.SessionID{sess}, Commands: []string{"CancelTurn"}})
	item := "/v1/sessions/" + string(sess)
	for _, tc := range []struct {
		method, path, tok, body string
		code                    int
		want                    string
	}{
		{"POST", "/v1/sessions", tok, "", 405, "MethodNotAllowed"},
		{"GET", "/v1/sessions?past=true", tok, "", 500, `"message":"store operation failed"`},
		{"GET", "/v1/sessions/", tok, "", 400, "InvalidPath"},
		{"GET", "/v1/sessions/not-a-session", tok, "", 400, "InvalidSessionID"},
		{"GET", item, elsewhere, "", 403, "token not bound to session"},
		{"GET", item, tok, "", 200, `"session":"` + string(sess) + `"`},
		{"GET", "/v1/sessions/" + ghost, unscoped, "", 404, "UnknownSession"},
		{"GET", "/v1/sessions/" + ghost + "/events", unscoped, "", 404, "UnknownSession"},
		{"GET", item + "/nope", tok, "", 404, "GET " + item + "/nope"},
		{"DELETE", item, tok, "", 404, "UnknownRoute"},
		{"POST", item + "/input", cancelOnly, `{}`, 403, "token not permitted for command SendInput"},
		{"POST", item + "/model", tok, `{"bogus":1}`, 400, "InvalidBody"},
		{"POST", item + "/cancel", cancelOnly, "", 202, ""},
		{"GET", "/v1/tools", unscoped, "", 200, "null"},
		{"GET", "/v1/skills", unscoped, "", 200, "null"},
		{"GET", "/v1/providers", unscoped, "", 200, "[]"},
	} {
		rec := doReq(s, tc.method, tc.path, tc.tok, tc.body)
		if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) || strings.Contains(rec.Body.String(), "dsn=secret") {
			t.Errorf("%s %s = %d %q, want %d containing %q", tc.method, tc.path, rec.Code, rec.Body, tc.code, tc.want)
		}
	}
}

func TestEventStreamRefusalsAndThePostClientStub(t *testing.T) {
	s, sess, _, tok := newWiredTestServer(t)
	events := "/v1/sessions/" + string(sess) + "/events"
	req := httptest.NewRequest("GET", events, nil)
	req.Header.Set("X-Harness-Token", tok)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(plainWriter{rec}, req)
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "NoFlusher") {
		t.Errorf("stream to a writer that cannot flush = %d %q", rec.Code, rec.Body)
	}

	claims, err := s.Encoder.Decode(tok)
	if err != nil {
		t.Fatal(err)
	}
	s.Seats = control.NewSeatTable()
	for {
		if _, ok := s.Seats.AcquireSeat(string(claims.JTI), 0, stream.SeatOverflowRefuse); !ok {
			break
		}
	}
	full := doReq(s, "GET", events, tok, "")
	if full.Code != 429 || !strings.Contains(full.Body.String(), "TooManyStreams") || full.Header().Get("Retry-After") != "1" {
		t.Errorf("stream past the seat cap = %d %q Retry-After %q", full.Code, full.Body, full.Header().Get("Retry-After"))
	}

	c := &restClient{id: "c1", principal: "p1", class: control.IdentityAgent}
	_, open := <-c.Subscribe(context.Background())
	if open || c.Send(context.Background(), control.CancelTurn{}) != nil || c.Close() != nil || c.ID() != "c1" || c.Principal() != "p1" || c.IdentityClass() != control.IdentityAgent {
		t.Errorf("the POST client is not an identity-only stub: %+v, subscribed open=%v", c, open)
	}
}
