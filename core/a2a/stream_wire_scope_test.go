package a2a

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func openOlderTaskStore(t *testing.T, ddl, insert string) *SQLStore {
	t.Helper()
	db := openSQLite(t)
	if _, err := db.Exec(ddl); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(insert, t0, t0, t0); err != nil {
		t.Fatal(err)
	}
	st, err := NewSQLStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewSQLStore(db); err != nil {
		t.Fatal(err)
	}
	return st
}

func decodeStreamState(t *testing.T, data string) (TaskState, bool) {
	t.Helper()
	var e env
	var sr StreamResponse
	if json.Unmarshal([]byte(data), &e) != nil || json.Unmarshal(e.Result, &sr) != nil {
		t.Fatalf("bad event %q", data)
	}
	if sr.Task != nil {
		return sr.Task.Status.State, true
	}
	if sr.StatusUpdate != nil {
		return sr.StatusUpdate.Status.State, true
	}
	return "", false
}

func waitForStreamState(t *testing.T, r *sseReader, want TaskState, timeout time.Duration) {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		ev, ok := r.next(timeout)
		if !ok {
			t.Fatalf("stream closed before %s", want)
		}
		if ev.comment != "" {
			continue
		}
		if st, ok := decodeStreamState(t, ev.data); ok && st == want {
			return
		}
	}
	t.Fatalf("stream never delivered %s", want)
}

func drainStreamStates(t *testing.T, r *sseReader) []TaskState {
	t.Helper()
	var states []TaskState
	for {
		ev, ok := r.next(3 * time.Second)
		if !ok {
			return states
		}
		if ev.comment != "" {
			continue
		}
		if st, ok := decodeStreamState(t, ev.data); ok {
			states = append(states, st)
		}
	}
}

func TestSubscribeSeesRemotePauseUnderStaleRun(t *testing.T) {
	store, err := NewSQLStore(openSQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	a, b := newReplica(t, store), newReplica(t, store)
	asked, aReturn, pause := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(aReturn) })
	a.setHandler(func(_ context.Context, tc TaskContext) error {
		err := tc.RequireInput(TextPart("need input"))
		close(asked)
		<-aReturn
		return err
	})
	b.setHandler(func(_ context.Context, tc TaskContext) error { <-pause; return tc.RequireInput(TextPart("need more")) })
	task := a.send("alice", map[string]any{"returnImmediately": true})
	<-asked
	if st, e, raw := b.call("alice", MethodSendMessage, map[string]any{
		"message":       map[string]any{"taskId": task.ID, "role": "ROLE_USER", "parts": []any{map[string]any{"text": "answer"}}},
		"configuration": map[string]any{"returnImmediately": true},
	}); st != 200 || e.Error != nil {
		t.Fatalf("resume=%d %s", st, raw)
	}
	r := a.openStream("alice", MethodSubscribeToTask, map[string]any{"id": task.ID})
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil || sr.Task.Status.State != TaskStateWorking {
		t.Fatalf("snapshot=%+v", sr)
	}
	close(pause)
	waitForStreamState(t, r, TaskStateInputRequired, 3*time.Second)
}

type gatedUpdateStore struct {
	Store
	mu               sync.Mutex
	armed            bool
	blocked, release chan struct{}
}

func (s *gatedUpdateStore) UpdateTask(ctx context.Context, rec *TaskRecord) error {
	err := s.Store.UpdateTask(ctx, rec)
	s.mu.Lock()
	hold := s.armed
	s.armed = false
	s.mu.Unlock()
	if hold {
		close(s.blocked)
		<-s.release
	}
	return err
}

func waitRunReleased(t *testing.T, srv *Server, id string) {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Second); srv.runFor(id) != nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("first run never released")
		}
	}
}

func TestStreamResumeCanceledBeforeSubscribe(t *testing.T) {
	store := &gatedUpdateStore{Store: NewMemoryStore(), blocked: make(chan struct{}), release: make(chan struct{})}
	h := newHarness(t, func(c *Config) { c.Store = store })
	h.srv.pollEvery = 20 * time.Millisecond
	h.setHandler(func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("need input")) })
	task := h.send("alice")
	waitRunReleased(t, h.srv, task.ID)
	h.setHandler(func(_ context.Context, tc TaskContext) error { return tc.Complete(TextPart("done")) })
	store.mu.Lock()
	store.armed = true
	store.mu.Unlock()
	req := streamRequest(t, context.Background(), h.ts.URL, MethodSendStreamingMessage, streamSendParams(task.ID))
	type opened struct {
		resp *http.Response
		err  error
	}
	open := make(chan opened, 1)
	go func() { resp, err := http.DefaultClient.Do(req); open <- opened{resp, err} }()
	select {
	case <-store.blocked:
	case <-time.After(3 * time.Second):
		t.Fatal("resume never wrote WORKING")
	}
	if _, e, raw := h.call("alice", MethodCancelTask, map[string]any{"id": task.ID}); e.Error != nil {
		t.Fatal(string(raw))
	}
	close(store.release)
	o := <-open
	if o.err != nil {
		t.Fatal(o.err)
	}
	t.Cleanup(func() { _ = o.resp.Body.Close() })
	r := &sseReader{t: t, resp: o.resp, ch: make(chan sseEvent, 64), rawLines: make(chan string, 1024)}
	go r.pump()
	states := drainStreamStates(t, r)
	if len(states) == 0 || states[len(states)-1] != TaskStateCanceled {
		t.Fatalf("states=%v want CANCELED last", states)
	}
}

func TestPartJSONIsFlatWithOneDiscriminator(t *testing.T) {
	for want, p := range map[string]Part{
		`{"text":"hi"}`:          TextPart("hi"),
		`{"data":{"skill":"x"}}`: DataPart(map[string]any{"skill": "x"}),
		`{"raw":"aGk=","filename":"a.txt","mediaType":"text/plain"}`: RawPart([]byte("hi"), "a.txt", "text/plain"),
		`{"url":"https://x/y.pdf","mediaType":"application/pdf"}`:    URLPart("https://x/y.pdf", "", "application/pdf"),
		`{"data":0}`: DataPart(0),
		`{"raw":""}`: RawPart([]byte{}, "", ""),
	} {
		b, err := json.Marshal(p)
		if err != nil || string(b) != want {
			t.Errorf("marshal=%s err=%v want %s", b, err, want)
		}
		var back Part
		if err := json.Unmarshal(b, &back); err != nil || back.Kind() != p.Kind() {
			t.Errorf("unmarshal %s: %v kind=%q", b, err, back.Kind())
		}
	}
	var empty, bad Part
	if err := json.Unmarshal([]byte(`{"raw":""}`), &empty); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(empty); string(b) != `{"raw":""}` {
		t.Errorf("empty raw=%s", b)
	}
	if json.Unmarshal([]byte(`{"text":"a","url":"b"}`), &bad) == nil || json.Unmarshal([]byte(`{"filename":"a"}`), &bad) == nil {
		t.Error("invalid parts accepted")
	}
}

func TestEnumsAndTimestampsUseProtoSpellings(t *testing.T) {
	ts := Timestamp{time.Date(2025, 10, 28, 14, 25, 33, 142_000_000, time.UTC)}
	b, _ := json.Marshal(Task{ID: "t1", ContextID: "c1", Status: TaskStatus{State: TaskStateInputRequired, Timestamp: &ts,
		Message: &Message{MessageID: "m1", Role: RoleAgent, Parts: []Part{TextPart("more?")}}}})
	s := string(b)
	for _, want := range []string{`"state":"TASK_STATE_INPUT_REQUIRED"`, `"role":"ROLE_AGENT"`, `"timestamp":"2025-10-28T14:25:33.142Z"`, `"contextId":"c1"`, `"messageId":"m1"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if strings.Contains(s, "artifacts") || strings.Contains(s, "history") {
		t.Errorf("empty fields not omitted: %s", s)
	}
	var back Task
	if err := json.Unmarshal(b, &back); err != nil || !back.Status.Timestamp.Equal(ts.Time) {
		t.Fatalf("roundtrip=%v", err)
	}
}

func TestStreamResponseCarriesExactlyOneEvent(t *testing.T) {
	ev := StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: "t", ContextID: "c", Status: TaskStatus{State: TaskStateWorking}}}
	if err := ev.Validate(); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(ev); string(b) != `{"statusUpdate":{"taskId":"t","contextId":"c","status":{"state":"TASK_STATE_WORKING"}}}` {
		t.Errorf("got %s", b)
	}
	if (StreamResponse{}).Validate() == nil || (StreamResponse{Task: &Task{}, Message: &Message{}}).Validate() == nil {
		t.Error("invalid StreamResponse accepted")
	}
}

func TestStateClassification(t *testing.T) {
	for _, s := range []TaskState{TaskStateCompleted, TaskStateFailed, TaskStateCanceled, TaskStateRejected} {
		if !s.Terminal() || s.Interrupted() {
			t.Errorf("%s not terminal only", s)
		}
	}
	for _, s := range []TaskState{TaskStateInputRequired, TaskStateAuthRequired} {
		if s.Terminal() || !s.Interrupted() {
			t.Errorf("%s not interrupted only", s)
		}
	}
	for _, s := range []TaskState{TaskStateSubmitted, TaskStateWorking} {
		if s.Terminal() || s.Interrupted() {
			t.Errorf("%s not active", s)
		}
	}
	if TaskState("completed").Valid() {
		t.Error("lowercase state valid")
	}
}

func TestMethodNamesArePascalCase(t *testing.T) {
	for _, m := range Methods {
		if strings.Contains(m, "/") || m[0] < 'A' || m[0] > 'Z' {
			t.Errorf("non-PascalCase method %q", m)
		}
	}
	if len(Methods) != 11 {
		t.Errorf("len(Methods)=%d want 11", len(Methods))
	}
}

func TestPartKeepsBigIntegers(t *testing.T) {
	const in = `{"data":{"n":9007199254740993},"metadata":{"n":9007199254740993}}`
	var p, small Part
	if err := json.Unmarshal([]byte(in), &p); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(p); err != nil || string(b) != in {
		t.Fatalf("got %s (%v)", b, err)
	}
	if err := json.Unmarshal([]byte(`{"data":{"n":3}}`), &small); err != nil || (*small.Data).(map[string]any)["n"] != float64(3) {
		t.Fatalf("small=%#v (%v)", small, err)
	}
}

func TestRunMessageKeepsBigIntegers(t *testing.T) {
	msg := Message{MessageID: "m", Role: RoleUser, Parts: []Part{DataPart(map[string]any{"n": int64(9007199254740993)})}, Metadata: map[string]any{"n": int64(9007199254740993)}}
	if b, err := json.Marshal(newTaskRun(nil, &TaskRecord{}, &msg, nil, "alice").Message()); err != nil || strings.Count(string(b), "9007199254740993") != 2 {
		t.Fatalf("b=%s (%v)", b, err)
	}
}

func TestSendMetadataKeepsBigIntegers(t *testing.T) {
	h, got := newHarness(t, nil), make(chan string, 1)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		got <- fmt.Sprint(tc.Message().Metadata["n"])
		return tc.Complete()
	})
	params := map[string]any{"message": map[string]any{"role": "ROLE_USER", "messageId": "m1", "parts": []any{map[string]any{"text": "hi"}}, "metadata": map[string]any{"skill": "echo", "n": int64(9007199254740993)}}}
	if _, e, _ := h.call("alice", MethodSendMessage, params); e.Error != nil {
		t.Fatal(e.Error)
	}
	select {
	case n := <-got:
		if n != "9007199254740993" {
			t.Fatalf("n=%s", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("handler never ran")
	}
}

const a2aSeatCap = 16

type a2aSeatStream struct {
	firstData, eof chan struct{}
	events         atomic.Int64
	closeFirstDo   sync.Once
}

func (st *a2aSeatStream) markFirst() { st.closeFirstDo.Do(func() { close(st.firstData) }) }
func (st *a2aSeatStream) pump(body io.Reader) {
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var data []string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "" && len(data) > 0:
			st.events.Add(1)
			st.markFirst()
			data = nil
		case strings.HasPrefix(line, ":"):
			st.events.Add(1)
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data"), " "))
		}
	}
	_ = sc.Err()
	st.markFirst()
	close(st.eof)
}
func (st *a2aSeatStream) live(timeout time.Duration) bool {
	before, deadline := st.events.Load(), time.After(timeout)
	for {
		select {
		case <-st.eof:
			return false
		case <-deadline:
			return false
		default:
			if st.events.Load() > before {
				return true
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
}

func a2aSeatFlood(t *testing.T, h *harness, owner, method string, paramsFor func() any) (seated, total int) {
	t.Helper()
	total = 20
	var held []*a2aSeatStream
	for range total {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": "seat-1", "method": method, "params": paramsFor()})
		req, _ := http.NewRequest(http.MethodPost, h.ts.URL, strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Owner", owner)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			continue
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
			_ = resp.Body.Close()
			continue
		}
		st := &a2aSeatStream{firstData: make(chan struct{}), eof: make(chan struct{})}
		go st.pump(resp.Body)
		select {
		case <-st.firstData:
			held = append(held, st)
		case <-st.eof:
		case <-time.After(2 * time.Second):
		}
	}
	for _, st := range held {
		if st.live(2 * time.Second) {
			seated++
		}
	}
	return seated, total
}

func TestSubscribeRedSeatCapEnforced(t *testing.T) {
	h, release := newHarness(t, nil), make(chan struct{})
	defer close(release)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		_ = tc.Working(TextPart("working"))
		<-release
		return tc.Complete(TextPart("done"))
	})
	task := h.send("flood", map[string]any{"returnImmediately": true})
	h.waitTask("flood", task.ID, TaskStateWorking, 2*time.Second)
	if seated, total := a2aSeatFlood(t, h, "flood", MethodSubscribeToTask, func() any { return map[string]any{"id": task.ID} }); seated > a2aSeatCap || total-seated < total-a2aSeatCap {
		t.Fatalf("SECURITY: [a2a-sse-seat-flood] SubscribeToTask seated=%d/%d", seated, total)
	}
}

func TestStreamSendRedSeatCapEnforced(t *testing.T) {
	h, release := newHarness(t, nil), make(chan struct{})
	defer close(release)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		_ = tc.Working(TextPart("working"))
		<-release
		return tc.Complete(TextPart("done"))
	})
	if seated, total := a2aSeatFlood(t, h, "flood", MethodSendStreamingMessage, func() any { return streamSendParams("") }); seated > a2aSeatCap || total-seated < total-a2aSeatCap {
		t.Fatalf("SECURITY: [a2a-sse-seat-flood] SendStreamingMessage seated=%d/%d", seated, total)
	}
}

func revocableOwner(revoked, moved *atomic.Bool) func(*http.Request) (string, bool) {
	return func(r *http.Request) (string, bool) {
		o := r.Header.Get("X-Owner")
		if o == "" {
			o = "alice"
		}
		if o == "bob" && revoked.Load() {
			if moved.Load() {
				return "carol", true
			}
			return "", false
		}
		return o, true
	}
}

func TestStreamEndsWhenOwnerRevoked(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "resolves elsewhere"}[move], func(t *testing.T) {
			var revoked, moved atomic.Bool
			moved.Store(move)
			h, release := newHarness(t, func(c *Config) { c.Owner = revocableOwner(&revoked, &moved) }), make(chan struct{})
			defer close(release)
			h.setHandler(func(ctx context.Context, _ TaskContext) error {
				select {
				case <-release:
				case <-ctx.Done():
				}
				return nil
			})
			r := h.openStream("bob", MethodSendStreamingMessage, streamSendParams(""))
			if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
				t.Fatalf("no snapshot: %+v", sr)
			}
			revoked.Store(true)
			r.eof(2 * time.Second)
		})
	}
}

func newConfiguredReplica(t *testing.T, store Store, mutate func(*Config)) *harness {
	var h *harness
	h = newHarness(t, func(c *Config) {
		c.Store = store
		c.Skills = []Skill{{ID: "echo", Name: "Echo", Description: "echo", Handler: func(ctx context.Context, tc TaskContext) error { return h.current()(ctx, tc) }}}
		mutate(c)
	})
	h.srv.pollEvery = 20 * time.Millisecond
	return h
}

func TestPollStreamEndsWhenOwnerRevoked(t *testing.T) {
	store, err := NewSQLStore(openSQLite(t))
	if err != nil {
		t.Fatal(err)
	}
	var revoked, moved atomic.Bool
	mk := func() *harness {
		return newConfiguredReplica(t, store, func(c *Config) { c.Owner = revocableOwner(&revoked, &moved) })
	}
	a, b, release := mk(), mk(), make(chan struct{})
	defer close(release)
	a.setHandler(func(_ context.Context, tc TaskContext) error {
		_ = tc.Working(TextPart("working"))
		<-release
		return nil
	})
	task := a.send("bob", map[string]any{"returnImmediately": true})
	a.waitTask("bob", task.ID, TaskStateWorking, 2*time.Second)
	r := b.openStream("bob", MethodSubscribeToTask, map[string]any{"id": task.ID})
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatalf("no snapshot: %+v", sr)
	}
	revoked.Store(true)
	r.eof(2 * time.Second)
}

func checkLocalStreamEndsOnScopeNarrow(t *testing.T) {
	var narrowed atomic.Bool
	h := newHarness(t, func(c *Config) {
		c.Scopes = func(*http.Request) ([]string, bool) {
			if narrowed.Load() {
				return []string{"customers:read"}, true
			}
			return []string{"invoices:read", "customers:read"}, true
		}
	})
	emit, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		select {
		case <-emit:
		case <-release:
			return nil
		case <-ctx.Done():
			return nil
		}
		_ = tc.Artifact(Artifact{Name: "tick", Parts: []Part{TextPart("before-narrow")}}, false)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	r := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatal("no snapshot")
	}
	close(emit)
	if _, sr := r.nextResult(2 * time.Second); sr.ArtifactUpdate == nil {
		t.Fatal("no artifact")
	}
	narrowed.Store(true)
	r.eof(2 * time.Second)
}

func checkPollStreamEndsOnScopeNarrow(t *testing.T) {
	store, _ := NewSQLStore(openSQLite(t))
	var narrowed atomic.Bool
	mk := func() *harness {
		return newConfiguredReplica(t, store, func(c *Config) {
			c.Scopes = func(*http.Request) ([]string, bool) {
				if narrowed.Load() {
					return []string{"customers:read"}, true
				}
				return nil, false
			}
		})
	}
	a, b, release := mk(), mk(), make(chan struct{})
	defer close(release)
	a.setHandler(func(_ context.Context, tc TaskContext) error {
		_ = tc.Working(TextPart("working"))
		<-release
		return nil
	})
	task := a.send("alice", map[string]any{"returnImmediately": true})
	a.waitTask("alice", task.ID, TaskStateWorking, 2*time.Second)
	r := b.openStream("alice", MethodSubscribeToTask, map[string]any{"id": task.ID})
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatal("no snapshot")
	}
	narrowed.Store(true)
	r.eof(2 * time.Second)
}

func checkReorderedScopesStayOpen(t *testing.T) {
	var flipped atomic.Bool
	h := newHarness(t, func(c *Config) {
		c.Scopes = func(*http.Request) ([]string, bool) {
			if flipped.Load() {
				return []string{"b:read", "a:read"}, true
			}
			return []string{"a:read", "b:read"}, true
		}
	})
	emit := make(chan struct{})
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		select {
		case <-emit:
		case <-ctx.Done():
			return nil
		}
		return tc.Complete(TextPart("still-allowed"))
	})
	r := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	r.nextResult(2 * time.Second)
	flipped.Store(true)
	close(emit)
	if _, sr := r.nextResult(2 * time.Second); sr.StatusUpdate == nil || sr.StatusUpdate.Status.State != TaskStateCompleted {
		t.Fatalf("got %+v", sr)
	}
}

func TestStreamEndsOnScopeChange(t *testing.T) {
	t.Run("local stream ends when scopes narrow", checkLocalStreamEndsOnScopeNarrow)
	t.Run("poll stream ends when unscoped caller narrows", checkPollStreamEndsOnScopeNarrow)
	t.Run("reordered identical scopes stay open", checkReorderedScopesStayOpen)
}

func TestCredentialedPushOverHTTPRefused(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	if _, e, _ := h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "url": "http://203.0.113.5/hook"}); e.Error != nil {
		t.Fatal(e.Error)
	}
	if _, e, _ := h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "url": "http://203.0.113.5/hook", "token": "s3cret"}); e.Error == nil || e.Error.Code != CodeInvalidParams || !strings.Contains(e.Error.Message, "plain http") { // not-a-secret: test fixture
		t.Fatalf("token over http=%+v", e.Error)
	}
	if _, e, _ := h.call("alice", MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": task.ID, "url": "http://203.0.113.5/hook", "authentication": map[string]any{"scheme": "Bearer", "credentials": "abc"}}); e.Error == nil || e.Error.Code != CodeInvalidParams {
		t.Fatalf("auth over http=%+v", e.Error)
	}
	dialed := false
	p := newPusher(PushOptions{Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		dialed = true
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})}}, nil)
	if err := p.post(PushNotificationConfig{URL: "http://203.0.113.5/hook", Token: "s3cret"}, []byte("{}")); err == nil || dialed { // not-a-secret: test fixture
		t.Fatalf("http post dialed=%v err=%v", dialed, err)
	}
	if err := p.post(PushNotificationConfig{URL: "https://203.0.113.5/hook", Token: "s3cret"}, []byte("{}")); err != nil || !dialed { // not-a-secret: test fixture
		t.Fatalf("https post dialed=%v err=%v", dialed, err)
	}
}

func TestPushRequestCarriesDeadline(t *testing.T) {
	var hadDeadline bool
	p := newPusher(PushOptions{AllowPrivate: true, Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		_, hadDeadline = r.Context().Deadline()
		return &http.Response{StatusCode: 204, Body: http.NoBody}, nil
	})}}, nil)
	if err := p.post(PushNotificationConfig{URL: "https://receiver.example/hook"}, []byte("{}")); err != nil || !hadDeadline {
		t.Fatalf("err=%v deadline=%v", err, hadDeadline)
	}
}

type blockingStore struct {
	Store
	entered chan struct{}
}

func (b *blockingStore) UpdateTask(ctx context.Context, _ *TaskRecord) error {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestStoreCallOnRunIsBounded(t *testing.T) {
	prev := storeOpTimeout
	storeOpTimeout = 100 * time.Millisecond
	t.Cleanup(func() { storeOpTimeout = prev })
	bs := &blockingStore{Store: NewMemoryStore(), entered: make(chan struct{}, 1)}
	h, workingErr := newHarness(t, func(c *Config) { c.Store = bs }), make(chan error, 1)
	h.setHandler(func(_ context.Context, tc TaskContext) error { err := tc.Working(); workingErr <- err; return err })
	go h.call("alice", MethodSendMessage, map[string]any{"message": map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"text": "hi"}}, "metadata": map[string]any{"skill": "echo"}}})
	select {
	case <-bs.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("store never entered")
	}
	select {
	case err := <-workingErr:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err=%v want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Working blocked past storeOpTimeout")
	}
}

func TestSendReturnsWhenClientHangsUp(t *testing.T) {
	h, release, returned := newHarness(t, nil), make(chan struct{}), make(chan struct{})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.srv.ServeHTTP(w, r); close(returned) }))
	t.Cleanup(front.Close)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		if err := tc.Working(); err != nil {
			return err
		}
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
		return tc.Complete()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, front.URL, strings.NewReader(`{"jsonrpc":"2.0","id":"c1","method":"SendMessage","params":{"message":{"role":"ROLE_USER","parts":[{"text":"hi"}],"metadata":{"skill":"echo"}}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Owner", "alice")
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("expected client timeout")
	}
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		t.Fatal("handleSend did not return after client left")
	}
	if _, e, _ := h.call("alice", MethodListTasks, map[string]any{"status": string(TaskStateWorking)}); e.Error != nil || !strings.Contains(string(e.Result), `"totalSize":1`) {
		t.Fatalf("run did not continue: %s", e.Result)
	}
	close(release)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, e, _ := h.call("alice", MethodListTasks, map[string]any{"status": string(TaskStateCompleted)}); strings.Contains(string(e.Result), `"totalSize":1`) {
			return
		}
	}
	t.Fatal("released run never completed")
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.deadlines = append(d.deadlines, t)
	return nil
}

func boundedThenCleared(t *testing.T, deadlines []time.Time) {
	t.Helper()
	if len(deadlines) != 2 || deadlines[0].IsZero() || !deadlines[1].IsZero() {
		t.Fatalf("deadlines=%v", deadlines)
	}
}

func TestSSEWriteClearsDeadline(t *testing.T) {
	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := newHarness(t, nil).srv.newSSEStream(rec, []byte(`"1"`)).write("data", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	boundedThenCleared(t, rec.deadlines)
}

func TestKeepAliveSetsWriteDeadline(t *testing.T) {
	rec := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	if err := newHarness(t, nil).srv.newSSEStream(rec, []byte(`"1"`)).keepAlive(); err != nil {
		t.Fatal(err)
	}
	boundedThenCleared(t, rec.deadlines)
	if !strings.Contains(rec.Body.String(), ": keep-alive") {
		t.Fatalf("missing keep-alive: %q", rec.Body.String())
	}
}

func scopedHarness(t *testing.T) *harness {
	return newHarness(t, func(c *Config) {
		c.Push.AllowPrivate = true
		c.Owner = func(r *http.Request) (string, bool) {
			o, _, _ := strings.Cut(r.Header.Get("X-Owner"), "|")
			if o == "" {
				o = "alice"
			}
			return o, true
		}
		c.Scopes = func(r *http.Request) ([]string, bool) {
			_, s, ok := strings.Cut(r.Header.Get("X-Owner"), "|")
			if !ok {
				return nil, false
			}
			if s == "" {
				return []string{}, true
			}
			return strings.Split(s, ","), true
		}
	})
}

func TestNarrowTokenCannotReadSessionTask(t *testing.T) {
	h := scopedHarness(t)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		_ = tc.Artifact(Artifact{Name: "invoices.list", Parts: []Part{TextPart("secret rows")}}, false)
		return tc.RequireInput(TextPart("more?"))
	})
	session, narrow := h.send("alice"), "alice|customers:read"
	if len(h.listTasks(narrow)) != 0 {
		t.Error("SECURITY: narrow token listed session tasks")
	}
	for _, c := range []struct {
		method string
		params map[string]any
	}{
		{MethodGetTask, map[string]any{"id": session.ID}},
		{MethodCancelTask, map[string]any{"id": session.ID}},
		{MethodSubscribeToTask, map[string]any{"id": session.ID}},
		{MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": session.ID, "url": "https://127.0.0.1:9/hook", "id": "p1"}},
		{MethodListTaskPushNotificationConfigs, map[string]any{"taskId": session.ID}},
		{MethodSendMessage, map[string]any{"message": map[string]any{"taskId": session.ID, "role": "ROLE_USER", "parts": []any{map[string]any{"text": "go on"}}}}},
	} {
		if _, e, raw := h.call(narrow, c.method, c.params); e.Error == nil || e.Error.Code != CodeTaskNotFound {
			t.Errorf("SECURITY: %s=%s", c.method, raw)
		}
	}
	if _, e, raw := h.call("alice", MethodGetTask, map[string]any{"id": session.ID}); e.Error != nil || !strings.Contains(string(raw), "TASK_STATE_INPUT_REQUIRED") {
		t.Fatalf("session lost task: %s", raw)
	}
}

type unscopedListStore struct{ Store }

func (s unscopedListStore) ListTasks(ctx context.Context, owner string, q ListQuery) ([]*TaskRecord, int, error) {
	q.Scoped, q.Scope = false, ""
	return s.Store.ListTasks(ctx, owner, q)
}

func TestListFiltersScopeOverLaxStore(t *testing.T) {
	h := scopedHarness(t)
	h.srv.store = unscopedListStore{h.srv.store}
	h.send("alice")
	if len(h.listTasks("alice|customers:read")) != 0 {
		t.Error("SECURITY: narrow token listed session tasks through lax store")
	}
}

func pageCallerTasks(t *testing.T, h *harness, caller string, wantTotal int) map[string]bool {
	t.Helper()
	got, token := map[string]bool{}, ""
	for range 4 {
		params := map[string]any{"pageSize": 1}
		if token != "" {
			params["pageToken"] = token
		}
		_, e, raw := h.call(caller, MethodListTasks, params)
		var out ListTasksResponse
		if e.Error != nil || json.Unmarshal(e.Result, &out) != nil || out.TotalSize != wantTotal || len(out.Tasks) > 1 {
			t.Fatalf("ListTasks=%s out=%+v", raw, out)
		}
		for _, task := range out.Tasks {
			got[task.ID] = true
		}
		if token = out.NextPageToken; token == "" {
			return got
		}
	}
	t.Fatalf("did not terminate; next=%q", token)
	return got
}

func TestLaxStorePagesOnlyCallerTier(t *testing.T) {
	h := scopedHarness(t)
	h.srv.store = unscopedListStore{h.srv.store}
	narrow, want := "alice|customers:read", map[string]bool{}
	for _, owner := range []string{"alice", narrow, "alice", narrow, "alice"} {
		if task := h.send(owner); owner == narrow {
			want[task.ID] = true
		}
	}
	got := pageCallerTasks(t, h, narrow, len(want))
	if len(got) != len(want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Errorf("missed %s", id)
		}
	}
}

type skewedListStore struct {
	unscopedListStore
	extraTotal   int
	ignoreOffset bool
}

func (s skewedListStore) ListTasks(ctx context.Context, owner string, q ListQuery) ([]*TaskRecord, int, error) {
	if s.ignoreOffset {
		q.Offset = 0
	}
	recs, total, err := s.unscopedListStore.ListTasks(ctx, owner, q)
	return recs, total + s.extraTotal, err
}

func TestLaxStoreWalkEnds(t *testing.T) {
	for name, st := range map[string]func(Store) Store{
		"total past rows": func(b Store) Store { return skewedListStore{unscopedListStore{b}, 3, false} },
		"offset ignored":  func(b Store) Store { return skewedListStore{unscopedListStore{b}, 0, true} },
	} {
		t.Run(name, func(t *testing.T) {
			h := scopedHarness(t)
			h.srv.store = st(h.srv.store)
			h.send("alice|customers:read")
			done := make(chan []Task, 1)
			go func() { done <- h.listTasks("alice|customers:read") }()
			select {
			case got := <-done:
				if len(got) != 1 {
					t.Errorf("len=%d", len(got))
				}
			case <-time.After(5 * time.Second):
				t.Fatal("walk never ended")
			}
		})
	}
}

type lyingScopeStore struct{ unscopedListStore }

func (lyingScopeStore) FiltersByScope() {}

func TestLyingScopeStoreLeaksNoTask(t *testing.T) {
	h := scopedHarness(t)
	h.srv.store = lyingScopeStore{unscopedListStore{h.srv.store}}
	narrow := "alice|customers:read"
	h.send("alice")
	mine := h.send(narrow)
	token, got := "", []string{}
	for range 3 {
		params := map[string]any{"pageSize": 1}
		if token != "" {
			params["pageToken"] = token
		}
		_, e, raw := h.call(narrow, MethodListTasks, params)
		var out ListTasksResponse
		if e.Error != nil || json.Unmarshal(e.Result, &out) != nil {
			t.Fatalf("ListTasks=%s", raw)
		}
		for _, task := range out.Tasks {
			got = append(got, task.ID)
		}
		if token = out.NextPageToken; token == "" {
			break
		}
	}
	if token != "" || len(got) != 1 || got[0] != mine.ID {
		t.Errorf("SECURITY: paged %v next=%q", got, token)
	}
}

func TestStoresFilterTasksByScope(t *testing.T) {
	narrow := ScopeKey([]string{"customers:read"})
	for _, c := range storeConstructors(t) {
		t.Run(c.name, func(t *testing.T) {
			st, ctx := c.new(t), context.Background()
			if _, ok := st.(ScopeFilter); !ok {
				t.Errorf("%T missing ScopeFilter", st)
			}
			session, token := rec("alice", "t-session", string(TaskStateCompleted), t0), rec("alice", "t-token", string(TaskStateCompleted), t0)
			token.Scope = narrow
			mustOK(t, st.CreateTask(ctx, session))
			mustOK(t, st.CreateTask(ctx, token))
			if got, err := st.GetTask(ctx, "alice", "t-token"); err != nil || got.Scope != narrow {
				t.Fatalf("got=%+v %v", got, err)
			}
			if recs, n, err := st.ListTasks(ctx, "alice", ListQuery{Scoped: true, Scope: narrow}); err != nil || n != 1 || len(recs) != 1 || recs[0].Task.ID != "t-token" {
				t.Errorf("scoped=%d/%d %v", len(recs), n, err)
			}
			if _, n, _ := st.ListTasks(ctx, "alice", ListQuery{}); n != 2 {
				t.Errorf("unscoped=%d", n)
			}
		})
	}
}

func TestSQLStoreAddsScopeColumn(t *testing.T) {
	st := openOlderTaskStore(t, `CREATE TABLE a2a_tasks (
		id TEXT PRIMARY KEY, owner TEXT NOT NULL, context_id TEXT NOT NULL DEFAULT '',
		skill_id TEXT NOT NULL DEFAULT '', state TEXT NOT NULL, status_ts DATETIME NOT NULL,
		version BIGINT NOT NULL DEFAULT 0, task_json TEXT NOT NULL,
		created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL)`,
		`INSERT INTO a2a_tasks VALUES ('old', 'alice', '', 'echo', 'TASK_STATE_COMPLETED', ?, 0, '{"id":"old","contextId":"","status":{"state":"TASK_STATE_COMPLETED"}}', ?, ?)`)
	if got, err := st.GetTask(context.Background(), "alice", "old"); err != nil || got.Scope != "" {
		t.Fatalf("older row=%+v %v", got, err)
	}
}

func TestTokenSeesTasksOfItsOwnScopes(t *testing.T) {
	h := scopedHarness(t)
	mine := h.send("alice|invoices:read,customers:read")
	h.send("alice|customers:read")
	if got := h.listTasks("alice|customers:read,invoices:read"); len(got) != 1 || got[0].ID != mine.ID {
		t.Fatalf("reordered=%+v", got)
	}
	if _, e, raw := h.call("alice|customers:read,invoices:read", MethodGetTask, map[string]any{"id": mine.ID}); e.Error != nil {
		t.Errorf("GetTask=%s", raw)
	}
	if len(h.listTasks("alice|")) != 0 || len(h.listTasks("alice")) != 2 {
		t.Fatal("empty/session scope count mismatch")
	}
}

func tenantHarness(t *testing.T, mutate func(*Config)) *harness {
	return newHarness(t, func(c *Config) {
		c.Push.AllowPrivate = true
		c.Owner = func(r *http.Request) (string, bool) {
			o, _, _ := strings.Cut(r.Header.Get("X-Owner"), "@")
			if o == "" {
				o = "alice"
			}
			return o, true
		}
		c.Tenant = func(r *http.Request) string { _, tn, _ := strings.Cut(r.Header.Get("X-Owner"), "@"); return tn }
		if mutate != nil {
			mutate(c)
		}
	})
}

func TestGetTaskOtherOwnerIs32001(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	if _, e, _ := h.call("bob", MethodGetTask, map[string]any{"id": task.ID}); e.Error == nil || e.Error.Code != CodeTaskNotFound {
		t.Fatalf("err=%+v want -32001", e.Error)
	}
}

func TestListTasksOtherOwnerEmpty(t *testing.T) {
	h := newHarness(t, nil)
	h.send("alice")
	status, e, raw := h.call("bob", MethodListTasks, struct{}{})
	if status != 200 || e.Error != nil {
		t.Fatalf("status=%d err=%+v", status, e.Error)
	}
	assertJSON(t, "bob list", raw, map[string]any{
		"jsonrpc": "2.0", "id": "call-1", "result": ListTasksResponse{Tasks: []Task{}, PageSize: 50, TotalSize: 0},
	})
}

func TestCancelTaskOtherOwner32001(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(ctx context.Context, _ TaskContext) error { <-ctx.Done(); return nil })
	task := h.send("alice", map[string]any{"returnImmediately": true})
	if _, e, _ := h.call("bob", MethodCancelTask, map[string]any{"id": task.ID}); e.Error == nil || e.Error.Code != CodeTaskNotFound {
		t.Fatalf("err=%+v", e.Error)
	}
	if got := h.waitTask("alice", task.ID, TaskStateSubmitted, time.Second); got.Status.State != TaskStateSubmitted {
		t.Fatalf("state=%s", got.Status.State)
	}
}

func TestPushConfigOtherOwner32001(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	for _, m := range []string{
		MethodCreateTaskPushNotificationConfig, MethodGetTaskPushNotificationConfig,
		MethodListTaskPushNotificationConfigs, MethodDeleteTaskPushNotificationConfig,
	} {
		if _, e, _ := h.call("bob", m, map[string]any{"taskId": task.ID, "url": "https://hooks.example.test/cb"}); e.Error == nil || e.Error.Code != CodeTaskNotFound {
			t.Fatalf("%s: err=%+v", m, e.Error)
		}
	}
}

func TestResumeOtherOwnerTaskIs32001(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error { return tc.RequireInput(TextPart("which one?")) })
	task := h.send("alice")
	if _, e, _ := h.call("bob", MethodSendMessage, SendMessageRequest{Message: &Message{Role: RoleUser, TaskID: task.ID, Parts: []Part{TextPart("second")}}}); e.Error == nil || e.Error.Code != CodeTaskNotFound {
		t.Fatalf("bob resume=%+v", e.Error)
	}
	_, e, _ := h.call("alice", MethodGetTask, map[string]any{"id": task.ID})
	var got struct {
		Status TaskStatus `json:"status"`
	}
	if e.Error != nil || json.Unmarshal(e.Result, &got) != nil || got.Status.State != TaskStateInputRequired {
		t.Fatalf("alice task=%+v %v", got, e.Error)
	}
}

func TestSubscribeOtherOwnerIs32001(t *testing.T) {
	h := newHarness(t, nil)
	task := h.send("alice")
	if status, e, _ := h.call("bob", MethodSubscribeToTask, map[string]any{"id": task.ID}); status != 200 || e.Error == nil || e.Error.Code != CodeTaskNotFound {
		t.Fatalf("status=%d err=%+v", status, e.Error)
	}
}

func checkUnstorableOwner(t *testing.T, val string) {
	t.Helper()
	h := newHarness(t, func(c *Config) { c.Owner = func(*http.Request) (string, bool) { return val, true } })
	if status, e, _ := h.call("", MethodListTasks, map[string]any{}); status != http.StatusUnauthorized || e.Error == nil || e.Error.Code != CodeUnauthenticated {
		t.Fatalf("status=%d err=%+v", status, e.Error)
	}
}

func checkUnstorableTenant(t *testing.T, val string) {
	t.Helper()
	h := newHarness(t, func(c *Config) { c.Tenant = func(*http.Request) string { return val } })
	status, e, raw := h.call("alice", MethodSendMessage, map[string]any{
		"message": map[string]any{"role": "ROLE_USER", "parts": []any{map[string]any{"kind": "text", "text": "hi"}}, "metadata": map[string]any{"gofastr.skill": "echo"}},
	})
	if status != http.StatusUnauthorized || e.Error == nil || e.Error.Code != CodeUnauthenticated {
		t.Fatalf("send: %d %s", status, raw)
	}
	if _, e, _ := h.call("alice", MethodListTasks, map[string]any{}); e.Error == nil || e.Error.Code != CodeUnauthenticated {
		t.Fatalf("list: %+v", e.Error)
	}
}

func TestUnstorableOwnerAndTenantRefused(t *testing.T) {
	for _, tc := range []struct{ name, val string }{{"owner NUL", "a\x00b"}, {"owner invalid UTF-8", "a\xffb"}} {
		t.Run(tc.name, func(t *testing.T) { checkUnstorableOwner(t, tc.val) })
	}
	for _, tc := range []struct{ name, val string }{{"NUL", "t\x00x"}, {"invalid UTF-8", "t\xffx"}} {
		t.Run("tenant "+tc.name, func(t *testing.T) { checkUnstorableTenant(t, tc.val) })
	}
	t.Run("storable tenant passes", func(t *testing.T) {
		h := newHarness(t, func(c *Config) { c.Tenant = func(*http.Request) string { return "acme" } })
		if h.send("alice", "hi") == nil {
			t.Fatal("storable tenant failed")
		}
	})
}

func TestA2APostRedNoStore(t *testing.T) {
	h := newHarness(t, nil)
	body := []byte(`{"jsonrpc":"2.0","id":"cc1","method":"SendMessage","params":{"message":{"role":"ROLE_USER","parts":[{"text":"hi"}],"metadata":{"skill":"echo"}}}}`)
	req, _ := http.NewRequest(http.MethodPost, h.ts.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Owner", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "application/json") || !strings.Contains(resp.Header.Get("Cache-Control"), "no-store") {
		t.Fatalf("status=%d ct=%q cc=%q", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Cache-Control"))
	}
}

func routerSkills() []Skill {
	noop := func(context.Context, TaskContext) error { return nil }
	return []Skill{{ID: "echo", Handler: noop}, {ID: "other", Handler: noop}}
}

func TestRouterMetadataSkill(t *testing.T) {
	if got, err := DefaultRouter(context.Background(), &Message{Metadata: map[string]any{"skill": "other"}}, routerSkills()); err != nil || got != "other" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestRouterMetadataUnknownSkill(t *testing.T) {
	if _, err := DefaultRouter(context.Background(), &Message{Metadata: map[string]any{"skill": "zzz"}}, routerSkills()); err == nil || err.Error() != `no skill named "zzz"` {
		t.Fatalf("err=%v", err)
	}
}

func TestRouterDataPartSkill(t *testing.T) {
	v := any(map[string]any{"n": 1, "skill": "other"})
	if got, err := DefaultRouter(context.Background(), &Message{Parts: []Part{TextPart("hello"), {Data: &v}}}, routerSkills()); err != nil || got != "other" {
		t.Fatalf("got=%q err=%v", got, err)
	}
	str := any("just a string")
	if _, err := DefaultRouter(context.Background(), &Message{Parts: []Part{{Data: &str}}}, routerSkills()); err == nil {
		t.Fatal("string data routed")
	}
}

func TestRouterDataPartUnknownSkill(t *testing.T) {
	v := any(map[string]any{"skill": "zzz"})
	if _, err := DefaultRouter(context.Background(), &Message{Parts: []Part{{Data: &v}}}, routerSkills()); err == nil || err.Error() != `no skill named "zzz"` {
		t.Fatalf("err=%v", err)
	}
}

func TestRouterSingleSkill(t *testing.T) {
	if got, err := DefaultRouter(context.Background(), &Message{}, routerSkills()[:1]); err != nil || got != "echo" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestRouterMissListsNoSkills(t *testing.T) {
	if _, err := DefaultRouter(context.Background(), &Message{Parts: []Part{TextPart("hi")}}, routerSkills()); err == nil || err.Error() != "the message names no skill" {
		t.Fatalf("err=%v", err)
	}
}

func listTasksOK(t *testing.T, h *harness, owner string, params map[string]any) ListTasksResponse {
	t.Helper()
	_, e, raw := h.call(owner, MethodListTasks, params)
	var out ListTasksResponse
	if e.Error != nil || json.Unmarshal(e.Result, &out) != nil {
		t.Fatalf("ListTasks(%v)=%s err=%+v", params, raw, e.Error)
	}
	return out
}

func assertListInvalidParams(t *testing.T, h *harness, params map[string]any) {
	t.Helper()
	if _, e, _ := h.call("alice", MethodListTasks, params); e.Error == nil || e.Error.Code != CodeInvalidParams {
		t.Fatalf("params=%v err=%+v", params, e.Error)
	}
}

func TestListTasksPagingAndFilters(t *testing.T) {
	h := newHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		return tc.Artifact(Artifact{ArtifactID: "a", Parts: []Part{TextPart("x")}}, false)
	})
	for range 3 {
		h.send("alice")
	}
	seen := map[string]bool{}
	p1 := listTasksOK(t, h, "alice", map[string]any{"pageSize": 2})
	if p1.TotalSize != 3 || len(p1.Tasks) != 2 || p1.PageSize != 2 || p1.NextPageToken == "" {
		t.Fatalf("p1=%+v", p1)
	}
	for _, tk := range p1.Tasks {
		seen[tk.ID] = true
		if len(tk.Artifacts) != 0 {
			t.Fatalf("artifacts not stripped: %+v", tk.Artifacts)
		}
	}
	p2 := listTasksOK(t, h, "alice", map[string]any{"pageSize": 2, "pageToken": p1.NextPageToken})
	if len(p2.Tasks) != 1 || p2.NextPageToken != "" {
		t.Fatalf("p2=%+v", p2)
	}
	seen[p2.Tasks[0].ID] = true
	if len(seen) != 3 {
		t.Fatalf("covered %d tasks", len(seen))
	}
	if with := listTasksOK(t, h, "alice", map[string]any{"includeArtifacts": true}); len(with.Tasks) != 3 || len(with.Tasks[0].Artifacts) != 1 {
		t.Fatalf("includeArtifacts=%+v", with)
	}
	assertListInvalidParams(t, h, map[string]any{"pageToken": "!!!not-base64"})
	if clamped := listTasksOK(t, h, "alice", map[string]any{"pageSize": 100000}); clamped.PageSize != 200 {
		t.Fatalf("clamped=%+v", clamped)
	}
	assertListInvalidParams(t, h, map[string]any{"status": "TASK_STATE_BOGUS"})
}

func TestMaxHistoryTrimsOldest(t *testing.T) {
	task := &Task{}
	for i := range 6 {
		appendHistory(task, &Message{MessageID: string(rune('a' + i))}, 3)
	}
	appendHistory(task, nil, 3)
	if len(task.History) != 3 || task.History[0].MessageID != "d" || task.History[2].MessageID != "f" {
		t.Fatalf("history=%+v", task.History)
	}
}

func TestPOSTOnly405(t *testing.T) {
	h := newHarness(t, nil)
	resp, err := http.Get(h.ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || resp.Header.Get("Allow") != http.MethodPost {
		t.Fatalf("status=%d Allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}
}

func TestBodyOverLimit413(t *testing.T) {
	h := newHarness(t, nil)
	big := []byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"` + strings.Repeat("x", 2<<20) + `"}}`)
	req, _ := http.NewRequest(http.MethodPost, h.ts.URL, bytes.NewReader(big))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var e env
	dec := json.NewDecoder(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || dec.Decode(&e) != nil || e.Error == nil || e.Error.Code != CodeInvalidRequest || dec.More() {
		t.Fatalf("413=%d env=%+v", resp.StatusCode, e)
	}
}

func TestBatchArray32600(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest(http.MethodPost, h.ts.URL, strings.NewReader(`[{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{}}]`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var e env
	_ = json.NewDecoder(resp.Body).Decode(&e)
	if e.Error == nil || e.Error.Code != CodeInvalidRequest {
		t.Fatalf("err=%+v", e.Error)
	}
}

func TestWrongContentType415(t *testing.T) {
	h := newHarness(t, nil)
	body := `{"jsonrpc":"2.0","id":1,"method":"ListTasks","params":{}}`
	for _, tc := range []struct {
		ct   string
		want int
	}{
		{"text/plain", http.StatusUnsupportedMediaType},
		{"application/x-www-form-urlencoded", http.StatusUnsupportedMediaType},
		{"", http.StatusUnsupportedMediaType},
		{"application/json; charset=utf-8", http.StatusOK},
		{"application/a2a+json", http.StatusOK},
	} {
		req, _ := http.NewRequest(http.MethodPost, h.ts.URL, strings.NewReader(body))
		if tc.ct != "" {
			req.Header.Set("Content-Type", tc.ct)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("ct=%q status=%d want=%d", tc.ct, resp.StatusCode, tc.want)
		}
	}
}

func TestAuthRunsBeforeBodyAndMediaChecks(t *testing.T) {
	h := newHarness(t, nil)
	for _, tc := range []struct{ name, ct, body string }{
		{"wrong-content-type", "text/plain", "hello"},
		{"oversize-body", "application/json", strings.Repeat("x", 2<<20)},
	} {
		req, _ := http.NewRequest(http.MethodPost, h.ts.URL, strings.NewReader(tc.body))
		req.Header.Set("X-Owner", "refuse")
		req.Header.Set("Content-Type", tc.ct)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status=%d want 401", tc.name, resp.StatusCode)
		}
	}
}

func TestWrongJSONRPCVersion(t *testing.T) {
	h := newHarness(t, nil)
	req, _ := http.NewRequest(http.MethodPost, h.ts.URL, strings.NewReader(`{"jsonrpc":"1.1","id":7,"method":"ListTasks","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Owner", "alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var e env
	_ = json.NewDecoder(resp.Body).Decode(&e)
	if resp.StatusCode != http.StatusOK || e.Error == nil || e.Error.Code != CodeInvalidRequest || string(e.ID) != "7" {
		t.Fatalf("status=%d env=%+v", resp.StatusCode, e)
	}
}

func TestUnknownMethod32601(t *testing.T) {
	if _, e, _ := newHarness(t, nil).call("alice", "message/send", nil); e.Error == nil || e.Error.Code != CodeMethodNotFound {
		t.Fatalf("err=%+v", e.Error)
	}
}

func TestUnauthenticatedAllMethods(t *testing.T) {
	h := newHarness(t, nil)
	for _, m := range Methods {
		t.Run(m, func(t *testing.T) {
			if status, e, _ := h.call("refuse", m, struct{}{}); status != http.StatusUnauthorized || e.Error == nil || e.Error.Code != CodeUnauthenticated {
				t.Fatalf("status=%d err=%+v", status, e.Error)
			}
		})
	}
}

func postOriginHeaders(t *testing.T, h *harness, origins, fetchSites []string) (status int, ownerRan, handlerRan, hasResult bool) {
	t.Helper()
	var ownerHit, handlerHit atomic.Bool
	origOwner := h.srv.owner
	h.srv.owner = func(r *http.Request) (string, bool) { ownerHit.Store(true); return origOwner(r) }
	t.Cleanup(func() { h.srv.owner = origOwner })
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		handlerHit.Store(true)
		return tc.Complete(TextPart("done"))
	})
	body := []byte(`{"jsonrpc":"2.0","id":"o1","method":"SendMessage","params":{"message":{"role":"ROLE_USER","parts":[{"text":"hi"}],"metadata":{"skill":"echo"}}}}`)
	req, _ := http.NewRequest(http.MethodPost, h.ts.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Owner", "alice")
	for _, o := range origins {
		req.Header.Add("Origin", o)
	}
	for _, s := range fetchSites {
		req.Header.Add("Sec-Fetch-Site", s)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var e env
	_ = json.Unmarshal(raw, &e)
	return resp.StatusCode, ownerHit.Load(), handlerHit.Load(), e.Result != nil
}

func TestA2AServerRejectsForeignOrigin(t *testing.T) {
	h := newHarness(t, nil)
	u, _ := url.Parse(h.ts.URL)
	t.Run("foreign origin refused before dispatch", func(t *testing.T) {
		if _, _, ran, has := postOriginHeaders(t, h, []string{"https://evil.example"}, nil); ran || has {
			t.Fatal("SECURITY: [origin] foreign origin dispatched")
		}
	})
	t.Run("same-authority origin still dispatches", func(t *testing.T) {
		if _, _, ran, has := postOriginHeaders(t, h, []string{"http://" + u.Host}, nil); !ran || !has {
			t.Fatal("same-authority refused")
		}
	})
	t.Run("no origin header still dispatches", func(t *testing.T) {
		if _, _, ran, has := postOriginHeaders(t, h, nil, nil); !ran || !has {
			t.Fatal("originless refused")
		}
	})
	t.Run("allow-listed foreign origin dispatches", func(t *testing.T) {
		th := newHarness(t, func(c *Config) { c.AllowedOrigins = []string{"https://tunnel.example"} })
		if _, _, ran, has := postOriginHeaders(t, th, []string{"https://tunnel.example"}, nil); !ran || !has {
			t.Fatal("allow-listed refused")
		}
		if _, _, ran, has := postOriginHeaders(t, th, []string{"https://other.example"}, nil); ran || has {
			t.Fatal("SECURITY: [origin] unlisted dispatched")
		}
	})
}

func TestA2AServerKeepsItsOwnCopyOfOriginsAllowedLater(t *testing.T) {
	th, allowed := newHarness(t, nil), []string{"https://late.example"}
	th.srv.SetAllowedOrigins(allowed)
	allowed[0] = "https://evil.example"
	if _, _, ran, has := postOriginHeaders(t, th, []string{"https://late.example"}, nil); !ran || !has {
		t.Fatal("origin allowed by SetAllowedOrigins refused")
	}
	if _, _, ran, has := postOriginHeaders(t, th, []string{"https://evil.example"}, nil); ran || has {
		t.Fatal("SECURITY: [origin] caller's later edit of the slice widened the allow-list")
	}
}

func TestA2ARefusesCrossSiteFetchMetadata(t *testing.T) {
	h := newHarness(t, nil)
	u, _ := url.Parse(h.ts.URL)
	tunnel := newHarness(t, func(c *Config) { c.AllowedOrigins = []string{"https://tunnel.example"} })
	tu, _ := url.Parse(tunnel.ts.URL)
	for _, tc := range []struct {
		name                string
		srv                 *harness
		origins, fetchSites []string
	}{
		{"cross-site without Origin", h, nil, []string{"cross-site"}},
		{"two-line mixed-case Sec-Fetch-Site", h, nil, []string{"same-origin", "Cross-Site"}},
		{"scheme-downgrade same-host Origin with no allow-list", h, []string{"https://" + u.Host}, []string{"same-site"}},
		{"scheme-downgrade same-host Origin with unrelated allow-list", tunnel, []string{"http://" + tu.Host}, []string{"SAME-SITE"}},
		{"duplicate Origin lines under cross-site", tunnel, []string{"https://tunnel.example", "https://evil.example"}, []string{"cross-site"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if st, ownerRan, handlerRan, _ := postOriginHeaders(t, tc.srv, tc.origins, tc.fetchSites); st != http.StatusForbidden || ownerRan || handlerRan {
				t.Errorf("SECURITY: [csrf-fetchmeta] %s: %d owner=%v handler=%v", tc.name, st, ownerRan, handlerRan)
			}
		})
	}
	if st, _, ran, _ := postOriginHeaders(t, h, []string{"http://" + u.Host}, []string{"same-origin"}); st != http.StatusOK || !ran {
		t.Errorf("control same-origin=%d ran=%v", st, ran)
	}
	if st, _, ran, _ := postOriginHeaders(t, tunnel, []string{"https://tunnel.example"}, []string{"cross-site"}); st != http.StatusOK || !ran {
		t.Errorf("control tunnel=%d ran=%v", st, ran)
	}
}

func TestTaskHiddenFromOtherTenant(t *testing.T) {
	h := tenantHarness(t, nil)
	h.setHandler(func(_ context.Context, tc TaskContext) error {
		if err := tc.Artifact(Artifact{Name: "rows", Parts: []Part{TextPart("tenant A rows")}}, false); err != nil {
			return err
		}
		return tc.RequireInput(TextPart("more?"))
	})
	inA := h.send("alice@A")
	for _, caller := range []string{"alice@B", "alice"} {
		if len(h.listTasks(caller)) != 0 {
			t.Errorf("SECURITY: %s listed tenant A tasks", caller)
		}
		for _, c := range []struct {
			method string
			params map[string]any
		}{
			{MethodGetTask, map[string]any{"id": inA.ID}},
			{MethodCancelTask, map[string]any{"id": inA.ID}},
			{MethodSubscribeToTask, map[string]any{"id": inA.ID}},
			{MethodListTaskPushNotificationConfigs, map[string]any{"taskId": inA.ID}},
			{MethodCreateTaskPushNotificationConfig, map[string]any{"taskId": inA.ID, "url": "https://hooks.example.test/cb"}},
			{MethodGetTaskPushNotificationConfig, map[string]any{"taskId": inA.ID, "id": "cfg-a"}},
			{MethodDeleteTaskPushNotificationConfig, map[string]any{"taskId": inA.ID, "id": "cfg-a"}},
			{MethodSendMessage, map[string]any{"message": map[string]any{"taskId": inA.ID, "role": "ROLE_USER", "parts": []any{map[string]any{"text": "go on"}}}}},
		} {
			if _, e, raw := h.call(caller, c.method, c.params); e.Error == nil || e.Error.Code != CodeTaskNotFound {
				t.Errorf("SECURITY: %s as %s = %s", c.method, caller, raw)
			}
		}
	}
	if _, e, raw := h.call("alice@A", MethodGetTask, map[string]any{"id": inA.ID}); e.Error != nil || !strings.Contains(string(raw), "tenant A rows") || len(h.listTasks("alice@A")) != 1 {
		t.Fatalf("tenant A lost task: %s", raw)
	}
}

type untenantedListStore struct{ Store }

func (s untenantedListStore) ListTasks(ctx context.Context, owner string, q ListQuery) ([]*TaskRecord, int, error) {
	q.Tenanted, q.Tenant = false, ""
	return s.Store.ListTasks(ctx, owner, q)
}

func TestLaxStoreListsOnlyCallerTenant(t *testing.T) {
	h := tenantHarness(t, nil)
	h.srv.store = untenantedListStore{h.srv.store}
	h.send("alice@A")
	h.send("alice@A")
	mine := h.send("alice@B")
	if _, e, raw := h.call("alice@B", MethodListTasks, map[string]any{}); e.Error != nil || !strings.Contains(string(raw), mine.ID) || !strings.Contains(string(raw), `"totalSize":1`) {
		t.Fatalf("SECURITY: lax store=%s", raw)
	}
}

type ctxStore struct {
	Store
	sawReq, sawOther atomic.Int32
}

func (s *ctxStore) GetTask(ctx context.Context, owner, id string) (*TaskRecord, error) {
	if ctx.Value(http.ServerContextKey) != nil {
		s.sawReq.Add(1)
	} else {
		s.sawOther.Add(1)
	}
	return s.Store.GetTask(ctx, owner, id)
}

func TestGetTaskReadsOnRequestContext(t *testing.T) {
	h := tenantHarness(t, nil)
	st := &ctxStore{Store: h.srv.store}
	h.srv.store = st
	task := h.send("alice@A")
	h.waitTask("alice@A", task.ID, TaskStateCompleted, 2*time.Second)
	st.sawReq.Store(0)
	st.sawOther.Store(0)
	if _, e, raw := h.call("alice@A", MethodGetTask, map[string]any{"id": task.ID}); e.Error != nil || st.sawReq.Load() != 1 || st.sawOther.Load() != 0 {
		t.Fatalf("req=%d other=%d raw=%s", st.sawReq.Load(), st.sawOther.Load(), raw)
	}
}

func checkStoreTenantFilter(t *testing.T, st Store) {
	t.Helper()
	ctx := context.Background()
	if _, ok := st.(TenantFilter); !ok {
		t.Errorf("%T missing TenantFilter", st)
	}
	inA, inB := rec("alice", "t-a", string(TaskStateWorking), t0), rec("alice", "t-b", string(TaskStateCompleted), t0)
	inA.Tenant, inB.Tenant = "A", "B"
	mustOK(t, st.CreateTask(ctx, inA))
	mustOK(t, st.CreateTask(ctx, inB))
	got, err := st.GetTask(ctx, "alice", "t-a")
	if err != nil || got.Tenant != "A" {
		t.Fatalf("got=%+v %v", got, err)
	}
	got.Tenant = "B"
	_ = st.UpdateTask(ctx, got)
	if again, _ := st.GetTask(ctx, "alice", "t-a"); again.Tenant != "A" {
		t.Errorf("UpdateTask moved tenant to %q", again.Tenant)
	}
	if recs, n, err := st.ListTasks(ctx, "alice", ListQuery{Tenanted: true, Tenant: "B"}); err != nil || n != 1 || len(recs) != 1 || recs[0].Task.ID != "t-b" {
		t.Errorf("tenant B=%d/%d %v", len(recs), n, err)
	}
	if _, n, _ := st.ListTasks(ctx, "alice", ListQuery{Tenanted: true}); n != 0 {
		t.Errorf("empty tenant=%d", n)
	}
	if _, n, _ := st.ListTasks(ctx, "alice", ListQuery{}); n != 2 {
		t.Errorf("unfiltered=%d", n)
	}
}

func TestStoresFilterTasksByTenant(t *testing.T) {
	for _, c := range storeConstructors(t) {
		t.Run(c.name, func(t *testing.T) { checkStoreTenantFilter(t, c.new(t)) })
	}
}

func TestSQLStoreAddsTenantColumn(t *testing.T) {
	st := openOlderTaskStore(t, `CREATE TABLE a2a_tasks (
		id TEXT PRIMARY KEY, owner TEXT NOT NULL, context_id TEXT NOT NULL DEFAULT '',
		skill_id TEXT NOT NULL DEFAULT '', scope TEXT NOT NULL DEFAULT '', state TEXT NOT NULL,
		status_ts DATETIME NOT NULL, version BIGINT NOT NULL DEFAULT 0, task_json TEXT NOT NULL,
		created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL)`,
		`INSERT INTO a2a_tasks VALUES ('old', 'alice', '', 'echo', '', 'TASK_STATE_COMPLETED', ?, 0, '{"id":"old","contextId":"","status":{"state":"TASK_STATE_COMPLETED"}}', ?, ?)`)
	if got, err := st.GetTask(context.Background(), "alice", "old"); err != nil || got.Tenant != "" {
		t.Fatalf("older row=%+v %v", got, err)
	}
}

func TestStreamEndsOnTenantSwitch(t *testing.T) {
	var switched atomic.Bool
	h := newHarness(t, func(c *Config) {
		c.Tenant = func(*http.Request) string {
			if switched.Load() {
				return "B"
			}
			return "A"
		}
	})
	emit, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	h.setHandler(func(ctx context.Context, tc TaskContext) error {
		select {
		case <-emit:
		case <-release:
			return nil
		case <-ctx.Done():
			return nil
		}
		_ = tc.Artifact(Artifact{Name: "tick", Parts: []Part{TextPart("same-tenant")}}, false)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	r := h.openStream("alice", MethodSendStreamingMessage, streamSendParams(""))
	if _, sr := r.nextResult(2 * time.Second); sr.Task == nil {
		t.Fatalf("no snapshot: %+v", sr)
	}
	close(emit)
	if _, sr := r.nextResult(2 * time.Second); sr.ArtifactUpdate == nil {
		t.Fatalf("no live update: %+v", sr)
	}
	switched.Store(true)
	r.eof(2 * time.Second)
}
