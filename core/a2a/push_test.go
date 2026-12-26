package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

type pushRecord struct {
	method, contentType, token, authorization, path string
	body                                            []byte
}

type pushRecorder struct {
	mu   sync.Mutex
	reqs []pushRecord
	srv  *httptest.Server
}

func newPushRecorder(t *testing.T, handler http.HandlerFunc) *pushRecorder {
	t.Helper()
	rec := &pushRecorder{}
	mux := http.NewServeMux()
	mux.HandleFunc("/hook", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, pushRecord{
			method: r.Method, contentType: r.Header.Get("Content-Type"),
			token: r.Header.Get(PushNotificationTokenHeader), authorization: r.Header.Get("Authorization"),
			body: body, path: r.URL.Path,
		})
		rec.mu.Unlock()
		if handler != nil {
			handler(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	rec.srv = httptest.NewServer(mux)
	t.Cleanup(rec.srv.Close)
	return rec
}

func (p *pushRecorder) count() int { p.mu.Lock(); defer p.mu.Unlock(); return len(p.reqs) }
func (p *pushRecorder) wait(t *testing.T, n int) []pushRecord {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		p.mu.Lock()
		reqs := append([]pushRecord(nil), p.reqs...)
		p.mu.Unlock()
		if len(reqs) >= n {
			return reqs
		}
		if time.Now().After(deadline) {
			t.Fatalf("push receiver saw %d/%d requests", len(reqs), n)
		}
	}
}

func pushConfigParams(rawURL, token string) map[string]any {
	return map[string]any{
		"message": map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "hi"}}, "metadata": map[string]any{"skill": "echo"}},
		"configuration": map[string]any{"taskPushNotificationConfig": map[string]any{
			"url": rawURL, "token": token, "authentication": map[string]any{"scheme": "Bearer", "credentials": "sekrit"},
		}},
	}
}

type blockingTransport struct {
	inFlight atomic.Int64
	release  chan struct{}
}

func (b *blockingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	b.inFlight.Add(1)
	defer b.inFlight.Add(-1)
	select {
	case <-b.release:
		return nil, fmt.Errorf("released")
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
func (l *lockedBuffer) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

func TestPushDeliveryHeadersAndBody(t *testing.T) {
	rec := newPushRecorder(t, nil)
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Working(TextPart("working")); err != nil {
			return err
		}
		return tc.Complete(TextPart("done"))
	})
	status, e, raw := h.call("alice", MethodSendMessage, pushConfigParams(rec.srv.URL+"/hook", "tok-1"))
	if status != 200 || e.Error != nil {
		t.Fatalf("send=%d %+v %s", status, e.Error, raw)
	}
	var resp struct {
		Result SendMessageResponse `json:"result"`
	}
	_ = json.Unmarshal(raw, &resp)
	first := rec.wait(t, 2)[0]
	var sr StreamResponse
	if first.method != http.MethodPost || first.contentType != "application/json" || first.token != "tok-1" ||
		first.authorization != "Bearer sekrit" || json.Unmarshal(first.body, &sr) != nil ||
		sr.StatusUpdate == nil || sr.StatusUpdate.TaskID != resp.Result.Task.ID {
		t.Fatalf("unexpected delivery: %+v sr=%+v", first, sr)
	}
}

func TestPushLoopbackRefusedWithoutAllowPrivate(t *testing.T) {
	rec := newPushRecorder(t, nil)
	h := newHarness(t, nil)
	task := h.send("alice")
	for _, u := range []string{rec.srv.URL + "/hook", "http://localhost:9999/hook"} {
		if _, e, _ := h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "url": u}); e.Error == nil || e.Error.Code != CodeInvalidParams {
			t.Fatalf("%s: err=%+v", u, e.Error)
		}
	}
	if rec.count() != 0 {
		t.Fatalf("refused config delivered %d times", rec.count())
	}
}

func TestPushRedirectNotFollowed(t *testing.T) {
	target := newPushRecorder(t, nil)
	source := newPushRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.srv.URL+"/hook", http.StatusFound)
	})
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	if _, e, raw := h.call("alice", MethodSendMessage, pushConfigParams(source.srv.URL+"/hook", "tok-1")); e.Error != nil {
		t.Fatalf("send: %s", raw)
	}
	source.wait(t, 1)
	time.Sleep(100 * time.Millisecond)
	if target.count() != 0 {
		t.Fatalf("redirect followed: %d", target.count())
	}
}

func TestPushFailureNotRetried(t *testing.T) {
	rec := newPushRecorder(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	if _, e, raw := h.call("alice", MethodSendMessage, pushConfigParams(rec.srv.URL+"/hook", "tok-1")); e.Error != nil {
		t.Fatalf("send: %s", raw)
	}
	rec.wait(t, 1)
	time.Sleep(150 * time.Millisecond)
	if rec.count() != 1 {
		t.Fatalf("count=%d want 1", rec.count())
	}
}

func TestPushDisabled32003(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Push.Disable = true })
	task := h.send("alice")
	if _, e, _ := h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "url": "https://hooks.example.test/cb"}); e.Error == nil || e.Error.Code != CodePushNotificationNotSupported {
		t.Fatalf("create err=%+v", e.Error)
	}
	if _, e, _ := h.call("alice", MethodSendMessage, pushConfigParams("https://hooks.example.test/cb", "t")); e.Error == nil || e.Error.Code != CodePushNotificationNotSupported {
		t.Fatalf("inline err=%+v", e.Error)
	}
}

func TestPushConfigMissingTaskAndConfig(t *testing.T) {
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate = true })
	if _, e, _ := h.call("alice", MethodGetTaskPushNotificationConfig, map[string]any{"taskId": "ghost", "id": "c1"}); e.Error == nil || e.Error.Code != CodeTaskNotFound {
		t.Fatalf("missing task=%+v", e.Error)
	}
	task := h.send("alice")
	if _, e, _ := h.call("alice", MethodGetTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "id": "ghost"}); e.Error == nil || e.Error.Code != CodeInvalidParams || e.Error.Message != "push config not found" {
		t.Fatalf("missing config=%+v", e.Error)
	}
	if _, e, _ := h.call("alice", MethodDeleteTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "id": "ghost"}); e.Error == nil || e.Error.Code != CodeInvalidParams {
		t.Fatalf("delete missing=%+v", e.Error)
	}
}

func TestPushRefusalHidesInternalTarget(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	inline := func(u string) map[string]any {
		return map[string]any{
			"message":       map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "hi"}}, "metadata": map[string]any{"skill": "echo"}},
			"configuration": map[string]any{"taskPushNotificationConfig": map[string]any{"url": u}},
		}
	}
	for _, surf := range []struct {
		name, method string
		params       func(string) map[string]any
	}{
		{"create push config", MethodCreateTaskPushNotificationConfig, func(u string) map[string]any { return map[string]any{"taskId": task.ID, "url": u} }},
		{"send inline config", MethodSendMessage, inline},
		{"stream inline config", MethodSendStreamingMessage, inline},
	} {
		for _, tc := range []struct{ name, rawURL, leak string }{
			{"rfc1918", "https://10.0.0.5/hook", "10.0.0.5"},
			{"metadata", "https://169.254.169.254/latest", "169.254.169.254"},
			{"loopback", "https://127.0.0.1/hook", "127.0.0.1"},
			{"internal name", "https://db.corp.internal/hook", "db.corp.internal"},
		} {
			t.Run(surf.name+"/"+tc.name, func(t *testing.T) {
				if _, e, raw := h.call("alice", surf.method, surf.params(tc.rawURL)); e.Error == nil || e.Error.Code != CodeInvalidParams || strings.Contains(e.Error.Message, tc.leak) {
					t.Fatalf("SECURITY: [ssrf-oracle] %s", raw)
				}
			})
		}
	}
	if _, e, raw := h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "url": "ftp://public.example/hook"}); e.Error == nil || e.Error.Code != CodeInvalidParams || !strings.Contains(e.Error.Message, "scheme") {
		t.Fatalf("scheme control=%s", raw)
	}
}

func trySignal(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func waitPushSignal(t *testing.T, ch <-chan struct{}, who string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s push timed out", who)
	}
}

func TestPushClientDropsCookieJar(t *testing.T) {
	jar, _ := cookiejar.New(nil)
	var mu sync.Mutex
	var bobCookies []string
	var bobToken string
	aliceDone, bobDone := make(chan struct{}, 1), make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/alice":
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "alice-secret-cookie", Path: "/"})
			trySignal(aliceDone)
		case "/bob":
			mu.Lock()
			for _, c := range r.Cookies() {
				bobCookies = append(bobCookies, c.Name+"="+c.Value)
			}
			bobToken = r.Header.Get(PushNotificationTokenHeader)
			mu.Unlock()
			trySignal(bobDone)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	supplied := &http.Client{Jar: jar}
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate, c.Push.Client = true, supplied })
	if _, e, raw := h.call("alice", MethodSendMessage, pushConfigParams(srv.URL+"/alice", "tok-alice")); e.Error != nil {
		t.Fatal(string(raw))
	}
	waitPushSignal(t, aliceDone, "alice")
	if _, e, raw := h.call("bob", MethodSendMessage, pushConfigParams(srv.URL+"/bob", "tok-bob")); e.Error != nil {
		t.Fatal(string(raw))
	}
	waitPushSignal(t, bobDone, "bob")
	mu.Lock()
	defer mu.Unlock()
	if len(bobCookies) > 0 || bobToken != "tok-bob" || supplied.Jar != jar {
		t.Fatalf("SECURITY: [push-cookie-leak] cookies=%v token=%q", bobCookies, bobToken)
	}
}

type reqCtxStore struct {
	Store
	mu            sync.Mutex
	onReq, detach map[string]int
}

func (s *reqCtxStore) note(ctx context.Context, m string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Value(http.ServerContextKey) != nil {
		s.onReq[m]++
	} else {
		s.detach[m]++
	}
}
func (s *reqCtxStore) reset() {
	s.mu.Lock()
	s.onReq, s.detach = map[string]int{}, map[string]int{}
	s.mu.Unlock()
}
func (s *reqCtxStore) counts(m string) (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.onReq[m], s.detach[m]
}
func (s *reqCtxStore) GetTask(ctx context.Context, o, id string) (*TaskRecord, error) {
	s.note(ctx, "GetTask")
	return s.Store.GetTask(ctx, o, id)
}
func (s *reqCtxStore) UpdateTask(ctx context.Context, r *TaskRecord) error {
	s.note(ctx, "UpdateTask")
	return s.Store.UpdateTask(ctx, r)
}
func (s *reqCtxStore) CreatePushConfig(ctx context.Context, r *PushConfigRecord) error {
	s.note(ctx, "CreatePushConfig")
	return s.Store.CreatePushConfig(ctx, r)
}
func (s *reqCtxStore) GetPushConfig(ctx context.Context, o, tid, id string) (*PushConfigRecord, error) {
	s.note(ctx, "GetPushConfig")
	return s.Store.GetPushConfig(ctx, o, tid, id)
}
func (s *reqCtxStore) ListPushConfigs(ctx context.Context, o, tid string) ([]*PushConfigRecord, error) {
	s.note(ctx, "ListPushConfigs")
	return s.Store.ListPushConfigs(ctx, o, tid)
}
func (s *reqCtxStore) DeletePushConfig(ctx context.Context, o, tid, id string) error {
	s.note(ctx, "DeletePushConfig")
	return s.Store.DeletePushConfig(ctx, o, tid, id)
}

func TestPushConfigCallsUseRequestCtx(t *testing.T) {
	h := tenantHarness(t, nil)
	st := &reqCtxStore{Store: h.srv.store}
	st.reset()
	h.srv.store = st
	task := h.send("alice@A")
	h.waitTask("alice@A", task.ID, TaskStateCompleted, 2*time.Second)
	for _, c := range []struct {
		method string
		params map[string]any
		store  []string
	}{
		{MethodCreateTaskPushNotificationConfig, map[string]any{"id": "cfg-1", "taskId": task.ID, "url": "https://hooks.example.test/cb"}, []string{"GetTask", "CreatePushConfig"}},
		{MethodGetTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "id": "cfg-1"}, []string{"GetTask", "GetPushConfig"}},
		{MethodListTaskPushNotificationConfigs, map[string]any{"taskId": task.ID}, []string{"GetTask", "ListPushConfigs"}},
		{MethodDeleteTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "id": "cfg-1"}, []string{"GetTask", "DeletePushConfig"}},
	} {
		st.reset()
		if _, e, raw := h.call("alice@A", c.method, c.params); e.Error != nil {
			t.Fatalf("%s: %s", c.method, raw)
		}
		for _, m := range c.store {
			if onReq, detached := st.counts(m); onReq == 0 || detached != 0 {
				t.Errorf("%s %s: onReq=%d detached=%d", c.method, m, onReq, detached)
			}
		}
	}
}

func TestCancelTaskUsesRequestValues(t *testing.T) {
	h := tenantHarness(t, nil)
	st := &reqCtxStore{Store: h.srv.store}
	st.reset()
	h.srv.store = st
	h.setHandler(func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("more?")) })
	task := h.send("alice@A")
	h.waitTask("alice@A", task.ID, TaskStateInputRequired, 2*time.Second)
	st.reset()
	if _, e, raw := h.call("alice@A", MethodCancelTask, map[string]any{"id": task.ID}); e.Error != nil {
		t.Fatal(string(raw))
	}
	for _, m := range []string{"GetTask", "UpdateTask"} {
		if onReq, detached := st.counts(m); onReq == 0 || detached != 0 {
			t.Errorf("CancelTask %s: onReq=%d detached=%d", m, onReq, detached)
		}
	}
}

func TestExtendedCardGetsRequestCtx(t *testing.T) {
	var onReq bool
	h := tenantHarness(t, func(c *Config) {
		c.ExtendedCard = func(ctx context.Context, _ string) (map[string]any, error) {
			onReq = ctx.Value(http.ServerContextKey) != nil
			return map[string]any{"name": "x"}, nil
		}
	})
	if _, e, raw := h.call("alice@A", MethodGetExtendedAgentCard, map[string]any{}); e.Error != nil || !onReq {
		t.Fatalf("err=%s onReq=%v", raw, onReq)
	}
}

func TestPushMarksForgottenWhenIdle(t *testing.T) {
	prev := storeOpTimeout
	storeOpTimeout = 5 * time.Millisecond
	t.Cleanup(func() { storeOpTimeout = prev })
	client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	p := newPusher(PushOptions{Client: client, AllowPrivate: true}, slog.New(slog.DiscardHandler))
	send := func(task string) {
		p.deliver([]*PushConfigRecord{{Owner: "alice", Config: PushNotificationConfig{ID: "c1", TaskID: task, URL: "http://receiver.test/hook"}}}, StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: task}}, 1)
	}
	for i := range 8 {
		send(fmt.Sprintf("t%d", i))
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		p.mu.Lock()
		busy := len(p.queues)
		p.mu.Unlock()
		if busy == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("deliveries never drained")
		}
	}
	time.Sleep(4 * storeOpTimeout)
	send("fresh")
	p.mu.Lock()
	marks := len(p.marks)
	p.mu.Unlock()
	if marks != 1 {
		t.Fatalf("marks=%d want 1", marks)
	}
}

func TestPushMarkKeptWhileInFlight(t *testing.T) {
	prev := storeOpTimeout
	storeOpTimeout = 5 * time.Millisecond
	t.Cleanup(func() { storeOpTimeout = prev })
	tr := &blockingTransport{release: make(chan struct{})}
	t.Cleanup(func() { close(tr.release) })
	p := newPusher(PushOptions{Client: &http.Client{Transport: tr}, AllowPrivate: true}, slog.New(slog.DiscardHandler))
	send := func(task string, v int64) int {
		return p.enqueue(pushQueueKey{"alice", task, "c1"}, pushItem{cfg: PushNotificationConfig{ID: "c1", TaskID: task, URL: "http://receiver.test/hook"}, payload: []byte("{}"), version: v})
	}
	send("t1", 2)
	for deadline := time.Now().Add(3 * time.Second); tr.inFlight.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("delivery never started")
		}
	}
	time.Sleep(4 * storeOpTimeout)
	send("other", 1)
	if got := send("t1", 1); got != pushStale {
		t.Fatalf("got %d want pushStale", got)
	}
}

func TestPushMarkOfDroppedConfigExpires(t *testing.T) {
	prev := storeOpTimeout
	storeOpTimeout = 5 * time.Millisecond
	t.Cleanup(func() { storeOpTimeout = prev })
	tr := &blockingTransport{release: make(chan struct{})}
	t.Cleanup(func() { close(tr.release) })
	p := newPusher(PushOptions{Client: &http.Client{Transport: tr}, AllowPrivate: true}, slog.New(slog.DiscardHandler))
	send := func(task string) int {
		return p.enqueue(pushQueueKey{"alice", task, "c1"}, pushItem{cfg: PushNotificationConfig{ID: "c1", TaskID: task, URL: "http://receiver.test/hook"}, payload: []byte("{}"), version: 1})
	}
	for i := range pushConcurrency {
		send(fmt.Sprintf("busy%d", i))
	}
	if send("dropped") != pushFull {
		t.Fatal("expected pushFull")
	}
	time.Sleep(4 * storeOpTimeout)
	send("later")
	p.mu.Lock()
	_, kept := p.marks[pushQueueKey{"alice", "dropped", "c1"}]
	p.mu.Unlock()
	if kept {
		t.Fatal("dropped mark outlived retention")
	}
}

type gatedPushStore struct {
	Store
	mu               sync.Mutex
	armed            bool
	blocked, release chan struct{}
}

func (s *gatedPushStore) ListPushConfigs(ctx context.Context, owner, taskID string) ([]*PushConfigRecord, error) {
	s.mu.Lock()
	hold := s.armed
	s.armed = false
	s.mu.Unlock()
	if hold {
		close(s.blocked)
		<-s.release
	}
	return s.Store.ListPushConfigs(ctx, owner, taskID)
}

func TestPushNeverGoesBackwards(t *testing.T) {
	rec := newPushRecorder(t, nil)
	store := &gatedPushStore{Store: NewMemoryStore(), blocked: make(chan struct{}), release: make(chan struct{})}
	h := newHarness(t, func(c *Config) { c.Push.AllowPrivate, c.Store = true, store })
	taskID := make(chan string, 1)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		taskID <- tc.Task().ID
		store.mu.Lock()
		store.armed = true
		store.mu.Unlock()
		if err := tc.Working(TextPart("working")); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
	params := pushConfigParams(rec.srv.URL+"/hook", "tok-1")
	params["configuration"].(map[string]any)["returnImmediately"] = true
	if _, e, raw := h.call("alice", MethodSendMessage, params); e.Error != nil {
		t.Fatal(string(raw))
	}
	id := <-taskID
	select {
	case <-store.blocked:
	case <-time.After(3 * time.Second):
		t.Fatal("WORKING never reached ListPushConfigs")
	}
	before := rec.count()
	if _, e, raw := h.call("alice", MethodCancelTask, map[string]any{"id": id}); e.Error != nil {
		t.Fatal(string(raw))
	}
	rec.wait(t, before+1)
	close(store.release)
	time.Sleep(300 * time.Millisecond)
	rec.mu.Lock()
	reqs := append([]pushRecord(nil), rec.reqs...)
	rec.mu.Unlock()
	var states []TaskState
	for _, r := range reqs {
		var sr StreamResponse
		if err := json.Unmarshal(r.body, &sr); err != nil {
			t.Fatal(err)
		}
		if sr.StatusUpdate != nil {
			states = append(states, sr.StatusUpdate.Status.State)
		}
	}
	if len(states) == 0 || states[len(states)-1] != TaskStateCanceled {
		t.Fatalf("states=%v want CANCELED last", states)
	}
}

func TestPushBacklogBounded(t *testing.T) {
	tr, logs := &blockingTransport{release: make(chan struct{})}, &lockedBuffer{}
	p := newPusher(PushOptions{Client: &http.Client{Transport: tr}, AllowPrivate: true}, slog.New(slog.NewTextHandler(logs, nil)))
	const events = 4 * pushConcurrency
	before := runtime.NumGoroutine()
	for i := range events {
		id := fmt.Sprintf("t%d", i)
		p.deliver([]*PushConfigRecord{{Owner: "o" + id, Config: PushNotificationConfig{ID: "c1", TaskID: id, URL: "http://receiver.test/hook"}}}, StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: id}}, 1)
	}
	for deadline := time.Now().Add(3 * time.Second); tr.inFlight.Load() < pushConcurrency && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
	}
	time.Sleep(20 * time.Millisecond)
	grown := runtime.NumGoroutine() - before
	close(tr.release)
	if grown > pushConcurrency+4 || strings.Count(logs.String(), "push notification dropped") != events-pushConcurrency {
		t.Errorf("grown=%d drops=%d", grown, strings.Count(logs.String(), "push notification dropped"))
	}
}

func TestPushPlainTransportDialGuarded(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ts.Close()
	inner := &http.Transport{}
	tr, ok := guardedClient(&http.Client{Transport: inner}, false).Transport.(*http.Transport)
	if !ok || tr == inner || inner.DialContext != nil || tr.DialContext == nil {
		t.Fatal("plain transport not cloned/guarded")
	}
	if conn, err := tr.DialContext(context.Background(), "tcp", ts.Listener.Addr().String()); err == nil {
		_ = conn.Close()
		t.Fatal("dialed loopback")
	}
	proxied := &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy.test:3128"})}
	if _, ok := guardedClient(&http.Client{Transport: proxied}, false).Transport.(*netguard.ResolveGuard); !ok {
		t.Error("proxied transport lost ResolveGuard")
	}
	var d net.Dialer
	dialer := &http.Transport{DialContext: d.DialContext}
	if _, ok := guardedClient(&http.Client{Transport: dialer}, false).Transport.(*netguard.ResolveGuard); !ok {
		t.Error("custom dialer lost ResolveGuard")
	}
	if _, ok := guardedClient(&http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}, false).Transport.(*http.Transport); !ok {
		t.Error("DefaultTransport clone lost dial guard")
	}
}

type orderTransport struct {
	mu       sync.Mutex
	cArrived chan struct{}
	done     []string
}

func (o *orderTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	var ev StreamResponse
	if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
		return nil, err
	}
	switch ev.ArtifactUpdate.Artifact.ArtifactID {
	case "B":
		select {
		case <-o.cArrived:
		case <-time.After(300 * time.Millisecond):
		}
	case "C":
		close(o.cArrived)
	}
	o.mu.Lock()
	o.done = append(o.done, ev.ArtifactUpdate.Artifact.ArtifactID)
	o.mu.Unlock()
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
}

func TestPushOrderPerConfig(t *testing.T) {
	tr := &orderTransport{cArrived: make(chan struct{})}
	p := newPusher(PushOptions{Client: &http.Client{Transport: tr}, AllowPrivate: true}, slog.New(slog.DiscardHandler))
	recs := []*PushConfigRecord{{Owner: "alice", Config: PushNotificationConfig{ID: "c1", TaskID: "t1", URL: "http://receiver.test/hook"}}}
	for v, id := range []string{"B", "C"} {
		p.deliver(recs, StreamResponse{ArtifactUpdate: &TaskArtifactUpdateEvent{TaskID: "t1", Artifact: Artifact{ArtifactID: id}, Append: true}}, int64(v))
	}
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		tr.mu.Lock()
		got := strings.Join(tr.done, ",")
		tr.mu.Unlock()
		if len(got) == 3 {
			if got != "B,C" {
				t.Fatalf("got %s want B,C", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %q", got)
		}
	}
}

func TestPushQueueBounded(t *testing.T) {
	tr, logs := &blockingTransport{release: make(chan struct{})}, &lockedBuffer{}
	p := newPusher(PushOptions{Client: &http.Client{Transport: tr}, AllowPrivate: true}, slog.New(slog.NewTextHandler(logs, nil)))
	const owners, events = 5, 4 * pushOwnerBacklog
	for o := range owners {
		recs := []*PushConfigRecord{{Owner: fmt.Sprintf("o%d", o), Config: PushNotificationConfig{ID: "c1", TaskID: "t1", URL: "http://receiver.test/hook"}}}
		for v := range events {
			p.deliver(recs, StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: "t1"}}, int64(v))
		}
	}
	if got, want := strings.Count(logs.String(), "push notification dropped"), owners*(events-1)-pushBacklog; got != want {
		t.Errorf("drops=%d want %d", got, want)
	}
	close(tr.release)
	for deadline := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
		p.mu.Lock()
		idle, queued, ownersLeft := len(p.queues) == 0, p.queued, len(p.ownerSlots)+len(p.ownerQueued)
		p.mu.Unlock()
		if idle {
			if queued != 0 || ownersLeft != 0 {
				t.Fatalf("queued=%d owners=%d", queued, ownersLeft)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("queue never drained")
		}
	}
}

func TestPushSlotsPerOwner(t *testing.T) {
	tr, logs := &blockingTransport{release: make(chan struct{})}, &lockedBuffer{}
	defer close(tr.release)
	p := newPusher(PushOptions{Client: &http.Client{Transport: tr}, AllowPrivate: true}, slog.New(slog.NewTextHandler(logs, nil)))
	send := func(owner, task string, v int64) {
		p.deliver([]*PushConfigRecord{{Owner: owner, Config: PushNotificationConfig{ID: "c1", TaskID: task, URL: "http://receiver.test/hook"}}}, StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: task}}, v)
	}
	for i := range pushConcurrency {
		send("mallory", fmt.Sprintf("m%d", i), 1)
	}
	for v := range 2 * pushBacklog {
		send("mallory", "m0", int64(v+2))
	}
	p.mu.Lock()
	slots, queued := len(p.queues), p.queued
	p.mu.Unlock()
	if slots != pushOwnerSlots || queued != pushOwnerBacklog {
		t.Errorf("slots=%d queued=%d", slots, queued)
	}
	before := strings.Count(logs.String(), "push notification dropped")
	send("alice", "a1", 1)
	send("alice", "a1", 2)
	if strings.Count(logs.String(), "push notification dropped") != before {
		t.Error("alice dropped behind mallory")
	}
}

type conflictOnceStore struct {
	*MemoryStore
	armed atomic.Bool
}

func (s *conflictOnceStore) UpdateTask(ctx context.Context, rec *TaskRecord) error {
	if s.armed.CompareAndSwap(true, false) {
		return ErrConflict
	}
	return s.MemoryStore.UpdateTask(ctx, rec)
}

type failOncePushStore struct {
	*MemoryStore
	op     string
	err    error
	armed  atomic.Bool
	failed atomic.Value
}

func (s *failOncePushStore) UpdateTask(ctx context.Context, rec *TaskRecord) error {
	if s.op == "UpdateTask" && s.armed.CompareAndSwap(true, false) {
		return s.err
	}
	return s.MemoryStore.UpdateTask(ctx, rec)
}
func (s *failOncePushStore) CreateTask(ctx context.Context, rec *TaskRecord) error {
	if s.op == "CreateTask" && s.armed.CompareAndSwap(true, false) {
		s.failed.Store(rec.Task.ID)
		return s.err
	}
	return s.MemoryStore.CreateTask(ctx, rec)
}

func postRawA2A(t *testing.T, srv *Server, body string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/a2a", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.ServeHTTP(rr, req)
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rr.Body.String(), err)
	}
	return out
}

func TestRefusedResumeLeavesNoPushConfig(t *testing.T) {
	store := &failOncePushStore{MemoryStore: NewMemoryStore(), op: "UpdateTask", err: ErrConflict}
	srv, err := NewServer(Config{
		Store: store, Owner: func(*http.Request) (string, bool) { return "alice", true }, Push: PushOptions{AllowPrivate: true},
		Skills: []Skill{{ID: "ask", Handler: func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("more?")) }}},
	})
	if err != nil {
		t.Fatal(err)
	}
	first := postRawA2A(t, srv, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"hi"}]}}}`)
	taskID := first["result"].(map[string]any)["task"].(map[string]any)["id"].(string)
	resume := `{"jsonrpc":"2.0","id":2,"method":"SendMessage","params":{"message":{"messageId":"m2","taskId":"` + taskID + `","role":"ROLE_USER","parts":[{"text":"more"}]},"configuration":{"taskPushNotificationConfig":{"id":"hook","url":"https://example.com/hook"}}}}`
	store.armed.Store(true)
	if postRawA2A(t, srv, resume)["error"] == nil {
		t.Fatal("resume not refused")
	}
	if cfgs, err := store.ListPushConfigs(context.Background(), "alice", taskID); err != nil || len(cfgs) != 0 {
		t.Fatalf("left %d configs (%v)", len(cfgs), err)
	}
	if retry := postRawA2A(t, srv, resume); retry["error"] != nil {
		t.Fatalf("retry=%v", retry["error"])
	}
	if cfgs, _ := store.ListPushConfigs(context.Background(), "alice", taskID); len(cfgs) != 1 {
		t.Fatalf("configs=%d", len(cfgs))
	}
}

func TestFailedTaskCreateLeavesNoPushConfig(t *testing.T) {
	store := &failOncePushStore{MemoryStore: NewMemoryStore(), op: "CreateTask", err: errors.New("db down")}
	srv, err := NewServer(Config{
		Store: store, Owner: func(*http.Request) (string, bool) { return "alice", true }, Push: PushOptions{AllowPrivate: true},
		Skills: []Skill{{ID: "ask", Handler: func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("more?")) }}},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"text":"hi"}]},"configuration":{"taskPushNotificationConfig":{"id":"hook","url":"https://example.com/hook"}}}}`
	store.armed.Store(true)
	if postRawA2A(t, srv, body)["error"] == nil {
		t.Fatal("failed create not refused")
	}
	failedID, _ := store.failed.Load().(string)
	if cfgs, err := store.ListPushConfigs(context.Background(), "alice", failedID); failedID == "" || err != nil || len(cfgs) != 0 {
		t.Fatalf("failedID=%q left %d configs (%v)", failedID, len(cfgs), err)
	}
	retry := postRawA2A(t, srv, body)
	taskID := retry["result"].(map[string]any)["task"].(map[string]any)["id"].(string)
	if cfgs, _ := store.ListPushConfigs(context.Background(), "alice", taskID); retry["error"] != nil || len(cfgs) != 1 {
		t.Fatalf("retry err=%v configs=%d", retry["error"], len(cfgs))
	}
}
