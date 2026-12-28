package web

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
	"github.com/DonaldMurillo/gofastr/core/stream"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/inproc"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/control/multiplex"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/engine"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/ids"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/provider"
	"github.com/DonaldMurillo/gofastr/framework/experimental/harness/tool"
)

type fakeProvider struct{}

func (fakeProvider) Name() string { return "fake" }
func (fakeProvider) Chat(_ context.Context, _ *provider.Request) (<-chan provider.StreamEvent, error) {
	ch := make(chan provider.StreamEvent, 2)
	ch <- provider.StreamEvent{Kind: provider.KindTextDelta, Text: "echo"}
	ch <- provider.StreamEvent{Kind: provider.KindStop, FinishReason: "stop"}
	close(ch)
	return ch, nil
}
func (fakeProvider) Models(_ context.Context) ([]provider.Model, error) { return nil, nil }
func (fakeProvider) TokenCount(_ context.Context, _ string, _ []provider.Message) (int, error) {
	return 0, nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newWiredServer(t *testing.T) *Server {
	t.Helper()
	session := ids.NewSessionID()
	bus := engine.NewBus(session)
	t.Cleanup(bus.Close)
	mux := multiplex.New()
	mux.RegisterEngine(engine.NewEngine(session, bus, fakeProvider{}, "fake", engine.NewDispatcher(bus, tool.NewRegistry())))
	c := inproc.New(ids.NewClientID(), control.IdentityHuman, bus, mux)
	_ = mux.Attach(session, c)
	t.Cleanup(func() { _ = c.Close() })
	s := New(c, session, bus)
	s.hosts, _ = netguard.LoopbackGuards("127.0.0.1:8901")
	return s
}

func startWiredServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := newWiredServer(t)
	url, err := s.Start()
	must(t, err)
	t.Cleanup(func() { _ = s.Stop(context.Background()) })
	return s, url
}

func postInputReq(t *testing.T, body string, hdrs map[string]string) (int, string) {
	t.Helper()
	s := newWiredServer(t)
	req := httptest.NewRequest(http.MethodPost, "/input", strings.NewReader(body))
	req.Host = "127.0.0.1:8901"
	for k, v := range hdrs {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.handleInput(rec, req)
	return rec.Code, rec.Body.String()
}

func TestWebServerSpeaksSSE(t *testing.T) {
	s, url := startWiredServer(t)
	sub := s.bus.Subscribe(t.Context())
	resp, err := http.Post(url+"/input", "application/json", strings.NewReader(`{"text":"hello"}`))
	must(t, err)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	for deadline := time.After(3 * time.Second); ; {
		select {
		case env := <-sub:
			if env.Kind == "TextDelta" {
				return
			}
		case <-deadline:
			t.Fatal("did not see TextDelta after POST /input")
		}
	}
}

func TestWebHealth(t *testing.T) {
	_, url := startWiredServer(t)
	resp, err := http.Get(url + "/health")
	must(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d", resp.StatusCode)
	}
}

func TestStopEndsOpenEventStream(t *testing.T) {
	srv, url := startWiredServer(t)
	resp, err := http.Get(url + "/events")
	must(t, err)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /events = %d", resp.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_ = srv.Stop(ctx)

	ended := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, resp.Body); close(ended) }()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("the /events stream stayed open after Stop returned")
	}
}

type publishOnFlush struct {
	http.ResponseWriter
	once    sync.Once
	publish func()
}

func (p *publishOnFlush) Flush() {
	p.ResponseWriter.(http.Flusher).Flush()
	p.once.Do(p.publish)
}
func (p *publishOnFlush) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func TestEventsSeesAnEventPublishedAsTheStreamOpens(t *testing.T) {
	s := newWiredServer(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.handleSSE(&publishOnFlush{ResponseWriter: w, publish: func() { _, _ = s.bus.Publish(control.TextDelta{Text: "first"}, "") }}, r)
	}))
	defer ts.Close()
	s.hosts, _ = netguard.LoopbackGuards(strings.TrimPrefix(ts.URL, "http://"))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	must(t, err)
	defer resp.Body.Close()
	for sc := bufio.NewScanner(resp.Body); sc.Scan(); {
		if strings.Contains(sc.Text(), "first") {
			return
		}
	}
	t.Fatal("event published on stream open never reached browser")
}

func TestEventsRefusesPastTheSeatCap(t *testing.T) {
	s := newWiredServer(t)
	s.seats = control.NewSeatTable()
	for range control.DefaultStreamSeats {
		if _, ok := s.seats.AcquireSeat("", 0, stream.SeatOverflowRefuse); !ok {
			t.Fatal("could not fill seat table")
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/events", nil)
	req.Host = "127.0.0.1:8901"
	rec := httptest.NewRecorder()
	s.handleSSE(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("/events past seat cap = %d (Retry-After %q), want 429", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestInputRefusesABodyPastTheCap(t *testing.T) {
	if code, _ := postInputReq(t, `{"text":"`+strings.Repeat("a", int(maxWebSendBody))+`"}`, nil); code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized POST /input = %d, want 413", code)
	}
}

func TestInputRefusesANullOrigin(t *testing.T) {
	if code, _ := postInputReq(t, `{"text":"hi"}`, map[string]string{"Origin": "null"}); code != http.StatusForbidden {
		t.Fatalf("Origin: null = %d, want 403", code)
	}
}

func TestInputRejectsCrossOrigin(t *testing.T) {
	if code, _ := postInputReq(t, `{"text":"pwn"}`, map[string]string{"Origin": "https://evil.example", "Content-Type": "text/plain"}); code != http.StatusForbidden {
		t.Errorf("SECURITY: cross-origin POST accepted: %d", code)
	}
	for name, hdrs := range map[string]map[string]string{"same-origin": {"Origin": "http://127.0.0.1:8901"}, "no-origin": nil} {
		if code, body := postInputReq(t, `{"text":"hello"}`, hdrs); code != http.StatusAccepted {
			t.Errorf("%s POST /input = %d, want 202: %.200s", name, code, body)
		}
	}
}

func TestEventsPinsLoopbackHost(t *testing.T) {
	s := newWiredServer(t)
	probe := func(host string) int {
		ctx, cancel := context.WithCancel(context.Background())
		req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
		req.Host = host
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() { s.handleSSE(rec, req); close(done) }()
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("handleSSE(host=%s) hung", host)
		}
		return rec.Code
	}
	for _, host := range []string{"rebind.example", "rebind.example:8901", "127.0.0.2:8901", "127.0.0.1:9999"} {
		if code := probe(host); code != http.StatusForbidden {
			t.Errorf("SECURITY: /events served unbound Host %s: %d", host, code)
		}
	}
	for _, host := range []string{"127.0.0.1:8901", "localhost:8901", "[::1]:8901"} {
		if code := probe(host); code != http.StatusOK {
			t.Errorf("loopback Host %s = %d, want 200", host, code)
		}
	}
}

func assertStrictInputRejects(t *testing.T, payload, label string) {
	t.Helper()
	if code, body := postInputReq(t, `{"text":"hello"}`, nil); code != http.StatusAccepted {
		t.Fatalf("happy path failed (%d): %.200s", code, body)
	}
	if code, _ := postInputReq(t, payload, nil); code != http.StatusBadRequest {
		t.Errorf("SECURITY: [web-strict-keys] %s accepted: %d, want 400", label, code)
	}
}

func TestWebInputRejectsDuplicateKeys(t *testing.T) {
	assertStrictInputRejects(t, `{"text":"first","text":"second"}`, "duplicate top-level key")
}

func TestWebInputRejectsCaseFoldedKeys(t *testing.T) {
	assertStrictInputRejects(t, `{"TEXT":"hello"}`, "case-folded top-level key")
}
